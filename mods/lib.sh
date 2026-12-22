# Shared by mods/*/test.sh: builds ct-base from this tree, the mod, and both together as $img.
# usage: source mods/lib.sh MOD VARIANT
set -euo pipefail
cd "$(dirname "${BASH_SOURCE[0]}")/.."
mod=$1 variant=$2
id=ct-mod-$mod-$variant-$$
img=ct-mod-$mod-test:$variant
boxes=() # containers to remove at the end

# The default builder sees local images, so each FROM can use the previous build.
build() { docker buildx build --builder default --load -q "$@" >/dev/null; }
build --target "ct-base-$variant" -t "ct-base-test:$variant" .
build -f "mods/$mod/Dockerfile" -t "ct-mod-$mod-build:$variant" .
build -f mods/test.Dockerfile --build-arg "BASE=ct-base-test:$variant" --build-arg "MOD=ct-mod-$mod-build:$variant" -t "$img" mods

fail() {
  echo "FAIL ($mod, $variant): $*"
  for b in "${boxes[@]}"; do echo "--- $b"; docker logs "$b" 2>&1 | tail -"${LOG_LINES:-30}"; done
  exit 1
}
retry() { # retry N CMD...: run CMD every 0.2s until it succeeds, N times at most
  local n=$1; shift
  for _ in $(seq "$n"); do "$@" && return 0; sleep 0.2; done
  return 1
}
start() { # start NAME [docker run args...]: run $img in the background
  local n=$1; shift
  boxes+=("$n")
  docker run -d --name "$n" "$@" >/dev/null
}
field() { # field CONTAINER SERVICE KEY: from ct ctl status --json
  docker exec "$1" ct ctl status --json | jq -r --arg s "$2" --arg k "$3" '.[] | select(.name == $s) | .[$k]'
}
