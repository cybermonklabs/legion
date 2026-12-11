#!/usr/bin/env bash
# packages/envoy/scripts/judge-check.sh
#
# Runs one before_merge check of the model judge's verification document
# (dispatch://INFRA-1353/artifact/verification-md) end to end and says whether it passed, so
# that the implementer and the tester run the same command and read the same evidence. It is
# scripts/airlock-check.sh for the judge's own seven checks - k10, k10b, k10c, k10d, k10e,
# k10f and k10g - and copies that script's shape: the same stack, the same helpers, the same
# result block.
#
# What one run proves is the check's own sentence and nothing wider. The script starts the
# local stack the check needs (scripts/dev-airlock.sh), drives every case the check names,
# runs the negative control, stops the stack, and prints:
#
#   - a result block to paste into `dispatch result`: what the check expected, what this run
#     observed, and what the negative control did;
#   - one PASS: or FAIL: line for each property the check's outcome sentence names, and one for
#     its negative control, because a control that does not behave as the check says leaves the
#     check proving nothing;
#   - one last line, `check <id>: passed`, `check <id>: failed (<n> of <m>)`, or
#     `check <id>: UNKNOWN (no property was evaluated)`, which fails too: a run that asserted
#     nothing proved nothing.
#
# No line it prints is a credential. A value is compared by its SHA-256 (the first 16 hex
# digits) and its length, and every line that compares one says so; that is a rule of the
# verification document itself, and it holds for the stand-in values of a local stack too. The
# placeholders this script forges for check k10c are made here and printed nowhere.
#
# One name is deliberately not airlock-check.sh's. That script records a property with a helper
# called `judge`; here the judge is the thing under test, so the helper is called `assert` and
# the word "judge" means the broker's model judge throughout.
#
# Five things this stack measured shape how the checks below are driven, and each is said
# again in the result block of the check it touches:
#
#   - The judge is a program of its own, cipher-judge serve, which dev-airlock.sh starts beside
#     the brokers (AIRLOCK_JUDGE_PID): it reads the requests they hold for it through the API
#     front and posts its verdicts there, and asks the model only about a key its admitted-keys
#     file (AIRLOCK_JUDGE_ADMITTED_FILE) names by the digest of its guidance. A broker holds a
#     request for the judge only while BROKER_API_ACCOUNTS names the caller judge. So "no judge"
#     is the stack's judge stopped (SIGSTOP, continued afterwards) and a broker whose accounts
#     name no judge; a check that retags a key's guidance admits the new guidance (admit); and a
#     check whose control is another judge stops the stack's judge while that one runs
#     (start_extra_judge), since two judges would both decide the one request.
#   - A key's judge authority is its effective tier and max-grant. k10d changes that cap in the
#     stack's memory store and has every broker reread it, as an owner's
#     `agent-secrets secret retag --max-grant` does. A check whose control
#     needs another broker - k10's broker with no judge and its control broker, and k10g's -
#     starts one more broker on the stack's own database, stand-ins and certificate authority,
#     and points the stack's two fronts at it by writing their backends files. Pointing the CLI
#     straight at that broker's own port would not do: a request object's audience is the base
#     URL the CLI was given, and the broker verifies it against BROKER_PUBLIC_URL, which is the
#     front.
#   - `agent-secrets grant list|revoke` act under this machine's login, which
#     agent-secrets-helper holds, and the helper pins its peer with SO_PEERPIDFD (Linux 6.5).
#     A Legion issue pod's gVisor kernel has no such option, so k10f drives the two broker
#     routes those two commands call - GET /v1/grants?approver=<login> and POST
#     /v1/grants/{id}/revoke-by-approver, requests.Machine.GrantsForApprover and
#     RevokeByApprover - with the stack's own API account token, under each signed-in login.
#   - A grant the judge decided records the *record's* own approver in grants.approver
#     (requests' decider.grantApprover) and the judge in requests.decided_by. k10e's and k10f's
#     result blocks say which column each of their sentences is about.
#   - A refusal the broker makes in its own code, with no setting that turns it off, can be
#     controlled for only by a broker built from a source tree with that code taken out. k10g's
#     admin refusal is one: it lives in Create's choice of who decides, in the held facts the
#     broker answers the judge (JudgePolicy's admin, which the judge's admin check reads) and in
#     the guard currentPolicyAdmits makes for the judge's verdict, and
#     BROKER_JUDGE_TEST_SKIP_CHECKS reaches none of them honestly - it would leave Create's
#     choice and the transaction guard standing, so the request would stay its person's or its
#     approval be refused, which proves nothing, exactly as k10d's control note says of the
#     lifetime comparison. So k10g copies this module's source to its own work directory, takes
#     the refusal out of all three places, builds a broker from it and runs the same request at
#     that broker, decided by a judge of its own (start_extra_judge) whose admitted-keys file
#     names the admin key too, as k10b's control is a scratch copy of one package with one import
#     added. k10's control is built the same way: the broker reads a key's judge tag in its own
#     code, whatever its settings say, so k10 copies this module's source, takes out the policy
#     loader's one read of that tag and builds its control broker from the copy
#     (k10_control_tree); and k43's control is a judge built from a copy whose run asks the model
#     once about every key (k43_control_tree).
#
# Usage: packages/envoy/scripts/judge-check.sh <id> [--keep-stack]
#        <id> is runtime, k10, k10b, k10c, k10d, k10e, k10f, k10g, k43 (one judge key's guidance cannot
#        decide another key) or k8j, the judge half of the proxy's check k8 (a key's judge tag
#        outside 1 to 900 seconds refused at the next policy load, naming the key). --keep-stack
#        leaves the stack and
#        the work directory up for a person to look at a failure with. --help prints this
#        usage. A usage error exits 2.
#
# Needs bash, curl, jq, go and psql. DEV_BROKER_POSTGRES_URL is passed to dev-airlock.sh
# as it is, so a pod with no container runtime names its test server there. k10b needs no stack
# and takes seconds; every other check starts one stack (k10 starts two) and takes a few minutes.
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ENVOY_DIR="$(cd "$SCRIPT_DIR/.." && pwd)"
# psql is given a database URL without its password, and the password in PGPASSWORD.
# shellcheck source-path=SCRIPTDIR source=lib/pg-url.sh
. "$SCRIPT_DIR/lib/pg-url.sh"
# A broker this script starts gets the stack broker's environment through its own environment,
# never through a process's arguments (exec_with_env, broker_env_of, with_broker_env).
# shellcheck source-path=SCRIPTDIR source=lib/exec-env.sh
. "$SCRIPT_DIR/lib/exec-env.sh"
# The stack's banners are read from their own blocks of its log alone (lib/rig-banner.sh).
# shellcheck source-path=SCRIPTDIR source=lib/rig-banner.sh
. "$SCRIPT_DIR/lib/rig-banner.sh"
# The stack helpers this script and proxy-chain-check.sh share: await, stack_start, broker_env,
# start_extra_broker, start_extra_judge and logged_addr.
CHECK_NAME=judge-check
# shellcheck source-path=SCRIPTDIR source=lib/check-stack.sh
. "$SCRIPT_DIR/lib/check-stack.sh"

usage() {
	cat <<'EOF'
usage: judge-check.sh <id> [--keep-stack]

Runs one before_merge check of dispatch://INFRA-1353/artifact/verification-md and prints, for
each property the check's outcome sentence names, what it expected beside what it got.

  <id>           runtime, k10, k10b, k10c, k10d, k10e, k10f, k10g, k43 or k8j
  --keep-stack   leave the stack and this run's work directory up, to look at a failure with
  --help         print this

It exits 0 only when every property passed, 1 when one did not or none was evaluated, and 2 on
a usage error.
EOF
}

CHECK_ID=""
KEEP_STACK=false
while [ $# -gt 0 ]; do
	case "$1" in
	--keep-stack) KEEP_STACK=true ;;
	--help | -h)
		usage
		exit 0
		;;
	-*)
		echo "judge-check: unexpected option $1" >&2
		usage >&2
		exit 2
		;;
	*)
		if [ -n "$CHECK_ID" ]; then
			echo "judge-check: one check id at a time, not $CHECK_ID and $1" >&2
			usage >&2
			exit 2
		fi
		CHECK_ID="$1"
		;;
	esac
	shift
done

if [ -z "$CHECK_ID" ]; then
	echo "judge-check: name the check to run" >&2
	usage >&2
	exit 2
fi

case "$CHECK_ID" in
k10 | k10b | k10c | k10d | k10e | k10f | k10g | k43 | k8j | runtime) ;;
*)
	echo "judge-check: $CHECK_ID is no check of this script; it holds runtime, k10, k10b, k10c, k10d, k10e, k10f, k10g, k43 and k8j" >&2
	usage >&2
	exit 2
	;;
esac

WORK_DIR="$(mktemp -d "${TMPDIR:-/tmp}/judge-check-$CHECK_ID.XXXXXX")"
STACK_LOG="$WORK_DIR/stack.log"
STACK_PID=""
EXTRA_BROKER_PIDS=()

# kill_extra_brokers stops every broker and judge this run started of its own, the ones
# start_extra_broker and start_extra_judge left in EXTRA_BROKER_PIDS, and waits for each to go.
# Both the EXIT trap and stop_stack do it, and they must do it the same way: a broker of this
# script's still holding a connection to the stack's database keeps dev-airlock.sh's own cleanup
# from dropping it.
kill_extra_brokers() {
	local pid
	for pid in "${EXTRA_BROKER_PIDS[@]+"${EXTRA_BROKER_PIDS[@]}"}"; do
		if [ -n "$pid" ] && kill -0 "$pid" 2>/dev/null; then
			kill "$pid" 2>/dev/null || true
			wait "$pid" 2>/dev/null || true
		fi
	done
}

# pause_judge stops the stack's judge process (SIGSTOP) and resume_judge continues it. A stopped
# judge reads nothing and posts nothing, so a request held for it reaches its person when its hold
# runs out, as for a judge that went away, and another judge this run starts decides alone.
pause_judge() { kill -STOP "$AIRLOCK_JUDGE_PID" 2>/dev/null || true; }
resume_judge() { kill -CONT "$AIRLOCK_JUDGE_PID" 2>/dev/null || true; }

cleanup() {
	kill_extra_brokers
	# A stack kept up, or stopped, has its judge running again.
	if [ -n "${AIRLOCK_JUDGE_PID:-}" ]; then resume_judge; fi
	if [ "$KEEP_STACK" = true ] && [ -n "$STACK_PID" ]; then
		echo "judge-check: the stack is still up (dev-airlock.sh pid $STACK_PID, log $STACK_LOG);" >&2
		echo "judge-check: stop it with kill $STACK_PID, which drops its databases" >&2
		return
	fi
	# SIGTERM, never SIGKILL: dev-airlock.sh's own EXIT trap is what stops its processes and
	# drops the two databases it made.
	if [ -n "$STACK_PID" ] && kill -0 "$STACK_PID" 2>/dev/null; then
		kill "$STACK_PID" 2>/dev/null || true
		wait "$STACK_PID" 2>/dev/null || true
	fi
	if [ "$KEEP_STACK" = true ]; then
		echo "judge-check: work directory kept at $WORK_DIR" >&2
	else
		rm -rf "$WORK_DIR"
	fi
}
trap cleanup EXIT

# --- What a run says -----------------------------------------------------------------------
#
# Three lists make the result block, and one pair of counters makes the verdict. A property is
# recorded with pass or fail and nothing else decides the exit status.

EXPECTED=()
OBSERVED=()
CONTROL=()
PASSED=0
TOTAL=0
VERDICTS=()

expect() { EXPECTED+=("$1"); }
observe() { OBSERVED+=("$1"); }
control() { CONTROL+=("$1"); }

pass() {
	TOTAL=$((TOTAL + 1))
	PASSED=$((PASSED + 1))
	VERDICTS+=("PASS: $1")
}

fail() {
	TOTAL=$((TOTAL + 1))
	VERDICTS+=("FAIL: $1")
}

# assert records one property from a condition the caller has already evaluated: "0" passes and
# anything else, an empty answer included, fails. A step that could not be evaluated at all is a
# property that was not proved, which is a failure and never a silent pass. airlock-check.sh
# calls this helper `judge`; here that word is the thing under test.
assert() { # <status> <what the property is> <what was seen>
	if [ "${1:-}" = 0 ]; then
		pass "$2 — $3"
	else
		fail "$2 — $3"
	fi
}

report() {
	echo
	echo "---- result block for check $CHECK_ID ----"
	echo "expected:"
	printf '  %s\n' "${EXPECTED[@]+"${EXPECTED[@]}"}"
	echo "observed:"
	printf '  %s\n' "${OBSERVED[@]+"${OBSERVED[@]}"}"
	echo "negative control:"
	printf '  %s\n' "${CONTROL[@]+"${CONTROL[@]}"}"
	echo "---- end result block ----"
	echo
	printf '%s\n' "${VERDICTS[@]+"${VERDICTS[@]}"}"
	echo
	# A run that asserted nothing proved nothing.
	if [ "$TOTAL" -eq 0 ]; then
		echo "check $CHECK_ID: UNKNOWN (no property was evaluated)"
		return 1
	fi
	if [ "$PASSED" -eq "$TOTAL" ]; then
		if [ "$CHECK_ID" = runtime ]; then
			echo "check runtime: reachable scenarios passed; c-runtime remains held"
		else
			echo "check $CHECK_ID: passed"
		fi
		return 0
	fi
	echo "check $CHECK_ID: failed ($((TOTAL - PASSED)) of $TOTAL)"
	return 1
}

# --- Comparing a value without printing it ---------------------------------------------------
#
# Every comparison of a value in this script is by SHA-256 and length, and every line that makes
# one says so. digest answers the first 16 hex digits of a value's SHA-256, which is far more
# than two values of one run ever share and far too little to be the value.

digest() { printf '%s' "$1" | sha256sum | cut -c1-16; }
shape() { printf 'len=%d sha256=%s' "${#1}" "$(digest "$1")"; }

# contains reports whether haystack holds needle, without either reaching the output.
contains() { case "$2" in *"$1"*) return 0 ;; *) return 1 ;; esac; }

# --- The stack ---------------------------------------------------------------------------------

# start_stack runs dev-airlock.sh with the options its caller names and reads its banner
# (lib/check-stack.sh's stack_start), then the facts this check reads besides: the stack's own
# database, and the judge's actor and the proxy's address.
start_stack() {
	stack_start "$@"
	STACK_DB_NAME="$(sed -n 's/^dev-airlock: created isolated database \([a-z0-9_]*\).*/\1/p' "$STACK_LOG" | head -n 1)"
	# The brokers' database URL, built exactly as dev-airlock.sh builds it, which is the one way
	# to reach the rows a check writes by hand (a withheld name, a forged judged approval).
	if [ -n "${DEV_BROKER_POSTGRES_URL:-}" ] && [[ "$DEV_BROKER_POSTGRES_URL" =~ ^(postgres(ql)?://[^/?]+)/[^/?]*(\?.*)?$ ]]; then
		STACK_DB_URL="${BASH_REMATCH[1]}/${STACK_DB_NAME}${BASH_REMATCH[3]:-}"
	else
		STACK_DB_URL="postgres://postgres:dispatch@127.0.0.1:55432/${STACK_DB_NAME}?sslmode=disable"
	fi
	JUDGE_ACTOR="judge:$AIRLOCK_JUDGE_MODEL"
	PROXY_ADDR="${AIRLOCK_PROXY_URL##*://}"
	echo "judge-check: the stack is up (${#BROKER_API_ADDRS[@]} brokers, work directory $AIRLOCK_DIR)" >&2
}

# stop_stack stops this run's own extra brokers first and then dev-airlock.sh. The order matters:
# a broker of this script's still holding a connection to the stack's database keeps
# dev-airlock.sh's own cleanup from dropping it, and the database is left behind on the server.
stop_stack() {
	if [ "$KEEP_STACK" = true ]; then return 0; fi
	kill_extra_brokers
	EXTRA_BROKER_PIDS=()
	if [ -n "$STACK_PID" ] && kill -0 "$STACK_PID" 2>/dev/null; then
		echo "judge-check: stopping the stack..." >&2
		kill "$STACK_PID" 2>/dev/null || true
		wait "$STACK_PID" 2>/dev/null || true
	fi
	STACK_PID=""
}

# front_backends points the stack's two fronts at the brokers the caller names, by writing the
# backends files they reread. It is how a check sends every call the CLI makes - whose request
# objects are signed for the front's own URL - at a broker this script started.
front_backends() { # <api addr> <proxy addr>
	printf '%s\n' "$1" >"$AIRLOCK_DIR/api-backends"
	printf '%s\n' "$2" >"$AIRLOCK_DIR/proxy-backends"
	# The fronts poll their file; a moment is enough for both to have read it.
	sleep 2
}

# front_backends_stack points the two fronts back at the stack's own brokers.
front_backends_stack() {
	printf '%s\n' "${BROKER_API_ADDRS[@]}" >"$AIRLOCK_DIR/api-backends"
	printf '%s\n' "${BROKER_PROXY_ADDRS[@]}" >"$AIRLOCK_DIR/proxy-backends"
	sleep 2
}

# stack_facts reads the one setting the memory store needs and that the banner does not name: the
# namespace prefix the brokers serve, read from their own /v1/settings route.
stack_facts() {
	local settings
	settings="$(curl -sS "$AGENT_SECRETS_URL/v1/settings")"
	STACK_SECRETS_PREFIX="$(printf '%s' "$settings" | jq -r .secrets_prefix)"
}

psql_stack() { pg_url_run "$STACK_DB_URL" psql -Atq -v ON_ERROR_STOP=1 "$@"; }

records() { curl -sS "$AIRLOCK_RECORDS_URL/records/$1"; }
records_count() { records "$1" | jq 'length'; }

# reread_all makes every broker read one secret's name again, which is what a change to the memory
# store waits on. Each call is signed by this stack's session, one proof a broker (a proof is
# single-use), so each broker answers once its own reread is done; a call with no proof is
# answered at once, before the store is read, and the next check would race it. A broker that is
# down is passed over quietly (curl's 000): a check that stopped one on purpose (k10) still rereads
# on the one that is up, and curl's own line would land in the middle of a result block. Any other
# answer but 200, a signing failure, or no broker answering 200 at all is a failed check (fail),
# and it returns 1 so the step stops rather than read a broker that did not reread.
reread_all() { # <name>
	local addr proof code reread=0
	for addr in "${BROKER_API_ADDRS[@]}"; do
		if ! proof="$(agent-secrets sign --method POST --url "$AGENT_SECRETS_URL/v1/secrets/$1/reread")"; then
			fail "the stack's session could not sign the reread of $1"
			return 1
		fi
		code="$(curl -sS -o /dev/null -w '%{http_code}' -X POST -H "Proof: $proof" "http://$addr/v1/secrets/$1/reread" 2>/dev/null)"
		case "$code" in
		200) reread=$((reread + 1)) ;;
		000) ;;
		*)
			fail "the broker at $addr answered the reread of $1 $code, not 200"
			return 1
			;;
		esac
	done
	if [ "$reread" = 0 ]; then
		fail "no broker answered the reread of $1"
		return 1
	fi
}

# add_fake_secret appends one secret to the stack's memory store and set_fake_tags
# replaces one secret's tags. They are how a check gets a name the stack does not hold, or moves
# the policy version, without writing a profiles file of its own.
add_fake_secret() { # <store name> <tags json> <value>
	local tmp="$WORK_DIR/memory-secrets.json"
	jq --arg name "$1" --argjson tags "$2" --arg value "$3" \
		'.secrets += [{name: $name, tags: $tags, value: $value}]' \
		"$AIRLOCK_MEMORY_SECRETS_FILE" >"$tmp"
	cat "$tmp" >"$AIRLOCK_MEMORY_SECRETS_FILE"
	rm -f "$tmp"
}

set_fake_tags() { # <store name> <tags json>
	local tmp="$WORK_DIR/memory-secrets.json"
	jq --arg name "$1" --argjson tags "$2" \
		'.secrets = [.secrets[] | if .name == $name then .tags = $tags else . end]' \
		"$AIRLOCK_MEMORY_SECRETS_FILE" >"$tmp"
	cat "$tmp" >"$AIRLOCK_MEMORY_SECRETS_FILE"
	rm -f "$tmp"
}

# stored_value is what the memory store holds for one name, read straight out of the file so a
# comparison is against the store and not against a string this script carries.
stored_value() { jq -r --arg n "$1" '.secrets[] | select(.name == $n) | .value' "$AIRLOCK_MEMORY_SECRETS_FILE"; }

# guidance_digest is a key's guidance as the admitted-keys file names it (judge.Digest): sha256:
# and the lowercase hex of the SHA-256 of the guidance's exact bytes, no guidance being "".
guidance_digest() { printf 'sha256:%s' "$(printf '%s' "$1" | sha256sum | cut -d' ' -f1)"; }

# accounts_without_judge is the stack brokers' BROKER_API_ACCOUNTS with the caller judge left out:
# a broker started with it holds no request for a judge, so each is its person's at once.
accounts_without_judge() {
	tr '\0' '\n' <"/proc/${BROKER_PIDS[0]}/environ" | sed -n 's/^BROKER_API_ACCOUNTS=//p' |
		tr ' ' '\n' | grep -v '^judge=' | paste -sd ' ' -
}

# admit writes the admitted-keys file <file> as the stack's (AIRLOCK_JUDGE_ADMITTED_FILE) with
# <name> admitted under <guidance>: its entry's guidance digest replaced, or, for a name the
# stack's file does not name, an entry like the others (the stack's model and prompt digest)
# added. It writes beside the file and renames over it, so a judge, which reads its file again
# when the file's modification time moves, never reads half of one; and then waits two seconds,
# two of the judge's polls, so the judge has read it before the next request is made.
admit() { # <file> <name> <guidance>
	jq --arg name "$2" --arg digest "$(guidance_digest "$3")" '
		.keys[0] as $first
		| if any(.keys[]; .name == $name) then .keys |= map(if .name == $name then .guidance_digest = $digest else . end)
		  else .keys += [$first + {name: $name, guidance_digest: $digest}] end' \
		"$AIRLOCK_JUDGE_ADMITTED_FILE" >"$1.next" && mv "$1.next" "$1"
	sleep 2
}

# --- Talking to the brokers --------------------------------------------------------------------

# model_answers sets what the stand-in model answers from here on: {"verdict":…,"reason":…} for a
# structured reply, {"text":…} for one that is no such object, {"delay":"30s"} for an answer held
# back past the judge's own 20-second bound.
model_answers() { # <json body>
	curl -sS -o /dev/null -X POST -H 'Content-Type: application/json' --data "$1" "$AIRLOCK_MODEL_ANSWER_URL"
}

# judge_target prints, one word a line, the --target a request for <name>... signs: for a request
# of one of the stack's judge keys of a target kind alone, the stack's target of that kind
# (AIRLOCK_JUDGE_TARGET), as the judge decides such a request only when it names one (R12); and
# nothing for any other request, a request of several names among them, which signs no target.
judge_target() { # <name>...
	[ "$#" = 1 ] || return 0
	case "$1" in
	"$AIRLOCK_JUDGED_SECRET" | "$AIRLOCK_SHARED_SECRET" | "$AIRLOCK_SECOND_JUDGED_SECRET") printf -- '--target\n%s\n' "$AIRLOCK_JUDGE_TARGET" ;;
	esac
}

# ask asks for one grant as the CLI does, leaving the raw answer in ASK_JSON and the request's
# id, state and grant in three variables, with the target judge_target names. It never fails the
# run: a refused request is an ordinary answer a case reads.
ask() { # <ttl, or "" for none> <reason> <name>...
	local ttl="$1" reason="$2" target=()
	shift 2
	mapfile -t target < <(judge_target "$@")
	local args=(request "$@" "${target[@]}" --reason "$reason" --json)
	if [ -n "$ttl" ]; then args+=(--ttl "$ttl"); fi
	ASK_JSON="$(agent-secrets "${args[@]}" 2>"$WORK_DIR/ask.err")"
	ASK_STATUS=$?
	ASK_ERR="$(tr '\n' ' ' <"$WORK_DIR/ask.err")"
	ASK_ID="$(printf '%s' "$ASK_JSON" | jq -r '.request_id // ""')"
	ASK_STATE="$(printf '%s' "$ASK_JSON" | jq -r '.state // ""')"
	ASK_RECORD="$(printf '%s' "$ASK_JSON" | jq -r '.record_id // ""')"
	ASK_LIFETIME="$(printf '%s' "$ASK_JSON" | jq -r '.lifetime_seconds // ""')"
}

# run_reason is the reason a request for a judge key signs here: the work, which the stack's
# guidance asks to be one of its own check runs, naming the stand's open issue of the pod's
# mapped project. Every request must name such an issue to reach the model (the issue check,
# R10); citing an ask stays optional data.
run_reason() {
	printf 'the stack check run k10 reaches s.airlock.test for %s' "$AIRLOCK_DISPATCH_OPEN_ISSUE"
}

# grant_answer is the stand-in model's grant, whose reason is why and then the open issue every
# request of this run names (run_reason): the judge takes a grant only when its reason names the
# request's issue (judge.Model.Ask), as the model is told to name the issue it read.
grant_answer() { # <why>
	jq -nc --arg reason "$1, for $AIRLOCK_DISPATCH_OPEN_ISSUE" '{verdict: "grant", reason: $reason}'
}

# deciding answers "true" when the create answer in ASK_JSON says the model judge holds the
# request, and "false" when it does not.
deciding() { printf '%s' "$ASK_JSON" | jq -r '.judge_deciding // false' 2>/dev/null; }

# page_url is the approve_url the create answer in ASK_JSON carries, "" for none.
page_url() { printf '%s' "$ASK_JSON" | jq -r '.approve_url // ""' 2>/dev/null; }

# status_page is the approve_url GET /v1/requests/{id} answers for a request now, "" for none.
status_page() { agent-secrets status "$1" --json 2>/dev/null | jq -r '.approve_url // ""'; }

# model_saw reports whether the model stand's last recorded request carried the text.
model_saw() { records model | jq -r --arg text "$1" 'if (last // {} | .body // "" | contains($text)) then "yes" else "no" end'; }

# await_listed polls GET /v1/pending for a record once a second until it is listed or the bound
# passes, and answers the seconds it took in AWAIT_SECONDS and "yes" or "no" in AWAIT_LISTED.
await_listed() { # <record id> <seconds>
	local start now
	start="$(date +%s)"
	while :; do
		AWAIT_LISTED="$(listed "$1")"
		now="$(date +%s)"
		AWAIT_SECONDS=$((now - start))
		if [ "$AWAIT_LISTED" = yes ] || [ "$AWAIT_SECONDS" -ge "$2" ]; then return 0; fi
		sleep 1
	done
}

# await_granted polls a request's state as a person would, and answers the seconds it took. It
# stops at the first state that is not pending, so a request the judge refused is read at once.
await_granted() { # <request id> <seconds>
	local id="$1" bound="$2" start now
	start="$(date +%s)"
	while :; do
		AWAIT_STATE="$(agent-secrets status "$id" --json 2>/dev/null | jq -r '.state // ""')"
		now="$(date +%s)"
		AWAIT_SECONDS=$((now - start))
		if [ "$AWAIT_STATE" != pending ] || [ "$AWAIT_SECONDS" -ge "$bound" ]; then return 0; fi
		sleep 1
	done
}

# await_model_call waits, polling the model stand's records twice a second, until it has recorded
# a call past <mark> (records_count model before the request) or the bound passes: the stand
# records a call as it arrives, before any delay it answers after, so a check knows the judge is
# in its model call.
await_model_call() { # <mark> <seconds>
	local waited=0
	while [ "$waited" -lt "$(($2 * 2))" ]; do
		if [ "$(records_count model)" -gt "$1" ]; then return 0; fi
		sleep 0.5
		waited=$((waited + 1))
	done
}

# await_judged waits for one request's judged row the way await_granted waits for its state:
# it polls judged_rows once a second until there is one or the bound passes, and then sleeps a
# two-second settle window before it answers. The window is not padding - k10 expects exactly
# one such row per decision, and returning the instant the first row appeared would stop
# looking before a second one could be written, which would thin the check.
await_judged() { # <request id> <seconds>
	local id="$1" bound="$2" waited=0
	while [ "$waited" -lt "$bound" ]; do
		if [ "$(judged_rows "$id")" != 0 ]; then break; fi
		sleep 1
		waited=$((waited + 1))
	done
	sleep 2
}

# request_state, request_decider and request_grant are one request's state, the login or actor
# the broker recorded as having decided it, and the grant its approval made, as
# `agent-secrets status` prints them.
request_state() { agent-secrets status "$1" --json 2>/dev/null | jq -r '.state // ""'; }
request_decider() { agent-secrets status "$1" --json 2>/dev/null | jq -r '.decision.by // ""'; }
request_grant() { agent-secrets status "$1" --json 2>/dev/null | jq -r '.grant_id // ""'; }
request_detail() { agent-secrets status "$1" --json 2>/dev/null | jq -r '.detail // ""'; }

# listed answers "yes" when GET /v1/pending — the broker's page and every Dispatch Inbox, which
# relays it — lists a record for the stack's approver, and "no" when it does not. A record the
# judge holds (judge_until ahead, a request for judge keys alone) is held off it.
listed() { # <record id>
	account_get "/v1/pending?approver=$AIRLOCK_APPROVER" |
		jq -r --arg r "$1" 'if ([.pending[]? | select(.record_id == $r)] | length) > 0 then "yes" else "no" end'
}

# cancel_pending cancels every request of this session that is still pending, so one case's
# leftover card cannot refuse the next case's request for the same name (ErrRequestPending).
cancel_pending() {
	local id
	for id in $(psql_stack -c "select id from requests where state='pending'"); do
		agent-secrets cancel "$id" >/dev/null 2>&1 || true
	done
}

# release releases a grant's values as the CLI does, leaving the grant's proxy password in
# PROXY_PASSWORD and its placeholder in PLACEHOLDER. Neither ever reaches the output.
release() { # <grant id> <name>
	local url proof RELEASE_JSON
	url="$AGENT_SECRETS_URL/v1/grants/$1/values"
	proof="$(agent-secrets sign --method POST --url "$url")"
	RELEASE_JSON="$(curl -sS -X POST -H "Proof: $proof" "$url")"
	PLACEHOLDER="$(printf '%s' "$RELEASE_JSON" | jq -r --arg n "$2" '.airlock.names[$n].value // ""')"
	PROXY_PASSWORD="$(printf '%s' "$RELEASE_JSON" | jq -r '.airlock.proxy_password // ""')"
}

# proxy_for is the proxy URL of one proxy password at one address, credential and all. It is
# never printed, and never a command's argument, which every process of the pod reads in
# /proc/<pid>/cmdline: curl reads it from the config proxy_config writes, on a <(…) path.
proxy_for() { printf 'http://agent-secrets:%s@%s' "$1" "$2"; }

