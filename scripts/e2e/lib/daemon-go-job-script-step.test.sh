#!/usr/bin/env bash
set -euo pipefail

lib=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)
# shellcheck source-path=SCRIPTDIR source=daemon-go-job-fakes.sh
. "$lib/daemon-go-job-fakes.sh"
daemon_go_fakes daemon-go-job-script-step
daemon_go_psql
daemon_go_origin

build() {
  build_status=0
  (
    # shellcheck source=/dev/null
    . "$lib/daemon-go-job-run.sh"
    daemon_go_build_dispatch DISPATCH_BIN "$1" "file://$origin" "$2"
  ) >"$2.out" 2>"$2.err" || build_status=$?
}
: >"$FAKE_CALLS/go"
build "$first" "$scratch/build"
expect 'a build of a commit behind the tip: it succeeds' "$build_status" 0
expect 'a build of a commit behind the tip: the binary is the build of that commit' \
  "$(cat "$scratch/build/bin/DISPATCH_BIN")" 'package main // the first commit'
expect 'a build: it prints the binary'"'"'s SHA-256' "$(cat "$scratch/build.out")" \
  "$(sha256sum <"$scratch/build/bin/DISPATCH_BIN" | cut -d ' ' -f1)"
go_call=$(cat "$FAKE_CALLS/go")
for part in 'build' '-tags testhooks' './cmd/dispatch' 'GOTOOLCHAIN=auto'; do
  expect "a build: Go's command names $part" "$([[ " $go_call " == *" $part "* ]] && echo named || echo 'not named')" named
done
expect "a build: Go runs in the commit's packages/envoy" "$([[ $go_call =~ ^-C\ [^\ ]+/packages/envoy\  ]] && echo there || echo elsewhere)" there
build 0123456789abcdef0123456789abcdef01234567 "$scratch/missing"
expect 'a build of a commit the origin lacks: it fails' "$([ "$build_status" -ne 0 ] && echo failed || echo succeeded)" failed
expect 'a build of a commit the origin lacks: the error names the commit' \
  "$(grep -q -- 0123456789abcdef0123456789abcdef01234567 "$scratch/missing.err" && echo named || echo 'not named')" named
expect 'a build of a commit the origin lacks: no binary' "$([ -e "$scratch/missing/bin/DISPATCH_BIN" ] && echo present || echo absent)" absent

tree=$scratch/tree
mkdir -p "$tree/scripts/e2e" "$scratch/failing-tar"
cat >"$tree/scripts/e2e/pass.sh" <<'BASH'
#!/usr/bin/env bash
echo "DATABASE_URL=$DATABASE_URL"
echo "TMPDIR=$TMPDIR"
echo "RECEIPTS=$LEGION_E2E_CASE_RECEIPTS"
echo "DISPATCH_BIN=${DISPATCH_BIN-unset}"
echo "DISPATCH_TEST_DATABASE_URL=${DISPATCH_TEST_DATABASE_URL-unset}"
echo "GOTOOLCHAIN=$GOTOOLCHAIN"
echo kept >"$TMPDIR/kept.txt"
printf '%s\n' the-first-case the-second-case >>"$LEGION_E2E_CASE_RECEIPTS"
echo 'a line on stderr' >&2
BASH
cat >"$tree/scripts/e2e/fail.sh" <<'BASH'
#!/usr/bin/env bash
echo "TMPDIR=$TMPDIR"
printf '%s\n' the-first-case the-second-case >>"$LEGION_E2E_CASE_RECEIPTS"
echo "FAIL the-first-case: a reason"
exit 1
BASH
cat >"$tree/scripts/e2e/unready.sh" <<'BASH'
#!/usr/bin/env bash
touch "$TMPDIR/ran"
BASH
cat >"$tree/scripts/e2e/silent.sh" <<'BASH'
#!/usr/bin/env bash
echo 'it ran nothing and says all is well'
BASH
cat >"$tree/scripts/e2e/subset.sh" <<'BASH'
#!/usr/bin/env bash
printf '%s\n' the-first-case >>"$LEGION_E2E_CASE_RECEIPTS"
BASH
cat >"$tree/scripts/e2e/stray.sh" <<'BASH'
#!/usr/bin/env bash
printf '%s\n' the-first-case the-second-case the-third-case >>"$LEGION_E2E_CASE_RECEIPTS"
BASH
cat >"$scratch/failing-tar/tar" <<'BASH'
#!/usr/bin/env bash
previous=''
for arg in "$@"; do
  [ "$previous" != -czf ] || printf 'part of an archive' >"$arg"
  previous=$arg
