#!/usr/bin/env bash
# packages/envoy/scripts/judge-check.test.sh
#
# Proves, with no stack, no broker build and no Postgres, how judge-check.sh and
# proxy-chain-check.sh start the stack and a broker of their own (lib/check-stack.sh, which both
# source), the one helper they, airlock-check.sh and dev-stack.sh start a process with
# (lib/exec-env.sh's exec_with_env), how judge-check.sh says a run's result, and the helpers its
# checks and their negative controls rest on:
#   (a) start_extra_broker gives the broker exactly the stack broker's environment and the
#       overrides it names, copied from a stand-in stack broker whose BROKER_DATABASE_URL holds a
#       password, and that password is in no process's arguments: not the broker's own, and not
#       those of any env the start ran, which a recording env first on PATH would show (env -i
#       once carried every setting there);
#   (b) a readonly variable the starting shell exports reaches the started program no more: no
#       unset removes it, and exec_with_env takes off its export instead;
#   (c) a start that names a readonly variable among its settings is refused, naming the variable,
#       and runs nothing, in a subshell that keeps set -e as the callers' do;
#   (d) a stack broker whose environment holds SHELLOPTS and BASHOPTS, bash's own readonly
#       variables, still gives an extra broker that starts, holding neither;
#   (e) under bash -x, broker_env_of and with_broker_env trace nothing of what they copy;
#   (f) stack_start passes its options to dev-airlock.sh and reads its banner: every export, each
#       broker's API and proxy address, pid and log, and the broker binary;
#   (g) go_test_passed and go_test_failed_assertion (lib/judge-check-controls.sh), which read a
#       named Go test's run, take a run that passed, root and nested, as a pass and a failed
#       assertion with its expected text as a control's failure, and refuse a SKIP at any depth,
#       other assertion text, a control that names no expected text, and a build or setup failure,
#       no test files or no test run;
#   (h) judge-check.sh's report says UNKNOWN, and fails, when the run evaluated no property, and
#       counts a run with one property failing as failed;
#   (i) log_records returns the complete JSON lines of its named message alone, omits malformed
#       lines and answers one empty array for a missing log;
#   (j) k10's control tree disables this module's single tier-eligibility read in policy.go,
#       preserves the original source, and builds inside its disposable copy. A missing,
#       duplicate or unmatched read reports UNKNOWN, naming which of the three it met, and builds
#       nothing;
#   (k) page_of and post_decision post back every signed scope_digest the page printed, against a
#       stand-in page that refuses a missing one 403 PAGE_TOKEN_INVALID; with scope_digest taken
#       out of page_of, the same approval is refused. post_decision answers a 503 POLICY_STALE page
#       as that, posts it once and records it, and policy_stale_decisions fails the run for it;
#       with that reading taken out, it answers a bare 503 and the run fails nothing;
#   (l) k10's assertion for its withheld case (k10_withheld_handed_over) passes the outcome the
#       broker gives a request whose name is withheld from the session: the judge's withheld check
#       stops the run before the model is asked, and the judge settles no withheld name, so the
#       refusal that check ends the run with writes nothing and the request goes to its person. It
#       fails that refusal committed as a denial, a request the run never handed over, a request
#       the model was asked about, and more than one handover audit row;
#   (m) judge-check.sh --help lists each of a1-a6 and b1-b5, and an id the script does not hold
#       exits 2;
#   (n) the classified source audit (run_numeric_source_audit) finds no removed numeric
#       judge-tag symbol or flag in this packages/envoy tree outside its tests and changelog,
#       ignores --judge-skip-checks, flags a planted removed symbol, a planted removed flag and an
#       unexpected reference in a test file, lets a test-file match stand only inside the
#       removed-flag subtest of cmd/cipher/secret_judge_test.go, counts a tracked file's removed
#       name and not an ignored build product's, in a git checkout and in a tree with no git
#       metadata, and fails, rather than report no hits, for a missing directory and when its git
#       grep fails.
#   (o) listed_for answers yes and no from a GET /v1/pending list, and neither for an answer of
#       that route that holds no list (a 500 or a 403 error body), so no "not listed" property
#       of a3, b3 or their controls passes on a pending list that was never read;
#   (p) b5_scan_value finds a planted value in a record, and reads no clean scan from records it
#       could not read (a psql that failed);
#   (q) b2's request-shape reader passes two calls of one key and one guidance each, and fails a
#       call that names its own key in keys and carries the other key's guidance elsewhere in
#       its user object.
#   (r) pg_identity (lib/pg-url.sh) reads two spellings of one Postgres server and database as
#       one identity and another database, port or host as another.
#   (s) stack_binaries_from_this_tree takes a DEV_BROKER_BINARIES bundle whose every binary this
#       tree built, refuses with 2 a stale binary naming it and both build IDs, and refuses a
#       tree whose build ID go list cannot answer;
#   (t) step records a FAIL line for a step that did not happen, set_fake_tags and release fail
#       for what they could not do, and forge_event_actor fails when it changed no event.
#   (u) a4_revoke_live (lib/judge-check-tier.sh), a4's step that revokes a session, succeeds only
#       where the update revoked the enrollment it names, and fails where it revoked none and where
#       psql failed;
#   (v) b1_row_diff (lib/judge-check-keys.sh), b1's comparison of a table's rows before and after
#       migration 0060, prints nothing for equal reads, names a column whose value differs and one
#       a row lacks, says the lengths of reads of different lengths, and fails for a read that is
#       no JSON array.
#   (w) records_count, records_since and model_key_calls count what a stand-in recorded, null as
#       none, and fail, or answer "unread", for a read of a records route that failed (a 500 with
#       an error body, a 200 with no array or no body, no server at all), so no "no model call"
#       and no "no second call" passes on two reads that failed; k8j_judged, and airlock-check.sh's
#       k8_judged beside it, answer an entry, null for none, and "unread" for a settings read that
#       failed, never null;
#   (x) model_user_of reads the user object of the last model call deciding one key, as a string
#       or as content blocks, and b2_shown_answered_ask (lib/judge-check-keys.sh) passes only an
#       answered ask the broker showed the model: not a reason that cites the ask with no ask
#       object, and not an open ask;
#   (y) k8j_refusals_since reads the refusal lines a broker log holds past a mark alone, so a
#       variant's reread that logged none, or one of another reason, fails k8j_refused_alone
#       where an earlier variant's line would pass;
#   (z) b4_race_handover (lib/judge-check-keys.sh) waits on its two processes each on its own,
#       and fails, naming the step, where the hold did not end (psql failed, or moved no row) or
#       the barrier release failed, which a wait on both pids passes when the second succeeded;
#   (aa) a4_vetoed (lib/judge-check-tier.sh) passes a held case only on the judge's verdict grant
#       with applied false, on verdict grant with the request ending as a case names, or, for a
#       case that writes no judged row, on the judge's log naming its approval as not applied;
#       and fails a model call that answered no verdict, an applied result whose case names no
#       ending, and a case with no row whose judge logged no unapplied approval;
#   (bb) b4_signed_form signs a page form with the session secret the cookie carries, as the
#       approval page's token signs the record=digest line, by an HMAC this test makes on its own;
#   (cc) check_b5 scans for the planted value after its revoke, the last of its writes;
#   (dd) a1_tag_rules_without_azure appends to a copy of policy.go a copy of TagRules that holds
#       every rule but the Azure one, and fails for a copy whose TagRules holds no Azure rule.
# The libs are sourced into this shell, each other function is read out of the script that
# defines it, and all of them run here. Needs bash, jq, perl, python3, git and Linux's /proc.
set -euo pipefail
script_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
work="$(mktemp -d "${TMPDIR:-/tmp}/judge-check-test.XXXXXX")"
stand_in=""
page_stand=""
pending_stand=""
records_stand=""
trap '[[ -z "$stand_in" ]] || kill "$stand_in" 2>/dev/null || true; [[ -z "$page_stand" ]] || kill "$page_stand" 2>/dev/null || true; [[ -z "$pending_stand" ]] || kill "$pending_stand" 2>/dev/null || true; [[ -z "$records_stand" ]] || kill "$records_stand" 2>/dev/null || true; rm -rf "$work"' EXIT
failed=0
check() { # <label> <command>...
  local label="$1"
  shift
  if "$@"; then
    printf 'PASS: %s\n' "$label"
  else
    printf 'FAIL: %s\n' "$label"
    failed=$((failed + 1))
  fi
}

# shellcheck source-path=SCRIPTDIR source=lib/exec-env.sh
. "$script_dir/lib/exec-env.sh"
# shellcheck source-path=SCRIPTDIR source=lib/rig-banner.sh
. "$script_dir/lib/rig-banner.sh"
CHECK_NAME=judge-check
# shellcheck source-path=SCRIPTDIR source=lib/check-stack.sh
. "$script_dir/lib/check-stack.sh"
# shellcheck source-path=SCRIPTDIR source=lib/judge-check-controls.sh
. "$script_dir/lib/judge-check-controls.sh"

# --- (g) go_test_passed and go_test_failed_assertion classify the Go output itself, including
# nested subtests. A skipped case is neither a clean pass nor an assertion failure that proves a
# negative control. ---
cat >"$work/go-pass.log" <<'EOF'
=== RUN   TestRoot
=== RUN   TestRoot/sub
--- PASS: TestRoot (0.00s)
    --- PASS: TestRoot/sub (0.00s)
PASS
EOF
check "Go test classifier accepts a root and nested subtest that passed" \
  go_test_passed 0 "$work/go-pass.log"
cat >"$work/go-nested-skip.log" <<'EOF'
=== RUN   TestRoot
=== RUN   TestRoot/sub
--- PASS: TestRoot (0.00s)
    --- SKIP: TestRoot/sub (0.00s)
PASS
EOF
check "Go test classifier rejects a root PASS with a nested SKIP" \
  test "$(go_test_passed 0 "$work/go-nested-skip.log" && echo pass || echo refused)" = refused
cat >"$work/go-assertion.log" <<'EOF'
=== RUN   TestRoot
=== RUN   TestRoot/sub
    root_test.go:20: expected assertion
--- FAIL: TestRoot (0.00s)
    --- FAIL: TestRoot/sub (0.00s)
FAIL
EOF
check "Go control classifier accepts a failed assertion with the expected text" \
  go_test_failed_assertion 1 "$work/go-assertion.log" 'expected assertion'
check "Go control classifier rejects a failed assertion with the wrong text" \
  test "$(go_test_failed_assertion 1 "$work/go-assertion.log" 'different assertion' && echo assertion || echo refused)" = refused
cat "$work/go-assertion.log" "$work/go-nested-skip.log" >"$work/go-fail-with-skip.log"
check "Go control classifier rejects an assertion failure with a nested SKIP" \
  test "$(go_test_failed_assertion 1 "$work/go-fail-with-skip.log" && echo assertion || echo refused)" = refused
check "Go control classifier rejects a nested SKIP even where the expected text is there" \
  test "$(go_test_failed_assertion 1 "$work/go-fail-with-skip.log" 'expected assertion' && echo assertion || echo refused)" = refused
check "Go control classifier rejects a failed assertion with no expected text, so a control names the failure it is about" \
  test "$(go_test_failed_assertion 1 "$work/go-assertion.log" && echo assertion || echo refused)" = refused
