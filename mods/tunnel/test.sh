#!/usr/bin/env bash
# End-to-end test of ct-mod-tunnel on one base image. It uses a made-up token, so it checks how the
# mod behaves without a connection, not the tunnel itself (that needs a Cloudflare account).
# usage: mods/tunnel/test.sh VARIANT
source "$(dirname "$0")/../lib.sh" tunnel "$1"
trap 'docker rm -fv "${boxes[@]}" >/dev/null 2>&1 || true' EXIT
token=$(printf '{"a":"%032d","t":"00000000-0000-4000-8000-000000000000","s":"%s"}' 0 "$(head -c 32 /dev/zero | base64)" | base64 -w0)

box=$id-app
start "$box" -e TUNNEL_TOKEN="$token" "$img"
# Healthy without Cloudflare: the app must not depend on the tunnel being up
retry 50 docker exec "$box" ct health >/dev/null || fail "not healthy"
retry 50 sh -c "docker logs $box 2>&1 | grep -q 'Starting metrics server on 127.0.0.1:20241'" || fail "metrics server not started"
if docker logs "$box" 2>&1 | grep -qiE 'token is not valid|flag provided but not defined|permission denied'; then fail "cloudflared rejected its arguments"; fi

status=$(docker top "$box" -eo pid,uid,args)
grep -qE "65534 +cloudflared" <<<"$status" || fail "not running as nobody: $status"
# The token must not be in the command line, which every user in the container can read
if grep -qF "$token" <<<"$status"; then fail "token in the command line"; fi

start "$id-off" -e TUNNEL_ENABLED=false -e CT_DISABLE= "$img" ct wait -t 60s file:/never
retry 50 docker exec "$id-off" ct health >/dev/null || fail "does not start without a token when disabled"
[ -z "$(field "$id-off" tunnel state)" ] || fail "TUNNEL_ENABLED=false ignored"

out=$(docker run --rm "$img" 2>&1) && fail "started without a token"
grep -q 'secret TUNNEL_TOKEN is not set' <<<"$out" || fail "unclear error: $out"
echo "ok: tunnel on $variant"