done
exit 1
BASH
chmod +x "$scratch/failing-tar/tar"
dsn='postgres://postgres:ci@localhost:5432/postgres?sslmode=disable'
cases='["the-first-case","the-second-case"]'
step_run() {
  local n=$1 script=$2 tool_list=$3 case_list=$4 first_on_path=${5:-}
  mkdir -p "$scratch/out/artifacts"
  (
    cd "$tree"
    # shellcheck source=/dev/null
    . "$lib/daemon-go-job-run.sh"
    export DISPATCH_TEST_DATABASE_URL=$dsn
    [ -z "$first_on_path" ] || PATH=$first_on_path:$PATH
    status='' returned=0
    daemon_go_script_step "$n" "$(jq -cn --arg script "scripts/e2e/$script" --argjson tools "$tool_list" \
      --argjson cases "$case_list" '{script:$script, tests:[$script], tools:$tools, cases:$cases}')" \
      "$dsn" "$scratch/s" "$scratch/out" "$PATH" DISPATCH_BIN=/built/envoy-dispatch || returned=$?
    printf '%s\n' "$status" >"$scratch/out/step-$n.status"
    printf '%s\n' "$returned" >"$scratch/out/step-$n.returned"
  ) >"$scratch/out/step-$n.runner" 2>&1 || echo "runner exit $?" >>"$scratch/out/step-$n.status"
}
step_tmp() { sed -n 's/^TMPDIR=//p' "$scratch/out/step-$1.log"; }
result_of() {
  local name result count
  IFS=$'\t' read -r name result _ count <"$scratch/out/step-$1.verdict"
  if [[ $count =~ ^[0-9]+$ ]] && ((10#$count == 0)); then count=none; else count="count $count"; fi
  printf '%s %s %s' "$name" "$result" "$count"
}
: >"$FAKE_CALLS/psql"
step_run 2 pass.sh '["bash","jq"]' "$cases"
expect 'a passing script: its status' "$(cat "$scratch/out/step-2.status")" 0
expect 'a passing script: its result names the script, PASS and no skipped subtest' "$(result_of 2)" 'scripts/e2e/pass.sh PASS none'
expect 'a script step: the runner makes a database for that step on the primary server' \
  "$(grep -F -- "$dsn" "$FAKE_CALLS/psql" | grep -c 'script_step_2' || true)" 1
expect 'a script step: DATABASE_URL names that database on the primary server' \
  "$(grep -c '^DATABASE_URL=postgres://postgres:ci@localhost:5432/script_step_2?sslmode=disable$' "$scratch/out/step-2.log")" 1
expect 'a script step: TMPDIR is a directory on the Job disk the runner was given' \
  "$(tmp=$(step_tmp 2) && [[ $tmp == "$scratch/s/"* && -d $tmp ]] && echo there || echo elsewhere)" there
expect 'a script step: each build is in its environment' "$(grep -c '^DISPATCH_BIN=/built/envoy-dispatch$' "$scratch/out/step-2.log")" 1
expect "a script step: the Go tests' database is not" "$(grep -c '^DISPATCH_TEST_DATABASE_URL=unset$' "$scratch/out/step-2.log")" 1
expect 'a script step: Go stays the release the tree pins' "$(grep -c '^GOTOOLCHAIN=local$' "$scratch/out/step-2.log")" 1
expect 'a script step: its log holds its stderr' "$(grep -c '^a line on stderr$' "$scratch/out/step-2.log")" 1
expect 'a script step: its evidence archive holds what it left in TMPDIR' \
  "$(tar -xOzf "$scratch/out/artifacts/step-2/evidence.tgz" ./kept.txt)" kept

step_run 3 fail.sh '["bash"]' "$cases"
expect 'a failing script: its status' "$(cat "$scratch/out/step-3.status")" 1
expect 'a failing script: its result names the script, FAIL and no skipped subtest' "$(result_of 3)" 'scripts/e2e/fail.sh FAIL none'
expect 'a failing script: its log holds its failure' "$(grep -c '^FAIL the-first-case: a reason$' "$scratch/out/step-3.log")" 1
expect 'two script steps: each has a TMPDIR of its own on the Job disk, neither inside the other' \
  "$(a=$(step_tmp 2) b=$(step_tmp 3) && [[ $b == "$scratch/s/"* && -d $b && $a != "$b" && $a/ != "$b"/* && $b/ != "$a"/* ]] && echo distinct || echo shared)" distinct
expect "a failing script: its evidence archive does not hold another step's files" \
  "$(tar -tzf "$scratch/out/artifacts/step-3/evidence.tgz" | grep -c 'kept.txt' || true)" 0

step_run 4 unready.sh '["bash","no-such-tool-a","no-such-tool-b"]' "$cases"
expect 'a script whose tools are missing: its status' "$(cat "$scratch/out/step-4.status")" 127
expect 'a script whose tools are missing: its result names the script, FAIL and no skipped subtest' "$(result_of 4)" 'scripts/e2e/unready.sh FAIL none'
expect 'a script whose tools are missing: its log names each one' \
  "$(grep -c -e no-such-tool-a "$scratch/out/step-4.log" || true) $(grep -c -e no-such-tool-b "$scratch/out/step-4.log" || true)" '1 1'
expect 'a script whose tools are missing: it does not run' \
  "$(find "$scratch/s" -name ran | wc -l)" 0
expect 'a script whose tools are missing: no database is made for it' "$(grep -c script_step_4 "$FAKE_CALLS/psql" || true)" 0

step_run 5 pass.sh '["bash"]' "$cases" "$scratch/failing-tar"
expect 'a script whose evidence cannot be archived: it still passes' "$(cat "$scratch/out/step-5.status")" 0
expect 'a script whose evidence cannot be archived: no file is left for its evidence, not even part of an archive' \
  "$(find "$scratch/out/artifacts/step-5" -type f 2>/dev/null | wc -l)" 0

named() { grep -c -e "$2" "$scratch/out/step-$1.log" || true; }
named_too() { grep -c -e "$2" "$scratch/out/step-$1.stderr.log" || true; }
returned() { cat "$scratch/out/step-$1.returned"; }
step_run 6 silent.sh '["bash"]' "$cases"
expect 'a script that exits 0 having reported no case: the step has no verdict' "$(returned 6)" 3
expect 'a script that exits 0 having reported no case: its log names each case it did not report' \
  "$(named 6 the-first-case) $(named 6 the-second-case)" '1 1'
expect 'a script that exits 0 having reported no case: its error log names them too' \
  "$(named_too 6 the-first-case) $(named_too 6 the-second-case)" '1 1'
expect 'a script that exits 0 having reported no case: the step reports no result' \
  "$([ -e "$scratch/out/step-6.verdict" ] && echo reported || echo none)" none

step_run 7 subset.sh '["bash"]' "$cases"
expect 'a script that reports some of its cases: the step has no verdict' "$(returned 7)" 3
expect 'a script that reports some of its cases: its log names the case it did not report' "$(named 7 the-second-case)" 1
expect 'a script that reports some of its cases: its log does not name the case it reported' "$(named 7 the-first-case)" 0

step_run 8 stray.sh '["bash"]' "$cases"
expect 'a script that reports a case its doc does not declare: the step has no verdict' "$(returned 8)" 3
expect 'a script that reports a case its doc does not declare: its log names that case' "$(named 8 the-third-case)" 1

step_run 9 pass.sh '["bash"]' '[]'
expect 'a step whose configuration declares no case: the step has no verdict' "$(returned 9)" 3
expect 'a step whose configuration declares no case: its log says so' "$(named 9 'declares no case')" 1
expect 'a step whose configuration declares no case: the script does not run' \
  "$(named 9 '^DATABASE_URL=') $(grep -c script_step_9 "$FAKE_CALLS/psql" || true)" '0 0'
expect 'a script step: its receipts file is outside the TMPDIR it may remove when it passes' \
  "$(tmp=$(step_tmp 2) && receipts=$(sed -n 's/^RECEIPTS=//p' "$scratch/out/step-2.log") &&
    [[ -n $receipts && $receipts != "$tmp"/* ]] && echo outside || echo inside)" outside

exit "$failed"