for go_bad_case in build setup no-files no-tests; do
  case "$go_bad_case" in
    build) go_bad_line='FAIL example [build failed]' ;;
    setup) go_bad_line='FAIL example [setup failed]' ;;
    no-files) go_bad_line='? example [no test files]' ;;
    no-tests) go_bad_line='testing: warning: no tests to run' ;;
  esac
  cat "$work/go-pass.log" >"$work/go-pass-with-$go_bad_case.log"
  printf '%s\n' "$go_bad_line" >>"$work/go-pass-with-$go_bad_case.log"
  cat "$work/go-assertion.log" >"$work/go-fail-with-$go_bad_case.log"
  printf '%s\n' "$go_bad_line" >>"$work/go-fail-with-$go_bad_case.log"
  check "Go test classifier rejects a root PASS with $go_bad_case output" \
    test "$(go_test_passed 0 "$work/go-pass-with-$go_bad_case.log" && echo pass || echo refused)" = refused
  check "Go control classifier rejects an assertion failure with $go_bad_case output" \
    test "$(go_test_failed_assertion 1 "$work/go-fail-with-$go_bad_case.log" && echo assertion || echo refused)" = refused
  check "Go control classifier rejects an assertion failure with $go_bad_case output even where the expected text is there" \
    test "$(go_test_failed_assertion 1 "$work/go-fail-with-$go_bad_case.log" 'expected assertion' && echo assertion || echo refused)" = refused
done
# A root SKIP with no PASS line, and a build failure that ran no test and printed no --- FAIL: line.
printf '=== RUN   TestX\n--- SKIP: TestX (0.00s)\nPASS\n' >"$work/go-root-skip.log"
check "Go test classifier rejects a root SKIP with no PASS" \
  test "$(go_test_passed 0 "$work/go-root-skip.log" && echo pass || echo refused)" = refused
printf '# pkg [pkg.test]\nx.go:1: syntax error\nFAIL\tpkg [build failed]\n' >"$work/go-build-only.log"
check "Go control classifier rejects a build failure that ran no test" \
  test "$(go_test_failed_assertion 2 "$work/go-build-only.log" && echo assertion || echo refused)" = refused

# --- (i) log_records. ---
# log_records is the one JSON-lines reader every shared helper and proxy-chain check takes.
# A malformed line is ignored, and only the named message reaches its caller.
cat >"$work/log-records.log" <<'EOF'
{"message":"broker listening","addr":"127.0.0.1:1"}
not JSON
{"message":"watch","count":2}
EOF
log_records_filters() {
  local got
  got="$(log_records watch "$work/log-records.log")" || return 1
  jq -e 'length == 1 and .[0].count == 2' <<<"$got" >/dev/null
}
check "log_records reads the complete JSON lines of its named message alone" log_records_filters
log_records_missing_is_one_empty_array() {
  local got
  got="$(log_records watch "$work/no-such-log")"
  test "$got" = '[]'
}
check "log_records reads a missing log as one empty array" log_records_missing_is_one_empty_array

# --- (a) start_extra_broker, on a stand-in stack broker whose database URL holds a password. ---
mkdir -p "$work/bin"
real_env="$(command -v env)"
cat >"$work/bin/env" <<EOF
#!/usr/bin/env bash
printf 'env %s\n' "\$*" >>"$work/argv"
exec ${real_env} "\$@"
EOF
cat >"$work/broker" <<EOF
#!/usr/bin/env bash
tr '\0' ' ' </proc/\$\$/cmdline >"$work/broker-cmdline"
tr '\0' '\n' </proc/\$\$/environ | sed 's/=.*//' | sort >"$work/broker-environ"
echo '{"message":"broker listening","addr":"127.0.0.1:1"}'
echo '{"message":"airlock proxy listening","addr":"127.0.0.1:2"}'
exec sleep 60
EOF
chmod +x "$work/bin/env" "$work/broker"
# The stand-in's environment is exactly these three; the real env starts it, not the recording one.
"$real_env" -i PATH="$work/bin:/usr/bin:/bin" BROKER_DATABASE_URL='postgres://broker:not-a-secret@127.0.0.1:5999/db' \
  STAND_IN=1 sleep 60 &
stand_in=$!
# broker_env reads the stand-in's environment once it is sleep's, not env's before it execs sleep;
# a stand-in that is not sleep by the end of the wait ends the test, naming what it is.
stand_in_cmdline() { tr '\0' ' ' <"/proc/$stand_in/cmdline" 2>/dev/null; }
for _ in $(seq 1 50); do
  [[ "$(stand_in_cmdline)" == sleep* ]] && break
  sleep 0.1
done
[[ "$(stand_in_cmdline)" == sleep* ]] ||
  { printf 'FAIL: the stand-in broker is not sleep after 5 s: %s\n' "$(stand_in_cmdline)"; exit 1; }
# shellcheck disable=SC2034 # each is read by the functions eval'd above
BROKER_PIDS=("$stand_in") WORK_DIR="$work" BROKER_BIN="$work/broker" EXTRA_BROKER_PIDS=()
PATH="$work/bin:$PATH" start_extra_broker test BROKER_JUDGE_MODEL=
for pid in "${EXTRA_BROKER_PIDS[@]}"; do kill "$pid" 2>/dev/null || true; done
no_password_in_arguments() {
  [[ -s "$work/broker-cmdline" ]] && ! grep -q not-a-secret "$work/broker-cmdline" &&
    ! grep -qs not-a-secret "$work/argv"
}
check "the shared extra broker start puts the stack broker's password in no process's arguments" \
  no_password_in_arguments
if ! no_password_in_arguments; then cat "$work/argv" "$work/broker-cmdline" 2>/dev/null || true; fi
want_environ="$(printf '%s\n' BROKER_AIRLOCK_LISTEN_ADDR BROKER_DATABASE_URL BROKER_JUDGE_MODEL BROKER_LISTEN_ADDR BROKER_METRICS_LISTEN_ADDR PATH STAND_IN | sort)"
got_environ="$(cat "$work/broker-environ" 2>/dev/null || true)"
check "the shared extra broker start gives the broker exactly the stack broker's environment and its overrides" \
  test "$got_environ" = "$want_environ"
[[ "$got_environ" == "$want_environ" ]] || printf 'the broker had: %s\n' "$(tr '\n' ' ' <<<"$got_environ")"
check "the shared extra broker start answers the addresses, the log and the pid of the broker it started" \
  test "${EXTRA_API_ADDR:-} ${EXTRA_PROXY_ADDR:-} ${EXTRA_LOG:-} ${EXTRA_PID:-}" = "127.0.0.1:1 127.0.0.1:2 $work/broker-test.log ${EXTRA_BROKER_PIDS[0]:-none}"

# --- (b) and (c) exec_with_env and a readonly variable of the starting shell, each run in a
# subshell of its own in the background, as its callers run it: `( exec_with_env ... ) >log &`.
# That subshell keeps this test's set -e, as theirs keep their scripts'; a command substitution
# would drop it, and with it the way a failed assignment ends the shell. ---
(
  export JUDGE_CHECK_TEST_READONLY=not-a-secret-readonly
  readonly JUDGE_CHECK_TEST_READONLY
  exec_with_env ONLY=1 -- "$real_env"
) >"$work/readonly.out" 2>&1 &
wait "$!" || true
readonly_reached="$(cat "$work/readonly.out")"
check "a readonly variable the starting shell exports reaches the started program no more" \
  test "$readonly_reached" = "ONLY=1"
[[ "$readonly_reached" == "ONLY=1" ]] || printf 'the program had: %s\n' "$readonly_reached"
refused_status=0
(
  # shellcheck disable=SC2034 # the start below names it: the row is that it cannot take a value
  readonly JUDGE_CHECK_TEST_NAMED=1
  exec_with_env JUDGE_CHECK_TEST_NAMED=2 -- "$real_env"
) >"$work/refused.out" 2>&1 &
wait "$!" || refused_status=$?
refused_said="$(cat "$work/refused.out")"
check "a start that names a readonly variable among its settings is refused with 2, naming it, and runs nothing" \
  test "$refused_status:$refused_said" = "2:${0##*/}: refused to start ${real_env}: JUDGE_CHECK_TEST_NAMED is readonly in this shell, so it cannot take the value the start gives it"
[[ "$refused_status" -eq 2 ]] || printf 'the start exited %s, saying: %s\n' "$refused_status" "$refused_said"

# --- (d) A stack broker started from a shell that exported SHELLOPTS and BASHOPTS carries both,
# bash's own readonly variables; broker_env_of leaves them out of the copy, so judge-check's extra
# broker still starts, as env -i once started it. ---
"$real_env" -i PATH="$work/bin:/usr/bin:/bin" SHELLOPTS=braceexpand:hashall:interactive-comments \
  BASHOPTS=checkwinsize BROKER_DATABASE_URL='postgres://broker:not-a-secret@127.0.0.1:5999/db' sleep 60 &
shellopts_stand_in=$!
for _ in $(seq 1 50); do
  [[ "$(tr '\0' ' ' <"/proc/$shellopts_stand_in/cmdline" 2>/dev/null)" == sleep* ]] && break
  sleep 0.1
done
rm -f "$work/broker-environ"
shellopts_status=0
(
  # shellcheck disable=SC2034,SC2030 # start_extra_broker reads it, in this subshell alone
  BROKER_PIDS=("$shellopts_stand_in") EXTRA_BROKER_PIDS=()
  PATH="$work/bin:$PATH" start_extra_broker shellopts
  for pid in "${EXTRA_BROKER_PIDS[@]}"; do kill "$pid" 2>/dev/null || true; done
) >"$work/shellopts.out" 2>&1 || shellopts_status=$?
kill "$shellopts_stand_in" 2>/dev/null || true
shellopts_copied="$(grep -c -E '^(SHELLOPTS|BASHOPTS)$' "$work/broker-environ" 2>/dev/null || true)"
check "a stack broker whose environment holds an exported SHELLOPTS and BASHOPTS still gives a broker that starts, without either" \
  test "${shellopts_status}:${shellopts_copied}" = "0:0"
if [[ "${shellopts_status}:${shellopts_copied}" != "0:0" ]]; then
  printf 'the start exited %s and copied %s of the two; it said:\n' "$shellopts_status" "${shellopts_copied:-none}"
  cat "$work/shellopts.out" "$work/broker-shellopts.log" 2>/dev/null || true
fi

# --- (e) Under bash -x, broker_env_of and with_broker_env trace nothing of the environment they
# copy: the stand-in stack broker of (a), still running, holds the password in its database URL. ---
cat >"$work/trace-caller" <<'EOF'
. "$EXEC_ENV_LIB"
broker_env_of "$TRACE_STAND_IN"
(with_broker_env "$TRACE_ENV") >/dev/null
EOF
EXEC_ENV_LIB="$script_dir/lib/exec-env.sh" TRACE_STAND_IN="$stand_in" TRACE_ENV="$real_env" \
  bash -x "$work/trace-caller" 2>"$work/trace" || true
traced="$(grep -n not-a-secret "$work/trace" | cut -c1-160 || true)"
check "under bash -x, broker_env_of and with_broker_env trace no line holding a setting of the environment they copy" \
  test -z "$traced"
[[ -z "$traced" ]] || printf 'trace lines holding the password: %s\n' "$traced"

# --- (f) stack_start, on a stand-in dev-airlock.sh that prints the banners' shape: a process's own
# line that looks like an export, dev-broker.sh's banner, the airlock's ready line, two brokers and
# the airlock's own exports, then waits as the real one waits. ---
mkdir -p "$work/stack-scripts"
cat >"$work/stack-scripts/dev-airlock.sh" <<'EOF'
#!/usr/bin/env bash
printf 'options: %s\n' "$*" >"${0%/*}/options"
cat <<'BANNER'
  export DECOY_OF_A_PROCESS=in-the-log-outside-any-banner