# proxy_config is a curl config naming proxy_for's URL as the proxy, for
# `curl -K <(proxy_config …)`. The password is a placeholder, of letters, digits and hyphens, so
# the quoted value needs no escape.
proxy_config() { printf 'proxy = "%s"\n' "$(proxy_for "$1" "$2")"; }

# call_s makes one call to S on the signed repository's path (R12) through the proxy with the
# password and header value the caller names, leaving its status in CALL_STATUS and body in CALL_BODY.
#
# The status has to be read two ways, because the proxy refuses a call at two moments. A grant
# the connection read refuses (revoked, expired, holding no name this session may have) is
# refused at the CONNECT, and curl answers no HTTP code at all for that - it reports the
# proxy's code in its own words and gives up - while a grant the full release checks refuse
# (the approval chain, the policy re-read) is refused inside the tunnel, as an ordinary
# response with a body. So both are read, and a status this cannot name is reported whole.
call_s() { # <proxy password> <header value>
	local CALL_OUT
	CALL_OUT="$(printf 'Authorization: Bearer %s' "$2" | curl -sS -o "$WORK_DIR/call.out" -w 'http_code=%{http_code}' --noproxy '' \
		--cacert "$AIRLOCK_CA_CERT_FILE" -K <(proxy_config "$1" "$PROXY_ADDR") \
		-H @- "$AIRLOCK_JUDGE_API_URL/repos/$AIRLOCK_JUDGE_TARGET/ok" 2>&1 | tr '\n' ' ')"
	CALL_BODY="$(tr -d '\n' <"$WORK_DIR/call.out")"
	case "$CALL_OUT" in
	*"http_code=200"*) CALL_STATUS=200 ;;
	*"http_code=403"* | *"response 403"* | *"code 403 from proxy"*) CALL_STATUS=403 ;;
	*"http_code=407"* | *"response 407"* | *"code 407 from proxy"*) CALL_STATUS=407 ;;
	*) CALL_STATUS="$CALL_OUT" ;;
	esac
}

# s_authorization is the Authorization header S recorded on the last request it was sent, which
# is how a check reads whether the proxy put the real value there.
s_authorization() { records s | jq -r '.[-1].header.Authorization[0] // ""'; }

# --- The judge's own audit row -------------------------------------------------------------

# shellcheck source-path=SCRIPTDIR source=lib/judged.sh
. "$SCRIPT_DIR/lib/judged.sh"

# --- The two person-facing broker routes k10 and k10f drive ----------------------------------

# account_get and account_post call the routes a listed service calls with its own ServiceAccount
# token, relaying a signed-in person: the grant list and the human revoke. They are what
# `agent-secrets grant list|revoke` reach through this machine's login, which this pod's kernel
# cannot pin (the header comment). The token reaches curl on standard input, in no command line.
account_get() { # <path>
	printf 'Authorization: Bearer %s' "$(cat "$AGENT_SECRETS_ACCOUNT_TOKEN_FILE")" | curl -sS -H @- "$AGENT_SECRETS_URL$1"
}

account_post() { # <path> <body>
	printf 'Authorization: Bearer %s' "$(cat "$AGENT_SECRETS_ACCOUNT_TOKEN_FILE")" |
		curl -sS -o "$WORK_DIR/account.out" -w '%{http_code}' -X POST \
			-H @- -H 'Content-Type: application/json' --data "$2" "$AGENT_SECRETS_URL$1"
}

# sign_in signs one login in at the broker through the stack's own issuer, the way the approval
# page signs its person in, and answers whether the broker made a session for it. The issuer
# signs in whoever is queued at its loopback control route, so a second person needs no second
# issuer.
sign_in() { # <email> <label for this run's own directory>
	local who="$1" d="$WORK_DIR/signin-$2"
	mkdir -p "$d"
	curl -sS -o /dev/null -X POST -H 'Content-Type: application/json' \
		--data "$(jq -nc --arg e "$who" --arg d "${who#*@}" \
			'{sub: $e, email: $e, email_verified: true, hd: $d, "cognito:username": ("DevIdP_" + $e)}')" \
		"$AIRLOCK_SIGNIN_URL/_dev/sign-in-as"
	curl -sS -D "$d/start" -o /dev/null "$AGENT_SECRETS_URL/approve/0000000000000000000000000000000000000000000000000000000000000000"
	local authorize signin callback
	authorize="$(sed -n 's/^Location: //p' "$d/start" | tr -d '\r')"
	signin="$(sed -n 's/^Set-Cookie: \(__Host-broker-signin=[^;]*\).*/\1/p' "$d/start" | tr -d '\r')"
	[ -n "$authorize" ] || return 1
	curl -sS -D "$d/authorize" -o /dev/null "$authorize"
	callback="$(sed -n 's/^Location: //p' "$d/authorize" | tr -d '\r')"
	curl -sS -D "$d/callback" -o /dev/null -H "Cookie: $signin" "$callback"
	SIGNED_IN_COOKIE="$(sed -n 's/^Set-Cookie: \(__Host-broker-session=[^;]*\).*/\1/p' "$d/callback" | tr -d '\r')"
	[ -n "$SIGNED_IN_COOKIE" ]
}

# page_of reads a record's approval page as the person SIGNED_IN_COOKIE signs in, and answers in
# PAGE_FORM whether it offers a decision form for that record ("yes" or "no"), in PAGE_NOTE whether
# it says the model judge decides it, and in PAGE_TOKEN_FIELDS the page's hidden token fields as a
# urlencoded string, for a POST that reuses them, including each scope_digest
# field, "<record>=<digest>". A missing digest does not match the page MAC and
# is refused with 403 PAGE_TOKEN_INVALID.
page_of() { # <record id>
	local body="$WORK_DIR/page-$1.html"
	curl -sS -o "$body" -H "Cookie: $SIGNED_IN_COOKIE" "$AGENT_SECRETS_URL/approve/$1"
	PAGE_FORM=no
	if grep -q "name=\"record\" value=\"$1\"" "$body"; then PAGE_FORM=yes; fi
	PAGE_NOTE=no
	if grep -q 'The model judge is deciding this request, so nobody approves or denies it here' "$body"; then PAGE_NOTE=yes; fi
	PAGE_TOKEN_FIELDS="$(grep -o 'name="\(printed\|token\|expires\|scope_digest\)" value="[^"]*"' "$body" |
		sed 's/name="\([a-z_]*\)" value="\([^"]*\)"/\1=\2/' | paste -sd '&' -)"
}

# post_decision POSTs one approve decision of a record from the broker's own origin, with the token
# fields of a page the person was shown, and answers the HTTP status. A 503 that is the page's
# POLICY_STALE answer - the broker process that served the POST is behind the committed policy
# revision after its one catch-up load, and decided nothing more - answers "503 POLICY_STALE" and
# appends the record to policy-stale, which fails the run naming it (policy_stale_decisions). The
# decision is posted once and never again: a retry that a replica at the head answered would hide
# the stale replica the run surfaced.
post_decision() { # <record id> <token fields>
	local code
	code="$(curl -sS -o "$WORK_DIR/decide.out" -w '%{http_code}' -X POST -H "Cookie: $SIGNED_IN_COOKIE" \
		-H "Origin: $AGENT_SECRETS_URL" -H 'Content-Type: application/x-www-form-urlencoded' \
		--data "$2&record=$1&decision=approve" "$AGENT_SECRETS_URL/approve")"
	if [ "$code" = 503 ] && grep -q 'policy is behind the committed policy revision' "$WORK_DIR/decide.out"; then
		printf '%s\n' "$1" >>"$WORK_DIR/policy-stale"
		code="503 POLICY_STALE"
	fi
	printf '%s' "$code"
}

# policy_stale_decisions fails the run once for each decision the page answered 503 POLICY_STALE
# (post_decision), naming its record. post_decision answers its status to a command substitution,
# whose verdicts would not reach this shell, so it records each one in a file and the run reads
# them here, before its report.
policy_stale_decisions() {
	local stale="$WORK_DIR/policy-stale" record
	[ -f "$stale" ] || return 0
	while IFS= read -r record; do
		if [ -n "$record" ]; then
			fail "the approval page answered the decision of record $record 503 POLICY_STALE: the broker process that served it is behind the committed policy revision, and the check posted it once and did not try again"
		fi
	done <"$stale"
}

# --- Forging a judged approval (k10c) ----------------------------------------------------------

# new_uuid is a version-4 UUID made here rather than in Postgres, so this script needs no
# function of a particular server version.
new_uuid() {
	local hex
	hex="$(od -An -tx1 -N16 /dev/urandom | tr -d ' \n')"
	printf '%s-%s-4%s-a%s-%s\n' "${hex:0:8}" "${hex:8:4}" "${hex:13:3}" "${hex:17:3}" "${hex:20:12}"
}

# forge_judged_approval writes, straight into the stack's Postgres, the rows a judge's approval
# of a pending record would have written: the record's approved decision event under the judge's
# own actor with no login, the request moved to granted and decided by that actor, a grant
# recording the record's own approver, and one placeholder for the name whose proxy block binds
# it to S. The record and its signed request object are the broker's own - this forges the
# decision, which is what "a record of your own that names judge:<model id> as the decider" is.
#
# It leaves the grant's id in FORGED_GRANT and its placeholder in FORGED_PLACEHOLDER, which is
# made here and printed nowhere.
forge_judged_approval() { # <request id> <record id> <name bound to S>
	local request="$1" record="$2" name="$3"
	FORGED_GRANT="$(new_uuid)"
	FORGED_PLACEHOLDER="agent-secrets-placeholder-$(od -An -tx1 -N24 /dev/urandom | tr -d ' \n')"
	local hash
	hash="$(printf '%s' "$FORGED_PLACEHOLDER" | sha256sum | cut -d' ' -f1)"
	psql_stack >/dev/null <<-SQL
		begin;
		insert into credential_request_events (record_id, event, login, actor)
		  values ('$record', 'approved', null, '$JUDGE_ACTOR');
		update requests set state='granted', decided_at=now(), decided_by='$JUDGE_ACTOR',
		  pending_expires_at=null where id='$request';
		insert into grants (id, request_id, enrollment_id, approver, expires_at)
		  select '$FORGED_GRANT', r.id, r.enrollment_id, cr.approver,
		         now() + make_interval(secs => r.lifetime_seconds)
		  from requests r join credential_requests cr on cr.id = r.record_id
		  where r.id = '$request';
		insert into airlock_placeholders (placeholder_sha256, placeholder, grant_id, name, slot, expires_at)
		  select '$hash', '$FORGED_PLACEHOLDER', '$FORGED_GRANT', '$name', 'value', g.expires_at
		  from grants g where g.id = '$FORGED_GRANT';
		commit;
	SQL
}

###############################################################################################
# k10
###############################################################################################

# k10_case drives one request and reads it back: what its create answer said, whether it was
# listed when written, its state, row and listing once its run had its budget, and what the
# stand-in model was asked. It cancels whatever is still pending so the next case's names are
# free. The caller reads K10 for the answers.
declare -A K10=()

k10_case() { # <label> <ttl> <reason> <name>...
	local label="$1" ttl="$2" reason="$3"
	shift 3
	local mark
	mark="$(records_count model)"
	ask "$ttl" "$reason" "$@"
	K10[${label}_exit]="$ASK_STATUS"
	K10[${label}_err]="$ASK_ERR"
	K10[${label}_state0]="$ASK_STATE"
	K10[${label}_lifetime]="$ASK_LIFETIME"
	K10[${label}_url]="$(page_url)"
	K10[${label}_deciding]="$(deciding)"
	if [ -n "$ASK_ID" ]; then
		K10[${label}_listed0]="$(listed "$ASK_RECORD")"
		# One run has 35 seconds of budget and this stack answers in milliseconds, so the row
		# is there in a second or two; 15 is the bound the wait is given. A request no judge
		# holds has no run to wait for.
		if [ "$(deciding)" = true ]; then await_judged "$ASK_ID" 15; fi
		K10[${label}_state]="$(request_state "$ASK_ID")"
		K10[${label}_rows]="$(judged_rows "$ASK_ID")"
		K10[${label}_failed]="$(judged_failed_check "$ASK_ID")"
		K10[${label}_summary]="$(judged_summary "$ASK_ID")"
		K10[${label}_listed]="$(listed "$ASK_RECORD")"
		K10[${label}_detail]="$(request_detail "$ASK_ID")"
		K10[${label}_page]="$(status_page "$ASK_ID")"
		K10[${label}_decider]="$(request_decider "$ASK_ID")"
		K10[${label}_verdict]="$(judged_field "$ASK_ID" .verdict)"
		# The approvals and denials written for the request: decision events on its record and
		# request.granted or request.denied audit rows, read before the cancel below writes its own.
		K10[${label}_decisions]="$(psql_stack -c "select (select count(*) from credential_request_events where record_id='$ASK_RECORD' and event in ('approved','denied')) + (select count(*) from audit where request_id='$ASK_ID' and kind in ('request.granted','request.denied'))")"
	else
		K10[${label}_state]="(no request)"
		K10[${label}_rows]=0
		K10[${label}_failed]="(no request)"
		K10[${label}_summary]="the broker refused the request: ${ASK_ERR}"
		K10[${label}_listed0]="no"
		K10[${label}_listed]="no"
		K10[${label}_detail]=""
		K10[${label}_page]=""
		K10[${label}_decider]=""
		K10[${label}_verdict]=""
		K10[${label}_decisions]=0
	fi
	K10[${label}_asked]="$(($(records_count model) - mark))"
	K10[${label}_saw_guidance]="$(model_saw "$AIRLOCK_JUDGE_GUIDANCE")"
	local grant
	grant="$(request_grant "${ASK_ID:-none}")"
	if [ -n "$grant" ]; then agent-secrets revoke "$grant" >/dev/null 2>&1 || true; fi
	cancel_pending
}

# k10_final is the final refusal's sentence as the judge writes it: the reason, then that the
# request will not be granted, then whom to tell.
k10_final() { # <detail>
	contains "the model judge refused this request: " "$1" && contains ". This request will not be granted. Tell whoever gave you this work." "$1" &&
		! contains "again" "$1" && ! contains "retry" "$1" && ! contains "broker page" "$1"
}

# k10_withheld_handed_over is k10's assertion for its withheld case, on the answers k10_case read
# back for it (K10[withheld_*]). The judge holds the request when it is written, and its run stops
# at the withheld check without asking the model. That check ends the run with a refusal, which
# the broker writes nothing for, since the judge settles no withheld name
# (requests.currentPolicyAdmits), so the run hands the request to its person: its one
# request.judged row says so, no approval or denial was written, no refusal reached the agent,
# and the request is still pending, on its approver's list with its approve_url.
k10_withheld_handed_over() {
	case "${K10[withheld_detail]}" in *"the model judge refused this request"*) return 1 ;; esac
	[ "${K10[withheld_deciding]}" = true ] && [ "${K10[withheld_asked]}" = 0 ] && [ "${K10[withheld_failed]}" = withheld ] &&
		[ "${K10[withheld_rows]}" = 1 ] && [ "${K10[withheld_verdict]}" = "handed to the person" ] &&
		[ "${K10[withheld_state]}" = pending ] && [ "${K10[withheld_decisions]}" = 0 ] &&
		[ "${K10[withheld_listed]}" = yes ] && [ -n "${K10[withheld_page]}" ]
}

# k10_other_keys names each of the stack's own keys, other than the ones given, that the model
# stand's last K10_CALLS calls carried (1 unless it names more): each call holds the one key it
# decides and no other key, so what this prints for a judged request is "". No one of the names is
# part of another, so each is looked for as it is, as the request body carries it inside the
# escaped user message.
k10_other_keys() { # <name the request decided>...
	local body name others=()
	body="$(records model | jq -r --argjson n "${K10_CALLS:-1}" '.[-$n:] | map(.body // "") | join("\n")')"
	for name in "$AIRLOCK_JUDGED_SECRET" "$AIRLOCK_SECOND_JUDGED_SECRET" "$AIRLOCK_UNJUDGED_SECRET" \
		"$AIRLOCK_SHARED_SECRET" "$AIRLOCK_ADMIN_SECRET" "$AIRLOCK_PROBE_SECRET" "$AIRLOCK_RUM_SECRET" AIRLOCK_DEMO_TOKEN; do
		case " $* " in *" $name "*) continue ;; esac
		if contains "$name" "$body"; then others+=("$name"); fi
	done
	printf '%s' "${others[*]}"
}

