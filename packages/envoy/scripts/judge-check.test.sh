#!/usr/bin/env bash
# packages/envoy/scripts/judge-check.test.sh
#
# Proves, with no stack, no broker build and no Postgres, how judge-check.sh and
# proxy-chain-check.sh start the stack, a broker and a judge of their own (lib/check-stack.sh,
# which both source), the one helper they, airlock-check.sh and dev-stack.sh start a process with
# (lib/exec-env.sh's exec_with_env), and how judge-check.sh says a run's result:
#   (a) start_extra_broker gives the broker exactly the stack broker's environment and the
#       overrides it names, none of them a model setting of the judge's, copied from a stand-in
#       stack broker whose BROKER_DATABASE_URL holds a password, and that password is in no
#       process's arguments: not the broker's own, and not those of any env the start ran, which a
#       recording env first on PATH would show (env -i once carried every setting there); and
#       start_extra_judge gives the judge it starts, `EXTRA_JUDGE_BIN serve`, exactly the stack
#       judge's environment and its overrides, holding a credential of that environment in no
#       process's arguments;
#   (b) a readonly variable the starting shell exports reaches the started program no more: no
#       unset removes it, and exec_with_env takes off its export instead;
#   (c) a start that names a readonly variable among its settings is refused, naming the variable,
#       and runs nothing, in a subshell that keeps set -e as the callers' do;
#   (d) a stack broker whose environment holds SHELLOPTS and BASHOPTS, bash's own readonly
#       variables, still gives an extra broker that starts, holding neither;
#   (e) under bash -x, broker_env_of and with_broker_env trace nothing of what they copy;
#   (f) stack_start passes its options to dev-airlock.sh and reads its banner: every export, each
#       broker's API and proxy address, pid and log, the broker binary, and the judge line's pid and
#       log, a log path with a space whole;
#   (g) judge-check.sh and proxy-chain-check.sh each source lib/check-stack.sh and define none of
#       its seven functions themselves, so a copy that comes back is caught here;
#   (h) judge-check.sh's report says UNKNOWN, and fails, when the run evaluated no property, and
#       counts a run with one property failing as failed;
#   (i) log_records returns the complete JSON lines of its named message alone, omits malformed
#       lines and answers one empty array for a missing log;
#   (j) k10's control tree (k10_control_tree), made from this module's own load.go, differs from it
#       by the policy loader's read of the judge tag alone, and k10's control (k10_tag_control)
#       builds its broker in that copy. For a tree with no such read to take out, or one whose read
#       the edit does not match, the control reports UNKNOWN and builds nothing. k10g's control tree,
#       made from this module's own judge_held.go and machine_state.go, takes the admin refusal out
#       of the held facts, the decision transaction and Create, and k43's, made from its own
#       judge.go, replaces the per-key calls with one; each refuses a tree it finds nothing to take
#       out of;
#   (k) page_of and post_decision send every signed scope_digest from the page.
#       The stand-in refuses a missing digest with 403 PAGE_TOKEN_INVALID;
#   (n) judged_summary prints a key's person call, and judged_failed_check names the check a row's
#       run ended at when it is bound, admitted or issue, the checks the judge's process and cipherd
#       name beside the six;
#   (l) k10's assertion for its withheld case (k10_withheld_handed_over) passes the outcome the
#       broker gives a request whose name is withheld from the session: the judge's withheld check
#       stops the run before the model is asked, and the judge settles no withheld name, so the
#       refusal that check ends the run with writes nothing and the request goes to its person. It
#       fails that refusal committed as a denial, a request the run never handed over, and a
#       request the model was asked about.
#   (m) runtime's completeness assertion refuses a missing scenario or reserved row;
#   (o) runtime appears in the header, usage, accepted ids and dispatch.
#   (p) runtime reads a refusal's code from its authoritative response header, not its text body.
#   (q) runtime's go wrapper reports each go build's peak RSS by its package and exits as the build
#       did, through GNU time or, without it, .github/scripts/go-cpu-exec.py's wait4 ru_maxrss.
#   (r) the last-index control removes the last index needed by the window, not a future tail
#       beyond the upper fence or an index of a generation the window does not select.
# The lib is sourced into this shell, each other function is read out of the script that defines
# it, and all of them run here. Needs bash, jq, perl, python3 and Linux's /proc.
set -euo pipefail
script_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
work="$(mktemp -d "${TMPDIR:-/tmp}/judge-check-test.XXXXXX")"
stand_in=""
page_stand=""
trap '[[ -z "$stand_in" ]] || kill "$stand_in" 2>/dev/null || true; [[ -z "$page_stand" ]] || kill "$page_stand" 2>/dev/null || true; rm -rf "$work"' EXIT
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
CHECK_NAME=judge-check
# shellcheck source-path=SCRIPTDIR source=lib/check-stack.sh
. "$script_dir/lib/check-stack.sh"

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
PATH="$work/bin:$PATH" start_extra_broker test BROKER_API_ACCOUNTS=dispatch=stand-in-account
for pid in "${EXTRA_BROKER_PIDS[@]}"; do kill "$pid" 2>/dev/null || true; done
no_password_in_arguments() {
  [[ -s "$work/broker-cmdline" ]] && ! grep -q not-a-secret "$work/broker-cmdline" &&
    ! grep -qs not-a-secret "$work/argv"
}
check "the shared extra broker start puts the stack broker's password in no process's arguments" \
  no_password_in_arguments
