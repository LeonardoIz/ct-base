#!/usr/bin/env bash
# End-to-end test of ct-mod-notify on one base image, against a real ntfy server. The requests for
# Discord, Telegram and webhooks are covered by the unit tests.
# usage: mods/notify/test.sh VARIANT
source "$(dirname "$0")/../lib.sh" notify "$1"
ntfy=binwiederhier/ntfy:v2.38.4@sha256:921f9adcb8687d2e72904519b572f7dafdcba51fc37984d0df5466c88ec15559
tmp=$(mktemp -d)
cleanup() {
  docker rm -fv "${boxes[@]}" >/dev/null 2>&1 || true
  docker network rm "$id" >/dev/null 2>&1 || true
  rm -r "$tmp"
}
trap cleanup EXIT
docker network create "$id" >/dev/null
start "$id-ntfy" --network "$id" --network-alias ntfy "$ntfy" serve
received() { docker exec "$id-ntfy" wget -qO- 'http://127.0.0.1/alerts/json?poll=1' | jq -r '"\(.title)|\(.message)|\(.priority // 3)"'; }
got() { [ "$(received)" = "$1" ]; }
retry 50 docker exec "$id-ntfy" wget -qO- http://127.0.0.1/v1/health >/dev/null || fail "ntfy did not start"

# A job that fails until /tmp/fixed exists
mkdir "$tmp/ct"
cat >"$tmp/ct/job.yaml" <<'E'
type: cron
schedule: "@yearly"
exec: [ct, wait, -t, 100ms, "file:/tmp/fixed"]
E
chmod -R a+rX "$tmp"
echo ntfy+http://ntfy/alerts >"$tmp/url"
env=(--network "$id" -e NOTIFY_NAME=app -e NOTIFY_URL_FILE=/run/secrets/url -v "$tmp/url:/run/secrets/url:ro" -v "$tmp/ct/job.yaml:/etc/ct/services.d/job.yaml:ro")
box=$id-app
start "$box" "${env[@]}" "$img"
retry 50 docker exec "$box" ct health >/dev/null || fail "not healthy"

docker exec "$box" ct ctl start job >/dev/null
want='app: job failed|run failed with code 1|4'
retry 50 got "$want" || fail "received: $(received)"
docker exec "$box" ct ctl start job >/dev/null; sleep 1
got "$want" || fail "repeated failure sent again: $(received)"
touch "$tmp/fixed"; docker cp -q "$tmp/fixed" "$box:/tmp/fixed"
docker exec "$box" ct ctl start job >/dev/null
want+=$'\n''app: job recovered|run done|3'
retry 50 got "$want" || fail "received: $(received)"

# The URL has credentials: services do not get it, unless they ask
[ "$(echo '${NOTIFY_URL:-none}' | docker exec -i "$box" ct run job -- ct tmpl)" = none ] || fail "NOTIFY_URL reaches other services"

# A test message by hand, where the secret is still a file
docker exec "$box" ct-notify test || fail "ct-notify test"
want+=$'\n''app: ct-notify test|notifications work|3'
retry 50 got "$want" || fail "received: $(received)"

# The failure that stops the container is sent before it exits
docker run --rm "${env[@]}" "$img" ct wait -t 100ms file:/never >/dev/null 2>&1 && fail "failing main exited 0"
want+=$'\n''app: main failed|exited with code 1|4'
got "$want" || fail "fatal failure not sent: $(received)"

# A mistake in the settings shows at startup, without the credentials
out=$(docker run --rm -e NOTIFY_URL=telegram://SECRET@1 "$img" ct wait -t 5s file:/etc/ct 2>&1) && fail "started with a bad URL"
grep -q 'telegram must look like' <<<"$out" || fail "unclear error: $out"
if grep -q SECRET <<<"$out"; then fail "credentials in the logs"; fi
docker run --rm -e NOTIFY_ENABLED=false "$img" ct wait -t 5s file:/etc/ct || fail "does not start when disabled"
echo "ok: notify on $variant"
