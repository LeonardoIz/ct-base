#!/usr/bin/env bash
# Scans the latest release of every published image for high and critical vulnerabilities that have
# a fix, and prints a Markdown report; prints nothing if there are none. Fails if a scan fails.
# usage: GRYPE=grype .github/scan-published.sh   (needs the tags of the repository, and jq)
set -euo pipefail
cd "$(dirname "$0")/.."
export GRYPE=${GRYPE:-grype} registry=ghcr.io/leonardoiz
out=$(mktemp -d)
export out
trap 'rm -r "$out"' EXIT

images=(ct:latest ct-base:scratch ct-base:distroless ct-base:alpine ct-base:debian)
for d in mods/*/Dockerfile; do
  mod=$(basename "$(dirname "$d")")
  # A mod without a release has no image to scan yet.
  if [ -n "$(git tag -l "mods/$mod/v*")" ]; then images+=("ct-mod-$mod:latest"); fi
done

scan() {
  # shellcheck disable=SC2086 # GRYPE may be a command with arguments
  $GRYPE "registry:$registry/$1" --only-fixed -q -o json >"$out/$1.json" || { echo "scan of $1 failed" >&2; return 1; }
  jq -r '[.matches[] | select(.vulnerability.severity | IN("High", "Critical"))
      | "| \(.vulnerability.id) | \(.vulnerability.severity) | \(.artifact.name) | \(.artifact.version) | \(.vulnerability.fix.versions | join(", ")) |"]
    | unique[]' "$out/$1.json" >"$out/$1.rows"
  echo "$1: $(wc -l <"$out/$1.rows") fixable" >&2
}
export -f scan
$GRYPE db update >&2
export GRYPE_DB_AUTO_UPDATE=false
printf '%s\n' "${images[@]}" | xargs -P 3 -I{} bash -euo pipefail -c 'scan {}'

for i in "${images[@]}"; do
  [ -s "$out/$i.rows" ] || continue
  # shellcheck disable=SC2016 # backticks are Markdown
  printf '### `%s`\n\n| Vulnerability | Severity | Package | Installed | Fixed in |\n| --- | --- | --- | --- | --- |\n' "$i"
  cat "$out/$i.rows"
  echo
done
