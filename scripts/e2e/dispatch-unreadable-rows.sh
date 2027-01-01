#!/usr/bin/env bash
set -eu

root=$(cd "$(dirname "$0")/../.." && pwd)
started=$SECONDS
stage=prerequisites
work=''

# shellcheck source-path=SCRIPTDIR source=lib/run-verdict.sh
. "$root/scripts/e2e/lib/run-verdict.sh"
# shellcheck source-path=SCRIPTDIR source=lib/loopback-dsn.sh
. "$root/scripts/e2e/lib/loopback-dsn.sh"
# shellcheck source-path=SCRIPTDIR source=lib/merge-base.sh
. "$root/scripts/e2e/lib/merge-base.sh"
# shellcheck source-path=SCRIPTDIR source=lib/go-tests-passed.sh
. "$root/scripts/e2e/lib/go-tests-passed.sh"
# shellcheck source-path=SCRIPTDIR source=lib/nats-server.sh
. "$root/scripts/e2e/lib/nats-server.sh"

fail() { printf 'FAIL %s: %s\n' "$stage" "$*" >&2; exit 1; }

finish() {
  local status=$1
  trap - EXIT
  if [ -n "$work" ]; then
    if run_passed "$status"; then
      rm -rf -- "$work" || status=1
      [ "$status" -ne 0 ] || work=''
    else
      rm -rf -- "${work:?}/bin" "$work/merge-base" "$work/merge-base.git" "$work/tmp" || true
    fi
  fi
  run_verdict "$status" \
    "dispatch unreadable rows e2e: PASS in $((SECONDS - started))s: TestUnreadableRowsLive and TestUnreadableRowsLiveTester passed, and the head's readers answered as the merge base's" \
    "dispatch unreadable rows e2e: FAIL at $stage after $((SECONDS - started))s${work:+ (logs: $work)}"
}
trap 'finish "$?"' EXIT

dsn=${LEGION_TEST_PG_DSN:-}
dispatch_bin=${DISPATCH_BIN:-}
hooked_bin=${DISPATCH_HOOKED_BIN:-}

tester=TestUnreadableRowsLiveTester
tester_files=()
for file in "$root"/packages/envoy/cmd/dispatchd/unreadable_rows_tester*_e2e_test.go; do
  if [ -f "$file" ]; then tester_files+=("${file#"$root"/}"); fi
done
[ "${#tester_files[@]}" -gt 0 ] || fail "found no unreadable_rows_tester*_e2e_test.go in $root/packages/envoy/cmd/dispatchd"
readers=(reader result-readers kept-readers approve-readers short-readers index)

mapfile -t inherited < <(compgen -e)
for name in "${inherited[@]}"; do
  case "$name" in
    DISPATCH_* | ENVOY_* | NATS_* | UNREADABLE_ROWS_* | PGHOSTADDR | PGSERVICE | PGSERVICEFILE) unset "$name" ;;
  esac
done

require_executable() {
  if [ -n "$2" ] && { [ ! -f "$2" ] || [ ! -x "$2" ]; }; then
    fail "$1 names $2, which is not an executable file"
  fi
}
require_executable DISPATCH_BIN "$dispatch_bin"
require_executable DISPATCH_HOOKED_BIN "$hooked_bin"
[ "${dispatch_bin:+set}" = "${hooked_bin:+set}" ] ||
  fail 'DISPATCH_BIN and DISPATCH_HOOKED_BIN name the two builds of one source, without and with -tags testhooks: set both or neither'
[ -n "$dsn" ] || fail 'LEGION_TEST_PG_DSN must name a loopback PostgreSQL server with pgvector'
for tool in go python3 git tar; do
  command -v "$tool" >/dev/null || fail "$tool is not on PATH"
done
db_host=''
require_loopback_dsn db_host LEGION_TEST_PG_DSN "$dsn" 'the test makes and drops databases there' || fail "$db_host"

absolute_bin() { printf '%s/%s\n' "$(cd -- "$(dirname -- "$1")" && pwd)" "$(basename -- "$1")"; }

work=$(mktemp -d "${TMPDIR:-/tmp}/dispatch-unreadable-rows.XXXXXXXX")
work=$(cd "$work" && pwd)
mkdir -p "$work/bin" "$work/tmp" "$work/out"
stage='merge base'
head=$(git -C "$root" rev-parse HEAD) || fail 'could not read HEAD'
merge_base=$(merge_base_with_main "$root" "$head" "$work") ||
  fail "git could not read the merge base of main and $head from origin, which must hold $head"
[ "$merge_base" != "$head" ] || fail "$head is its own merge base with main; run the proof at a branch head"
fetch_base_commit "$root" "$merge_base" || fail "could not fetch $merge_base from origin"
printf 'Merge base with main: %s\n' "$merge_base"

