#!/usr/bin/env bash
# packages/envoy/scripts/judge-check.test.sh
#
# Proves, with no stack, no broker build and no Postgres, how judge-check.sh and
# proxy-chain-check.sh start the stack and a broker of their own (lib/check-stack.sh, which both
# source), the one helper they, airlock-check.sh and dev-stack.sh start a process with
# (lib/exec-env.sh's exec_with_env), and how judge-check.sh says a run's result:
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
#       broker's API and proxy address, pid and log, and the broker binary. The banner readers also
#       decode with readonly caller globals without diagnostics;
#   (g) judge-check.sh and proxy-chain-check.sh each source lib/check-stack.sh and define none of
#       its six functions themselves, so a copy that comes back is caught here;
#   (h) judge-check.sh's report says UNKNOWN, and fails, when the run evaluated no property, and
#       counts a run with one property failing as failed;
#   (i) log_records returns the complete JSON lines of its named message alone, omits malformed
#       lines and answers one empty array for a missing log;
#   (j) k10's control tree (k10_control_tree), made from this module's own load.go, differs from it
#       by the policy loader's read of the judge tag alone, and k10's control (k10_tag_control)
#       builds its broker in that copy. For a tree with no such read to take out, or one whose read
#       the edit does not match, the control reports UNKNOWN and builds nothing;
#   (k) page_of and post_decision, the approval k10's card case makes, post back each
#       profile_digest field the page prints, against a stand-in page that refuses an approval
#       naming none, as the broker does (403 Profile changed); with page_of's profile_digest taken
#       out, the same approval is refused.
# The lib is sourced into this shell, each other function is read out of the script that defines
# it, and all of them run here. Needs bash, jq, perl and Linux's /proc.
set -euo pipefail
script_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
work="$(mktemp -d "${TMPDIR:-/tmp}/judge-check-test.XXXXXX")"
stand_in=""
trap '[[ -z "$stand_in" ]] || kill "$stand_in" 2>/dev/null || true; rm -rf "$work"' EXIT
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

# --case runs one pending-reader case without booting the unrelated process
# controls below. With no selector the original harness and these cases all run.
pending_reader_case() (
  local name="$1" definition server_pid="" port="" fixture="$work/pending-fixture.json" mode="$work/pending-mode"
  definition="$(sed -n '/^listed() {/,/^}/p' "$script_dir/judge-check.sh")"
  [[ -n "$definition" ]] || return 1
  eval "$definition"
  # Realistic row sizes put the accumulated first two pages above Linux's
  # 128 KiB per-argument limit. Compare every one of the 251 ids and URLs.
  jq -n '[range(251) as $i | {record_id: "record-\($i)", kind: "agent_secret",
    identifiers: [range(8) | "example/agent-secrets/service-\(.)-deployment-token"],
    requested_at: "2026-12-01T12:00:00Z", state: "pending", expires_at: "2026-12-02T12:00:00Z",
    session: {request: "session-\($i)", enrollment: "enrollment-\($i)"},
    reason: ("Review the regional deployment configuration and rollback credentials. " * 8),
    approve_url: "https://broker.example/approve/record-\($i)"}]' >"$fixture" || return 1
  jq -e 'length == 251 and (.[0:200] | tojson | length > 131072)' "$fixture" >/dev/null || return 1
  printf paged >"$mode"
  cat >"$work/pending-stand.py" <<'PY'
