#!/usr/bin/env bash
# End-to-end test of ct-mod-tailscale on one base image, with Headscale as the control server: a
# container joins, another reaches its app through the tailnet. TS_SERVE_PORT and TS_FUNNEL need
# certificates that only Tailscale's own service issues, so they are not tested here.
# usage: mods/tailscale/test.sh VARIANT
source "$(dirname "$0")/../lib.sh" tailscale "$1"
headscale=headscale/headscale:v0.29.9@sha256:283bc78297214ae91da36c90ac0ee71c81a98afc2d47e0f4bd1eecde049ae1c8
tmp=$(mktemp -d)
cleanup() {
  docker rm -fv "${boxes[@]}" >/dev/null 2>&1 || true
  docker network rm "$id" >/dev/null 2>&1 || true
  rm -r "$tmp"
}
trap cleanup EXIT
docker network create "$id" >/dev/null

cat >"$tmp/config.yaml" <<'E'
server_url: http://headscale:8080
listen_addr: 0.0.0.0:8080
noise: {private_key_path: /var/lib/headscale/noise_private.key}
prefixes: {v4: 100.64.0.0/10, allocation: sequential}
database: {type: sqlite, sqlite: {path: /var/lib/headscale/db.sqlite}}
derp: {urls: ["https://controlplane.tailscale.com/derpmap/default"], auto_update_enabled: false}
dns: {magic_dns: false, override_local_dns: false, base_domain: tail.test}
unix_socket: /var/run/headscale/headscale.sock
E
chmod -R a+rX "$tmp"
start "$id-hs" --network "$id" --network-alias headscale --tmpfs /var/run/headscale -v "$tmp/config.yaml:/etc/headscale/config.yaml:ro" "$headscale" serve
hs() { docker exec "$id-hs" headscale "$@"; }
retry 100 hs users create test >/dev/null 2>&1 || fail "headscale did not start"
hs preauthkeys create --user 1 --reusable --expiration 1h 2>/dev/null | grep -oE '[A-Za-z0-9_-]{40,}' >"$tmp/key" || fail "no auth key"

env=(--network "$id" -e TS_AUTHKEY_FILE=/run/secrets/key -v "$tmp/key:/run/secrets/key:ro" -e TS_EXTRA_ARGS=--login-server=http://headscale:8080)
app=(/test/busybox httpd -f -p 127.0.0.1:8080 -h /test/www)
connected() { docker exec "$1" ct run tailscale -- ct-tailscale check >/dev/null 2>&1; }
box=$id-app
start "$box" "${env[@]}" -v /var/lib/tailscale -e TS_HOSTNAME=myapp "$img" "${app[@]}"
start "$id-peer" "${env[@]}" -e TS_HOSTNAME=peer -e TS_PROXY=127.0.0.1:1055 "$img" "${app[@]}"
retry 150 connected "$box" || fail "did not join"
retry 150 connected "$id-peer" || fail "peer did not join"
[ "$(docker exec "$box" ct health)" = ok ] || fail "not healthy"

# The app, which only listens on localhost, from another node of the tailnet
ip=$(docker exec "$box" tailscale ip -4)
fetch() { docker exec -e http_proxy=http://127.0.0.1:1055 "$id-peer" /test/busybox wget -T 5 -qO- "http://$ip:8080/" 2>/dev/null; }
reached() { [ "$(fetch)" = "test page" ]; }
retry 50 reached || fail "app not reachable at $ip"

# Unprivileged, and the key is neither in a command line nor left in a file
ps=$(docker top "$box" -eo pid,uid,args)
grep -qE '65534 +tailscaled' <<<"$ps" || fail "not running as nobody: $ps"
if grep -qF "$(cat "$tmp/key")" <<<"$ps"; then fail "key in a command line"; fi
[ "$(docker exec "$box" /test/busybox ls /var/run/tailscale)" = tailscaled.sock ] || fail "left in /var/run/tailscale: $(docker exec "$box" /test/busybox ls /var/run/tailscale)"

# A new container with the same volume is the same node, even if the key no longer works
docker stop -t 15 "$box" >/dev/null
[ "$(docker inspect -f '{{.State.ExitCode}}' "$box")" != 137 ] || fail "had to be killed"
echo expired >"$tmp/key"
start "$id-new" "${env[@]}" -e TS_HOSTNAME=myapp --volumes-from "$box" "$img" "${app[@]}"
retry 150 connected "$id-new" || fail "did not rejoin with its saved identity"
[ "$(docker exec "$id-new" tailscale ip -4)" = "$ip" ] || fail "came back as another node"

# Without a way to log in, the app still starts
start "$id-bad" "${env[@]}" -e TS_HOSTNAME=bad "$img" "${app[@]}"
retry 50 docker exec "$id-bad" ct health >/dev/null || fail "the app does not start without Tailscale"
retry 100 sh -c "docker logs $id-bad 2>&1 | grep -q 'trying again'" || fail "no retry after a failed login"

out=$(docker run --rm -e TS_AUTHKEY=x "$img" 2>&1) && fail "started without TS_HOSTNAME"
grep -q 'TS_HOSTNAME: set it' <<<"$out" || fail "unclear error: $out"
docker run --rm -e TS_ENABLED=false "$img" ct wait -t 5s file:/etc/ct || fail "does not start when disabled"
echo "ok: tailscale on $variant"