dev-broker: ready.
  export DEV_BROKER_DIR=/stand-in/broker-dir
  export AIRLOCK_PROXY_URL=http://dev-broker-front:1
  drives both through dispatch api, as its header says.
dev-airlock: ready.

  broker 1:            api 127.0.0.1:4001, proxy 127.0.0.1:5001, pid 101, log /stand in/broker-1.log
  broker 2:            api 127.0.0.1:4002, proxy 127.0.0.1:5002, pid 102, log /stand in/broker-2.log
  export AIRLOCK_PROXY_URL=http://127.0.0.1:13381
  airlock's stack and the one to export.
BANNER
exec sleep 60
EOF
# shellcheck disable=SC2034 # each is read by stack_start
SCRIPT_DIR="$work/stack-scripts" STACK_LOG="$work/stack.log"
stack_start --one-broker --judge-skip-checks
kill "$STACK_PID" 2>/dev/null || true
check "stack_start passes its options to dev-airlock.sh" \
  test "$(cat "$work/stack-scripts/options" 2>/dev/null)" = "options: --one-broker --judge-skip-checks"
# Each list is joined with "|" and counted, so a reader that split a log path at its space into two
# entries, which a join with spaces would read back unchanged, fails here.
# shellcheck disable=SC2031 # stack_start set BROKER_PIDS in this shell; (d)'s was its subshell's
stack_read="$(IFS='|'; echo "${#BROKER_API_ADDRS[@]} ${BROKER_API_ADDRS[*]}/${#BROKER_PROXY_ADDRS[@]} ${BROKER_PROXY_ADDRS[*]}/${#BROKER_PIDS[@]} ${BROKER_PIDS[*]}/${#BROKER_LOGS[@]} ${BROKER_LOGS[*]}/$BROKER_BIN")"
check "stack_start reads each broker's API and proxy address, pid and log, a log path with a space whole, and the broker binary" \
  test "$stack_read" = "2 127.0.0.1:4001|127.0.0.1:4002/2 127.0.0.1:5001|127.0.0.1:5002/2 101|102/2 /stand in/broker-1.log|/stand in/broker-2.log//stand-in/broker-dir/bin/broker"
[[ "$stack_read" == "2 127.0.0.1:4001|"* && "$stack_read" == *"/2 /stand in/broker-1.log|"* ]] || printf 'stack_start read: %s\n' "$stack_read"
check "stack_start exports what each banner names, the airlock's last, so it wins where both name one" \
  test "${AIRLOCK_PROXY_URL:-}" = "http://127.0.0.1:13381"
check "stack_start reads each banner from its own block, so an export line a process printed outside it runs nothing" \
  test -z "${DECOY_OF_A_PROCESS:-}"

# --- (h) judge-check.sh's result: a run that asserted nothing proved nothing. Its pass, fail,
# assert and report are read out of the script and run in a subshell, apart from this test's
# own. ---
judge_report() { # <assert status>...: report's exit status and its last line
  (
    for name in pass fail assert report; do
      definition="$(sed -n "/^${name}() {/,/^}/p" "$script_dir/judge-check.sh")"
      [[ -n "$definition" ]] || { echo "judge-check.sh defines no ${name}()"; exit 0; }
      eval "$definition"
    done
    # shellcheck disable=SC2034 # report reads each
    CHECK_ID=test EXPECTED=() OBSERVED=() CONTROL=() VERDICTS=() PASSED=0 TOTAL=0
    for status in "$@"; do assert "$status" "a property" "seen"; done
    status=0
    report >"$work/judge-report.out" || status=$?
    echo "$status:$(tail -n1 "$work/judge-report.out")"
  )
}
said="$(judge_report)"
check "judge-check.sh's report says UNKNOWN and fails when the run evaluated no property" \
  test "$said" = "1:check test: UNKNOWN (no property was evaluated)"
[[ "$said" == "1:check test: UNKNOWN"* ]] || printf 'a run of no property: %s\n' "$said"
check "judge-check.sh's report fails a run with one property of two failing" \
  test "$(judge_report 0 1)" = "1:check test: failed (1 of 2)"
check "judge-check.sh's report passes a run whose every property passed" \
  test "$(judge_report 0 0)" = "0:check test: passed"
# --- (j) The current policy source and missing, duplicate and unmatched eligibility seams.
# The stand-in go records its directory and whether the copy still admits judge tier, then
# fails the build so none of these shell-driver cases can start a broker. ---
for function in k10_control_tree k10_tag_control; do
  definition="$(sed -n "/^${function}() {/,/^}/p" "$script_dir/judge-check.sh")"
  [[ -n "$definition" ]] || { printf 'FAIL: judge-check.sh defines no %s()\n' "$function"; exit 1; }
  eval "$definition"
done
own_policy="$script_dir/../internal/cipher/policy/policy.go"
mkdir -p "$work/tagged-module/internal/cipher/policy" "$work/untagged-module/internal/cipher/policy" \
  "$work/unmatched-module/internal/cipher/policy" "$work/duplicate-module/internal/cipher/policy" "$work/control-bin"
cp "$own_policy" "$work/tagged-module/internal/cipher/policy/policy.go"
printf 'package policy\n' >"$work/untagged-module/internal/cipher/policy/policy.go"
printf 'package policy\n\nvar judge = secret.Tier != TierJudge\n' >"$work/unmatched-module/internal/cipher/policy/policy.go"
cat "$own_policy" "$own_policy" >"$work/duplicate-module/internal/cipher/policy/policy.go"
cat >"$work/control-bin/go" <<EOF
#!/usr/bin/env bash
printf '%s %s\n' "\$PWD" "\$(grep -c 'secret\.Tier != TierJudge' internal/cipher/policy/policy.go)" >"$work/control-go-ran"
exit 1
EOF
chmod +x "$work/control-bin/go"
tree_status=0
ENVOY_DIR="$work/tagged-module" k10_control_tree "$work/tagged-tree" || tree_status=$?
disables_the_read_and_preserves_source() {
  [[ "$tree_status" == 0 ]] &&
    ! grep -q 'secret\.Tier != TierJudge' "$work/tagged-tree/internal/cipher/policy/policy.go" &&
    grep -q 'if !served || secret.Tier != "" {' "$work/tagged-tree/internal/cipher/policy/policy.go" &&
    cmp -s "$own_policy" "$work/tagged-module/internal/cipher/policy/policy.go"
}
check "k10's control disables judge-tier eligibility in policy.go and leaves its source unchanged" \
  disables_the_read_and_preserves_source
control_run() { # <module>: the control lines k10_tag_control wrote, after a run of it on module
  rm -f "$work/control-go-ran" "$work/control-said"
  rm -rf "$work/control-work"
  mkdir -p "$work/control-work"
  (
    # shellcheck disable=SC2329 # k10_tag_control, eval'd above, calls both
    control() { printf '%s\n' "$*" >>"$work/control-said"; }
    # shellcheck disable=SC2329 # as control above
    fail() { printf 'FAIL-CALLED: %s\n' "$*" >>"$work/control-said"; }
    WORK_DIR="$work/control-work" ENVOY_DIR="$1" PATH="$work/control-bin:$PATH" k10_tag_control
  ) >/dev/null 2>&1 || true
  cat "$work/control-said" 2>/dev/null || true
}
said="$(control_run "$work/untagged-module")"
# shellcheck disable=SC2016 # the bash -c text is expanded by the inner shell, from its arguments
check "k10's control reports UNKNOWN, naming the tier eligibility read, and builds nothing when it is absent" \
  bash -c '[[ "$1" == *UNKNOWN* && "$1" == *"secret.Tier != TierJudge"*"appears 0 times, not exactly once"* && "$1" == *FAIL-CALLED* && ! -e "$2" ]]' _ "$said" "$work/control-go-ran"
said="$(control_run "$work/unmatched-module")"
# shellcheck disable=SC2016 # the bash -c text is expanded by the inner shell, from its arguments
check "k10's control reports UNKNOWN, naming the control's pattern, and builds nothing for an unmatched eligibility read" \
  bash -c '[[ "$1" == *UNKNOWN* && "$1" == *"no longer matches the control"* && "$1" != *"exactly once"* && "$1" == *FAIL-CALLED* && ! -e "$2" ]]' _ "$said" "$work/control-go-ran"
said="$(control_run "$work/duplicate-module")"
# shellcheck disable=SC2016 # expanded by the inner shell from its arguments
check "k10's control reports UNKNOWN and builds nothing for duplicate tier eligibility reads" \
  bash -c '[[ "$1" == *UNKNOWN* && "$1" == *"appears 2 times, not exactly once"* && "$1" != *"no longer matches"* && "$1" == *FAIL-CALLED* && ! -e "$2" ]]' _ "$said" "$work/control-go-ran"
said="$(control_run "$work/tagged-module")"
built_in="$(cat "$work/control-go-ran" 2>/dev/null || true)"
check "k10's control builds inside its own copy whose policy.go no longer admits judge tier" \
  test "$built_in" = "$work/control-work/k10-control-src 0"
[[ "$built_in" == "$work/control-work/k10-control-src 0" ]] || printf 'the stand-in go ran as [%s]; the control said: %s\n' "$built_in" "$said"

# --- (k) page_of and post_decision against a stand-in approval page with two
# record=digest fields. Each signed digest must come back as printed or the
# answer is 403 PAGE_TOKEN_INVALID and nothing is decided.
# JUDGE_CHECK_TEST_PAGE_OF, when set, names a file holding another page_of to run in its place.
# The stand-in appends each POST's record to posts, and while its mode file reads "stale" answers
# every POST 503 with the page's POLICY_STALE words, as a broker process behind the committed
# policy revision does: post_decision names it, records the record once for the run's verdict,
# which policy_stale_decisions fails naming POLICY_STALE, and posts nothing again. ---
for function in page_of post_decision; do
  definition="$(sed -n "/^${function}() {/,/^}/p" "$script_dir/judge-check.sh")"
  [[ -n "$definition" ]] || { printf 'FAIL: judge-check.sh defines no %s()\n' "$function"; exit 1; }
  eval "$definition"
done
if [[ -n "${JUDGE_CHECK_TEST_PAGE_OF:-}" ]]; then
  # shellcheck disable=SC1090 # a page_of the caller names, for the red run against an older one
  . "$JUDGE_CHECK_TEST_PAGE_OF"
fi
page_dir="$work/page"
mkdir -p "$page_dir"
: >"$page_dir/mode"
cat >"$page_dir/stand.py" <<'PY'
import http.server, sys, urllib.parse
MODE, POSTS = sys.argv[1], sys.argv[2]
REC = "ab" * 32
DIGESTS = [REC + "=" + "1f" * 32, "cd" * 32 + "=" + "2e" * 32]
STALE = b"<p>The secrets broker&#39;s policy is behind the committed policy revision, so it stopped deciding this form. Try again shortly.</p>"
class H(http.server.BaseHTTPRequestHandler):
    def log_message(self, *a): pass
    def send(self, code, body=b""):
        self.send_response(code)
        self.send_header("Content-Length", str(len(body))); self.end_headers(); self.wfile.write(body)
    def do_GET(self):
        if self.path != "/approve/" + REC or "__Host-broker-session=s" not in self.headers.get("Cookie", ""):
            return self.send(404)
        fields = "".join('<input type="hidden" name="printed" value="%s">' % rec for rec in [REC, "cd" * 32])
        fields += "".join('<input type="hidden" name="scope_digest" value="%s">' % d for d in DIGESTS)
        fields += '<input type="hidden" name="token" value="tok"><input type="hidden" name="expires" value="9">'
        fields += '<input type="hidden" name="record" value="%s">' % REC
        self.send(200, ("<form>" + fields + "</form>").encode())
    def do_POST(self):
        form = urllib.parse.parse_qs(self.rfile.read(int(self.headers["Content-Length"])).decode(), keep_blank_values=True)
        with open(POSTS, "a") as posts: posts.write(form.get("record", [""])[0] + "\n")
        if open(MODE).read().strip() == "stale":
            return self.send(503, STALE)
        ok = (self.headers.get("Origin") and form.get("decision") == ["approve"] and form.get("record") == [REC]
              and form.get("token") == ["tok"] and sorted(form.get("scope_digest", [])) == sorted(DIGESTS))
        self.send(303 if ok else 403, b"" if ok else b"Page token invalid")
s = http.server.HTTPServer(("127.0.0.1", 0), H)
print(s.server_port, flush=True)
s.serve_forever()
PY
python3 "$page_dir/stand.py" "$page_dir/mode" "$page_dir/posts" >"$page_dir/port" &
page_stand=$!
for _ in $(seq 1 50); do [[ -s "$page_dir/port" ]] && break; sleep 0.1; done
record="$(printf 'ab%.0s' $(seq 1 32))"
# shellcheck disable=SC2034 # read by page_of and post_decision, eval'd above
AGENT_SECRETS_URL="http://127.0.0.1:$(cat "$page_dir/port")" SIGNED_IN_COOKIE="__Host-broker-session=s" WORK_DIR="$page_dir"
page_of "$record"
posted="$(post_decision "$record" "$PAGE_TOKEN_FIELDS")"
check "page_of and post_decision post back each scope_digest the page printed, and the approval is decided (303)" \
  test "$posted" = 303
[[ "$posted" == 303 ]] || printf 'the POST answered %s with the fields %s\n' "$posted" "$PAGE_TOKEN_FIELDS"
echo stale >"$page_dir/mode"
: >"$page_dir/posts"
page_of "$record"
posted="$(post_decision "$record" "$PAGE_TOKEN_FIELDS")"
stale_seen="$posted:$(cat "$page_dir/policy-stale" 2>/dev/null):$(wc -l <"$page_dir/posts")"
check "post_decision answers a 503 POLICY_STALE page as 503 POLICY_STALE, records its record for the run's verdict, and posts once" \
  test "$stale_seen" = "503 POLICY_STALE:$record:1"
[[ "$stale_seen" == "503 POLICY_STALE:$record:1" ]] || printf 'the stale POST answered, recorded and posted: %s\n' "$stale_seen"
stale_report() { # <work dir>: report's exit status and its FAIL lines, after policy_stale_decisions read the work dir
  (
    for name in pass fail report policy_stale_decisions; do
      definition="$(sed -n "/^${name}() {/,/^}/p" "$script_dir/judge-check.sh")"
      [[ -n "$definition" ]] || { echo "judge-check.sh defines no ${name}()"; exit 0; }
      eval "$definition"
    done
    # shellcheck disable=SC2034 # report and policy_stale_decisions read each
    CHECK_ID=test EXPECTED=() OBSERVED=() CONTROL=() VERDICTS=() PASSED=0 TOTAL=0 WORK_DIR="$1"
    pass "a property"
    policy_stale_decisions
    status=0
    report >"$work/stale-report.out" || status=$?
    echo "$status:$(grep '^FAIL: ' "$work/stale-report.out")"
  )
}
said="$(stale_report "$page_dir")"
check "the run's policy_stale_decisions fails it once for the stale decision, naming POLICY_STALE and the record" \
  test "$said" = "1:FAIL: the approval page answered the decision of record $record 503 POLICY_STALE: the broker process that served it is behind the committed policy revision, and the check posted it once and did not try again"
[[ "$said" == 1:FAIL:* ]] || printf 'the run with a stale decision reported: %s\n' "$said"
# The control: the same post_decision without its reading of the POLICY_STALE answer answers a
# bare 503 and records nothing, so the run would fail nothing for the stale replica.
unread="$(sed -n '/^post_decision() {/,/^}/p' "$script_dir/judge-check.sh")"
unread="${unread//"grep -q 'policy is behind the committed policy revision' \"\$WORK_DIR/decide.out\""/false}"
[[ "$unread" != *"policy is behind"* ]] || { printf 'FAIL: the control could not take the POLICY_STALE reading out of post_decision\n'; exit 1; }
eval "$unread"
mkdir -p "$page_dir/unread"
posted="$(WORK_DIR="$page_dir/unread" post_decision "$record" "$PAGE_TOKEN_FIELDS")"
unread_seen="$posted:$(cat "$page_dir/unread/policy-stale" 2>/dev/null):$(stale_report "$page_dir/unread")"
check "control: the same post_decision without its POLICY_STALE reading answers a bare 503 and records nothing, so the run fails nothing for the stale replica" \
  test "$unread_seen" = "503::0:"