if ! no_password_in_arguments; then cat "$work/argv" "$work/broker-cmdline" 2>/dev/null || true; fi
want_environ="$(printf '%s\n' BROKER_AIRLOCK_LISTEN_ADDR BROKER_API_ACCOUNTS BROKER_DATABASE_URL BROKER_LISTEN_ADDR BROKER_METRICS_LISTEN_ADDR PATH STAND_IN | sort)"
got_environ="$(cat "$work/broker-environ" 2>/dev/null || true)"
check "the shared extra broker start gives the broker exactly the stack broker's environment and its overrides, and no model setting" \
  test "$got_environ" = "$want_environ"
[[ "$got_environ" == "$want_environ" ]] || printf 'the broker had: %s\n' "$(tr '\n' ' ' <<<"$got_environ")"
check "the shared extra broker start answers the addresses, the log and the pid of the broker it started" \
  test "${EXTRA_API_ADDR:-} ${EXTRA_PROXY_ADDR:-} ${EXTRA_LOG:-} ${EXTRA_PID:-}" = "127.0.0.1:1 127.0.0.1:2 $work/broker-test.log ${EXTRA_BROKER_PIDS[0]:-none}"

# --- (a) start_extra_judge, on a stand-in stack judge whose environment holds the judge's model
# setting, its admitted-keys file and a broker URL that carries a credential: the judge it starts
# runs `EXTRA_JUDGE_BIN serve` with exactly that environment and the override it names. ---
"$real_env" -i PATH="$work/bin:/usr/bin:/bin" BROKER_JUDGE_MODEL=the-stand-in-model \
  JUDGE_BROKER_URL='http://judge:not-a-secret-judge@127.0.0.1:1' JUDGE_ADMITTED_FILE=/stand-in/admitted.json sleep 60 &
judge_stand_in=$!
for _ in $(seq 1 50); do
  [[ "$(tr '\0' ' ' <"/proc/$judge_stand_in/cmdline" 2>/dev/null)" == sleep* ]] && break
  sleep 0.1
done
cat >"$work/judge" <<EOF
#!/usr/bin/env bash
tr '\0' ' ' </proc/\$\$/cmdline >"$work/judge-cmdline"
tr '\0' '\n' </proc/\$\$/environ | sort >"$work/judge-environ"
echo 'time=2026-01-01T00:00:00Z level=INFO msg="judge serving"'
exec sleep 60
EOF
chmod +x "$work/judge"
: >"$work/argv"
EXTRA_BROKER_PIDS=()
# shellcheck disable=SC2034 # each is read by start_extra_judge
AIRLOCK_JUDGE_PID="$judge_stand_in" EXTRA_JUDGE_BIN="$work/judge"
PATH="$work/bin:$PATH" start_extra_judge test JUDGE_ADMITTED_FILE=/stand-in/control.json
for pid in "${EXTRA_BROKER_PIDS[@]}"; do kill "$pid" 2>/dev/null || true; done
kill "$judge_stand_in" 2>/dev/null || true
want_judge_environ="$(printf '%s\n' BROKER_JUDGE_MODEL=the-stand-in-model JUDGE_ADMITTED_FILE=/stand-in/control.json \
  'JUDGE_BROKER_URL=http://judge:not-a-secret-judge@127.0.0.1:1' "PATH=$work/bin:/usr/bin:/bin" | sort)"
