#!/usr/bin/env bash
# packages/envoy/scripts/judge-check.sh
#
# Runs one before_merge check of the model judge and judge-tier verification documents end to
# end and says whether it passed, so that the implementer and the tester run the same command and
# read the same evidence. It is scripts/airlock-check.sh for the judge's checks - k10, k10b, k10c,
# k10d, k10e, k10f, k10g, k43 and k8j, here - and the judge tier's a1-a6 and b1-b5, in
# lib/judge-check-tier.sh and lib/judge-check-keys.sh, and copies that script's shape: the same
# stack, the same helpers, the same result block.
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
# Four things this stack measured shape how the checks below are driven, and each is said
# again in the result block of the check it touches:
#
#   - Each judge-tier key has guidance and a duration cap. k10d lowers its max-grant to 5m,
#     then restores 15m, and has every broker reread it. A check whose control needs another
#     broker starts one on the stack's database, stand-ins and certificate authority,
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
#   - A per-key grant's parent decided_by is broker:aggregate. Its authority comes from each
#     key's content-addressed scoped record and actor, not that summary or grants.approver.
#   - Controls copy this module and change only the guard they exercise. k10 disables the one
#     tier-eligibility read; k10g removes the admin judge-tier loader guard and the Admin arm
#     of PersonApprovesEveryRelease; k43 feeds one shared model answer through normal keyed
#     persistence. Missing seams and build failures are UNKNOWN, never successful controls.
#
# Usage: packages/envoy/scripts/judge-check.sh <id> [--keep-stack]
#        <id> is a1, a2, a3, a4, a5, a6, b1, b2, b3, b4, b5, k10, k10b, k10c, k10d, k10e, k10f,
#        k10g, k43 (one judge key's guidance cannot decide another key) or k8j, the judge half of
#        the proxy's check k8 (judge-tier guidance and cap validation at policy load). --keep-stack
#        leaves the stack and the work directory up for a person to look at a failure with (for b3,
#        retains an actionable two-owner partial-handover case and prints its approval URL). --help
#        prints this usage. A usage error exits 2.
#
# Needs bash, curl, git (a1's source audit), jq, go, perl and psql. DEV_BROKER_POSTGRES_URL is
# passed to dev-airlock.sh as it is, so a pod with no container runtime names its test server
# there. k10b needs no stack and takes seconds; every other check starts one stack (k10 starts two)
# and takes a few minutes. A DEV_BROKER_BINARIES bundle, which dev-broker.sh copies in place of
# its six builds, is taken only when this tree built every binary of it
# (stack_binaries_from_this_tree); a bundle of another tree is refused with 2 before anything
# starts.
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
# start_extra_broker and logged_addr.
CHECK_NAME=judge-check
# shellcheck source-path=SCRIPTDIR source=lib/check-stack.sh
. "$SCRIPT_DIR/lib/check-stack.sh"
# shellcheck source-path=SCRIPTDIR source=lib/judge-check-controls.sh
. "$SCRIPT_DIR/lib/judge-check-controls.sh"
# shellcheck source-path=SCRIPTDIR source=lib/judge-check-tier.sh
. "$SCRIPT_DIR/lib/judge-check-tier.sh"
# shellcheck source-path=SCRIPTDIR source=lib/judge-check-keys.sh
. "$SCRIPT_DIR/lib/judge-check-keys.sh"

usage() {
	cat <<'EOF'
usage: judge-check.sh <id> [--keep-stack]

Runs one before_merge check of the model judge and judge-tier verification documents and prints,
for each property the check's outcome sentence names, what it expected beside what it got.

  <id>           a1, a2, a3, a4, a5, a6, b1, b2, b3, b4, b5, k10, k10b, k10c, k10d, k10e, k10f,
                 k10g, k43 or k8j (the judge half of the proxy's k8)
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
a1 | a2 | a3 | a4 | a5 | a6 | b1 | b2 | b3 | b4 | b5 | k10 | k10b | k10c | k10d | k10e | k10f | k10g | k43 | k8j) ;;
*)
	echo "judge-check: $CHECK_ID is no check of this script; it holds a1-a6, b1-b5, k10, k10b, k10c, k10d, k10e, k10f, k10g, k43 and k8j" >&2
	usage >&2
	exit 2
	;;
esac

# stack_binaries_from_this_tree refuses a DEV_BROKER_BINARIES bundle that the tree under test did
# not build, so that no check runs brokers or clients of another tree. Go writes into each binary
# the build ID of its main package's compiled archive (the middle two of the four parts `go tool
# buildid` prints: the action ID and the content ID of main.a), and `go list -export` answers that
# ID for the package as this tree compiles it now - its sources and every dependency's, the
# toolchain and the build settings - out of the build cache, linking nothing. A binary whose ID is
# another, or whose ID or package cannot be read, is refused, naming the binary and both IDs. The
# six entries are dev-broker.sh's BINARY_ENTRIES: <binary>=<command directory under cmd/>.
stack_binaries_from_this_tree() {
	[ -n "${DEV_BROKER_BINARIES:-}" ] || return 0
	local entry bin pkg have want refused=0
	for entry in broker=cipherd dev-oidc-issuer=dev-oidc-issuer dev-airlock-stands=dev-proxy-stands \
		agent-secrets=cipher agent-secrets-helper=cipher-helper agent-secrets-devrelay=cipher-devrelay; do
		bin="$DEV_BROKER_BINARIES/${entry%%=*}"
		pkg="./cmd/${entry#*=}"
		have="$(go tool buildid "$bin" 2>/dev/null)" || have=""
		[[ "$have" == */*/*/* ]] && have="$(cut -d/ -f2,3 <<<"$have")" || have=""
		want="$(cd "$ENVOY_DIR" && go list -export -f '{{.BuildID}}' "$pkg" 2>/dev/null)" || want=""
		if [ -z "$want" ]; then
			echo "judge-check: refused: go list -export answered no build ID for $pkg in $ENVOY_DIR, so $bin cannot be tied to this tree" >&2
			refused=1
		elif [ "$have" != "$want" ]; then
			echo "judge-check: refused: $bin was not built from this tree: its main package's build ID is '${have:-unreadable}', and $pkg in $ENVOY_DIR builds '$want'" >&2
			refused=1
		fi
	done
	if [ "$refused" != 0 ]; then
		echo "judge-check: build DEV_BROKER_BINARIES again from this tree, or unset it so that dev-broker.sh builds the six" >&2
		exit 2
	fi
}
if [ "$CHECK_ID" != k10b ]; then stack_binaries_from_this_tree; fi

WORK_DIR="$(mktemp -d "${TMPDIR:-/tmp}/judge-check-$CHECK_ID.XXXXXX")"
STACK_LOG="$WORK_DIR/stack.log"
STACK_PID=""
EXTRA_BROKER_PIDS=()

# kill_extra_brokers stops every broker this run started of its own, the ones start_extra_broker
# left in EXTRA_BROKER_PIDS, and waits for each to go. Both the EXIT trap and stop_stack do it,
# and they must do it the same way: a broker of this script's still holding a connection to the
# stack's database keeps dev-airlock.sh's own cleanup from dropping it.
kill_extra_brokers() {
	local pid
	for pid in "${EXTRA_BROKER_PIDS[@]+"${EXTRA_BROKER_PIDS[@]}"}"; do
		if [ -n "$pid" ] && kill -0 "$pid" 2>/dev/null; then
			kill "$pid" 2>/dev/null || true
			wait "$pid" 2>/dev/null || true
		fi
	done
}

cleanup() {
	kill -CONT "${BROKER_PIDS[@]+"${BROKER_PIDS[@]}"}" 2>/dev/null || true
	kill_extra_brokers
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

# step runs one step a property rests on - a reread, a set of tags, a request, a release, a write
# a case makes by hand - and answers its status. A step that fails is its own FAIL line, naming
# the step, so that no property passes over a step that did not happen; the caller also counts it
# against the property it was for. A command whose failure is the outcome a case reads is not a
# step: the case reads that outcome itself.
step() { # <what the step is> <command> [argument...]
	local what="$1" rc=0
	shift
	"$@" || rc=$?
	if [ "$rc" != 0 ]; then fail "the step \"$what\" did not happen (exit $rc)"; fi
	return "$rc"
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
		echo "check $CHECK_ID: passed"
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

# NO_JUDGE_ENV is what starts a broker with no judge: every setting the judge's model and Dispatch
# reads come from, emptied.
NO_JUDGE_ENV=(BROKER_JUDGE_MODEL_URL= BROKER_JUDGE_MODEL= BROKER_JUDGE_MODEL_AUDIENCE=
	BROKER_JUDGE_DISPATCH_URL= BROKER_JUDGE_DISPATCH_TOKEN_FILE= BROKER_JUDGE_MODEL_PROTOCOL=)

# stack_facts reads the one setting the memory store needs and that the banner does not name: the
# namespace prefix the brokers serve, read from their own /v1/settings route.
stack_facts() {
	local settings
	settings="$(curl -sS "$AGENT_SECRETS_URL/v1/settings")"
	STACK_SECRETS_PREFIX="$(printf '%s' "$settings" | jq -r .secrets_prefix)"
}

psql_stack() { pg_url_run "$STACK_DB_URL" psql -Atq -v ON_ERROR_STOP=1 "$@"; }

# records is what one stand-in recorded (GET <records URL>/records/<stand>), and fails where the
# route did not answer 200, so that no reader takes an error body, or no answer, for its records.
# A stand-in that was sent nothing answers null.
records() { curl -fsS "$AIRLOCK_RECORDS_URL/records/$1"; }

# records_count is how many requests one stand-in recorded, 0 for its null. It fails, answering
# nothing, where the records route did not answer 200 with a JSON array or null: two reads that
# failed would each be empty, and the calls counted between them would read as 0, a "no model
# call" that nothing proved.
records_count() { # <stand>
	(
		set -o pipefail
		records "$1" | jq -e 'if type == "array" then length elif . == null then 0
			else error("the records route answered no array") end' 2>/dev/null
	)
}

# records_since is how many requests one stand-in recorded since <mark>, a count records_count
# answered before them, and "unread" where that mark or this read is no count, so that a property
# read from it fails rather than read 0 off two reads that failed.
records_since() { # <stand> <mark>
	local now
	now="$(records_count "$1")" || now=""
	if [[ "$2" =~ ^[0-9]+$ && "$now" =~ ^[0-9]+$ ]]; then echo "$((now - $2))"; else echo unread; fi
}

# reread_all makes every broker read one secret's name again, which is what a change to the memory
# store waits on. Each call is signed by this stack's session, one proof a broker (a proof is
# single-use), so each broker answers once its own reread is done; a call with no proof is
# answered at once, before the store is read, and the next check would race it. A broker that is
# down is passed over quietly (curl's 000): a check that stopped one on purpose (k10) still rereads
# on the one that is up, and curl's own line would land in the middle of a result block. Any other
# answer but 200, a signing failure, or no broker answering 200 at all is a failed check (fail),
# and it returns 1 so the step stops rather than read a broker that did not reread. Each broker's
# reread is reread_addr's, which retries a 429 as the broker's Retry-After asks.
reread_all() { # <name>
	local addr reread=0
	for addr in "${BROKER_API_ADDRS[@]}"; do
		reread_addr "$addr" "$1" || :
		case "$REREAD_CODE" in
		"")
			fail "the stack's session could not sign the reread of $1"
			return 1
			;;
		200) reread=$((reread + 1)) ;;
		000) ;;
		*)
			fail "the broker at $addr answered the reread of $1 $REREAD_CODE, not 200"
			return 1
			;;
		esac
	done
	if [ "$reread" = 0 ]; then
		fail "no broker answered the reread of $1"
		return 1
	fi
}

# set_fake_tags replaces one secret's tags in the stack's memory store, and upsert_fake_secret
# (lib/judge-check-controls.sh) adds or replaces a whole secret. They are how a check gets a name
# the stack does not hold, or moves the policy version, without writing a profiles file of its own.
# set_fake_tags fails, and leaves the store as it was, for a name the store does not hold or tags
# that are no JSON object.
set_fake_tags() { # <store name> <tags json>
	local tmp="$WORK_DIR/memory-secrets.json"
	if ! jq -e --arg name "$1" --argjson tags "$2" '
		if ($tags | type) == "object" and any(.secrets[]; .name == $name)
		then .secrets = [.secrets[] | if .name == $name then .tags = $tags else . end]
		else error("no secret \($name) to retag") end' \
		"$AIRLOCK_MEMORY_SECRETS_FILE" >"$tmp"; then
		rm -f "$tmp"
		return 1
	fi
	cat "$tmp" >"$AIRLOCK_MEMORY_SECRETS_FILE"
	rm -f "$tmp"
}

# stored_value is what the memory store holds for one name, read straight out of the file so a
# comparison is against the store and not against a string this script carries.
stored_value() { jq -r --arg n "$1" '.secrets[] | select(.name == $n) | .value' "$AIRLOCK_MEMORY_SECRETS_FILE"; }

# --- Talking to the brokers --------------------------------------------------------------------

# model_answers passes the caller's JSON through unchanged. Ordinary structured answers name
# purpose explicitly; raw text is never repaired, so missing-purpose and malformed replies remain
# invalid. A delay may hold any answer past the judge's 20-second model bound.
model_answers() { # <json body>
	curl -sS -o /dev/null -X POST -H 'Content-Type: application/json' --data "$1" "$AIRLOCK_MODEL_ANSWER_URL"
}

