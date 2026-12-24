#!/usr/bin/env bash
# tests/cpage-test.sh [tools dir]: c-page's awaited-save inventory, in <tools dir>'s
# inputs/step2-m9/page/cpagefz.sh and analyze/cpage.sh (default: this script's parent), on files
# alone. cpagefz.sh runs at a root and a second tree of one empty commit each, with bun, go and
# PostgreSQL's tools stubbed (each call kept, in order); the inventory's stub answers as bun 1.4.4
# does for the measuring branch's AwaitedSaveInventory block, passing (3 tests) or with one failing.
#   first     a passing inventory: the log's PASS line names 3 tests, the frozen head and the root's
#             commit; bun install ran at the root, then test:harness of AwaitedSaveInventory alone,
#             once, and only then PostgreSQL and the first server build;
#   stops     a failing inventory: its FAIL line, the failing test in the log, CPF-FAILED, exit 1,
#             and nothing ran after the inventory (no PostgreSQL, no build);
#   refused   analyze/cpage.sh over a log with the FAIL line and a log with readings but no
#             inventory line: an INVENTORY-REFUSED line for each, exit 1, and no verdict or reading
#             of either Job's act;
#   read      analyze/cpage.sh over a log with the PASS line beside the one without: its INVENTORY
#             line, and the analyzer's verdicts of its act (pass), none of the other's, exit 1; the
#             PASS log alone: exit 0.
# Prints PASS or each FAIL; exits non-zero on any.
set -uo pipefail
here=$(cd "$(dirname "$0")" && pwd)
tools=$(cd "${1:-$(dirname "$here")}" && pwd)
T=$(mktemp -d)
fails=()
f() { fails+=("$*"); }
g() { /usr/bin/git -C "$1" -c user.name=t -c user.email=t "${@:2}"; }
FH=0123456789abcdef0123456789abcdef01234567
mkdir -p "$T/tmp" "$T/head/packages/dispatch" "$T/head/packages/envoy" "$T/base/packages/envoy/internal/dispatch/store/migrations"
: > "$T/base/packages/envoy/internal/dispatch/store/migrations/20261222060014_t.up.sql"
for r in head base; do
  g "$T/$r" init -q && g "$T/$r" commit -q --allow-empty -m "$r"
done
H=$(g "$T/head" rev-parse HEAD) B=$(g "$T/base" rev-parse HEAD)

# cpagefz.sh puts PostgreSQL 18's bin first on PATH, so every tool is stubbed as an exported
# function, which bash runs before any file on PATH.
called() { echo "${PWD#"$CPT_ROOT"/} $(printf '[%s]' "$@")" >> "$CPT_TRACE"; }
bun() {
  called bun "$@"
  case $1 in
    --version) echo 1.4.4 ;;
    run)
      [ "$2" = test:harness ] || return 0
      echo 'bun test v1.4.4 (38afee6c8) 4x PARALLEL'
      if [ "$CPT_INVENTORY" = pass ]; then
        printf '%s\n' '' ' --seed=1253312398' ' 3 pass' ' 1 filtered out' ' 0 fail' ' 8 expect() calls' 'Ran 3 tests across 1 file. [45.06s]'
        return 0
      fi
      printf '%s\n' '' 'e2e/__tests__/awaited-saves.test.ts:' 'error: expect(received).toEqual(expected)' '' \
        '      at <anonymous> (e2e/__tests__/awaited-saves.test.ts:1158:20)' \
        '(fail) AwaitedSaveInventory > every write site reachable from today'"'"'s page or the new page is classified [1.00ms]' \
        '' ' 2 pass' ' 1 filtered out' ' 1 fail' ' 7 expect() calls' 'Ran 3 tests across 1 file. [45.06s]' \
        'error: script "test:harness" exited with code 1'
      return 1
      ;;
  esac
}
go() {
  called go "$@"
  case $1 in
    version) echo 'go version stub' ;;
    build) : > "$3" ;;
  esac
}
initdb() { called initdb "$@"; }
pg_ctl() { called pg_ctl "$@"; }
psql() {
  called psql "$@"
  echo stub
}
postgres() { echo 'postgres (stub)'; }
export -f called bun go initdb pg_ctl psql postgres
run() { # run <name> <pass|fail>: cpagefz.sh at the root, its log in $T/<name>.log and its calls in $T/<name>.trace
  (cd "$T/head" && env CPT_ROOT="$T" CPT_TRACE="$T/$1.trace" CPT_INVENTORY="$2" TMPDIR="$T/tmp" HEAD_SHA="$H" BASE_SHA="$B" \
    FROZEN_HEAD="$FH" PLAN='row|r|head' POOL_IDLE=production RT_SECOND_ROOT="$T/base" \
    bash "$tools/inputs/step2-m9/page/cpagefz.sh") > "$T/$1.log" 2>&1
}
INVENTORY='head/packages/dispatch [bun][run][test:harness][e2e/__tests__/awaited-saves.test.ts][-t][^AwaitedSaveInventory ]'
at() { grep -n -m1 -F -- "$2" "$1" | cut -d: -f1; } # at <trace> <call>: the call's first line number