got_judge_environ="$(cat "$work/judge-environ" 2>/dev/null || true)"
# The stand-in is a script, so its command line is its interpreter's: bash, then the script and
# its arguments.
judge_ran="$(cat "$work/judge-cmdline" 2>/dev/null || true)|$got_judge_environ"
check "the shared extra judge start runs EXTRA_JUDGE_BIN serve with exactly the stack judge's environment and its override" \
  test "$judge_ran" = "bash $work/judge serve |$want_judge_environ"
[[ "$judge_ran" == "bash $work/judge serve |$want_judge_environ" ]] || printf 'the judge ran as: %s\n' "$(tr '\n' ' ' <<<"$judge_ran")"
check "the shared extra judge start puts the stack judge's credential in no process's arguments" \
  bash -c '[[ -s "$1" ]] && ! grep -q not-a-secret-judge "$1" && ! grep -qs not-a-secret-judge "$2"' _ "$work/judge-cmdline" "$work/argv"
check "the shared extra judge start answers the log and the pid of the judge it started, which its caller's cleanup stops" \
  test "${EXTRA_JUDGE_LOG:-} ${EXTRA_JUDGE_PID:-}" = "$work/judge-test.log ${EXTRA_BROKER_PIDS[0]:-none}"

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

# --- (f) stack_start, on a stand-in dev-airlock.sh that prints the banner's shape: dev-broker.sh's
# export block, two brokers, the judge, the ready line and the airlock's own exports, then waits as
# the real one waits. ---
mkdir -p "$work/stack-scripts"
cat >"$work/stack-scripts/dev-airlock.sh" <<'EOF'
#!/usr/bin/env bash
printf 'options: %s\n' "$*" >"${0%/*}/options"
cat <<'BANNER'
  export DEV_BROKER_DIR=/stand-in/broker-dir
  export AIRLOCK_PROXY_URL=http://dev-broker-front:1
dev-airlock: ready.

  broker 1:            api 127.0.0.1:4001, proxy 127.0.0.1:5001, pid 101, log /stand in/broker-1.log
  broker 2:            api 127.0.0.1:4002, proxy 127.0.0.1:5002, pid 102, log /stand in/broker-2.log
  judge: pid 103, log /stand in/judge.log
  export AIRLOCK_PROXY_URL=http://127.0.0.1:13381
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
check "stack_start evaluates every export, the airlock's last, so it wins where both name one" \
  test "${AIRLOCK_PROXY_URL:-}" = "http://127.0.0.1:13381"
check "stack_start reads the judge line's pid and log, a log path with a space whole" \
  test "${AIRLOCK_JUDGE_PID:-}|${AIRLOCK_JUDGE_LOG:-}" = "103|/stand in/judge.log"

# --- (g) Each check sources the lib and keeps no copy of what it holds. ---
for script in judge-check.sh proxy-chain-check.sh; do
  # shellcheck disable=SC2016 # the line as each script writes it, $SCRIPT_DIR unexpanded
  check "$script sources lib/check-stack.sh" grep -qxF '. "$SCRIPT_DIR/lib/check-stack.sh"' "$script_dir/$script"
  copies="$(grep -cE '^(await|stack_start|broker_env|start_extra_broker|start_extra_judge|log_records|logged_addr)\(\) \{' "$script_dir/$script" || true)"
  check "$script defines none of the lib's seven functions itself" test "$copies" = 0
