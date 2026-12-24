# shellcheck shell=bash disable=SC2034

e7_cutover_case() {
  case $1 in
    '') printf '%s\n' blocker-cutover ;;
    premature|intermediate) printf 'blocker-cutover-%s\n' "$1" ;;
    *) return 2 ;;
  esac
}

e7_dispatch_prepare() {
  local harness=$1 name=$2 source_root head actual changes tmp fixture_dir fixture_hash
  source_root=${ENGINE_CASE_SOURCE:-$harness}
  head=${ENGINE_CASE_HEAD:-}
  unknown() { printf 'UNKNOWN: %s\n' "$*"; exit 3; }
  [[ $head =~ ^[0-9a-f]{40}$ ]] || unknown "dispatch/$name needs ENGINE_CASE_HEAD with the exact integrated commit"
  [[ -d $source_root/packages/daemon ]] || unknown 'the source does not contain the daemon checkout'
  source_root=$(cd "$source_root" && pwd -P)
  actual=$(git -C "$source_root" rev-parse HEAD) || unknown 'could not read source commit'
  [[ $actual == "$head" ]] || unknown "source is $actual, not the requested build $head"
  changes=$(git -C "$source_root" status --porcelain) || unknown 'could not read source worktree state'
  [[ -z $changes ]] || unknown 'the source worktree must match the requested build'
  [[ -n ${TMPDIR:-} && $TMPDIR = /* && -d $TMPDIR ]] || unknown 'set TMPDIR to the private test directory'
  tmp=$(mktemp -d "${TMPDIR%/}/e7-overlay.XXXXXXXX") || unknown 'could not create test overlay'
  fixture_dir=$harness/scripts/e2e/engine-cases/e7
  jq -n --arg dir "$source_root/packages/daemon/internal/daemon" --arg fixture "$fixture_dir" \
    '{Replace:{($dir+"/e7_acceptance_driver_test.go"):($fixture+"/dispatch_test.go.txt"),
               ($dir+"/e7_cutover_driver_test.go"):($fixture+"/cutover_test.go.txt")}}' >"$tmp/overlay.json"
  fixture_hash=$(sha256sum "$fixture_dir/dispatch_test.go.txt" "$fixture_dir/cutover_test.go.txt")
  printf 'E7 Dispatch driver: %s; test source: %s\n' "$head" "$fixture_hash"
  export ENGINE_CASE_HEAD="$head" GOMAXPROCS=2
  e7_test_overlay=$tmp/overlay.json
  root=$source_root
}