take_tree() {
  mkdir -p "$1"
  (set -o pipefail; git -C "$root" archive "$2" | tar -x -C "$1") || fail "could not take the tree of $2"
  local file server=packages/envoy/cmd/dispatchd
  [ -d "$1/packages/envoy/cmd/dispatchd" ] || server=packages/envoy/cmd/dispatch
  for file in "${tester_files[@]}"; do
    cp -- "$root/$file" "$1/$server/${file##*/}" || fail "could not copy $file into the tree of $2"
  done
}

stage=build
if [ -z "$dispatch_bin" ]; then
  dispatch_bin=$work/bin/envoy-dispatch
  go -C "$root/packages/envoy" build -o "$dispatch_bin" ./cmd/dispatchd || fail "the head's ./cmd/dispatchd did not build"
  hooked_bin=$work/bin/envoy-dispatch-hooked
  go -C "$root/packages/envoy" build -tags testhooks -o "$hooked_bin" ./cmd/dispatchd || fail "the head's ./cmd/dispatchd did not build with -tags testhooks"
else
  dispatch_bin=$(absolute_bin "$dispatch_bin")
  hooked_bin=$(absolute_bin "$hooked_bin")
fi
take_tree "$work/merge-base" "$merge_base"
merge_base_bin=$work/bin/envoy-dispatch-merge-base
pkg=./cmd/dispatchd
[ -d "$work/merge-base/packages/envoy/cmd/dispatchd" ] || pkg=./cmd/dispatch
go -C "$work/merge-base/packages/envoy" build -o "$merge_base_bin" "$pkg" || fail "the merge base's $pkg did not build"

live() {
  local name=$1 tree=$2 bin=$3 run=$4 test missing status=0 tests=() pkg=./cmd/dispatchd
  shift 4
  [ -d "$tree/packages/envoy/cmd/dispatchd" ] || pkg=./cmd/dispatch
  local log=$work/$name.log
  (set -o pipefail
    DISPATCH_TEST_DATABASE_URL="$dsn" \
      DISPATCH_TEST_HEAD_BIN="$bin" \
      DISPATCH_TEST_HOOKED_BIN="$hooked_bin" \
      DISPATCH_TEST_BASE_BIN="$merge_base_bin" \
      UNREADABLE_ROWS_READER_OUT="$work/out/$name.jsonl" \
      UNREADABLE_ROWS_INDEX_OUT="$work/out/$name-index.json" \
      TMPDIR="$work/tmp" \
      go -C "$tree/packages/envoy" test $(nats_server_stamp "$tree/packages/envoy") -tags e2e,testhooks -count=1 -v -run "$run" -skip '' "$pkg" 2>&1 | tee "$log"
  ) || status=$?
  for test in "$@"; do
    [[ $test == */* ]] || tests+=("$test")
  done
  missing=$(go_tests_passed "$log" "${tests[@]}") || true
  for test in "$@"; do
    [[ $test != */* ]] || grep -qF -- "    --- PASS: $test (" "$log" || missing+="${missing:+ }$test"
  done
  [ -z "$missing" ] || fail "$missing printed no --- PASS line (go test exited $status)"
  [ "$status" -eq 0 ] || fail "go test or its log writer exited $status"
}

stage="the head's tests"
live head "$root" "$dispatch_bin" "^(TestUnreadableRowsLive|$tester)\$" \
  TestUnreadableRowsLive "$tester" \
  TestUnreadableRowsLive/conversation-rule \
  TestUnreadableRowsLive/hidden-rows \
  TestUnreadableRowsLive/admitted-rows \
  TestUnreadableRowsLive/readable-rows \
  TestUnreadableRowsLive/v1-index \
  TestUnreadableRowsLive/delegated-resolutions \
  TestUnreadableRowsLive/restricted-retractions \
  TestUnreadableRowsLive/conversation-retractions

readers_run="^$tester\$/^($(IFS='|'; echo "${readers[*]}"))\$"
stage='the readers at the head'
live readers-head "$root" "$dispatch_bin" "$readers_run" "$tester" "${readers[@]/#/$tester/}"
stage='the readers at the merge base'
live readers-merge-base "$work/merge-base" "$merge_base_bin" "$readers_run" "$tester" "${readers[@]/#/$tester/}"
stage="the merge base's answers"
diff -- "$work/out/readers-merge-base.jsonl" "$work/out/readers-head.jsonl" ||
  fail "the head's reader file is not the merge base's (diff above: < merge base, > head)"
cmp -- "$work/out/readers-merge-base-index.json" "$work/out/readers-head-index.json" ||
  fail "the head's GET /api/v1 body is not the merge base's"
run_end