done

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
# --- (j) k10's control: the tree k10_control_tree makes and the guard k10_tag_control keeps, on three
# fixture modules. One holds this module's own internal/cipher/policy/load.go, so a change to the
# loader's read of the judge tag that the control's edit no longer matches fails here, and not in
# a run of k10 by hand. One holds a load.go with no read of the tag, and one a load.go whose read
# the edit does not match. The stand-in go records the directory it was started in and how often
# that tree's load.go reads the tag, and fails the build, so no case goes on to start a broker. ---
for function in k10_control_tree k10_tag_control; do
  definition="$(sed -n "/^${function}() {/,/^}/p" "$script_dir/judge-check.sh")"
  [[ -n "$definition" ]] || { printf 'FAIL: judge-check.sh defines no %s()\n' "$function"; exit 1; }
  eval "$definition"
done
own_load="$script_dir/../internal/cipher/policy/load.go"
mkdir -p "$work/tagged-module/internal/cipher/policy" "$work/untagged-module/internal/cipher/policy" \
  "$work/unmatched-module/internal/cipher/policy" "$work/control-bin"
cp "$own_load" "$work/tagged-module/internal/cipher/policy/load.go"
printf 'package policy\n' >"$work/untagged-module/internal/cipher/policy/load.go"
printf 'package policy\n\nvar judge = ls.Tags[TagJudge]\n' >"$work/unmatched-module/internal/cipher/policy/load.go"
cat >"$work/control-bin/go" <<EOF
#!/usr/bin/env bash
printf '%s %s\n' "\$PWD" "\$(grep -c 'Tags\[TagJudge\]' internal/cipher/policy/load.go)" >"$work/control-go-ran"
exit 1
EOF
chmod +x "$work/control-bin/go"
tree_status=0
ENVOY_DIR="$work/tagged-module" k10_control_tree "$work/tagged-tree" || tree_status=$?
removed="$(diff "$own_load" "$work/tagged-tree/internal/cipher/policy/load.go" | grep '^<' || true)"
added="$(diff "$own_load" "$work/tagged-tree/internal/cipher/policy/load.go" | grep -c '^>' || true)"
takes_out_the_read_alone() {
  [[ "$tree_status" == 0 && "$(grep -c '' <<<"$removed")" == 5 && "$removed" == *"Tags[TagJudge]"* && "$added" == 0 ]] &&
    cmp -s "$own_load" "$work/tagged-module/internal/cipher/policy/load.go"
}
check "k10's control tree takes the loader's read of the judge tag out of this module's load.go, five lines and nothing else, and leaves the source as it was" \
  takes_out_the_read_alone
takes_out_the_read_alone || printf 'k10_control_tree answered %s; the copy lost:\n%s\nand gained %s line(s)\n' "$tree_status" "$removed" "$added"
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
check "k10's control reports UNKNOWN, naming the loader's read of the judge tag, and builds nothing, for a tree with no such read to take out" \
  bash -c '[[ "$1" == *UNKNOWN* && "$1" == *"Tags[TagJudge]"* && "$1" == *FAIL-CALLED* && ! -e "$2" ]]' _ "$said" "$work/control-go-ran"
said="$(control_run "$work/unmatched-module")"
# shellcheck disable=SC2016 # the bash -c text is expanded by the inner shell, from its arguments
check "k10's control reports UNKNOWN, naming the control's pattern, and builds nothing, for a tree whose read of the judge tag the edit does not match" \
  bash -c '[[ "$1" == *UNKNOWN* && "$1" == *"no longer matches the control"* && "$1" == *FAIL-CALLED* && ! -e "$2" ]]' _ "$said" "$work/control-go-ran"
said="$(control_run "$work/tagged-module")"
built_in="$(cat "$work/control-go-ran" 2>/dev/null || true)"
check "k10's control builds its broker in its own copy of the tree, whose load.go reads no judge tag" \
  test "$built_in" = "$work/control-work/k10-control-src 0"
[[ "$built_in" == "$work/control-work/k10-control-src 0" ]] || printf 'the stand-in go ran as [%s]; the control said: %s\n' "$built_in" "$said"