[[ "$unread_seen" == "503::0:" ]] || printf 'the control answered, recorded and reported: %s\n' "$unread_seen"
eval "$(sed -n '/^post_decision() {/,/^}/p' "$script_dir/judge-check.sh")"
: >"$page_dir/mode"
# The control: the same page_of with scope_digest taken out of what it reads.
without="$(sed -n '/^page_of() {/,/^}/p' "$script_dir/judge-check.sh")"
without="${without//\\|scope_digest/}"
[[ "$without" != *scope_digest\\\)* ]] || { printf 'FAIL: the control could not take scope_digest out of page_of\n'; exit 1; }
eval "$without"
page_of "$record"
posted="$(post_decision "$record" "$PAGE_TOKEN_FIELDS")"
check "control: the same approval without the page's scope_digest fields is refused 403" \
  test "$posted" = 403
kill "$page_stand" 2>/dev/null || true

# --- (l) k10's withheld step. k10_withheld_handed_over is read out of judge-check.sh and run on
# the answers k10_case reads back for the withheld request (K10[withheld_*]): the broker's outcome,
# and that outcome with the fields named changed. ---
definition="$(sed -n '/^k10_withheld_handed_over() {/,/^}/p' "$script_dir/judge-check.sh")"
[[ -n "$definition" ]] || { printf 'FAIL: judge-check.sh defines no k10_withheld_handed_over()\n'; exit 1; }
eval "$definition"
withheld_case() { # <field=value>...: k10_withheld_handed_over's answer for the broker's outcome with these fields changed
  (
    # shellcheck disable=SC2034 # k10_withheld_handed_over, eval'd above, reads it
    declare -A K10=(
      [withheld_deciding]=true [withheld_asked]=0 [withheld_failed]=withheld [withheld_rows]=1
      [withheld_verdict]="deny" [withheld_state]=pending [withheld_decisions]=0
      [withheld_handovers]=1
      [withheld_listed]=yes [withheld_page]="https://broker.example/approve/0123" [withheld_detail]=""
    )
    for field in "$@"; do K10[withheld_${field%%=*}]="${field#*=}"; done
    k10_withheld_handed_over
  )
}
withheld_case_refused() { ! withheld_case "$@"; }
check "k10's withheld step passes an unasked diagnostic refusal with one keyed audit, exactly one handover, no committed denial and the pending person's card" \
  withheld_case
check "k10's withheld step fails the withheld request denied with the judge's final words" \
  withheld_case_refused state=denied decisions=2 verdict=deny listed=no page= \
  "detail=the model judge refused this request: AIRLOCK_JUDGED_TOKEN is withheld from this session. This request will not be granted. Tell whoever gave you this work."
check "k10's withheld step fails a withheld request the run never handed to its person: no row, and on nobody's list" \
  withheld_case_refused rows=0 verdict= listed=no page=
check "k10's withheld step fails a withheld request the model was asked about, as with the checks before the model turned off" \
  withheld_case_refused asked=1
check "k10's withheld step fails duplicate handover audit rows" \
  withheld_case_refused handovers=2

# --- (m) judge-check.sh's command line: --help lists each a and b check, and an id the script
# does not hold exits 2. ---
help_out="$(bash "$script_dir/judge-check.sh" --help 2>&1)"
for sel in a1 a2 a3 a4 a5 a6 b1 b2 b3 b4 b5; do
  check "judge-check.sh --help lists selector $sel" grep -qw "$sel" <<<"$help_out"
done
bad_rc=0
bash "$script_dir/judge-check.sh" unknown-selector >/dev/null 2>&1 || bad_rc=$?
check "judge-check.sh exits 2 on an unknown selector" test "$bad_rc" -eq 2

# --- (n) The classified source audit (run_numeric_source_audit, lib/judge-check-controls.sh): on
# this tree, on a clean copy, on planted removed names, on test-file matches inside and outside
# the removed-flag subtest, on a tracked file and an ignored one in a git checkout and in a tree
# with no git metadata, for a missing directory, and when its git grep fails. Every removed name
# below is written in two pieces, so that this file holds none of them whole. ---
audit_clean_rc=0
run_numeric_source_audit "$script_dir/.." "$work/real-audit" || audit_clean_rc=$?
check "classified source audit succeeds with zero non-test and zero unexpected test hits on the real packages/envoy tree (including judge-check.sh and its libs)" \
  test "$audit_clean_rc" -eq 0 -a "$AUDIT_NONTEST_HITS" -eq 0 -a "$AUDIT_UNEXPECTED_TEST_HITS" -eq 0

audit_fix="$work/audit-fixture"
removed_flag='--'"judge"
mkdir -p "$audit_fix/internal/cipher/policy" "$audit_fix/cmd/cipher"
printf 'package policy\n// --judge-skip-checks is unrelated\n' >"$audit_fix/internal/cipher/policy/ok.go"
run_numeric_source_audit "$audit_fix" "$work/fix-clean"
check "classified source audit ignores --judge-skip-checks and reports zero hits on a clean copy" \
  test "$AUDIT_NONTEST_HITS" -eq 0 -a "$AUDIT_UNEXPECTED_TEST_HITS" -eq 0

printf 'package policy\nconst x = %s\n' "Tag""Judge" >"$audit_fix/internal/cipher/policy/bad.go"
printf 'package main\n// %s\n' "$removed_flag" >"$audit_fix/cmd/cipher/bad.go"
run_numeric_source_audit "$audit_fix" "$work/fix-planted"
check "classified source audit flags both a planted non-test removed symbol and a planted removed CLI flag" \
  test "$AUDIT_NONTEST_HITS" -eq 2

rm -f "$audit_fix/internal/cipher/policy/bad.go" "$audit_fix/cmd/cipher/bad.go"
printf 'package policy\nvar _ = %s\n' "policy.Tag""Judge" >"$audit_fix/internal/cipher/policy/unexpected_test.go"
run_numeric_source_audit "$audit_fix" "$work/fix-badtest"
check "classified source audit flags an unexpected active reference inside a test file" \
  test "$AUDIT_UNEXPECTED_TEST_HITS" -eq 1

# The removed flag in cmd/cipher/secret_judge_test.go stands inside the removed-flag subtest, line
# 5, which asserts that the client refuses it, and nowhere else in that file, line 8.
rm -f "$audit_fix/internal/cipher/policy/unexpected_test.go"
cat >"$audit_fix/cmd/cipher/secret_judge_test.go" <<EOF
package main

