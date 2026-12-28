#!/usr/bin/env bash
# The independent tester's runs for INFRA-8612. Each argument is one driver run:
#   <new|old>:<claude|codex>:<case>[:<schedule>[,<schedule>...]]
# new and old name the commit that the envoy-listener is built from; old is also the main
# plugin's commit. new=<commit> and old=<commit> before the runs name other commits.
set -uo pipefail
bounded() {
  local limit=$1 try
  shift
  for try in 1 2 3 4; do
    timeout -k 10 "$limit" "$@" && return
    echo "tester: $(date -u +%T) try $try of $1 $2 ended with $?" >&2
  done
  return 1
}
root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd -P)
declare -A commit=(
  [new]=89711cbc6e376a0110568484f5029c06fbecb1fa
  [old]=08fc28c0cda4ee6d92777e3033788187033a6ac0
)
while [[ ${1:-} =~ ^(new|old)=([0-9a-f]{40})$ ]]; do
  commit[${BASH_REMATCH[1]}]=${BASH_REMATCH[2]}
  shift
done
# new=top names the commit at the top of the change's branch when this runs.
if [ "${1:-}" = new=top ]; then
  commit[new]=$(bounded 60 git ls-remote https://github.com/cybermonklabs/legion refs/heads/scratch/INFRA-8612-expiry | cut -f1)
  [[ ${commit[new]} =~ ^[0-9a-f]{40}$ ]] || { echo "tester: the branch has no readable top"; exit 3; }
  shift
fi
echo "tester: new is ${commit[new]}, old is ${commit[old]}"
out=${TESTER_OUT:-/work/out/tester}
mkdir -p "$out"
cd "$root" || exit 3
if [ ! -d node_modules ]; then
  echo "tester: $(date -u +%T) installing the workspace"
  bounded 300 /work/bin/rt-npm-cache bun install --frozen-lockfile >"$out/bun-install.log" 2>&1 || { tail -n 30 "$out/bun-install.log"; exit 3; }
fi
echo "tester: $(date -u +%T) fetching both commits"
bounded 240 git fetch -q --depth 1 https://github.com/cybermonklabs/legion "${commit[new]}" "${commit[old]}" || exit 3
scratch=$(mktemp -d "${TMPDIR:-/tmp}/tester.XXXXXX") || exit 3
shared=$scratch/prebuilt
mkdir -p "$shared" || exit 3
build() {
  local name=$1 module=$2 package=$3
  shift 3
  echo "tester: $(date -u +%T) building $name"
  go -C "$root/$module" build "$@" -o "$shared/$name" "$package" || { echo "tester: build of $name failed"; exit 3; }
}
build natsd packages/envoy ./internal/testnats/cmd/natsd
build fixturebuckets packages/envoy ./internal/testnats/cmd/fixturebuckets
build envoy-dispatch packages/envoy ./cmd/dispatch -tags testhooks
build dev-oidc-issuer packages/envoy ./cmd/dev-oidc-issuer
build legion packages/daemon ./cmd/legion
build calloutd packages/envoy ./internal/testnats/cmd/calloutd
for which in new old; do
  tree="$scratch/listener-$which"
  echo "tester: $(date -u +%T) checking out and building the $which listener"
  git worktree add -q --detach "$tree" "${commit[$which]}" || exit 3
  mkdir -p "$scratch/prebuilt-$which"
  cp "$shared"/* "$scratch/prebuilt-$which/"
  go -C "$tree/packages/envoy" build -buildvcs=true -ldflags '-X main.presenceIntervalBuild=2s' \
    -o "$scratch/prebuilt-$which/envoy-listener" ./cmd/listener || { echo "tester: build of the $which listener failed"; exit 3; }
  {
    echo "== $which: envoy-listener built from ${commit[$which]}; tree $(git -C "$tree" rev-parse HEAD), $(git -C "$tree" status --porcelain | wc -l) changes"
    sha256sum "$scratch/prebuilt-$which/envoy-listener"
    go version -m "$scratch/prebuilt-$which/envoy-listener" | grep -E 'vcs|ldflags|^\S'
  } | tee -a "$out/listeners.txt"
done
status=0
n=0
for run in "$@"; do
  n=$((n + 1))
  IFS=: read -r which host case schedule <<<"$run"
  dir=$out/$n-$which-$host-$case${schedule:+-one}
  echo "== run $n: $run at $(date -u +%FT%TZ)"
  HOST_RECORDS_PREBUILT_DIR="$scratch/prebuilt-$which" "$root/scripts/e2e/host-records-relay.sh" \
    --host "$host" --case "$case" ${schedule:+--schedule "$schedule"} --base "${commit[old]}" --evidence-dir "$dir" ||
    { echo "== run $n ended with $?"; status=1; }
  grep -h envoy-listener "$dir/stack/binaries.sha256" || true
  rm -rf "$dir/stack/claude-install" "$dir/stack/base-source" "$dir/stack/bin" "$dir/stack/nats-store" \
    "$dir/stack/head" "$dir/stack/base/stage" "$dir/stack/base/plugin" "$dir/stack/base/packed" "$dir/stack/codex-artifacts" "$dir/stack/tmp"
  cat "$dir/verdicts.jsonl" 2>/dev/null | jq -c '{host,case,name,verdict,reason:(.reason//""|.[0:1500])}' || true
done
exit "$status"