# k10g's and k43's control trees, each on a fixture module holding this module's own files, so a
# change to the code either edit takes out that the edit no longer matches fails here, and not in
# a run of k10g or k43 by hand; and each on a module whose file holds nothing to take out, which
# it refuses. ---
for function in k10g_places k10g_control_tree k43_control_tree; do
  definition="$(sed -n "/^${function}() {/,/^}/p" "$script_dir/judge-check.sh")"
  [[ -n "$definition" ]] || { printf 'FAIL: judge-check.sh defines no %s()\n' "$function"; exit 1; }
  eval "$definition"
done
own_requests="$script_dir/../internal/cipher/requests"
own_judge="$script_dir/../internal/cipher/judge/judge.go"
mkdir -p "$work/k10g-module/internal/cipher/requests" "$work/k10g-bare/internal/cipher/requests" \
  "$work/k43-module/internal/cipher/judge" "$work/k43-bare/internal/cipher/judge"
cp "$own_requests/judge_held.go" "$own_requests/machine_state.go" "$work/k10g-module/internal/cipher/requests/"
cp "$own_requests/judge_held.go" "$work/k10g-bare/internal/cipher/requests/"
printf 'package requests\n' >"$work/k10g-bare/internal/cipher/requests/machine_state.go"
cp "$own_judge" "$work/k43-module/internal/cipher/judge/judge.go"
printf 'package judge\n' >"$work/k43-bare/internal/cipher/judge/judge.go"
tree_status=0
ENVOY_DIR="$work/k10g-module" k10g_control_tree "$work/k10g-tree" 2>"$work/k10g-tree.err" || tree_status=$?
k10g_seen="$tree_status|$(k10g_places "$work/k10g-tree/internal/cipher/requests/judge_held.go" "$work/k10g-tree/internal/cipher/requests/machine_state.go")|$(k10g_places "$own_requests/judge_held.go" "$own_requests/machine_state.go")"
check "k10g's control tree takes the admin refusal out of this module's held facts, decision transaction and Create, and leaves the source as it was" \
  test "$k10g_seen" = "0|0 0 0|1 1 1"
[[ "$k10g_seen" == "0|0 0 0|1 1 1" ]] || printf 'k10g_control_tree answered, left in the copy and in the source: %s; it said: %s\n' "$k10g_seen" "$(cat "$work/k10g-tree.err")"
tree_status=0
ENVOY_DIR="$work/k10g-bare" k10g_control_tree "$work/k10g-bare-tree" 2>"$work/k10g-bare.err" || tree_status=$?
check "k10g's control tree refuses a tree whose Create and decision transaction hold no admin refusal to take out" \
  bash -c '[[ "$1" != 0 && "$2" == *"control patch did not take the admin refusal out"* ]]' _ "$tree_status" "$(cat "$work/k10g-bare.err")"
tree_status=0
ENVOY_DIR="$work/k43-module" k43_control_tree "$work/k43-tree" || tree_status=$?
k43_removed="$(diff "$own_judge" "$work/k43-tree/internal/cipher/judge/judge.go" | grep '^<' || true)"
check "k43's control tree replaces this module's per-key model calls with one call, that line alone, and leaves the source as it was" \
  bash -c '[[ "$1" == 0 && "$2" == "< 	row.calls = r.askEachKey(ctx, data)" ]] && grep -q "one := keyCall{key: \"every key\"}" "$3" && cmp -s "$4" "$5"' \
  _ "$tree_status" "$k43_removed" "$work/k43-tree/internal/cipher/judge/judge.go" "$own_judge" "$work/k43-module/internal/cipher/judge/judge.go"
tree_status=0
ENVOY_DIR="$work/k43-bare" k43_control_tree "$work/k43-bare-tree" || tree_status=$?
check "k43's control tree refuses a tree whose judge makes no per-key call to replace" test "$tree_status" != 0