import http.server, json, sys, urllib.parse
ROWS = json.load(open(sys.argv[1]))
MODE_FILE = sys.argv[2]
STATES = [] if sys.argv[3] == "listed finds a request on page three" else ["pending", "expired"]
class H(http.server.BaseHTTPRequestHandler):
    def log_message(self, *a): pass
    def do_GET(self):
        u = urllib.parse.urlsplit(self.path)
        q = urllib.parse.parse_qs(u.query, keep_blank_values=True)
        def send(status, body):
            raw = json.dumps(body).encode()
            self.send_response(status); self.send_header("Content-Length", str(len(raw)))
            self.end_headers(); self.wfile.write(raw)
        if u.path != "/v1/pending":
            return send(404, {"code":"NOT_FOUND"})
        if self.headers.get("Authorization") != "Bearer account":
            return send(403, {"code":"ACCOUNT_LACKS_POWER"})
        if q.get("approver") != ["person@example.com"] or q.get("limit") != ["100"] or q.get("state", []) != STATES:
            return send(400, {"code":"PAGE_INVALID"})
        after = q.get("after", [""])[0]
        starts = {"":0, "page / two?":100, "page&three":200}
        if after not in starts: return send(400, {"code":"PAGE_INVALID"})
        start = starts[after]
        mode = open(MODE_FILE).read()
        if mode == "legacy" or (mode == "mixed" and start == 100):
            return send(200, {"pending":ROWS})
        send(200, {"pending":ROWS[start:start+100],"next_after":{0:"page / two?",100:"page&three",200:""}[start]})
s = http.server.HTTPServer(("127.0.0.1",0),H)
print(s.server_port,flush=True)
s.serve_forever()
PY
  # The coprocess's one line is written after its socket is bound and listening,
  # so a bounded blocking read is the readiness event. The EXIT trap stops and
  # reaps this exact child on every return of the case's subshell.
  coproc PENDING_STAND { exec python3 "$work/pending-stand.py" "$fixture" "$mode" "$name"; }
  server_pid=$PENDING_STAND_PID
  trap 'kill "$server_pid" 2>/dev/null || true; wait "$server_pid" 2>/dev/null || true' EXIT
  IFS= read -r -t 10 -u "${PENDING_STAND[0]}" port || return 1
  [[ "$port" =~ ^[0-9]+$ ]] || return 1
  AGENT_SECRETS_URL="http://127.0.0.1:$port"
  AGENT_SECRETS_APPROVER=person@example.com
  # shellcheck disable=SC2034 # read by listed, eval'd from judge-check.sh above
  AIRLOCK_APPROVER="$AGENT_SECRETS_APPROVER"
  AGENT_SECRETS_ACCOUNT_TOKEN_FILE="$work/pending-token"
  printf account >"$AGENT_SECRETS_ACCOUNT_TOKEN_FILE"
  # shellcheck disable=SC2329 # listed, eval'd above, calls each account_get below
  account_get() {
    printf 'Authorization: Bearer %s' "$(cat "$AGENT_SECRETS_ACCOUNT_TOKEN_FILE")" |
      curl --fail-with-body -sS -H @- "$AGENT_SECRETS_URL$1"
  }
  # shellcheck disable=SC2329,SC1091 # listed calls each account_get; example.sh is extracted at run time
  if [[ "$name" == "listed finds a request on page three" ]]; then
    [[ "$(listed record-250)" == yes && "$(listed not-present)" == no ]] || return 1
    # An old broker's complete answer is authoritative when it comes first.
    account_get() { printf '{"pending":[{"record_id":"record-250"}]}'; }
    [[ "$(listed record-250)" == yes ]] || return 1
    # After a new broker's prefix, an old broker's complete answer replaces the
    # prefix: record-0 is found on that prefix and must not survive replacement.
    account_get() {
      if [[ "$1" == *after=later* ]]; then
        printf '{"pending":[{"record_id":"record-250"}]}'
      else
        printf '{"pending":[{"record_id":"record-0"}],"next_after":"later"}'
      fi
    }
    [[ "$(listed record-250)" == yes && "$(listed record-0)" == no ]] || return 1
    # A failed later page is a failed read, never a successful absence.
    account_get() { [[ "$1" != *after=* ]] && printf '{"pending":[],"next_after":"later"}'; }
    if listed not-present >"$work/failed-list"; then return 1; fi
    [[ ! -s "$work/failed-list" ]] || return 1
  else
    local guide output want got traversal root="$script_dir/../../.."
    want="$(jq -c '[.[] | {record_id, approve_url}]' "$fixture")" || return 1
    for guide in approve-a-request run-locally; do
      sed -n '/^# pending-pages:start$/,/^# pending-pages:end$/p' \
        "$root/docs/site/src/content/docs/broker/guides/$guide.md" >"$work/example.sh"
      [[ -s "$work/example.sh" ]] || return 1
      for traversal in paged legacy mixed; do
        printf '%s' "$traversal" >"$mode"
        output="$(. "$work/example.sh")" || return 1
        got="$(jq -sc '[.[] | {record_id, approve_url}]' <<<"$output")" || return 1
        [[ "$got" == "$want" ]] || { printf '%s %s: the procedure read %s\n' "$guide" "$traversal" "$got" >&2; return 1; }
      done
      printf listener >"$AGENT_SECRETS_ACCOUNT_TOKEN_FILE"
      if (. "$work/example.sh") >"$work/listener-answer" 2>"$work/listener-error"; then return 1; fi
      jq -e '.code == "ACCOUNT_LACKS_POWER"' "$work/listener-answer" >/dev/null || return 1
      printf account >"$AGENT_SECRETS_ACCOUNT_TOKEN_FILE"
    done
  fi
)
case "${1:-}" in
  --case)
    [[ "$#" == 2 ]] || { echo 'usage: judge-check.test.sh --case <title>' >&2; exit 2; }
    case "$2" in
      "listed finds a request on page three"|"the documented pending examples traverse every page and preserve listener refusal")
        check "$2" pending_reader_case "$2"
        [[ "$failed" == 0 ]]
        exit "$?"
        ;;
      *) echo "unknown case: $2" >&2; exit 2 ;;
    esac
    ;;
  "") ;;
  *) echo 'usage: judge-check.test.sh [--case <title>]' >&2; exit 2 ;;