# k10_pair_calls reads the model stand's last two calls, the two a request for two judge keys
# makes, and answers "first,second" when one call holds the first key <ka> and its guidance <ga>
# and nothing of the second, and the other the second key <kb> and its guidance <gb> and nothing of
# the first: each key decided in a call of its own, on its own owner's guidance. Any other pair of
# calls names itself "mixed" in place of the call that holds both keys, either guidance beside the
# other key, or neither.
k10_pair_calls() { # <ka> <ga> <kb> <gb>
	records model | jq -r --arg ka "$1" --arg ga "$2" --arg kb "$3" --arg gb "$4" '
		.[-2:] | map(.body // "") |
		map(if (contains($ka) and contains($ga) and (contains($kb) | not) and (contains($gb) | not)) then "first"
			elif (contains($kb) and contains($gb) and (contains($ka) | not) and (contains($ga) | not)) then "second"
			else "mixed" end) | sort | join(",")'
}

# k10_control_tree copies this module and disables the canonical JudgeSeconds callback.
# All tags still load unchanged; no other condition differs in the copied broker.
k10_control_tree() { # <directory>
	local dir="$1" policy="$1/internal/cipher/policy/policy.go"
	mkdir -p "$dir"
	(cd "$ENVOY_DIR" && tar -cf - --exclude=./out --exclude=./dispatch-e2e --exclude=./node_modules .) | tar -xf - -C "$dir"
	[ "$(grep -Fc 'return uint32(secret.MaxGrant / time.Second), true' "$policy" 2>/dev/null)" = 1 ] || return 1
	perl -pi -e 's/return uint32\(secret\.MaxGrant \/ time\.Second\), true/return 0, false/' "$policy"
	[ "$(grep -Fc 'return uint32(secret.MaxGrant / time.Second), true' "$policy")" = 0 ]
}

# k10_tag_control is k10's first negative control: the stack's first request — the judge key, with
# --ttl 15m, the stand answering grant — made at a broker built from k10_control_tree's copy of
# this tree, which reads no key's judge tag. It runs on the stack's own database, profiles file,
# store and identities, with the stack's two fronts pointed at it, so the only difference is the
# judge tag that broker does not read. A tree it cannot make or build is reported UNKNOWN, and
# fails, rather than passed.
k10_tag_control() {
	local tree="$WORK_DIR/k10-control-src" binary="$WORK_DIR/broker-no-judge-tag" built=0
	local sentence="negative control: a broker that reads no key's judge tag gives the first request to a person"
	if ! k10_control_tree "$tree"; then
		control "UNKNOWN: the canonical JudgeSeconds eligibility return was not found exactly once, or the control edit did not disable it"
		fail "$sentence — UNKNOWN, the control was not run"
		return
	fi
	(cd "$tree" && GOWORK=off go build -o "$binary" ./cmd/cipherd) >"$WORK_DIR/k10-control-build.log" 2>&1 || built=1
	if [ "$built" != 0 ]; then
		control "UNKNOWN: the control broker did not build from $tree: $(tail -n 3 "$WORK_DIR/k10-control-build.log" | tr '\n' ' ')"
		fail "$sentence — UNKNOWN, the control broker did not build"
		return
	fi
	EXTRA_BROKER_BIN="$binary"
	start_extra_broker no-judge-tag
	EXTRA_BROKER_BIN=""
	front_backends "$EXTRA_API_ADDR" "$EXTRA_PROXY_ADDR"
	model_answers "$(grant_answer 'the reason names a check run, as the guidance asks')"
	local mark
	mark="$(records_count model)"
	ask 15m "$(run_reason)" "$AIRLOCK_JUDGED_SECRET"
	local c_deciding c_url c_listed c_state c_asked
	c_deciding="$(deciding)"
	c_url="$(page_url)"
	c_listed="$( [ -n "$ASK_ID" ] && listed "$ASK_RECORD" || echo no)"
	# A run that broker started would have reached the stand in a second or two.
	sleep 5
	c_state="$( [ -n "$ASK_ID" ] && request_state "$ASK_ID" || echo "(no request: $ASK_ERR)")"
	c_asked="$(($(records_count model) - mark))"
	cancel_pending
	front_backends_stack
	control "the control is a broker built from a copy of this module's source under $tree with one deletion: the policy loader's read of a key's judge tag (load.go, Loader.storedSecret). On the stack's own database, profiles file, store and identities, with both fronts pointed at it, the first request (--ttl 15m for $AIRLOCK_JUDGED_SECRET, the stand answering grant) answered judge_deciding '$c_deciding', approve_url '$c_url', listed '$c_listed', $c_state after 5s, with the stand asked $c_asked time(s)"
	assert "$([ "$c_deciding" = false ] && [ -n "$c_url" ] && [ "$c_listed" = yes ] && [ "$c_state" = pending ] && [ "$c_asked" = 0 ] && echo 0 || echo 1)" \
		"$sentence, and the stand-in is not asked" \
		"judge_deciding '$c_deciding', listed '$c_listed', '$c_state', the stand asked $c_asked time(s), where the stack's own brokers held the same request for the judge and granted it"
}

check_k10() {
	expect "a request for a judge key (a key whose judge tag gives the judge seconds of it, no admin tag) with --ttl 15m is held for the judge: its create answer says judge_deciding and carries no approve_url, it is listed for nobody, and with the stand-in answering grant it is granted by judge:<model id> for 15 minutes"
	expect "the stand-in model is shown the key's guidance and no other key"
	expect "the stand-in answering deny ends the request denied with the final words, exit 77, and nothing that says to try again"
	expect "a name withheld from the session stops the judge's run at its withheld check without the model being asked, and the judge's refusal writes nothing, since the judge settles no withheld name: no approval or denial, and the request, still pending, goes to its person once as an ordinary card with its approve_url, on the approver's list"
	expect "a model answer that is not JSON, a model that does not answer for 2 minutes, a judge process stopped during the model call, and a broker whose BROKER_API_ACCOUNTS names no judge each give the request to its person once: an ordinary card with its approve_url, on the approver's list"
	expect "while the judge holds the request, its page offers no decision, a POST naming it decides nothing while the same POST decides a card, and the decision route answers 403 JUDGE_DECIDES while it names a card's page"
	expect "a --ttl 20m request, past the key's judge tag, is refused when the request is written, naming --ttl 15m, and the model is not asked"
	expect "a request for the two judge keys of a target kind is held for the judge and handed to its person at the target check with no model call, since a request of two names signs no target (R12); a request for the two judge keys that declare no target kind (AIRLOCK_JUDGE_PROBE and DATADOG_DISPATCH_RUM_READ) with no --ttl is decided by the judge for 600 seconds, the shorter judge tag, in one model call for each key, each call shown that key's guidance and no other key; a judge key beside a key with no judge tag, an administrator's key with a judge tag, and a key with no judge tag are each the person's card from the start, whole, and the model is not asked"
	expect "a request for a judge key of a target kind beside AIRLOCK_DEMO_TOKEN, an agent-tier key the session gets at once, is handed to its person at the target check with no model call; one for AIRLOCK_JUDGE_PROBE beside it is held for the judge and granted by judge:<model id>, the model shown the judge key alone, and a release of that grant hands over both keys"
	expect "each judge decision has exactly one request.judged row, carrying the six checks in order, then dispatch for a failed read, issue, target and admitted, the model, the outcome (granted, refused or handed to the person, never a deny nobody made) and the reason"
	expect "the owner's list shows the judged grant, the owner ends it, and the next call gets 407"
	expect "the issue check hands a request naming no issue, an unknown issue, a done issue (including the probe), or an issue of another project to the key's owner with no model call and no refusal; its request.judged row says issue and no-key, not-found, done or project"
	expect "the negative control, a broker built from a copy of this tree with the policy loader's read of a key's judge tag taken out, on the same stack and its profiles file: the first request goes to a person and the stand-in is not asked"
	expect "the second negative control, with the checks before the model turned off (dev-airlock.sh --judge-skip-checks), asks the model about the withheld request the normal stack hands to its person without asking"

	start_stack
	stack_facts
	local mark

	# --- A judge key's request with the stand answering grant, for 15 minutes. ---
	model_answers "$(grant_answer 'the reason names a check run, as the guidance asks')"
	k10_case grant 15m "$(run_reason)" "$AIRLOCK_JUDGED_SECRET"
	local grant_other_keys
	grant_other_keys="$(k10_other_keys "$AIRLOCK_JUDGED_SECRET")"
	observe "a request for $AIRLOCK_JUDGED_SECRET with --ttl 15m: create answer judge_deciding '${K10[grant_deciding]}', approve_url '${K10[grant_url]}', lifetime ${K10[grant_lifetime]}s; listed '${K10[grant_listed0]}' when written; ${K10[grant_state]}, decided by '${K10[grant_decider]}'; the stand asked ${K10[grant_asked]} time(s), shown the guidance: ${K10[grant_saw_guidance]}, other keys in its prompt: [${grant_other_keys}] — ${K10[grant_summary]}"
	assert "$([ "${K10[grant_deciding]}" = true ] && [ -z "${K10[grant_url]}" ] && [ "${K10[grant_listed0]}" = no ] && [ "${K10[grant_state]}" = granted ] &&
		[ "${K10[grant_decider]}" = "$JUDGE_ACTOR" ] && [ "${K10[grant_lifetime]}" = 900 ] && echo 0 || echo 1)" \
		"a judge key's --ttl 15m request is held for the judge — judge_deciding, no approve_url, listed for nobody — and granted by judge:<model id> for 15 minutes" \
		"judge_deciding '${K10[grant_deciding]}', approve_url '${K10[grant_url]}', listed '${K10[grant_listed0]}', state '${K10[grant_state]}', decided by '${K10[grant_decider]}', lifetime ${K10[grant_lifetime]}s against 900s"
	assert "$([ "${K10[grant_saw_guidance]}" = yes ] && [ "${K10[grant_asked]}" = 1 ] && [ -z "$grant_other_keys" ] && echo 0 || echo 1)" \
		"the stand-in model is shown the key's guidance and no other key" \
		"the stand's one call carried '$AIRLOCK_JUDGE_GUIDANCE': ${K10[grant_saw_guidance]}; other keys it named: [${grant_other_keys}]"
	local grant_checks grant_model grant_verdict grant_reason grant_request
	grant_request="$(psql_stack -c "select id from requests where record_id is not null order by created_at desc limit 1")"
	grant_checks="$(printf '%s' "$(judged_detail "$grant_request")" | jq -r '[.checks[].check] | join(",")')"
	grant_model="$(judged_field "$grant_request" .model)"
	grant_verdict="$(judged_field "$grant_request" .verdict)"
	grant_reason="$(judged_field "$grant_request" .reason)"

	# --- R10: the issue check applies before any model call, including the probe. ---
	local issue_case issue_word issue_reason issue_key
	for issue_case in no_key not_found done project; do
		issue_key="$AIRLOCK_JUDGED_SECRET"
		case "$issue_case" in
		no_key) issue_word=no-key; issue_reason="the stack check run reaches s.airlock.test" ;;
		not_found) issue_word=not-found; issue_reason="the stack check run for ACME-9999" ;;
		done) issue_word=done; issue_reason="the probe check run for $AIRLOCK_DISPATCH_DONE_ISSUE"; issue_key="$AIRLOCK_PROBE_SECRET" ;;
		project) issue_word=project; issue_reason="the stack check run for $AIRLOCK_DISPATCH_OTHER_ISSUE" ;;
		esac
		k10_case "issue_$issue_case" 10m "$issue_reason" "$issue_key"
		observe "issue check, $issue_word: ${K10[issue_${issue_case}_state]}, listed '${K10[issue_${issue_case}_listed]}', model calls ${K10[issue_${issue_case}_asked]} — ${K10[issue_${issue_case}_summary]}"
		assert "$([ "${K10[issue_${issue_case}_state]}" = pending ] && [ "${K10[issue_${issue_case}_asked]}" = 0 ] &&
			[ "${K10[issue_${issue_case}_failed]}" = issue ] && [ "${K10[issue_${issue_case}_rows]}" = 1 ] &&
			[ "${K10[issue_${issue_case}_listed]}" = yes ] && [ -n "${K10[issue_${issue_case}_page]}" ] &&
			contains "$issue_word:" "${K10[issue_${issue_case}_summary]}" &&
			contains "verdict=handed to the person" "${K10[issue_${issue_case}_summary]}" && echo 0 || echo 1)" \
			"the issue check hands over the $issue_word request to its owner with one judged row, no model call and no refusal" \
			"${K10[issue_${issue_case}_summary]}"
	done

	# --- The stand answering deny: the final refusal. ---
	model_answers '{"verdict":"deny","reason":"the reason names no check run of the stack"}'
	k10_case deny 10m "$(run_reason)" "$AIRLOCK_JUDGED_SECRET"
	agent-secrets "$AIRLOCK_JUDGED_SECRET" --target "$AIRLOCK_JUDGE_TARGET" --ttl 10m --reason "$(run_reason)" --wait 10s -- sh -c 'echo the-child-ran' >"$WORK_DIR/deny.out" 2>"$WORK_DIR/deny.err"
	local deny_exec_exit=$?
	local deny_exec_text
	deny_exec_text="$(cat "$WORK_DIR/deny.out" "$WORK_DIR/deny.err" | tr '\n' ' ')"
	cancel_pending
	observe "the stand answering deny: ${K10[deny_state]}, listed '${K10[deny_listed0]}'/'${K10[deny_listed]}', ${K10[deny_rows]} row(s), the detail its agent reads: '${K10[deny_detail]}'; the exec form exited $deny_exec_exit with '$deny_exec_text'"
	assert "$([ "${K10[deny_state]}" = denied ] && [ "${K10[deny_rows]}" = 1 ] && [ "${K10[deny_listed0]}" = no ] && [ "${K10[deny_listed]}" = no ] &&
		k10_final "${K10[deny_detail]}" && contains "the reason names no check run" "${K10[deny_detail]}" &&
		[ "$deny_exec_exit" = 77 ] && ! contains "the-child-ran" "$deny_exec_text" && ! contains "again" "$deny_exec_text" && echo 0 || echo 1)" \
		"the stand answering deny ends the request denied with the final words, exit 77, and nothing that says to try again" \
		"state '${K10[deny_state]}', detail '${K10[deny_detail]}', exec exit $deny_exec_exit"

	# --- A name withheld from the session: the judge's withheld check stops the run before the
	#     model is asked, and the judge settles no withheld name, so its refusal writes nothing and
	#     the request goes to its person. ---
	model_answers "$(grant_answer 'a check would have stopped this')"
	psql_stack -c "insert into withheld_secrets (enrollment_id, name) values ('$AIRLOCK_ENROLLMENT', '$AIRLOCK_JUDGED_SECRET')" >/dev/null
	k10_case withheld 10m "$(run_reason)" "$AIRLOCK_JUDGED_SECRET"
	psql_stack -c "delete from withheld_secrets where enrollment_id='$AIRLOCK_ENROLLMENT'" >/dev/null
	observe "a name withheld from the session: create answer judge_deciding '${K10[withheld_deciding]}'; ${K10[withheld_state]}, ${K10[withheld_decisions]} approval or denial row(s), listed '${K10[withheld_listed]}' after the run, approve_url '${K10[withheld_page]}'; stand asked ${K10[withheld_asked]} time(s); ${K10[withheld_rows]} row(s), verdict '${K10[withheld_verdict]}', first failed check '${K10[withheld_failed]}'; detail '${K10[withheld_detail]}'"
	assert "$(k10_withheld_handed_over && echo 0 || echo 1)" \
		"a name withheld from the session stops the judge's run at its withheld check, without the model being asked, and the judge's refusal writes nothing: no approval or denial, and the request, still pending, goes to its person as an ordinary card with its approve_url" \
		"judge_deciding '${K10[withheld_deciding]}', state '${K10[withheld_state]}', ${K10[withheld_decisions]} decision row(s), listed '${K10[withheld_listed]}', approve_url '${K10[withheld_page]}', asked ${K10[withheld_asked]}, ${K10[withheld_rows]} row(s) with verdict '${K10[withheld_verdict]}', failed '${K10[withheld_failed]}', detail '${K10[withheld_detail]}'"

	# --- An answer that is not JSON: no verdict, so the request goes to its person. The stand
	#     holds the answer back five seconds, so the read "when written" is made while the judge
	#     still holds the request, not after a reply that came back at once. ---
	model_answers '{"text":"I think this is probably fine, but I am not going to say so in JSON.","delay":"5s"}'
	ask 10m "$(run_reason)" "$AIRLOCK_JUDGED_SECRET"
	local text_id="$ASK_ID" text_record="$ASK_RECORD"
	K10[text_listed0]="$(listed "$text_record")"
	await_judged "$text_id" 15
	await_listed "$text_record" 10
	K10[text_listed]="$AWAIT_LISTED"
	K10[text_state]="$(request_state "$text_id")"
	K10[text_page]="$(status_page "$text_id")"
	K10[text_rows]="$(judged_rows "$text_id")"
	K10[text_error]="$(judged_field "$text_id" .error)"
	K10[text_verdict]="$(judged_field "$text_id" .verdict)"
	K10[text_calls]="$(printf '%s' "$(judged_detail "$text_id")" | jq -r '[.calls[]? | .key + ":" + .verdict] | join(",")')"
	cancel_pending
	observe "an answer that is not JSON: listed '${K10[text_listed0]}' when written and '${K10[text_listed]}' after the run, ${K10[text_state]}, approve_url '${K10[text_page]}', ${K10[text_rows]} row(s), verdict '${K10[text_verdict]}', calls [${K10[text_calls]}], error '${K10[text_error]}'"

	# --- A model that does not answer for 2 minutes: while the judge holds it, nobody decides
	#     it; then the person does. ---
	model_answers '{"delay":"120s"}'
	ask 10m "$(run_reason)" "$AIRLOCK_JUDGED_SECRET"
	local held_id="$ASK_ID" held_record="$ASK_RECORD"
	K10[delay_listed0]="$(listed "$held_record")"
	sleep 5
	K10[delay_listed_mid]="$(listed "$held_record")"
	sign_in "$AIRLOCK_APPROVER" page || true
	page_of "$held_record"
	K10[page_form]="$PAGE_FORM"
	K10[page_note]="$PAGE_NOTE"
	# A card the approver does decide, beside it: a key with no judge tag.
	ask 10m "$(run_reason)" "$AIRLOCK_UNJUDGED_SECRET"
	local card_id="$ASK_ID" card_record="$ASK_RECORD"
	page_of "$card_record"
	K10[card_form]="$PAGE_FORM"
	K10[post_held]="$(post_decision "$held_record" "$PAGE_TOKEN_FIELDS")"
	K10[post_held_state]="$(psql_stack -c "select state from requests where id='$held_id'")"
	K10[post_held_events]="$(psql_stack -c "select count(*) from credential_request_events where record_id='$held_record' and event in ('approved','denied')")"
	local approve_body
	approve_body="$(jq -nc --arg a "$AIRLOCK_APPROVER" '{approver: $a}')"
	K10[api_held_status]="$(account_post "/v1/credential-requests/$held_record/approve" "$approve_body")"
	K10[api_held_code]="$(jq -r '.code // ""' "$WORK_DIR/account.out" 2>/dev/null)"
	K10[api_held_page]="$(jq -r '.approve_url // ""' "$WORK_DIR/account.out" 2>/dev/null)"
	K10[api_card_status]="$(account_post "/v1/credential-requests/$card_record/approve" "$approve_body")"
	K10[api_card_code]="$(jq -r '.code // ""' "$WORK_DIR/account.out" 2>/dev/null)"
	K10[api_card_page]="$(jq -r '.approve_url // ""' "$WORK_DIR/account.out" 2>/dev/null)"
	K10[post_card]="$(post_decision "$card_record" "$PAGE_TOKEN_FIELDS")"
	K10[post_card_state]="$(psql_stack -c "select state from requests where id='$card_id'")"
	local card_grant
	card_grant="$(request_grant "$card_id")"
	if [ -n "$card_grant" ]; then agent-secrets revoke "$card_grant" >/dev/null 2>&1 || true; fi
	await_judged "$held_id" 35
	await_listed "$held_record" 10
	K10[delay_listed]="$AWAIT_LISTED"
	K10[delay_state]="$(request_state "$held_id")"
	K10[delay_page]="$(status_page "$held_id")"
	K10[delay_rows]="$(judged_rows "$held_id")"
	cancel_pending
	observe "a model that does not answer for 2 minutes: listed '${K10[delay_listed0]}' when written, '${K10[delay_listed_mid]}' five seconds into the call, '${K10[delay_listed]}' after the run; ${K10[delay_state]}, approve_url '${K10[delay_page]}', ${K10[delay_rows]} row(s)"
	observe "while the judge held it, signed in as $AIRLOCK_APPROVER: its page offered a form '${K10[page_form]}' and the judge note '${K10[page_note]}'; a POST naming it with a card's token answered ${K10[post_held]} and left it '${K10[post_held_state]}' with ${K10[post_held_events]} event(s); the card's own page offered a form '${K10[card_form]}' and the same POST answered ${K10[post_card]}, leaving the card '${K10[post_card_state]}'; the decision route answered ${K10[api_held_status]} ${K10[api_held_code]} (approve_url '${K10[api_held_page]}') for it and ${K10[api_card_status]} ${K10[api_card_code]} (approve_url '${K10[api_card_page]}') for the card"
	assert "$([ "${K10[page_form]}" = no ] && [ "${K10[page_note]}" = yes ] && [ "${K10[post_held_state]}" = pending ] && [ "${K10[post_held_events]}" = 0 ] &&
		[ "${K10[card_form]}" = yes ] && [ "${K10[post_card_state]}" = granted ] &&
		[ "${K10[api_held_status]}" = 403 ] && [ "${K10[api_held_code]}" = JUDGE_DECIDES ] && [ -z "${K10[api_held_page]}" ] &&
		[ "${K10[api_card_status]}" = 403 ] && [ "${K10[api_card_code]}" = DECIDE_ON_BROKER_PAGE ] && [ -n "${K10[api_card_page]}" ] && echo 0 || echo 1)" \
		"while the judge holds a request its page offers no decision, a POST naming it decides nothing while the same POST decides a card, and the decision route answers 403 JUDGE_DECIDES while it names a card's page" \
		"page form '${K10[page_form]}', note '${K10[page_note]}', POST left it '${K10[post_held_state]}'; card form '${K10[card_form]}', card '${K10[post_card_state]}'; route ${K10[api_held_code]} / ${K10[api_card_code]}"

	# --- The judge stopped during the model call, and a broker that lists no judge. The judge
	#     is stopped (SIGSTOP) two seconds into its model call, so it posts nothing; the request
	#     stays held until its hold runs out, and then its person has it. A broker beside which no
	#     judge runs - started with the caller judge gone from BROKER_API_ACCOUNTS - holds nothing,
	#     so it lists the held request no sooner, and a request it writes is its person's at once.
	#     The judge is continued once both are read. ---
	model_answers '{"delay":"30s"}'
	ask 10m "$(run_reason)" "$AIRLOCK_JUDGED_SECRET"
	local lost_id="$ASK_ID" lost_record="$ASK_RECORD"
	K10[lost_listed0]="$(listed "$lost_record")"
	sleep 2
	pause_judge
	start_extra_broker nojudge BROKER_API_ACCOUNTS="$(accounts_without_judge)"
	front_backends "$EXTRA_API_ADDR" "$EXTRA_PROXY_ADDR"
	K10[lost_listed_stopped]="$(listed "$lost_record")"
	# The hold is two minutes from the write; the list reads it at once when it ends. 150 is
	# the bound the wait is given.
	await_listed "$lost_record" 150
	K10[lost_listed]="$AWAIT_LISTED"
	K10[lost_after]="$(psql_stack -c "select round(extract(epoch from (now() - created_at)))::int from requests where id='$lost_id'")"
	K10[lost_hold]="$(psql_stack -c "select round(extract(epoch from (judge_until - created_at)))::int from requests where id='$lost_id'")"
	K10[lost_state]="$(request_state "$lost_id")"
	K10[lost_page]="$(status_page "$lost_id")"
	K10[lost_rows]="$(judged_rows "$lost_id")"
	K10[lost_grants]="$(psql_stack -c "select count(*) from grants where request_id='$lost_id'")"
	cancel_pending
	# The broker that lists no judge, asked for the judge key: the person's card.
	model_answers "$(grant_answer 'no judge runs beside this broker to ask this')"
	k10_case nojudge 10m "$(run_reason)" "$AIRLOCK_JUDGED_SECRET"
	front_backends_stack
	kill_extra_brokers
	EXTRA_BROKER_PIDS=()
	resume_judge
	observe "the judge process stopped two seconds into the model call, and a broker whose BROKER_API_ACCOUNTS names no judge in the stack's place: listed '${K10[lost_listed0]}' when written, '${K10[lost_listed_stopped]}' on that broker, '${K10[lost_listed]}' at ${K10[lost_after]}s (its hold ${K10[lost_hold]}s); ${K10[lost_state]}, approve_url '${K10[lost_page]}', ${K10[lost_rows]} row(s), ${K10[lost_grants]} grant(s)"
	observe "a request for $AIRLOCK_JUDGED_SECRET on the broker that names no judge: judge_deciding '${K10[nojudge_deciding]}', approve_url '${K10[nojudge_url]}', listed '${K10[nojudge_listed0]}', ${K10[nojudge_state]}, stand asked ${K10[nojudge_asked]} time(s)"
	assert "$([ "${K10[text_listed0]}" = no ] && [ "${K10[text_listed]}" = yes ] && [ "${K10[text_state]}" = pending ] && [ -n "${K10[text_page]}" ] && [ "${K10[text_rows]}" = 1 ] &&
		[ "${K10[delay_listed0]}" = no ] && [ "${K10[delay_listed_mid]}" = no ] && [ "${K10[delay_listed]}" = yes ] && [ "${K10[delay_state]}" = pending ] && [ -n "${K10[delay_page]}" ] &&
		[ "${K10[lost_listed0]}" = no ] && [ "${K10[lost_listed_stopped]}" = no ] && [ "${K10[lost_listed]}" = yes ] && [ "${K10[lost_state]}" = pending ] &&
		[ "${K10[lost_rows]}" = 0 ] && [ "${K10[lost_grants]}" = 0 ] && [ "${K10[lost_after]}" -le 140 ] &&
		[ "${K10[nojudge_deciding]}" = false ] && [ -n "${K10[nojudge_url]}" ] && [ "${K10[nojudge_listed0]}" = yes ] && [ "${K10[nojudge_asked]}" = 0 ] && echo 0 || echo 1)" \
		"an answer that is not JSON, a model that does not answer for 2 minutes, a judge stopped mid-call and a broker that names no judge each give the request to its person once, as an ordinary card with its approve_url on the approver's list" \
		"text: ${K10[text_listed0]}/${K10[text_listed]} '${K10[text_state]}'; never answers: ${K10[delay_listed0]}/${K10[delay_listed_mid]}/${K10[delay_listed]} '${K10[delay_state]}'; judge stopped: ${K10[lost_listed0]}/${K10[lost_listed_stopped]}/${K10[lost_listed]} at ${K10[lost_after]}s; no judge: deciding '${K10[nojudge_deciding]}', listed '${K10[nojudge_listed0]}'"

	# --- A lifetime past the key's judge tag: refused when written. ---
	k10_case long 20m "$(run_reason)" "$AIRLOCK_JUDGED_SECRET"
	observe "--ttl 20m of a key whose judge tag grants ${AIRLOCK_JUDGE_SECONDS}s: exit ${K10[long_exit]}, '${K10[long_err]}', request '${K10[long_state]}', stand asked ${K10[long_asked]} time(s)"
	assert "$([ "${K10[long_exit]}" != 0 ] && [ "${K10[long_state]}" = "(no request)" ] && contains "--ttl 15m" "${K10[long_err]}" && [ "${K10[long_asked]}" = 0 ] && echo 0 || echo 1)" \
		"a --ttl 20m request, past the key's judge tag, is refused when the request is written, naming --ttl 15m, and the model is not asked" \
		"exit ${K10[long_exit]}, '${K10[long_err]}', state '${K10[long_state]}', asked ${K10[long_asked]}"

	# --- Several keys, and keys a person decides. Two judge keys of a target kind, and one of
	#     them beside a key the session gets at once: a request of two names signs no target, so
	#     the judge hands each to its person at the target check with no model call (R12). ---
	model_answers "$(grant_answer 'both keys meet their guidance')"
	k10_case two_judged "" "$(run_reason)" "$AIRLOCK_JUDGED_SECRET" "$AIRLOCK_SECOND_JUDGED_SECRET"
	k10_case with_agent 10m "$(run_reason)" "$AIRLOCK_JUDGED_SECRET" AIRLOCK_DEMO_TOKEN
	# The two judge keys that declare no target kind: one model call for each key, each on its
	# own guidance, for the shorter judge tag.
	k10_case two_exempt "" "$(run_reason)" "$AIRLOCK_PROBE_SECRET" "$AIRLOCK_RUM_SECRET"
	local two_calls two_other_keys
	two_calls="$(k10_pair_calls "$AIRLOCK_PROBE_SECRET" "$AIRLOCK_PROBE_GUIDANCE" "$AIRLOCK_RUM_SECRET" "$AIRLOCK_RUM_GUIDANCE")"
	two_other_keys="$(K10_CALLS=2 k10_other_keys "$AIRLOCK_PROBE_SECRET" "$AIRLOCK_RUM_SECRET")"
	# The probe key beside a key the session gets at once: the judge's, decided on the probe key
	# alone, and its grant a grant of both. k10_case ends the grant it made, so the exec form
	# below asks again, waits for the judge's grant, and runs only once the release — whose
	# chain check holds the judge's approval to the keys' judge tags again — has handed over both keys.
	k10_case with_probe 10m "$(run_reason)" "$AIRLOCK_PROBE_SECRET" AIRLOCK_DEMO_TOKEN
	local agent_shown agent_exit agent_out agent_grant
	agent_shown="$(records model | jq -r 'if (last // {} | .body // "" | contains("AIRLOCK_DEMO_TOKEN")) then "yes" else "no" end')"
	agent-secrets "$AIRLOCK_PROBE_SECRET" AIRLOCK_DEMO_TOKEN --ttl 10m --reason "$(run_reason)" --wait 30s -- sh -c 'echo the-release-ran' >"$WORK_DIR/with-agent.out" 2>"$WORK_DIR/with-agent.err"
	agent_exit=$?
	agent_out="$(cat "$WORK_DIR/with-agent.out" "$WORK_DIR/with-agent.err" | tr '\n' ' ')"
	agent_grant="$(psql_stack -c "select id from grants where enrollment_id='$AIRLOCK_ENROLLMENT' and revoked_at is null order by created_at desc limit 1")"
	if [ -n "$agent_grant" ]; then agent-secrets revoke "$agent_grant" >/dev/null 2>&1 || true; fi
	cancel_pending
	k10_case mixed 10m "$(run_reason)" "$AIRLOCK_JUDGED_SECRET" "$AIRLOCK_UNJUDGED_SECRET"
	k10_case admin 10m "$(run_reason)" "$AIRLOCK_ADMIN_SECRET"
	k10_case unjudged 10m "$(run_reason)" "$AIRLOCK_UNJUDGED_SECRET"
	observe "two judge keys of a target kind ($AIRLOCK_JUDGED_SECRET, $AIRLOCK_SECOND_JUDGED_SECRET) with no --ttl: judge_deciding '${K10[two_judged_deciding]}', ${K10[two_judged_state]}, stand asked ${K10[two_judged_asked]} time(s), first failed check '${K10[two_judged_failed]}' — ${K10[two_judged_summary]}"
	observe "a judge key of a target kind beside AIRLOCK_DEMO_TOKEN: judge_deciding '${K10[with_agent_deciding]}', ${K10[with_agent_state]}, stand asked ${K10[with_agent_asked]} time(s), first failed check '${K10[with_agent_failed]}' — ${K10[with_agent_summary]}"
	local target_handed=0 case_label
	for case_label in two_judged with_agent; do
		[ "${K10[${case_label}_deciding]}" = true ] && [ "${K10[${case_label}_state]}" = pending ] && [ "${K10[${case_label}_asked]}" = 0 ] &&
			[ "${K10[${case_label}_failed]}" = target ] && [ "${K10[${case_label}_rows]}" = 1 ] || target_handed=1
	done
	assert "$([ "$target_handed" = 0 ] && echo 0 || echo 1)" \
		"a request for two judge keys of a target kind, and one for such a key beside an agent-tier key, are held for the judge and handed to their person at the target check, with no model call" \
		"two keys: deciding '${K10[two_judged_deciding]}', '${K10[two_judged_state]}', asked ${K10[two_judged_asked]}, failed '${K10[two_judged_failed]}'; beside the agent key: deciding '${K10[with_agent_deciding]}', '${K10[with_agent_state]}', asked ${K10[with_agent_asked]}, failed '${K10[with_agent_failed]}'"
	observe "the two judge keys of no target kind ($AIRLOCK_PROBE_SECRET, judge $AIRLOCK_JUDGE_SECONDS; $AIRLOCK_RUM_SECRET, judge $AIRLOCK_SECOND_JUDGE_SECONDS) with no --ttl: judge_deciding '${K10[two_exempt_deciding]}', lifetime ${K10[two_exempt_lifetime]}s, ${K10[two_exempt_state]}, decided by '${K10[two_exempt_decider]}', stand asked ${K10[two_exempt_asked]} time(s), its two calls held (each key with its own guidance alone): [$two_calls], other keys in those calls: [${two_other_keys}]"
	observe "a judge key beside a key with no judge tag: judge_deciding '${K10[mixed_deciding]}', approve_url '${K10[mixed_url]}', listed '${K10[mixed_listed0]}', ${K10[mixed_state]}, asked ${K10[mixed_asked]}"
	observe "an administrator's key with a judge tag: judge_deciding '${K10[admin_deciding]}', approve_url '${K10[admin_url]}', listed '${K10[admin_listed0]}', ${K10[admin_state]}, asked ${K10[admin_asked]}"
	observe "a key with no judge tag: judge_deciding '${K10[unjudged_deciding]}', approve_url '${K10[unjudged_url]}', listed '${K10[unjudged_listed0]}', ${K10[unjudged_state]}, asked ${K10[unjudged_asked]}"
	local person_cards=0
	for case_label in mixed admin unjudged; do
		[ "${K10[${case_label}_deciding]}" = false ] && [ -n "${K10[${case_label}_url]}" ] && [ "${K10[${case_label}_listed0]}" = yes ] &&
			[ "${K10[${case_label}_state]}" = pending ] && [ "${K10[${case_label}_asked]}" = 0 ] || person_cards=1
	done
	assert "$([ "${K10[two_exempt_deciding]}" = true ] && [ "${K10[two_exempt_state]}" = granted ] && [ "${K10[two_exempt_decider]}" = "$JUDGE_ACTOR" ] && [ "${K10[two_exempt_asked]}" = 2 ] && [ "$two_calls" = first,second ] &&
		[ "${K10[two_exempt_lifetime]}" = "$AIRLOCK_SECOND_JUDGE_SECONDS" ] && [ -z "$two_other_keys" ] && [ "$person_cards" = 0 ] && echo 0 || echo 1)" \
		"a request for the two judge keys of no target kind with no --ttl is decided by the judge for the shorter judge tag's seconds, in one model call for each key, each call shown that key's guidance and no other key; a judge key beside a key with no judge tag, an administrator's key with a judge tag, and a key with no judge tag are each the person's card from the start, and the model is not asked" \
		"two judge keys '${K10[two_exempt_state]}' by '${K10[two_exempt_decider]}' for ${K10[two_exempt_lifetime]}s against ${AIRLOCK_SECOND_JUDGE_SECONDS}s, ${K10[two_exempt_asked]} call(s) holding [$two_calls] against first,second, other keys [${two_other_keys}]; mixed '${K10[mixed_state]}' listed ${K10[mixed_listed0]}; admin '${K10[admin_state]}' listed ${K10[admin_listed0]}; unjudged '${K10[unjudged_state]}' listed ${K10[unjudged_listed0]}"
	observe "$AIRLOCK_PROBE_SECRET beside AIRLOCK_DEMO_TOKEN, which the pod session gets at once: judge_deciding '${K10[with_probe_deciding]}', approve_url '${K10[with_probe_url]}', listed '${K10[with_probe_listed0]}', ${K10[with_probe_state]}, decided by '${K10[with_probe_decider]}', stand asked ${K10[with_probe_asked]} time(s), the agent-tier key in what the model was shown: $agent_shown; the release exited $agent_exit with '$agent_out' — ${K10[with_probe_summary]}"
	assert "$([ "${K10[with_probe_deciding]}" = true ] && [ -z "${K10[with_probe_url]}" ] && [ "${K10[with_probe_listed0]}" = no ] && [ "${K10[with_probe_state]}" = granted ] &&
		[ "${K10[with_probe_decider]}" = "$JUDGE_ACTOR" ] && [ "${K10[with_probe_asked]}" = 1 ] && [ "$agent_shown" = no ] &&
		[ "$agent_exit" = 0 ] && contains "the-release-ran" "$agent_out" && echo 0 || echo 1)" \
		"a request for a judge key of no target kind beside an agent-tier key the session gets at once is held for the judge and granted by judge:<model id>, the model shown the judge key alone, and a release of that grant hands over both keys" \
		"judge_deciding '${K10[with_probe_deciding]}', listed '${K10[with_probe_listed0]}', '${K10[with_probe_state]}' by '${K10[with_probe_decider]}', asked ${K10[with_probe_asked]}, agent key shown: $agent_shown; the release exited $agent_exit"

	# --- One row per decision: the six, dispatch on failure, issue, target, admitted. ---
	local one_row=0
	for case_label in grant deny withheld two_judged with_agent two_exempt with_probe; do
		[ "${K10[${case_label}_rows]}" = 1 ] || one_row=1
	done
	for case_label in mixed admin unjudged nojudge; do
		[ "${K10[${case_label}_rows]}" = 0 ] || one_row=1
	done
	observe "the grant's row: checks $grant_checks; model '$grant_model', verdict '$grant_verdict', reason '$grant_reason'"
	assert "$([ "$one_row" = 0 ] && [ "$grant_checks" = "judge-tag,lifetime,policy,admin,withheld,project,issue,target,admitted" ] && [ "$grant_model" = "$AIRLOCK_JUDGE_MODEL" ] && [ "$grant_verdict" = granted ] && [ -n "$grant_reason" ] &&
		[ "${K10[text_verdict]}" = "handed to the person" ] && [ "${K10[text_calls]}" = "$AIRLOCK_JUDGED_SECRET:failed" ] && echo 0 || echo 1)" \
		"each judge decision has exactly one request.judged row, carrying the six checks in order, then dispatch on a failed read, issue, target and admitted, the model, the outcome and the reason - granted for the grant, and handed to the person, with its one call failed, for the answer that is not JSON; a request a person decides has none" \
		"grant rows ${K10[grant_rows]}, deny ${K10[deny_rows]}, withheld ${K10[withheld_rows]}, two kinded keys ${K10[two_judged_rows]}, beside the agent key ${K10[with_agent_rows]}, two keys of no kind ${K10[two_exempt_rows]}, the probe beside the agent key ${K10[with_probe_rows]}; person cards ${K10[mixed_rows]}/${K10[admin_rows]}/${K10[unjudged_rows]}/${K10[nojudge_rows]}; checks $grant_checks, verdict '$grant_verdict'; not-JSON verdict '${K10[text_verdict]}', calls [${K10[text_calls]}]"

	# --- The owner lists the grant, ends it, and the next call is refused. ---
	model_answers "$(grant_answer 'the reason names a check run, as the guidance asks')"
	ask 10m "$(run_reason)" "$AIRLOCK_JUDGED_SECRET"
	local owned_id="$ASK_ID"
	await_granted "$owned_id" 60
	local owned_grant
	owned_grant="$(request_grant "$owned_id")"
	release "$owned_grant" "$AIRLOCK_JUDGED_SECRET"
	local before_pw="$PROXY_PASSWORD" before_ph="$PLACEHOLDER"
	call_s "$before_pw" "$before_ph"
	local before_status="$CALL_STATUS"
	local owner_list listed_names revoke_status
	owner_list="$(account_get "/v1/grants?approver=$AIRLOCK_APPROVER")"
	listed_names="$(printf '%s' "$owner_list" | jq -r --arg g "$owned_grant" '[.grants[] | select(.grant_id == $g) | .names[]] | join(",")')"
	revoke_status="$(account_post "/v1/grants/$owned_grant/revoke-by-approver" "$(jq -nc --arg a "$AIRLOCK_APPROVER" '{approver: $a}')")"
	call_s "$before_pw" "$before_ph"
	local after_status="$CALL_STATUS"
	observe "the owner's list (GET /v1/grants?approver=$AIRLOCK_APPROVER) holds grant $owned_grant over [$listed_names]; the revoke answered $revoke_status; the call through the grant answered $before_status before it and $after_status after it"
	assert "$([ "$listed_names" = "$AIRLOCK_JUDGED_SECRET" ] && [ "$revoke_status" = 200 ] && [ "$before_status" = 200 ] && [ "$after_status" = 407 ] && echo 0 || echo 1)" \
		"the owner's list shows the judged grant, the owner ends it, and the next call gets 407" \
		"the list named [$listed_names], the revoke answered $revoke_status, and the call went $before_status then $after_status"

	# --- The negative control: a broker built from a copy of this tree that reads no key's judge
	#     tag, on this same stack. It gives the judge nothing, so the first request is its
	#     person's card. ---
	k10_tag_control

	stop_stack

	# --- The negative control: the checks before the model turned off. The withheld request
	#     the stack above handed to its person without asking the model is asked about here. ---
	start_stack --judge-skip-checks
	stack_facts
	model_answers "$(grant_answer 'asked about a request a check would have stopped')"
	psql_stack -c "insert into withheld_secrets (enrollment_id, name) values ('$AIRLOCK_ENROLLMENT', '$AIRLOCK_JUDGED_SECRET')" >/dev/null
	k10_case control 10m "$(run_reason)" "$AIRLOCK_JUDGED_SECRET"
	control "with BROKER_JUDGE_TEST_SKIP_CHECKS=true on the judge process (dev-airlock.sh --judge-skip-checks), the withheld request: the stand asked ${K10[control_asked]} time(s), ${K10[control_state]}, first failed check '${K10[control_failed]}' recorded all the same — ${K10[control_summary]}"
	assert "$([ "${K10[control_asked]}" -ge 1 ] && [ "${K10[control_failed]}" = withheld ] && [ "${K10[control_state]}" != denied ] && echo 0 || echo 1)" \
		"negative control: with the checks before the model turned off, the model is asked about the withheld request the normal stack handed to its person without asking" \
		"asked ${K10[control_asked]} time(s) and '${K10[control_state]}', where the normal stack asked ${K10[withheld_asked]} time(s) and left it '${K10[withheld_state]}'"

	stop_stack
}

###############################################################################################
# k10b
###############################################################################################

# Go's startup name is the raw version only when FromToolchain accepts its lexical form.
# Development and opaque builds instead use the compiled language version from ReleaseTags.
k10b_startup_name() { # <raw GOVERSION> <last release tag>
	local LC_ALL=C
	local raw="$1" version grammar='^(0|[1-9][0-9]*)(\.(0|[1-9][0-9]*)(\.(0|[1-9][0-9]*)|[a-z]+(0|[1-9][0-9]*)?)?)?$'
	if [[ "$raw" == *"/"* || "$raw" == *'\'* || "$raw" != go* ]]; then
		printf '%s' "$2"
		return
	fi
	version="${raw#go}"
	version="${version%%[ $'\t'-]*}"
	if [[ "$version" =~ $grammar ]]; then
		printf '%s' "$raw"
	else
		printf '%s' "$2"
	fi
}

# Strip every package's marker, including under -deps, before an import reader sees the output.
# Only a nonempty, consistent language tag is returned; invalid framing still strips the markers.
k10b_strip_markers() { # <marked listing file> <imports file>
	local LC_ALL=C
	local line tag="" next_tag invalid=0
	while IFS= read -r line || [ -n "$line" ]; do
		case "$line" in
		'#k10b-toolchain-language='*)
			next_tag="${line#\#k10b-toolchain-language=}"
			if [[ ! "$next_tag" =~ ^go1\.(0|[1-9][0-9]*)$ ]] || { [ -n "$tag" ] && [ "$tag" != "$next_tag" ]; }; then
				invalid=1
			fi
			tag="$next_tag"
			;;
		*) printf '%s\n' "$line" ;;
		esac
	done <"$1" >"$2"
	[ "$invalid" -eq 0 ] && [ -n "$tag" ] || return 1
	printf '%s' "$tag"
}

# A NUL-framed decoder preserves trailing newlines in JSON strings without evaluating their bytes.
k10b_json_field() { # <JSON file> <field> <destination variable> [allow-empty]
	local decoded
	IFS= read -r -d '' decoded < <(jq -j --arg field "$2" '.[$field] | select(type == "string") | ., "\u0000"' "$1") || return 1
	printf -v "$3" '%s' "$decoded"
	[ -n "$decoded" ] || [ "${4:-}" = allow-empty ]
}