func TestJudgeTierSecretCLI(t *testing.T) {
	t.Run("removed-flag", func(t *testing.T) {
		refused := []string{"create", "KEY", "${removed_flag}=900"}
	})
	t.Run("create", func(t *testing.T) {
		used := []string{"create", "KEY", "${removed_flag}", "900"}
	})
}
EOF
run_numeric_source_audit "$audit_fix" "$work/fix-removed-flag"
removed_flag_seen="$AUDIT_TEST_HITS:$AUDIT_UNEXPECTED_TEST_HITS:$(cut -d: -f1,2 "$work/fix-removed-flag-unexpected-test.txt" | tr '\n' ' ')"
check "classified source audit lets a removed-flag match stand inside the removed-flag subtest and flags one outside it in the same file" \
  test "$removed_flag_seen" = "2:1:cmd/cipher/secret_judge_test.go:8 "
[[ "$removed_flag_seen" == "2:1:cmd/cipher/secret_judge_test.go:8 " ]] || printf 'the audit counted test hits:unexpected:where %s\n' "$removed_flag_seen"

# A build product is no source. git_isolated, run in a subshell, takes this shell's GIT_* settings
# out and gives git a home of the test's, so no git that subshell starts in a repository this test
# made reads or reaches any other.
git_isolated() {
  unset "${!GIT_@}"
  export HOME="$work/git-home" XDG_CONFIG_HOME="$work/git-home/config" GIT_CONFIG_NOSYSTEM=1
}
mkdir -p "$work/git-home"
for audit_tree in checkout no-git; do
  audit_dir="$work/audit-$audit_tree"
  mkdir -p "$audit_dir/internal/cipher/policy"
  printf 'package policy\nconst x = %s\n' "Tag""Judge" >"$audit_dir/internal/cipher/policy/tracked.go"
  printf '/cipherd\n' >"$audit_dir/.gitignore"
  printf 'a stale local binary still naming policy.%s\n' "Parse""Judge" >"$audit_dir/cipherd"
  if [[ "$audit_tree" == checkout ]]; then
    (git_isolated && git -C "$audit_dir" init -q && git -C "$audit_dir" add .gitignore internal)
  fi
  audit_said="$(
    git_isolated
    rc=0
    run_numeric_source_audit "$audit_dir" "$work/fix-$audit_tree" || rc=$?
    echo "$rc:$AUDIT_NONTEST_HITS:$(cut -d: -f1 "$work/fix-$audit_tree-nontest.txt" | tr '\n' ' ')"
  )"
  check "in a $audit_tree tree the classified source audit counts a tracked file's removed symbol and not an ignored build product's" \
    test "$audit_said" = "0:1:internal/cipher/policy/tracked.go "
  [[ "$audit_said" == "0:1:internal/cipher/policy/tracked.go " ]] || printf 'the audit of the %s tree answered exit:hits:files %s\n' "$audit_tree" "$audit_said"
done

audit_err_rc=0
run_numeric_source_audit "$work/does-not-exist" "$work/fix-err" || audit_err_rc=$?
check "classified source audit returns nonzero with its error, rather than zero hits, for a missing directory" \
  test "$audit_err_rc" -ne 0 -a -n "$AUDIT_ERROR"

# A git that fails: the stand-in first on PATH exits 128, as git does for an error, so the audit
# reaches its git grep and must report that exit rather than no hits.
mkdir -p "$work/failing-git"
printf '#!/usr/bin/env bash\necho "fatal: the stand-in git fails" >&2\nexit 128\n' >"$work/failing-git/git"
chmod +x "$work/failing-git/git"
audit_err_rc=0
PATH="$work/failing-git:$PATH" run_numeric_source_audit "$audit_fix" "$work/fix-git-fails" || audit_err_rc=$?
git_fails_seen="$audit_err_rc:${AUDIT_ERROR%%:*}"
check "classified source audit returns nonzero with git grep's exit, rather than silent zero hits, when git grep fails" \
  test "$git_fails_seen" = "1:primary git grep exited 128"
[[ "$git_fails_seen" == "1:primary git grep exited 128" ]] || printf 'the audit with a failing git answered %s (%s)\n' "$git_fails_seen" "$AUDIT_ERROR"

# --- (o) listed_for (judge-check.sh) is the reader of every "listed / not listed" property of
# a3, b3 and k10. An answer of GET /v1/pending that holds no list (a 500 or a 403 with an error
# body) is not "not listed": the property was not read. ---
for function in account_get listed_for; do
  definition="$(sed -n "/^${function}() {/,/^}/p" "$script_dir/judge-check.sh")"
  [[ -n "$definition" ]] || { printf 'FAIL: judge-check.sh defines no %s()\n' "$function"; exit 1; }
  eval "$definition"
done
pending_dir="$work/pending"
mkdir -p "$pending_dir"
cat >"$pending_dir/stand.py" <<'PY'
import http.server, json, urllib.parse
ANSWERS = {
    "lists@example.test": (200, {"pending": [{"record_id": "r1", "identifiers": ["KEY_A"]}]}),
    "empty@example.test": (200, {"pending": []}),
    "broken@example.test": (500, {"code": "INTERNAL", "error": "the pending list could not be read"}),
    "refused@example.test": (403, {"code": "NOT_APPROVER", "error": "this account may not read that list"}),
}
class H(http.server.BaseHTTPRequestHandler):
    def log_message(self, *a): pass
    def do_GET(self):
        url = urllib.parse.urlparse(self.path)
        who = urllib.parse.parse_qs(url.query).get("approver", [""])[0]
        code, body = ANSWERS.get(who, (404, {"code": "NOT_FOUND"})) if url.path == "/v1/pending" else (404, {})
        raw = json.dumps(body).encode()
        self.send_response(code)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(raw)))
        self.end_headers()
        self.wfile.write(raw)
s = http.server.HTTPServer(("127.0.0.1", 0), H)
print(s.server_port, flush=True)
s.serve_forever()
PY
python3 "$pending_dir/stand.py" >"$pending_dir/port" &
pending_stand=$!
for _ in $(seq 1 50); do [[ -s "$pending_dir/port" ]] && break; sleep 0.1; done
printf 'a-stand-in-account-token' >"$pending_dir/token"
listed_seen="$(
  # shellcheck disable=SC2034 # account_get, eval'd above, reads both
  AGENT_SECRETS_URL="http://127.0.0.1:$(cat "$pending_dir/port")" AGENT_SECRETS_ACCOUNT_TOKEN_FILE="$pending_dir/token"
  for who in lists empty broken refused; do printf '%s=%s ' "$who" "$(listed_for "$who@example.test" r1)"; done
)"
kill "$pending_stand" 2>/dev/null || true
# shellcheck disable=SC2016 # expanded by the inner shell from its arguments
check "listed_for answers yes and no from a pending list, and neither for a GET /v1/pending answer that holds no list (500, 403)" \
  bash -c '[[ "$1" == "lists=yes empty=no "* && "$1" != *"broken=no"* && "$1" != *"broken=yes"* && "$1" != *"refused=no"* && "$1" != *"refused=yes"* ]]' _ "$listed_seen"
[[ "$listed_seen" != *"broken=no"* ]] || printf 'listed_for answered: %s\n' "$listed_seen"

# --- (p) b5_scan_value (lib/judge-check-keys.sh) decides b5's "no record holds the planted
# value". A read of the records that failed is no clean scan. ---
definition="$(sed -n '/^b5_scan_value() {/,/^}/p' "$script_dir/lib/judge-check-keys.sh")"
[[ -n "$definition" ]] || { printf 'FAIL: lib/judge-check-keys.sh defines no b5_scan_value()\n'; exit 1; }
eval "$definition"
scan_needle="b5-planted-unique-secret-0123456789abcdef01234567"
scan_run() { # <psql mode: leaks|fails>: what b5_scan_value decided over a stand-in psql_stack
  (
    # shellcheck disable=SC2034 # b5_scan_value reads it
    WORK_DIR="$work/scan-$1"
    mkdir -p "$WORK_DIR"
    records() { printf '[]\n'; }
    case "$1" in
      leaks) psql_stack() { printf '{"detail":{"leaked":"%s"}}\n' "$scan_needle"; } ;;
      fails) psql_stack() { echo 'psql: error: connection to server at "127.0.0.1", port 5999 failed: Connection refused' >&2; return 2; } ;;
    esac
    if b5_scan_value "$scan_needle" 2>/dev/null; then echo clean; else echo not-clean; fi
  )
}
scan_seen="leaks=$(scan_run leaks) fails=$(scan_run fails)"
check "b5_scan_value finds a planted value in a row, and reads no clean scan from records it could not read (psql failed)" \
  test "$scan_seen" = "leaks=not-clean fails=not-clean"
[[ "$scan_seen" == "leaks=not-clean fails=not-clean" ]] || printf 'b5_scan_value answered: %s\n' "$scan_seen"

# --- (q) b2's request-shape reader (check_b2, lib/judge-check-keys.sh) proves "one key per call,
# its guidance only". A call that names its own key and guidance in .keys and also carries the
# other key's guidance elsewhere in the user object is no "k1". The program is read out of the
# lib between its "--arg gb" line and its closing "end')". ---
shape_program="$(awk '
  !started && /--arg gb "\$AIRLOCK_SECOND_JUDGE_GUIDANCE" .$/ { started = 1; next }
  started && /^\t\tend.\)"$/ { print "end"; exit }
  started { print }
' "$script_dir/lib/judge-check-keys.sh")"
[[ "$shape_program" == *'.[-2:] | map(.body | fromjson)'* && "$shape_program" == *'"mixed"'* ]] ||
  { printf 'FAIL: the b2 request-shape program could not be read out of lib/judge-check-keys.sh\n'; exit 1; }
shape_ka=AIRLOCK_JUDGED_TOKEN shape_kb=AIRLOCK_SECOND_JUDGED_TOKEN
shape_ga="grant for the stack check runs that name the run in the reason"
shape_gb="grant for the stack release job"
shape_call() { # <key> <guidance> <other guidance, or "" for none>: one model stand record
  jq -nc --arg k "$1" --arg g "$2" --arg o "$3" '
    ({keys: [{name: $k, judge_seconds: 900, guidance: $g}], reason: "the stack check run"}
      + (if $o == "" then {} else {related_guidance: [$o]} end)) as $user |
    {body: ({model: "the-stand-in-judge-model", max_tokens: 1024, system: "You decide one key.",
      messages: [{role: "user", content: ($user | tojson)}]} | tojson)}'
}
shape_of() { # <records json>
  jq -r --arg ka "$shape_ka" --arg kb "$shape_kb" --arg ga "$shape_ga" --arg gb "$shape_gb" "$shape_program" <<<"$1"
}
shape_clean="$(shape_of "$(jq -sc . <(shape_call "$shape_ka" "$shape_ga" "") <(shape_call "$shape_kb" "$shape_gb" ""))")"
shape_leak="$(shape_of "$(jq -sc . <(shape_call "$shape_ka" "$shape_ga" "$shape_gb") <(shape_call "$shape_kb" "$shape_gb" ""))")"
check "b2's request-shape reader passes two calls of one key and one guidance each, and fails a call that also carries the other key's guidance" \
  test "clean=$shape_clean leak=$shape_leak" != "clean=k1,k2 leak=k1,k2" -a "$shape_clean" = "k1,k2"
[[ "$shape_leak" != "k1,k2" ]] || printf 'b2 shape reader answered %s for a call holding the other key'"'"'s guidance\n' "$shape_leak"

# --- (r) pg_identity reads spellings of one server and database as one identity, and another
# database, port or host as another. ---
# shellcheck source-path=SCRIPTDIR source=lib/pg-url.sh
. "$script_dir/lib/pg-url.sh"
identity_stack='postgres://tester:not-a-secret@127.0.0.1:5999/postgres?sslmode=disable'
same_identity() { # <url>: pg_identity of url shares a line with identity_stack's
  local a b
  a="$(pg_identity "$1")" && b="$(pg_identity "$identity_stack")" && grep -qxF -f <(printf '%s\n' "$a") <<<"$b"
}
different_identity() { ! same_identity "$1"; }
check "pg_identity reads localhost, a port in the query string and another user and password as the same server and database" \
  same_identity 'postgresql://omp:other-pass-not-a-secret@LOCALHOST/postgres?port=5999'