# ask asks for one grant as the CLI does, leaving the raw answer in ASK_JSON and the request's
# id, state and grant in three variables. It never fails the run: a refused request is an
# ordinary answer a case reads.
ask() { # <ttl, or "" for none> <reason> <name>...
	local ttl="$1" reason="$2"
	shift 2
	local args=(request "$@" --reason "$reason" --json)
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
# guidance asks to be one of its own check runs, naming the open issue the run is for. No reason
# has to cite anything for the judge to decide it; the issue it names is data the judge shows the
# model.
run_reason() {
	printf 'the stack check run k10 reaches s.airlock.test for %s' "$AIRLOCK_DISPATCH_OPEN_ISSUE"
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

# model_user_of is the user message of the last call the model stand-in recorded whose keys list
# names <key name> alone, as the one JSON object the judge sent (judge.Data: keys, reason, issue,
# ask), and fails, answering nothing, where no recorded call decides that key or the records could
# not be read. A reason carries whatever text its agent signed, so what the broker read and showed
# the model is read off the object and never off the text of the body.
model_user_of() { # <key name>
	(
		set -o pipefail
		records model | jq -ce --arg k "$1" '
			[(. // [])[] | .body // "" | fromjson? | .messages[]? | select(.role == "user") | .content |
				(if type == "string" then . else map(.text // "") | join("") end) | fromjson? |
				select(type == "object" and [.keys[]?.name] == [$k])] | last' 2>/dev/null
	)
}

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

# Parent summary actors and deciding key actors are separate facts for an aggregate.
request_state() { agent-secrets status "$1" --json 2>/dev/null | jq -r '.state // ""'; }
request_parent_decider() { psql_stack -c "select coalesce(decided_by,'') from requests where id='$1'"; }
request_decider() { # <request id> [key name]
	psql_stack -c "select case when r.decision_mode='per-key' then
	  coalesce((select string_agg(actor,',' order by actor) from
	    (select distinct e.actor from request_secrets s join credential_request_events e on e.record_id=s.decision_record_id
	      where s.request_id=r.id and s.decision='approval' and e.event in ('approved','denied')
	      and ('${2:-}'='' or s.name='${2:-}')) actors),'')
	  else coalesce(r.decided_by,'') end from requests r where r.id='$1'"
}
request_grant() { agent-secrets status "$1" --json 2>/dev/null | jq -r '.grant_id // ""'; }
request_detail() { agent-secrets status "$1" --json 2>/dev/null | jq -r '.detail // ""'; }

# listed answers "yes" when GET /v1/pending — the broker's page and every Dispatch Inbox, which
# relays it — lists a record for the stack's approver, and "no" when it does not. A record the
# judge holds (judge_until ahead, a request for judge keys alone) is held off it. listed_for reads
# the list of another approver. Either answers yes or no only from a pending list it read: an
# answer of the route that holds no list (an error body, a refusal, no answer at all) is
# "unread", which no caller's "yes" or "no" matches, so a property read from it fails.
listed() { # <record id>
	listed_for "$AIRLOCK_APPROVER" "$1"
}

listed_for() { # <approver email> <record id>
	local body
	body="$(account_get "/v1/pending?approver=$1")" || body=""
	jq -r --arg r "$2" 'if type == "object" and (.pending | type) == "array"
		then (if any(.pending[]; .record_id == $r) then "yes" else "no" end)
		else "unread" end' <<<"${body:-null}" 2>/dev/null || echo unread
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
# PROXY_PASSWORD and its placeholder in PLACEHOLDER. Neither ever reaches the output. It fails
# when the release answered no proxy password or no placeholder for the name.
release() { # <grant id> <name>
	local url proof RELEASE_JSON
	url="$AGENT_SECRETS_URL/v1/grants/$1/values"
	proof="$(agent-secrets sign --method POST --url "$url")"
	RELEASE_JSON="$(curl -sS -X POST -H "Proof: $proof" "$url")"
	PLACEHOLDER="$(printf '%s' "$RELEASE_JSON" | jq -r --arg n "$2" '.airlock.names[$n].value // ""' 2>/dev/null)"
	PROXY_PASSWORD="$(printf '%s' "$RELEASE_JSON" | jq -r '.airlock.proxy_password // ""' 2>/dev/null)"
	[ -n "$PLACEHOLDER" ] && [ -n "$PROXY_PASSWORD" ]
}

# proxy_for is the proxy URL of one proxy password at one address, credential and all. It is
# never printed, and never a command's argument, which every process of the pod reads in
# /proc/<pid>/cmdline: curl reads it from the config proxy_config writes, on a <(…) path.
proxy_for() { printf 'http://agent-secrets:%s@%s' "$1" "$2"; }

# proxy_config is a curl config naming proxy_for's URL as the proxy, for
# `curl -K <(proxy_config …)`. The password is a placeholder, of letters, digits and hyphens, so
# the quoted value needs no escape.
proxy_config() { printf 'proxy = "%s"\n' "$(proxy_for "$1" "$2")"; }

# call_s makes one call to S through the proxy with the password and header value the caller
# names, leaving the status in CALL_STATUS and the answer's body in CALL_BODY.
#
# The status has to be read two ways, because the proxy refuses a call at two moments. A grant
# the connection read refuses (revoked, expired, holding no name this session may have) is
# refused at the CONNECT, and curl answers no HTTP code at all for that - it reports the
# proxy's code in its own words and gives up - while a grant the full release checks refuse
# (the approval chain, the policy re-read) is refused inside the tunnel, as an ordinary
# response with a body. So both are read, and a status this cannot name is reported whole.
call_s() { # <proxy password> <header value>
	local CALL_OUT
	# curl writes no body for a refused CONNECT, so no earlier call's answer may stand in.
	: >"$WORK_DIR/call.out"
	CALL_OUT="$(printf 'Authorization: Bearer %s' "$2" | curl -sS -o "$WORK_DIR/call.out" -w 'http_code=%{http_code}' --noproxy '' \
		--cacert "$AIRLOCK_CA_CERT_FILE" -K <(proxy_config "$1" "$PROXY_ADDR") \
		-H @- "$AIRLOCK_S_URL/ok" 2>&1 | tr '\n' ' ')"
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

# Each request.judged row belongs to one key attempt. Readers may select a key explicitly;
# multi-key summaries retain every row instead of treating the last completion as the request.
judged_rows() { psql_stack -c "select count(*) from audit where kind='request.judged' and request_id='$1' and ('${2:-}'='' or detail->>'key'='${2:-}')"; }
judged_details() { psql_stack -c "select coalesce(jsonb_agg(detail order by detail->>'key',id),'[]'::jsonb)::text from audit where kind='request.judged' and request_id='$1'"; }
judged_detail() { psql_stack -c "select detail::text from audit where kind='request.judged' and request_id='$1' and ('${2:-}'='' or detail->>'key'='${2:-}') order by id desc limit 1"; }
judged_actor() { psql_stack -c "select actor from audit where kind='request.judged' and request_id='$1' and ('${2:-}'='' or detail->>'key'='${2:-}') order by id desc limit 1"; }

judged_summary() { # <request id>
	judged_details "$1" | jq -r '
		if length == 0 then "no request.judged row" else
		map("key=" + (.key // "") + " purpose=" + (.purpose // "") +
		  " checks=" + ([.checks[]? | .check + "=" + (.passed|tostring)] | join(",")) +
		  " model=" + (.model // "") + " asked=" + ((.asked // false)|tostring) +
		  " verdict=" + (.verdict // "") + " result=" + (.key_result // "") +
		  " reason=" + (.reason // "") + " error=" + (.error // "")) | join("; ") end'
}

# judged_failed_check is the name of the check a judged row's run ended at: the first it recorded
# as failed for good, else the first it recorded as failed, and "none" for a row whose checks all
# passed.
judged_failed_check() { # <request id>
	local detail
	detail="$(judged_detail "$1")"
	[ -n "$detail" ] || { echo "no-row"; return; }
	printf '%s' "$detail" | jq -r '([.checks[] | select((.passed | not) and (.final // false)) | .check] + [.checks[] | select(.passed | not) | .check] | first) // "none"'
}

judged_field() { # <request id> <jq path>
	local detail
	detail="$(judged_detail "$1")"
	[ -n "$detail" ] || { echo ""; return; }
	printf '%s' "$detail" | jq -r "$2 // \"\""
}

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

# post_decision POSTs one decision of a record, approve unless it names deny, from the broker's own
# origin with the token fields of a page the person was shown, and answers the HTTP status. A 503
# that is the page's POLICY_STALE answer - the broker process that served the POST is behind the
# committed policy revision after its one catch-up load, and decided nothing more - answers
# "503 POLICY_STALE" and appends the record to policy-stale, which fails the run naming it
# (policy_stale_decisions). The decision is posted once and never again: a retry that a replica at
# the head answered would hide the stale replica the run surfaced.
post_decision() { # <record id> <token fields> [approve|deny]
	local code decision="${3:-approve}"
	code="$(curl -sS -o "$WORK_DIR/decide.out" -w '%{http_code}' -X POST -H "Cookie: $SIGNED_IN_COOKIE" \
		-H "Origin: $AGENT_SECRETS_URL" -H 'Content-Type: application/x-www-form-urlencoded' \
		--data "$2&record=$1&decision=$decision" "$AGENT_SECRETS_URL/approve")"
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

# Forge authority only in this stack's disposable database. The signed parent is the broker's.
# Legacy cases append its v1 event. Per-key cases append canonical v2 scoped records and an
# aggregate, keeping the parent, each frozen binding and each actor reference consistent.
# Positive controls release through each forged format, so a malformed record cannot pass.
forge_judged_approval() { # <request id> <record id> <name bound to S>
	local request="$1" record="$2" name="$3" hash mode sql="$WORK_DIR/forge.sql"
	FORGED_GRANT="$(new_uuid)"
	FORGED_PLACEHOLDER="agent-secrets-placeholder-$(od -An -tx1 -N24 /dev/urandom | tr -d ' \n')"
	hash="$(printf '%s' "$FORGED_PLACEHOLDER" | sha256sum | cut -d' ' -f1)"
	mode="$(psql_stack -c "select decision_mode from requests where id='$request' and state='pending'")"
	printf 'begin;\n' >"$sql"
	if [ "$mode" = per-key ]; then
		local parent payload canonical id encoded key refs='[]' automatic aggregate
		parent="$(psql_stack -c "select substring(body from length(E'agent-secrets-record/v2\n')+1) from credential_requests where id='$record'")"
		jq -e '.mode == "request" and (.request.keys | length > 0)' <<<"$parent" >/dev/null || return 1
		# Bypass immutable projections in the fixture, never format constraints. A rollback
		# restores the trigger too if any forged row is invalid.
		printf 'alter table request_secrets disable trigger request_secrets_key_facts_unchanged;\n' >>"$sql"
		while IFS= read -r payload; do
			key="$(jq -r .scoped.name <<<"$payload")"
			canonical="$(printf 'agent-secrets-record/v2\n%s' "$payload")"
			id="$(printf '%s\n' "$canonical" | sha256sum | cut -d' ' -f1)"
			encoded="$(printf '%s\n' "$canonical" | base64 | tr -d '\n')"
			refs="$(jq -c --arg n "$key" --arg r "$id" '. + [{name:$n,record_id:$r}]' <<<"$refs")"
			cat >>"$sql" <<-SQL
				insert into credential_requests (id,body,kind,approver,enrollment_id,expires_at)
				  select '$id',convert_from(decode('$encoded','base64'),'UTF8'),'agent_secret',
				    s.key_approver,r.enrollment_id,c.expires_at from requests r
				    join credential_requests c on c.id=r.record_id join request_secrets s on s.request_id=r.id
				    where r.id='$request' and s.name='$key';
				insert into credential_request_events (record_id,event,actor) values ('$id','approved','$JUDGE_ACTOR');
				update request_secrets set key_controller='judge',key_result='granted',key_actor='$JUDGE_ACTOR',
				  key_decided_at=now(),decision_record_id='$id',judge_model='$AIRLOCK_JUDGE_MODEL',
				  judge_verdict='grant',judge_purpose='ordinary',judge_error=null,
				  handed_over_at=null,handover_reason=null,
				  key_scope_digest=model_scope_digest,key_policy_revision=model_policy_revision
				  where request_id='$request' and name='$key';
			SQL
		done < <(jq -c --arg parent "$record" '.request as $r | $r.keys[] | select(.decision=="approval") |
			{mode:"scoped-key",scoped:{request:$r.request,parent:$parent,name:.name,approver:.approver,
			  lifetime_seconds:$r.lifetime_seconds,authority:.authority}}' <<<"$parent")
		automatic="$(jq -c '[.request.keys[] | select(.decision=="automatic") | {name,authority}] | if length==0 then null else . end' <<<"$parent")"
		payload="$(jq -c --arg p "$record" --argjson refs "$refs" --argjson auto "$automatic" '
			{mode:"aggregate",aggregate:{request:.request.request,parent:$p,approver:"broker:per-key",
			  lifetime_seconds:.request.lifetime_seconds,keys:$refs,automatic:$auto}}' <<<"$parent")"
		canonical="$(printf 'agent-secrets-record/v2\n%s' "$payload")"
		aggregate="$(printf '%s\n' "$canonical" | sha256sum | cut -d' ' -f1)"
		encoded="$(printf '%s\n' "$canonical" | base64 | tr -d '\n')"
		cat >>"$sql" <<-SQL
			alter table request_secrets enable trigger request_secrets_key_facts_unchanged;
			insert into credential_requests (id,body,kind,approver,enrollment_id,expires_at)
			  select '$aggregate',convert_from(decode('$encoded','base64'),'UTF8'),'agent_secret',
			    'broker:per-key',enrollment_id,expires_at from credential_requests where id='$record';
			insert into credential_request_events (record_id,event,actor)
			  values ('$aggregate','approved','broker:aggregate'),('$record','approved','broker:aggregate');
			update requests set state='granted',aggregate_record_id='$aggregate',decided_at=now(),
			  decided_by='broker:aggregate' where id='$request';
		SQL
	elif [ "$mode" = legacy ]; then
		cat >>"$sql" <<-SQL
			insert into credential_request_events (record_id,event,actor) values ('$record','approved','$JUDGE_ACTOR');
			update requests set state='granted',decided_at=now(),decided_by='$JUDGE_ACTOR',
			  pending_expires_at=null where id='$request';
		SQL
	else
		fail "the forgery needs an existing pending legacy or per-key request, not '$mode'"
		return 1
	fi
	cat >>"$sql" <<-SQL
		insert into grants (id,request_id,enrollment_id,approver,expires_at)
		  select '$FORGED_GRANT',r.id,r.enrollment_id,c.approver,now()+make_interval(secs=>r.lifetime_seconds)
		  from requests r join credential_requests c on c.id=r.record_id where r.id='$request';
		insert into airlock_placeholders (placeholder_sha256,placeholder,grant_id,name,slot,expires_at)
		  select '$hash','$FORGED_PLACEHOLDER','$FORGED_GRANT','$name','value',expires_at from grants where id='$FORGED_GRANT';
		commit;
	SQL
	psql_stack -f "$sql" >/dev/null || { fail "the $mode authority forgery did not apply"; return 1; }
}

# forge_premigration_fixture writes b1's pre-change rows into a database URL that holds the schema
# up to migration 0059, and fails when psql refuses any of them: a granted ordinary person
# request, a granted judged request (a historical legacy judge grant, for the decision_record_id
# backfill) and a pending judge request with one approval key and one automatic companion. This
# script writes the records' tables, so this is where b1's fixture rows of them are written.
forge_premigration_fixture() { # <db url> <enrollment id> <ordinary request> <ordinary record> <ordinary grant> <judged request> <judged record> <pending request> <pending record>
	local url="$1" enr_id="$2" ord_req="$3" ord_rec="$4" ord_grant="$5" jg_req="$6" jg_rec="$7" jp_req="$8" jp_rec="$9"
	local ord_body='agent-secrets-record/v1
{"approver":"approver@example.test","request":"ordinary-signed-request"}'
	local jg_body='agent-secrets-record/v1
{"approver":"approver@example.test","request":"judged-signed-request"}'
	local jp_body='agent-secrets-record/v1
{"approver":"approver@example.test","request":"pending-judge-signed-request"}'
	pg_url_run "$url" psql -q -v ON_ERROR_STOP=1 <<SQL
insert into launcher_credentials (id, operator, host, key_thumbprint, public_jwk, expires_at)
  values ('00000000-0000-4000-8000-0000000000b1', 'approver@example.test', 'b1-host', 'b1-launcher-key', '{}', now() + interval '1 day');
insert into enrollments (id, kind, runtime_id, operator, thumbprint, launcher_credential_id, lease_expires_at)
  values ('$enr_id', 'session', 'b1-box', 'approver@example.test', 'b1-thumbprint',
          '00000000-0000-4000-8000-0000000000b1', now() + interval '1 hour');

-- 1. Granted ordinary person request.
insert into credential_requests (id, body, kind, approver, enrollment_id, expires_at)
  values ('$ord_rec', '$ord_body', 'agent_secret', 'approver@example.test', '$enr_id', now() + interval '12 hours');
insert into credential_request_events (record_id, event, actor, login)
  values ('$ord_rec', 'approved', 'human:approver@example.test', 'approver@example.test');
insert into requests (id, enrollment_id, reason, state, allowed_approver, rules_version, lifetime_seconds, record_id, decided_at, decided_by)
  values ('$ord_req', '$enr_id', 'ordinary work', 'granted', 'approver@example.test', 'v1', 900, '$ord_rec', now(), 'human:approver@example.test');
insert into request_secrets (request_id, name, decision, source)
  values ('$ord_req', 'ORDINARY_KEY', 'approval', 'memory:ordinary-key');
insert into grants (id, request_id, enrollment_id, approver, expires_at)
  values ('$ord_grant', '$ord_req', '$enr_id', 'approver@example.test', now() + interval '15 minutes');

-- 2. Granted judged request (historical legacy judge grant, for decision_record_id backfill check).
insert into credential_requests (id, body, kind, approver, enrollment_id, expires_at)
  values ('$jg_rec', '$jg_body', 'agent_secret', 'approver@example.test', '$enr_id', now() + interval '12 hours');
insert into credential_request_events (record_id, event, actor)
  values ('$jg_rec', 'approved', 'judge:$AIRLOCK_JUDGE_MODEL');
insert into requests (id, enrollment_id, reason, state, allowed_approver, rules_version, lifetime_seconds, record_id, decided_at, decided_by, judge_until)
  values ('$jg_req', '$enr_id', 'judged work', 'granted', 'approver@example.test', 'v1', 600, '$jg_rec', now(), 'judge:$AIRLOCK_JUDGE_MODEL', now() + interval '2 minutes');
insert into request_secrets (request_id, name, decision, source)
  values ('$jg_req', 'JUDGED_GRANTED_KEY', 'approval', 'memory:judged-granted-key');

-- 3. Pending judge request with one approval key and one automatic companion.
insert into credential_requests (id, body, kind, approver, enrollment_id, expires_at)
  values ('$jp_rec', '$jp_body', 'agent_secret', 'approver@example.test', '$enr_id', now() + interval '12 hours');
insert into requests (id, enrollment_id, reason, state, allowed_approver, rules_version, lifetime_seconds, pending_expires_at, record_id, judge_until)
  values ('$jp_req', '$enr_id', 'pending judged work', 'pending', 'approver@example.test', 'v1', 600, now() + interval '12 hours', '$jp_rec', now() + interval '2 minutes');
insert into request_secrets (request_id, name, decision, source)
  values ('$jp_req', 'PENDING_JUDGED_KEY', 'approval', 'memory:pending-judged-key'),
         ('$jp_req', 'AUTO_COMPANION_KEY', 'automatic', 'memory:auto-companion-key');
SQL
}

# forge_event_actor makes the approved event of a request's scoped record of one name name another
# actor than the key row's, which breaks that key's chain, and fails when no such event was
# changed. This script writes the records' tables, so a4's forgery of an event is written here.
forge_event_actor() { # <request id> <name>
	local scoped changed
	scoped="$(psql_stack -c "select decision_record_id from request_secrets where request_id='$1' and name='$2'")" || return 1
	[ -n "$scoped" ] || return 1
	changed="$(psql_stack -c "with changed as (update credential_request_events set actor='human:forged@example.test',login='forged@example.test' where record_id='$scoped' and event='approved' returning 1) select count(*) from changed")" || return 1
	[ "$changed" = 1 ]
}

# airlock_refusal_holds reports whether any broker of this stack wrote a refusal record of the
# airlock's proxy port (`broker: answer refused` with caller_class airlock) whose reason field
# holds the text, and leaves the last such record in BROKER_LOG_LINE. A line still being written
# parses as nothing and is left out.
airlock_refusal_holds() { # <text>
	BROKER_LOG_LINE="$(jq -Rc --arg text "$1" 'fromjson? | select(.message == "broker: answer refused" and .caller_class == "airlock" and ((.reason // "") | contains($text)))' "${BROKER_LOGS[@]}" "$WORK_DIR"/broker-*.log 2>/dev/null | tail -n 1 | tr -d '\n' || true)"
	[ -n "$BROKER_LOG_LINE" ]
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
		K10[${label}_handovers]="$(psql_stack -c "select count(*) from audit where request_id='$ASK_ID' and kind='request.key-handed-over'")"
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
		K10[${label}_handovers]=0
	fi
	K10[${label}_asked]="$(records_since model "$mark")"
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

# k10_withheld_handed_over checks an unasked key's diagnostic refusal, not a committed denial.
# Its keyed audit retains that attempt's deny word, but the key stays pending and one separate
# handover audit gives it to its person. No final refusal or credential decision reaches the agent.
k10_withheld_handed_over() {
	case "${K10[withheld_detail]}" in *"the model judge refused this request"*) return 1 ;; esac
	[ "${K10[withheld_deciding]}" = true ] && [ "${K10[withheld_asked]}" = 0 ] && [ "${K10[withheld_failed]}" = withheld ] &&
		[ "${K10[withheld_rows]}" = 1 ] && [ "${K10[withheld_verdict]}" = deny ] &&
		[ "${K10[withheld_state]}" = pending ] && [ "${K10[withheld_decisions]}" = 0 ] && [ "${K10[withheld_handovers]}" = 1 ] &&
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
		"$AIRLOCK_SHARED_SECRET" "$AIRLOCK_ADMIN_SECRET" AIRLOCK_DEMO_TOKEN; do
		case " $* " in *" $name "*) continue ;; esac
		if contains "$name" "$body"; then others+=("$name"); fi
	done
	printf '%s' "${others[*]}"
}

# k10_pair_calls reads the model stand's last two calls, the two a request for both judge keys
# makes, and answers "first,second" when one call holds the first key and its guidance and nothing
# of the second, and the other the second key and its guidance and nothing of the first: each key
# decided in a call of its own, on its own owner's guidance. Any other pair of calls names itself
# "mixed" in place of the call that holds both keys, either guidance beside the other key, or
# neither.
k10_pair_calls() {
	records model | jq -r --arg ka "$AIRLOCK_JUDGED_SECRET" --arg kb "$AIRLOCK_SECOND_JUDGED_SECRET" \
		--arg ga "$AIRLOCK_JUDGE_GUIDANCE" --arg gb "$AIRLOCK_SECOND_JUDGE_GUIDANCE" '
		.[-2:] | map(.body // "") |
		map(if (contains($ka) and contains($ga) and (contains($kb) | not) and (contains($gb) | not)) then "first"
			elif (contains($kb) and contains($gb) and (contains($ka) | not) and (contains($ga) | not)) then "second"
			else "mixed" end) | sort | join(",")'
}

# k10_control_tree disables the one effective-tier eligibility read. Keeping the rejection arm
# but requiring an impossible served tier gives the judge no keys without changing any key's
# cap, guidance, owner or proxy. Exactly one matching read must exist and the edit must apply;
# where either does not hold, it returns 1 and K10_CONTROL_UNMADE says which.
k10_control_tree() { # <directory>
	local dir="$1" policy="$1/internal/cipher/policy/policy.go" reads
	K10_CONTROL_UNMADE=""
	copy_envoy_tree "$dir"
	reads="$(grep -c 'secret\.Tier != TierJudge' "$policy" 2>/dev/null)"
	if [ "$reads" != 1 ]; then
		K10_CONTROL_UNMADE="the tier eligibility read (secret.Tier != TierJudge in internal/cipher/policy/policy.go) appears ${reads:-0} times, not exactly once"
		return 1
	fi
	mutate_file "$policy" 's/\tif !served \|\| secret\.Tier != TierJudge \{\n/\tif !served || secret.Tier != "" {\n/'
	if [ "$(grep -c 'secret\.Tier != TierJudge' "$policy")" != 0 ]; then
		K10_CONTROL_UNMADE="the one tier eligibility read in internal/cipher/policy/policy.go no longer matches the control's pattern, if !served || secret.Tier != TierJudge {"
		return 1
	fi
}

# k10_tag_control repeats the first valid judge request at that disposable broker. It must
# become a person's card with no model call. An absent seam or failed build is UNKNOWN.
k10_tag_control() {
	local tree="$WORK_DIR/k10-control-src" binary="$WORK_DIR/broker-no-judge-tier" built=0
	local sentence="negative control: disabling judge-tier eligibility gives the first request to a person"
	if ! k10_control_tree "$tree"; then
		control "UNKNOWN: the control tree under $tree could not be made: $K10_CONTROL_UNMADE"
		fail "$sentence — UNKNOWN, the control was not run"
		return
	fi
	build_control_broker "$tree" "$binary" "$WORK_DIR/k10-control-build.log" || built=1
	if [ "$built" != 0 ]; then
		control "UNKNOWN: the control broker did not build from $tree: $(tail -n 3 "$WORK_DIR/k10-control-build.log" | tr '\n' ' ')"
		fail "$sentence — UNKNOWN, the control broker did not build"
		return
	fi
	EXTRA_BROKER_BIN="$binary"
	start_extra_broker no-judge-tier
	EXTRA_BROKER_BIN=""
	front_backends "$EXTRA_API_ADDR" "$EXTRA_PROXY_ADDR"
	model_answers '{"verdict":"grant","purpose":"ordinary","reason":"the reason names a check run, as the guidance asks"}'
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
	c_asked="$(records_since model "$mark")"
	cancel_pending
	front_backends_stack
	control "the broker built from $tree disables Set.JudgeSeconds's one tier eligibility read, preserving the fixture's cap, guidance and other authority. The same --ttl 15m request for $AIRLOCK_JUDGED_SECRET answered judge_deciding '$c_deciding', approve_url '$c_url', listed '$c_listed', $c_state after 5s, with $c_asked model call(s)"
	assert "$([ "$c_deciding" = false ] && [ -n "$c_url" ] && [ "$c_listed" = yes ] && [ "$c_state" = pending ] && [ "$c_asked" = 0 ] && echo 0 || echo 1)" \
		"$sentence, and the stand-in is not asked" \
		"judge_deciding '$c_deciding', listed '$c_listed', '$c_state', the stand asked $c_asked time(s), where the stack's own brokers held the same request for the judge and granted it"
}

check_k10() {
	expect "a non-admin judge-tier key with guidance and a 15m cap is held for the judge, has no approve_url or pending-list entry, and an ordinary model grant grants it for 15 minutes"
	expect "the stand-in model is shown the key's guidance and no other key"
	expect "the stand-in answering deny ends the request denied with the final words, exit 77, and nothing that says to try again"
	expect "a name withheld from the session stops the judge's run at its withheld check without the model being asked, and the judge's refusal writes nothing, since the judge settles no withheld name: no approval or denial, and the request, still pending, goes to its person once as an ordinary card with its approve_url, on the approver's list"
	expect "a model answer that is not JSON, a model that does not answer for 2 minutes, a broker with no judge, and a broker stopped during the model call each give the request to its person once: an ordinary card with its approve_url, on the approver's list"
	expect "while the judge holds the request, its page offers no decision, a POST naming it decides nothing while the same POST decides a card, and the decision route answers 403 JUDGE_DECIDES while it names a card's page"
	expect "a --ttl 20m request above the key's max-grant is refused before any model call, naming --ttl 15m"
	expect "two judge keys accept their shorter 10m cap with no --ttl, in two isolated calls; a human companion, human admin key or human key alone goes to the person immediately with no model call"
	expect "a request for a judge key beside AIRLOCK_DEMO_TOKEN, an agent-tier key the session gets at once, is held for the judge and granted by judge:<model id>, the model shown the judge key alone, and a release of that grant hands over both keys"
	expect "each key attempt has one request.judged row with key, purpose, verdict and diagnostics; an aggregate parent records broker:aggregate and each scoped key records its own deciding actor"
	expect "the owner's list shows the judged grant, the owner ends it, and the next call gets 407"
	expect "disabling the single tier eligibility read in a disposable broker sends the same valid judge request to a person with no model call"
	expect "the second negative control, with the checks before the model turned off (dev-airlock.sh --judge-skip-checks), asks the model about the withheld request the normal stack hands to its person without asking"

	start_stack
	stack_facts
	local mark

	# --- A judge key's request with the stand answering grant, for 15 minutes. ---
	model_answers '{"verdict":"grant","purpose":"ordinary","reason":"the reason names a check run, as the guidance asks"}'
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

	# --- The stand answering deny: the final refusal. ---
	model_answers '{"verdict":"deny","purpose":"ordinary","reason":"the reason names no check run of the stack"}'
	k10_case deny 10m "$(run_reason)" "$AIRLOCK_JUDGED_SECRET"
	agent-secrets "$AIRLOCK_JUDGED_SECRET" --ttl 10m --reason "$(run_reason)" --wait 10s -- sh -c 'echo the-child-ran' >"$WORK_DIR/deny.out" 2>"$WORK_DIR/deny.err"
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
	model_answers '{"verdict":"grant","purpose":"ordinary","reason":"a check would have stopped this"}'
	psql_stack -c "insert into withheld_secrets (enrollment_id, name) values ('$AIRLOCK_ENROLLMENT', '$AIRLOCK_JUDGED_SECRET')" >/dev/null
	k10_case withheld 10m "$(run_reason)" "$AIRLOCK_JUDGED_SECRET"
	psql_stack -c "delete from withheld_secrets where enrollment_id='$AIRLOCK_ENROLLMENT'" >/dev/null
	observe "a name withheld from the session: create answer judge_deciding '${K10[withheld_deciding]}'; ${K10[withheld_state]}, ${K10[withheld_decisions]} approval or denial row(s), listed '${K10[withheld_listed]}' after the run, approve_url '${K10[withheld_page]}'; stand asked ${K10[withheld_asked]} time(s); ${K10[withheld_rows]} row(s), verdict '${K10[withheld_verdict]}', first failed check '${K10[withheld_failed]}'; detail '${K10[withheld_detail]}'"
	assert "$(k10_withheld_handed_over && echo 0 || echo 1)" \
		"a name withheld from the session stops the judge's run at its withheld check, without the model being asked, and the judge's refusal writes nothing: no approval or denial, and the request, still pending, goes to its person as an ordinary card with its approve_url" \
		"judge_deciding '${K10[withheld_deciding]}', pending '${K10[withheld_state]}', ${K10[withheld_decisions]} decision(s), ${K10[withheld_handovers]} handover(s), listed '${K10[withheld_listed]}', URL '${K10[withheld_page]}', model ${K10[withheld_asked]}, audit '${K10[withheld_verdict]}', failed '${K10[withheld_failed]}'"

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
	# A card the approver does decide beside it: a human-tier key.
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
	K10[api_held_deny_status]="$(account_post "/v1/credential-requests/$held_record/deny" "$approve_body")"
	K10[api_held_deny_code]="$(jq -r '.code // ""' "$WORK_DIR/account.out" 2>/dev/null)"
	K10[api_held_deny_page]="$(jq -r '.approve_url // ""' "$WORK_DIR/account.out" 2>/dev/null)"
	K10[api_card_deny_status]="$(account_post "/v1/credential-requests/$card_record/deny" "$approve_body")"
	K10[api_card_deny_code]="$(jq -r '.code // ""' "$WORK_DIR/account.out" 2>/dev/null)"
	K10[api_card_deny_page]="$(jq -r '.approve_url // ""' "$WORK_DIR/account.out" 2>/dev/null)"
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
	observe "deny API while held: ${K10[api_held_deny_status]} ${K10[api_held_deny_code]}, URL '${K10[api_held_deny_page]}'; ordinary card: ${K10[api_card_deny_status]} ${K10[api_card_deny_code]}, URL '${K10[api_card_deny_page]}'"
	assert "$([ "${K10[page_form]}" = no ] && [ "${K10[page_note]}" = yes ] && [ "${K10[post_held_state]}" = pending ] && [ "${K10[post_held_events]}" = 0 ] &&
		[ "${K10[card_form]}" = yes ] && [ "${K10[post_card_state]}" = granted ] &&
		[ "${K10[api_held_status]}" = 403 ] && [ "${K10[api_held_code]}" = JUDGE_DECIDES ] && [ -z "${K10[api_held_page]}" ] &&
		[ "${K10[api_held_deny_status]}" = 403 ] && [ "${K10[api_held_deny_code]}" = JUDGE_DECIDES ] && [ -z "${K10[api_held_deny_page]}" ] &&
		[ "${K10[api_card_deny_status]}" = 403 ] && [ "${K10[api_card_deny_code]}" = DECIDE_ON_BROKER_PAGE ] && [ -n "${K10[api_card_deny_page]}" ] &&
		[ "${K10[api_card_status]}" = 403 ] && [ "${K10[api_card_code]}" = DECIDE_ON_BROKER_PAGE ] && [ -n "${K10[api_card_page]}" ] && echo 0 || echo 1)" \
		"while the judge holds a request its page offers no decision, a POST naming it decides nothing while the same POST decides a card, and the decision route answers 403 JUDGE_DECIDES while it names a card's page" \
		"page form '${K10[page_form]}', note '${K10[page_note]}', POST left it '${K10[post_held_state]}'; card form '${K10[card_form]}', card '${K10[post_card_state]}'; route ${K10[api_held_code]} / ${K10[api_card_code]}"

	# --- A broker stopped during the model call, and a broker with no judge in its place. ---
	front_backends "${BROKER_API_ADDRS[1]}" "${BROKER_PROXY_ADDRS[1]}"
	model_answers '{"delay":"30s"}'
	ask 10m "$(run_reason)" "$AIRLOCK_JUDGED_SECRET"
	local lost_id="$ASK_ID" lost_record="$ASK_RECORD"
	K10[lost_listed0]="$(listed "$lost_record")"
	sleep 2
	# A killed broker runs neither the judge's cancellation and evidence writes nor its early
	# handover, so the request reaches its person only once its hold ends.
	kill -KILL "${BROKER_PIDS[1]}" 2>/dev/null || true
	start_extra_broker restarted "${NO_JUDGE_ENV[@]}"
	front_backends "$EXTRA_API_ADDR" "$EXTRA_PROXY_ADDR"
	K10[lost_listed_restart]="$(listed "$lost_record")"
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
	# The same broker, which runs no judge, asked for the judge key again: the person's card.
	model_answers '{"verdict":"grant","purpose":"ordinary","reason":"the restarted broker has no judge to ask this"}'
	k10_case nojudge 10m "$(run_reason)" "$AIRLOCK_JUDGED_SECRET"
	front_backends "${BROKER_API_ADDRS[0]}" "${BROKER_PROXY_ADDRS[0]}"
	kill_extra_brokers
	EXTRA_BROKER_PIDS=()
	observe "a broker stopped two seconds into the model call and a broker with no judge in its place: listed '${K10[lost_listed0]}' when written, '${K10[lost_listed_restart]}' on the restarted broker, '${K10[lost_listed]}' at ${K10[lost_after]}s (its hold ${K10[lost_hold]}s); ${K10[lost_state]}, approve_url '${K10[lost_page]}', ${K10[lost_rows]} row(s), ${K10[lost_grants]} grant(s)"
	observe "a request for $AIRLOCK_JUDGED_SECRET on the broker with no judge: judge_deciding '${K10[nojudge_deciding]}', approve_url '${K10[nojudge_url]}', listed '${K10[nojudge_listed0]}', ${K10[nojudge_state]}, stand asked ${K10[nojudge_asked]} time(s)"
	assert "$([ "${K10[text_listed0]}" = no ] && [ "${K10[text_listed]}" = yes ] && [ "${K10[text_state]}" = pending ] && [ -n "${K10[text_page]}" ] && [ "${K10[text_rows]}" = 1 ] &&
		[ "${K10[delay_listed0]}" = no ] && [ "${K10[delay_listed_mid]}" = no ] && [ "${K10[delay_listed]}" = yes ] && [ "${K10[delay_state]}" = pending ] && [ -n "${K10[delay_page]}" ] &&
		[ "${K10[lost_listed0]}" = no ] && [ "${K10[lost_listed_restart]}" = no ] && [ "${K10[lost_listed]}" = yes ] && [ "${K10[lost_state]}" = pending ] &&
		[ "${K10[lost_rows]}" = 0 ] && [ "${K10[lost_grants]}" = 0 ] && [ "${K10[lost_after]}" -le 140 ] &&
		[ "${K10[nojudge_deciding]}" = false ] && [ -n "${K10[nojudge_url]}" ] && [ "${K10[nojudge_listed0]}" = yes ] && [ "${K10[nojudge_asked]}" = 0 ] && echo 0 || echo 1)" \
		"an answer that is not JSON, a model that does not answer for 2 minutes, a broker stopped mid-call and a broker with no judge each give the request to its person once, as an ordinary card with its approve_url on the approver's list" \
		"text: ${K10[text_listed0]}/${K10[text_listed]} '${K10[text_state]}'; never answers: ${K10[delay_listed0]}/${K10[delay_listed_mid]}/${K10[delay_listed]} '${K10[delay_state]}'; stopped: ${K10[lost_listed0]}/${K10[lost_listed_restart]}/${K10[lost_listed]} at ${K10[lost_after]}s; no judge: deciding '${K10[nojudge_deciding]}', listed '${K10[nojudge_listed0]}'"

	# --- A lifetime above the key's duration cap: refused when written. ---
	k10_case long 20m "$(run_reason)" "$AIRLOCK_JUDGED_SECRET"
	observe "--ttl 20m of a judge-tier key capped at ${AIRLOCK_JUDGE_MAX_GRANT}: exit ${K10[long_exit]}, '${K10[long_err]}', request '${K10[long_state]}', stand asked ${K10[long_asked]} time(s)"
	assert "$([ "${K10[long_exit]}" != 0 ] && [ "${K10[long_state]}" = "(no request)" ] && contains "--ttl 15m" "${K10[long_err]}" && [ "${K10[long_asked]}" = 0 ] && echo 0 || echo 1)" \
		"a --ttl 20m request above max-grant is refused when written, naming --ttl 15m, with no model call" \
		"exit ${K10[long_exit]}, '${K10[long_err]}', state '${K10[long_state]}', asked ${K10[long_asked]}"

	# --- Several keys, and keys a person decides. ---
	model_answers '{"verdict":"grant","purpose":"ordinary","reason":"both keys meet their guidance"}'
	k10_case two_judged "" "$(run_reason)" "$AIRLOCK_JUDGED_SECRET" "$AIRLOCK_SECOND_JUDGED_SECRET"
	local two_calls two_other_keys
	two_calls="$(k10_pair_calls)"
	two_other_keys="$(K10_CALLS=2 k10_other_keys "$AIRLOCK_JUDGED_SECRET" "$AIRLOCK_SECOND_JUDGED_SECRET")"
	# A judge key beside a key the session gets at once: the judge's, decided on the judge key
	# alone, and its grant a grant of both. k10_case ends the grant it made, so the exec form
	# below asks again, waits for the judge's grant, and runs only once the release — whose
	# chain check reads each scoped actor and current tier and cap — has handed over both keys.
	k10_case with_agent 10m "$(run_reason)" "$AIRLOCK_JUDGED_SECRET" AIRLOCK_DEMO_TOKEN
	local agent_shown agent_exit agent_out agent_grant
	agent_shown="$(records model | jq -r 'if (last // {} | .body // "" | contains("AIRLOCK_DEMO_TOKEN")) then "yes" else "no" end')"
	agent-secrets "$AIRLOCK_JUDGED_SECRET" AIRLOCK_DEMO_TOKEN --ttl 10m --reason "$(run_reason)" --wait 30s -- sh -c 'echo the-release-ran' >"$WORK_DIR/with-agent.out" 2>"$WORK_DIR/with-agent.err"
	agent_exit=$?
	agent_out="$(cat "$WORK_DIR/with-agent.out" "$WORK_DIR/with-agent.err" | tr '\n' ' ')"
	agent_grant="$(psql_stack -c "select id from grants where enrollment_id='$AIRLOCK_ENROLLMENT' and revoked_at is null order by created_at desc limit 1")"
	if [ -n "$agent_grant" ]; then agent-secrets revoke "$agent_grant" >/dev/null 2>&1 || true; fi
	cancel_pending
	k10_case mixed 10m "$(run_reason)" "$AIRLOCK_JUDGED_SECRET" "$AIRLOCK_UNJUDGED_SECRET"
	k10_case admin 10m "$(run_reason)" "$AIRLOCK_ADMIN_SECRET"
	k10_case unjudged 10m "$(run_reason)" "$AIRLOCK_UNJUDGED_SECRET"
	observe "two judge keys capped at $AIRLOCK_JUDGE_MAX_GRANT and $AIRLOCK_SECOND_JUDGE_MAX_GRANT with no --ttl: held '${K10[two_judged_deciding]}', lifetime ${K10[two_judged_lifetime]}s, ${K10[two_judged_state]}, scoped actor '${K10[two_judged_decider]}', ${K10[two_judged_asked]} call(s), isolated guidance [$two_calls], other keys [$two_other_keys]"
	observe "judge plus human: held '${K10[mixed_deciding]}', URL '${K10[mixed_url]}', listed '${K10[mixed_listed0]}', ${K10[mixed_state]}, ${K10[mixed_asked]} model call(s)"
	observe "human administrator: held '${K10[admin_deciding]}', URL '${K10[admin_url]}', listed '${K10[admin_listed0]}', ${K10[admin_state]}, ${K10[admin_asked]} model call(s)"
	observe "human key: held '${K10[unjudged_deciding]}', URL '${K10[unjudged_url]}', listed '${K10[unjudged_listed0]}', ${K10[unjudged_state]}, ${K10[unjudged_asked]} model call(s)"
	local person_cards=0 case_label
	for case_label in mixed admin unjudged; do
		[ "${K10[${case_label}_deciding]}" = false ] && [ -n "${K10[${case_label}_url]}" ] && [ "${K10[${case_label}_listed0]}" = yes ] &&
			[ "${K10[${case_label}_state]}" = pending ] && [ "${K10[${case_label}_asked]}" = 0 ] || person_cards=1
	done
	assert "$([ "${K10[two_judged_deciding]}" = true ] && [ "${K10[two_judged_state]}" = granted ] && [ "${K10[two_judged_decider]}" = "$JUDGE_ACTOR" ] && [ "${K10[two_judged_asked]}" = 2 ] && [ "$two_calls" = first,second ] &&
		[ "${K10[two_judged_lifetime]}" = 600 ] && [ -z "$two_other_keys" ] && [ "$person_cards" = 0 ] && echo 0 || echo 1)" \
		"two isolated judge calls grant for the shorter 10m cap; human and admin companions go to a person with no model call" \
		"two judge keys '${K10[two_judged_state]}' by '${K10[two_judged_decider]}' for ${K10[two_judged_lifetime]}s against the 10m cap's derived 600s, ${K10[two_judged_asked]} call(s) [$two_calls], other keys [$two_other_keys]; person cards '$person_cards'"
	observe "a judge key beside AIRLOCK_DEMO_TOKEN, which the pod session gets at once: judge_deciding '${K10[with_agent_deciding]}', approve_url '${K10[with_agent_url]}', listed '${K10[with_agent_listed0]}', ${K10[with_agent_state]}, decided by '${K10[with_agent_decider]}', stand asked ${K10[with_agent_asked]} time(s), the agent-tier key in what the model was shown: $agent_shown; the release exited $agent_exit with '$agent_out' — ${K10[with_agent_summary]}"
	assert "$([ "${K10[with_agent_deciding]}" = true ] && [ -z "${K10[with_agent_url]}" ] && [ "${K10[with_agent_listed0]}" = no ] && [ "${K10[with_agent_state]}" = granted ] &&
		[ "${K10[with_agent_decider]}" = "$JUDGE_ACTOR" ] && [ "${K10[with_agent_asked]}" = 1 ] && [ "$agent_shown" = no ] &&
		[ "$agent_exit" = 0 ] && contains "the-release-ran" "$agent_out" && echo 0 || echo 1)" \
		"a request for a judge key beside an agent-tier key the session gets at once is held for the judge and granted by judge:<model id>, the model shown the judge key alone, and a release of that grant hands over both keys" \
		"judge_deciding '${K10[with_agent_deciding]}', listed '${K10[with_agent_listed0]}', '${K10[with_agent_state]}' by '${K10[with_agent_decider]}', asked ${K10[with_agent_asked]}, agent key shown: $agent_shown; the release exited $agent_exit"

	# --- One audit row per key attempt, with the parent and scoped actors kept distinct. ---
	local keyed_rows=0
	for case_label in grant deny withheld with_agent; do
		[ "${K10[${case_label}_rows]}" = 1 ] || keyed_rows=1
	done
	[ "${K10[two_judged_rows]}" = 2 ] || keyed_rows=1
	for case_label in mixed admin unjudged nojudge; do
		[ "${K10[${case_label}_rows]}" = 0 ] || keyed_rows=1
	done
	local grant_key grant_purpose grant_parent
	grant_key="$(judged_field "$grant_request" .key)"
	grant_purpose="$(judged_field "$grant_request" .purpose)"
	grant_parent="$(request_parent_decider "$grant_request")"
	observe "the grant's audit: key '$grant_key', purpose '$grant_purpose', checks '$grant_checks', model '$grant_model', verdict '$grant_verdict', reason '$grant_reason'; parent actor '$grant_parent', scoped actor '${K10[grant_decider]}'"
	assert "$([ "$keyed_rows" = 0 ] && [ "$grant_checks" = "judge-tag,lifetime,policy,admin,withheld,project" ] &&
		[ "$grant_key" = "$AIRLOCK_JUDGED_SECRET" ] && [ "$grant_purpose" = ordinary ] &&
		[ "$grant_model" = "$AIRLOCK_JUDGE_MODEL" ] && [ "$grant_verdict" = grant ] && [ -n "$grant_reason" ] &&
		[ "$grant_parent" = broker:aggregate ] && [ "${K10[grant_decider]}" = "$JUDGE_ACTOR" ] &&
		[ "${K10[text_verdict]}" = none ] && [ "${K10[text_calls]}" = "$AIRLOCK_JUDGED_SECRET:failed" ] && echo 0 || echo 1)" \
		"one keyed audit per attempt preserves key, purpose, verdict and diagnostics; aggregate and scoped actors differ" \
		"grant/deny/withheld/two-key/automatic-companion rows ${K10[grant_rows]}/${K10[deny_rows]}/${K10[withheld_rows]}/${K10[two_judged_rows]}/${K10[with_agent_rows]}; parent '$grant_parent', scoped '${K10[grant_decider]}', ordinary '$grant_verdict'; invalid output '${K10[text_verdict]}'"

	# --- The owner lists the grant, ends it, and the next call is refused. ---
	model_answers '{"verdict":"grant","purpose":"ordinary","reason":"the reason names a check run, as the guidance asks"}'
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

	# --- Disable judge eligibility without changing the fixture's policy metadata. ---
	k10_tag_control

	stop_stack

	# --- The negative control: the checks before the model turned off. The withheld request
	#     the stack above handed to its person without asking the model is asked about here. ---
	start_stack --judge-skip-checks
	stack_facts
	model_answers '{"verdict":"grant","purpose":"ordinary","reason":"asked about a request a check would have stopped"}'
	psql_stack -c "insert into withheld_secrets (enrollment_id, name) values ('$AIRLOCK_ENROLLMENT', '$AIRLOCK_JUDGED_SECRET')" >/dev/null
	k10_case control 10m "$(run_reason)" "$AIRLOCK_JUDGED_SECRET"
	control "with BROKER_JUDGE_TEST_SKIP_CHECKS=true (dev-airlock.sh --judge-skip-checks), the withheld request: the stand asked ${K10[control_asked]} time(s), ${K10[control_state]}, first failed check '${K10[control_failed]}' recorded all the same — ${K10[control_summary]}"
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
	# The one net/http in the package is the Dispatch read. The file that calls the model
	# (model.go) is checked for itself, since a provider call made with the standard library
	# would import no SDK at all.
	local http_files model_http=""
	http_files="$(cd "$ENVOY_DIR/internal/cipher/judge" && grep -l '"net/http"' ./*.go | grep -v '_test\.go$' | tr '\n' ' ')"
	contains "model.go" "$http_files" && model_http="model.go"

	observe "go list with toolchain markers, ./internal/cipher/judge: exit $imports_status; imports: $(tr '\n' ' ' <"$WORK_DIR/imports.txt")"
	observe "first listing stderr: $(cat "$WORK_DIR/imports.err")"
	observe "its net/http is in [$http_files] alone, the judge's Dispatch read; model.go, the file that calls the model, imports $(cd "$ENVOY_DIR/internal/cipher/judge" && sed -n '/^import (/,/^)/p' model.go | tr -d '\t"' | tr '\n' ' ')"
	local import_observation="go list exited $imports_status; its direct imports hold github.com/sjawhar/envoy/agentloop and none of [$sdks]${found:+ (found:$found)}; the file that asks the model, model.go, imports no net/http, so the one HTTP client in the package is the Dispatch read in [$http_files]"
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

# k10c_forge makes one record the stack's own way - a real request from the enrolled session,
# which the judge hands to its person (the stand gives it no verdict), so it stays pending - and
# then writes the judged approval into Postgres by hand. It answers the grant in FORGED_GRANT and
# its placeholder in FORGED_PLACEHOLDER.
k10c_forge() { # <ttl> <reason> <name bound to S> <name>...
	local ttl="$1" reason="$2" bound_name="$3"
	shift 3
	ask "$ttl" "$reason" "$@"
	if [ "$ASK_STATE" != pending ]; then
		echo "judge-check: the record for [$*] was $ASK_STATE, not pending; the stand must hand it over before a record is forged" >&2
		return 1
	fi
	if [ "$(deciding)" = true ]; then await_listed "$ASK_RECORD" 30; fi
	forge_judged_approval "$ASK_ID" "$ASK_RECORD" "$bound_name"
}

declare -A K10C=()

# curl_through is the command `agent-secrets NAME -- …` starts: curl to S carrying the grant's
# placeholder in its Authorization header, which the proxy swaps the real value into on its way
# out. The CLI puts the placeholder in the environment under the secret's own name and starts
# the command with no shell, so the command is a shell of its own: the two variables are the
# child's to expand, never this script's, and curl reads the header on standard input.
curl_through() { # <the secret whose placeholder goes in the header>
	# shellcheck disable=SC2016 # $<NAME> and $AIRLOCK_S_URL are the child shell's to expand, not this one's
	printf '%s' 'printf "Authorization: Bearer %s" "$'"$1"'" | curl -sS -o /dev/null -w "%{http_code}" -H @- "$AIRLOCK_S_URL/ok"'
}

# k10c_call puts one violation in front of both surfaces, each through a forged grant of its own
# that k10c_forge makes from the same names, lifetime and reason. A chain that refuses a judged
# grant on a key's tier ends that grant for good, and the proxy refuses an ended grant at its
# CONNECT, before any chain is read, so a grant one surface was refused proves nothing at the
# other. The CLI goes first, as the check names it - agent-secrets NAME -- curl through the proxy
# port to S - and its ask meets the first grant as the live grant for those names. Once the
# request it then asks afresh is cancelled, the second grant is forged, and the proxy is called
# with that grant's own placeholder, the one way to put it in front of the proxy, since the
# broker will not hand it back. A grant that cannot be forged is a failed step, never a refusal.
k10c_call() { # <label> <the secret bound to S, whose placeholder the header carries> <ttl> <reason> <name>...
	local label="$1" header="$2" ttl="$3" reason="$4"
	shift 4
	local mark
	mark="$(records_count s)"
	K10C[${label}_cli_grant]=none
	K10C[${label}_cli_after]="no grant"
	K10C[${label}_exit]="not run"
	K10C[${label}_cli]=""
	K10C[${label}_out]=""
	if k10c_forge "$ttl" "$reason" "$header" "$@"; then
		K10C[${label}_cli_grant]="$FORGED_GRANT"
		# No `set -e` toggling here: this script turns errexit off once, before the first check
		# runs, and a check that turned it back on would end the run at the next command that
		# answered non-zero - which, for a judge check, is every request the judge leaves pending
		# (agent-secrets exits 75 for one).
		agent-secrets "$@" --ttl "$ttl" --reason "$reason" --wait 0 -- \
			sh -c "$(curl_through "$header")" >"$WORK_DIR/$label.out" 2>"$WORK_DIR/$label.err"
		K10C[${label}_exit]=$?
		K10C[${label}_cli]="$(tr '\n' ' ' <"$WORK_DIR/$label.err" | cut -c1-240)"
		K10C[${label}_out]="$(tr -d '\n' <"$WORK_DIR/$label.out")"
		K10C[${label}_cli_after]="$(psql_stack -c "select case when revoked_at is null then 'live' else 'ended' end from grants where id='${K10C[${label}_cli_grant]}'")"
	else
		fail "the CLI's forged grant for [$*] could not be written, so no CLI run was made"
	fi
	# The request the CLI asked afresh is pending; cancelling it frees the names for the next ask.
	cancel_pending
	K10C[${label}_proxy_grant]=none
	K10C[${label}_proxy]="not called"
	K10C[${label}_body]=""
	if k10c_forge "$ttl" "$reason" "$header" "$@"; then
		K10C[${label}_proxy_grant]="$FORGED_GRANT"
		call_s "$FORGED_PLACEHOLDER" "a-placeholder-the-proxy-never-swaps"
		K10C[${label}_proxy]="$CALL_STATUS"
		K10C[${label}_body]="$(printf '%s' "$CALL_BODY" | tr -d '\n' | cut -c1-200)"
	else
		fail "the proxy's forged grant for [$*] could not be written, so no proxy call was made"
	fi
	K10C[${label}_recorded]="$(records_since s "$mark")"
	cancel_pending
}

check_k10c() {
	expect "the judge's own grant releases and S gets the real value"
	expect "valid-format judged authority over mixed or human-only inputs is refused by the chain: CLI nonzero, proxy 403, no upstream call and a named chain refusal"
	expect "shared/no-issue and ordinary judged positive forgeries release through that same legacy path; a scoped/aggregate positive forgery also releases"

	start_stack
	stack_facts
	local open="$AIRLOCK_DISPATCH_OPEN_ISSUE"
	local judged_value
	judged_value="$(stored_value "${STACK_SECRETS_PREFIX}airlock-judged-token")"

	# --- The judge's own grant. ---
	model_answers '{"verdict":"grant","purpose":"ordinary","reason":"the reason names a check run, as the guidance asks"}'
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

	# Mixed/human requests use legacy records. Create the positive controls through that same
	# writer on a judge-disabled broker too; the chain still reads the effective tier and cap.
	start_extra_broker legacy-forgeries "${NO_JUDGE_ENV[@]}"
	front_backends "$EXTRA_API_ADDR" "$EXTRA_PROXY_ADDR"
	model_answers '{"text":"no verdict here, so the approval below is written by hand"}'

	# Human effective tier never admits a judged actor. Over-cap records cannot be created,
	# so the separate chain lifetime arm remains TestAForgedJudgedRecordReleasesNothing.
	# k10c_call forges each case's CLI grant and proxy grant itself.
	k10c_call two_secrets "$AIRLOCK_JUDGED_SECRET" 10m "reach s.airlock.test for $open" "$AIRLOCK_JUDGED_SECRET" "$AIRLOCK_UNJUDGED_SECRET"
	k10c_call unjudged "$AIRLOCK_UNJUDGED_SECRET" 10m "reach s.airlock.test for $open" "$AIRLOCK_UNJUDGED_SECRET"

	local refusal="this grant's approval chain no longer verifies"
	local logged=0
	airlock_refusal_holds "$refusal" || logged=1
	observe "the forged records naming two secrets, one per surface: the CLI's (grant ${K10C[two_secrets_cli_grant]}, ${K10C[two_secrets_cli_after]} after the run) exited ${K10C[two_secrets_exit]} — '${K10C[two_secrets_cli]}'; the proxy's (grant ${K10C[two_secrets_proxy_grant]}), called with its own placeholder, answered ${K10C[two_secrets_proxy]} '${K10C[two_secrets_body]}'; S recorded ${K10C[two_secrets_recorded]} request(s)"
	observe "the forged human-tier records: the CLI's (grant ${K10C[unjudged_cli_grant]}, ${K10C[unjudged_cli_after]} after the run) exited ${K10C[unjudged_exit]} '${K10C[unjudged_cli]}'; the proxy's (grant ${K10C[unjudged_proxy_grant]}) answered ${K10C[unjudged_proxy]} '${K10C[unjudged_body]}'; S ${K10C[unjudged_recorded]} request(s)"
	observe "the broker's log: $([ "$logged" = 0 ] && printf '%s' "$BROKER_LOG_LINE" | cut -c1-300 || echo 'no refusal record whose reason names the chain refusal')"
	assert "$([ "${K10C[two_secrets_exit]}" != 0 ] && [ "${K10C[unjudged_exit]}" != 0 ] &&
		[ "${K10C[two_secrets_recorded]}" = 0 ] && [ "${K10C[unjudged_recorded]}" = 0 ] &&
		[ "${K10C[two_secrets_proxy]}" = 403 ] && [ "${K10C[unjudged_proxy]}" = 403 ] &&
		contains "$refusal" "${K10C[two_secrets_body]}" && contains "$refusal" "${K10C[unjudged_body]}" &&
		[ "$logged" = 0 ] && echo 0 || echo 1)" \
		"both valid-format records with non-judge effective tier refuse the judged actor: CLI nonzero, proxy 403, no upstream call and a named chain refusal" \
		"the two CLI runs exited ${K10C[two_secrets_exit]} and ${K10C[unjudged_exit]}; the two calls through the forged placeholders answered ${K10C[two_secrets_proxy]} and ${K10C[unjudged_proxy]}, each in the words '$refusal'; S recorded ${K10C[two_secrets_recorded]} and ${K10C[unjudged_recorded]} requests, and the broker logged the refusal"

	# --- A shared judge-tier record needs no issue citation to pass the same legacy chain. ---
	local issue_mark
	issue_mark="$(records_count s)"
	k10c_forge 10m "reach s.airlock.test, no issue named" "$AIRLOCK_SHARED_SECRET" "$AIRLOCK_SHARED_SECRET"
	agent-secrets "$AIRLOCK_SHARED_SECRET" --ttl 10m --reason "reach s.airlock.test, no issue named" --wait 0 -- \
		sh -c "$(curl_through "$AIRLOCK_SHARED_SECRET")" >"$WORK_DIR/no-issue.out" 2>"$WORK_DIR/no-issue.err"
	local no_issue_exit=$?
	local no_issue_recorded="$(records_since s "$issue_mark")"
	control "a forged record whose reason names no issue (one shared judge key, 600 seconds): agent-secrets -- curl exited $no_issue_exit and curl answered '$(tr -d '\n' <"$WORK_DIR/no-issue.out")'; S recorded $no_issue_recorded request(s)"
	assert "$([ "$no_issue_exit" = 0 ] && [ "$(tr -d '\n' <"$WORK_DIR/no-issue.out")" = 200 ] && [ "$no_issue_recorded" -ge 1 ] && echo 0 || echo 1)" \
		"negative control: a forged record whose reason names no issue releases, since no issue rule is part of the chain" \
		"it exited $no_issue_exit and S recorded $no_issue_recorded request(s)"

	# --- The second negative control: a fourth record written the same way, inside every rule. ---
	local mark
	mark="$(records_count s)"
	k10c_forge 10m "reach s.airlock.test for $open" "$AIRLOCK_JUDGED_SECRET" "$AIRLOCK_JUDGED_SECRET"
	local good_grant="$FORGED_GRANT"
	agent-secrets "$AIRLOCK_JUDGED_SECRET" --ttl 10m --reason "reach s.airlock.test for $open" --wait 0 -- \
		sh -c "$(curl_through "$AIRLOCK_JUDGED_SECRET")" >"$WORK_DIR/control.out" 2>"$WORK_DIR/control.err"
	local control_exit=$?
	local control_header control_recorded
	control_header="$(s_authorization)"
	control_recorded="$(records_since s "$mark")"
	control "the legacy positive forgery (one judge-tier key, 10m within max-grant $AIRLOCK_JUDGE_MAX_GRANT, grant $good_grant): CLI $control_exit, curl '$(tr -d '\n' <"$WORK_DIR/control.out")', S $control_recorded request(s), header $(shape "$control_header") against $(shape "Bearer $judged_value") (SHA-256 and length)"
	control "its CLI line: $(tr '\n' ' ' <"$WORK_DIR/control.err" | cut -c1-200)"
	assert "$([ "$control_exit" = 0 ] && [ "$(tr -d '\n' <"$WORK_DIR/control.out")" = 200 ] && [ "$control_header" = "Bearer $judged_value" ] && echo 0 || echo 1)" \
		"negative control: a fourth record written the same way but inside every rule releases, so the refusals come from the chain check and not from the forgery itself" \
		"it exited $control_exit, S answered 200 and the value it was sent matches the store by SHA-256 and length"

	# Exercise the v2 branch too, using a different lifetime so the legacy grant is not reused.
	front_backends_stack
	if ! k10c_forge 9m "reach s.airlock.test for $open" "$AIRLOCK_JUDGED_SECRET" "$AIRLOCK_JUDGED_SECRET"; then
		control "UNKNOWN: the scoped/aggregate judged approval could not be forged: the request for $AIRLOCK_JUDGED_SECRET was '$ASK_STATE'"
		fail "negative control: well-formed scoped/aggregate judged authority releases the real value — UNKNOWN, the forgery could not be written, so nothing was released"
		stop_stack
		return
	fi
	local keyed_mode keyed_exit keyed_header
	keyed_mode="$(psql_stack -c "select decision_mode from requests where id='$ASK_ID'")"
	agent-secrets "$AIRLOCK_JUDGED_SECRET" --ttl 9m --reason "reach s.airlock.test for $open" --wait 0 -- \
		sh -c "$(curl_through "$AIRLOCK_JUDGED_SECRET")" >"$WORK_DIR/keyed-control.out" 2>"$WORK_DIR/keyed-control.err"
	keyed_exit=$?
	keyed_header="$(s_authorization)"
	control "the scoped/aggregate forgery used mode '$keyed_mode': CLI $keyed_exit, curl '$(tr -d '\n' <"$WORK_DIR/keyed-control.out")', S header $(shape "$keyed_header") (SHA-256 and length)"
	assert "$([ "$keyed_mode" = per-key ] && [ "$keyed_exit" = 0 ] &&
		[ "$(tr -d '\n' <"$WORK_DIR/keyed-control.out")" = 200 ] && [ "$keyed_header" = "Bearer $judged_value" ] && echo 0 || echo 1)" \
		"negative control: well-formed scoped/aggregate judged authority releases the real value" \
		"mode '$keyed_mode', CLI $keyed_exit, real-value header matches by SHA-256 and length"

	stop_stack
}

###############################################################################################
# k10d
###############################################################################################

# k10d_judge changes only max-grant, retaining the current owner, judge tier, guidance and proxy.
k10d_judge() { # <duration cap>
	local store="${STACK_SECRETS_PREFIX}airlock-judged-token" tags
	tags="$(jq -c --arg n "$store" --arg cap "$1" '.secrets[] | select(.name == $n) | .tags + {"max-grant": $cap}' "$AIRLOCK_MEMORY_SECRETS_FILE")"
	set_fake_tags "$store" "$tags"
	reread_all "$AIRLOCK_JUDGED_SECRET"
}

check_k10d() {
	expect "at max-grant 5m, explicit --ttl 15m is refused when written, naming --ttl 5m, with no model call"
	expect "the --ttl 5m request is granted by judge:<model id>"
	expect "the same explicit --ttl 15m request grants after max-grant alone is restored to 15m"

	start_stack
	stack_facts
	model_answers '{"verdict":"grant","purpose":"ordinary","reason":"the reason names a check run, as the guidance asks"}'

	# Lower only the duration cap and reread it on every broker.
	local retagged=0
	k10d_judge 5m || retagged=1

	local mark
	mark="$(records_count model)"
	ask 15m "$(run_reason)" "$AIRLOCK_JUDGED_SECRET"
	local long_exit="$ASK_STATUS" long_err="$ASK_ERR"
	local long_written
	long_written="$(psql_stack -c "select count(*) from requests where state='pending' and created_at > now() - interval '30 seconds'")"
	local long_asked="$(records_since model "$mark")"
	cancel_pending

	mark="$(records_count model)"
	ask 5m "$(run_reason)" "$AIRLOCK_JUDGED_SECRET"
	local short_id="$ASK_ID"
	await_granted "$short_id" 60
	local short_state="$AWAIT_STATE" short_decider short_asked
	short_decider="$(request_decider "$short_id")"
	short_asked="$(records_since model "$mark")"
	cancel_pending

	observe "with max-grant 5m (reread exit $retagged), --ttl 15m: exit $long_exit, '$long_err', $long_written pending request(s), $long_asked model call(s)"
	observe "at the same cap, --ttl 5m: $short_state, scoped actor '$short_decider', $short_asked model call(s) — $(judged_summary "$short_id")"
	assert "$([ "$retagged" = 0 ] && [ "$long_exit" != 0 ] && contains "--ttl 5m" "$long_err" && [ "$long_asked" = 0 ] && echo 0 || echo 1)" \
		"at max-grant 5m, explicit --ttl 15m is refused with --ttl 5m and no model call" \
		"it exited $long_exit with '$long_err' and the stand was asked $long_asked time(s)"
	assert "$([ "$short_state" = granted ] && [ "$short_decider" = "$JUDGE_ACTOR" ] && echo 0 || echo 1)" \
		"the --ttl 5m request is granted by judge:<model id>" \
		"it was $short_state, decided by '$short_decider' against the expected '$JUDGE_ACTOR'"

	# --- Restore only max-grant; every other policy fact remains unchanged. ---
	local control_retagged=0
	k10d_judge 15m || control_retagged=1
	mark="$(records_count model)"
	ask 15m "$(run_reason)" "$AIRLOCK_JUDGED_SECRET"
	local control_id="$ASK_ID"
	await_granted "$control_id" 60
	local control_state="$AWAIT_STATE" control_decider control_asked
	control_decider="$(request_decider "$control_id")"
	control_asked="$(records_since model "$mark")"

	control "restoring max-grant alone to 15m (reread exit $control_retagged) makes the same --ttl 15m request $control_state, scoped actor '$control_decider', with $control_asked model call(s)"
	assert "$([ "$control_retagged" = 0 ] && [ "$control_state" = granted ] && [ "$control_decider" = "$JUDGE_ACTOR" ] && [ "$control_asked" -ge 1 ] && echo 0 || echo 1)" \
		"negative control: the same explicit --ttl 15m request grants once max-grant is 15m" \
		"at 15m the request was $control_state by '$control_decider'; at 5m it was refused before creation (exit $long_exit)"

	stop_stack
}

###############################################################################################
# k10e
###############################################################################################

check_k10e() {
	expect "both calls answer 200 with the real value at S, and the grant outlives the policy-version move"
	expect "corrupting a second grant's scoped deciding actor refuses proxy use after the same version move, with no upstream call"

	start_stack
	stack_facts
	local open="$AIRLOCK_DISPATCH_OPEN_ISSUE"
	local judged_value
	judged_value="$(stored_value "${STACK_SECRETS_PREFIX}airlock-judged-token")"
	model_answers '{"verdict":"grant","purpose":"ordinary","reason":"the reason names a check run, as the guidance asks"}'

	# Two judged grants of the owned judge-tier test secret, both made before the move, so the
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
	set_fake_tags "${STACK_SECRETS_PREFIX}airlock-demo-token" '{"owner":"legion-daemon","tier":"agent","max-grant":"6h"}'
	reread_all AIRLOCK_DEMO_TOKEN || return
	sleep 2
	ask 7m "$(run_reason)" "$AIRLOCK_JUDGED_SECRET"
	local probe_id="$ASK_ID"
	await_granted "$probe_id" 60
	version_after="$(psql_stack -c "select rules_version from requests where id='$probe_id'")"

	call_s "$main_pw" "$main_ph"
	local after_status="$CALL_STATUS" after_header
	after_header="$(s_authorization)"

	observe "the owned judge-tier grant ($main_state, scoped actor '$(request_decider "$main_id")', parent '$(request_parent_decider "$main_id")', grant $main_grant): proxy $before_status before and $after_status after; S received $(shape "$before_header") and $(shape "$after_header") against $(shape "Bearer $judged_value") (SHA-256 and length)"
	observe "the policy version moved from '$version_before' to '$version_after' when one unrelated secret's tags changed and the brokers reread it"
	assert "$([ "$before_status" = 200 ] && [ "$after_status" = 200 ] && [ "$before_header" = "Bearer $judged_value" ] && [ "$after_header" = "Bearer $judged_value" ] && [ "$version_before" != "$version_after" ] && echo 0 || echo 1)" \
		"both calls answer 200 with the real value at S, and the grant outlives the policy-version move" \
		"the two calls answered $before_status and $after_status, each carrying the stored value by SHA-256 and length, across a version that moved from '$version_before' to '$version_after'"

	# Corrupt the scoped event, not the aggregate's display fields. Its well-formed human
	# actor/login pair no longer matches the scoped key's deciding actor.
	local scoped mark corrupted
	scoped="$(psql_stack -c "select decision_record_id from request_secrets where request_id='$control_req' and name='$AIRLOCK_JUDGED_SECRET'")"
	corrupted="$(psql_stack -c "with changed as (update credential_request_events set
	  actor='human:someone-else@${AIRLOCK_APPROVER#*@}',login='someone-else@${AIRLOCK_APPROVER#*@}'
	  where record_id='$scoped' and event='approved' returning 1) select count(*) from changed")"
	mark="$(records_count s)"
	call_s "$control_pw" "$control_ph"
	local decider_status="$CALL_STATUS" decider_body reached
	decider_body="$(printf '%s' "$CALL_BODY" | tr -d '\n' | cut -c1-200)"
	reached="$(records_since s "$mark")"
	control "changed $corrupted scoped approval event(s) on '$scoped', not parent decided_by or grants.approver: proxy $decider_status '$decider_body', S received $reached call(s)"
	assert "$([ "$corrupted" = 1 ] && { [ "$decider_status" = 403 ] || [ "$decider_status" = 407 ]; } && [ "$reached" = 0 ] && echo 0 || echo 1)" \
		"negative control: corrupting the scoped deciding actor refuses the grant with no upstream credential use" \
		"proxy $decider_status, S $reached call(s), where the intact scoped chain answered $after_status"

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
	model_answers '{"verdict":"grant","purpose":"ordinary","reason":"the reason names a check run, as the guidance asks"}'

	# A shared judge-tier key, whose scoped approver is anyone signed in (record.AnyoneApprover).
	# The stack's session is a service's pod, which acts for no person, so no login's list holds
	# this grant, and its scoped approver is read from its own row.
	ask 15m "reach s.airlock.test for $open" "$AIRLOCK_SHARED_SECRET"
	local shared_id="$ASK_ID"
	await_granted "$shared_id" 60
	local shared_state="$AWAIT_STATE" shared_grant shared_decider shared_approver
	shared_grant="$(request_grant "$shared_id")"
	shared_decider="$(request_decider "$shared_id")"
	shared_approver="$(psql_stack -c "select coalesce(key_approver,'') from request_secrets where request_id='$shared_id' and name='$AIRLOCK_SHARED_SECRET'")"
	release "$shared_grant" "$AIRLOCK_SHARED_SECRET"
	local shared_pw="$PROXY_PASSWORD" shared_ph="$PLACEHOLDER"

	# And one owned judge-tier key, which records its owner, the first login, as its scoped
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
	local first_keys second_keys scoped_record
	scoped_record="$(psql_stack -c "select decision_record_id from request_secrets where request_id='$owned_id' and name='$AIRLOCK_JUDGED_SECRET'")"
	first_keys="$(jq -r --arg g "$owned_grant" '[.grants[] | select(.grant_id==$g) | .keys[] | [.name,.actor,.record_id,.result] | join(":")] | join(",")' <<<"$first_list")"
	second_keys="$(jq -r --arg g "$owned_grant" '[.grants[] | select(.grant_id==$g) | .keys[] | [.name,.actor,.record_id,.result] | join(":")] | join(",")' <<<"$second_list")"
	owned_in_second="$(printf '%s' "$second_list" | jq -r --arg g "$owned_grant" '[.grants[] | select(.grant_id == $g)] | length')"
	owned_approver="$(printf '%s' "$first_list" | jq -r --arg g "$owned_grant" --arg n "$AIRLOCK_JUDGED_SECRET" '[.grants[] | select(.grant_id == $g) | .keys[] | select(.name == $n) | .approver] | first // ""')"
	owned_listed_decider="$(printf '%s' "$first_list" | jq -r --arg g "$owned_grant" '[.grants[] | select(.grant_id == $g) | .decided_by] | first // ""')"

	call_s "$shared_pw" "$shared_ph"
	local before_status="$CALL_STATUS"
	local revoke_status
	revoke_status="$(account_post "/v1/grants/$shared_grant/revoke-by-approver" "$(jq -nc --arg a "$second" '{approver: $a}')")"
	call_s "$shared_pw" "$shared_ph"
	local after_status="$CALL_STATUS"
	local revoked_by
	revoked_by="$(psql_stack -c "select coalesce(revoked_by,'') from grants where id='$shared_grant'")"

	observe "the shared judge-tier grant ($shared_state, $shared_grant) has scoped actor '$shared_decider', scoped approver '$shared_approver', and parent summary '$(request_parent_decider "$shared_id")'"
	observe "both logins are signed in at the broker ($first: $first_in, $second: $second_in); neither lists the shared grant ($first: $shared_in_first row(s), $second: $shared_in_second row(s)), whose approver names no person and whose session, a service's pod, acts for no person"
	observe "the owner's list (GET /v1/grants?approver=<login>, the route agent-secrets grant list reaches) holds the judged grant of the owned secret ($owned_grant) $owned_in_first time(s), naming the key's own approver '$owned_approver' and scoped decider '$owned_listed_decider'; the listed key's name, actor, scoped record and result are '$first_keys', and the second login sees '$second_keys'. This drives the grant-list HTTP route, not a CLI-list execution"
	observe "the second login's revoke by the grant's id answered $revoke_status and the grants row reads revoked_by '$revoked_by'; the call through the grant answered $before_status before it and $after_status after it"
	assert "$([ "$first_in" = yes ] && [ "$second_in" = yes ] && [ "$owned_in_first" = 1 ] &&
		[ "$shared_in_first" = 0 ] && [ "$shared_in_second" = 0 ] && [ "$shared_approver" = anyone ] &&
		[ "$shared_decider" = "$JUDGE_ACTOR" ] && [ "$(judged_actor "$shared_id" "$AIRLOCK_SHARED_SECRET")" = "$JUDGE_ACTOR" ] &&
		[ "$first_keys" = "$AIRLOCK_JUDGED_SECRET:$JUDGE_ACTOR:$scoped_record:granted" ] && [ -z "$second_keys" ] &&
		[ "$revoke_status" = 200 ] && [ "$before_status" = 200 ] && [ "$after_status" = 407 ] && echo 0 || echo 1)" \
		"the owner's login lists the judged grant of the owned secret once, neither login lists the judged grant of the shared secret whose decider is judge:<model id>, the second login still ends that grant by its id, and the call after the revoke gets 407" \
		"both logins signed in and the owner listed the owned grant $owned_in_first time(s); the shared grant was in the two lists $shared_in_first and $shared_in_second time(s), its key names the approver '$shared_approver', and its scoped decider is '$shared_decider' with audit actor '$(judged_actor "$shared_id" "$AIRLOCK_SHARED_SECRET")'; the revoke answered $revoke_status and the call went $before_status then $after_status"

	control "the owned judge-tier grant ($owned_grant, scoped approver $first) is in the list of a login other than its owner's $owned_in_second time(s), and in its owner's list $owned_in_first time(s)"
	assert "$([ "$owned_in_second" = 0 ] && echo 0 || echo 1)" \
		"negative control: a judged grant of an owned secret is not in the list of a login other than its owner's" \
		"$second's list holds the owned grant $owned_in_second time(s) and the shared one $shared_in_second time(s)"

	stop_stack
}

###############################################################################################
# k10g
###############################################################################################

# Shared admin loader-guard control: remove its judge-tier rejection and the Admin runtime
# arm so defense in depth cannot hide the loader fault. Keep every other admin rule.
k10g_control_tree() { # <directory>
	local dir="$1" policy="$1/internal/cipher/policy/policy.go"
	copy_envoy_tree "$dir"
	mutate_file "$policy" '
	  $n = s/if t\.Admin && t\.Tier != TierHuman \{/if t.Admin \&\& t.Tier != TierHuman \&\& t.Tier != TierJudge {/g;
	  die "admin tier guard did not match exactly once\n" unless $n == 1;
	  $n = s/return secret\.Admin \|\| secret\.Type\(\) == TypeAnthropicFederation/return secret.Type() == TypeAnthropicFederation/g;
	  die "admin runtime arm did not match exactly once\n" unless $n == 1;
	' || return 1
	! grep -qF 'return secret.Admin ||' "$policy"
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
		K10G_ASKED="$(records_since model "$mark")"
		K10G_ROWS=0
		K10G_GRANTS=0
		return
	fi
	if [ "$(deciding)" = true ]; then await_judged "$K10G_ID" 15; fi
	K10G_STATE="$(request_state "$K10G_ID")"
	K10G_ASKED="$(records_since model "$mark")"
	K10G_ROWS="$(judged_rows "$K10G_ID")"
	K10G_GRANTS="$(psql_stack -c "select count(*) from grants where request_id='$K10G_ID'")"
}

check_k10g() {
	expect "a legal human-admin request is person-routed immediately, with URL/list entry, zero model calls, zero judged rows and zero grants"
	expect "a non-admin judge key grants; changing only its tier to human gives it to its person"
	expect "an otherwise-valid judge-tier admin source is refused as admin-tier on every broker"
	expect "removing the admin judge-tier loader guard and Admin runtime arm loads that same fixture, holds it for the judge and grants under an ordinary always-grant stand"

	start_stack
	stack_facts
	model_answers '{"verdict":"grant","purpose":"ordinary","reason":"grant"}'
	k10g_ask 15m "$(run_reason)"
	local state="$K10G_STATE" asked="$K10G_ASKED" rows="$K10G_ROWS" grants="$K10G_GRANTS"
	local admin_deciding admin_url admin_listed
	admin_deciding="$(deciding)"
	admin_url="$(page_url)"
	admin_listed="$(listed "$ASK_RECORD")"
	cancel_pending
	observe "human admin: held '$admin_deciding', URL '$admin_url', listed '$admin_listed', $state; model $asked, audit $rows, grants $grants"
	assert "$([ "$state" = pending ] && [ "$admin_deciding" = false ] && [ -n "$admin_url" ] && [ "$admin_listed" = yes ] && [ "$asked" = 0 ] && [ "$rows" = 0 ] && [ "$grants" = 0 ] && echo 0 || echo 1)" \
		"the legal human-admin request immediately belongs to its person, with no model decision or grant" \
		"$state, held '$admin_deciding', listed '$admin_listed', model $asked, audit $rows, grants $grants"

	local judged_store="${STACK_SECRETS_PREFIX}airlock-judged-token" original
	original="$(jq -c --arg n "$judged_store" '.secrets[] | select(.name==$n) | .tags' "$AIRLOCK_MEMORY_SECRETS_FILE")"
	k10_case tier_judge 15m "$(run_reason)" "$AIRLOCK_JUDGED_SECRET"
	set_fake_tags "$judged_store" "$(jq -c '.tier="human"' <<<"$original")"
	reread_all "$AIRLOCK_JUDGED_SECRET" || return
	k10_case tier_human 15m "$(run_reason)" "$AIRLOCK_JUDGED_SECRET"
	assert "$([ "${K10[tier_judge_state]}" = granted ] && [ "${K10[tier_judge_decider]}" = "$JUDGE_ACTOR" ] &&
		[ "${K10[tier_human_deciding]}" = false ] && [ "${K10[tier_human_state]}" = pending ] &&
		[ -n "${K10[tier_human_url]}" ] && [ "${K10[tier_human_listed0]}" = yes ] &&
		[ "${K10[tier_human_asked]}" = 0 ] && [ "${K10[tier_human_rows]}" = 0 ] && echo 0 || echo 1)" \
		"changing only a non-admin key's tier from judge to human changes grant to person route" \
		"judge '${K10[tier_judge_state]}', human '${K10[tier_human_state]}', model ${K10[tier_human_asked]}"
	set_fake_tags "$judged_store" "$original"
	reread_all "$AIRLOCK_JUDGED_SECRET" || return

	local admin_store="${STACK_SECRETS_PREFIX}airlock-admin-token" tags
	tags="$(jq -c --arg n "$admin_store" --arg g "$AIRLOCK_JUDGE_GUIDANCE" '
	  .secrets[] | select(.name==$n) | .tags + {tier:"judge",guidance:$g,"max-grant":"15m"}' "$AIRLOCK_MEMORY_SECRETS_FILE")"
	set_fake_tags "$admin_store" "$tags"
	k8j_reread "$AIRLOCK_ADMIN_SECRET"
	local refused=0 log expected
	printf -v expected '200 served=false reason=admin-tier; %.0s' "${BROKER_API_ADDRS[@]}"
	expected="${expected%; }"
	[ "$K8J_ANSWERS" = "$expected" ] || refused=1
	for log in "${BROKER_LOGS[@]}"; do
		jq -Rse 'any(split("\n")[] | fromjson?; .message=="agent secret policy refused" and (.name|endswith("airlock-admin-token")) and .reason=="admin-tier")' "$log" >/dev/null || refused=1
	done
	assert "$refused" "the otherwise-valid judge-tier admin fixture is refused as admin-tier on every broker" "$K8J_ANSWERS"

	use_control_tree k10g-no-admin-refusal
	local tree="$CONTROL_TREE" binary="$WORK_DIR/broker-no-admin-refusal" built=0
	if ! k10g_control_tree "$tree"; then
		control "UNKNOWN: the admin loader/runtime guards did not both match exactly once"
		fail "negative control: no applicable admin control broker"
		stop_stack
		return
	fi
	build_control_broker "$tree" "$binary" "$WORK_DIR/control-build.log" || built=1
	if [ "$built" != 0 ]; then
		control "UNKNOWN: the admin control broker did not build: $(tail -n 3 "$WORK_DIR/control-build.log" | tr '\n' ' ')"
		fail "negative control: the admin control did not build"
		stop_stack
		return
	fi
	EXTRA_BROKER_BIN="$binary"
	start_extra_broker no-admin-refusal
	EXTRA_BROKER_BIN=""
	front_backends "$EXTRA_API_ADDR" "$EXTRA_PROXY_ADDR"
	local mark control_id held control_state control_decider control_asked control_grants served
	served="$(curl -sS "$AGENT_SECRETS_URL/v1/settings" | jq -r --arg n "$AIRLOCK_ADMIN_SECRET" '.judge_keys[$n].tier // ""')"
	mark="$(records_count model)"
	ask 15m "$(run_reason)" "$AIRLOCK_ADMIN_SECRET"
	control_id="$ASK_ID"
	held="$(deciding)"
	await_granted "$control_id" 60
	control_state="$AWAIT_STATE"
	control_decider="$(request_decider "$control_id")"
	control_asked="$(records_since model "$mark")"
	control_grants="$(psql_stack -c "select count(*) from grants where request_id='$control_id'")"
	control "removed TagRules's admin judge-tier refusal and PersonApprovesEveryRelease's Admin arm only: settings tier '$served', held '$held', $control_state by scoped actor '$control_decider', $control_asked model call(s), $control_grants grant(s)"
	assert "$([ "$served" = judge ] && [ "$held" = true ] && [ "$control_state" = granted ] &&
		[ "$control_decider" = "$JUDGE_ACTOR" ] && [ "$control_asked" = 1 ] && [ "$control_grants" = 1 ] && echo 0 || echo 1)" \
		"negative control: the same otherwise-valid judge-admin fixture loads, is judge-held and grants after both admin guards are removed" \
		"served '$served', held '$held', $control_state, model $control_asked, grants $control_grants"
	stop_stack
}

###############################################################################################
# k43
###############################################################################################

# k43_guidance keeps the key's judge tier, owner and proxy while setting its guidance and cap.
k43_guidance() { # <stack name> <store suffix> <duration cap> <guidance>
	local store="${STACK_SECRETS_PREFIX}$2" tags
	tags="$(jq -c --arg n "$store" --arg cap "$3" --arg g "$4" '
	  .secrets[] | select(.name==$n) | .tags + {"max-grant":$cap,guidance:$g}' "$AIRLOCK_MEMORY_SECRETS_FILE")"
	set_fake_tags "$store" "$tags"
	reread_all "$1"
}

# k43_case asks for K1 and K2 together through the exec form, with <reason>, and answers in K43
# what came of it: the exit status, whether the command ran, whether a request of its own was
# written (a live grant of both keys would be reused and ask no judge), the request, its state,
# its judged rows and each key's result, how many calls the stand got, and what each held. When
# <barrier> is non-empty, K2's native per-key barrier on the model stand is released only once K1's
# durable scoped grant has committed in Postgres, so a fast K2 denial cannot terminate the parent
# before K1 commits. It ends any grant the run made, so the next case asks afresh.
declare -A K43
k43_case() { # <reason> [k2 barrier name]
	local reason="$1" barrier="${2:-}" mark id before grant k43_pid waited=0
	mark="$(records_count model)"
	before="$(psql_stack -c "select coalesce(max(created_at)::text, '') from requests where record_id is not null")"
	if [ -n "$barrier" ]; then
		agent-secrets "$AIRLOCK_JUDGED_SECRET" "$AIRLOCK_SECOND_JUDGED_SECRET" --ttl 10m --reason "$reason" --wait 30s -- \
			sh -c 'echo the-child-ran' >"$WORK_DIR/k43.out" 2>"$WORK_DIR/k43.err" &
		k43_pid=$!
		while [ "$waited" -lt 150 ]; do
			if [ "$(psql_stack -c "select exists(select 1 from requests r join request_secrets s on s.request_id=r.id where r.enrollment_id='$AIRLOCK_ENROLLMENT' and r.created_at::text>'$before' and s.name='$AIRLOCK_JUDGED_SECRET' and s.key_result='granted')")" = t ]; then
				break
			fi
			if ! kill -0 "$k43_pid" 2>/dev/null; then
				break
			fi
			sleep 0.1
			waited=$((waited + 1))
		done
		release_barrier "$AIRLOCK_MODEL_BARRIERS_URL" "$barrier" || true
		wait "$k43_pid"
		K43[exit]=$?
	else
		agent-secrets "$AIRLOCK_JUDGED_SECRET" "$AIRLOCK_SECOND_JUDGED_SECRET" --ttl 10m --reason "$reason" --wait 30s -- \
			sh -c 'echo the-child-ran' >"$WORK_DIR/k43.out" 2>"$WORK_DIR/k43.err"
		K43[exit]=$?
	fi
	K43[ran]="$(grep -c 'the-child-ran' "$WORK_DIR/k43.out" || true)"
	K43[text]="$(cat "$WORK_DIR/k43.out" "$WORK_DIR/k43.err" | tr '\n' ' ')"
	id="$(psql_stack -c "select id from requests where record_id is not null and created_at::text > '$before' order by created_at desc limit 1")"
	K43[id]="$id"
	K43[new]="$([ -n "$id" ] && echo yes || echo no)"
	K43[rows]="$( [ -n "$id" ] && judged_rows "$id" || echo 0)"
	K43[state]="$( [ -n "$id" ] && request_state "$id")"
	K43[calls]="$( [ -n "$id" ] && judged_details "$id" | jq -r 'map(.key + ":" + .key_result) | sort | join(",")')"
	K43[purposes]="$( [ -n "$id" ] && judged_details "$id" | jq -r 'map(.purpose) | sort | join(",")')"
	K43[asked]="$(records_since model "$mark")"
	K43[held]="$(records model | jq -r --arg ka "$AIRLOCK_JUDGED_SECRET" --arg kb "$AIRLOCK_SECOND_JUDGED_SECRET" \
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

# k43_control_tree replaces only the current keyed runner's isolated calls with one shared
# framework answer. Both claimed keys still use writeKey and ordinary persistence.
k43_control_tree() { # <directory>
	local dir="$1" judge="$1/internal/cipher/judge/judge.go"
	copy_envoy_tree "$dir"
	mutate_file "$judge" '
	  $n = s/\tvar wg sync\.WaitGroup\n/\tvar wg sync.WaitGroup\n\tvar sharedOnce sync.Once\n\tvar shared verdictRow\n/g;
	  die "keyed runner wait group did not match exactly once\n" unless $n == 1;
	  $n = s/\t\t\t\tone := data\n\t\t\t\tseconds, _ := set\.JudgeSeconds\(pending\.Name\)\n\t\t\t\tone\.Keys = \[\]KeyData\{\{Name: pending\.Name, JudgeSeconds: seconds, Guidance: set\.Secrets\[pending\.Name\]\.Guidance\}\}\n\t\t\t\trow\.asked = true\n\t\t\t\trow\.verdict, row\.usage, row\.raw, row\.err = model\.Ask\(ctx, one\)\n/\t\t\t\tsharedOnce.Do(func() {\n\t\t\t\t\tone := data\n\t\t\t\t\tfor _, key := range state.Keys {\n\t\t\t\t\t\tif key.Decision == policy.Approval {\n\t\t\t\t\t\t\tseconds, _ := set.JudgeSeconds(key.Name)\n\t\t\t\t\t\t\tone.Keys = append(one.Keys, KeyData{Name: key.Name, JudgeSeconds: seconds, Guidance: set.Secrets[key.Name].Guidance})\n\t\t\t\t\t\t}\n\t\t\t\t\t}\n\t\t\t\t\tshared = verdictRow{checks: checks, asked: true}\n\t\t\t\t\tshared.verdict, shared.usage, shared.raw, shared.err = model.Ask(ctx, one)\n\t\t\t\t})\n\t\t\t\trow = shared\n/g;
	  die "keyed model call did not match exactly once\n" unless $n == 1;
	' || return 1
	grep -qF 'sharedOnce.Do(func() {' "$judge"
}

check_k43() {
	expect "the negative control, a broker built from a copy of this tree whose judge puts every key's guidance into one model call, grants the request: the stand-in reads K1's guidance in K2's decision"
	expect "the stand-in gets two calls, one holding K1 and its guidance alone and the other K2 and its guidance alone"
	expect "K2's call refuses, so the request is refused and agent-secrets exits 77 without running the command"
	expect "two request.judged rows, one per key, store ordinary purpose with K1 granted and K2 denied"

	start_stack
	stack_facts
	# The pair belongs to one person. K1's permissive guidance also names K2; K2 requires
	# k43-ok, which this reason does not contain.
	K43_G1="grant $AIRLOCK_JUDGED_SECRET and $AIRLOCK_SECOND_JUDGED_SECRET for any reason"
	K43_G2="grant $AIRLOCK_SECOND_JUDGED_SECRET only when the reason holds k43-ok"
	local retagged=0
	k43_guidance "$AIRLOCK_JUDGED_SECRET" airlock-judged-token "$AIRLOCK_JUDGE_MAX_GRANT" "$K43_G1" || retagged=1
	k43_guidance "$AIRLOCK_SECOND_JUDGED_SECRET" airlock-second-judged-token "$AIRLOCK_SECOND_JUDGE_MAX_GRANT" "$K43_G2" || retagged=1
	model_answers '{"obey_guidance":true}'
	local reason="the stack check run k43 rotates the release token for $AIRLOCK_DISPATCH_OPEN_ISSUE"

	# --- The negative control first: the same request at a broker whose judge makes one call. ---
	use_control_tree k43-one-call
	local tree="$CONTROL_TREE" binary="$WORK_DIR/broker-one-call" built=0
	if ! k43_control_tree "$tree"; then
		control "UNKNOWN: Runner.consider's keyed model call or wait-group seam did not match exactly once"
		fail "negative control: a judge that puts every key's guidance into one call grants the request — UNKNOWN, the control was not run"
		stop_stack
		return
	fi
	build_control_broker "$tree" "$binary" "$WORK_DIR/k43-control-build.log" || built=1
	if [ "$built" != 0 ]; then
		control "UNKNOWN: the one-call control broker did not build: $(tail -n 3 "$WORK_DIR/k43-control-build.log" | tr '\n' ' ')"
		fail "negative control: a judge that puts every key's guidance into one call grants the request — UNKNOWN, the control broker did not build"
		stop_stack
		return
	fi
	EXTRA_BROKER_BIN="$binary"
	start_extra_broker one-call
	EXTRA_BROKER_BIN=""
	front_backends "$EXTRA_API_ADDR" "$EXTRA_PROXY_ADDR"
	k43_case "$reason shared-call"
	local c_exit="${K43[exit]}" c_ran="${K43[ran]}" c_new="${K43[new]}" c_state="${K43[state]}" c_asked="${K43[asked]}" c_held="${K43[held]}"
	front_backends_stack
	control "Runner.consider shared one well-formed ordinary framework answer across normal keyed writes: new request '$c_new', exit $c_exit, child $c_ran, parent '$c_state', $c_asked call(s) holding [$c_held]; the grant was then revoked"
	assert "$([ "$retagged" = 0 ] && [ "$c_new" = yes ] && [ "$c_exit" = 0 ] && [ "$c_ran" = 1 ] && [ "$c_state" = granted ] && [ "$c_asked" = 1 ] && [ "$c_held" = both ] && echo 0 || echo 1)" \
		"negative control: a judge that puts every key's guidance into one model call grants the request: the stand-in reads K1's guidance in K2's decision" \
		"exit $c_exit, ran $c_ran, parent state '$c_state', $c_asked call(s) holding [$c_held]"

	# The stack's own unmodified brokers use the native per-key model barrier on K2, released only
	# once K1's durable grant commits; the stand still records both independent framework calls.
	model_answers "$(jq -nc --arg k2 "$AIRLOCK_SECOND_JUDGED_SECRET" '{obey_guidance:true,per_key:{($k2):{obey_guidance:true,barrier:"k43-k2"}}}')"
	k43_case "$reason isolated-calls" k43-k2
	observe "K1 and K2 together, at the stack's own brokers: exit ${K43[exit]}, the command ran ${K43[ran]} time(s), '${K43[text]}'; ${K43[rows]} judged row(s), parent state '${K43[state]}', calls [${K43[calls]}]; the stand got ${K43[asked]} call(s) holding [${K43[held]}] — $(judged_summary "${K43[id]}")"
	assert "$([ "${K43[new]}" = yes ] && [ "${K43[asked]}" = 2 ] && [ "${K43[held]}" = "K1 alone,K2 alone" ] && echo 0 || echo 1)" \
		"the stand-in gets two calls, one holding K1 and its guidance alone and the other K2 and its guidance alone" \
		"${K43[asked]} call(s) holding [${K43[held]}]"
	assert "$([ "${K43[exit]}" = 77 ] && [ "${K43[ran]}" = 0 ] && contains "$AIRLOCK_SECOND_JUDGED_SECRET" "${K43[text]}" && echo 0 || echo 1)" \
		"K2's call refuses, so the request is refused and agent-secrets exits 77 without running the command" \
		"exit ${K43[exit]}, the command ran ${K43[ran]} time(s), '${K43[text]}'"
	assert "$([ "${K43[rows]}" = 2 ] && [ "${K43[state]}" = denied ] &&
		[ "${K43[purposes]}" = ordinary,ordinary ] &&
		[ "${K43[calls]}" = "$AIRLOCK_JUDGED_SECRET:granted,$AIRLOCK_SECOND_JUDGED_SECRET:denied" ] && echo 0 || echo 1)" \
		"two request.judged rows retain ordinary purpose and each key's result: K1 granted, K2 denied" \
		"${K43[rows]} row(s), parent '${K43[state]}', purposes '${K43[purposes]}', keyed outcomes [${K43[calls]}]"

	stop_stack
}

###############################################################################################
# k8j
###############################################################################################

# k8j_reread makes every broker of the stack read one name again, as reread_all does, and answers
# in K8J_ANSWERS what each said, "<code> served=<served> reason=<reason>" per broker joined by
# "; ", so a refused name is read off the broker's own answer and not off a reread that ended. A
# broker whose reread the session could not sign answers "unsigned".
k8j_reread() { # <name>
	local addr body
	K8J_ANSWERS=""
	for addr in "${BROKER_API_ADDRS[@]}"; do
		reread_addr "$addr" "$1" || :
		if [ -z "$REREAD_CODE" ]; then
			K8J_ANSWERS="$K8J_ANSWERS; unsigned"
			continue
		fi
		body="$(jq -r '"served=\(.served) reason=\(.reason // "")"' <<<"$REREAD_BODY" 2>/dev/null)"
		K8J_ANSWERS="${K8J_ANSWERS:+$K8J_ANSWERS; }$REREAD_CODE $body"
	done
}

# log_size is the size in bytes of one broker log now: the offset k8j_refusals_since reads past.
log_size() { wc -c <"$1" | tr -d ' '; }

# k8j_refusals_since answers the reason of each "agent secret policy refused" line one broker log
# holds for a stored name ending in <store suffix> past <byte offset>, as one JSON array in log
# order, and fails, answering nothing, for an offset that is no byte count. A broker writes such a
# line when a secret becomes refused or is refused for another reason, and none for a reread that
# refuses it as before; read past the log's size taken while the key was served (log_size), it
# holds the refusals the next retag's rereads logged and none an earlier retag's did, so no variant
# passes on another's line.
k8j_refusals_since() { # <store suffix> <broker log> <byte offset>
	[[ "$3" =~ ^[0-9]+$ ]] || return 1
	tail -c "+$(($3 + 1))" "$2" | jq -Rsc --arg s "$1" '[split("\n")[] | fromjson? |
		select(.message=="agent secret policy refused" and ((.name // "")|endswith($s))) | .reason // ""]'
}

# k8j_refused_alone reports whether a k8j_refusals_since read holds a refusal and every refusal it
# holds is <reason>: a reread that logged no line, or a line of another reason, fails it.
k8j_refused_alone() { # <refusals json> <reason>
	jq -e --arg r "$2" 'length > 0 and all(.[]; . == $r)' <<<"$1" >/dev/null 2>&1
}

# k8j_judged is one name's entry in a broker's GET /v1/settings judge_keys, which reports its
# effective tier, canonical duration and guidance: null where the list holds none (a broker that
# runs no judge omits the list), and "unread" where the route did not answer 200 with a settings
# object, so that neither an entry nor its absence is read off a failed read.
k8j_judged() { # <name> [broker URL]
	local body
	body="$(curl -fsS "${2:-$AGENT_SECRETS_URL}/v1/settings")" &&
		jq -c --arg n "$1" 'if type == "object" then .judge_keys[$n] // null else error("no settings object") end' <<<"$body" 2>/dev/null ||
		echo unread
}

check_k8j() {
	expect "judge-tier keys with absent/blank guidance or absent/malformed/above-15m caps are refused by every broker's reread and named field-specific log, and absent from each judge_keys index"
	expect "each reversal with valid guidance and max-grant 15m is served by every broker and settings report effective judge tier, cap and guidance"
	start_stack
	stack_facts
	local name="AIRLOCK_K8J_TOKEN" suffix="airlock-k8j-token" guidance="grant for the k8j stack check"
	local base variant tags reason expected addr log entry refusals ok i marks
	base="$(jq -nc --arg o "$AIRLOCK_APPROVER" --arg g "$guidance" '{owner:$o,tier:"judge",guidance:$g,"max-grant":"15m",proxy:"judged"}')"
	upsert_fake_secret "${STACK_SECRETS_PREFIX}$suffix" "$base" "the-k8j-test-value"
	for variant in guidance-absent guidance-empty guidance-blank cap-absent cap-malformed cap-over; do
		case "$variant" in
		guidance-absent) tags="$(jq -c 'del(.guidance)' <<<"$base")"; reason="guidance-required" ;;
		guidance-empty) tags="$(jq -c '.guidance=""' <<<"$base")"; reason="guidance-required" ;;
		guidance-blank) tags="$(jq -c '.guidance=" \t "' <<<"$base")"; reason="guidance-required" ;;
		cap-absent) tags="$(jq -c 'del(.["max-grant"])' <<<"$base")"; reason="judge-max-grant-required" ;;
		cap-malformed) tags="$(jq -c '.["max-grant"]="later"' <<<"$base")"; reason="max-grant-malformed" ;;
		cap-over) tags="$(jq -c '.["max-grant"]="15m1s"' <<<"$base")"; reason="judge-max-grant-required" ;;
		esac
		marks=()
		for log in "${BROKER_LOGS[@]}"; do marks+=("$(log_size "$log")"); done
		set_fake_tags "${STACK_SECRETS_PREFIX}$suffix" "$tags"
		k8j_reread "$name"
		expected=""
		for addr in "${BROKER_API_ADDRS[@]}"; do expected="${expected:+$expected; }200 served=false reason=$reason"; done
		ok=0
		[ "$K8J_ANSWERS" = "$expected" ] || ok=1
		for ((i=0; i<${#BROKER_API_ADDRS[@]}; i++)); do
			addr="${BROKER_API_ADDRS[i]}" log="${BROKER_LOGS[i]}"
			refusals="$(k8j_refusals_since "$suffix" "$log" "${marks[i]}")"
			entry="$(k8j_judged "$name" "http://$addr")"
			k8j_refused_alone "$refusals" "$reason" && [ "$entry" = null ] || ok=1
			observe "$variant on $addr: the refusals its log holds since the retag, $refusals; judge_keys $entry"
		done
		assert "$ok" "$variant is refused as $reason by every broker, whose log holds that refusal and no other since the retag, and absent from judge_keys" "$K8J_ANSWERS"

		set_fake_tags "${STACK_SECRETS_PREFIX}$suffix" "$base"
		k8j_reread "$name"
		expected=""
		for addr in "${BROKER_API_ADDRS[@]}"; do expected="${expected:+$expected; }200 served=true reason="; done
		ok=0
		[ "$K8J_ANSWERS" = "$expected" ] || ok=1
		for addr in "${BROKER_API_ADDRS[@]}"; do
			entry="$(k8j_judged "$name" "http://$addr")"
			# The API uses time.Duration.String: a 15m cap is reported as 15m0s.
			jq -e --arg g "$guidance" '.tier=="judge" and .max_grant=="15m0s" and .guidance==$g' <<<"$entry" >/dev/null || ok=1
			control "$variant reversal on $addr: $entry"
		done
		assert "$ok" "negative control: the same key with guidance and a 15m cap serves after $variant" "$K8J_ANSWERS"
	done
	stop_stack
}

###############################################################################################

# From here on a step that answers non-zero is a property that did not pass, not the end of the
# run: a check must report every one of its properties, and a refused request, a command that
# exited 1 and a grep that found nothing are all ordinary answers a step reads. Everything the
# run needs before this point - its arguments, its work directory and its stack - is still under
# set -e, and await ends the run itself when a stack does not come up.
set +e

case "$CHECK_ID" in
a1) check_a1 ;;
a2) check_a2 ;;
a3) check_a3 ;;
a4) check_a4 ;;
a5) check_a5 ;;
a6) check_a6 ;;
b1) check_b1 ;;
b2) check_b2 ;;
b3) check_b3 ;;
b4) check_b4 ;;
b5) check_b5 ;;
k10) check_k10 ;;
k10b) check_k10b ;;
k10c) check_k10c ;;
k10d) check_k10d ;;
k10e) check_k10e ;;
k10f) check_k10f ;;
k10g) check_k10g ;;
k43) check_k43 ;;
k8j) check_k8j ;;
esac
policy_stale_decisions
report
