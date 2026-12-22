#!/usr/bin/env bash
# End-to-end test of a base image built with the Dockerfile "e2e" target.
# usage: test/e2e/run.sh IMAGE [extra docker run args, e.g. --platform linux/arm64]
set -euo pipefail
img=$1; shift
name=ct-e2e-$$
fail() { echo "FAIL: $*"; docker logs "$name" 2>&1 | tail -40; exit 1; }
secret=$(mktemp); echo s3cret >"$secret"; chmod 644 "$secret"
loadlog=$(mktemp)
id=$name # $name changes below
trap 'docker rm -f "$id" "$id-rootless" "$id-event" >/dev/null 2>&1 || true; rm -f "$secret" "$loadlog"' EXIT
ex() { docker exec "$name" "$@"; }
state() { ex ct ctl status | awk -v s="$1" '$1==s{print $2}'; }
pidof_svc() { ex ct ctl status | awk -v s="$1" '$1==s{print $3}'; }
retry() { # retry N CMD...: run CMD every 0.2s until it succeeds, N times at most
  local n=$1; shift
  for _ in $(seq "$n"); do "$@" && return 0; sleep 0.2; done
  return 1
}
healthy() { [ "$(docker inspect -f '{{.State.Health.Status}}' "$1")" = healthy ]; }
is_state() { [ "$(state "$1")" = "$2" ]; }

# Docker lets anyone bind ports < 1024 by default; restore the kernel default so the
# NET_BIND_SERVICE and socket tests prove something.
docker run -d --name "$name" "$@" --sysctl net.ipv4.ip_unprivileged_port_start=1024 -e PUID=1234 -e PGID=2345 -e UMASK=027 --health-interval=1s \
  -v "$secret:/run/secrets/kit_secret:ro" -e KIT_SECRET_FILE=/run/secrets/kit_secret "$img" >/dev/null
retry 100 healthy "$name" || fail "Docker HEALTHCHECK never healthy"
[ "$(ex ct health)" = ok ] || fail "ct health"
for s in init:done web:ready priv:ready sock:ready kit-0:ready kit-1:ready note:ready main:ready; do
  is_state "${s%%:*}" "${s#*:}" || fail "state of ${s%%:*}: $(ex ct ctl status)"
done

# a mistyped subcommand does not start a second ct nor take over the control socket
ex ct typo >/dev/null 2>&1 && fail "a second ct started"
[ "$(ex ct health)" = ok ] || fail "ct health after a mistyped subcommand"

# PUID/PGID/UMASK and hooks
[ "$(ex testsvc cat /tmp/id-init)" = "1234:2345:0027" ] || fail "PUID/PGID/UMASK: $(ex testsvc cat /tmp/id-init)"
ex testsvc cat /tmp/hook-init >/dev/null || fail "init hook did not run"
logs=$(docker logs "$name" 2>&1)  # not piped into grep -q: SIGPIPE + pipefail gives false failures
grep -q '^\[web\] listening on :8080' <<<"$logs" || fail "log prefix"

# caps, no_new_privs, rlimits: priv runs as uid 1234 with only NET_BIND_SERVICE
st=$(ex testsvc cat /tmp/priv-status)
for want in "Uid 1234" "CapEff 0000000000000400" "CapBnd 0000000000000400" "CapAmb 0000000000000400" "NoNewPrivs 1" "nofile 4242 4242"; do
  grep -qx "$want" <<<"$st" || fail "priv status missing '$want': $st"
done

# sockets: sock runs as uid 1234 without capabilities on port 443 (tcp and udp), opened by ct
st=$(ex testsvc cat /tmp/sock-status)
for want in "Uid 1234" "CapEff 0000000000000000" "CapBnd 0000000000000000"; do
  grep -qx "$want" <<<"$st" || fail "sock status missing '$want': $st"
