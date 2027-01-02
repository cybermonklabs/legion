#!/usr/bin/env bash
set -euo pipefail
umask 022

[ "$#" -eq 16 ] || {
  echo "usage: release-source.sh <seconds> <seconds of one try> <bun> <go> <git> <pinned> <downloader> <install-tar> <finalizer> <optional-check> <remote> <commit> <floor> <include-pi-shared> <out> <npm mirror or empty>" >&2
  exit 2
}
limit=$1
try_limit=$2
bun=$(readlink -f "$3")
go=$(readlink -f "$4")
git=$PWD/$5
pinned=$PWD/$6
downloader=$PWD/$7
install_tar=$PWD/$8
finalizer=$PWD/$9
optional_check=$PWD/${10}
remote=${11}
commit=${12}
floor=${13}
include_pi_shared=${14}
out=$PWD/${15}
npm_mirror=${16}
work=$out.work

chmod -R u+w -- "$work" 2>/dev/null || true
rm -rf -- "$work"
# Go's module cache holds directories without their write bit, which rm needs.
trap 'chmod -R u+w -- "$work" 2>/dev/null; rm -rf -- "$work"' EXIT
mkdir -p "$work/bin" "$work/home" "$work/tmp" "$work/src"
for name in bun bunx node; do ln -s "$bun" "$work/bin/$name"; done
export PATH="$work/bin:$PATH" HOME="$work/home" TMPDIR="$work/tmp" LC_ALL=C DO_NOT_TRACK=1 NO_COLOR=1
export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 GIT_ATTR_NOSYSTEM=1 GIT_TERMINAL_PROMPT=0

# A transfer can stand still without an error. Each try has a limit of its own, so that the next one
# starts a new transfer.
download() {
  local step=$1 try left began status cause
  shift
  for try in 1 2 3; do
    left=$((limit - SECONDS))
    if ((left <= 0)); then
      echo "dispatch_release_source: $commit: the limit of $limit s passed before try $try of: $step" >&2
      return 1
    fi
    limited=(timeout --kill-after=30s "$((left < try_limit ? left : try_limit))")
    began=$SECONDS status=0
    "$@" || status=$?
    ((status)) || return 0
    if ((status == 124 || status == 137)); then cause="its limit is ${limited[2]} s"; else cause="exit $status"; fi
    echo "dispatch_release_source: $commit: try $try of 3 ended after $((SECONDS - began)) s ($cause): $step" >&2
    # A full disk can also swallow the cause: the Go downloader writes go's errors to a file there first.
    echo "dispatch_release_source: its disk: $(df -Ph -- "$work" | awk 'NR == 2 { print $4 " free of " $2 " at " $6 }'), $(df -Pi -- "$work" | awk 'NR == 2 { print $5 }') of its inodes used" >&2
    ((try == 3)) || sleep "$((try * 5))"
  done
  return 1
}

fetch() {
  rm -rf -- "$work/$1" && "$git" init -q --bare --template= "$work/$1" &&
    "${limited[@]}" "$git" -C "$work/$1" fetch -q "${@:2}"
}

# Each try starts from the commit's own files: a failed one can leave sums that go wrote, which the
# downloader would then take for the commit's pins.
fresh_tree() {
  chmod -R u+w -- "$work/src" && rm -rf -- "$work/src" && mkdir -- "$work/src" &&
    tar -xf "$out/source.tar" -C "$work/src"
}

install() {
  fresh_tree && (cd -- "$work/src" &&
    if ((try == 1)) && [[ -n $npm_mirror ]]; then
      echo "dispatch_release_source: $commit: try 1 installs from the npm mirror $npm_mirror" >&2
      export npm_config_registry=$npm_mirror
    fi &&
    BUN_INSTALL_CACHE_DIR="$work/bun-cache" "${limited[@]}" bun install --frozen-lockfile --ignore-scripts "${filters[@]}" >&2) &&
    bun "$optional_check" "$work/src"
}

# The downloader moves its cache into goproxy, which fails on what a failed try left there.
modules() {
  fresh_tree && rm -rf -- "$out/goproxy" &&
    "${limited[@]}" bash "$downloader" "$go" "$pinned" "$work/src" "$out/goproxy" dispatch_release_source released
}

# Fetching history into the shallow repository can break Git's repack of its partial clone.
download "fetch the commit" fetch repo --depth=1 "$remote" "$commit"
download "fetch main's history" fetch history --filter=tree:0 "$remote" refs/heads/main:refs/heads/main "$commit"
"$git" -C "$work/history" merge-base --is-ancestor "$commit" refs/heads/main || [[ $commit == 4dd0b09b0e68a658e3dd0cb8f411f485df9d5995 ]] ||
  { echo "dispatch_release_source: $commit is no commit of main at $remote; a pin names a release of main" >&2; exit 1; }
"$git" -C "$work/history" merge-base --is-ancestor "$floor" "$commit" ||
  { echo "dispatch_release_source: $commit is older than the floor release's commit $floor (FLOOR_COMMIT of dispatch-build-pins.txt), the oldest release that a pin may name" >&2; exit 1; }
"$git" -C "$work/repo" archive --format=tar "$commit" >"$out/source.tar"
# Bazel's sandbox can lie on a memory disk, which holds the whole work directory until the action
# ends: each part goes as soon as no later step reads it.
rm -rf -- "$work/repo" "$work/history"

filters=(--filter '!./packages/pi-envoy' --filter '!./plugins/pi-dispatch' --filter '!./packages/pi-legion')
if [[ $include_pi_shared != True ]]; then filters+=(--filter '!./packages/pi-shared'); fi
filters+=(--filter '!./packages/claude-envoy' --filter '!./docs/site')
download "install the locked Bun packages" install
bash "$install_tar" "$bun" "$finalizer" "$work/src" "$out/node_modules.tar"
rm -rf -- "$work/bun-cache"
download "download the Go modules" modules