check "pg_identity reads a dbname= in the query string and a Unix socket directory as the same server and database" \
  same_identity 'postgres://omp@%2Frun%2Fpostgresql:5999/other?dbname=postgres'
check "pg_identity keeps the body's port when host= replaces its host" \
  same_identity 'postgres://u@127.0.0.1:5999/postgres?host=localhost'
check "pg_identity reads an empty second body port as 5432, not the first host's port" \
  test "$(pg_identity 'postgres://u@db.internal.example:5999,localhost:/postgres')" = $'db.internal.example|5999|postgres\nlocal|5432|postgres'
check "pg_identity reads an empty second query port as 5432, not the first host's port" \
  test "$(pg_identity 'postgres://u@db.internal.example,localhost/postgres?port=5999,')" = $'db.internal.example|5999|postgres\nlocal|5432|postgres'
check "pg_identity decodes a query user once for the default database" \
  test "$(pg_identity 'postgres://u@localhost:5999/?user=%2575')" = 'local|5999|%75'
check "pg_identity reads another database of the same server as another identity" \
  different_identity 'postgres://tester@127.0.0.1:5999/omp_sessions'
check "pg_identity reads another port of the same host as another identity" \
  different_identity 'postgres://tester@127.0.0.1:5432/postgres'
check "pg_identity reads another host as another identity" \
  different_identity 'postgres://tester@db.internal.example:5999/postgres'

# --- (s) stack_binaries_from_this_tree (judge-check.sh) takes a DEV_BROKER_BINARIES bundle only
# when the tree built every binary of it. A stand-in go answers `go tool buildid <binary>` with
# the four-part ID written in the binary, and `go list -export` with the tree's ID of each
# command's main package (the file tree-ids holds); a bundle of matching IDs passes, one stale
# binary is refused with 2 naming it and both IDs, and a tree whose ID go list cannot answer is
# refused, never passed. ---
definition="$(sed -n '/^stack_binaries_from_this_tree() {/,/^}/p' "$script_dir/judge-check.sh")"
[[ -n "$definition" ]] || { printf 'FAIL: judge-check.sh defines no stack_binaries_from_this_tree()\n'; exit 1; }
eval "$definition"
bundle_dir="$work/bundle"
mkdir -p "$bundle_dir/bin" "$bundle_dir/bundle" "$bundle_dir/envoy"
cat >"$bundle_dir/bin/go" <<EOF
#!/usr/bin/env bash
case "\$1 \$2" in
"tool buildid") cat "\$3" ;;
"list -export") grep "^\${5#./cmd/} " "$bundle_dir/tree-ids" | cut -d' ' -f2 ;;
*) exit 1 ;;
esac
EOF
chmod +x "$bundle_dir/bin/go"
: >"$bundle_dir/tree-ids"
for entry in broker=cipherd dev-oidc-issuer=dev-oidc-issuer dev-airlock-stands=dev-proxy-stands \
  agent-secrets=cipher agent-secrets-helper=cipher-helper agent-secrets-devrelay=cipher-devrelay; do
  printf '%s main-action-%s/main-content-%s\n' "${entry#*=}" "${entry#*=}" "${entry#*=}" >>"$bundle_dir/tree-ids"
  printf 'link-action/main-action-%s/main-content-%s/link-content' "${entry#*=}" "${entry#*=}" >"$bundle_dir/bundle/${entry%%=*}"
done
bundle_run() { # the exit status and the refusal lines of stack_binaries_from_this_tree on the bundle
  local rc=0
  (PATH="$bundle_dir/bin:$PATH" DEV_BROKER_BINARIES="$bundle_dir/bundle" ENVOY_DIR="$bundle_dir/envoy" \
    stack_binaries_from_this_tree) >"$bundle_dir/out" 2>&1 || rc=$?
  printf '%s:%s' "$rc" "$(grep -c '^judge-check: refused: ' "$bundle_dir/out")"
}
check "the stack binaries check takes a bundle whose every binary this tree built" \
  test "$(bundle_run)" = "0:0"
printf 'link-action/main-action-cipherd/stale-content/link-content' >"$bundle_dir/bundle/broker"
bundle_said="$(bundle_run)"
# shellcheck disable=SC2016 # expanded by the inner shell from its arguments
check "the stack binaries check refuses with 2 a stale broker in the bundle, naming it and both build IDs" \
  bash -c '[[ "$1" == 2:1 ]] && grep -qF "refused: $2/broker was not built from this tree: its main package'"'"'s build ID is '"'"'main-action-cipherd/stale-content'"'"', and ./cmd/cipherd in $3 builds '"'"'main-action-cipherd/main-content-cipherd'"'"'" "$4"' \
  _ "$bundle_said" "$bundle_dir/bundle" "$bundle_dir/envoy" "$bundle_dir/out"
[[ "$bundle_said" == 2:1 ]] || { printf 'the stale bundle answered %s:\n' "$bundle_said"; cat "$bundle_dir/out"; }
printf 'link-action/main-action-cipherd/main-content-cipherd/link-content' >"$bundle_dir/bundle/broker"
: >"$bundle_dir/tree-ids"
check "the stack binaries check refuses a bundle when go list answers no build ID for the tree" \
  test "$(bundle_run)" = "2:6"

# --- (t) A step a property rests on is no silent pass. step (judge-check.sh) runs a command and
# answers its status, and a step that failed is a FAIL line of its own naming it; set_fake_tags
# fails, and leaves the store as it was, for a name the store does not hold and for tags that are
# no JSON object; release fails when the release answered no proxy password or no placeholder;
# forge_event_actor fails when it changed no approved event. ---
for function in pass fail step set_fake_tags release forge_event_actor; do
  definition="$(sed -n "/^${function}() {/,/^}/p" "$script_dir/judge-check.sh")"
  [[ -n "$definition" ]] || { printf 'FAIL: judge-check.sh defines no %s()\n' "$function"; exit 1; }
  eval "$definition"
done
step_seen="$(
  VERDICTS=() TOTAL=0 PASSED=0
  rc=0
  step "the first step" true || rc=$?
  one="$rc:${#VERDICTS[@]}"
  rc=0
  step "the second step" false || rc=$?
  echo "$one $rc:${VERDICTS[*]}"
)"
check "step answers a passing step's status and records nothing, and a failing step's status with a FAIL line naming it" \
  test "$step_seen" = '0:0 1:FAIL: the step "the second step" did not happen (exit 1)'
[[ "$step_seen" == '0:0 1:FAIL: the step "the second step" did not happen (exit 1)' ]] || printf 'step answered: %s\n' "$step_seen"
tags_dir="$work/set-fake-tags"
mkdir -p "$tags_dir"
printf '{"secrets":[{"name":"a","tags":{"x":"1"},"value":"v"}]}\n' >"$tags_dir/store.json"
tags_seen="$(
  # shellcheck disable=SC2034 # set_fake_tags reads both
  WORK_DIR="$tags_dir" AIRLOCK_MEMORY_SECRETS_FILE="$tags_dir/store.json"
  rc=0
  set_fake_tags a '{"x":"2"}' || rc=$?
  echo "set=$rc:$(jq -c '.secrets[0].tags' "$tags_dir/store.json")"
  rc=0
  set_fake_tags missing '{"x":"3"}' 2>/dev/null || rc=$?
  echo "missing=$rc:$(jq -c '.secrets[0].tags' "$tags_dir/store.json")"
  rc=0
  set_fake_tags a 'not json' 2>/dev/null || rc=$?
  echo "notjson=$([ "$rc" != 0 ] && echo refused):$(jq -c '.secrets[0].tags' "$tags_dir/store.json")"
)"
check "set_fake_tags sets a held name's tags, and refuses an unheld name and tags that are no JSON, leaving the store as it was" \
  test "$(tr '\n' ' ' <<<"$tags_seen")" = 'set=0:{"x":"2"} missing=1:{"x":"2"} notjson=refused:{"x":"2"} '
release_dir="$work/release"
mkdir -p "$release_dir/bin"
printf '#!/usr/bin/env bash\necho a-stand-in-proof\n' >"$release_dir/bin/agent-secrets"
printf '#!/usr/bin/env bash\ncat "%s/answer"\n' "$release_dir" >"$release_dir/bin/curl"
chmod +x "$release_dir/bin/agent-secrets" "$release_dir/bin/curl"
release_seen() { # <answer>: release's status and the placeholder it read
  printf '%s' "$1" >"$release_dir/answer"
  (
    # shellcheck disable=SC2034 # release reads it
    AGENT_SECRETS_URL=http://127.0.0.1:1
    PATH="$release_dir/bin:$PATH"
    rc=0
    release grant-1 KEY || rc=$?
    echo "$rc:$PLACEHOLDER"
  )
}
check "release answers the placeholder of a release that gave a password and one for the name, and fails for an answer that gave neither" \
  test "$(release_seen '{"airlock":{"proxy_password":"pw","names":{"KEY":{"value":"ph"}}}}') $(release_seen '{"code":"GRANT_NOT_LIVE"}') $(release_seen 'not json')" = "0:ph 1: 1:"
event_forged() { # <scoped record>|<changed count>: forge_event_actor's status on those psql answers
  (
    answers="$1"
    psql_stack() {
      case "$*" in
        *"select decision_record_id"*) printf '%s\n' "${answers%%|*}" ;;
        *) printf '%s\n' "${answers#*|}" ;;
      esac
    }
    rc=0
    forge_event_actor request-1 KEY || rc=$?
    echo "$rc"
  )
}
check "forge_event_actor succeeds for one approved event changed, and fails for a key with no scoped record and for no event changed" \
  test "$(event_forged 'rec-1|1') $(event_forged '|0') $(event_forged 'rec-1|0')" = "0 1 1"

# --- (u) a4_revoke_live (lib/judge-check-tier.sh) is the step that revokes a4's session before its
# request at creation. An update that matches no row exits 0, so the step reads back the id the
# update revoked. Each answer is a stand-in psql_stack's output and status. ---
definition="$(sed -n '/^a4_revoke_live() {/,/^}/p' "$script_dir/lib/judge-check-tier.sh")"
[[ -n "$definition" ]] || { printf 'FAIL: lib/judge-check-tier.sh defines no a4_revoke_live()\n'; exit 1; }
eval "$definition"
revoked_with() { # <psql output>|<psql status>: a4_revoke_live's status for enrollment enr-1
  (
    answer="$1"
    psql_stack() { printf '%s\n' "${answer%|*}"; return "${answer##*|}"; }
    rc=0
    a4_revoke_live enr-1 || rc=$?
    echo "$rc"
  )
}
check "a4_revoke_live succeeds where the update revoked the enrollment it names, and fails where it revoked none, revoked another, or psql failed" \
  test "$(revoked_with 'enr-1|0') $(revoked_with '|0') $(revoked_with 'enr-2|0') $(revoked_with 'enr-1|2')" = "0 1 1 1"