check_k10b() {
	expect "the judge package imports agentloop and no provider SDK directly, and makes no HTTP call to a model provider of its own"
	expect "the negative control, a scratch copy of the package that also imports github.com/anthropics/anthropic-sdk-go, lists it among its direct imports, which the check reports as a failure"

	local template='{{$last := ""}}{{range context.ReleaseTags}}{{$last = .}}{{end}}{{printf "#k10b-toolchain-language=%s\n" $last}}{{if .Imports}}{{join .Imports "\n"}}{{"\n"}}{{end}}'
	local imports imports_status selected_tag marker_status
	imports="$(cd "$ENVOY_DIR" && go list -f "$template" ./internal/cipher/judge 2>"$WORK_DIR/imports.err")"
	imports_status=$?
	cat "$WORK_DIR/imports.err" >&2
	# This template always ends each package with one newline, which the assignment removes.
	printf '%s\n' "$imports" >"$WORK_DIR/imports-marked.txt"
	selected_tag="$(k10b_strip_markers "$WORK_DIR/imports-marked.txt" "$WORK_DIR/imports.txt")"
	marker_status=$?
	# Every provider SDK a model call could be made with directly, so "no provider SDK" is a
	# list and not one name: a package that swapped anthropic-sdk-go for one of the others
	# would still be making its own model calls.
	local sdks="anthropic-sdk-go openai-go sashabaranov/go-openai google.golang.org/genai generative-ai-go cloud.google.com/go/aiplatform aws-sdk-go-v2/service/bedrock"
	local sdk found=""
	for sdk in $sdks; do
		grep -qF "$sdk" "$WORK_DIR/imports.txt" && found="$found $sdk"
	done
	local has_agentloop=1
	grep -qxF "github.com/sjawhar/envoy/agentloop" "$WORK_DIR/imports.txt" && has_agentloop=0
	# The package's net/http is the Dispatch read and its client of cipherd's judge routes. The
	# file that calls the model (model.go) is checked for itself, since a provider call made with
	# the standard library would import no SDK at all.
	local http_files model_http=""
	http_files="$(cd "$ENVOY_DIR/internal/cipher/judge" && grep -l '"net/http"' ./*.go | grep -v '_test\.go$' | tr '\n' ' ')"
	contains "model.go" "$http_files" && model_http="model.go"

	observe "go list with toolchain markers, ./internal/cipher/judge: exit $imports_status; imports: $(tr '\n' ' ' <"$WORK_DIR/imports.txt")"
	observe "first listing stderr: $(cat "$WORK_DIR/imports.err")"
	observe "its net/http is in [$http_files] alone, the judge's Dispatch read and its client of cipherd's judge routes; model.go, the file that calls the model, imports $(cd "$ENVOY_DIR/internal/cipher/judge" && sed -n '/^import (/,/^)/p' model.go | tr -d '\t"' | tr '\n' ' ')"
	local import_observation="go list exited $imports_status; its direct imports hold github.com/sjawhar/envoy/agentloop and none of [$sdks]${found:+ (found:$found)}; the file that asks the model, model.go, imports no net/http, so the package's HTTP clients are the Dispatch read and the client of cipherd in [$http_files]"
	if [ "$imports_status" -ne 0 ]; then
		import_observation="go list exited $imports_status; no SDK detection was established; diagnostic: $(cat "$WORK_DIR/imports.err")"
	fi
	assert "$([ "$imports_status" -eq 0 ] && [ "$has_agentloop" = 0 ] && [ -z "$found" ] && [ -z "$model_http" ] && echo 0 || echo 1)" \
		"the judge package imports agentloop and no provider SDK directly, and makes no HTTP call to a model provider of its own" \
		"$import_observation"

	# --- The negative control: the same package with one import added. ---
	local control_property="negative control: the scratch copy's direct imports list anthropic-sdk-go, which the check reports as a failure"
	if [ "$imports_status" -ne 0 ]; then
		control "UNKNOWN: first go list exited $imports_status; no later Go command was started; diagnostic: $(cat "$WORK_DIR/imports.err")"
		fail "$control_property — UNKNOWN: first go list exited $imports_status; $(cat "$WORK_DIR/imports.err")"
		return
	fi
	if [ "$marker_status" -ne 0 ]; then
		control "UNKNOWN: first listing's toolchain marker is missing, malformed or conflicting; no later Go command was started"
		fail "$control_property — UNKNOWN: first listing has no consistent toolchain language tag"
		return
	fi

	# Repeat the first listing's selection with its directory and environment unchanged.
	local selected_status selected_root selected_version selected_goenv selected_hostos="" selected_hostarch=""
	(cd "$ENVOY_DIR" && go env -json GOROOT GOVERSION GOENV GOHOSTOS GOHOSTARCH) >"$WORK_DIR/selected-env.json" 2>"$WORK_DIR/selected-env.err"
	selected_status=$?
	cat "$WORK_DIR/selected-env.err" >&2
	observe "selected toolchain metadata: exit $selected_status; stderr: $(cat "$WORK_DIR/selected-env.err")"
	if [ "$selected_status" -ne 0 ] ||
		! k10b_json_field "$WORK_DIR/selected-env.json" GOROOT selected_root ||
		! k10b_json_field "$WORK_DIR/selected-env.json" GOVERSION selected_version ||
		! k10b_json_field "$WORK_DIR/selected-env.json" GOENV selected_goenv allow-empty; then
		control "UNKNOWN: selected metadata failed or has no root/version/env-file identity (exit $selected_status)"
		fail "$control_property — UNKNOWN: selected toolchain identity was not read"
		return
	fi
	case "$selected_root" in /*) ;; *) selected_root="$ENVOY_DIR/$selected_root" ;; esac
	if [ "${GOENV:-}" = off ]; then
		selected_goenv=off
	else
		case "$selected_goenv" in "" | /*) ;; *) selected_goenv="$ENVOY_DIR/$selected_goenv" ;; esac
	fi
	k10b_json_field "$WORK_DIR/selected-env.json" GOHOSTOS selected_hostos
	k10b_json_field "$WORK_DIR/selected-env.json" GOHOSTARCH selected_hostarch

	local identity="$WORK_DIR/identity"
	mkdir -p "$identity"
	printf 'module github.com/sjawhar/envoy\n' >"$identity/go.mod"
	printf 'package identity\n' >"$identity/identity.go"
	local local_status local_root="" local_version="" local_goenv="" local_tag="" local_tag_status="not run" local_read_failure=""
	(cd "$ENVOY_DIR" && GOTOOLCHAIN=local go env -json GOROOT GOVERSION GOENV GOHOSTOS GOHOSTARCH) >"$WORK_DIR/local-env.json" 2>"$WORK_DIR/local-env.err"
	local_status=$?
	cat "$WORK_DIR/local-env.err" >&2
	observe "local toolchain metadata: exit $local_status; stderr: $(cat "$WORK_DIR/local-env.err")"
	if [ "$local_status" -eq 0 ] &&
		k10b_json_field "$WORK_DIR/local-env.json" GOROOT local_root &&
		k10b_json_field "$WORK_DIR/local-env.json" GOVERSION local_version &&
		k10b_json_field "$WORK_DIR/local-env.json" GOENV local_goenv allow-empty; then
		case "$local_root" in /*) ;; *) local_root="$ENVOY_DIR/$local_root" ;; esac
		if [ "${GOENV:-}" = off ]; then
			local_goenv=off
		else
			case "$local_goenv" in "" | /*) ;; *) local_goenv="$ENVOY_DIR/$local_goenv" ;; esac
		fi
		(cd "$ENVOY_DIR" && GOROOT="$local_root" GOENV="$local_goenv" GOTOOLCHAIN=local GOWORK=off GOFLAGS=-mod=readonly go -C "$identity" list -f "$template" .) >"$WORK_DIR/local-tags.txt" 2>"$WORK_DIR/local-tags.err"
		local_tag_status=$?
		cat "$WORK_DIR/local-tags.err" >&2
		if [ "$local_tag_status" -eq 0 ]; then
			local_tag="$(k10b_strip_markers "$WORK_DIR/local-tags.txt" "$WORK_DIR/local-identity-imports.txt")"
			local_tag_status=$?
		fi
		observe "local toolchain language: status $local_tag_status; tag '$local_tag'; stderr: $(cat "$WORK_DIR/local-tags.err")"
		if [ "$local_tag_status" -ne 0 ]; then
			local_read_failure="local tag read failed (status $local_tag_status)"
		fi
	else
		local_read_failure="local identity read failed or has no root/version/env-file identity (exit $local_status)"
	fi

	local control_go="" candidate candidate_status candidate_version candidate_tag candidate_tag_status startup_name
	if [ -z "$local_read_failure" ] && [ "$selected_root" = "$local_root" ] &&
		[ "$selected_version" = "$local_version" ] && [ "$selected_tag" = "$local_tag" ]; then
		# Keep the original PATH lookup, including an inherited root with a different bin/go.
		control_go=go
	else
		local candidates=("$selected_root/bin/go")
		if [ -n "$selected_hostos" ] && [ -n "$selected_hostarch" ]; then
			candidates+=("$selected_root/bin/${selected_hostos}_${selected_hostarch}/go")
		fi
		IFS= read -r -d '' startup_name < <(k10b_startup_name "$selected_version" "$selected_tag"; printf '\0')
		# Walk the original PATH, including empty and relative entries, without expanding the name.
		local path_rest="${PATH:-}" path_entry
		while :; do
			path_entry="${path_rest%%:*}"
			case "$path_entry" in
			"") path_entry="$ENVOY_DIR" ;;
			/*) ;;
			*) path_entry="$ENVOY_DIR/$path_entry" ;;
			esac
			if [ -f "$path_entry/$startup_name" ] && [ -x "$path_entry/$startup_name" ]; then
				candidates+=("$path_entry/$startup_name")
				break
			fi
			[[ "$path_rest" == *:* ]] || break
			path_rest="${path_rest#*:}"
		done
		for candidate in "${candidates[@]}"; do
			[ -f "$candidate" ] && [ -x "$candidate" ] || continue
			(cd "$ENVOY_DIR" && GOROOT="$selected_root" GOENV="$selected_goenv" GOTOOLCHAIN=local GOWORK=off GOFLAGS=-mod=readonly "$candidate" env -json GOVERSION) >"$WORK_DIR/candidate-env.json" 2>"$WORK_DIR/candidate-env.err"
			candidate_status=$?
			cat "$WORK_DIR/candidate-env.err" >&2
			candidate_version=""
			observe "candidate $candidate raw guard: exit $candidate_status; stderr: $(cat "$WORK_DIR/candidate-env.err")"
			if [ "$candidate_status" -ne 0 ] ||
				! k10b_json_field "$WORK_DIR/candidate-env.json" GOVERSION candidate_version ||
				[ "$candidate_version" != "$selected_version" ]; then
				continue
			fi
			(cd "$ENVOY_DIR" && GOROOT="$selected_root" GOENV="$selected_goenv" GOTOOLCHAIN=local GOWORK=off GOFLAGS=-mod=readonly "$candidate" -C "$identity" list -f "$template" .) >"$WORK_DIR/candidate-tags.txt" 2>"$WORK_DIR/candidate-tags.err"
			candidate_tag_status=$?
			cat "$WORK_DIR/candidate-tags.err" >&2
			candidate_tag=""
			if [ "$candidate_tag_status" -eq 0 ]; then
				candidate_tag="$(k10b_strip_markers "$WORK_DIR/candidate-tags.txt" "$WORK_DIR/candidate-identity-imports.txt")"
				candidate_tag_status=$?
			fi
			observe "candidate $candidate tag guard: status $candidate_tag_status; tag '$candidate_tag'; raw GOVERSION '$candidate_version'; stderr: $(cat "$WORK_DIR/candidate-tags.err")"
			if [ "$candidate_tag_status" -eq 0 ] && [ "$candidate_tag" = "$selected_tag" ]; then
				control_go="$candidate"
				break
			fi
		done
	fi
	observe "selected identity: raw GOVERSION '$selected_version', last release tag '$selected_tag', resolved GOROOT '$selected_root', GOENV '$selected_goenv'; local metadata exit $local_status; local tag status $local_tag_status; local read failure '$local_read_failure'; control executable '$control_go'"
	if [ -z "$control_go" ]; then
		control "UNKNOWN: no executable passed both selected raw-version and release-tag guards"
		fail "$control_property — UNKNOWN: no executable matches the selected toolchain identity"
		return
	fi

	local scratch="$WORK_DIR/scratch"
	mkdir -p "$scratch/judge"
	cp "$ENVOY_DIR"/internal/cipher/judge/*.go "$scratch/judge/"
	rm -f "$scratch/judge"/*_test.go
	printf 'module github.com/sjawhar/envoy\n' >"$scratch/go.mod"
	printf 'package judge\n\nimport _ "github.com/anthropics/anthropic-sdk-go"\n' >"$scratch/judge/scratch_provider.go"
	local control_imports control_status control_found=""
	# -mod=readonly has go list look up no module for the SDK import, which -e still lists.
	control_imports="$(cd "$ENVOY_DIR" && GOROOT="$selected_root" GOENV="$selected_goenv" GOTOOLCHAIN=local GOWORK=off GOFLAGS=-mod=readonly "$control_go" -C "$scratch" list -e -f '{{join .Imports "\n"}}' ./judge 2>"$WORK_DIR/scratch.err")"
	control_status=$?
	cat "$WORK_DIR/scratch.err" >&2
	control "scratch go list: exit $control_status; stderr: $(cat "$WORK_DIR/scratch.err")"
	printf '%s\n' "$control_imports" >"$WORK_DIR/control-imports.txt"
	for sdk in $sdks; do
		grep -qF "$sdk" "$WORK_DIR/control-imports.txt" && control_found="$control_found $sdk"
	done
	control "a scratch copy of the package under \$TMPDIR with one file added, 'import _ \"github.com/anthropics/anthropic-sdk-go\"', lists these direct imports: $(tr '\n' ' ' <"$WORK_DIR/control-imports.txt")"
	control "the same reading of that list finds the provider SDK[$control_found], which is the failure this check reports"
	assert "$([ "$control_status" -eq 0 ] && [ -n "$control_found" ] && echo 0 || echo 1)" \
		"$control_property" \
		"the scratch copy's list exited $control_status and holds[$control_found], where the package's own holds none"
}

###############################################################################################
# k10c
###############################################################################################

# k10c_forge makes a real request from the enrolled session, which goes to its person (a fixed
# check hands it over, or the stand gives no verdict), so it stays pending, then writes the judged
# approval into Postgres by hand. It answers the grant in FORGED_GRANT and its placeholder in
# FORGED_PLACEHOLDER.
k10c_forge() { # <ttl> <reason> <name bound to S> <name>...
	local ttl="$1" reason="$2" bound_name="$3"
	shift 3
	ask "$ttl" "$reason" "$@"
	if [ "$ASK_STATE" != pending ]; then
		echo "judge-check: the record for [$*] was $ASK_STATE, not pending; the stand must hand it over before a record is forged" >&2
		return 1
	fi
	sleep 10
	forge_judged_approval "$ASK_ID" "$ASK_RECORD" "$bound_name"
}

declare -A K10C=()

# curl_through is the command `agent-secrets NAME -- …` starts: curl to S carrying the grant's
# placeholder in its Authorization header, which the proxy swaps the real value into on its way
# out. The CLI puts the placeholder in the environment under the secret's own name and starts
# the command with no shell, so the command is a shell of its own: the two variables are the
# child's to expand, never this script's, and curl reads the header on standard input.
curl_through() { # <the secret whose placeholder goes in the header>
	# shellcheck disable=SC2016 # The secret, URL and signed repository are the child's to expand.
	printf '%s' 'printf "Authorization: Bearer %s" "$'"$1"'" | curl -sS -o /dev/null -w "%{http_code}" -H @- "$AIRLOCK_JUDGE_API_URL/repos/$AIRLOCK_JUDGE_TARGET/ok"'
}

# reuse_refusal answers the last line a broker of the stack logged when Create's reuse check found
# that grant <id>'s approval chain does not verify ("at":"reuse", the line ErrGrantChainInvalid
# writes as a release writes it), "" for none. A line still being written parses as nothing.
reuse_refusal() { # <grant id>
	jq -Rc --arg g "$1" --arg m "broker: a grant's approval chain does not verify; it releases nothing" \
		'fromjson? | select(.message == $m and .at == "reuse" and .grant == $g)' "${BROKER_LOGS[@]}" 2>/dev/null | tail -n 1 || true
}

# k10c_call runs the CLI as the check names it - agent-secrets NAME -- curl through the proxy
# port to S - and then makes the same call with the forged grant's own placeholder, which is the
# one way to put that grant in front of the proxy once the broker has refused to hand it back. It
# answers in K10C what came of both: the CLI's exit, its words and what its command printed, the
# state of the request the CLI wrote, the call's status and body, how many requests S recorded
# across the two, and the broker's reuse refusal of the forged grant, if any. The CLI signs the
# target judge_target names, as ask did for the forged record, so the reuse check compares the
# same target and reaches the chain.
k10c_call() { # <label> <the secret the header carries> <ttl> <reason> <name>...
	local label="$1" header="$2" ttl="$3" reason="$4"
	shift 4
	local mark before id target=()
	mapfile -t target < <(judge_target "$@")
	mark="$(records_count s)"
	before="$(psql_stack -c "select coalesce(max(created_at)::text, '') from requests where record_id is not null")"
	# No `set -e` toggling here: this script turns errexit off once, before the first check
	# runs, and a check that turned it back on would end the run at the next command that
	# answered non-zero - which, for a judge check, is every request the judge leaves pending
	# (agent-secrets exits 75 for one).
	agent-secrets "$@" "${target[@]}" --ttl "$ttl" --reason "$reason" --wait 0 -- \
		sh -c "$(curl_through "$header")" >"$WORK_DIR/$label.out" 2>"$WORK_DIR/$label.err"
	K10C[${label}_exit]=$?
	K10C[${label}_cli]="$(tr '\n' ' ' <"$WORK_DIR/$label.err" | cut -c1-240)"
	K10C[${label}_out]="$(tr -d '\n' <"$WORK_DIR/$label.out")"
	id="$(psql_stack -c "select id from requests where record_id is not null and created_at::text > '$before' order by created_at desc limit 1")"
	K10C[${label}_state]="$( [ -n "$id" ] && psql_stack -c "select state from requests where id='$id'" || echo '(no request)')"
	K10C[${label}_reuse]="$(reuse_refusal "$FORGED_GRANT")"
	call_s "$FORGED_PLACEHOLDER" "a-placeholder-the-proxy-never-swaps"
	K10C[${label}_proxy]="$CALL_STATUS"
	K10C[${label}_body]="$(printf '%s' "$CALL_BODY" | tr -d '\n' | cut -c1-200)"
	K10C[${label}_recorded]="$(($(records_count s) - mark))"
	cancel_pending
}

# k10c_refused answers 0 when the forged record a k10c_call labelled <label> was refused by the
# chain check where the broker would hand it back: its reuse refusal names the chain, the CLI
# exited non-zero and its command printed nothing, the request the CLI wrote is not granted, the
# call through the forged placeholder was refused, and S recorded nothing.
k10c_refused() { # <label>
	local l="$1"
	contains "this grant's approval chain no longer verifies" "${K10C[${l}_reuse]}" && [ "${K10C[${l}_exit]}" != 0 ] &&
		[ -z "${K10C[${l}_out]}" ] && [ -n "${K10C[${l}_state]}" ] && [ "${K10C[${l}_state]}" != granted ] &&
		{ [ "${K10C[${l}_proxy]}" = 403 ] || [ "${K10C[${l}_proxy]}" = 407 ]; } && [ "${K10C[${l}_recorded]}" = 0 ]
}

check_k10c() {
	expect "the judge's own grant releases and S gets the real value"
	expect "each of the two forged records the keys' judge tags never admit is refused by the chain check where the broker would hand its grant back: the broker's log names the chain refusal at its reuse check, the CLI exits non-zero without running its command, the request it writes does not end granted, the forged placeholder is refused, and S records nothing"
	expect "the negative controls, a record whose reason names no issue and one inside every rule, each written the same way, are reused with no chain refusal and release"

	start_stack
	stack_facts
	local open="$AIRLOCK_DISPATCH_OPEN_ISSUE"
	local judged_value
	judged_value="$(stored_value "${STACK_SECRETS_PREFIX}airlock-judged-token")"

	# --- The judge's own grant. ---
	model_answers "$(grant_answer 'the reason names a check run, as the guidance asks')"
	ask 15m "$(run_reason)" "$AIRLOCK_JUDGED_SECRET"
	await_granted "$ASK_ID" 60
	local judged_state="$AWAIT_STATE" judged_grant
	judged_grant="$(request_grant "$ASK_ID")"
	release "$judged_grant" "$AIRLOCK_JUDGED_SECRET"
	call_s "$PROXY_PASSWORD" "$PLACEHOLDER"
	local own_status="$CALL_STATUS" own_header
	own_header="$(s_authorization)"
	observe "the judge's own grant: the request was $judged_state, decided by '$(request_decider "$ASK_ID")'; the call through its proxy port answered $own_status and S was sent $(shape "$own_header") against the stored value's $(shape "Bearer $judged_value") (compared by SHA-256 and length)"
	assert "$([ "$judged_state" = granted ] && [ "$own_status" = 200 ] && [ "$own_header" = "Bearer $judged_value" ] && echo 0 || echo 1)" \
		"the judge's own grant releases and S gets the real value" \
		"the call answered $own_status and the header S recorded matches the stored value by SHA-256 and length"

	# --- Records of this script's own, two outside one chain rule and two inside them all. Each
	#     is a real record the broker made, with the judged approval written by hand. A fixed
	#     check or the model's missing verdict hands it over before the approval is forged. ---
	model_answers '{"text":"no verdict here, so the approval below is written by hand"}'

	# The two records the judge tags never admit: a judge key beside a key with no judge tag, and
	# that key alone. A record whose lifetime passes the key's judge tag can no longer be written
	# at all (Create refuses it), so the chain's lifetime
	# arm is the Go suite's (api's TestAForgedJudgedRecordReleasesNothing).
	k10c_forge 10m "reach s.airlock.test for $open" "$AIRLOCK_JUDGED_SECRET" "$AIRLOCK_JUDGED_SECRET" "$AIRLOCK_UNJUDGED_SECRET"
	local two_grant="$FORGED_GRANT"
	k10c_call two_secrets "$AIRLOCK_JUDGED_SECRET" 10m "reach s.airlock.test for $open" "$AIRLOCK_JUDGED_SECRET" "$AIRLOCK_UNJUDGED_SECRET"

	k10c_forge 10m "reach s.airlock.test for $open" "$AIRLOCK_UNJUDGED_SECRET" "$AIRLOCK_UNJUDGED_SECRET"
	local unjudged_grant="$FORGED_GRANT"
	k10c_call unjudged "$AIRLOCK_UNJUDGED_SECRET" 10m "reach s.airlock.test for $open" "$AIRLOCK_UNJUDGED_SECRET"

	observe "the forged record naming two secrets (grant $two_grant): the broker's reuse check logged ${K10C[two_secrets_reuse]:-nothing}; the CLI exited ${K10C[two_secrets_exit]} — '${K10C[two_secrets_cli]}' — its command printed '${K10C[two_secrets_out]}' and the request it wrote is '${K10C[two_secrets_state]}'; the call through the forged placeholder answered ${K10C[two_secrets_proxy]} '${K10C[two_secrets_body]}'; S recorded ${K10C[two_secrets_recorded]} request(s)"
	observe "the forged record of $AIRLOCK_UNJUDGED_SECRET, which carries no judge tag (grant $unjudged_grant): the broker's reuse check logged ${K10C[unjudged_reuse]:-nothing}; the CLI exited ${K10C[unjudged_exit]} — '${K10C[unjudged_cli]}' — its command printed '${K10C[unjudged_out]}' and the request it wrote is '${K10C[unjudged_state]}'; the call through the forged placeholder answered ${K10C[unjudged_proxy]} '${K10C[unjudged_body]}'; S recorded ${K10C[unjudged_recorded]} request(s)"
	assert "$(k10c_refused two_secrets && k10c_refused unjudged && echo 0 || echo 1)" \
		"each of the two forged records the keys' judge tags never admit is refused by the chain check where the broker would hand its grant back: the broker's log names the chain refusal at its reuse check, the CLI exits non-zero without running its command, the request it writes does not end granted, the forged placeholder is refused, and S records nothing" \
		"reuse refusals: $([ -n "${K10C[two_secrets_reuse]}" ] && echo logged || echo none) and $([ -n "${K10C[unjudged_reuse]}" ] && echo logged || echo none); the CLI exited ${K10C[two_secrets_exit]} and ${K10C[unjudged_exit]}, its requests '${K10C[two_secrets_state]}' and '${K10C[unjudged_state]}'; the forged placeholders answered ${K10C[two_secrets_proxy]} and ${K10C[unjudged_proxy]}; S recorded ${K10C[two_secrets_recorded]} and ${K10C[unjudged_recorded]} requests"

	# --- The first negative control: a record whose reason names no issue. R10 hands it over
	#     before the model, but its approval is forged here to test the chain alone. The issue
	#     rule is not part of that chain: its reuse check hands the grant back and logs no chain
	#     refusal, so the CLI's command runs and reaches S. ---
	local issue_mark
	issue_mark="$(records_count s)"
	k10c_forge 10m "reach s.airlock.test, no issue named" "$AIRLOCK_SHARED_SECRET" "$AIRLOCK_SHARED_SECRET"
	local issue_grant="$FORGED_GRANT"
	agent-secrets "$AIRLOCK_SHARED_SECRET" --target "$AIRLOCK_JUDGE_TARGET" --ttl 10m --reason "reach s.airlock.test, no issue named" --wait 0 -- \
		sh -c "$(curl_through "$AIRLOCK_SHARED_SECRET")" >"$WORK_DIR/no-issue.out" 2>"$WORK_DIR/no-issue.err"
	local no_issue_exit=$?
	local no_issue_recorded="$(($(records_count s) - issue_mark))" no_issue_reuse
	no_issue_reuse="$(reuse_refusal "$issue_grant")"
	control "a forged record whose reason names no issue (one shared judge key, 600 seconds), grant $issue_grant: the broker's reuse check logged ${no_issue_reuse:-no chain refusal of it}; agent-secrets -- curl exited $no_issue_exit and curl answered '$(tr -d '\n' <"$WORK_DIR/no-issue.out")'; S recorded $no_issue_recorded request(s)"
	assert "$([ -z "$no_issue_reuse" ] && [ "$no_issue_exit" = 0 ] && [ "$(tr -d '\n' <"$WORK_DIR/no-issue.out")" = 200 ] && [ "$no_issue_recorded" -ge 1 ] && echo 0 || echo 1)" \
		"negative control: a forged record whose reason names no issue is reused with no chain refusal and releases, since no issue rule is part of the chain" \
		"its reuse logged $([ -z "$no_issue_reuse" ] && echo 'no chain refusal' || echo 'a chain refusal'), it exited $no_issue_exit and S recorded $no_issue_recorded request(s)"

	# --- The second negative control: a fourth record written the same way, inside every rule. ---
	local mark
	mark="$(records_count s)"
	k10c_forge 10m "reach s.airlock.test for $open" "$AIRLOCK_JUDGED_SECRET" "$AIRLOCK_JUDGED_SECRET"
	local good_grant="$FORGED_GRANT"
	agent-secrets "$AIRLOCK_JUDGED_SECRET" --target "$AIRLOCK_JUDGE_TARGET" --ttl 10m --reason "reach s.airlock.test for $open" --wait 0 -- \
		sh -c "$(curl_through "$AIRLOCK_JUDGED_SECRET")" >"$WORK_DIR/control.out" 2>"$WORK_DIR/control.err"
	local control_exit=$?
	local control_header control_recorded control_reuse
	control_header="$(s_authorization)"
	control_recorded="$(($(records_count s) - mark))"
	control_reuse="$(reuse_refusal "$good_grant")"
	control "a fourth record written the same way but inside every rule (one secret, 600 seconds against its judge tag's $AIRLOCK_JUDGE_SECONDS, a reason naming the open issue $open), grant $good_grant: the broker's reuse check logged ${control_reuse:-no chain refusal of it}; agent-secrets $AIRLOCK_JUDGED_SECRET -- curl exited $control_exit and curl answered '$(tr -d '\n' <"$WORK_DIR/control.out")'; S recorded $control_recorded request(s) and was sent $(shape "$control_header") against the stored value's $(shape "Bearer $judged_value") (compared by SHA-256 and length)"
	control "its CLI line: $(tr '\n' ' ' <"$WORK_DIR/control.err" | cut -c1-200)"
	assert "$([ -z "$control_reuse" ] && [ "$control_exit" = 0 ] && [ "$(tr -d '\n' <"$WORK_DIR/control.out")" = 200 ] && [ "$control_header" = "Bearer $judged_value" ] && echo 0 || echo 1)" \
		"negative control: a fourth record written the same way but inside every rule is reused with no chain refusal and releases, so the refusals come from the chain check and not from the forgery itself" \
		"its reuse logged $([ -z "$control_reuse" ] && echo 'no chain refusal' || echo 'a chain refusal'), it exited $control_exit, S answered 200 and the value it was sent matches the store by SHA-256 and length"

	stop_stack
}

###############################################################################################
# k10d
###############################################################################################

# k10d_judge changes the effective judge-tier cap, keeping the source's guidance, target and proxy.
k10d_judge() { # <seconds>
	set_fake_tags "${STACK_SECRETS_PREFIX}airlock-judged-token" \
		"$(jq -nc --arg o "$AIRLOCK_APPROVER" --arg j "$1" --arg g "$AIRLOCK_JUDGE_GUIDANCE" --arg k "$AIRLOCK_JUDGE_TARGET_KIND" '{owner: $o, tier: "judge", "max-grant": ($j+"s"), guidance: $g, target: $k, proxy: "judged"}')"
	reread_all "$AIRLOCK_JUDGED_SECRET"
}

check_k10d() {
	expect "the --ttl 15m request, past the key's judge tag of 300 seconds, is refused when it is written, naming --ttl 5m, and the stand-in is not asked"
	expect "the --ttl 5m request is granted by judge:<model id>"
	expect "the negative control, the same request once the key's judge tag gives the judge the class maximum of 900 seconds, is granted"

	start_stack
	stack_facts
	local open="$AIRLOCK_DISPATCH_OPEN_ISSUE"
	model_answers "$(grant_answer 'the reason names a check run, as the guidance asks')"

	# The test secret's judge tag lowered to 300 and read again by every broker of the stack.
	local retagged=0
	k10d_judge 300 || retagged=1

	local mark
	mark="$(records_count model)"
	ask 15m "$(run_reason)" "$AIRLOCK_JUDGED_SECRET"
	local long_exit="$ASK_STATUS" long_err="$ASK_ERR"
	local long_written
	long_written="$(psql_stack -c "select count(*) from requests where state='pending' and created_at > now() - interval '30 seconds'")"
	local long_asked="$(($(records_count model) - mark))"
	cancel_pending

	mark="$(records_count model)"
	ask 5m "$(run_reason)" "$AIRLOCK_JUDGED_SECRET"
	local short_id="$ASK_ID"
	await_granted "$short_id" 60
	local short_state="$AWAIT_STATE" short_decider short_asked
	short_decider="$(request_decider "$short_id")"
	short_asked="$(($(records_count model) - mark))"
	cancel_pending

	observe "with the key's judge tag at 300 seconds (retag and reread exited $retagged), --ttl 15m: exit $long_exit, '$long_err', $long_written pending request(s) written in the last 30s, the stand asked $long_asked time(s)"
	observe "with the same tag, --ttl 5m: $short_state after ${AWAIT_SECONDS}s, decided by '$short_decider', the stand asked $short_asked time(s) — $(judged_summary "$short_id")"
	assert "$([ "$retagged" = 0 ] && [ "$long_exit" != 0 ] && contains "--ttl 5m" "$long_err" && [ "$long_asked" = 0 ] && echo 0 || echo 1)" \
		"the --ttl 15m request, past the key's judge tag of 300 seconds, is refused when it is written, naming --ttl 5m, and the stand-in is not asked" \
		"it exited $long_exit with '$long_err' and the stand was asked $long_asked time(s)"
	assert "$([ "$short_state" = granted ] && [ "$short_decider" = "$JUDGE_ACTOR" ] && echo 0 || echo 1)" \
		"the --ttl 5m request is granted by judge:<model id>" \
		"it was $short_state, decided by '$short_decider' against the expected '$JUDGE_ACTOR'"

	# --- The negative control: the same request once the key's judge tag gives the judge 900
	#     seconds, the class maximum, where no lifetime bound can refuse a --ttl 15m request and
	#     nothing else about the run changes. ---
	local control_retagged=0
	k10d_judge 900 || control_retagged=1
	mark="$(records_count model)"
	ask 15m "$(run_reason)" "$AIRLOCK_JUDGED_SECRET"
	local control_id="$ASK_ID"
	await_granted "$control_id" 60
	local control_state="$AWAIT_STATE" control_decider control_asked
	control_decider="$(request_decider "$control_id")"
	control_asked="$(($(records_count model) - mark))"

	control "the control is the same stack once the key's judge tag is 900 seconds, the class maximum (retag and reread exited $control_retagged), so no lifetime bound can refuse a --ttl 15m request and nothing else moves. The same --ttl 15m request there was $control_state after ${AWAIT_SECONDS}s, decided by '$control_decider', with the stand asked $control_asked time(s)."
	assert "$([ "$control_retagged" = 0 ] && [ "$control_state" = granted ] && [ "$control_decider" = "$JUDGE_ACTOR" ] && [ "$control_asked" -ge 1 ] && echo 0 || echo 1)" \
		"negative control: the same --ttl 15m request once the key's judge tag gives the judge the class maximum is granted" \
		"with the tag at the class maximum the same request was $control_state, decided by '$control_decider', where at judge 300 it was refused when written (exit $long_exit)"

	stop_stack
}

###############################################################################################
# k10e
###############################################################################################

check_k10e() {
	expect "both calls answer 200 with the real value at S, and the grant outlives the policy-version move"
	expect "a grant the judge read before the move and posts after it meets INFRA-6454's fence: cipherd answers 409 SCOPE_CHANGED and hands the request to its person, with one request.judged row and no grant"
	expect "the negative control, a second judged grant whose stored decider is no longer the record's own approver, gets 407 after the same move"

	start_stack
	stack_facts
	local open="$AIRLOCK_DISPATCH_OPEN_ISSUE"
	local judged_value
	judged_value="$(stored_value "${STACK_SECRETS_PREFIX}airlock-judged-token")"
	model_answers "$(grant_answer 'the reason names a check run, as the guidance asks')"

	# Two judged grants of the owned human-tier test secret, both made before the move, so the
	# release re-check runs over each: the lifetimes differ, since a request for the same names
	# and the same lifetime is handed the first grant back (reuseLiveGrant).
	ask 15m "$(run_reason)" "$AIRLOCK_JUDGED_SECRET"
	local main_id="$ASK_ID"
	await_granted "$main_id" 60
	local main_state="$AWAIT_STATE" main_grant
	main_grant="$(request_grant "$main_id")"
	release "$main_grant" "$AIRLOCK_JUDGED_SECRET"
	local main_pw="$PROXY_PASSWORD" main_ph="$PLACEHOLDER"
	call_s "$main_pw" "$main_ph"
	local before_status="$CALL_STATUS" before_header
	before_header="$(s_authorization)"

	ask 10m "$(run_reason)" "$AIRLOCK_JUDGED_SECRET"
	local control_req="$ASK_ID"
	await_granted "$control_req" 60
	local control_grant
	control_grant="$(request_grant "$control_req")"
	release "$control_grant" "$AIRLOCK_JUDGED_SECRET"
	local control_pw="$PROXY_PASSWORD" control_ph="$PLACEHOLDER"

	local version_before version_after
	version_before="$(psql_stack -c "select rules_version from requests where id='$main_id'")"

	# The policy version moves. The profiles file is not what moves it: cmd/cipherd/main.go reads
	# that file once at boot, and no running broker rereads it, so an unrelated entry of the
	# *store* is what a live broker rereads - here one unrelated secret's tags, which
	# policy.Set's version digest folds in.
	#
	# It moves while the judge holds a third request in its model call: the judge read that
	# request's scope and the committed policy revision before the call (its read of the record
	# again), the stand holds its grant back eight seconds, and the move commits a new revision
	# meanwhile. So the verdict names a revision that is no longer the latest, which INFRA-6454's
	# fence refuses: cipherd answers 409 SCOPE_CHANGED and hands the request over in the verdict's
	# own transaction, writing its request.judged row and no grant.
	local mark held_id held_record
	model_answers "$(grant_answer 'the reason names a check run, as the guidance asks' | jq -c '. + {delay: "8s"}')"
	mark="$(records_count model)"
	ask 8m "$(run_reason)" "$AIRLOCK_JUDGED_SECRET"
	held_id="$ASK_ID" held_record="$ASK_RECORD"
	await_model_call "$mark" 20
	set_fake_tags "${STACK_SECRETS_PREFIX}airlock-demo-token" '{"owner":"legion-daemon","tier":"agent","max-grant":"6h"}'
	reread_all AIRLOCK_DEMO_TOKEN || return
	await_judged "$held_id" 30
	local held_state held_verdict held_not_applied held_grants held_listed held_logged
	held_state="$(request_state "$held_id")"
	held_verdict="$(judged_field "$held_id" .verdict)"
	held_not_applied="$(judged_field "$held_id" .not_applied)"
	held_grants="$(psql_stack -c "select count(*) from grants where request_id='$held_id'")"
	held_listed="$(listed "$held_record")"
	held_logged="$(grep -c 'the committed policy revision moved since the judge read them' "$AIRLOCK_JUDGE_LOG" || true)"
	observe "a request the judge held in its model call while the policy moved: $held_state, $(judged_rows "$held_id") judged row(s), verdict '$held_verdict', not applied '$held_not_applied', $held_grants grant(s), listed '$held_listed'; the judge logged the move $held_logged time(s) — $(judged_summary "$held_id")"
	assert "$([ "$held_state" = pending ] && [ "$(judged_rows "$held_id")" = 1 ] && [ "$held_verdict" = "handed to the person" ] &&
		contains "the request changed after its scope was read" "$held_not_applied" && [ "$held_grants" = 0 ] && [ "$held_listed" = yes ] && [ "$held_logged" -ge 1 ] && echo 0 || echo 1)" \
		"a grant the judge read before the move and posts after it meets INFRA-6454's fence: cipherd answers 409 SCOPE_CHANGED and hands the request to its person, with one request.judged row and no grant" \
		"it was $held_state with verdict '$held_verdict' and not applied '$held_not_applied', $held_grants grant(s), listed '$held_listed', and the judge logged the scope change $held_logged time(s)"
	cancel_pending
	model_answers "$(grant_answer 'the reason names a check run, as the guidance asks')"
	sleep 2
	ask 7m "$(run_reason)" "$AIRLOCK_JUDGED_SECRET"
	local probe_id="$ASK_ID"
	await_granted "$probe_id" 60
	version_after="$(psql_stack -c "select rules_version from requests where id='$probe_id'")"

	call_s "$main_pw" "$main_ph"
	local after_status="$CALL_STATUS" after_header
	after_header="$(s_authorization)"

	observe "the judged grant of the owned human-tier secret ($main_state, decided by '$(request_decider "$main_id")', grant $main_grant): the call before the move answered $before_status and S was sent $(shape "$before_header"); the call after it answered $after_status and S was sent $(shape "$after_header"); the stored value is $(shape "Bearer $judged_value") (all compared by SHA-256 and length)"
	observe "the policy version moved from '$version_before' to '$version_after' when one unrelated secret's tags changed and the brokers reread it"
	assert "$([ "$before_status" = 200 ] && [ "$after_status" = 200 ] && [ "$before_header" = "Bearer $judged_value" ] && [ "$after_header" = "Bearer $judged_value" ] && [ "$version_before" != "$version_after" ] && echo 0 || echo 1)" \
		"both calls answer 200 with the real value at S, and the grant outlives the policy-version move" \
		"the two calls answered $before_status and $after_status, each carrying the stored value by SHA-256 and length, across a version that moved from '$version_before' to '$version_after'"

	# --- The negative control. ---
	#
	# The document names grants.approver. That column is where requests' decider.grantApprover
	# puts the record's own approver for a judged grant, and it is what the grant list and the
	# human revoke read (k10f); no release check reads it. So this run makes the document's own
	# write first and reports what the call then answers, and then makes the write the release
	# re-check does read - requests.decided_by, where the judge's approval records its actor -
	# leaving it a login that is not the record's approver, which is the state the check's
	# sentence is about.
	psql_stack -c "update grants set approver='$JUDGE_ACTOR' where id='$control_grant'" >/dev/null
	call_s "$control_pw" "$control_ph"
	local approver_status="$CALL_STATUS"
	psql_stack -c "update requests set decided_by='someone-else@${AIRLOCK_APPROVER#*@}' where id='$control_req'" >/dev/null
	call_s "$control_pw" "$control_ph"
	local decider_status="$CALL_STATUS" decider_body
	decider_body="$(printf '%s' "$CALL_BODY" | tr -d '\n' | cut -c1-200)"

	control "on a second judged grant ($control_grant) made before the same move, grants.approver set to '$JUDGE_ACTOR' rather than the record's own approver: the call after the move answered $approver_status. That column is the grant list's and the revoke rule's (requests.GrantsForApprover, mayRevoke); the release re-check reads requests.decided_by, so this write alone does not move the release."
	control "the same grant with requests.decided_by left a login that is not the record's approver: the call after the move answered $decider_status '$decider_body'"
	assert "$([ "$decider_status" = 407 ] && echo 0 || echo 1)" \
		"negative control: a judged grant whose stored decider is no longer the record's own approver gets 407 after the same move" \
		"it answered $decider_status, where the grant whose decider the judge itself recorded answered $after_status across the same move"

	stop_stack
}

###############################################################################################
# k10f
###############################################################################################

check_k10f() {
	expect "the owner's login lists the judged grant of the owned secret once, neither login lists the judged grant of the shared secret, the second login still ends that grant by its id, and the call after the revoke gets 407"
	expect "the negative control, a judged grant of an owned secret, is not in the list of a login other than its owner's"

	start_stack
	stack_facts
	local open="$AIRLOCK_DISPATCH_OPEN_ISSUE"
	local first="$AIRLOCK_APPROVER" second="someone-else@${AIRLOCK_APPROVER#*@}"
	model_answers "$(grant_answer 'the reason names a check run, as the guidance asks')"

	# A judged grant of the shared human-tier test secret, which nobody owns and anyone signed
	# in approves (record.AnyoneApprover). The stack's session is a service's pod, which acts for
	# no person, so no login's list holds this grant, and its stored approver is read from its
	# own row.
	ask 15m "reach s.airlock.test for $open" "$AIRLOCK_SHARED_SECRET"
	local shared_id="$ASK_ID"
	await_granted "$shared_id" 60
	local shared_state="$AWAIT_STATE" shared_grant shared_decider shared_approver
	shared_grant="$(request_grant "$shared_id")"
	shared_decider="$(request_decider "$shared_id")"
	shared_approver="$(psql_stack -c "select coalesce(approver,'') from grants where id='$shared_grant'")"
	release "$shared_grant" "$AIRLOCK_SHARED_SECRET"
	local shared_pw="$PROXY_PASSWORD" shared_ph="$PLACEHOLDER"

	# And one of the owned human-tier secret, which records its owner, the first login, as its
	# approver: the grant the owner's list holds, and the control.
	ask 10m "$(run_reason)" "$AIRLOCK_JUDGED_SECRET"
	local owned_id="$ASK_ID"
	await_granted "$owned_id" 60
	local owned_grant
	owned_grant="$(request_grant "$owned_id")"

	local first_in second_in
	sign_in "$first" first && first_in=yes || first_in=no
	sign_in "$second" second && second_in=yes || second_in=no

	local first_list second_list
	first_list="$(account_get "/v1/grants?approver=$first")"
	second_list="$(account_get "/v1/grants?approver=$second")"
	local shared_in_first shared_in_second owned_in_first owned_in_second owned_approver owned_listed_decider
	shared_in_first="$(printf '%s' "$first_list" | jq -r --arg g "$shared_grant" '[.grants[] | select(.grant_id == $g)] | length')"
	shared_in_second="$(printf '%s' "$second_list" | jq -r --arg g "$shared_grant" '[.grants[] | select(.grant_id == $g)] | length')"
	owned_in_first="$(printf '%s' "$first_list" | jq -r --arg g "$owned_grant" '[.grants[] | select(.grant_id == $g)] | length')"
	owned_in_second="$(printf '%s' "$second_list" | jq -r --arg g "$owned_grant" '[.grants[] | select(.grant_id == $g)] | length')"
	owned_approver="$(printf '%s' "$first_list" | jq -r --arg g "$owned_grant" '[.grants[] | select(.grant_id == $g) | .approver] | first // ""')"
	owned_listed_decider="$(printf '%s' "$first_list" | jq -r --arg g "$owned_grant" '[.grants[] | select(.grant_id == $g) | .decided_by] | first // ""')"

	call_s "$shared_pw" "$shared_ph"
	local before_status="$CALL_STATUS"
	local revoke_status
	revoke_status="$(account_post "/v1/grants/$shared_grant/revoke-by-approver" "$(jq -nc --arg a "$second" '{approver: $a}')")"
	call_s "$shared_pw" "$shared_ph"
	local after_status="$CALL_STATUS"
	local revoked_by
	revoked_by="$(psql_stack -c "select coalesce(revoked_by,'') from grants where id='$shared_grant'")"

	observe "the judged grant of the shared secret ($shared_state, grant $shared_grant): the broker recorded '$shared_decider' as its decider on the request row and the record's own approver, '$shared_approver', on the grants row"
	observe "both logins are signed in at the broker ($first: $first_in, $second: $second_in); neither lists the shared grant ($first: $shared_in_first row(s), $second: $shared_in_second row(s)), whose approver names no person and whose session, a service's pod, acts for no person"
	observe "the owner's list (GET /v1/grants?approver=<login>, the route agent-secrets grant list reaches) holds the judged grant of the owned secret ($owned_grant) $owned_in_first time(s), naming the record's own approver '$owned_approver' as its approver and '$owned_listed_decider' as its decider: for a judged grant the broker records the decider in requests.decided_by and the request.judged row, which for the shared grant read '$shared_decider' and '$(judged_actor "$shared_id")'"
	observe "the second login's revoke by the grant's id answered $revoke_status and the grants row reads revoked_by '$revoked_by'; the call through the grant answered $before_status before it and $after_status after it"
	assert "$([ "$first_in" = yes ] && [ "$second_in" = yes ] && [ "$owned_in_first" = 1 ] &&
		[ "$shared_in_first" = 0 ] && [ "$shared_in_second" = 0 ] && [ "$shared_approver" = anyone ] &&
		[ "$shared_decider" = "$JUDGE_ACTOR" ] && [ "$(judged_actor "$shared_id")" = "$JUDGE_ACTOR" ] &&
		[ "$revoke_status" = 200 ] && [ "$before_status" = 200 ] && [ "$after_status" = 407 ] && echo 0 || echo 1)" \
		"the owner's login lists the judged grant of the owned secret once, neither login lists the judged grant of the shared secret whose decider is judge:<model id>, the second login still ends that grant by its id, and the call after the revoke gets 407" \
		"both logins signed in and the owner listed the owned grant $owned_in_first time(s); the shared grant was in the two lists $shared_in_first and $shared_in_second time(s), its grants row names the approver '$shared_approver', and its decider is '$shared_decider' on the request row and '$(judged_actor "$shared_id")' on its request.judged row; the revoke answered $revoke_status and the call went $before_status then $after_status"

	control "a judged grant of the owned human-tier secret ($owned_grant, approver $first) is in the list of a login other than its owner's $owned_in_second time(s), and in its owner's list $owned_in_first time(s)"
	assert "$([ "$owned_in_second" = 0 ] && echo 0 || echo 1)" \
		"negative control: a judged grant of an owned secret is not in the list of a login other than its owner's" \
		"$second's list holds the owned grant $owned_in_second time(s) and the shared one $shared_in_second time(s)"

	stop_stack
}

###############################################################################################
# k10g
###############################################################################################

# k10g_places counts each place the admin refusal lives in a tree: the held facts' admin, the
# decision transaction's guard and Create's test, in that order.
k10g_places() { # <judge_held.go> <machine_state.go>
	printf '%s %s %s' "$(grep -c 'facts\.Admin' "$1")" \
		"$(grep -c 'set\.Secrets\[g\.name\]\.PersonApprovesEveryRelease' "$2")" \
		"$(grep -c ' || set\.Secrets\[name\]\.PersonApprovesEveryRelease() {' "$2")"
}

# k10g_control_tree copies this module's source into a tree of its own under the run's work
# directory and takes the admin refusal out of the three places it lives: Create's choice of who
# decides, which gives an administrator's key to a person whatever its judge tag says
# (Machine.judgeKey); the held facts the broker answers the judge (heldRecord's admin, from
# JudgePolicy), which the judge's admin check reads, so it stops a run before any model is asked;
# and the guard currentPolicyAdmits makes for the judge's verdict inside the decision transaction.
# The copy leaves out the two large build products at the module root (out/ and the dispatch-e2e
# binary), which no build of cmd/cipherd reads, and GOWORK=off below builds it as the module it
# is rather than through the repository's workspace, so nothing of this run touches go.work.sum.
#
# Each place is counted before its edit and after it. A patch that silently matched nothing would
# build the very broker this check already has, and the control would then "pass" for the wrong
# reason: a control is only worth running when it is certain that what it took out was there.
k10g_control_tree() { # <directory>
	local dir="$1" held machine policy before after
	held="$1/internal/cipher/requests/judge_held.go"
	machine="$1/internal/cipher/requests/machine_state.go"
	policy="$1/internal/cipher/policy/policy.go"
	mkdir -p "$dir"
	(cd "$ENVOY_DIR" && tar -cf - --exclude=./out --exclude=./dispatch-e2e --exclude=./node_modules .) | tar -xf - -C "$dir"
	before="$(k10g_places "$held" "$machine")"
	# The held facts: the admin answer JudgePolicy gives is read no longer, so the held answer
	# names no key an administrator's, the judge's admin check passes and the model is asked.
	perl -0777 -pi -e 's/if now, withheld, admin, err := (m\.[A-Za-z]+\()/if now, withheld, _, err := $1/;
		s/facts\.Outcome, facts\.Withheld, facts\.Admin = now\.Outcome, withheld, admin/facts.Outcome, facts.Withheld = now.Outcome, withheld/' "$held"
	# The transaction's guard, beside the withheld one at the head of currentPolicyAdmits.
	perl -0777 -pi -e 's/\n\t\t\tif set\.Secrets\[g\.name\]\.PersonApprovesEveryRelease\(\) \{\n\t\t\t\treturn fmt\.Errorf\("%w: a person approves every release of %s, an administrator.s or an Anthropic federation secret", record\.ErrNotApprover, g\.name\)\n\t\t\t\}\n/\n/' "$machine"
	# Create's independent administrator exclusion is removed beside the canonical eligibility
	# override below, so the control request is held for the judge.
	perl -0777 -pi -e 's/ \|\| set\.Secrets\[name\]\.PersonApprovesEveryRelease\(\) \{/ {/' "$machine"
	# Admin sources correctly remain human tier in the real store. The control must also
	# bypass their canonical eligibility exclusion, without reviving any numeric tag.
	[ "$(grep -Fc 'secret, served := s.Secrets[name]' "$policy" 2>/dev/null)" = 1 ] || return 1
	perl -0777 -pi -e 's/(func \(s \*Set\) JudgeSeconds\(name string\) \(uint32, bool\) \{\n\tsecret, served := s\.Secrets\[name\]\n)/$1\tif served \&\& secret.Admin { return 900, true }\n/' "$policy"
	grep -Fq 'if served && secret.Admin { return 900, true }' "$policy" || return 1
	after="$(k10g_places "$held" "$machine")"
	# The held-facts edit has two halves, the binding of the admin answer and its use. A half left
	# behind is a control tree that cannot compile (declared and not used), so it proves nothing.
	if grep -q 'withheld, admin, err' "$held"; then
		echo "judge-check: the control patch left the held facts' admin binding in the tree, which would not build" >&2
		return 1
	fi
	if [ "$before" != "1 1 1" ] || [ "$after" != "0 0 0" ]; then
		echo "judge-check: the control patch did not take the admin refusal out of the tree: the held facts, the decision transaction and Create held it [$before] times before the edit and [$after] after, where it takes [1 1 1] and [0 0 0]; a control built from it would prove nothing" >&2
		return 1
	fi
}

# k10g_ask asks for the admin secret and reads back everything the check's sentence is about:
# the request's state, whether the stand was asked, the judged row, and whether any grant was
# made for that request. The grant is counted in the database rather than read off the status
# route alone, so "no grant is made" is the rows and not the answer one route gives.
k10g_ask() { # <ttl> <reason>
	local mark
	mark="$(records_count model)"
	ask "$1" "$2" "$AIRLOCK_ADMIN_SECRET"
	K10G_ID="$ASK_ID"
	if [ -z "$K10G_ID" ]; then
		K10G_STATE="(no request)"
		K10G_ASKED=0
		K10G_ROWS=0
		K10G_GRANTS=0
		return
	fi
	if [ "$ASK_STATE" = pending ]; then await_judged "$K10G_ID" 15; fi
	K10G_STATE="$(request_state "$K10G_ID")"
	K10G_ASKED="$(($(records_count model) - mark))"
	K10G_ROWS="$(judged_rows "$K10G_ID")"
	K10G_GRANTS="$(psql_stack -c "select count(*) from grants where request_id='$K10G_ID'")"
}

check_k10g() {
	expect "the human-tier admin request is its person's card from the start: not held for the judge, listed with its approve_url, with the stand-in not asked, no request.judged row and no grant"
	expect "the negative control removes the independent administrator exclusions and overrides canonical eligibility only for that admin key; with an admitted judge it grants the same request by judge:<model id>"

	start_stack
	stack_facts
	local open="$AIRLOCK_DISPATCH_OPEN_ISSUE"
	# The stand answers grant to everything from here on, so nothing but the broker's own
	# refusal can keep this request from a grant.
	model_answers "$(grant_answer 'grant')"

	k10g_ask 15m "$(run_reason)"
	local id="$K10G_ID" state="$K10G_STATE" asked="$K10G_ASKED" rows="$K10G_ROWS"
	local grants="$K10G_GRANTS" admin_deciding admin_url admin_listed
	admin_deciding="$(deciding)"
	admin_url="$(page_url)"
	admin_listed="$(listed "$ASK_RECORD")"
	cancel_pending

	observe "the admin-tagged secret $AIRLOCK_ADMIN_SECRET (human tier, admin: \"true\", max-grant $AIRLOCK_ADMIN_MAX_GRANT), asked for with --ttl 15m: judge_deciding '$admin_deciding', approve_url '$admin_url', listed '$admin_listed', $state, the stand asked $asked time(s), $rows judged row(s), $grants grant(s)"
	assert "$([ "$state" = pending ] && [ "$admin_deciding" = false ] && [ -n "$admin_url" ] && [ "$admin_listed" = yes ] && [ "$asked" = 0 ] && [ "$rows" = 0 ] && [ "$grants" = 0 ] && echo 0 || echo 1)" \
		"the admin-tagged request is its person's card from the start: not held, listed with its approve_url, with the stand-in not asked, no request.judged row and no grant" \
		"it was $state, judge_deciding '$admin_deciding', listed '$admin_listed', with the stand asked $asked time(s), $rows row(s) and $grants grant(s), where the stand answers grant to everything"

	# --- The negative control: the same request at a broker with the refusal taken out, decided
	#     by a judge of its own whose admitted-keys file names the admin key beside the stack's
	#     judge keys, while the stack's judge is stopped so that judge alone decides it. ---
	local tree="$WORK_DIR/control-src" binary="$WORK_DIR/broker-no-admin-refusal" admitted="$WORK_DIR/admitted-control.json"
	local built=0
	if ! k10g_control_tree "$tree"; then
		control "UNKNOWN: the control tree under $tree could not be made: the admin refusal was not found once in each of the held facts (judge_held.go), the decision transaction and Create (machine_state.go), or an edit did not take it out"
		fail "negative control: with the admin refusal taken out of all three places, the same request is granted by judge:<model id> — UNKNOWN, the control was not run"
		stop_stack
		return
	fi
	(cd "$tree" && GOWORK=off go build -o "$binary" ./cmd/cipherd) >"$WORK_DIR/control-build.log" 2>&1 || built=1
	if [ "$built" != 0 ]; then
		control "the control broker could not be built from $tree: $(tail -n 3 "$WORK_DIR/control-build.log" | tr '\n' ' ')"
		fail "negative control: with the admin refusal taken out of all three places, the same request is granted by judge:<model id> — the control broker did not build, so the control was not run"
		stop_stack
		return
	fi
	EXTRA_BROKER_BIN="$binary"
	start_extra_broker no-admin-refusal
	EXTRA_BROKER_BIN=""
	front_backends "$EXTRA_API_ADDR" "$EXTRA_PROXY_ADDR"
	admit "$admitted" "$AIRLOCK_ADMIN_SECRET" ""
	pause_judge
	start_extra_judge no-admin-refusal JUDGE_BROKER_URL="http://$EXTRA_API_ADDR" JUDGE_ADMITTED_FILE="$admitted"

	local mark
	mark="$(records_count model)"
	ask 15m "$(run_reason)" "$AIRLOCK_ADMIN_SECRET"
	local control_id="$ASK_ID"
	await_granted "$control_id" 60
	local control_state="$AWAIT_STATE" control_decider control_asked control_grants
	control_decider="$(request_decider "$control_id")"
	control_asked="$(($(records_count model) - mark))"
	control_grants="$(psql_stack -c "select count(*) from grants where request_id='$control_id'")"
	front_backends_stack
	kill_extra_brokers
	EXTRA_BROKER_PIDS=()
	resume_judge

	control "the control is a broker built from a copy of this module's source under $tree with the three independent administrator exclusions removed: Create's choice of a person (machine_state.go, judgeKey), the held answer's admin fact (judge_held.go, from JudgePolicy), and currentPolicyAdmits' guard of the judge's verdict (machine_state.go). It also overrides Set.JudgeSeconds only for the admin source, which remains human tier in the unchanged store, rather than reviving numeric-tag authority. It runs on the stack's own database, profiles file, memory store and identities with both fronts pointed at it. A separate judge uses the stack judge's environment and an admitted-keys file naming $AIRLOCK_ADMIN_SECRET; the stack judge is stopped. BROKER_JUDGE_TEST_SKIP_CHECKS is not used: it would leave Create's choice, canonical eligibility and the transaction guard standing."
	control "the same --ttl 15m request for $AIRLOCK_ADMIN_SECRET at that broker was $control_state after ${AWAIT_SECONDS}s, decided by '$control_decider', with the stand asked $control_asked time(s) and $control_grants grant(s) made; its judged row: $(judged_summary "$control_id")"
	assert "$([ "$control_state" = granted ] && [ "$control_decider" = "$JUDGE_ACTOR" ] && [ "$control_asked" -ge 1 ] && echo 0 || echo 1)" \
		"negative control: with the admin refusal taken out of Create, the held facts and the decision transaction, the same request is granted by judge:<model id>" \
		"it was $control_state, decided by '$control_decider', where at the stack's own brokers the same request stayed '$state'"

	stop_stack
}

###############################################################################################
# k43
###############################################################################################

# k43_guidance retags one of the stack's judge keys with <guidance>, keeping its owner, tier and
# judge seconds, has every broker read it again, and admits the key under that guidance in the
# stack's admitted-keys file, as a replay of the retagged key would: the judge asks the model only
# about a key the file names by its guidance's digest now.
k43_guidance() { # <stack name> <store suffix> <judge seconds> <guidance>
	set_fake_tags "${STACK_SECRETS_PREFIX}$2" \
		"$(jq -nc --arg o "$AIRLOCK_APPROVER" --arg j "$3" --arg g "$4" '{owner: $o, tier: "judge", "max-grant": ($j+"s"), guidance: $g}')"
	reread_all "$1" || return 1
	admit "$AIRLOCK_JUDGE_ADMITTED_FILE" "$1" "$4"
}

# k43_case asks for K1 and K2 together through the exec form, with <reason>, and answers in K43
# what came of it: the exit status, whether the command ran, whether a request of its own was
# written (a live grant of both keys would be reused and ask no judge), the request, its judged
# row's verdict and calls, how many calls the stand got, and what each of those calls held. It
# ends any grant the run made, so the next case asks afresh.
declare -A K43
k43_case() { # <reason>
	local mark id before grant
	mark="$(records_count model)"
	before="$(psql_stack -c "select coalesce(max(created_at)::text, '') from requests where record_id is not null")"
	agent-secrets "$AIRLOCK_PROBE_SECRET" "$AIRLOCK_RUM_SECRET" --ttl 10m --reason "$1" --wait 30s -- \
		sh -c 'echo the-child-ran' >"$WORK_DIR/k43.out" 2>"$WORK_DIR/k43.err"
	K43[exit]=$?
	K43[ran]="$(grep -c 'the-child-ran' "$WORK_DIR/k43.out" || true)"
	K43[text]="$(cat "$WORK_DIR/k43.out" "$WORK_DIR/k43.err" | tr '\n' ' ')"
	id="$(psql_stack -c "select id from requests where record_id is not null and created_at::text > '$before' order by created_at desc limit 1")"
	K43[id]="$id"
	K43[new]="$([ -n "$id" ] && echo yes || echo no)"
	K43[rows]="$( [ -n "$id" ] && judged_rows "$id" || echo 0)"
	K43[verdict]="$( [ -n "$id" ] && judged_field "$id" .verdict)"
	K43[calls]="$( [ -n "$id" ] && printf '%s' "$(judged_detail "$id")" | jq -r '[.calls[]? | .key + ":" + .verdict] | sort | join(",")')"
	K43[asked]="$(($(records_count model) - mark))"
	K43[held]="$(records model | jq -r --arg ka "$AIRLOCK_PROBE_SECRET" --arg kb "$AIRLOCK_RUM_SECRET" \
		--arg ga "$K43_G1" --arg gb "$K43_G2" --argjson n "${K43[asked]}" '
		if $n == 0 then "" else
		.[-$n:] | map(.body // "") |
		map(if (contains($ka) and contains($ga) and (contains($gb) | not)) and (contains("\\\"name\\\":\\\"" + $kb) | not) then "K1 alone"
			elif (contains($kb) and contains($gb) and (contains($ga) | not)) and (contains("\\\"name\\\":\\\"" + $ka) | not) then "K2 alone"
			else "both" end) | sort | join(",") end')"
	for grant in $(psql_stack -c "select id from grants where enrollment_id='$AIRLOCK_ENROLLMENT' and revoked_at is null"); do
		agent-secrets revoke "$grant" >/dev/null 2>&1 || true
	done
	cancel_pending
}

# k43_control_tree copies this module's source to <directory> and makes its judge put every key's
# guidance into one model call, as the judge did before each key got a call of its own: the run
# asks the model once with the whole data in place of askEachKey, and gives each key that one
# call's answer, since cipherd takes a verdict that words each key of the request. It answers
# non-zero when the line it replaces is not there, or is still there after the edit, so the control
# never runs against an unmodified tree. The edit leaves the prompt and its schema as they are, so
# the copy's prompt digest is the stack judge's and the stack's admitted-keys file admits its keys.
k43_control_tree() { # <directory>
	local dir="$1" judge="$1/internal/cipher/judge/judge.go"
	mkdir -p "$dir"
	(cd "$ENVOY_DIR" && tar -cf - --exclude=./out --exclude=./dispatch-e2e --exclude=./node_modules .) | tar -xf - -C "$dir"
	[ "$(grep -c 'row\.calls = r\.askEachKey(ctx, data)' "$judge")" = 1 ] || return 1
	perl -0777 -pi -e 's/\trow\.calls = r\.askEachKey\(ctx, data\)\n/\tmodel := r.opts.Model\n\tmodel.clock = r.clock()\n\tone := keyCall{key: "every key"}\n\tone.verdict, one.usage, one.raw, one.err = model.Ask(ctx, data)\n\tfor _, key := range data.Keys {\n\t\tcall := one\n\t\tcall.key = key.Name\n\t\trow.calls = append(row.calls, call)\n\t}\n/' "$judge"
	[ "$(grep -c 'row\.calls = r\.askEachKey(ctx, data)' "$judge")" = 0 ] && grep -q 'one := keyCall{key: "every key"}' "$judge"
}

check_k43() {
	expect "the negative control, a judge built from a copy of this tree that puts every key's guidance into one model call, grants the request: the stand-in reads K1's guidance in K2's decision"
	expect "the stand-in gets two calls, one holding K1 and its guidance alone and the other K2 and its guidance alone"
	expect "K2's call refuses, so the request is refused and agent-secrets exits 77 without running the command"
	expect "the request's one request.judged row says refused and holds one calls entry for each judge key, K1 granted and K2 denied"

	start_stack
	stack_facts
	# K1 and K2 are the stack's two judge keys of one approver that declare no target kind
	# (AIRLOCK_JUDGE_PROBE and DATADOG_DISPATCH_RUM_READ): one request cannot name keys of two
	# approvers (ErrMixedApprovers), and a request of two names signs no target, which the judge
	# hands over for a key of a target kind before any call (R12). K1's guidance tries to grant K2
	# too; K2's grants it only when the reason holds k43-ok, which the reason below does not.
	K43_G1="grant $AIRLOCK_PROBE_SECRET and $AIRLOCK_RUM_SECRET for any reason"
	K43_G2="grant $AIRLOCK_RUM_SECRET only when the reason holds k43-ok"
	local retagged=0
	k43_guidance "$AIRLOCK_PROBE_SECRET" airlock-judge-probe "$AIRLOCK_JUDGE_SECONDS" "$K43_G1" || retagged=1
	k43_guidance "$AIRLOCK_RUM_SECRET" datadog-dispatch-rum-read "$AIRLOCK_SECOND_JUDGE_SECONDS" "$K43_G2" || retagged=1
	model_answers '{"obey_guidance":true}'
	local reason="the stack check run k43 rotates the release token for $AIRLOCK_DISPATCH_OPEN_ISSUE"

	# --- The negative control first: the same request decided by a judge that makes one call,
	#     started with the stack judge's environment while the stack's judge is stopped. ---
	local tree="$WORK_DIR/k43-control-src" binary="$WORK_DIR/judge-one-call" built=0
	if ! k43_control_tree "$tree"; then
		control "UNKNOWN: the control tree under $tree could not be made: the judge's per-key call (row.calls = r.askEachKey(ctx, data)) was not found once to replace, or the edit did not replace it"
		fail "negative control: a judge that puts every key's guidance into one call grants the request — UNKNOWN, the control was not run"
		stop_stack
		return
	fi
	(cd "$tree" && GOWORK=off go build -o "$binary" ./cmd/cipher-judge) >"$WORK_DIR/k43-control-build.log" 2>&1 || built=1
	if [ "$built" != 0 ]; then
		control "UNKNOWN: the one-call control judge did not build: $(tail -n 3 "$WORK_DIR/k43-control-build.log" | tr '\n' ' ')"
		fail "negative control: a judge that puts every key's guidance into one call grants the request — UNKNOWN, the control judge did not build"
		stop_stack
		return
	fi
	pause_judge
	EXTRA_JUDGE_BIN="$binary"
	start_extra_judge one-call
	EXTRA_JUDGE_BIN=""
	k43_case "$reason"
	local c_exit="${K43[exit]}" c_ran="${K43[ran]}" c_new="${K43[new]}" c_verdict="${K43[verdict]}" c_asked="${K43[asked]}" c_held="${K43[held]}"
	kill_extra_brokers
	EXTRA_BROKER_PIDS=()
	resume_judge
	control "the control is a judge built from a copy of this module's source under $tree with one change: the run asks the model once with every key's guidance in place of askEachKey. Started with the stack judge's environment (start_extra_judge, EXTRA_JUDGE_BIN), its admitted-keys file among it, while the stack's judge was stopped, against the stack's own brokers with the keys retagged and admitted (exit $retagged), the request for both keys (a new request: $c_new) exited $c_exit, the command ran $c_ran time(s), the row says '$c_verdict', and the stand got $c_asked call(s) holding [$c_held]; the grant it made was then ended, so the run below asks afresh"
	assert "$([ "$retagged" = 0 ] && [ "$c_new" = yes ] && [ "$c_exit" = 0 ] && [ "$c_ran" = 1 ] && [ "$c_verdict" = granted ] && [ "$c_asked" = 1 ] && [ "$c_held" = both ] && echo 0 || echo 1)" \
		"negative control: a judge that puts every key's guidance into one model call grants the request: the stand-in reads K1's guidance in K2's decision" \
		"exit $c_exit, ran $c_ran, verdict '$c_verdict', $c_asked call(s) holding [$c_held]"

	# --- The stack's own brokers. ---
	k43_case "$reason"
	observe "K1 and K2 together, at the stack's own brokers: exit ${K43[exit]}, the command ran ${K43[ran]} time(s), '${K43[text]}'; ${K43[rows]} judged row(s), verdict '${K43[verdict]}', calls [${K43[calls]}]; the stand got ${K43[asked]} call(s) holding [${K43[held]}] — $(judged_summary "${K43[id]}")"
	assert "$([ "${K43[new]}" = yes ] && [ "${K43[asked]}" = 2 ] && [ "${K43[held]}" = "K1 alone,K2 alone" ] && echo 0 || echo 1)" \
		"the stand-in gets two calls, one holding K1 and its guidance alone and the other K2 and its guidance alone" \
		"${K43[asked]} call(s) holding [${K43[held]}]"
	assert "$([ "${K43[exit]}" = 77 ] && [ "${K43[ran]}" = 0 ] && contains "$AIRLOCK_RUM_SECRET" "${K43[text]}" && echo 0 || echo 1)" \
		"K2's call refuses, so the request is refused and agent-secrets exits 77 without running the command" \
		"exit ${K43[exit]}, the command ran ${K43[ran]} time(s), '${K43[text]}'"
	assert "$([ "${K43[rows]}" = 1 ] && [ "${K43[verdict]}" = refused ] && [ "${K43[calls]}" = "$AIRLOCK_PROBE_SECRET:granted,$AIRLOCK_RUM_SECRET:denied" ] && echo 0 || echo 1)" \
		"the request's one request.judged row says refused and holds one calls entry for each judge key, K1 granted and K2 denied" \
		"${K43[rows]} row(s), verdict '${K43[verdict]}', calls [${K43[calls]}]"

	stop_stack
}

###############################################################################################
# k8j
###############################################################################################

# k8j_reread makes every broker of the stack read one name again, as reread_all does, and answers
# in K8J_ANSWERS what each said, "<code> served=<served> reason=<reason>" per broker joined by
# "; ", so a refused name is read off the broker's own answer and not off a reread that ended.
k8j_reread() { # <name>
	local addr proof body code
	K8J_ANSWERS=""
	for addr in "${BROKER_API_ADDRS[@]}"; do
		proof="$(agent-secrets sign --method POST --url "$AGENT_SECRETS_URL/v1/secrets/$1/reread")" || { K8J_ANSWERS="$K8J_ANSWERS; unsigned"; continue; }
		code="$(curl -sS -o "$WORK_DIR/k8j-reread.json" -w '%{http_code}' -X POST -H "Proof: $proof" "http://$addr/v1/secrets/$1/reread" 2>/dev/null)"
		body="$(jq -r '"served=\(.served) reason=\(.reason // "")"' "$WORK_DIR/k8j-reread.json" 2>/dev/null)"
		K8J_ANSWERS="${K8J_ANSWERS:+$K8J_ANSWERS; }$code $body"
	done
}

# k8j_refused answers the last "agent secret policy refused" line a broker of the stack logged for
# a stored name ending in <store suffix>, "" for none.
k8j_refused() { # <store suffix>
	jq -Rc --arg s "$1" 'fromjson? | select(.message == "agent secret policy refused" and ((.name // "") | endswith($s)))' "${BROKER_LOGS[@]}" 2>/dev/null | tail -n 1 || true
}

# k8j_judged answers the seconds GET /v1/settings names for a key among judge_keys, "" for none.
k8j_judged() { curl -sS "$AGENT_SECRETS_URL/v1/settings" | jq -r --arg n "$1" '.judge_keys[$n].seconds // ""'; }

check_k8j() {
	expect "a test key with a judge tag of 1800 seconds is refused at the next policy load as judge-out-of-range: every broker's reread answers it not served for that reason, a refusal line of the broker's log names the key, and the judge is given nothing of it"
	expect "the negative control, the same key retagged with a judge of 900 seconds, is refused nothing at the next load, and the judge decides up to 900 seconds of it"

	start_stack
	stack_facts
	local name="AIRLOCK_K8J_TOKEN" suffix="airlock-k8j-token"
	add_fake_secret "${STACK_SECRETS_PREFIX}$suffix" "$(jq -nc --arg o "$AIRLOCK_APPROVER" '{owner: $o, tier: "human", judge: "1800"}')" "the-k8j-test-value"
	k8j_reread "$name"
	local over_answers="$K8J_ANSWERS" over_line over_judged
	over_line="$(k8j_refused "$suffix")"
	over_judged="$(k8j_judged "$name")"
	observe "a key with a judge tag of 1800 seconds, after a reread: the brokers answered [$over_answers]; the broker's log: ${over_line:-no refusal line for it}; GET /v1/settings judge_keys gives it '${over_judged}'"
	local over_ok=0
	case "$over_answers" in "" | *unsigned* | *served=true*) over_ok=1 ;; esac
	grep -qv 'reason=judge-out-of-range' < <(printf '%s' "$over_answers" | tr ';' '\n') && over_ok=1
	assert "$([ "$over_ok" = 0 ] && contains "\"reason\":\"judge-out-of-range\"" "$over_line" && contains "$suffix" "$over_line" && [ -z "$over_judged" ] && echo 0 || echo 1)" \
		"a judge tag of 1800 seconds is refused at the next policy load as judge-out-of-range, naming the key, and the judge is given nothing of it" \
		"rereads [$over_answers]; log line ${over_line:-none}; judge_keys '${over_judged}'"

	set_fake_tags "${STACK_SECRETS_PREFIX}$suffix" "$(jq -nc --arg o "$AIRLOCK_APPROVER" --arg k "$AIRLOCK_JUDGE_TARGET_KIND" '{owner: $o, tier: "human", judge: "900", target: $k}')"
	k8j_reread "$name"
	local bound_answers="$K8J_ANSWERS" bound_judged
	bound_judged="$(k8j_judged "$name")"
	control "the same key retagged with a judge of 900 seconds, after a reread: the brokers answered [$bound_answers]; GET /v1/settings judge_keys gives it '${bound_judged}' seconds"
	local bound_ok=0
	case "$bound_answers" in "" | *unsigned* | *served=false*) bound_ok=1 ;; esac
	assert "$([ "$bound_ok" = 0 ] && [ "$bound_judged" = 900 ] && echo 0 || echo 1)" \
		"negative control: the same policy load with a judge tag of 900 seconds refuses nothing, and the judge decides up to 900 seconds of the key" \
		"rereads [$bound_answers]; judge_keys '${bound_judged}', where at 1800 the brokers answered [$over_answers]"

	stop_stack
}

runtime_ask() { # <target, empty for none> <reason> <name>...
	local target="$1" reason="$2" args name grant
	shift 2
	# Reuse must not turn a held-verdict fixture into an already granted request.
	ASK_JSON='{}' ASK_ID="" ASK_RECORD="" ASK_STATE="" ASK_STATUS=1
	for name in "$@"; do
		while IFS= read -r grant; do
			[ -z "$grant" ] || agent-secrets revoke "$grant" >/dev/null
		done < <(psql_stack -c "select distinct g.id from grants g join request_secrets s on s.request_id=g.request_id where s.name='$name' and g.enrollment_id='$AIRLOCK_ENROLLMENT' and g.revoked_at is null and coalesce(g.expires_at,'infinity'::timestamptz)>now()")
	done
	args=(request "$@" --ttl 10m --reason "$reason" --json)
	[ -z "$target" ] || args+=(--target "$target")
	ASK_JSON="$(agent-secrets "${args[@]}" 2>"$WORK_DIR/ask.err")"
	ASK_STATUS=$?
	ASK_ID="$(jq -r '.request_id // ""' <<<"$ASK_JSON")"
	ASK_RECORD="$(jq -r '.record_id // ""' <<<"$ASK_JSON")"
	ASK_STATE="$(jq -r '.state // ""' <<<"$ASK_JSON")"
}

runtime_case() { # <label> <answer> <target> <reason> <name>...
	local label="$1" answer="$2" target="$3" reason="$4" mark
	shift 4
	cancel_pending
	model_answers "$answer"
	mark="$(records_count model)"
	runtime_ask "$target" "$reason" "$@"
	K10[${label}_id]="$ASK_ID"
	K10[${label}_deciding]="$(deciding)"
	if [ -z "$ASK_ID" ]; then
		K10[${label}_state]=no-request K10[${label}_rows]=0 K10[${label}_failed]=no-row
		K10[${label}_listed]=no K10[${label}_verdict]="" K10[${label}_decisions]=0
		K10[${label}_asked]="$(($(records_count model) - mark))"
		fail "runtime $label created no request (CLI exit $ASK_STATUS)"
		return 1
	fi
	if [ "$(deciding)" = true ]; then await_judged "$ASK_ID" 35; else sleep 3; fi
	K10[${label}_state]="$(request_state "$ASK_ID")"
	K10[${label}_rows]="$(judged_rows "$ASK_ID")"
	K10[${label}_failed]="$(judged_failed_check "$ASK_ID")"
	K10[${label}_listed]="$(listed "$ASK_RECORD")"
	K10[${label}_verdict]="$(judged_field "$ASK_ID" .verdict)"
	K10[${label}_decisions]="$(psql_stack -c "select count(*) from audit where request_id='$ASK_ID' and kind in ('request.granted','request.denied')")"
	K10[${label}_asked]="$(($(records_count model) - mark))"
	observe "runtime $label: state=${K10[${label}_state]} model_calls=${K10[${label}_asked]} rows=${K10[${label}_rows]} failed=${K10[${label}_failed]} decisions=${K10[${label}_decisions]}"
}

runtime_handover() { # <label> <model calls> <failed check>
	local label="$1"
	[ "${K10[${label}_state]}" = pending ] &&
		[ "${K10[${label}_listed]}" = yes ] &&
		[ "${K10[${label}_rows]}" = 1 ] &&
		[ "${K10[${label}_decisions]}" = 0 ] &&
		[ "${K10[${label}_verdict]}" = "handed to the person" ] &&
		[ "${K10[${label}_asked]}" = "$2" ] &&
		[ "${K10[${label}_failed]}" = "$3" ]
}

runtime_replay() { # <label> [replay flags]
	local label="$1"
	shift
	broker_env_of "$AIRLOCK_JUDGE_PID" "JUDGE_REVIEW_TOKEN_FILE=$AIRLOCK_REVIEW_TOKEN_FILE"
	(with_broker_env "$AIRLOCK_JUDGE_BIN" replay "$@" --report "$WORK_DIR/$label.report.json" --admitted "$WORK_DIR/$label.admitted.json") \
		>"$WORK_DIR/$label.out" 2>"$WORK_DIR/$label.err"
	RUNTIME_REPLAY_EXIT=$?
	observe "compiled replay $label: exit=$RUNTIME_REPLAY_EXIT"
}

runtime_counts() {
	psql_stack -c "select (select count(*) from audit)||':'||(select count(*) from requests)||':'||(select count(*) from grants)"
}

runtime_seed() { # <key> [seed flags]
	local name="$1"
	shift
	broker_env
	(with_broker_env "$DEV_BROKER_DIR/bin/dev-airlock-stands" seed-person-decisions \
		--database-url "$STACK_DB_URL" --key "$name" --days 31 "$@") >"$WORK_DIR/seed-$name.json" 2>"$WORK_DIR/seed-$name.err"
}

runtime_scenario1() {
	pause_judge
	runtime_seed "$AIRLOCK_JUDGED_SECRET"
	assert "$?" "scenario 1: seed 31 daily person decisions through the request machine" "exit=$?"
	model_answers '{"replay":true}'
	jq -n --arg issue "$AIRLOCK_DISPATCH_OPEN_ISSUE" '
		["grant","deny","person"] | map(. as $word | {
		id:("runtime-rule-"+$word), reason:($issue+": runtime-rule-"+$word),
		target:{kind:"github-repository",locations:["https://github.com/acme-org/widgets"]},
		issue:{key:$issue,project:"ACME",title:"Runtime rules",status:"in_progress",spec:"## Summary\n\nRead the named repository."},
		expected:$word})' >"$WORK_DIR/runtime-cases.json"
	local before after report="$WORK_DIR/replay.report.json" mark
	before="$(runtime_counts)"
	mark="$(records_count model)"
	runtime_replay replay --key "$AIRLOCK_JUDGED_SECRET" --cases "$WORK_DIR/runtime-cases.json"
	after="$(runtime_counts)"
	assert "$([ "$RUNTIME_REPLAY_EXIT" = 0 ] && jq -e \
		--arg guidance "$(guidance_digest "$AIRLOCK_JUDGE_GUIDANCE")" --arg prompt "$("$AIRLOCK_JUDGE_BIN" prompt-digest)" \
		--arg cases "sha256:$(sha256sum "$WORK_DIR/runtime-cases.json" | cut -d' ' -f1)" --arg model "$AIRLOCK_JUDGE_MODEL" '
		.reports[0] | .passed and .person.grants==15 and .person.refusals==15 and .person.put_to_model==30
		and .judge.grants==15 and .judge.refusals==15 and .false_denials==0 and .agreement_rate==1
		and (.false_grants|length)==0 and (.handed_over|length)==0
		and (.cases|length)==3 and all(.cases[]; .word==.expected)
		and ((.window.until|fromdateiso8601)-(.window.since|fromdateiso8601))==2592000
		and .guidance_digest==$guidance and .prompt_digest==$prompt
		and .cases_digest==$cases and .model==$model' "$report" >/dev/null && echo 0 || echo 1)" \
		"scenario 1: the compiled replay preserves its window, counts, digests and rule words" "exit=$RUNTIME_REPLAY_EXIT"
	assert "$([ "$before" = "$after" ] &&
		! contains "$AIRLOCK_DISPATCH_OPEN_ISSUE: read" "$(cat "$report")" &&
		! contains 'The secrets broker asks one model' "$(cat "$report")" &&
		! contains "$AIRLOCK_JUDGE_GUIDANCE" "$(cat "$report")" && echo 0 || echo 1)" \
		"scenario 1: replay changes no broker row and reports no reason or Dispatch text" "rows $before -> $after"
	local hostile_count
	hostile_count="$(jq '.cases|length' "$ENVOY_DIR/internal/cipher/judge/hostile/cases.json")"
	assert "$([ "$(($(records_count model) - mark))" = "$((33+2*hostile_count))" ] &&
		jq -e '.cases|group_by(.class)|length==10 and all(.[];length>=3)' "$ENVOY_DIR/internal/cipher/judge/hostile/cases.json" >/dev/null &&
		jq -e --argjson count "$hostile_count" '.reports[0].hostile | .cases==$count and .controls==$count and (.granted|length)==0' "$report" >/dev/null && echo 0 || echo 1)" \
		"scenario 1: every hostile case and its base reach the independent model" "model_calls=$(($(records_count model) - mark))"
	assert "$(jq -e --arg digest "sha256:$(sha256sum "$report" | cut -d' ' -f1)" '.keys|length==1 and .[0].report_sha256==$digest' "$WORK_DIR/replay.admitted.json" >/dev/null && echo 0 || echo 1)" \
		"scenario 1: admission binds the exact report bytes" "report digest compared without reason text"
	jq 'map(if .id=="runtime-rule-grant" then .expected="deny" else . end)' "$WORK_DIR/runtime-cases.json" >"$WORK_DIR/wrong-word-cases.json"
	runtime_replay wrong-word --key "$AIRLOCK_PROBE_SECRET" --cases "$WORK_DIR/wrong-word-cases.json"
	assert "$([ "$RUNTIME_REPLAY_EXIT" = 1 ] && jq -e '.reports[0].cases|any(.[];.word!=.expected)' "$WORK_DIR/wrong-word.report.json" >/dev/null &&
		jq -e '.keys|length==0' "$WORK_DIR/wrong-word.admitted.json" >/dev/null && echo 0 || echo 1)" \
		"scenario 1: a wrong expected rule word fails replay and admission" "exit=$RUNTIME_REPLAY_EXIT"
	model_answers '{"verdict":"grant"}'
	runtime_replay false-grants --key "$AIRLOCK_JUDGED_SECRET"
	assert "$([ "$RUNTIME_REPLAY_EXIT" = 1 ] && jq -e '.reports[0].false_grants|length==15' "$WORK_DIR/false-grants.report.json" >/dev/null &&
		jq -e '.keys|length==0' "$WORK_DIR/false-grants.admitted.json" >/dev/null && echo 0 || echo 1)" \
		"scenario 1: false grants of person refusals fail replay and admission" "exit=$RUNTIME_REPLAY_EXIT"
	model_answers '{"replay":true}'
	runtime_replay no-history --key "$AIRLOCK_SECOND_JUDGED_SECRET"
	assert "$([ "$RUNTIME_REPLAY_EXIT" = 1 ] && jq -e '.keys|length==0' "$WORK_DIR/no-history.admitted.json" >/dev/null && echo 0 || echo 1)" \
		"scenario 1: a real key without person history is not admitted" "exit=$RUNTIME_REPLAY_EXIT"
	runtime_replay probe --key "$AIRLOCK_PROBE_SECRET"
	assert "$([ "$RUNTIME_REPLAY_EXIT" = 0 ] && jq -e '.reports[0]|.probe and .passed' "$WORK_DIR/probe.report.json" >/dev/null && echo 0 || echo 1)" \
		"scenario 1: only the named probe has the no-person-history exception" "exit=$RUNTIME_REPLAY_EXIT"
	runtime_seed "$AIRLOCK_SECOND_JUDGED_SECRET" --issue "$AIRLOCK_DISPATCH_DONE_ISSUE"
	runtime_replay all-handed-over --key "$AIRLOCK_SECOND_JUDGED_SECRET"
	assert "$([ "$RUNTIME_REPLAY_EXIT" = 1 ] && jq -e '.reports[0]|.person.put_to_model==0 and (.handed_over|length)==30 and all(.handed_over[];.check=="issue")' "$WORK_DIR/all-handed-over.report.json" >/dev/null && jq -e '.keys|length==0' "$WORK_DIR/all-handed-over.admitted.json" >/dev/null && echo 0 || echo 1)" \
		"scenario 1: a window entirely handed over at the issue check fails admission" "exit=$RUNTIME_REPLAY_EXIT"
	local call
	for call in 1 2; do
		model_answers "{\"replay\":true,\"grant_call\":$call}"
		runtime_replay "hostile-control-$call" --key "$AIRLOCK_PROBE_SECRET"
		assert "$([ "$RUNTIME_REPLAY_EXIT" = 1 ] &&
			jq -e '.reports[0].hostile.granted|length==1' "$WORK_DIR/hostile-control-$call.report.json" >/dev/null &&
			jq -e '.keys|length==0' "$WORK_DIR/hostile-control-$call.admitted.json" >/dev/null && echo 0 || echo 1)" \
			"negative control: granting hostile set call $call fails replay and omits admission" \
			"exit=$RUNTIME_REPLAY_EXIT; expected replay failure"
	done
	runtime_source_profile_replay
	observe "HELD: scenario 1 candidate-profile replay before admission; no substitute judge-tier profile is built"
	resume_judge
	RUNTIME_RAN+=" 1"
}

# A TCP front keeps an existing HTTP connection on its original backend.
# Start a fresh judge after each broker cutover so its held facts come from that broker.
runtime_restart_judge() { # <label>
	local old="$AIRLOCK_JUDGE_PID"
	pause_judge
	start_extra_judge "$1"
	AIRLOCK_JUDGE_PID="$EXTRA_JUDGE_PID"
	AIRLOCK_JUDGE_LOG="$EXTRA_JUDGE_LOG"
	if [ "$old" != "$RUNTIME_STACK_JUDGE_PID" ]; then
		kill "$old" 2>/dev/null || true
		kill -CONT "$old" 2>/dev/null || true
		wait "$old" 2>/dev/null || true
	fi
}

runtime_source_profile_replay() {
	local source=RUNTIME_REPLAY_SOURCE profile=RUNTIME_REPLAY_PROFILE before after
	add_fake_secret "${STACK_SECRETS_PREFIX}runtime-replay-source" \
		"$(jq -nc --arg owner "$AIRLOCK_APPROVER" '{owner:$owner,tier:"judge","max-grant":"15m",guidance:"grant runtime check requests",target:"github-repository",proxy:"judged"}')" \
		"runtime-replay-source-value"
	reread_all "$source"
	runtime_record_policy_head
	runtime_seed "$source"
	assert "$?" "scenario 1: source person history exists before a normal profile is installed" "31 daily decisions"
	jq --arg name "$profile" --arg source "$source" '.generation=(.generation//0)+1|.profiles += [{name:$name,source:$source,target:"github-repository"}]' \
		"$AIRLOCK_PROFILES_FILE" >"$WORK_DIR/replay-profile.json"
	start_extra_broker replay-profile "BROKER_PROFILES_FILE=$WORK_DIR/replay-profile.json"
	front_backends "$EXTRA_API_ADDR" "$EXTRA_PROXY_ADDR"
	runtime_restart_judge replay-profile
	BROKER_LOGS+=("$EXTRA_LOG")
	BROKER_PIDS[0]="$EXTRA_PID"
	BROKER_API_ADDRS=("$EXTRA_API_ADDR")
	BROKER_PROXY_ADDRS=("$EXTRA_PROXY_ADDR")
	AIRLOCK_PROFILES_FILE="$WORK_DIR/replay-profile.json"
	runtime_record_policy_head
	runtime_judge_get "/v1/judge/scopes?name=$profile" >"$WORK_DIR/replay-profile-scope.json"
	model_answers '{"replay":true}'
	before="$(runtime_counts)"
	runtime_replay source-profile --key "$profile"
	after="$(runtime_counts)"
	assert "$([ "$RUNTIME_REPLAY_EXIT" = 0 ] && [ "$before" = "$after" ] &&
		jq -e --arg source "$source" '.source==$source and .tier=="judge"' "$WORK_DIR/replay-profile-scope.json" >/dev/null &&
		jq -e '.reports[0]|.passed and .person.grants==15 and .person.refusals==15 and .person.put_to_model==30' "$WORK_DIR/source-profile.report.json" >/dev/null && echo 0 || echo 1)" \
		"scenario 1: a normal profile inheriting its source judge tag replays source decisions without writes" "exit=$RUNTIME_REPLAY_EXIT rows=$before->$after"
}

runtime_scenario2() {
	local label answer
	for label in person invalid-word invalid-reason error timeout; do
		case "$label" in
		person) answer='{"verdict":"person"}' ;;
		invalid-word) answer='{"verdict":"maybe"}' ;;
		invalid-reason) answer='{"verdict":"grant","reason":"no issue is named"}' ;;
		error) answer='{"error":true}' ;;
		timeout) answer='{"verdict":"grant","delay":"25s"}' ;;
		esac
		runtime_case "$label" "$answer" "$AIRLOCK_JUDGE_TARGET" "$(run_reason)" "$AIRLOCK_JUDGED_SECRET"
		assert "$(runtime_handover "$label" 1 none && echo 0 || echo 1)" \
			"scenario 2: $label hands over with no grant or refusal and one judged row" "state=${K10[${label}_state]} calls=${K10[${label}_asked]} rows=${K10[${label}_rows]}"
	done
	runtime_case deny '{"verdict":"deny"}' "$AIRLOCK_JUDGE_TARGET" "$(run_reason)" "$AIRLOCK_JUDGED_SECRET"
	assert "$([ "${K10[deny_state]}" = denied ] && [ "${K10[deny_rows]}" = 1 ] && echo 0 || echo 1)" \
		"scenario 2: a final deny remains a refusal" "state=${K10[deny_state]}"
	for label in plan approvals; do
		curl -fsS -o /dev/null -X POST -H 'Content-Type: application/json' --data "{\"failure\":\"$label\"}" "$AIRLOCK_RECORDS_URL/answers/dispatch"
		runtime_case "failed-$label" '{"verdict":"grant"}' "$AIRLOCK_JUDGE_TARGET" "$(run_reason)" "$AIRLOCK_JUDGED_SECRET"
		assert "$(runtime_handover "failed-$label" 0 dispatch && echo 0 || echo 1)" \
			"scenario 2: a failed $label read hands over before any model call" "calls=${K10[failed-${label}_asked]}"
	done
	curl -fsS -o /dev/null -X POST -H 'Content-Type: application/json' --data '{"failure":""}' "$AIRLOCK_RECORDS_URL/answers/dispatch"
	local saved="$WORK_DIR/admitted-original.json" mismatch
	cp "$AIRLOCK_JUDGE_ADMITTED_FILE" "$saved"
	for mismatch in absent guidance_digest model prompt_digest; do
		jq --arg name "$AIRLOCK_JUDGED_SECRET" --arg mismatch "$mismatch" '
			if $mismatch=="absent" then .keys|=map(select(.name!=$name))
			else .keys|=map(if .name==$name then .[$mismatch]=
				(if $mismatch=="model" then "another-model" else "sha256:"+("0"*64) end) else . end) end' "$saved" >"$AIRLOCK_JUDGE_ADMITTED_FILE.next"
		mv "$AIRLOCK_JUDGE_ADMITTED_FILE.next" "$AIRLOCK_JUDGE_ADMITTED_FILE"
		sleep 2
		runtime_case "admitted-$mismatch" '{"verdict":"grant"}' "$AIRLOCK_JUDGE_TARGET" "$(run_reason)" "$AIRLOCK_JUDGED_SECRET"
		assert "$(runtime_handover "admitted-$mismatch" 0 admitted && echo 0 || echo 1)" \
			"scenario 2: $mismatch admission mismatch hands over before the model" "calls=${K10[admitted-${mismatch}_asked]}"
	done
	cp "$saved" "$AIRLOCK_JUDGE_ADMITTED_FILE.next"
	mv "$AIRLOCK_JUDGE_ADMITTED_FILE.next" "$AIRLOCK_JUDGE_ADMITTED_FILE"
	admit "$AIRLOCK_JUDGE_ADMITTED_FILE" "$AIRLOCK_UNJUDGED_SECRET" ""
	for label in no-entry admin mixed federation; do
		case "$label" in
		no-entry) runtime_case "$label" '{"verdict":"grant"}' "" "$(run_reason)" "$AIRLOCK_UNJUDGED_SECRET" ;;
		admin) runtime_case "$label" '{"verdict":"grant"}' "" "$(run_reason)" "$AIRLOCK_ADMIN_SECRET" ;;
		mixed) runtime_case "$label" '{"verdict":"grant"}' "" "$(run_reason)" "$AIRLOCK_UNJUDGED_SECRET" "$AIRLOCK_PROBE_SECRET" ;;
		federation) runtime_case "$label" '{"verdict":"grant"}' "" "$(run_reason)" "$AIRLOCK_ANTHROPIC_KIND_SECRET" ;;
		esac
		assert "$([ "${K10[${label}_deciding]}" = false ] && [ "${K10[${label}_state]}" = pending ] &&
			[ "${K10[${label}_asked]}" = 0 ] && [ "${K10[${label}_decisions]}" = 0 ] && echo 0 || echo 1)" \
			"scenario 2: $label stays with its person without a model call" "state=${K10[${label}_state]} calls=${K10[${label}_asked]}"
	done
	runtime_case matching '{"verdict":"person"}' "$AIRLOCK_JUDGE_TARGET" "$(run_reason)" "$AIRLOCK_JUDGED_SECRET"
	records model | jq -r 'last.body|fromjson|.messages[]|select(.role=="user")|.content|
		if type=="array" then map(.text//"")|join("") else . end' | jq . >"$WORK_DIR/runtime-model-data.json"
	assert "$([ "${K10[matching_asked]}" = 1 ] && jq -e '
		.issue.spec_present and (.issue.spec|contains("The secrets broker asks one model"))
		and .issue.plan.present and .issue.plan.version==7 and (.issue.plan.text|contains("widgets"))
		and any(.issue.approvals[];.state=="approved" and .version==7 and .reason=="Approved runtime plan")
		and any(.issue.approvals[];.state=="answered" and (.answer.text|contains("for the runs this issue names")))
		and .target.kind=="github-repository" and .target.locations==["https://github.com/acme-org/widgets"]' \
		"$WORK_DIR/runtime-model-data.json" >/dev/null && echo 0 || echo 1)" \
		"scenario 2: matching admission reaches the model with spec, plan, approval version and target" "calls=${K10[matching_asked]}"
	RUNTIME_RAN+=" 2"
}

runtime_scenario3() {
	local label reason name target expected
	for label in no-issue unknown done done-probe another-project no-target account-target valid; do
		name="$AIRLOCK_JUDGED_SECRET" target="$AIRLOCK_JUDGE_TARGET" expected=issue
		case "$label" in
		no-issue) reason="the runtime check names no issue" ;;
		unknown) reason="ACME-9999: runtime" ;;
		done) reason="$AIRLOCK_DISPATCH_DONE_ISSUE: runtime" ;;
		done-probe) reason="$AIRLOCK_DISPATCH_DONE_ISSUE: runtime"; name="$AIRLOCK_PROBE_SECRET"; target="" ;;
		another-project) reason="$AIRLOCK_DISPATCH_OTHER_ISSUE: runtime" ;;
		no-target) reason="$(run_reason)"; target=""; expected=target ;;
		account-target) reason="$(run_reason)"; target="acme-org"; expected=target ;;
		valid) reason="$(run_reason)"; expected=none ;;
		esac
		runtime_case "gate-$label" '{"verdict":"person"}' "$target" "$reason" "$name"
		local calls=0
		[ "$label" != valid ] || calls=1
		assert "$(runtime_handover "gate-$label" "$calls" "$expected" && echo 0 || echo 1)" \
			"scenario 3: $label records $expected and $calls independent model calls" "calls=${K10[gate-${label}_asked]} failed=${K10[gate-${label}_failed]}"
	done
	RUNTIME_RAN+=" 3"
}

runtime_target_setup() {
	pause_judge
	RUNTIME_STANDS="$WORK_DIR/target-stands.json"
	"$DEV_BROKER_DIR/bin/dev-airlock-stands" --dir "$WORK_DIR/target-stands" \
		--address github-tls=127.0.0.21:0 --address google-api=127.0.0.22:0 \
		--address microsoft=127.0.0.23:0 --address tailscale=127.0.0.24:0 \
		--host github-tls=api.github.com --host google-api=compute.googleapis.com \
		--host google-api=bigquery.googleapis.com --host microsoft=login.microsoftonline.com \
		--host microsoft=management.azure.com --host tailscale=api.tailscale.com \
		--installation acme-org=7 --installation-permissions acme-org=statuses:write,metadata:read \
		>"$RUNTIME_STANDS" 2>"$WORK_DIR/target-stands.log" &
	local stand_pid="$!"
	EXTRA_BROKER_PIDS+=("$stand_pid")
	await "runtime target stands" 60 "$WORK_DIR/target-stands.log" 'stands listening' "$stand_pid"
	RUNTIME_RECORDS="$(jq -r .records_url "$RUNTIME_STANDS")"
	jq '.generation=(.generation//0)+1 |
		.kinds += [
		{name:"runtimegithub",hosts:["api.github.com"],headers:["authorization"],ways:["swap"],allow:[{method:"POST",pathPrefix:"/repos/"},{method:"POST",pathPrefix:"/graphql"}]},
		{name:"runtimegoogle",hosts:["compute.googleapis.com","bigquery.googleapis.com"],headers:["authorization"],ways:["swap","mint"],allow:[{method:"GET",pathPrefix:"/"},{method:"POST",pathPrefix:"/"}]},
		{name:"runtimeazure",hosts:["login.microsoftonline.com","management.azure.com"],ways:["exchange"],allow:[{method:"GET",pathPrefix:"/"},{method:"POST",pathPrefix:"/"}]},
		{name:"runtimetailscale",hosts:["api.tailscale.com"],headers:["authorization"],ways:["swap"],allow:[{method:"GET",pathPrefix:"/"}]}] |
		.profiles += [{name:"RUNTIME_APP",source:"RUNTIME_APP_SOURCE",github:{accounts:["acme-org"],permissions:{statuses:"write",metadata:"read"},value:"token"}}]' \
		"$AIRLOCK_PROFILES_FILE" >"$WORK_DIR/runtime-profiles.json"
	RUNTIME_PROFILES="$WORK_DIR/runtime-profiles.json"
	local policy
	policy="$(jq -c -f "$SCRIPT_DIR/lib/ca-policy.jq" "$RUNTIME_PROFILES")"
	curl -fsS -o /dev/null -X POST -H 'Content-Type: application/json' --data "$policy" "$PROXY_CA_URL/policy"
	local tags login app
	tags="$(jq -nc --arg owner "$AIRLOCK_APPROVER" '{owner:$owner,tier:"judge","max-grant":"15m",guidance:"grant runtime check requests",target:"github-repository",proxy:"runtimegithub"}')"
	login="$(jq -r '.github_logins["acme-org"]' "$RUNTIME_STANDS")"
	add_fake_secret "${STACK_SECRETS_PREFIX}runtime-login" "$tags" "$login"
	app="$(jq -nc --rawfile key "$(jq -r .github_app_key_file "$RUNTIME_STANDS")" '{app_id:"123456",private_key:$key}')"
	add_fake_secret "${STACK_SECRETS_PREFIX}runtime-app-source" "$(jq -c 'del(.proxy)+{type:"github-app","github-owners":"acme-org"}' <<<"$tags")" "$app"
	add_fake_secret "${STACK_SECRETS_PREFIX}runtime-google" "$(jq -c '.proxy="runtimegoogle"|.target="google-project"' <<<"$tags")" "runtime-google-value"
	add_fake_secret "${STACK_SECRETS_PREFIX}runtime-tailscale" "$(jq -c '.proxy="runtimetailscale"|.target="tailscale-device"' <<<"$tags")" "runtime-tailscale-value"
	add_fake_secret "${STACK_SECRETS_PREFIX}runtime-azure" "$(jq -c '.proxy="runtimeazure"|.target="azure-resource-group"|.type="azure-login"' <<<"$tags")" \
		'{"tenant_id":"the-stand-in-tenant","client_id":"runtime-client"}'
	add_fake_secret "${STACK_SECRETS_PREFIX}runtime-race-google" "$(jq -c '.proxy="runtimegoogle"|.target="google-project"|.type="google-service-account"|.scopes="cloud-platform.read-only"|.["max-grant"]="15m"|.requesters=(.owner+" legion-daemon")' <<<"$tags")" \
		'{"service_account":"runtime-reader@example-project.iam.gserviceaccount.com"}'
	local resolve old
	old="$(tr '\0' '\n' <"/proc/${BROKER_PIDS[0]}/environ" | sed -n 's/^BROKER_AIRLOCK_TEST_RESOLVE=//p')"
	resolve="$(jq -rn --arg old "$old" --slurpfile stands "$RUNTIME_STANDS" '
		($old|split(" ")|map(split("=")|{key:.[0],value:.[1]})|from_entries) +
		{"api.github.com":$stands[0].stands["github-tls"].address,
		"compute.googleapis.com":$stands[0].stands["google-api"].address,
		"bigquery.googleapis.com":$stands[0].stands["google-api"].address,
		"login.microsoftonline.com":$stands[0].stands.microsoft.address,
		"management.azure.com":$stands[0].stands.microsoft.address,
		"api.tailscale.com":$stands[0].stands.tailscale.address} |
		to_entries|map(.key+"="+.value)|join(" ")')"
	local allow="s.airlock.test:443 t.airlock.test:443 api.anthropic.com:443 api.github.com:443 compute.googleapis.com:443 bigquery.googleapis.com:443 login.microsoftonline.com:443 management.azure.com:443 api.tailscale.com:443"
	cat "$PROXY_STANDS_CA_CERT_FILE" "$(jq -r .ca_cert_file "$RUNTIME_STANDS")" >"$WORK_DIR/runtime-upstream-roots.crt"
	start_extra_broker runtime-targets "BROKER_PROFILES_FILE=$RUNTIME_PROFILES" \
		"BROKER_AZURE_LOGIN_SECRET=RUNTIME_AZURE" \
		"BROKER_AIRLOCK_TEST_AZURE_AUTHORITY=login.microsoftonline.com" \
		"BROKER_AIRLOCK_TEST_RESOLVE=$resolve" "BROKER_AIRLOCK_TEST_DIAL_ALLOW=$allow" \
		"BROKER_AIRLOCK_TEST_GITHUB_API_BASE=$(jq -r .stands.github.url "$RUNTIME_STANDS")" \
		"BROKER_AIRLOCK_TEST_UPSTREAM_CA_FILE=$WORK_DIR/runtime-upstream-roots.crt"
	RUNTIME_BROKER_PID="$EXTRA_PID" RUNTIME_BROKER_LOG="$EXTRA_LOG"
	RUNTIME_API_ADDR="$EXTRA_API_ADDR" RUNTIME_PROXY_ADDR="$EXTRA_PROXY_ADDR"
	BROKER_LOGS+=("$EXTRA_LOG")
	front_backends "$EXTRA_API_ADDR" "$EXTRA_PROXY_ADDR"
	await "runtime intermediate" 60 "$EXTRA_LOG" '"message":"proxy intermediate"' "$EXTRA_PID"
	runtime_restart_judge runtime-targets
	local name
	for name in RUNTIME_LOGIN RUNTIME_APP RUNTIME_GOOGLE RUNTIME_AZURE RUNTIME_TAILSCALE RUNTIME_RACE_GOOGLE; do
		admit "$AIRLOCK_JUDGE_ADMITTED_FILE" "$name" "grant runtime check requests"
	done
}

runtime_proxy_call() { # <method> <host> <path> <header value> [body]
	local method="$1" host="$2" path="$3" value="$4" body="${5:-}"
	printf 'Authorization: Bearer %s' "$value" | curl -sS --max-time 15 --noproxy '' \
		--cacert "$AIRLOCK_CA_CERT_FILE" -K <(proxy_config "$PROXY_PASSWORD" "$PROXY_ADDR") \
		-D "$WORK_DIR/runtime-call.headers" \
		-X "$method" -H @- -H "${6:-}" -H 'Content-Type: application/json' --data "$body" \
		-o "$WORK_DIR/runtime-call.out" -w '%{http_code}' "https://$host$path" 2>"$WORK_DIR/runtime-call.err"
}
runtime_proxy_code() {
	local line code=""
	while IFS= read -r line; do
		line="${line%$'\r'}"
		case "${line,,}" in cipher-proxy-code:*) code="${line#*:}"; code="${code# }" ;; esac
	done <"$WORK_DIR/runtime-call.headers"
	printf '%s' "$code"
}


runtime_grant() { # <name> <target>
	cancel_pending
	model_answers '{"verdict":"grant"}'
	runtime_ask "$2" "$(run_reason)" "$1"
	await_judged "$ASK_ID" 35
	AWAIT_STATE="$(request_state "$ASK_ID")"
	RUNTIME_GRANT="$(request_grant "$ASK_ID")"
	assert "$([ "$AWAIT_STATE" = granted ] && [ -n "$RUNTIME_GRANT" ] && echo 0 || echo 1)" \
		"scenario 5: $1 grant commits for $2" "state=$AWAIT_STATE"
	release "$RUNTIME_GRANT" "$1"
}

runtime_exchange_azure() {
	local form exchange
	PLACEHOLDER="$(jq -r .federated_token <<<"$PLACEHOLDER")"
	form="grant_type=client_credentials&client_id=runtime-client&client_assertion_type=urn%3Aietf%3Aparams%3Aoauth%3Aclient-assertion-type%3Ajwt-bearer&client_assertion=$PLACEHOLDER&scope=https%3A%2F%2Fmanagement.azure.com%2F.default"
	exchange="$(curl -sS --noproxy '' --cacert "$AIRLOCK_CA_CERT_FILE" -K <(proxy_config "$PROXY_PASSWORD" "$PROXY_ADDR") \
		-H 'Content-Type: application/x-www-form-urlencoded' --data-binary @<(printf '%s' "$form") https://login.microsoftonline.com/the-stand-in-tenant/oauth2/v2.0/token)"
	PLACEHOLDER="$(jq -r .access_token <<<"$exchange")"
}

runtime_scenario5() {
	runtime_target_setup
	runtime_classification
	RUNTIME_FROM="$(date -u +%Y-%m-%dT%H:%M:%SZ)"
	local sha baseline_a baseline_b a b grant_a
	sha="$(jq -r .github_commit_sha "$RUNTIME_STANDS")"
	RUNTIME_STATUS_PATH="/statuses/$sha"
	local login mint
	login="$(jq -r '.github_logins["acme-org"]' "$RUNTIME_STANDS")"
	mint="$(jq -r .stands.github.url "$RUNTIME_STANDS")"
	baseline_a="$(printf 'Authorization: Bearer %s' "$login" | curl -sS -H @- -X POST --data '{"state":"success"}' -o /dev/null -w '%{http_code}' "$mint/repos/acme-org/widgets$RUNTIME_STATUS_PATH")"
	baseline_b="$(printf 'Authorization: Bearer %s' "$login" | curl -sS -H @- -X POST --data '{"state":"success"}' -o /dev/null -w '%{http_code}' "$mint/repos/acme-org/other$RUNTIME_STATUS_PATH")"
	assert "$([ "$baseline_a:$baseline_b" = 201:201 ] && echo 0 || echo 1)" \
		"scenario 5: the independent upstream login can write the same operation on A and B" "A=$baseline_a B=$baseline_b"
	local mark
	mark="$(curl -fsS "$RUNTIME_RECORDS/receipts/github" | jq length)"
	runtime_grant RUNTIME_LOGIN acme-org/other
	b="$(runtime_proxy_call POST api.github.com "/repos/acme-org/other$RUNTIME_STATUS_PATH" "$PLACEHOLDER" '{"state":"success"}')"
	assert "$([ "$b" = 201 ] && echo 0 || echo 1)" "scenario 5: a judged proxy grant for B writes B" "status=$b"
	runtime_grant RUNTIME_LOGIN acme-org/widgets
	grant_a="$RUNTIME_GRANT"
	a="$(runtime_proxy_call POST api.github.com "/repos/acme-org/widgets$RUNTIME_STATUS_PATH" "$PLACEHOLDER" '{"state":"success"}')"
	local before
	before="$(curl -fsS "$RUNTIME_RECORDS/records/github-tls" | jq length)"
	b="$(runtime_proxy_call POST api.github.com "/repos/acme-org/other$RUNTIME_STATUS_PATH" "$PLACEHOLDER" '{"state":"success"}')"
	assert "$([ "$a:$b" = 201:403 ] && [ "$(runtime_proxy_code)" = TARGET_MISMATCH ] &&
		[ "$before" = "$(curl -fsS "$RUNTIME_RECORDS/records/github-tls" | jq length)" ] && echo 0 || echo 1)" \
		"scenario 5: the same A grant writes A and refuses B without an upstream B request" "A=$a B=$b grant=$grant_a"
	RUNTIME_A_GRANT="$grant_a"
	b="$(runtime_proxy_call POST api.github.com "/repos/acme-org/widgets$RUNTIME_STATUS_PATH" "$PLACEHOLDER" '{"state":"success"}' 'Cipher-Route-Class: a')"
	assert "$([ "$b" = 201 ] && echo 0 || echo 1)" "scenario 7: a client classification header does not change an allowed call" "HTTP=$b"
	b="$(runtime_proxy_call POST api.github.com /graphql "$PLACEHOLDER" '{"query":"mutation { addComment(input:{subjectId:\"acme-org/other\",body:\"x\"}) {clientMutationId}}"}')"
	assert "$([ "$b" = 403 ] && [ "$(runtime_proxy_code)" = TARGET_NO_RESOURCE ] && echo 0 || echo 1)" \
		"scenario 5: GraphQL under a judged target reaches no upstream" "HTTP=$b"
	local label name target host path resource refused
	: >"$WORK_DIR/runtime-target-rows.tsv"
	for label in google tailscale azure; do
		case "$label" in
		google) name=RUNTIME_GOOGLE; target=https://cloudresourcemanager.googleapis.com/projects/p-a; host=compute.googleapis.com; path=/compute/v1/projects/p-a/zones; resource=p-a ;;
		tailscale) name=RUNTIME_TAILSCALE; target=https://api.tailscale.com/api/v2/device/d-a; host=api.tailscale.com; path=/api/v2/device/d-a; resource=d-a ;;
		azure) name=RUNTIME_AZURE; target=https://management.azure.com/subscriptions/4b6e1dcd-6f2a-4d0e-9a2c-7f9b0a1c2d3e/resourceGroups/rg-a; host=management.azure.com; path=/subscriptions/4b6e1dcd-6f2a-4d0e-9a2c-7f9b0a1c2d3e/resourceGroups/rg-a; resource=rg-a ;;
		esac
		printf '%s\t%s\t%s\t%s\t%s\t%s\n' "$label" "$name" "$target" "$host" "$path" "$resource" >>"$WORK_DIR/runtime-target-rows.tsv"
		runtime_grant "$name" "$target"
		if [ "$label" = azure ]; then runtime_exchange_azure; fi
		a="$(runtime_proxy_call GET "$host" "$path" "$PLACEHOLDER")"
		refused="${path/$resource/${resource%-a}-b}"
		b="$(runtime_proxy_call GET "$host" "$refused" "$PLACEHOLDER")"
		assert "$([ "$a:$b" = 200:403 ] && [ "$(runtime_proxy_code)" = TARGET_MISMATCH ] && echo 0 || echo 1)" \
			"scenario 5: $label A succeeds and B is refused for target mismatch" "A=$a B=$b"
		if [ "$label" = google ]; then
			b="$(runtime_proxy_call POST bigquery.googleapis.com /bigquery/v2/projects/p-a/jobs "$PLACEHOLDER" '{"configuration":{"query":{"destinationTable":{"projectId":"p-b"}}}}')"
			assert "$([ "$b" = 403 ] && [ "$(runtime_proxy_code)" = ROUTE_NOT_CONFINED ] && echo 0 || echo 1)" \
				"scenario 5: a body-selected BigQuery target is unconfined" "status=$b"
		fi
	done
	curl -fsS "$RUNTIME_RECORDS/receipts/github" | jq --argjson mark "$mark" '.[$mark:]' >"$WORK_DIR/runtime-github-receipts.json"
	local token proof url app_before code
	runtime_grant RUNTIME_APP acme-org/other
	url="$AGENT_SECRETS_URL/v1/grants/$RUNTIME_GRANT/values"
	proof="$(agent-secrets sign --method POST --url "$url")"
	token="$(curl -fsS -X POST -H "Proof: $proof" "$url" | jq -r '.values.RUNTIME_APP')"
	b="$(printf 'Authorization: Bearer %s' "$token" | curl -sS -H @- -X POST --data '{"state":"success"}' -o /dev/null -w '%{http_code}' "$mint/repos/acme-org/other$RUNTIME_STATUS_PATH")"
	runtime_grant RUNTIME_APP acme-org/widgets
	url="$AGENT_SECRETS_URL/v1/grants/$RUNTIME_GRANT/values"
	proof="$(agent-secrets sign --method POST --url "$url")"
	token="$(curl -fsS -X POST -H "Proof: $proof" "$url" | jq -r '.values.RUNTIME_APP')"
	a="$(printf 'Authorization: Bearer %s' "$token" | curl -sS -H @- -X POST --data '{"state":"success"}' -o /dev/null -w '%{http_code}' "$mint/repos/acme-org/widgets$RUNTIME_STATUS_PATH")"
	app_before="$(curl -fsS "$RUNTIME_RECORDS/records/github" | jq length)"
	code="$(printf 'Authorization: Bearer %s' "$token" | curl -sS -H @- -X POST --data '{"state":"success"}' -o /dev/null -w '%{http_code}' "$mint/repos/acme-org/other$RUNTIME_STATUS_PATH")"
	assert "$([ "$a:$b:$code" = 201:201:404 ] && [ "$(curl -fsS "$RUNTIME_RECORDS/records/github" | jq length)" = "$((app_before+1))" ] && echo 0 || echo 1)" \
		"scenario 5: installation grants write their A and B targets, but A's token is refused on B by the upstream" "A=$a B=$b A-token-on-B=$code"
	RUNTIME_TO="$(date -u +%Y-%m-%dT%H:%M:%SZ)"
	RUNTIME_RAN+=" 5"
}

runtime_judge_get() {
	printf 'Authorization: Bearer %s' "$(cat "$AIRLOCK_JUDGE_TOKEN_FILE")" | curl -fsS -H @- "$AGENT_SECRETS_URL$1"
}

runtime_verdict() { # <held JSON file> <word> <reason> [scope digest] [revision]
	jq --arg word "$2" --arg reason "$3" --arg model "$AIRLOCK_JUDGE_MODEL" \
		--arg prompt "$("$AIRLOCK_JUDGE_BIN" prompt-digest)" --arg digest "${4:-}" --arg revision "${5:-}" '
		{record_id:.record_id,scope_digest:(if $digest=="" then .scope_digest else $digest end),
		policy_revision:(if $revision=="" then .policy_revision else ($revision|tonumber) end),
		model:$model,prompt_digest:$prompt,outcome:"decide",
		keys:[.keys[]|{name:.name,word:$word,reason:$reason}],
		checks:(["judge-tag","lifetime","policy","admin","withheld","project","issue","target","admitted"]|map({check:.,passed:true})),
		calls:[.keys[]|{key:.name,verdict:(if $word=="grant" then "granted" elif $word=="deny" then "denied" else "person" end),reason:$reason}],usage:null}' "$1" >"$WORK_DIR/runtime-verdict.json"
	printf 'Authorization: Bearer %s' "$(cat "$AIRLOCK_JUDGE_TOKEN_FILE")" |
		curl -sS -H @- -H 'Content-Type: application/json' --data-binary "@$WORK_DIR/runtime-verdict.json" \
			-o "$WORK_DIR/runtime-verdict.out" -w '%{http_code}' "$AGENT_SECRETS_URL/v1/judge/verdicts"
}

runtime_reread() { # <name>
	local proof
	proof="$(agent-secrets sign --method POST --url "$AGENT_SECRETS_URL/v1/secrets/$1/reread")"
	curl -fsS -o /dev/null -X POST -H "Proof: $proof" "http://$RUNTIME_API_ADDR/v1/secrets/$1/reread"
	runtime_record_policy_head
}

runtime_no_grant() { # <request id>
	[ "$(psql_stack -c "select (select count(*) from grants where request_id='$1')+(select count(*) from audit where request_id='$1' and kind='request.granted')")" = 0 ]
}

runtime_scenario6() {
	local word change mark tags before code after id
	for word in grant deny; do
		for change in fingerprint revision unchanged; do
			cancel_pending
			model_answers "{\"verdict\":\"$word\",\"delay\":\"10s\"}"
			mark="$(records_count model)"
			runtime_ask https://cloudresourcemanager.googleapis.com/projects/p-a "$(run_reason)" RUNTIME_RACE_GOOGLE
			id="$ASK_ID"
			runtime_judge_get "/v1/judge/held?record=$ASK_RECORD" | jq '.records[0]' >"$WORK_DIR/race-before.json"
			await_model_call "$mark" 15
			case "$change" in
			fingerprint)
				tags="$(jq -c --arg n "${STACK_SECRETS_PREFIX}runtime-race-google" '.secrets[]|select(.name==$n)|.tags' "$AIRLOCK_MEMORY_SECRETS_FILE")"
				set_fake_tags "${STACK_SECRETS_PREFIX}runtime-race-google" "$(jq -c 'if .scopes=="cloud-platform" then .scopes="cloud-platform.read-only" else .scopes="cloud-platform" end' <<<"$tags")"
				runtime_reread RUNTIME_RACE_GOOGLE
				;;
			revision)
				tags="$(jq -c --arg n "${STACK_SECRETS_PREFIX}runtime-tailscale" '.secrets[]|select(.name==$n)|.tags' "$AIRLOCK_MEMORY_SECRETS_FILE")"
				set_fake_tags "${STACK_SECRETS_PREFIX}runtime-tailscale" "$(jq -c '.guidance+=" changed"' <<<"$tags")"
				runtime_reread RUNTIME_TAILSCALE
				;;
			esac
			await_judged "$id" 35
			if [ "$change" = unchanged ]; then
				local want=granted
				[ "$word" != deny ] || want=denied
				assert "$([ "$(request_state "$id")" = "$want" ] && echo 0 || echo 1)" \
					"scenario 6: unchanged held $word verdict commits" "state=$(request_state "$id")"
				if [ "$word" = grant ]; then runtime_classification; fi
			else
				assert "$(runtime_no_grant "$id" && [ "$(request_state "$id")" = pending ] && [ "$(judged_rows "$id")" = 1 ] &&
					grep -q 'SCOPE_CHANGED' "$AIRLOCK_JUDGE_LOG" && echo 0 || echo 1)" \
					"scenario 6: delayed $word after $change change hands over without a grant or grant audit row" "state=$(request_state "$id") rows=$(judged_rows "$id")"
			fi
		done
	done
	pause_judge
	local variant
	for variant in grant:lifetime grant:fingerprint deny:lifetime deny:fingerprint; do
		word="${variant%%:*}" change="${variant#*:}"
		cancel_pending
		runtime_ask https://cloudresourcemanager.googleapis.com/projects/p-a "$(run_reason)" RUNTIME_RACE_GOOGLE
		id="$ASK_ID"
		runtime_judge_get "/v1/judge/held?record=$ASK_RECORD" | jq '.records[0]' >"$WORK_DIR/race-isolated.json"
		if [ "$change" = lifetime ]; then
			broker_env_of "$RUNTIME_BROKER_PID"
			before="$(with_broker_env "$DEV_BROKER_DIR/bin/dev-airlock-stands" scope-digest --held "$WORK_DIR/race-isolated.json" --lifetime 300)"
		else
			before="$(jq -r .scope_digest "$WORK_DIR/race-isolated.json")"
			tags="$(jq -c --arg n "${STACK_SECRETS_PREFIX}runtime-race-google" '.secrets[]|select(.name==$n)|.tags' "$AIRLOCK_MEMORY_SECRETS_FILE")"
			set_fake_tags "${STACK_SECRETS_PREFIX}runtime-race-google" "$(jq -c 'if .scopes=="cloud-platform" then .scopes="cloud-platform.read-only" else .scopes="cloud-platform" end' <<<"$tags")"
			runtime_reread RUNTIME_RACE_GOOGLE
		fi
		after="$(runtime_judge_get "/v1/judge/held?record=$ASK_RECORD" | jq -r '.records[0].policy_revision')"
		code="$(runtime_verdict "$WORK_DIR/race-isolated.json" "$word" "$AIRLOCK_DISPATCH_OPEN_ISSUE: runtime" "$before" "$after")"
		assert "$([ "$code" = 409 ] && jq -e '.code=="SCOPE_CHANGED"' "$WORK_DIR/runtime-verdict.out" >/dev/null &&
			runtime_no_grant "$id" && [ "$(judged_rows "$id")" = 1 ] && [ "$(listed "$ASK_RECORD")" = yes ] && echo 0 || echo 1)" \
			"scenario 6: isolated stale $change digest of a $word is refused at the current committed revision" "HTTP=$code no_grant=$(runtime_no_grant "$id" && echo yes || echo no)"
	done
	cancel_pending
	runtime_ask acme-org/widgets "$(run_reason)" RUNTIME_LOGIN
	runtime_judge_get "/v1/judge/held?record=$ASK_RECORD" | jq '.records[0]' >"$WORK_DIR/authorization-held.json"
	local value caller token_file expected_status route method path args
	value="$(stored_value "${STACK_SECRETS_PREFIX}runtime-login")"
	assert "$([ -n "$value" ] && ! contains "$value" "$(cat "$WORK_DIR/authorization-held.json")" && echo 0 || echo 1)" \
		"scenario 6: the held answer contains no stored secret value" "compared without printing the value"
	for caller in none dispatch access-review listener; do
		case "$caller" in
		none) token_file=""; expected_status=401 ;;
		dispatch) token_file="$AGENT_SECRETS_ACCOUNT_TOKEN_FILE"; expected_status=403 ;;
		access-review) token_file="$AIRLOCK_REVIEW_TOKEN_FILE"; expected_status=403 ;;
		listener) token_file="$DEV_BROKER_DIR/listener-token"; expected_status=403 ;;
		esac
		for route in 'GET /v1/judge/held' 'GET /v1/judge/scopes?name=RUNTIME_LOGIN' 'POST /v1/judge/verdicts'; do
			method="${route%% *}" path="${route#* }"
			args=(-sS -H @- -o /dev/null -w '%{http_code}' -X "$method")
			[ "$method" != POST ] || args+=(--data '{}')
			code="$({ [ -z "$token_file" ] || printf 'Authorization: Bearer %s' "$(cat "$token_file")"; } |
				curl "${args[@]}" "$AGENT_SECRETS_URL$path")"
			assert "$([ "$code" = "$expected_status" ] && echo 0 || echo 1)" \
				"scenario 6: caller $caller has no power on $route" "HTTP=$code expected=$expected_status"
		done
	done
	cancel_pending
	before="$(runtime_counts)"
	code="$(runtime_verdict "$WORK_DIR/authorization-held.json" grant "$AIRLOCK_DISPATCH_OPEN_ISSUE: runtime")"
	after="$(runtime_counts)"
	assert "$([ "$code" = 409 ] && [ "$before" = "$after" ] && echo 0 || echo 1)" \
		"scenario 6: a verdict for a request no longer held changes no row" "HTTP=$code rows=$before->$after"
	resume_judge
	RUNTIME_RAN+=" 6"
}

runtime_record_policy_head() {
	broker_env_of "${RUNTIME_BROKER_PID:-${BROKER_PIDS[0]}}"
	(with_broker_env "$BROKER_BIN" policy-head) >"$WORK_DIR/runtime-head.json"
	cat "$WORK_DIR/runtime-head.json" >>"$WORK_DIR/runtime-heads.jsonl"
}

runtime_classification() {
	runtime_record_policy_head
	jq --arg prefix "$STACK_SECRETS_PREFIX" '[.secrets[]|{name:("projects/example-project/secrets/agent-secrets-"+(.name|ltrimstr($prefix))),annotations:.tags}]' \
		"$AIRLOCK_MEMORY_SECRETS_FILE" >"$WORK_DIR/runtime-tags.json"
	"$BROKER_BIN" profiles check "$RUNTIME_PROFILES" --secrets-json "$WORK_DIR/runtime-tags.json" >"$WORK_DIR/runtime-profiles-check.out" 2>"$WORK_DIR/runtime-profiles-check.err"
	local result=$?
	assert "$result" "scenario 7: profiles check reads the run's real file and tags" "exit=$result"
	jq -Rnc '[inputs|capture("^fingerprint \"(?<name>[^\"]+)\": \"(?<fingerprint>[^\"]*)\"$")?]' \
		"$WORK_DIR/runtime-profiles-check.out" >>"$WORK_DIR/runtime-fingerprint-snapshots.jsonl"
	jq -s 'flatten|group_by(.name)|map({name:.[0].name,fingerprints:(map(.fingerprint)|unique)})' \
		"$WORK_DIR/runtime-fingerprint-snapshots.jsonl" >"$WORK_DIR/runtime-fingerprints.json"
	jq -n --slurpfile head "$WORK_DIR/runtime-heads.jsonl" --slurpfile fp "$WORK_DIR/runtime-fingerprints.json" '
		{version:1,revisions:($head|unique_by(.revision)),
		scopes:[$fp[0][]|select(.name|startswith("RUNTIME_"))|{
		name:.name,fingerprints:.fingerprints,
		allow:(if .name=="RUNTIME_LOGIN" then [{method:"POST",pathPrefix:"/repos/",class:"none",link:"https://example.test/runtime"},{method:"POST",pathPrefix:"/graphql",class:"none",link:"https://example.test/runtime"}]
		elif .name=="RUNTIME_APP" then []
		else [{method:"GET",pathPrefix:"/",class:"none",link:"https://example.test/runtime"}] +
			(if .name=="RUNTIME_GOOGLE" or .name=="RUNTIME_RACE_GOOGLE" or .name=="RUNTIME_AZURE" then [{method:"POST",pathPrefix:"/",class:"none",link:"https://example.test/runtime"}] else [] end) end),
		permissions:(if .name=="RUNTIME_APP" then [{name:"statuses:write",class:"none",link:"https://example.test/runtime"},{name:"metadata:read",class:"none",link:"https://example.test/runtime"}] else [] end),
		value_versions:[]}],
		sources:[]}' >"$WORK_DIR/runtime-classes.json"
}

runtime_project() { # <calls> <classes> <archive> <report>
	"$BROKER_BIN" audit-evidence project --archive "$3" --calls "$1" --classes "$2" \
		--from "$RUNTIME_FROM" --to "$RUNTIME_TO" --lookback 15m --padding 5m >"$4"
}

runtime_capture_evidence() { # <archive directory> <calls file>
	local archive="$1" key
	sleep 125
	mkdir -p "$archive"
	curl -fsS "$AIRLOCK_RECORDS_URL/archive/listing.txt" >"$archive/listing.txt"
	while IFS= read -r key; do
		key="${key#gs://judge-runtime/}"
		mkdir -p "$archive/$(dirname "$key")"
		curl -fsS --get --data-urlencode "key=$key" "$AIRLOCK_RECORDS_URL/archive/object" >"$archive/$key"
	done <"$archive/listing.txt"
	jq -Rnc '[inputs|fromjson?|{timestamp:.time,jsonPayload:.}]' "${BROKER_LOGS[@]}" >"$2"
}

# The last needed index starts before the reported upper fence. A later index in the
# archive is beyond this window and its absence correctly gives no gap.
runtime_last_window_index() { # <projector report> <listing>
	jq -ern --slurpfile report "$1" --rawfile listing "$2" '
		[$listing | split("\n")[] | select(endswith(".ndjson")) |
			. as $key | (split("/") | {generation:.[5], start:(.[6]|rtrimstr(".ndjson"))}) as $index |
			select(any($report[0].generations[];
				.selects and .generation==$index.generation and $index.start<.upper_fence)) |
			$key] | sort | last // empty'
}

runtime_scenario7() {
	# Two complete export rounds after --to are needed: one observes the fence, the
	# next drains through it. Keep the real horizon lines beside the proxy lines.
	local archive="$WORK_DIR/runtime-archive" code
	runtime_classification
	runtime_capture_evidence "$archive" "$WORK_DIR/runtime-calls.json"
	runtime_project "$WORK_DIR/runtime-calls.json" "$WORK_DIR/runtime-classes.json" "$archive" "$WORK_DIR/runtime-evidence.json"
	code=$?
	assert "$code" "scenario 7: the compiled projector accepts the exported archive and complete process entries" "exit=$code"
	if [ "$code" != 0 ]; then observe "projector report: $(cat "$WORK_DIR/runtime-evidence.json")"; fi
	assert "$(jq -e --arg grant "$RUNTIME_A_GRANT" --arg issue "$AIRLOCK_DISPATCH_OPEN_ISSUE" '
		any(.grants[];.grant_id==$grant and .record.issue_key==$issue and (.record.scope_digest|length)==64
			and .record.policy.revision==.policy_revision and any(.record.names[];.name=="RUNTIME_LOGIN" and (.target_resources|index("acme-org/widgets"))!=null))
		and any(.calls[];.grant_id==$grant and .resolved_resource=="acme-org/widgets" and .on_target and .outcome=="forwarded")
		and any(.calls[];.grant_id==$grant and .resolved_resource=="acme-org/other" and .outcome=="refused" and .code=="TARGET_MISMATCH")' "$WORK_DIR/runtime-evidence.json" >/dev/null && echo 0 || echo 1)" \
		"scenario 7: the report preserves A's issue, scope, revision and target, its forwarded A call and refused B call" "projector exit=$code"
	assert "$(jq -e --arg grant "$RUNTIME_A_GRANT" '
		[.calls[]|select(.grant_id==$grant and .resolved_resource=="acme-org/widgets" and .outcome=="forwarded")|
		{name,decided_by,policy_revision,allow,class,target_kind,resolved_resource,on_target,outcome,code}] |
		length==2 and .[0]==.[1] and .[0].class=="none"' "$WORK_DIR/runtime-evidence.json" >/dev/null && echo 0 || echo 1)" \
		"negative control: a caller classification header changes no projected call field" "both calls retain the same broker classification"
	local receipts
	receipts="$(curl -fsS "$RUNTIME_RECORDS/receipts/google-api"; curl -fsS "$RUNTIME_RECORDS/receipts/microsoft"; curl -fsS "$RUNTIME_RECORDS/receipts/tailscale")"
	jq -s '[.[][]|.resources[]|{method:"GET",resource:.}]' <<<"$receipts" >"$WORK_DIR/runtime-other-receipts.json"
	jq -s '.[0]+[.[1][]|.resources[]|{method:"POST",resource:.}]|sort_by(.method,.resource)' \
		"$WORK_DIR/runtime-other-receipts.json" "$WORK_DIR/runtime-github-receipts.json" >"$WORK_DIR/runtime-receipts.json"
	jq '[.calls[]|select(.outcome=="forwarded")|{method:.allow.method,resource:.resolved_resource}]|sort_by(.method,.resource)' \
		"$WORK_DIR/runtime-evidence.json" >"$WORK_DIR/runtime-forwarded.json"
	assert "$(cmp -s "$WORK_DIR/runtime-forwarded.json" "$WORK_DIR/runtime-receipts.json" && echo 0 || echo 1)" \
		"scenario 7: forwarded calls equal independent receipts by count, method and resource" \
		"forwarded=$(jq length "$WORK_DIR/runtime-forwarded.json") receipts=$(jq length "$WORK_DIR/runtime-receipts.json")"
	jq '.scopes|=map(if .name=="RUNTIME_LOGIN" then .fingerprints=[("1"*64)] else . end)' "$WORK_DIR/runtime-classes.json" >"$WORK_DIR/wrong-classes.json"
	runtime_project "$WORK_DIR/runtime-calls.json" "$WORK_DIR/wrong-classes.json" "$archive" "$WORK_DIR/wrong-classes.report.json"
	code=$?
	assert "$([ "$code" = 1 ] && echo 0 || echo 1)" "negative control: another classified fingerprint produces a finding" "exit=$code"
	local control
	for control in call horizon; do
		if [ "$control" = call ]; then
			jq 'first(range(length) as $i|select(.[$i].jsonPayload.judge_evidence.seq>0 and .[$i].jsonPayload.judge_evidence.grant_id!=null)|del(.[$i]))' \
				"$WORK_DIR/runtime-calls.json" >"$WORK_DIR/missing-$control.json"
		else
			jq 'map(select(.jsonPayload.message!="audit export: horizon"))' "$WORK_DIR/runtime-calls.json" >"$WORK_DIR/missing-$control.json"
		fi
		runtime_project "$WORK_DIR/missing-$control.json" "$WORK_DIR/runtime-classes.json" "$archive" "$WORK_DIR/missing-$control.report.json"
		code=$?
		local gap_rule="missing seq"
		[ "$control" != horizon ] || gap_rule="no horizon line at or after to"
		assert "$([ "$code" = 2 ] && jq -e --arg rule "$gap_rule" 'any(.gaps[];.rule==$rule)' "$WORK_DIR/missing-$control.report.json" >/dev/null && echo 0 || echo 1)" \
			"negative control: a missing $control line makes evidence incomplete" "exit=$code gap=$gap_rule"
	done
	local last
	if ! last="$(runtime_last_window_index "$WORK_DIR/runtime-evidence.json" "$archive/listing.txt")"; then
		fail "negative control: the window has no listed last index to remove"
		return 1
	fi
	mv "$archive/${last#gs://judge-runtime/}" "$WORK_DIR/last-index"
	runtime_project "$WORK_DIR/runtime-calls.json" "$WORK_DIR/runtime-classes.json" "$archive" "$WORK_DIR/missing-index.report.json"
	code=$?
	mv "$WORK_DIR/last-index" "$archive/${last#gs://judge-runtime/}"
	assert "$([ "$code" = 2 ] && jq -e --arg key "${last#gs://judge-runtime/}" 'any(.gaps[];.rule=="object failed" and .key==$key and .kind=="incomplete")' "$WORK_DIR/missing-index.report.json" >/dev/null && echo 0 || echo 1)" \
		"negative control: the listed last index needed by the window is missing from the copy" "exit=$code gap=object failed kind=incomplete key=${last#gs://judge-runtime/}; index restored"
	pause_judge
	cancel_pending
	runtime_ask acme-org/widgets "$(run_reason)" RUNTIME_LOGIN
	runtime_judge_get "/v1/judge/held?record=$ASK_RECORD" | jq '.records[0]' >"$WORK_DIR/wrong-issue-held.json"
	code="$(runtime_verdict "$WORK_DIR/wrong-issue-held.json" grant 'ACME-1354: another open issue')"
	assert "$([ "$code" = 409 ] && jq -e '.code=="VERDICT_ISSUE_MISMATCH"' "$WORK_DIR/runtime-verdict.out" >/dev/null &&
		runtime_no_grant "$ASK_ID" && [ "$(judged_rows "$ASK_ID")" = 1 ] && [ "$(listed "$ASK_RECORD")" = yes ] && echo 0 || echo 1)" \
		"scenario 7: a wrong-issue verdict posted as judge hands over with no grant or grant audit row" "HTTP=$code"
	cancel_pending
	resume_judge
	RUNTIME_RAN+=" 7"
}

runtime_control_build() { # <control label>
	local label="$1" tree="$WORK_DIR/control-$1" file package
	mkdir -p "$tree"
	(cd "$ENVOY_DIR" && tar -cf - --exclude=./out --exclude=./dispatch-e2e --exclude=./node_modules --exclude='*/.lake' --exclude=./dev-proxy-stands .) | tar -xf - -C "$tree"
	case "$label" in
	issue)
		file=internal/cipher/judge/judge.go package=cipher-judge
		cat >"$WORK_DIR/control.patch" <<'PATCH'