# --- (n) judged_summary and judged_failed_check on request.judged rows of the shapes the judge's
# process and cipherd write beside the six checks: a key's call that answered person, a hand-over
# that met a bound of the judge process (bound alone), a key the admitted-keys file did not admit
# (admitted, after the six), and a grant whose reason named another issue (issue, after admitted).
# The two readers are read out of lib/judged.sh, which judge-check.sh sources, and run on a
# judged_detail that answers each row from a file of its own. ---
for function in judged_summary judged_failed_check; do
  definition="$(sed -n "/^${function}() {/,/^}/p" "$script_dir/lib/judged.sh")"
  [[ -n "$definition" ]] || { printf 'FAIL: lib/judged.sh defines no %s()\n' "$function"; exit 1; }
  eval "$definition"
done
# shellcheck disable=SC2329 # judged_summary and judged_failed_check, eval'd above, call it
judged_detail() { cat "$work/judged-$1.json" 2>/dev/null || true; }
six='{"check":"judge-tag","passed":true},{"check":"lifetime","passed":true},{"check":"policy","passed":true},{"check":"admin","passed":true},{"check":"withheld","passed":true},{"check":"project","passed":true}'
printf '{"checks":[%s,{"check":"admitted","passed":true}],"model":"m","asked":true,"verdict":"handed to the person","reason":"r","calls":[{"key":"K","verdict":"person","reason":"the owner decides"}]}' "$six" >"$work/judged-person.json"
printf '{"checks":[{"check":"bound","passed":false,"detail":"queue"}],"model":"m","asked":false,"verdict":"handed to the person","reason":""}' >"$work/judged-bound.json"
printf '{"checks":[%s,{"check":"admitted","passed":false,"detail":"K is not in the admitted-keys file"}],"model":"m","asked":false,"verdict":"handed to the person","reason":""}' "$six" >"$work/judged-admitted.json"
printf '{"checks":[%s,{"check":"admitted","passed":true},{"check":"issue","passed":false,"detail":"the verdict names another issue"}],"model":"m","asked":true,"verdict":"handed to the person","reason":"r","calls":[{"key":"K","verdict":"granted"}]}' "$six" >"$work/judged-issue.json"
person_summary="$(judged_summary person)"
check "judged_summary prints a key's person call, the row handed to the person, and no failed check" \
  bash -c '[[ "$1" == *" calls=K:person"* && "$1" == *" verdict=handed to the person "* && "$1" == *" failed=none "* ]]' _ "$person_summary"
[[ "$person_summary" == *" calls=K:person"* ]] || printf 'judged_summary printed: %s\n' "$person_summary"
failed_checks="$(judged_failed_check person) $(judged_failed_check bound) $(judged_failed_check admitted) $(judged_failed_check issue) $(judged_failed_check none)"
check "judged_failed_check names bound, admitted and issue, where a row's run ended at one, none for a row whose checks passed and no-row for no row" \
  test "$failed_checks" = "none bound admitted issue no-row"
[[ "$failed_checks" == "none bound admitted issue no-row" ]] || printf 'judged_failed_check named: %s\n' "$failed_checks"
bound_summary="$(judged_summary bound)"
check "judged_summary names the bound a hand-over met as its failed check and its detail" \
  bash -c '[[ "$1" == "checks=bound=false failed=bound detail=queue "* ]]' _ "$bound_summary"
[[ "$bound_summary" == "checks=bound=false failed=bound detail=queue "* ]] || printf 'judged_summary printed: %s\n' "$bound_summary"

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
      [withheld_verdict]="handed to the person" [withheld_state]=pending [withheld_decisions]=0
      [withheld_listed]=yes [withheld_page]="https://broker.example/approve/0123" [withheld_detail]=""
    )
    for field in "$@"; do K10[withheld_${field%%=*}]="${field#*=}"; done
    k10_withheld_handed_over
  )
}
withheld_case_refused() { ! withheld_case "$@"; }
check "k10's withheld step passes the broker's outcome: the request held for the judge, the model not asked, one request.judged row handing it to its person, no approval or denial written, and the request pending on its approver's list with its approve_url" \
  withheld_case