done
[ "$(ex testsvc udp 127.0.0.1:443 hi)" = "echo hi" ] || fail "udp socket"
grep -qx $'sock\tready\t[0-9]*\thttp=tcp:\\[::\\]:443,h3=udp:\\[::\\]:443' <<<"$(ex ct ctl status)" || fail "status sockets: $(ex ct ctl status)"
# SIGKILL under continuous load: new connections wait in the kernel queue, none is refused
sockpid=$(pidof_svc sock)
docker exec "$name" testsvc load http://127.0.0.1:443/health 4s 8 >"$loadlog" 2>&1 & load=$!
sleep 1
ex ct ctl signal sock KILL >/dev/null
wait "$load" || fail "requests failed while sock was killed: $(cat "$loadlog")"
p=$(pidof_svc sock); [ "$p" != 0 ] && [ "$p" != "$sockpid" ] || fail "sock was not restarted"
echo "load during SIGKILL: $(cat "$loadlog")"
# restart_mode: overlap: ctl restart returns once the new instance has taken over
retry 50 is_state sock ready || fail "sock not ready after SIGKILL: $(state sock)"
sockpid=$(pidof_svc sock)
docker exec "$name" testsvc load http://127.0.0.1:443/health 3s 8 >"$loadlog" 2>&1 & load=$!
sleep 1
[ "$(ex ct ctl restart sock)" = ok ] || fail "overlapping restart"
p=$(pidof_svc sock); [ "$p" != "$sockpid" ] && is_state sock ready || fail "sock was not replaced: $(ex ct ctl status)"
wait "$load" || fail "requests failed during the overlapping restart: $(cat "$loadlog")"
echo "load during restart: $(cat "$loadlog")"

# cron
retry 50 sh -c "[ \$(docker exec $name testsvc cat /tmp/ticks | wc -l) -ge 2 ]" || fail "cron did not tick twice"
st=$(state tick)  # read once: an @every 1s job flips between the two states
case $st in scheduled|running) ;; *) fail "tick state: $st" ;; esac

# tzdata, tmpl, wait, check
docker exec -e TZ=Europe/Madrid "$name" testsvc tz >/dev/null || fail "tzdata missing"
[ "$(echo 'port ${PORT:-80} $host' | docker exec -i -e PORT=81 "$name" ct tmpl)" = 'port 81 $host' ] || fail "tmpl"
ex ct wait -t 5s tcp:127.0.0.1:8080 http://127.0.0.1:8080/health || fail "wait"
ex ct check testsvc sleep >/dev/null || fail "check"

# ctl restart / stop / start / signal
pid1=$(pidof_svc web)
[ "$(ex ct ctl restart web)" = ok ] || fail "ctl restart"
retry 50 sh -c "p=\$(docker exec $name ct ctl status | awk '\$1==\"web\" && \$2==\"ready\"{print \$3}'); [ -n \"\$p\" ] && [ \"\$p\" != $pid1 ]" \
  || fail "web was not restarted"
[ "$(ex ct ctl stop web)" = ok ] || fail "ctl stop"
retry 50 is_state web down || fail "web not down: $(state web)"
[ "$(ex ct health)" = ok ] || fail "health with a stopped service"
[ "$(ex ct ctl start web)" = ok ] || fail "ctl start"
retry 50 is_state web ready || fail "web not ready after start: $(state web)"
[ "$(ex ct ctl signal web HUP)" = ok ] || fail "ctl signal"
if ex ct ctl restart nope >/dev/null; then fail "restart of unknown service succeeded"; fi