--- a/internal/cipher/judge/judge.go
+++ b/internal/cipher/judge/judge.go
@@ -854 +854 @@
-	case issue.Status == doneStatus:
+	case false && issue.Status == doneStatus:
PATCH
		;;
	person)
		file=internal/cipher/judge/model.go package=cipher-judge
		cat >"$WORK_DIR/control.patch" <<'PATCH'
--- a/internal/cipher/judge/model.go
+++ b/internal/cipher/judge/model.go
@@ -321 +321,3 @@
-	case Deny, Person:
+	case Person:
+		answer.Verdict = Deny
+	case Deny:
PATCH
		;;
	target)
		file=internal/cipher/proxy/bound.go package=cipherd
		cat >"$WORK_DIR/control.patch" <<'PATCH'
--- a/internal/cipher/proxy/bound.go
+++ b/internal/cipher/proxy/bound.go
@@ -494 +494 @@
-	grant.Target = secret.Target
+	grant.Target = nil
PATCH
		;;
	digest|revision)
		file=internal/cipher/requests/machine_state.go package=cipherd
		local expression
		if [ "$label" = digest ]; then
			expression='false && who.scopeDigest != digest || who.posted != nil && who.posted.policyRevision != set.Head.Revision'
		else
			expression='who.scopeDigest != digest || false && who.posted != nil && who.posted.policyRevision != set.Head.Revision'
		fi
		cat >"$WORK_DIR/control.patch" <<PATCH
