#!/usr/bin/env bash
# Deletes GHCR package versions that no image tag reaches (previous edge builds), with their
# per-platform, attestation and signature manifests. Releases are never rebuilt, so their
# builds always keep an X.Y.Z tag and are never deleted.
# Usage: ghcr-cleanup.sh OWNER PACKAGE...   (DRY=1 only prints; needs gh and docker)
set -euo pipefail
owner=$1; shift
min_age=${MIN_AGE:-600} # seconds; skip versions pushed this recently, a concurrent run may still be tagging them
now=$(date +%s)

for p in "$@"; do
  img=ghcr.io/${owner,,}/$p
  api=/users/$owner/packages/container/$p/versions
  versions=$(gh api "$api" --paginate --jq '.[] | "\(.id) \(.name) \(.created_at) \(.metadata.container.tags | join(","))"')

  # Roots: versions with a real tag (not cosign's sha256-<digest>, not legacy sha-<commit>).
  keep=""
  for d in $(awk '{n=split($4,t,","); for(i=1;i<=n;i++) if (t[i] !~ /^sha(256)?-/) {print $2; break}}' <<<"$versions"); do
    keep+="$d"$'\n'"$(docker buildx imagetools inspect --raw "$img@$d" | jq -r '.manifests[]?.digest')"$'\n'
    sig=$(awk -v t="sha256-${d#sha256:}" '$4==t {print $2}' <<<"$versions")
    if [ -n "$sig" ]; then
      keep+="$sig"$'\n'"$(docker buildx imagetools inspect --raw "$img@$sig" | jq -r '.manifests[]?.digest')"$'\n'
    fi
  done
  [ -n "$keep" ] || { echo "$p: no tagged versions, skipping"; continue; }

  n=0
  while read -r id name created tags; do
    grep -qxF "$name" <<<"$keep" && continue
    (( now - $(date -d "$created" +%s) < min_age )) && continue
    n=$((n + 1))
    echo "$p: delete $name ${tags:-(untagged)}"
    [ "${DRY:-0}" = 1 ] && continue
    # The main and tag runs of a release clean up at the same time: one may delete it first.
    if ! out=$(gh api -X DELETE "$api/$id" --silent 2>&1); then
      grep -q 'HTTP 404' <<<"$out" || { echo "$out" >&2; exit 1; }
      echo "$p: $name already deleted"
    fi
  done <<<"$versions"
  echo "$p: $(wc -l <<<"$versions") versions, kept $(grep -c . <<<"$keep"), deleted $n"
done