# --- (v) b1_row_diff (lib/judge-check-keys.sh) decides each of b1's "the table's rows read back
# whole" lines. ---
definition="$(sed -n '/^b1_row_diff() {/,/^}/p' "$script_dir/lib/judge-check-keys.sh")"
[[ -n "$definition" ]] || { printf 'FAIL: lib/judge-check-keys.sh defines no b1_row_diff()\n'; exit 1; }
eval "$definition"
rows_read='[{"id":"1","x":"a","y":null},{"id":"2","x":"b","y":"c"}]'
rows_changed='[{"id":"1","x":"a","y":null},{"id":"2","x":"B","y":"c"}]'
rows_lacking='[{"id":"1","x":"a"},{"id":"2","x":"b","y":"c"}]'
rows_short='[{"id":"1","x":"a","y":null}]'
check "b1_row_diff prints nothing for equal reads, and names a column whose value differs, a column a row lacks, and the lengths of reads of different lengths" \
  test "$(b1_row_diff "$rows_read" "$rows_read")|$(b1_row_diff "$rows_read" "$rows_changed")|$(b1_row_diff "$rows_read" "$rows_lacking")|$(b1_row_diff "$rows_read" "$rows_short")" = "|x|y|rows 2/1"
row_diff_failed() { # <read>: "failed" when b1_row_diff refuses that read beside a good one
  if b1_row_diff "$rows_read" "$1" >/dev/null 2>&1; then echo compared; else echo failed; fi
}
check "b1_row_diff fails for a read that is no JSON array: nothing read, and an object" \
  test "$(row_diff_failed '') $(row_diff_failed '{"id":"1"}')" = "failed failed"

# defined_in prints one function's definition as a script holds it: the line it opens on where
# that line closes it too, and else every line to the first that opens with "}".
defined_in() { # <file> <function>
  awk -v f="$2() {" '
    !on && index($0, f) == 1 { if ($0 !~ /\{[[:space:]]*(#.*)?$/) { print; exit } on = 1 }
    on { print }
    on && /^}/ { exit }' "$1"
}
for function in records records_count records_since model_saw model_user_of k8j_judged k8j_refusals_since k8j_refused_alone log_size observe assert; do
  definition="$(defined_in "$script_dir/judge-check.sh" "$function")"
  [[ -n "$definition" ]] || { printf 'FAIL: judge-check.sh defines no %s()\n' "$function"; exit 1; }
  eval "$definition"
done
for function in b2_shown_answered_ask b4_end_hold b4_race_handover b4_signed_form; do
  definition="$(defined_in "$script_dir/lib/judge-check-keys.sh" "$function")"
  [[ -n "$definition" ]] || { printf 'FAIL: lib/judge-check-keys.sh defines no %s()\n' "$function"; exit 1; }
  eval "$definition"
done
for function in a4_vetoed a1_tag_rules_without_azure; do
  definition="$(defined_in "$script_dir/lib/judge-check-tier.sh" "$function")"
  [[ -n "$definition" ]] || { printf 'FAIL: lib/judge-check-tier.sh defines no %s()\n' "$function"; exit 1; }
  eval "$definition"
done

# --- (w) A read of a stand-in's records, or of a broker's settings, that failed is no count and
# no entry. The stand-in answers each path what answers.json, rewritten between reads, holds:
# [status, body text]. ---
records_dir="$work/records-stand"
mkdir -p "$records_dir"
cat >"$records_dir/stand.py" <<'PY'
import http.server, json, sys
ANSWERS = sys.argv[1]
class H(http.server.BaseHTTPRequestHandler):
    def log_message(self, *a): pass
    def do_GET(self):
        with open(ANSWERS) as f:
            status, body = json.load(f).get(self.path, [404, '{"code": "NOT_FOUND"}'])
        raw = body.encode()
        self.send_response(status)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(raw)))
        self.end_headers()
        self.wfile.write(raw)
s = http.server.HTTPServer(("127.0.0.1", 0), H)
print(s.server_port, flush=True)
s.serve_forever()
PY
stand_answers() { printf '%s\n' "$1" >"$records_dir/answers.json"; }
stand_answers '{}'
python3 "$records_dir/stand.py" "$records_dir/answers.json" >"$records_dir/port" &
records_stand=$!
for _ in $(seq 1 50); do [[ -s "$records_dir/port" ]] && break; sleep 0.1; done
records_url="http://127.0.0.1:$(cat "$records_dir/port")"
records_answers="$(jq -nc '{
  "/records/listed": [200, "[{},{},{}]"],
  "/records/none": [200, "null"],
  "/records/broken": [500, "{\"code\":\"INTERNAL\",\"error\":\"the records could not be read\"}"],
  "/records/object": [200, "{\"records\":[]}"],
  "/records/empty": [200, ""],
  "/listed/v1/settings": [200, "{\"judge_keys\":{\"KEY_A\":{\"tier\":\"judge\"}}}"],
  "/nojudge/v1/settings": [200, "{\"secrets_prefix\":\"p/\"}"],
  "/broken/v1/settings": [500, "{\"code\":\"INTERNAL\",\"error\":\"the settings could not be read\"}"]
}')"
stand_answers "$records_answers"
count_of() { # <stand>: what records_count answered, "fail" where it failed
  local n
  if n="$(records_count "$1" 2>/dev/null)"; then echo "$n"; else echo fail; fi
}
records_seen="$(
  # shellcheck disable=SC2034 # records, eval'd above, reads it
  AIRLOCK_RECORDS_URL="$records_url"
  printf '%s ' "listed=$(count_of listed)" "none=$(count_of none)" "broken=$(count_of broken)" "object=$(count_of object)" "empty=$(count_of empty)"
  printf '%s ' "down=$(AIRLOCK_RECORDS_URL=http://127.0.0.1:1 count_of listed)"
  printf '%s ' "since=$(records_since listed 1 2>/dev/null)" "since-no-mark=$(records_since listed '' 2>/dev/null)" "since-broken=$(records_since broken 1 2>/dev/null)"
)"
records_want="listed=3 none=0 broken=fail object=fail empty=fail down=fail since=2 since-no-mark=unread since-broken=unread "
check "records_count counts a stand's records and its null as none, and fails for a 500 error body, a 200 with no array or no body, and no server; records_since answers unread for a missing mark or a failed read" \
  test "$records_seen" = "$records_want"
[[ "$records_seen" == "$records_want" ]] || printf 'records_count and records_since answered: %s\n' "$records_seen"
key_calls_seen="$(
  # shellcheck disable=SC2034 # records, eval'd above, reads it
  AIRLOCK_RECORDS_URL="$records_url"
  stand_answers "$(jq -nc '{"/records/model": [200, ([{body: "{\"x\":\"KEY_A\"}"}, {body: "KEY_A again"}, {body: "KEY_B"}] | tojson)]}')"
  printf 'two=%s ' "$(model_key_calls KEY_A 2>/dev/null || echo fail)"
  stand_answers '{"/records/model": [200, "null"]}'
  printf 'none=%s ' "$(model_key_calls KEY_A 2>/dev/null || echo fail)"
  stand_answers '{"/records/model": [500, "{\"code\":\"INTERNAL\",\"error\":\"KEY_A could not be read\"}"]}'
  printf 'broken=%s' "$(model_key_calls KEY_A 2>/dev/null || echo fail)"
)"
check "model_key_calls counts the calls naming a key, null as none, and fails for a records read that failed" \
  test "$key_calls_seen" = "two=2 none=0 broken=fail"
[[ "$key_calls_seen" == "two=2 none=0 broken=fail" ]] || printf 'model_key_calls answered: %s\n' "$key_calls_seen"
stand_answers "$records_answers"
judged_seen="$(
  for base in listed nojudge broken; do printf '%s=%s ' "$base" "$(k8j_judged KEY_A "$records_url/$base" 2>/dev/null)"; done
  printf 'other=%s down=%s' "$(k8j_judged KEY_B "$records_url/listed" 2>/dev/null)" "$(k8j_judged KEY_A http://127.0.0.1:1 2>/dev/null)"
)"
judged_want='listed={"tier":"judge"} nojudge=null broken=unread other=null down=unread'
check "k8j_judged answers a name's judge_keys entry, null for none and for a broker that lists none, and unread, never null, for a settings read that failed" \
  test "$judged_seen" = "$judged_want"
[[ "$judged_seen" == "$judged_want" ]] || printf 'k8j_judged answered: %s\n' "$judged_seen"
k8_judged_definition="$(defined_in "$script_dir/airlock-check.sh" k8_judged)"
[[ -n "$k8_judged_definition" ]] || { printf 'FAIL: airlock-check.sh defines no k8_judged()\n'; exit 1; }
eval "$k8_judged_definition"
k8_judged_seen="$(
  for base in listed nojudge broken; do printf '%s=%s ' "$base" "$(k8_judged KEY_A "$records_url/$base" 2>/dev/null)"; done
  printf 'other=%s down=%s' "$(k8_judged KEY_B "$records_url/listed" 2>/dev/null)" "$(k8_judged KEY_A http://127.0.0.1:1 2>/dev/null)"
)"
check "airlock-check.sh's k8_judged answers k8's settings reads as k8j_judged does: an entry, null for none, and unread, never null, for a read that failed" \
  test "$k8_judged_seen" = "$judged_want"
[[ "$k8_judged_seen" == "$judged_want" ]] || printf 'k8_judged answered: %s\n' "$k8_judged_seen"

# --- (x) What the broker showed the model is read off the call's user object. A reason that cites
# the ask carries its id as text in every call, which is all model_saw reads. ---
user_call() { # <user object json> <string|blocks>: one model stand record whose user message holds the object
  jq -nc --argjson u "$1" --arg form "$2" '
    {body: ({model: "the-stand-in-judge-model", system: "You decide one key.", messages: [{role: "user",
      content: (if $form == "blocks" then [{type: "text", text: ($u | tojson)}] else ($u | tojson) end)}]} | tojson)}'
}
cited='{"keys":[{"name":"AIRLOCK_B2_ASK","judge_seconds":600,"guidance":"grant only on an answered ask"}],"reason":"proceed per dispatch://OPEN-1/ask/ask-answered"}'
opened="$(jq -c '. + {ask: {id: "ask-answered", issue_key: "OPEN-1", state: "open", answered_by: ""}}' <<<"$cited")"
answered="$(jq -c '. + {ask: {id: "ask-answered", issue_key: "OPEN-1", state: "answered", answered_by: "approver@example.test"}}' <<<"$cited")"
other='{"keys":[{"name":"OTHER_KEY","judge_seconds":600,"guidance":"g"}],"reason":"other work"}'
shown_for() { # <records json>: "shown", "not-shown" or "no-call" for AIRLOCK_B2_ASK's last call
  local user
  stand_answers "$(jq -nc --arg r "$1" '{"/records/model": [200, $r]}')"
  user="$(model_user_of AIRLOCK_B2_ASK)" || { echo no-call; return; }
  if b2_shown_answered_ask "$user"; then echo shown; else echo not-shown; fi
}
shown_seen="$(
  # shellcheck disable=SC2034 # records and b2_shown_answered_ask, eval'd above, read them
  AIRLOCK_RECORDS_URL="$records_url" AIRLOCK_DISPATCH_ANSWERED_ASK=ask-answered AIRLOCK_DISPATCH_OPEN_ISSUE=OPEN-1 AIRLOCK_APPROVER=approver@example.test
  printf 'cited=%s ' "$(shown_for "[$(user_call "$cited" string)]")"
  printf 'cited-saw=%s ' "$(model_saw ask-answered)"
  printf 'open=%s ' "$(shown_for "[$(user_call "$opened" blocks)]")"
  printf 'answered=%s ' "$(shown_for "[$(user_call "$answered" blocks)]")"
  printf 'answered-then-other=%s ' "$(shown_for "[$(user_call "$answered" string),$(user_call "$other" string)]")"
  printf 'none=%s' "$(shown_for null)"
)"
shown_want="cited=not-shown cited-saw=yes open=not-shown answered=shown answered-then-other=shown none=no-call"
check "b2's answered-ask reader passes the stand's answered ask in the user object of the key's last call, and fails a reason that cites it with no ask object (whose text model_saw still finds), an open ask, and no call" \
  test "$shown_seen" = "$shown_want"