# ---- first
run first pass
grep -qxF "CPF-AWAITED-SAVE-INVENTORY PASS 3 tests frozen_head=$FH measuring=$H" "$T/first.log" ||
  f "first: no PASS line naming 3 tests, the frozen head and the root's commit: $(grep -m1 'AWAITED-SAVE-INVENTORY' "$T/first.log")"
[ "$(grep -cxF -- "$INVENTORY" "$T/first.trace")" = 1 ] || f "first: the inventory ran $(grep -cxF -- "$INVENTORY" "$T/first.trace") times as test:harness of AwaitedSaveInventory alone, want once"
install=$(at "$T/first.trace" 'head [bun][install][--frozen-lockfile]') inventory=$(at "$T/first.trace" "$INVENTORY")
postgres=$(at "$T/first.trace" '[initdb]') build=$(at "$T/first.trace" '[go][build]')
[ -n "$install" ] && [ -n "$inventory" ] && [ -n "$postgres" ] && [ -n "$build" ] &&
  [ "$install" -lt "$inventory" ] && [ "$inventory" -lt "$postgres" ] && [ "$inventory" -lt "$build" ] ||
  f "first: the calls are not bun install, the inventory, then PostgreSQL and the first build (trace lines ${install:-none}, ${inventory:-none}, ${postgres:-none}, ${build:-none})"

# ---- stops
run stops fail
rc=$?
[ "$rc" = 1 ] || f "stops: exit $rc, want 1"
grep -qxF "CPF-AWAITED-SAVE-INVENTORY FAIL exit=1 passed=2 failed=1 frozen_head=$FH measuring=$H" "$T/stops.log" ||
  f "stops: no FAIL line: $(grep -m1 'AWAITED-SAVE-INVENTORY ' "$T/stops.log")"
grep -q '^CPF-AWAITED-SAVE-INVENTORY-LOG | (fail) AwaitedSaveInventory > every write site' "$T/stops.log" || f "stops: the log does not name the failing test"
grep -qxF "CPF-FAILED the awaited-save inventory at $H" "$T/stops.log" || f "stops: no CPF-FAILED line for the inventory"
after=$(sed -n "$(($(at "$T/stops.trace" "$INVENTORY") + 1)),\$p" "$T/stops.trace" 2> /dev/null)
[ -n "$(at "$T/stops.trace" "$INVENTORY")" ] && [ -z "$after" ] ||
  f "stops: after a failing inventory the Job ran on: $(head -3 <<< "$after" | paste -sd'|')"

