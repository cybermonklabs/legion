#!/usr/bin/env bash
# Run the real-process proofs of the rows a caller may not read on a loopback PostgreSQL server
# with pgvector:
#   LEGION_TEST_PG_DSN=... bash scripts/e2e/dispatch-unreadable-rows.sh
# DISPATCH_BIN and ISSUER_BIN replace this checkout's builds. BASE_COMMIT overrides the base
# commit, main's 78952305fa53e362428d52dd6c10fb45f64dd262, and BASE_BIN replaces its build, which
# must be that commit's: the script takes the commit's tree either way. It also builds the
# checkout's merge base with main, which it reads from origin, so HEAD must be on origin and must
# not be its own merge base with main. Needs Go, Python 3, libpq, Git and tar. No container or
# credential is needed. The last line is the verdict.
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

# fail names the step and its refusal before the trap writes the final verdict.
fail() { printf 'FAIL %s: %s\n' "$stage" "$*" >&2; exit 1; }

# finish removes the builds and keeps the test logs and the answer files on a failure.
finish() {
  local status=$1
  trap - EXIT
  if [ -n "$work" ]; then
    if run_passed "$status"; then
      rm -rf -- "$work" || status=1
      [ "$status" -ne 0 ] || work=''
    else
      rm -rf -- "${work:?}/bin" "$work/base" "$work/merge-base" "$work/merge-base.git" "$work/tmp" || true
    fi
  fi
  run_verdict "$status" \
    "dispatch unreadable rows e2e: PASS in $((SECONDS - started))s: TestUnreadableRowsLive and TestUnreadableRowsLiveTester passed, and the head's readers answered as the base's and the merge base's" \
    "dispatch unreadable rows e2e: FAIL at $stage after $((SECONDS - started))s${work:+ (logs: $work)}"
}
trap 'finish "$?"' EXIT

dsn=${LEGION_TEST_PG_DSN:-}
dispatch_bin=${DISPATCH_BIN:-}
base_bin=${BASE_BIN:-}
base_commit=${BASE_COMMIT:-78952305fa53e362428d52dd6c10fb45f64dd262}
issuer_bin=${ISSUER_BIN:-}

tester=TestUnreadableRowsLiveTester
# The base commit's and the merge base's trees hold no copy of the tester's test, so its runs
# there take this checkout's: every file of it, since it spans several.
tester_files=()
for file in "$root"/packages/envoy/cmd/dispatch/unreadable_rows_tester*_e2e_test.go; do
  if [ -f "$file" ]; then tester_files+=("${file#"$root"/}"); fi
done
[ "${#tester_files[@]}" -gt 0 ] || fail "found no unreadable_rows_tester*_e2e_test.go in $root/packages/envoy/cmd/dispatch"
# The tester's subtests that write a reader's answers. Run alone they send no request for a row
# its caller may not read, so the base commit's build must answer them as the head's does.
readers=(reader result-readers kept-readers approve-readers)
# The tester's subtests the head's merge base with main must answer as the head does: short-readers,
# and index, GET /api/v1's body, whose words main changes after the base commit.
merge_base_readers=(short-readers index)

# The child test gets only its own Dispatch, Envoy and NATS settings. The loopback check must
# also see the same libpq host inputs as the test that connects to it.
mapfile -t inherited < <(compgen -e)
for name in "${inherited[@]}"; do
  case "$name" in
    DISPATCH_* | ENVOY_* | NATS_* | SERVED_ADDRESSES_E2E_* | PGHOSTADDR | PGSERVICE | PGSERVICEFILE) unset "$name" ;;
  esac
done

# require_executable fails unless the override named $1, when set to $2, is an executable file.
require_executable() {
  if [ -n "$2" ] && { [ ! -f "$2" ] || [ ! -x "$2" ]; }; then
    fail "$1 names $2, which is not an executable file"
  fi
}
require_executable DISPATCH_BIN "$dispatch_bin"
require_executable BASE_BIN "$base_bin"
require_executable ISSUER_BIN "$issuer_bin"
[ -n "$dsn" ] || fail 'LEGION_TEST_PG_DSN must name a loopback PostgreSQL server with pgvector'
for tool in go python3 git tar; do
  command -v "$tool" >/dev/null || fail "$tool is not on PATH"
done
db_host=''
require_loopback_dsn db_host LEGION_TEST_PG_DSN "$dsn" 'the test makes and drops databases there' || fail "$db_host"

# absolute_bin resolves a validated override before go -C changes the test's directory.
absolute_bin() { printf '%s/%s\n' "$(cd -- "$(dirname -- "$1")" && pwd)" "$(basename -- "$1")"; }

work=$(mktemp -d "${TMPDIR:-/tmp}/dispatch-unreadable-rows.XXXXXXXX")
work=$(cd "$work" && pwd)
mkdir -p "$work/bin" "$work/tmp" "$work/out"
stage='base commit'
if ! base_sha=$(git -C "$root" rev-parse --verify --end-of-options "$base_commit^{commit}" 2>/dev/null); then
  [[ $base_commit =~ ^[0-9a-f]{40}$ ]] || fail "BASE_COMMIT '$base_commit' does not name a local commit or a full SHA"
  fetch_base_commit "$root" "$base_commit" || fail "could not fetch $base_commit from origin"
  base_sha=$base_commit
fi
printf 'Base commit: %s\n' "$base_sha"