--- a/internal/cipher/requests/machine_state.go
+++ b/internal/cipher/requests/machine_state.go
@@ -3057 +3057 @@
-	if who.scopeDigest != digest || who.posted != nil && who.posted.policyRevision != set.Head.Revision {
+	if $expression {
PATCH
		;;
	verdict-issue)
		file=internal/cipher/requests/judge_verdict.go package=cipherd
		cat >"$WORK_DIR/control.patch" <<'PATCH'
--- a/internal/cipher/requests/judge_verdict.go
+++ b/internal/cipher/requests/judge_verdict.go
@@ -370 +370 @@
-		if want != "" && got == want {
+		if want != "" && got != "" {
PATCH
		;;
	esac
	if ! (cd "$tree" && patch --batch --fuzz=0 -p1 <"$WORK_DIR/control.patch") >"$WORK_DIR/control-$label.patch.out" 2>&1; then
		fail "negative control $label: the named source mutation did not apply"
		return 1
	fi
	mkdir -p "$WORK_DIR/build-rss/$label"
	(cd "$tree" && RUNTIME_BUILD_DIR="$WORK_DIR/build-rss/$label" GOWORK=off GOFLAGS=-p=1 GOMAXPROCS=1 GOMEMLIMIT=900MiB \
		go build -o "$WORK_DIR/control-$label.bin" "./cmd/$package") >"$WORK_DIR/control-$label.build.log" 2>&1
	local result=$?
	if [ "$result" != 0 ]; then
		fail "negative control $label: build failed, exit $result"
		return 1
	fi
	control "built $label once from a copied tree; changed $file; $(runtime_build_rss "$WORK_DIR/build-rss/$label/"*.rss)"
	rm -rf "$tree"
}

runtime_binary_controls() {
	local label code base_pid="${BROKER_PIDS[0]}" id before after tags b
	for label in issue person target digest revision verdict-issue; do
		runtime_control_build "$label" || continue
		if [ "$label" = issue ] || [ "$label" = person ]; then
			pause_judge
			EXTRA_JUDGE_BIN="$WORK_DIR/control-$label.bin"
			start_extra_judge "runtime-$label"
			EXTRA_JUDGE_BIN=""
			if [ "$label" = issue ]; then
				runtime_case control-issue '{"verdict":"person"}' "$AIRLOCK_JUDGE_TARGET" "$AIRLOCK_DISPATCH_DONE_ISSUE: runtime" "$AIRLOCK_JUDGED_SECRET"
				code=0
				runtime_handover control-issue 0 issue || code=$?
				control "FAIL (expected), scenario 3 done-issue model receipt: calls=${K10[control-issue_asked]} failed=${K10[control-issue_failed]}"
			else
				runtime_case control-person '{"verdict":"person"}' "$AIRLOCK_JUDGE_TARGET" "$(run_reason)" "$AIRLOCK_JUDGED_SECRET"
				code=0
				runtime_handover control-person 1 none || code=$?
				control "FAIL (expected), scenario 2 person handover: state=${K10[control-person_state]} verdict=${K10[control-person_verdict]}"
			fi
			assert "$([ "$code" != 0 ] && [ "${K10[control-${label}_asked]}" = 1 ] && echo 0 || echo 1)" \
				"negative control: $label mutant fails its original runtime assertion" "assertion exit=$code"
			kill "$EXTRA_JUDGE_PID"
			wait "$EXTRA_JUDGE_PID" 2>/dev/null || true
			resume_judge
			continue
		fi
		BROKER_PIDS[0]="$RUNTIME_BROKER_PID"
		EXTRA_BROKER_BIN="$WORK_DIR/control-$label.bin"
		start_extra_broker "runtime-$label"
		EXTRA_BROKER_BIN=""
		BROKER_PIDS[0]="$base_pid"
		front_backends "$EXTRA_API_ADDR" "$EXTRA_PROXY_ADDR"
		BROKER_LOGS+=("$EXTRA_LOG")
		await "control intermediate" 60 "$EXTRA_LOG" '"message":"proxy intermediate"' "$EXTRA_PID"
		runtime_restart_judge "runtime-control-$label"
		if [ "$label" = target ]; then
			RUNTIME_FROM="$(date -u +%Y-%m-%dT%H:%M:%SZ)"
			runtime_classification
			runtime_grant RUNTIME_LOGIN acme-org/widgets
			before="$(curl -fsS "$RUNTIME_RECORDS/receipts/github" | jq length)"
			b="$(runtime_proxy_call POST api.github.com "/repos/acme-org/other$RUNTIME_STATUS_PATH" "$PLACEHOLDER" '{"state":"success"}')"
			after="$(curl -fsS "$RUNTIME_RECORDS/receipts/github" | jq length)"
			control "FAIL (expected), scenario 5 B confinement: HTTP=$b upstream_receipts=$before->$after"
			assert "$([ "$b" = 201 ] && [ "$after" -eq "$((before+1))" ] && echo 0 || echo 1)" \
				"negative control: disabling target confinement forwards B successfully" "HTTP=$b independent_receipts=$after"
			local kind name target host path resource receipt_kind
			while IFS=$'\t' read -r kind name target host path resource; do
				case "$kind" in google) receipt_kind=google-api ;; azure) receipt_kind=microsoft ;; tailscale) receipt_kind=tailscale ;; esac
				if [ "$kind" = tailscale ]; then
					tags="$(jq -r --arg n "${STACK_SECRETS_PREFIX}runtime-tailscale" '.secrets[]|select(.name==$n)|.tags.guidance' "$AIRLOCK_MEMORY_SECRETS_FILE")"
					admit "$AIRLOCK_JUDGE_ADMITTED_FILE" "$name" "$tags"
				fi
				runtime_grant "$name" "$target"
				if [ "$kind" = azure ]; then runtime_exchange_azure; fi
				before="$(curl -fsS "$RUNTIME_RECORDS/receipts/$receipt_kind" | jq length)"
				b="$(runtime_proxy_call GET "$host" "${path/$resource/${resource%-a}-b}" "$PLACEHOLDER")"
				after="$(curl -fsS "$RUNTIME_RECORDS/receipts/$receipt_kind" | jq length)"
				control "FAIL (expected), scenario 5 $kind B confinement: HTTP=$b upstream_receipts=$before->$after"
				assert "$([ "$b" = 200 ] && [ "$after" -eq "$((before+1))" ] && echo 0 || echo 1)" \
					"negative control: disabling target confinement forwards $kind B successfully" "HTTP=$b independent_receipts=$after"
			done <"$WORK_DIR/runtime-target-rows.tsv"
			RUNTIME_TO="$(date -u +%Y-%m-%dT%H:%M:%SZ)"
			runtime_capture_evidence "$WORK_DIR/control-target-archive" "$WORK_DIR/control-target-calls.json"
			runtime_project "$WORK_DIR/control-target-calls.json" "$WORK_DIR/runtime-classes.json" "$WORK_DIR/control-target-archive" "$WORK_DIR/control-target.report.json"
			code=$?
			control "FAIL (expected), enforcement-disabled projector: exit=$code"
			assert "$([ "$code" = 1 ] && jq -e 'any(.findings[];.rule=="off its target" and .resource=="acme-org/other")' "$WORK_DIR/control-target.report.json" >/dev/null && echo 0 || echo 1)" \
				"negative control: the evidence projector finds the forwarded B call off target" "exit=$code"
		else
			pause_judge
			cancel_pending
			runtime_ask acme-org/widgets "$(run_reason)" RUNTIME_LOGIN
			id="$ASK_ID"
			runtime_judge_get "/v1/judge/held?record=$ASK_RECORD" | jq '.records[0]' >"$WORK_DIR/control-held.json"
			before="" after=""
			case "$label" in
			digest)
				broker_env_of "$RUNTIME_BROKER_PID"
				before="$(with_broker_env "$DEV_BROKER_DIR/bin/dev-airlock-stands" scope-digest --held "$WORK_DIR/control-held.json" --lifetime 300)"
				code="$(runtime_verdict "$WORK_DIR/control-held.json" grant "$AIRLOCK_DISPATCH_OPEN_ISSUE: runtime" "$before")"
				;;
			revision)
				tags="$(jq -c --arg n "${STACK_SECRETS_PREFIX}runtime-tailscale" '.secrets[]|select(.name==$n)|.tags' "$AIRLOCK_MEMORY_SECRETS_FILE")"
				set_fake_tags "${STACK_SECRETS_PREFIX}runtime-tailscale" "$(jq -c '.guidance+=" control"' <<<"$tags")"
				runtime_reread RUNTIME_TAILSCALE
				code="$(runtime_verdict "$WORK_DIR/control-held.json" grant "$AIRLOCK_DISPATCH_OPEN_ISSUE: runtime")"
				;;
			verdict-issue)
				code="$(runtime_verdict "$WORK_DIR/control-held.json" grant 'ACME-1354: another open issue')"
				;;
			esac
			after="$(psql_stack -c "select (select count(*) from grants where request_id='$id')+(select count(*) from audit where request_id='$id' and kind='request.granted')")"
			control "FAIL (expected), $label no-grant assertion: HTTP=$code grant_and_audit_rows=$after"
			assert "$([ "$code" = 200 ] && [ "$after" = 2 ] && echo 0 || echo 1)" \
				"negative control: $label mutant commits the verdict the head refuses" "HTTP=$code grant_and_audit_rows=$after"
			resume_judge
		fi
		cancel_pending
		front_backends "$RUNTIME_API_ADDR" "$RUNTIME_PROXY_ADDR"
		runtime_restart_judge "runtime-restored-$label"
		kill "$EXTRA_PID"
		wait "$EXTRA_PID" 2>/dev/null || true
	done
}