[[ "$shown_seen" == "$shown_want" ]] || printf 'the answered-ask reader answered: %s\n' "$shown_seen"
kill "$records_stand" 2>/dev/null || true

# --- (y) A variant's refusal is read off the lines its log holds past the mark taken before it. ---
refusal_log="$work/refusals.log"
refusal_line() { jq -nc --arg n "$1" --arg r "$2" '{message: "agent secret policy refused", name: $n, reason: $r}'; }
refusal_line example/agent-secrets/airlock-k8j-token guidance-required >"$refusal_log"
refusal_mark="$(log_size "$refusal_log")"
refusals_seen="before=$(k8j_refusals_since airlock-k8j-token "$refusal_log" "$refusal_mark")"
if k8j_refused_alone "$(k8j_refusals_since airlock-k8j-token "$refusal_log" "$refusal_mark")" guidance-required; then refusals_seen+=" alone"; else refusals_seen+=" none"; fi
refusal_line example/agent-secrets/airlock-other-token judge-max-grant-required >>"$refusal_log"
refusal_line example/agent-secrets/airlock-k8j-token guidance-required >>"$refusal_log"
refusals_seen+=" after=$(k8j_refusals_since airlock-k8j-token "$refusal_log" "$refusal_mark")"
if k8j_refused_alone "$(k8j_refusals_since airlock-k8j-token "$refusal_log" "$refusal_mark")" guidance-required; then refusals_seen+=" alone"; else refusals_seen+=" none"; fi
refusal_line example/agent-secrets/airlock-k8j-token max-grant-malformed >>"$refusal_log"
if k8j_refused_alone "$(k8j_refusals_since airlock-k8j-token "$refusal_log" "$refusal_mark")" guidance-required; then refusals_seen+=" mixed-alone"; else refusals_seen+=" mixed-not"; fi
refusals_seen+=" no-mark=$(k8j_refusals_since airlock-k8j-token "$refusal_log" "" || echo fail)"
refusals_want='before=[] none after=["guidance-required"] alone mixed-not no-mark=fail'
check "k8j_refusals_since reads a log's refusals of one name past a mark alone, so a reread that logged none fails k8j_refused_alone where an earlier variant's line would pass, and so does a line of another reason" \
  test "$refusals_seen" = "$refusals_want"
[[ "$refusals_seen" == "$refusals_want" ]] || printf 'k8j_refusals_since answered: %s\n' "$refusals_seen"

# --- (z) b4's race: each of its two processes is waited for on its own. Each answer is a stand-in
# psql_stack's output and status and a stand-in release_barrier's status. ---
race_with() { # <psql output>|<psql status>|<release status>: b4_race_handover's status and its FAIL lines
  (
    answer="$1"
    psql_stack() { local rest="${answer#*|}"; printf '%s\n' "${answer%%|*}"; return "${rest%%|*}"; }
    release_barrier() { return "${answer##*|}"; }
    # shellcheck disable=SC2034 # b4_race_handover reads it
    AIRLOCK_MODEL_BARRIERS_URL=http://127.0.0.1:1/barriers
    VERDICTS=() TOTAL=0 PASSED=0
    rc=0
    b4_race_handover request-1 b4-ho || rc=$?
    printf '%s:%s' "$rc" "${VERDICTS[*]}"
  )
}
race_seen="$(race_with '1|0|0') / $(race_with '0|0|0') / $(race_with '|2|0') / $(race_with '1|0|1')"
race_want="0: / 1:FAIL: the step \"b4: end the judge's hold on request-1\" did not happen (exit 1) / 1:FAIL: the step \"b4: end the judge's hold on request-1\" did not happen (exit 1) / 1:FAIL: the step \"b4: release barrier b4-ho\" did not happen (exit 1)"
check "b4_race_handover passes where the hold ended and the barrier was released, and fails, naming the step, where the hold's update moved no row or failed, and where the release failed" \
  test "$race_seen" = "$race_want"
[[ "$race_seen" == "$race_want" ]] || printf 'b4_race_handover answered: %s\n' "$race_seen"

# --- (aa) a4's held veto lines rest on the judge's row for the held call. ---
eval "$(sed -n '/^A4_APPROVAL_UNAPPLIED=(/,/)$/p' "$script_dir/lib/judge-check-tier.sh")"
[[ "${#A4_APPROVAL_UNAPPLIED[@]}" -gt 0 ]] || { printf 'FAIL: lib/judge-check-tier.sh sets no A4_APPROVAL_UNAPPLIED\n'; exit 1; }
vetoed_with() { # <state> <grants> <verdict> <applied> <detail> <judge lines json> [mode...]: PASS or FAIL
  (
    # shellcheck disable=SC2034 # a4_vetoed reads them
    A4_HELD_ID=request-1 A4_STATE="$1" A4_GRANTS="$2" A4_VERDICT="$3" A4_APPLIED="$4" A4_DETAIL="$5" A4_LOGGED="$6"
    shift 6
    VERDICTS=() OBSERVED=() TOTAL=0 PASSED=0
    a4_vetoed 0 "a4 held case" "$@"
    printf '%s' "${VERDICTS[0]%%:*}"
  )
}
revoked_detail="the requesting enrollment is no longer live"
unapplied="$(jq -nc --arg m "${A4_APPROVAL_UNAPPLIED[0]}" '[$m]')"
wrote='["broker judge: wrote a verdict"]'
vetoed_seen="$(vetoed_with pending 0 grant false '' '[]') $(vetoed_with pending 0 none false '' '[]') $(vetoed_with pending 0 '' '' '' '[]')"
vetoed_seen+=" $(vetoed_with denied 0 grant true "$revoked_detail" '[]') $(vetoed_with denied 0 grant true "$revoked_detail" '[]' ended denied "$revoked_detail")"
vetoed_seen+=" $(vetoed_with denied 0 grant true "another detail" '[]' ended denied "$revoked_detail") $(vetoed_with granted 1 grant true '' '[]')"
vetoed_seen+=" $(vetoed_with pending 0 '' '' '' "$unapplied" unrecorded) $(vetoed_with pending 0 '' '' '' "$wrote" unrecorded) $(vetoed_with pending 0 grant false '' "$unapplied" unrecorded)"
vetoed_want="PASS FAIL FAIL FAIL PASS FAIL FAIL PASS FAIL FAIL"
check "a4_vetoed passes the judge's verdict grant refused (applied false), or ending as its case names, and fails a model call with no verdict grant, no judged row, an applied result with no ending named, another ending's detail, and a grant" \
  test "$vetoed_seen" = "$vetoed_want"
[[ "$vetoed_seen" == "$vetoed_want" ]] || printf 'a4_vetoed answered: %s\n' "$vetoed_seen"

# --- (bb) b4's page form is signed as the approval page signs its token, checked by an HMAC this
# test makes on its own. The session secret is 32 bytes, as the page's are. ---
signed_record=0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef
signed_seen="$(
  # shellcheck disable=SC2034 # b4_signed_form reads it
  SIGNED_IN_COOKIE="__Host-broker-session=$(printf 'a-32-byte-stand-in-session-key!!' | base64 | tr '+/' '-_' | tr -d '=\n')"
  fields="$(b4_signed_form "$signed_record")" || fields=""
  python3 - "$fields" "$signed_record" <<'PY'
import hashlib, hmac, sys, urllib.parse
fields, record = sys.argv[1], sys.argv[2]
form = urllib.parse.parse_qs(fields)
digest = form.get("scope_digest", [""])[0].partition("=")[2]
message = "approve-page/v2\n%s\n%s=%s" % (form.get("expires", [""])[0], record, digest)
want = hmac.new(b"a-32-byte-stand-in-session-key!!", message.encode(), hashlib.sha256).hexdigest()
good = form.get("printed") == [record] and form.get("scope_digest", [""])[0].startswith(record + "=") and len(digest) == 64
print("signed" if good and form.get("token") == [want] else "unsigned: " + fields)
PY
)"
check "b4_signed_form signs one record's page form with the cookie's session secret, as the page's token signs it" \
  test "$signed_seen" = signed
[[ "$signed_seen" == signed ]] || printf 'b4_signed_form answered: %s\n' "$signed_seen"

# --- (cc) b5's planted-value scan reads the records once the check's last write is done. ---
b5_order="$(awk '
  /^check_b5\(\) \{/ { on = 1 }
  on && !revoke && /revoke-by-approver/ { revoke = NR }
  on && !scan && /b5_scan_value "\$planted" \|\| scan_rc=/ { scan = NR }
  on && /^}/ { print (revoke && scan > revoke) ? "after" : "before"; exit }' "$script_dir/lib/judge-check-keys.sh")"
check "check_b5 scans for the planted value after its revoke, the last step of the check that writes a record" \
  test "$b5_order" = after

# --- (dd) The Azure controls' copy of TagRules is TagRules less its Azure rule: diffed against the
# copy's TagRules renamed, it lacks that rule's three lines and nothing else. ---
azure_dir="$work/azure-rule"
mkdir -p "$azure_dir/tree/internal/cipher/policy" "$azure_dir/none/internal/cipher/policy"
cp "$script_dir/../internal/cipher/policy/policy.go" "$azure_dir/tree/internal/cipher/policy/policy.go"
function_of() { awk -v f="func $2(" 'index($0, f) == 1 { on = 1 } on { print } on && /^}/ { exit }' "$1"; }
azure_rc=0
a1_tag_rules_without_azure "$azure_dir/tree" 2>/dev/null || azure_rc=$?
azure_diff="$(diff <(function_of "$azure_dir/tree/internal/cipher/policy/policy.go" TagRules | sed 's/^func TagRules(/func tagRulesNoAzure(/') \
  <(function_of "$azure_dir/tree/internal/cipher/policy/policy.go" tagRulesNoAzure) | grep '^[<>]' | tr '\t' ' ' | tr '\n' '|' || true)"
{
  printf 'package policy\n\n'
  function_of "$azure_dir/tree/internal/cipher/policy/policy.go" TagRules |
    perl -0777 -pe 's/\n\tif t\.Type == TypeAzureLogin && t\.Tier == TierJudge \{\n\t\treturn ReasonAzureLoginJudgeTier\n\t\}//'
} >"$azure_dir/none/internal/cipher/policy/policy.go"
azure_none_rc=0
a1_tag_rules_without_azure "$azure_dir/none" 2>"$azure_dir/none.err" || azure_none_rc=$?
azure_seen="$azure_rc:$azure_diff:$([ "$azure_none_rc" != 0 ] && grep -q 'TagRules Azure rule != 1' "$azure_dir/none.err" && echo refused || echo taken)"
azure_want="0:<  if t.Type == TypeAzureLogin && t.Tier == TierJudge {|<   return ReasonAzureLoginJudgeTier|<  }|:refused"
check "a1_tag_rules_without_azure appends a copy of TagRules lacking the Azure rule's three lines and nothing else, and refuses a TagRules with no Azure rule" \
  test "$azure_seen" = "$azure_want"
[[ "$azure_seen" == "$azure_want" ]] || printf 'a1_tag_rules_without_azure answered: %s\n' "$azure_seen"

if [[ "$failed" -ne 0 ]]; then
  printf 'judge-check.test: %s failed\n' "$failed"
  exit 1
fi
echo 'judge-check.test: passed'