stage='merge base'
head=$(git -C "$root" rev-parse HEAD) || fail 'could not read HEAD'
merge_base=$(merge_base_with_main "$root" "$head" "$work") ||
  fail "git could not read the merge base of main and $head from origin, which must hold $head"
[ "$merge_base" != "$head" ] || fail "$head is its own merge base with main; run the proof at a branch head"
fetch_base_commit "$root" "$merge_base" || fail "could not fetch $merge_base from origin"
printf 'Merge base with main: %s\n' "$merge_base"

# take_tree DIR SHA writes commit SHA's tree into DIR, with this checkout's copy of the tester's
# test.
take_tree() {
  mkdir -p "$1"
  (set -o pipefail; git -C "$root" archive "$2" | tar -x -C "$1") || fail "could not take the tree of $2"
  local file
  for file in "${tester_files[@]}"; do
    cp -- "$root/$file" "$1/$file" || fail "could not copy $file into the tree of $2"
  done
}

stage=build
if [ -z "$dispatch_bin" ]; then
  dispatch_bin=$work/bin/envoy-dispatch
  go -C "$root/packages/envoy" build -tags testhooks -o "$dispatch_bin" ./cmd/dispatch || fail "the head's ./cmd/dispatch did not build"
else
  dispatch_bin=$(absolute_bin "$dispatch_bin")
fi
if [ -z "$issuer_bin" ]; then
  issuer_bin=$work/bin/dev-oidc-issuer
  go -C "$root/packages/envoy" build -o "$issuer_bin" ./cmd/dev-oidc-issuer || fail './cmd/dev-oidc-issuer did not build'
else
  issuer_bin=$(absolute_bin "$issuer_bin")
fi
take_tree "$work/base" "$base_sha"
if [ -z "$base_bin" ]; then
  base_bin=$work/bin/envoy-dispatch-base
  go -C "$work/base/packages/envoy" build -tags testhooks -o "$base_bin" ./cmd/dispatch || fail "the base commit's ./cmd/dispatch did not build"
else
  base_bin=$(absolute_bin "$base_bin")
fi
take_tree "$work/merge-base" "$merge_base"
merge_base_bin=$work/bin/envoy-dispatch-merge-base
go -C "$work/merge-base/packages/envoy" build -tags testhooks -o "$merge_base_bin" ./cmd/dispatch || fail "the merge base's ./cmd/dispatch did not build"

# live NAME TREE BIN RUN TEST... runs go test's -run RUN in TREE's packages/envoy against the
# envoy-dispatch BIN, logs it to $work/NAME.log, and has the tester's test write its reader and
# index files to $work/out/NAME.jsonl and $work/out/NAME-index.json. It fails unless each TEST
# printed its own --- PASS line: a test through go_tests_passed, and a subtest, named by its whole
# path, on the line go test -v indents under its test's. go test passes a -run whose subtest
# pattern matches no subtest, having run none.
live() {
  local name=$1 tree=$2 bin=$3 run=$4 test missing status=0 tests=()
  shift 4
  local log=$work/$name.log
  (set -o pipefail
    DISPATCH_TEST_DATABASE_URL="$dsn" \
      SERVED_ADDRESSES_E2E_DISPATCH_BIN="$bin" \
      SERVED_ADDRESSES_E2E_BASE_BIN="$base_bin" \
      SERVED_ADDRESSES_E2E_MERGE_BASE_BIN="$merge_base_bin" \
      SERVED_ADDRESSES_E2E_ISSUER_BIN="$issuer_bin" \
      UNREADABLE_ROWS_READER_OUT="$work/out/$name.jsonl" \
      UNREADABLE_ROWS_INDEX_OUT="$work/out/$name-index.json" \
      TMPDIR="$work/tmp" \
      go -C "$tree/packages/envoy" test -tags e2e -count=1 -v -run "$run" ./cmd/dispatch 2>&1 | tee "$log"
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

# One go test runs both tests, so a build that fails one still runs the other.
stage="the head's tests"
live head "$root" "$dispatch_bin" "^(TestUnreadableRowsLive|$tester)\$" TestUnreadableRowsLive "$tester"

readers_run="^$tester\$/^($(IFS='|'; echo "${readers[*]}"))\$"
stage='the readers at the head'
live readers-head "$root" "$dispatch_bin" "$readers_run" "$tester" "${readers[@]/#/$tester/}"
stage='the readers at the base commit'
live readers-base "$work/base" "$base_bin" "$readers_run" "$tester" "${readers[@]/#/$tester/}"
stage="the readers' answers"
diff -- "$work/out/readers-base.jsonl" "$work/out/readers-head.jsonl" ||
  fail "the head's reader file is not the base commit's (diff above: < base commit, > head)"

merge_base_run="^$tester\$/^($(IFS='|'; echo "${merge_base_readers[*]}"))\$"
stage='short-readers and index at the head'
live short-index-head "$root" "$dispatch_bin" "$merge_base_run" "$tester" "${merge_base_readers[@]/#/$tester/}"
stage='short-readers and index at the merge base'
live short-index-merge-base "$work/merge-base" "$merge_base_bin" "$merge_base_run" "$tester" "${merge_base_readers[@]/#/$tester/}"
stage="the merge base's answers"
diff -- "$work/out/short-index-merge-base.jsonl" "$work/out/short-index-head.jsonl" ||
  fail "the head's short-readers file is not the merge base's (diff above: < merge base, > head)"
cmp -- "$work/out/short-index-merge-base-index.json" "$work/out/short-index-head-index.json" ||
  fail "the head's GET /api/v1 body is not the merge base's"
run_end