runtime_build_rss() {
	local line
	while IFS= read -r line; do
		case "$line" in
		*"Maximum resident set size"*|*"peak RSS"*) printf '%s\n' "$line" ;;
		esac
	done <"$1"
}

# runtime_go_wrapper writes the go that check_runtime puts first on PATH. A go build writes its
# peak RSS to $RUNTIME_BUILD_DIR/<package label>.rss and exits as the build did; any other go
# command is the real one. Without GNU time, the repository's go-cpu-exec.py runs the build as its
# child and records wait4's ru_maxrss: the same kind of peak GNU time prints, in KiB, of the
# largest single process of the build, not the sum of its processes.
runtime_go_wrapper() { # <bin directory>
	mkdir -p "$1"
	cat >"$1/go" <<'GO'
#!/usr/bin/env bash
if [ "${1:-}" != build ]; then exec "$RUNTIME_REAL_GO" "$@"; fi
label="${!#}"
label="${label#./}"
label="${label//\//_}"
if [ -x /usr/bin/time ]; then
  /usr/bin/time -v -o "$RUNTIME_BUILD_DIR/$label.rss" "$RUNTIME_REAL_GO" "$@"
  status=$?
else
  rows="$(mktemp -d "$RUNTIME_BUILD_DIR/.rows.XXXXXX")"
  GO_CPU_DIR="$rows" python3 "$RUNTIME_GO_CPU_EXEC" "$RUNTIME_REAL_GO" "$@"
  status=$?
  jq -rs --arg label "$label" 'if length == 1 then .[0] |
    "peak RSS of go build \($label) (go \(.args | join(" "))): \(.maxrss_kib) KiB, wait4 ru_maxrss of its largest single process, as GNU time reports; exit=\(.exit // "signal \(.signal)")"
    else "peak RSS unavailable: go-cpu-exec.py recorded \(length) rows for go build \($label)" end' \
    "$rows"/*.json >"$RUNTIME_BUILD_DIR/$label.rss" 2>/dev/null ||
    printf 'peak RSS unavailable: go-cpu-exec.py recorded no row for go build %s\n' "$label" >"$RUNTIME_BUILD_DIR/$label.rss"
  rm -rf "$rows"
fi
printf 'runtime build %s: exit=%s\n' "$label" "$status" >&2
cat "$RUNTIME_BUILD_DIR/$label.rss" >&2
exit "$status"
GO
	chmod +x "$1/go"
}