# enabled, replicas, dirs, templates, *_FILE secrets, status --json
st=$(ex ct ctl status)
if grep -q '^opt' <<<"$st"; then fail "disabled service opt is running"; fi
[ "$(ex testsvc stat /data/kit)" = 1234:2345:750 ] || fail "dirs: $(ex testsvc stat /data/kit)"
[[ "$(ex testsvc stat /data/kit/old)" == 1234:2345:* ]] || fail "dirs recursive: $(ex testsvc stat /data/kit/old)"
[ "$(ex testsvc stat /run/kit/kit.conf)" = 1234:2345:600 ] || fail "template owner/mode: $(ex testsvc stat /run/kit/kit.conf)"
[ "$(ex testsvc cat /run/kit/kit.conf)" = "greeting=hola secret=s3cret" ] || fail "template: $(ex testsvc cat /run/kit/kit.conf)"
[ "$(ex testsvc cat /tmp/note-env)" = "secret=" ] || fail "note got a secret it does not list: $(ex testsvc cat /tmp/note-env)"
json=$(ex ct ctl status --json)
grep -q '"name":"kit-1","type":"longrun","state":"ready","healthy":true' <<<"$json" || fail "status --json: $json"

# file logs, ctl logs, pre_stop, watch
ex testsvc write /tmp/kit.log from-file
retry 50 sh -c "docker exec $name ct ctl logs kit-0 | grep -qx from-file" || fail "ctl logs / file logs: $(ex ct ctl logs kit-0)"
kit0=$(pidof_svc kit-0)
ex ct ctl restart kit-0 >/dev/null
retry 50 sh -c "docker exec $name testsvc cat /tmp/prestop >/dev/null 2>&1" || fail "pre_stop did not run"
retry 50 sh -c "p=\$(docker exec $name ct ctl status | awk '\$1==\"kit-0\"{print \$3}'); [ -n \"\$p\" ] && [ \"\$p\" != 0 ] && [ \"\$p\" != $kit0 ]" \
  || fail "kit-0 not restarted"
kit1=$(pidof_svc kit-1)
ex testsvc write /tmp/kit-reload x
retry 60 sh -c "p=\$(docker exec $name ct ctl status | awk '\$1==\"kit-1\"{print \$3}'); [ -n \"\$p\" ] && [ \"\$p\" != 0 ] && [ \"\$p\" != $kit1 ]" \
  || fail "watch did not restart kit-1"

# reload: a new service file starts without restarting the container
ex testsvc write /etc/ct/services.d/extra.yaml 'exec: [testsvc, sleep]'
[ "$(ex ct ctl reload | head -1)" = "added: extra" ] || fail "reload"
retry 50 is_state extra ready || fail "extra after reload: $(state extra)"
ex testsvc write /etc/ct/services.d/extra.yaml 'exec: [testsvc, sleep]
user: app'
[ "$(ex ct ctl reload | sed -n 2p)" = "changed: extra" ] || fail "reload of a changed service"
retry 50 is_state extra ready || fail "extra after second reload: $(state extra)"

# run: a command with a service's user and environment
ex ct run kit-1 -- testsvc id /tmp/id-run || fail "ct run"
[ "$(ex testsvc cat /tmp/id-run)" = "1234:2345:0027" ] || fail "ct run identity: $(ex testsvc cat /tmp/id-run)"

docker stop -t 10 "$name" >/dev/null
[ "$(docker inspect -f '{{.State.ExitCode}}' "$name")" = 0 ] || fail "exit code after docker stop"
[ "$(docker cp "$name:/tmp/hook-finish" - | tar -xO)" = 0 ] || fail "finish hook did not run"

# Events: the failure that stops the container reaches the hooks before PID 1 kills what is left
docker run --name "$name-event" "$@" -e KIT_SECRET=x "$img" testsvc no-such-mode >/dev/null 2>&1 && fail "failing main exited 0"
[ "$(docker cp "$name-event:/tmp/hook-event" - | tar -xO)" = 1 ] || fail "event hook did not run"

# Rootless: ct itself runs as uid 1000, the control socket falls back to /tmp.
docker run -d --name "$name-rootless" "$@" --user 1000:1000 -e CT_DIR=/etc/ct-rootless --health-interval=1s "$img" >/dev/null
name=$name-rootless
retry 100 healthy "$name" || fail "rootless: never healthy"

echo "e2e ok: $img $*"