esac
check "listed finds a request on page three" pending_reader_case "listed finds a request on page three"
check "the documented pending examples traverse every page and preserve listener refusal" pending_reader_case "the documented pending examples traverse every page and preserve listener refusal"

# shellcheck source-path=SCRIPTDIR source=lib/exec-env.sh
. "$script_dir/lib/exec-env.sh"
# shellcheck source-path=SCRIPTDIR source=lib/rig-banner.sh
. "$script_dir/lib/rig-banner.sh"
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

banner_reads_with_readonly_globals() {
  (
    # These are globals in this subshell, not locals that the readers could shadow.
    # shellcheck disable=SC2034 # every name guards against a collision in the sourced readers
    readonly block=caller-block lines=caller-lines log=caller-log name=caller-name word=caller-word \
      suffix=caller-suffix inner=caller-inner stripped=caller-stripped exports=caller-exports \
      banner_line=caller-line banner_name=caller-name banner_value=caller-value FIRST=caller-first LAST=caller-last
    unset AIRLOCK_PROXY_URL DEV_BROKER_DIR
    rig_banner_complete "$STACK_LOG" "${DEV_AIRLOCK_BANNER[@]}" || exit 1
    [[ "$(rig_banner_value "$STACK_LOG" "${DEV_BROKER_BANNER[@]}" AIRLOCK_PROXY_URL)" == \
      "http://dev-broker-front:1" ]] || exit 1
    rig_banner_read "$STACK_LOG" "${DEV_BROKER_BANNER[@]}" || exit 1
    [[ "${DEV_BROKER_DIR:-}" == /stand-in/broker-dir && \
      "${AIRLOCK_PROXY_URL:-}" == "http://dev-broker-front:1" ]] || exit 1
    rig_banner_export "$STACK_LOG" "${DEV_AIRLOCK_BANNER[@]}" || exit 1
    [[ "${AIRLOCK_PROXY_URL:-}" == "http://127.0.0.1:13381" ]]
  ) 2>"$work/banner-readonly.err" && [[ ! -s "$work/banner-readonly.err" ]]
}
check "banner readers decode with readonly caller globals and emit no diagnostics" \
  banner_reads_with_readonly_globals
[[ ! -s "$work/banner-readonly.err" ]] || cat "$work/banner-readonly.err"

# --- (g) Each check sources the lib and keeps no copy of what it holds. ---
for script in judge-check.sh proxy-chain-check.sh; do
  # shellcheck disable=SC2016 # the line as each script writes it, $SCRIPT_DIR unexpanded
  check "$script sources lib/check-stack.sh" grep -qxF '. "$SCRIPT_DIR/lib/check-stack.sh"' "$script_dir/$script"
  copies="$(grep -cE '^(await|stack_start|broker_env|start_extra_broker|log_records|logged_addr)\(\) \{' "$script_dir/$script" || true)"
  check "$script defines none of the lib's six functions itself" test "$copies" = 0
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