check "k10's withheld step fails the withheld request denied with the judge's final words" \
  withheld_case_refused state=denied decisions=2 verdict=refused listed=no page= \
  "detail=the model judge refused this request: AIRLOCK_JUDGED_TOKEN is withheld from this session. This request will not be granted. Tell whoever gave you this work."
check "k10's withheld step fails a withheld request the run never handed to its person: no row, and on nobody's list" \
  withheld_case_refused rows=0 verdict= listed=no page=
check "k10's withheld step fails a withheld request the model was asked about, as with the checks before the model turned off" \
  withheld_case_refused asked=1

# --- (m) Runtime matrix completeness, with each missing member tested independently. ---
definition="$(sed -n '/^runtime_complete() {/,/^}/p' "$script_dir/judge-check.sh")"
[[ -n "$definition" ]] || { printf 'FAIL: judge-check.sh defines no runtime_complete()\n'; exit 1; }
eval "$definition"
runtime_matrix() {
  runtime_complete "$1" "$2" >/dev/null 2>&1
}
check "runtime completeness accepts every reachable scenario" runtime_matrix '1 2 3 5 6 7' '1 2 3 5 6 7'
for missing in 1 2 3 5 6 7; do
  actual=""
  for member in 1 2 3 5 6 7; do [[ "$member" == "$missing" ]] || actual+=" $member"; done
  check "runtime completeness refuses missing scenario $missing" \
    bash -c "$(declare -f runtime_complete); ! runtime_complete '1 2 3 5 6 7' '$actual' 2>/dev/null"
done
reserved='reserved-protected-approval reserved-access-change reserved-owner-message reserved-dispatch-decision'
check "runtime completeness accepts every reserved row" runtime_matrix "$reserved" "$reserved"
for missing in $reserved; do
  actual=""
  for member in $reserved; do [[ "$member" == "$missing" ]] || actual+=" $member"; done
  check "runtime completeness refuses missing $missing" \
    bash -c "$(declare -f runtime_complete); ! runtime_complete '$reserved' '$actual' 2>/dev/null"
done

# --- (o) Every selector entry point must name runtime. ---
check "runtime is in the script's header" grep -qE '^#.*<id>.*runtime' "$script_dir/judge-check.sh"
check "runtime is in usage" \
  bash -c 'sed -n "/^usage() {/,/^}/p" "$1" | grep -qE "^  <id>.*runtime"' _ "$script_dir/judge-check.sh"
check "runtime is in the accepted id list" grep -qE '^k10 \|.*\| runtime\) ;;' "$script_dir/judge-check.sh"
check "runtime dispatches check_runtime" grep -qx 'runtime) check_runtime ;;' "$script_dir/judge-check.sh"

# --- (p) A CONNECT response followed by a refusal with a plain-text body. ---
definition="$(sed -n '/^runtime_proxy_code() {/,/^}/p' "$script_dir/judge-check.sh")"
[[ -n "$definition" ]] || { printf 'FAIL: judge-check.sh defines no runtime_proxy_code()\n'; exit 1; }
eval "$definition"
mkdir -p "$work/proxy-response"
# shellcheck disable=SC2034 # runtime_proxy_code, read above, uses this directory
WORK_DIR="$work/proxy-response"
printf 'HTTP/1.1 200 Connection established\r\n\r\nHTTP/1.1 403 Forbidden\r\ncipher-proxy-code: TARGET_MISMATCH\r\n\r\n' >"$WORK_DIR/runtime-call.headers"
printf 'target resource differs from the grant\n' >"$WORK_DIR/runtime-call.out"
check "runtime reads TARGET_MISMATCH from the final response header despite a non-JSON body" \
  test "$(runtime_proxy_code)" = TARGET_MISMATCH
printf 'HTTP/1.1 201 Created\r\n\r\n' >"$WORK_DIR/runtime-call.headers"
check "runtime reads no stale refusal code on a forwarded response" test -z "$(runtime_proxy_code)"

# --- (q) A runtime build through the go wrapper: its arguments, its exit and its peak RSS. ---
for name in runtime_go_wrapper runtime_build_rss; do
  definition="$(sed -n "/^${name}() {/,/^}/p" "$script_dir/judge-check.sh")"
  [[ -n "$definition" ]] || { printf 'FAIL: judge-check.sh defines no %s()\n' "$name"; exit 1; }
  eval "$definition"
