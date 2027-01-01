#!/usr/bin/env bash
set -euo pipefail

here=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
root=$(cd -- "$here/../../../.." && pwd)
temp=$(mktemp -d)
trap 'rm -rf -- "$temp"' EXIT
export HOME=$temp/home TMPDIR=$temp/tmp GOCACHE=${GOCACHE:-$temp/go-build} GOLANGCI_LINT_CACHE=$temp/lint-cache GOTOOLCHAIN=local GOPROXY=off
export GIT_AUTHOR_NAME=fixture GIT_AUTHOR_EMAIL=fixture@example.invalid GIT_COMMITTER_NAME=fixture GIT_COMMITTER_EMAIL=fixture@example.invalid
mkdir -p -- "$HOME" "$TMPDIR"
linter=$(command -v golangci-lint)
failed=0

in_repo() { git -C "$repo" -c init.defaultBranch=main "$@"; }

tagged_test() {
  local file=$1 tag=$2 name=$3 parallel=${4:-}
  {
    printf '//go:build %s\n\npackage %s\n\nimport "testing"\n\nfunc %s(t *testing.T) {\n' "$tag" "$(basename -- "$(dirname -- "$file")")" "$name"
    [ -z "$parallel" ] || printf '\tt.Parallel()\n'
    printf '\tt.Log("ran")\n}\n'
  } >"$repo/packages/envoy/$file"
}

fixture() {
  repo=$temp/$1/repo
  mkdir -p -- "$repo/packages/envoy/internal/dispatch" "$repo/packages/envoy/cmd/dispatch" "$repo/tools/quality/internal/tools"
  cp -- "$root/.golangci.yml" "$repo/.golangci.yml"
  cp -- "$root/tools/quality/internal/tools/golangci.go" "$repo/tools/quality/internal/tools/golangci.go"
  printf 'module fixture.invalid/envoy\n\ngo 1.27\n' >"$repo/packages/envoy/go.mod"
  printf 'package dispatch\n' >"$repo/packages/envoy/internal/dispatch/dispatch.go"
  printf 'package dispatch\n' >"$repo/packages/envoy/cmd/dispatch/dispatch.go"
  tagged_test internal/dispatch/hooks_test.go testhooks TestHooks parallel
  tagged_test cmd/dispatch/two_builds_test.go 'twobuild && testhooks' TestTwoBuilds parallel
  tagged_test cmd/dispatch/memory_test.go 'memory && testhooks' TestMemory parallel
  in_repo init -q
  in_repo add -A
  in_repo commit -q -m base
  base=$(in_repo rev-parse HEAD)
}

count() {
  local name=$1
  in_repo add -A
  in_repo commit -q -m head
  {
    sed '/^# ---- main /,$d' "$here/issue-list-run.sh"
    cat <<'BASH'
upload() { :; }
stop_test_pg() { :; }
copy_logs() { :; }
logged() {
  [ "$1" = lint-install ] || { echo "the fixture runs no step $1" >&2; return 9; }
  cp -- "$TEST_LINTER" "$lint_dir/golangci-lint"
}
mode=lint-counts run=fixture quality= bucket=gs://fixture/run src=$TEST_REPO work=$TEST_WORK out=$TEST_WORK/out
base_commit=$TEST_BASE head_commit=$(git -C "$src" rev-parse HEAD)
mkdir -p -- "$out"
run_lint_counts
BASH
  } >"$temp/$name/run.sh"
  status=0
  TEST_LINTER=$linter TEST_REPO=$repo TEST_BASE=$base TEST_WORK=$temp/$name/work bash "$temp/$name/run.sh" >"$temp/$name/said" 2>&1 || status=$?
}

expect() {
  local name=$1 want=$2
  shift 2
  local line ok=true
  [ "$status" = "$want" ] || { ok=false; echo "FAIL: $name: exit $status, want $want"; }
  for line in "$@"; do
    grep -qF -- "$line" "$temp/$name/said" || { ok=false; echo "FAIL: $name: it did not say: $line"; }
  done
  if [ "$ok" = true ]; then echo "PASS: $name"; else failed=1; sed "s/^/  $name: /" "$temp/$name/said"; fi
}

fixture clean
printf 'package dispatch\n\nconst added = 1\n\nvar _ = added\n' >"$repo/packages/envoy/internal/dispatch/added.go"
count clean
expect clean 0 'lint-counts pass' 'Not read at the head: 1 of 6 files' 'Files that this change touches and that were not read: none'

fixture testhooks
tagged_test internal/dispatch/hooks_test.go testhooks TestHooks
tagged_test internal/dispatch/second_test.go testhooks TestSecond
tagged_test internal/dispatch/third_test.go testhooks TestThird
count testhooks
expect testhooks 3 'the base has fewer of: 3 (lint-counts.md)' $'paralleltest\tinternal/dispatch/hooks_test.go\tFunction TestHooks missing the call to method parallel'

fixture twobuild
tagged_test cmd/dispatch/two_builds_test.go 'twobuild && testhooks' TestTwoBuilds
count twobuild
expect twobuild 3 $'paralleltest\tcmd/dispatch/two_builds_test.go\tFunction TestTwoBuilds missing the call to method parallel'

fixture helper
printf '//go:build testhooks\n\npackage dispatch\n\nfunc helper() {}\n' >"$repo/packages/envoy/cmd/dispatch/helper_test.go"
printf '//go:build twobuild && testhooks\n\npackage dispatch\n\nvar _ = helper\n' >"$repo/packages/envoy/cmd/dispatch/two_builds_helper_test.go"
count helper
expect helper 3 $'unused\tcmd/dispatch/helper_test.go\tfunc helper is unused'

fixture unread
tagged_test cmd/dispatch/memory_test.go 'memory && testhooks' TestMemory
count unread
expect unread 0 'Not read at the head: 1 of 5 files (lint-unread-head.txt), by build line: 1: memory && testhooks.' 'Files that this change touches and that were not read: cmd/dispatch/memory_test.go'

fixture no-tags
sed -i '/^var golangciTags/d' "$repo/tools/quality/internal/tools/golangci.go"
count no-tags
expect no-tags 4 'names no build tags for packages/envoy'

exit "$failed"