# --- (k) page_of and post_decision against a stand-in approval page: it prints a form with two
# profile_digest fields, each "<record> <name> <digest>" with spaces, as the broker prints one for
# each profile a request names, and holds the POST to the broker's rule (approval.profilesMoved):
# every printed fingerprint must come back as printed, or the answer is 403 and nothing is decided.
# JUDGE_CHECK_TEST_PAGE_OF, when set, names a file holding another page_of to run in its place. ---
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
cat >"$page_dir/stand.py" <<'PY'
import http.server, urllib.parse
REC = "ab" * 32
DIGESTS = [REC + " AIRLOCK_JUDGED_TOKEN " + "1f" * 32, REC + " AIRLOCK_UNJUDGED_TOKEN " + "2e" * 32]
class H(http.server.BaseHTTPRequestHandler):
    def log_message(self, *a): pass
    def send(self, code, body=b""):
        self.send_response(code)
        self.send_header("Content-Length", str(len(body))); self.end_headers(); self.wfile.write(body)
    def do_GET(self):
        if self.path != "/approve/" + REC or "__Host-broker-session=s" not in self.headers.get("Cookie", ""):
            return self.send(404)
        fields = '<input type="hidden" name="printed" value="%s">' % REC
        fields += "".join('<input type="hidden" name="profile_digest" value="%s">' % d for d in DIGESTS)
        fields += '<input type="hidden" name="token" value="tok"><input type="hidden" name="expires" value="9">'
        fields += '<input type="hidden" name="record" value="%s">' % REC
        self.send(200, ("<form>" + fields + "</form>").encode())
    def do_POST(self):
        form = urllib.parse.parse_qs(self.rfile.read(int(self.headers["Content-Length"])).decode(), keep_blank_values=True)
        ok = (self.headers.get("Origin") and form.get("decision") == ["approve"] and form.get("record") == [REC]
              and form.get("token") == ["tok"] and sorted(form.get("profile_digest", [])) == sorted(DIGESTS))
        self.send(303 if ok else 403, b"" if ok else b"Profile changed")
s = http.server.HTTPServer(("127.0.0.1", 0), H)
print(s.server_port, flush=True)
s.serve_forever()
PY
python3 "$page_dir/stand.py" >"$page_dir/port" &
page_stand=$!
for _ in $(seq 1 50); do [[ -s "$page_dir/port" ]] && break; sleep 0.1; done
record="$(printf 'ab%.0s' $(seq 1 32))"
# shellcheck disable=SC2034 # read by page_of and post_decision, eval'd above
AGENT_SECRETS_URL="http://127.0.0.1:$(cat "$page_dir/port")" SIGNED_IN_COOKIE="__Host-broker-session=s" WORK_DIR="$page_dir"
page_of "$record"
posted="$(post_decision "$record" "$PAGE_TOKEN_FIELDS")"
check "page_of and post_decision post back each profile_digest the page printed, and the approval is decided (303)" \
  test "$posted" = 303
[[ "$posted" == 303 ]] || printf 'the POST answered %s with the fields %s\n' "$posted" "$PAGE_TOKEN_FIELDS"
# The control: the same page_of with profile_digest taken out of what it reads off the page.
without="$(sed -n '/^page_of() {/,/^}/p' "$script_dir/judge-check.sh")"
without="${without//\\|profile_digest/}"
[[ "$without" != *profile_digest\\\)* ]] || { printf 'FAIL: the control could not take profile_digest out of page_of\n'; exit 1; }
eval "$without"
page_of "$record"
posted="$(post_decision "$record" "$PAGE_TOKEN_FIELDS")"
check "control: the same approval without the page's profile_digest fields is refused 403" \
  test "$posted" = 403
kill "$page_stand" 2>/dev/null || true

if [[ "$failed" -ne 0 ]]; then
  printf 'judge-check.test: %s failed\n' "$failed"
  exit 1
fi
echo 'judge-check.test: passed'