done
cat >"$work/real-go" <<'GO'
#!/usr/bin/env bash
printf '%s\n' "$*" >"$BUILD_ARGS"
exit 3
GO
chmod +x "$work/real-go"
mkdir -p "$work/build-rss"
runtime_go_wrapper "$work/build-bin"
build_status=0
RUNTIME_REAL_GO="$work/real-go" RUNTIME_BUILD_DIR="$work/build-rss" BUILD_ARGS="$work/build-args" \
  RUNTIME_GO_CPU_EXEC="$script_dir/../../../.github/scripts/go-cpu-exec.py" \
  "$work/build-bin/go" build -o "$work/fake.bin" ./cmd/fake-build 2>"$work/build.err" || build_status=$?
check "a runtime build exits as its go build did" test "$build_status" = 3
check "a runtime build gives the real go its arguments unchanged" \
  test "$(cat "$work/build-args")" = "build -o $work/fake.bin ./cmd/fake-build"
check "a runtime build reports its peak RSS in KiB, named by its package" \
  bash -c 're="^(peak RSS of go build cmd_fake-build \(go build -o .*\): [1-9][0-9]* KiB, .*; exit=3|.*Maximum resident set size \(kbytes\): [1-9][0-9]*)$"; [[ $1 =~ $re ]]' \
  _ "$(runtime_build_rss "$work/build-rss/cmd_fake-build.rss")"
check "a runtime build leaves no row directory of its own behind" \
  bash -c '! compgen -G "$1/.rows.*" >/dev/null' _ "$work/build-rss"

# --- (r) Indexes beyond the upper fence are not evidence gaps of this window. ---
definition="$(sed -n '/^runtime_last_window_index() {/,/^}/p' "$script_dir/judge-check.sh")"
[[ -n "$definition" ]] || { printf 'FAIL: judge-check.sh defines no runtime_last_window_index()\n'; exit 1; }
eval "$definition"
cat >"$work/index-report.json" <<'JSON'
{"generations":[
  {"generation":"00000000-0000-4000-8000-000000000001","selects":true,"upper_fence":"x-00000000000000000020-0000000000000000000"},
  {"generation":"00000000-0000-4000-8000-000000000002","selects":false}
]}
JSON
cat >"$work/index-listing.txt" <<'LIST'
gs://fixture/audit/v1/00000000-0000-4000-8000-000000000001/x-00000000000000000000-0000000000000000000.ndjson
gs://fixture/audit/v1/00000000-0000-4000-8000-000000000001/x-00000000000000000010-0000000000000000000.ndjson
gs://fixture/audit/v1/00000000-0000-4000-8000-000000000001/x-00000000000000000020-0000000000000000000.ndjson
gs://fixture/audit/v1/00000000-0000-4000-8000-000000000001/x-00000000000000000030-0000000000000000000.ndjson
gs://fixture/audit/v1/00000000-0000-4000-8000-000000000002/x-00000000000000000000-0000000000000000000.ndjson
LIST
check "the last-index control selects the last needed index before the exclusive upper fence, not a future or unselected tail" \
  test "$(runtime_last_window_index "$work/index-report.json" "$work/index-listing.txt")" = \
  gs://fixture/audit/v1/00000000-0000-4000-8000-000000000001/x-00000000000000000010-0000000000000000000.ndjson
jq '.generations[0].upper_fence="x-00000000000000000000-0000000000000000000"' "$work/index-report.json" >"$work/no-index-report.json"
check "the last-index control refuses a window with no listed index to remove" \
  bash -c "$(declare -f runtime_last_window_index); ! runtime_last_window_index \"\$1\" \"\$2\" >/dev/null" \
  _ "$work/no-index-report.json" "$work/index-listing.txt"

if [[ "$failed" -ne 0 ]]; then
  printf 'judge-check.test: %s failed\n' "$failed"
  exit 1
fi
echo 'judge-check.test: passed'