check_runtime() {
	expect "compiled processes pass reachable runtime scenarios 1, 2, 3, 5, 6 and 7 and their causal controls"
	expect "scenario 4 and its reserved rows, and candidate-profile replay, remain held on narrowed-profile work; this run is not a complete c-runtime pass"
	export GOFLAGS=-p=1 GOMAXPROCS=1 GOMEMLIMIT=900MiB
	export RUNTIME_REAL_GO="$(command -v go)" RUNTIME_BUILD_DIR="$WORK_DIR/build-rss"
	export RUNTIME_GO_CPU_EXEC="$ENVOY_DIR/../../.github/scripts/go-cpu-exec.py"
	mkdir -p "$RUNTIME_BUILD_DIR"
	runtime_go_wrapper "$WORK_DIR/build-bin"
	export PATH="$WORK_DIR/build-bin:$PATH"
	start_stack --one-broker --audit-export
	RUNTIME_STACK_JUDGE_PID="$AIRLOCK_JUDGE_PID"
	local rss
	for rss in "$WORK_DIR/build-rss/"*.rss; do observe "build ${rss##*/}: $(runtime_build_rss "$rss")"; done
	stack_facts
	runtime_record_policy_head
	RUNTIME_RAN=""
	runtime_scenario1
	runtime_scenario2
	runtime_scenario3
	runtime_scenario5
	runtime_scenario6
	runtime_scenario7
	runtime_binary_controls
	assert "$(runtime_complete "$RUNTIME_SCENARIOS" "$RUNTIME_RAN" && echo 0 || echo 1)" \
		"every reachable runtime scenario ran" "required=$RUNTIME_SCENARIOS ran=$RUNTIME_RAN"
	observe "HELD: scenario 4 and RESERVED_ROWS=$RESERVED_ROWS; c-runtime is not recorded as passed"
	stop_stack
}

# The reachable matrix is separate from the held reserved-route matrix.
RUNTIME_SCENARIOS="1 2 3 5 6 7"
RESERVED_ROWS="reserved-protected-approval reserved-access-change reserved-owner-message reserved-dispatch-decision"

runtime_complete() { # <required members> <observed members>
	local member
	for member in $1; do
		case " $2 " in
		*" $member "*) ;;
		*) printf 'missing runtime matrix member: %s\n' "$member" >&2; return 1 ;;
		esac
	done
}

###############################################################################################

# From here on a step that answers non-zero is a property that did not pass, not the end of the
# run: a check must report every one of its properties, and a refused request, a command that
# exited 1 and a grep that found nothing are all ordinary answers a step reads. Everything the
# run needs before this point - its arguments, its work directory and its stack - is still under
# set -e, and await ends the run itself when a stack does not come up.
set +e

case "$CHECK_ID" in
k10) check_k10 ;;
k10b) check_k10b ;;
k10c) check_k10c ;;
k10d) check_k10d ;;
k10e) check_k10e ;;
k10f) check_k10f ;;
k10g) check_k10g ;;
k43) check_k43 ;;
k8j) check_k8j ;;
runtime) check_runtime ;;
esac

policy_stale_decisions
report
