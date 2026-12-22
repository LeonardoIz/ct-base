#!/usr/bin/env bash
# End-to-end test of ct-mod-backup on one base image.
# usage: mods/backup/test.sh VARIANT   (scratch, distroless: S3 repository; alpine, debian: local one)
source "$(dirname "$0")/../lib.sh" backup "$1"
s3=rclone/rclone:1.76.1@sha256:62dae32d3bf7a5d665b6bdb184ae8a154f94a4ef3481de0172d9f25768166134
tmp=$(mktemp -d)
cleanup() {
  docker rm -fv "${boxes[@]}" >/dev/null 2>&1 || true
  docker network rm "$id" >/dev/null 2>&1 || true
  rm -r "$tmp"
}
trap cleanup EXIT
docker network create "$id" >/dev/null

env=(--network "$id" -e BACKUP_NAME=app -e RESTIC_PASSWORD=pw -e BACKUP_KEEP=last=2)
case $variant in
scratch | distroless)
  start "$id-s3" --network "$id" --network-alias s3 "$s3" serve s3 --auth-key key,secret --addr :9000 --force-path-style /srv
  docker exec "$id-s3" mkdir -p /srv/bucket
  env+=(-e RESTIC_REPOSITORY=s3:http://s3:9000/bucket/app -e AWS_ACCESS_KEY_ID=key -e AWS_SECRET_ACCESS_KEY=secret) ;;
*) env+=(-e RESTIC_REPOSITORY=/repo) ;;
esac

run_job() { # run_job CONTAINER SERVICE: run it now, wait, print its exit code
  local runs; runs=$(field "$1" "$2" runs)
  docker exec "$1" ct ctl start "$2" >/dev/null
  finished() { [ "$(field "$1" "$2" runs)" -gt "$3" ] && [ "$(field "$1" "$2" state)" = scheduled ]; }
  retry 300 finished "$1" "$2" "$runs" || fail "$2 did not finish"
  field "$1" "$2" exit_code
}
snapshots() { docker exec "$1" ct run backup -- restic snapshots --json | jq "$2"; }

box=$id-app
start "$box" "${env[@]}" -v /data "$img"
retry 50 docker exec "$box" ct health >/dev/null || fail "not healthy"
mkdir -p "$tmp/in/sub"; echo hello >"$tmp/in/sub/file"; echo skip >"$tmp/in/x.tmp"
docker cp -q "$tmp/in/." "$box:/data/"

[ "$(run_job "$box" backup)" = 0 ] || fail "first backup"
[ "$(snapshots "$box" '.[0].hostname + ":" + .[0].paths[0]')" = '"app:/data"' ] || fail "snapshot: $(snapshots "$box" .)"

# Restore, as the README says
docker exec "$box" ct run backup -- restic restore latest --host app --target /restore >/dev/null || fail "restore"
docker cp -q "$box:/restore/data" "$tmp/out"
diff -r "$tmp/in" "$tmp/out" || fail "restored files differ"

# Retention, and the scheduled check
for _ in 1 2; do [ "$(run_job "$box" backup)" = 0 ] || fail "backup"; done
[ "$(snapshots "$box" length)" = 2 ] || fail "BACKUP_KEEP=last=2 left $(snapshots "$box" length) snapshots"
[ "$(run_job "$box" backup-check)" = 0 ] || fail "check"

# Another container in the same repository: retention must not touch the first one's snapshots.
# On images with a local repository it is the same volume.
start "$id-other" "${env[@]}" --volumes-from "$box" -e BACKUP_NAME=other -e BACKUP_KEEP=last=1 -e BACKUP_EXCLUDE='*.tmp' "$img"
if [ "$variant" = alpine ] || [ "$variant" = debian ]; then
  docker cp -q "$box:/repo" "$tmp/repo" && docker cp -q "$tmp/repo" "$id-other:/repo"
fi
retry 50 docker exec "$id-other" ct health >/dev/null || fail "second container not healthy"
[ "$(run_job "$id-other" backup)" = 0 ] || fail "second container"
[ "$(snapshots "$id-other" '[.[].hostname] | sort | join(",")')" = '"app,app,other"' ] || fail "retention crossed names: $(snapshots "$id-other" .)"
if docker exec "$id-other" ct run backup -- restic ls latest --host other | grep -q x.tmp; then fail "BACKUP_EXCLUDE ignored"; fi

# A wrong password fails and never creates a repository
start "$id-bad" "${env[@]}" --volumes-from "$box" -e RESTIC_PASSWORD=wrong "$img"
if [ "$variant" = alpine ] || [ "$variant" = debian ]; then docker cp -q "$tmp/repo" "$id-bad:/repo"; fi
retry 50 docker exec "$id-bad" ct health >/dev/null || fail "third container not healthy"
[ "$(run_job "$id-bad" backup)" = 1 ] || fail "wrong password accepted"
if docker logs "$id-bad" 2>&1 | grep -q 'creating the repository'; then fail "wrong password treated as a missing repository"; fi

# BACKUP_PRE: runs before the backup; if it fails, there is no snapshot
if [ "$variant" = alpine ] || [ "$variant" = debian ]; then
  start "$id-pre" "${env[@]}" -v /data -e BACKUP_PRE='test ! -e /data/dump && echo "a b" >/data/dump' "$img"
  retry 50 docker exec "$id-pre" ct health >/dev/null || fail "fourth container not healthy"
  [ "$(run_job "$id-pre" backup)" = 0 ] || fail "BACKUP_PRE"
  [ "$(docker exec "$id-pre" ct run backup -- restic dump latest /data/dump)" = "a b" ] || fail "dump not in the backup"
  [ "$(run_job "$id-pre" backup)" = 1 ] || fail "failed BACKUP_PRE ignored"
  [ "$(snapshots "$id-pre" length)" = 1 ] || fail "backed up after a failed BACKUP_PRE"
fi

# Without its required settings the container refuses to start, naming what is missing
out=$(docker run --rm -e RESTIC_PASSWORD=pw -e BACKUP_NAME=app "$img" 2>&1) && fail "started without RESTIC_REPOSITORY"
grep -q 'RESTIC_REPOSITORY: set it' <<<"$out" || fail "unclear error: $out"
echo "ok: backup on $variant"