# ---- refused, read
pairs() { # pairs <label>: one passing timed run of a new-page act, as cpagefz.sh logs it
  printf '%s\n' "CPF-PAIR-START $1 act=Save blocked by project=chromium server=head schedule=headonly1 flags=" \
    "CPF-PAIR head:$1 status=0 seconds=9 [1 passed]" \
    "CPF-PAIRJSON $1 | head | {\"check\":\"c-page:awaited-save\",\"page\":\"new\",\"width\":\"chromium\",\"act\":\"Save blocked by\",\"set\":\"paired\",\"run\":1,\"turn\":1,\"elapsed_ms\":40,\"save_ms\":12}"
}
{
  printf '%s\n' 'CPF-POOL-IDLE production' "CPF-TREE head=$H base=$B node=n pod=p" "CPF-AWAITED-SAVE-INVENTORY PASS 3 tests frozen_head=$FH measuring=$H"
  pairs c_n_read
  echo CPF-DONE
} > "$T/pass.log"
grep -E '^CPF-(POOL-IDLE|TREE|AWAITED-SAVE-INVENTORY(-LOG)?|FAILED) ' "$T/stops.log" > "$T/fail.log"
{
  printf '%s\n' 'CPF-POOL-IDLE production' "CPF-TREE head=$H base=$B node=n pod=p"
  pairs c_n_old
  echo CPF-DONE
} > "$T/old.log"
analyze() { bash "$tools/analyze/cpage.sh" "${@:2}" > "$T/$1.out" 2> "$T/$1.err"; }

analyze refused "$T/fail.log" "$T/old.log"
rc=$?
[ "$rc" = 1 ] || f "refused: exit $rc, want 1"
grep -qxF "INVENTORY-REFUSED $T/fail.log: CPF-AWAITED-SAVE-INVENTORY FAIL exit=1 passed=2 failed=1 frozen_head=$FH measuring=$H; with no PASS line, no c-page result of this Job is read or passes" "$T/refused.out" ||
  f "refused: the FAIL log is $(grep -F "$T/fail.log" "$T/refused.out" | head -1 | cut -c1-200)"
grep -q "^INVENTORY-REFUSED $T/old.log: no CPF-AWAITED-SAVE-INVENTORY line;" "$T/refused.out" ||
  f "refused: the log with no inventory line is $(grep -F "$T/old.log" "$T/refused.out" | head -1 | cut -c1-200)"
! grep -q 'c_n_old' "$T/refused.out" "$T/refused.err" || f "refused: the refused Job's act was read: $(grep -h 'c_n_old' "$T/refused.out" "$T/refused.err" | head -2 | cut -c1-200 | paste -sd'|')"

analyze read "$T/pass.log" "$T/old.log"
rc=$?
[ "$rc" = 1 ] || f "read: exit $rc beside a refused log, want 1"
grep -qxF "INVENTORY $T/pass.log | CPF-AWAITED-SAVE-INVENTORY PASS 3 tests frozen_head=$FH measuring=$H" "$T/read.out" ||
  f "read: the PASS log is $(grep -F "$T/pass.log" "$T/read.out" | head -1 | cut -c1-200)"
[ "$(jq -r '[."c_n_read|playwright_head", ."c_n_read|r43"] | join(" ")' "$T/read.err" 2> /dev/null)" = "pass pass" ] ||
  f "read: the PASS log's act has no passing verdicts: $(head -c 300 "$T/read.err")"
! grep -q 'c_n_old' "$T/read.out" "$T/read.err" || f "read: the refused log's act was read: $(grep -h 'c_n_old' "$T/read.out" "$T/read.err" | head -2 | cut -c1-200 | paste -sd'|')"
analyze alone "$T/pass.log"
rc=$?
[ "$rc" = 0 ] || f "read: exit $rc over the PASS log alone, want 0"

if [ "${#fails[@]}" = 0 ]; then
  echo "PASS cpage-test: first (the inventory before PostgreSQL and the first build), stops, refused, read"
  rm -rf "$T"
  exit 0
fi
printf 'FAIL %s\n' "${fails[@]}"
echo "work dir $T"
exit 1
