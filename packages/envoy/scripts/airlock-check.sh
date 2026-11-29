#!/usr/bin/env bash
# legion: tool - reads the airlock's capacity (check k9: under a ten-minute load of generated traffic no call fails, the proxy adds at most 100 ms at the median against a plain tunnel, and each broker process stays inside the CPU and memory the document allows it) and drives the anthropic kind end to end on a local stack (check k47), for an operator or an implementer who reads either by hand.
# packages/envoy/scripts/airlock-check.sh
#
# Runs one before_merge check of the airlock's verification document end to end and says
# whether it passed, so that the implementer and the tester run the same command and read the
# same evidence. No CI job runs it: it is a reading a person takes, of what a stack under load
# costs (k9) and of the anthropic kind against the stands (k47).
#
# The document's other checks are tests CI runs: k1's memory and file scan is a row of
# TestExecFormRunsACommandForANameBehindTheAirlock (cmd/cipher); k3, k4, k5 and k8a are
# TestAMethodOrPathTheEntryDoesNotAllowIsRefused and TestTheProxyRefusesTheAddressesItMustNeverDial
# (internal/cipher/proxy), TestARereadOfASecretReachesTheAirlocksProxy and
# TestProfilesCheckRefusesAFileTheBrokerWouldNotServe (cmd/cipherd); the swaps k6 and k7 drove
# real clients through are the proxy's Azure, AWS, GitHub App and gRPC tests; k15 is ci.yaml's
# airlock-lean job and scripts/airlock-mutants.sh. k2 was a one-time check of a release from
# before the airlock.
#
# What one run proves is the check's own sentence and nothing wider. The script starts the
# local stack the check needs (scripts/dev-airlock.sh, with the options that check's negative
# control asks for), runs the check's steps against it, runs the negative control, stops the
# stack, and prints:
#
#   - a result block to paste into `dispatch result`: what the check expected, what this run
#     observed, and what the negative control did;
#   - one PASS: or FAIL: line for each property the check's outcome sentence names, and one for
#     its negative control, because a control that does not behave as the check says leaves the
#     check proving nothing;
#   - one last line, `check <id>: passed`, `check <id>: failed (<n> of <m>)`, or, when every
#     property it judged passed and one it could not judge (an UNKNOWN: or DEFERRED: line, a
#     property this head does not build), `check <id>: not every property judged (...)`, which is
#     no pass.
#
# No line it prints is a credential. A value is compared by its SHA-256 (the first 16 hex
# digits) and its length, and every line that compares one says so; that is a rule of the
# verification document itself, and it holds for the stand-in values of a local stack too.
#
# It never edits the stack's profiles file (AIRLOCK_PROFILES_FILE, which dev-airlock.sh writes
# and each broker reads once, at boot): a control that needs other kinds, other profiles, other
# proxy settings or other code is a second broker process this script starts on the stack's own
# database, certificate authority and stand-ins, with a profiles file of its own, that one
# setting changed, or a binary built from a copy of this module with one defect put in.
#
# Usage: packages/envoy/scripts/airlock-check.sh <id> [--keep-stack]
#        <id> is k9 or k47. --keep-stack leaves the stack and the work directory up for a person
#        to look at a failure with. --help prints this usage. A usage error exits 2.
#
# Needs bash, curl, jq, python3, openssl and node; k9 needs git, and k47 builds two control
# brokers with go. DEV_BROKER_POSTGRES_URL is passed to dev-airlock.sh as it is, so a pod with
# no container runtime names its test server there.
#
# k9 is a long run: ten minutes of connections and two stacks, about twenty-five minutes in all.
# k47 builds two brokers and approves four grants, about ten minutes.
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ENVOY_DIR="$(cd "$SCRIPT_DIR/.." && pwd)"
# A broker this script starts gets the stack broker's environment through its own environment,
# never through a process's arguments (exec_with_env, broker_env_of, with_broker_env).
# shellcheck source-path=SCRIPTDIR source=lib/exec-env.sh
source "$SCRIPT_DIR/lib/exec-env.sh"

usage() {
	cat <<'EOF'
usage: airlock-check.sh <id> [--keep-stack]

Runs one before_merge check of the airlock's verification document and prints, for each
property the check's outcome sentence names, what it expected beside what it got.

  <id>           k9 or k47
  --keep-stack   leave the stack and this run's work directory up, to look at a failure with
  --help         print this

It exits 0 only when every property passed, 1 when one did not, 2 on a usage error, and 3 when
every property it judged passed and one it could not judge here (an UNKNOWN: or DEFERRED: line),
which is no pass. k9 takes about twenty-five minutes and k47 about ten.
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
		echo "airlock-check: unexpected option $1" >&2
		usage >&2
		exit 2
		;;
	*)
		if [ -n "$CHECK_ID" ]; then
			echo "airlock-check: one check id at a time, not $CHECK_ID and $1" >&2
			usage >&2
			exit 2
		fi
		CHECK_ID="$1"
		;;
	esac
	shift
done

if [ -z "$CHECK_ID" ]; then
	echo "airlock-check: name the check to run" >&2
	usage >&2
	exit 2
fi

case "$CHECK_ID" in
k9 | k47) ;;
*)
	echo "airlock-check: $CHECK_ID is no check this script runs; it holds k9 and k47" >&2
	usage >&2
	exit 2
	;;
esac

WORK_DIR="$(mktemp -d "${TMPDIR:-/tmp}/airlock-check-$CHECK_ID.XXXXXX")"
STACK_LOG="$WORK_DIR/stack.log"
STACK_PID=""
EXTRA_BROKER_PIDS=()
HELPER_PIDS=()

cleanup() {
	local pid
	for pid in "${HELPER_PIDS[@]+"${HELPER_PIDS[@]}"}" "${EXTRA_BROKER_PIDS[@]+"${EXTRA_BROKER_PIDS[@]}"}"; do
		if [ -n "$pid" ] && kill -0 "$pid" 2>/dev/null; then
			kill "$pid" 2>/dev/null || true
			wait "$pid" 2>/dev/null || true
		fi
	done
	if [ "$KEEP_STACK" = true ] && [ -n "$STACK_PID" ]; then
		echo "airlock-check: the stack is still up (dev-airlock.sh pid $STACK_PID, log $STACK_LOG);" >&2
		echo "airlock-check: stop it with kill $STACK_PID, which drops its databases" >&2
		return
	fi
	# SIGTERM, never SIGKILL: dev-airlock.sh's own EXIT trap is what stops its processes and
	# drops the two databases it made.
	if [ -n "$STACK_PID" ] && kill -0 "$STACK_PID" 2>/dev/null; then
		kill "$STACK_PID" 2>/dev/null || true
		wait "$STACK_PID" 2>/dev/null || true
	fi
	if [ "$KEEP_STACK" = true ]; then
		echo "airlock-check: work directory kept at $WORK_DIR" >&2
	else
		rm -rf "$WORK_DIR"
	fi
}
trap cleanup EXIT

# --- What a run says -----------------------------------------------------------------------
#
# Three lists make the result block, and three counters make the verdict. A property is recorded
# with pass or fail, or, when this head does not build what it is about, as not judged: an
# UNKNOWN: line (unknown) or a DEFERRED: line naming the slice that builds it (deferred). A
# property not judged is never a pass: a run with one ends "not every property judged" and
# exits 3, so nothing reads it as a check that passed.

EXPECTED=()
OBSERVED=()
CONTROL=()
PASSED=0
TOTAL=0
NOT_JUDGED=0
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

unknown() {
	NOT_JUDGED=$((NOT_JUDGED + 1))
	VERDICTS+=("UNKNOWN: $1")
}

deferred() { # <what the property is> <the slice that builds it> <what was seen>
	NOT_JUDGED=$((NOT_JUDGED + 1))
	VERDICTS+=("DEFERRED: $1 — deferred to $2: $3")
}

# judge records one property from a condition the caller has already evaluated: "0" passes and
# anything else, an empty answer included, fails. A step that could not be evaluated at all is
# a property that was not proved, which is a failure and never a silent pass.
judge() { # <status> <what the property is> <what was seen>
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
	if [ "$TOTAL" -eq 0 ] && [ "$NOT_JUDGED" -eq 0 ]; then
		echo "check $CHECK_ID: UNKNOWN: no property was judged, so nothing passed"
		return 3
	fi
	if [ "$PASSED" -eq "$TOTAL" ] && [ "$NOT_JUDGED" -eq 0 ]; then
		echo "check $CHECK_ID: passed"
		return 0
	fi
	if [ "$PASSED" -eq "$TOTAL" ]; then
		echo "check $CHECK_ID: not every property judged ($PASSED passed, $NOT_JUDGED not judged here)"
		return 3
	fi
	echo "check $CHECK_ID: failed ($((TOTAL - PASSED)) of $TOTAL$([ "$NOT_JUDGED" -gt 0 ] && printf ', %d not judged' "$NOT_JUDGED"))"
	return 1
}

# --- Comparing a value without printing it ---------------------------------------------------
#
# Every comparison in this script is by SHA-256 and length, and every line that makes one says
# so. digest answers the first 16 hex digits of a value's SHA-256, which is far more than two
# values of one run ever share and far too little to be the value.

digest() { printf '%s' "$1" | sha256sum | cut -c1-16; }
shape() { printf 'len=%d sha256=%s' "${#1}" "$(digest "$1")"; }

# contains reports whether haystack holds needle, without either reaching the output.
contains() { case "$2" in *"$1"*) return 0 ;; *) return 1 ;; esac; }

# --- The stack ---------------------------------------------------------------------------------

# await waits for a line a process logs, and ends the run the moment that process dies: a
# stack that never came up proves nothing, and the check's own steps would each fail with a
# reason that is not the check's.
await() { # <what> <seconds> <log> <pattern> <pid>
	local i
	for ((i = 0; i < $2 * 2; i++)); do
		if grep -qE "$4" "$3" 2>/dev/null; then return 0; fi
		if ! kill -0 "$5" 2>/dev/null; then
			echo "airlock-check: $1 exited before it was ready; see $3" >&2
			tail -n 20 "$3" >&2 || true
			exit 1
		fi
		sleep 0.5
	done
	echo "airlock-check: $1 was not ready within $2 seconds; see $3" >&2
	exit 1
}

# start_stack runs dev-airlock.sh with the options its caller names, waits for its banner, and
# exports everything that banner names. dev-broker.sh's own export block is in the same log and
# is read first, so where the two name one variable the airlock's wins, as the banner says.
start_stack() {
	echo "airlock-check: starting the stack (dev-airlock.sh $*)..." >&2
	: >"$STACK_LOG"
	bash "$SCRIPT_DIR/dev-airlock.sh" "$@" >"$STACK_LOG" 2>&1 &
	STACK_PID=$!
	await "the stack" 900 "$STACK_LOG" '^dev-airlock: ready\.$' "$STACK_PID"
	eval "$(sed -n 's/^  \(export [A-Z][A-Z_0-9]*=.*\)$/\1/p' "$STACK_LOG")"
	mapfile -t BROKER_API_ADDRS < <(sed -n 's/^  broker [0-9]*: *api \([^,]*\),.*/\1/p' "$STACK_LOG")
	mapfile -t BROKER_PROXY_ADDRS < <(sed -n 's/^  broker [0-9]*:.*proxy \([^,]*\),.*/\1/p' "$STACK_LOG")
	BROKER_BIN="$DEV_BROKER_DIR/bin/broker"
	# dev-broker.sh builds this binary with the rest of the stack's binaries, under the work
	# directory its own banner named. Three of this script's steps are subcommands of it.
	STANDS_BIN="$DEV_BROKER_DIR/bin/dev-airlock-stands"
	echo "airlock-check: the stack is up (${#BROKER_API_ADDRS[@]} brokers, work directory $AIRLOCK_DIR)" >&2
}

# stop_stack stops this run's own extra brokers first and then dev-airlock.sh. The order
# matters: a broker of this script's still holding a connection to the stack's database keeps
# dev-airlock.sh's own cleanup from dropping it, and the database is left behind on the server.
stop_stack() {
	if [ "$KEEP_STACK" = true ]; then return 0; fi
	local pid
	for pid in "${EXTRA_BROKER_PIDS[@]+"${EXTRA_BROKER_PIDS[@]}"}"; do
		if [ -n "$pid" ] && kill -0 "$pid" 2>/dev/null; then
			kill "$pid" 2>/dev/null || true
			wait "$pid" 2>/dev/null || true
		fi
	done
	EXTRA_BROKER_PIDS=()
	if [ -n "$STACK_PID" ] && kill -0 "$STACK_PID" 2>/dev/null; then
		echo "airlock-check: stopping the stack..." >&2
		kill "$STACK_PID" 2>/dev/null || true
		wait "$STACK_PID" 2>/dev/null || true
	fi
	STACK_PID=""
}

# broker_env answers, in BROKER_ENV, the environment of a broker like the stack's own with the
# caller's overrides on top, one NAME=value entry each (lib/exec-env.sh's broker_env_of). It is
# read out of the first stack broker's /proc/<pid>/environ rather than spelled here, so that a
# broker this script starts can never lack a setting dev-airlock.sh gave the stack's. That
# script's own launcher is the one that has to spell the environment: it starts the first broker
# and has nothing to copy from. A broker is started with it through lib/exec-env.sh's
# with_broker_env, in its own environment and in no process's arguments, since the stack broker's
# environment holds its database URL, password and all.
broker_env() { # <VAR=value>...
	local pid
	pid="$(sed -n 's/^  broker [0-9]*:.*pid \([0-9]*\),.*/\1/p' "$STACK_LOG" | head -n 1)"
	broker_env_of "$pid" "$@"
}

# start_extra_broker starts one more broker process beside the stack's, on its database, profiles
# file, certificate authority and stand-ins, with the environment the caller adds on top, and
# answers its API and proxy addresses in EXTRA_API_ADDR and EXTRA_PROXY_ADDR. It is how a control
# that turns one proxy setting off is run: the stack's own brokers keep the setting, and the
# command's HTTPS_PROXY is pointed at this one for that step alone. EXTRA_BROKER_BIN is the binary
# it runs, the stack's own when the caller sets none: k47's controls are brokers built from a copy
# of this module with one defect put in, which no setting stands in for, and everything else
# about that process - the database, the profiles file, the memory store, the identities - has to
# stay the stack's. lib/check-stack.sh's start_extra_broker is the same device.
start_extra_broker() { # <name> <VAR=value>...
	local name="$1"
	shift
	local log="$WORK_DIR/broker-$name.log"
	: >"$log"
	# Three ports the system picks, so this one never collides with the broker it was copied from.
	broker_env BROKER_LISTEN_ADDR="127.0.0.1:0" BROKER_AIRLOCK_LISTEN_ADDR="127.0.0.1:0" BROKER_METRICS_LISTEN_ADDR="127.0.0.1:0" "$@"
	( with_broker_env "${EXTRA_BROKER_BIN:-$BROKER_BIN}" ) >"$log" 2>&1 &
	local pid=$!
	EXTRA_BROKER_PIDS+=("$pid")
	await "the $name broker" 120 "$log" '"message":"airlock proxy listening"' "$pid"
	EXTRA_API_ADDR="$(logged_addr 'broker listening' "$log")"
	EXTRA_PROXY_ADDR="$(logged_addr 'airlock proxy listening' "$log")"
}

# front_backends points the stack's two fronts at one API address and one proxy address, so a
# command whose AGENT_SECRETS_URL and HTTPS_PROXY are the fronts - every agent-secrets run - is
# served by a broker this script started. The broker's public URL is the front's, so a session's
# proofs, which are signed for that URL, verify at it. front_backends_stack points them back at
# the stack's own brokers. Each front rereads its backends file when it changes; a moment is
# enough for both to have read it.
front_backends() { # <api addr> <proxy addr>
	printf '%s\n' "$1" >"$AIRLOCK_DIR/api-backends"
	printf '%s\n' "$2" >"$AIRLOCK_DIR/proxy-backends"
	sleep 2
}
front_backends_stack() {
	printf '%s\n' "${BROKER_API_ADDRS[@]}" >"$AIRLOCK_DIR/api-backends"
	printf '%s\n' "${BROKER_PROXY_ADDRS[@]}" >"$AIRLOCK_DIR/proxy-backends"
	sleep 2
}

# logged_addr answers the addr field of the first line of a broker's log whose message is the one
# named, or nothing. The broker logs one JSON object per line, and a line still being written
# parses as nothing, so half an address is never read as the whole one.
logged_addr() { # <message> <log>
	jq -Rnr --arg message "$1" '[inputs | fromjson? | select(.message == $message) | .addr][0] // empty' "$2" || true
}

# stack_facts reads the few settings a second broker and the memory store need and that the
# banner does not name: the namespace prefix the brokers serve (their own /v1/settings route), and
# the resolve and dial-allow lists, which are the stack's bound hosts on their own loopback
# addresses.
stack_facts() {
	local settings
	settings="$(curl -sS "$AGENT_SECRETS_URL/v1/settings")"
	STACK_SECRETS_PREFIX="$(printf '%s' "$settings" | jq -r .secrets_prefix)"
	STACK_DIAL_ALLOW=""
	STACK_RESOLVE=""
	local host addr
	while read -r host addr; do
		[ -n "$host" ] || continue
		STACK_DIAL_ALLOW="${STACK_DIAL_ALLOW:+$STACK_DIAL_ALLOW }$host:443"
		STACK_RESOLVE="${STACK_RESOLVE:+$STACK_RESOLVE }$host=$addr"
	done <<-EOF
		s.airlock.test 127.0.0.2
		t.airlock.test 127.0.0.3
		microsoft.airlock.test 127.0.0.4
		azure-resource.airlock.test 127.0.0.4
		aws.airlock.test 127.0.0.5
		api.anthropic.com 127.0.0.6
	EOF
}

# --- Talking to the brokers --------------------------------------------------------------------

# release asks for a grant of one name and releases it as the CLI does, leaving the raw answer
# in RELEASE_JSON and the grant's placeholder, proxy password and id in three variables. The
# placeholder and the password never reach the output.
release() { # <name> <ttl>
	RELEASE_REQUEST="$(agent-secrets request "$1" --ttl "$2" --json 2>"$WORK_DIR/request.err")" || {
		echo "airlock-check: the request for $1 failed:" >&2
		cat "$WORK_DIR/request.err" >&2
		return 1
	}
	GRANT_ID="$(printf '%s' "$RELEASE_REQUEST" | jq -r '.grant_id // ""')"
	[ -n "$GRANT_ID" ] && [ "$GRANT_ID" != null ] || {
		echo "airlock-check: the request for $1 was not granted: $(printf '%s' "$RELEASE_REQUEST" | jq -r .state)" >&2
		return 1
	}
	release_values "$1"
}

# release_values releases GRANT_ID's values as the CLI does (POST /v1/grants/{id}/values, signed by
# the session), leaving the raw answer in RELEASE_JSON and <name>'s placeholder and the proxy
# password in two variables.
release_values() { # <name>
	local url proof
	url="$AGENT_SECRETS_URL/v1/grants/$GRANT_ID/values"
	proof="$(agent-secrets sign --method POST --url "$url")"
	RELEASE_JSON="$(curl -sS -X POST -H "Proof: $proof" "$url")"
	PLACEHOLDER="$(printf '%s' "$RELEASE_JSON" | jq -r --arg n "$1" '.airlock.names[$n].value // ""')"
	PROXY_PASSWORD="$(printf '%s' "$RELEASE_JSON" | jq -r '.airlock.proxy_password // ""')"
}

# release_approved is release for a human-tier name: the request waits for its person, so this
# approves it on the broker's page as the stack's person does (approve_record), waits for its
# grant, and releases it. A live grant of the name and lifetime is handed back with no request
# (the broker's reuse), and is released as it is. It answers 1, with RELEASE_JSON empty, when no
# grant came within a minute.
release_approved() { # <name> <ttl> <reason>
	RELEASE_JSON="" PLACEHOLDER="" PROXY_PASSWORD="" GRANT_ID=""
	# A pending request exits non-zero, which is no failure here: its state is read below.
	RELEASE_REQUEST="$(agent-secrets request "$1" --ttl "$2" --reason "$3" --json 2>"$WORK_DIR/request.err")"
	GRANT_ID="$(printf '%s' "$RELEASE_REQUEST" | jq -r '.grant_id // ""' 2>/dev/null)"
	if [ -z "$GRANT_ID" ]; then
		local request record i
		request="$(printf '%s' "$RELEASE_REQUEST" | jq -r '.request_id // ""' 2>/dev/null)"
		record="$(printf '%s' "$RELEASE_REQUEST" | jq -r '.approve_url // ""' 2>/dev/null | grep -o '[0-9a-f]\{64\}' | head -n 1)"
		[ -n "$request" ] && [ -n "$record" ] || {
			echo "airlock-check: the request for $1 is neither granted nor waiting for a person: $(cat "$WORK_DIR/request.err")" >&2
			return 1
		}
		approve_record "$record" >/dev/null 2>&1 || true
		for ((i = 0; i < 60; i++)); do
			GRANT_ID="$(agent-secrets status "$request" --json 2>/dev/null | jq -r '.grant_id // ""')"
			[ -n "$GRANT_ID" ] && break
			sleep 1
		done
	fi
	[ -n "$GRANT_ID" ] || {
		echo "airlock-check: the request for $1 was not granted within a minute of its approval" >&2
		return 1
	}
	release_values "$1"
}

# proxy_for is the proxy URL of this grant at one address, credential and all. It is never
# printed, and never a command's argument, which every process of the pod reads in
# /proc/<pid>/cmdline: dev-airlock-stands load reads it from --proxy-file, given as a <(…) path.
proxy_for() { printf 'http://agent-secrets:%s@%s' "$PROXY_PASSWORD" "$1"; }

records() { curl -sS "$AIRLOCK_RECORDS_URL/records/$1"; }
records_count() { records "$1" | jq 'length'; }

# stored_value is what the memory store holds for one name, read straight out of the file so a
# comparison is against the store and not against a string this script carries.
stored_value() { jq -r --arg n "$1" '.secrets[] | select(.name == $n) | .value' "$AIRLOCK_MEMORY_SECRETS_FILE"; }

# approve_record approves one pending request on the broker's own page, as the person does: the
# page sends a browser to the stack's issuer, which signs the approver in with no form to fill,
# and the decision is posted back with an Origin header, which the page requires. curl's own
# cookie jar cannot be used - both cookies are Secure and this broker is on http - so each
# Set-Cookie is read out of the headers and sent back by hand. Every printed and every
# profile_digest field of the form is posted back: the page token is a MAC over every record the
# page printed, so an approval that names fewer is refused 403 PAGE_TOKEN_INVALID, and an approval
# names the fingerprint of each profile the page printed, so one that names fewer is refused as
# "Profile changed". Either way nothing is decided.
approve_record() { # <record id>
	local rec="$1" d="$WORK_DIR/approve"
	mkdir -p "$d"
	curl -sS -D "$d/start" -o /dev/null "$AGENT_SECRETS_URL/approve/$rec"
	local authorize signin callback session
	authorize="$(sed -n 's/^Location: //p' "$d/start" | tr -d '\r')"
	signin="$(sed -n 's/^Set-Cookie: \(__Host-broker-signin=[^;]*\).*/\1/p' "$d/start" | tr -d '\r')"
	[ -n "$authorize" ] || return 1
	curl -sS -D "$d/authorize" -o /dev/null "$authorize"
	callback="$(sed -n 's/^Location: //p' "$d/authorize" | tr -d '\r')"
	curl -sS -D "$d/callback" -o /dev/null -H "Cookie: $signin" "$callback"
	session="$(sed -n 's/^Set-Cookie: \(__Host-broker-session=[^;]*\).*/\1/p' "$d/callback" | tr -d '\r')"
	[ -n "$session" ] || return 1
	curl -sS -H "Cookie: $session" -o "$d/page.html" "$AGENT_SECRETS_URL/approve/$rec"
	# values is every value of the hidden field the page names, in the page's order, read one
	# field at a time: the form prints all of its fields on one line, and a field it prints more
	# than once - one printed field per record, one profile_digest field per profile, each
	# "<record> <name> <digest>" - comes back once each. field is its first value.
	local value
	values() { grep -o "name=\"$1\" value=\"[^\"]*\"" "$d/page.html" | sed 's/.*value="\([^"]*\)"/\1/'; }
	field() { values "$1" | head -n 1; }
	local printed=() digests=()
	while IFS= read -r value; do
		printed+=(--data-urlencode "printed=$value")
	done < <(values printed)
	while IFS= read -r value; do
		digests+=(--data-urlencode "profile_digest=$value")
	done < <(values profile_digest)
	# The page's form token reaches curl on standard input (`--data-urlencode token@-`), in no
	# command line.
	printf '%s' "$(field token)" | curl -sS -o "$d/decided.html" -w '%{http_code}' -H "Cookie: $session" -H "Origin: $AGENT_SECRETS_URL" \
		--data-urlencode "decision=approve" --data-urlencode "record=$(field record)" \
		"${printed[@]+"${printed[@]}"}" --data-urlencode token@- \
		"${digests[@]+"${digests[@]}"}" \
		--data-urlencode "expires=$(field expires)" "$AGENT_SECRETS_URL/approve" >>"$d/decisions"
	echo >>"$d/decisions"
}

# approve_watch is the approver sitting at the page while a command waits: it reads the record
# ids out of the CLI's own stderr, where each pending request prints its page, and approves each
# one once. A pod session has no operator and the broker takes this decision on its page alone,
# so this is the only way a human-tier name is released to a check.
approve_watch() { # <the file the CLI's stderr goes to>
	local log="$1" seen=" " rec
	while :; do
		for rec in $(grep -o '/approve/[0-9a-f]\{64\}' "$log" 2>/dev/null | sed 's|/approve/||' | sort -u); do
			case "$seen" in *" $rec "*) continue ;; esac
			seen="$seen$rec "
			approve_record "$rec" >/dev/null 2>&1 || true
		done
		sleep 1
	done
}
###############################################################################################
# k9
###############################################################################################
#
# A ten-minute load, and everything else this check asks of one stack, takes about twenty-five
# minutes end to end: two stack starts of about three minutes each, ten minutes of connections,
# a minute of baseline through a plain tunnel, two ninety-second gaps (one here, one in the
# control) and the upload, the clone and the two broker steps between them.
#
# The figures the check names are the broker container's own limits, so they are read of the
# broker processes and of nothing else: each process's CPU time from utime and stime in
# /proc/<pid>/stat, against the wall time of the same window, and its peak memory from
# /proc/<pid>/status' VmRSS, sampled every two seconds across the ten minutes and kept at its
# highest. Not ru_maxrss: getrusage answers for the calling process and its waited-for children,
# and these two are dev-airlock.sh's children and not this script's, so no getrusage of this run
# can see them. Not VmHWM either, which is the kernel's own high-water mark and would need no
# sampling: a Legion pod runs gVisor, whose /proc/<pid>/status has VmSize, VmRSS and VmData and
# no VmHWM at all. The sampled maximum is what is reported, and a peak between two samples is
# what it can miss.
#
# GOMAXPROCS=1 for each broker: dev-airlock.sh has no option for it and its start_broker names
# no GOMAXPROCS, so the brokers inherit it from the environment this script starts the stack
# with, which is where this check sets it. Each broker's /proc/<pid>/environ is read back to
# show that it arrived.

# k9_cpu answers one process's CPU time in seconds, utime and stime of /proc/<pid>/stat added.
k9_cpu() { # <pid>
	awk -v ticks="$(getconf CLK_TCK)" '{ sub(/^[0-9]+ \(.*\) /, ""); print ($12 + $13) / ticks }' "/proc/$1/stat" 2>/dev/null || echo 0
}

# k9_sample_rss appends one line per broker process every two seconds, which is how this check
# reads a peak resident set on a kernel whose /proc/<pid>/status has no VmHWM (see the block
# above). It runs until it is killed.
k9_sample_rss() { # <file> <pid>...
	local file="$1" pid
	shift
	while :; do
		for pid in "$@"; do
			awk -v p="$pid" '/^VmRSS:/ { print p, $2 }' "/proc/$pid/status" 2>/dev/null >>"$file"
		done
		sleep 2
	done
}

# k9_peak_kb is the highest resident set the sampler saw for one process, in kilobytes.
k9_peak_kb() { # <file> <pid>
	awk -v p="$2" '$1 == p && $2 > max { max = $2 } END { print max + 0 }' "$1" 2>/dev/null
}

check_k9() {
	expect "no call fails in the ten minutes of 50 connections a second"
	expect "the proxy adds at most 100 milliseconds at the median, against the same calls through a plain tunnel"
	expect "each broker process's CPU time is at most half its wall time and its peak memory at most 1 GiB"
	expect "the 50 MiB upload, the answer with a 90-second gap in it and the shallow clone finish"
	expect "the WebSocket upgrade reaches S with the real value in its header, and frames pass both ways"
	expect "the stream on the stopped process ends after the drain, and the next call succeeds"
	expect "the negative control, a stack with the proxy's idle limit at 60 seconds, cuts the answer with the 90-second gap"

	# Each broker with GOMAXPROCS=1: dev-airlock.sh has no option for it, so it is exported into
	# the environment the stack is started with and each broker inherits it.
	export GOMAXPROCS=1
	start_stack
	stack_facts
	# This check's own files. The load driver is a mode of dev-airlock-stands, which
	# dev-broker.sh built with the stack's other binaries, so there is nothing to build here.
	mkdir -p "$WORK_DIR/k9"

	local pids pid environs=""
	mapfile -t pids < <(sed -n 's/^  broker [0-9]*:.*pid \([0-9]*\),.*/\1/p' "$STACK_LOG")
	for pid in "${pids[@]}"; do
		environs="$environs $pid:$(tr '\0' '\n' <"/proc/$pid/environ" | grep -c '^GOMAXPROCS=1$')"
	done
	observe "the stack's broker processes are ${pids[*]}, and each one's /proc/<pid>/environ holds GOMAXPROCS=1 (pid:matches)$environs"

	release AIRLOCK_DEMO_TOKEN 60m
	local proxy demo_value
	proxy="$(proxy_for "${AIRLOCK_PROXY_URL##*://}")"
	demo_value="$(stored_value "${STACK_SECRETS_PREFIX}airlock-demo-token")"

	# The baseline: the same calls through a tunnel that reads nothing of what it carries. It is
	# a minute rather than ten: a median needs no more, and the ten minutes are the load's.
	"$STANDS_BIN" load tunnel --listen 127.0.0.1:0 --to 127.0.0.2:443 >"$WORK_DIR/k9/tunnel.addr" 2>"$WORK_DIR/k9/tunnel.log" &
	HELPER_PIDS+=($!)
	local plain=""
	for _ in $(seq 1 40); do
		plain="$(head -n 1 "$WORK_DIR/k9/tunnel.addr" 2>/dev/null)"
		[ -z "$plain" ] || break
		sleep 0.25
	done
	echo "airlock-check: k9 is measuring the baseline through a plain tunnel for 60 seconds..." >&2
	"$STANDS_BIN" load load --proxy-file <(printf 'http://%s\n' "$plain") --host s.airlock.test --ca "$AIRLOCK_CA_CERT_FILE" \
		--rate 50 --seconds 60 --out "$WORK_DIR/k9/baseline.json" >/dev/null 2>"$WORK_DIR/k9/baseline.err"

	local before=() after=() wall_before wall_after rss="$WORK_DIR/k9/rss.log"
	: >"$rss"
	k9_sample_rss "$rss" "${pids[@]}" &
	local sampler=$!
	HELPER_PIDS+=("$sampler")
	for pid in "${pids[@]}"; do before+=("$(k9_cpu "$pid")"); done
	wall_before="$(date +%s.%N)"
	echo "airlock-check: k9 is opening 50 connections a second through the airlock for ten minutes..." >&2
	"$STANDS_BIN" load load --proxy-file <(printf '%s\n' "$proxy") --host s.airlock.test --ca "$AIRLOCK_CA_CERT_FILE" \
		--header-file <(printf '%s\n' "$PLACEHOLDER") --rate 50 --seconds 600 --out "$WORK_DIR/k9/load.json" \
		>/dev/null 2>"$WORK_DIR/k9/load.err"
	wall_after="$(date +%s.%N)"
	for pid in "${pids[@]}"; do after+=("$(k9_cpu "$pid")"); done
	kill "$sampler" 2>/dev/null || true

	local calls failed p50 base_p50 added
	calls="$(jq -r '.calls' "$WORK_DIR/k9/load.json")"
	failed="$(jq -r '.failed' "$WORK_DIR/k9/load.json")"
	p50="$(jq -r '.p50_ms' "$WORK_DIR/k9/load.json")"
	base_p50="$(jq -r '.p50_ms' "$WORK_DIR/k9/baseline.json")"
	added="$(awk -v a="$p50" -v b="$base_p50" 'BEGIN { printf "%.1f", a - b }')"
	observe "the ten minutes: $calls calls, $failed of them failed; the median was $p50 ms through the airlock and $base_p50 ms through a plain tunnel over $(jq -r .calls "$WORK_DIR/k9/baseline.json") calls, so the proxy added $added ms at the median"
	observe "what failed, if anything: $(jq -c '.failures' "$WORK_DIR/k9/load.json")"
	judge "$([ "$failed" = 0 ] && [ "$calls" -gt 0 ] && echo 0 || echo 1)" \
		"no call fails in the ten minutes" "$failed of $calls calls failed"
	judge "$(awk -v x="$added" 'BEGIN { exit !(x <= 100) }' && awk -v b="$base_p50" 'BEGIN { exit !(b > 0) }' && echo 0 || echo 1)" \
		"the proxy adds at most 100 milliseconds at the median" \
		"the median was $p50 ms against the plain tunnel's $base_p50 ms over $(jq -r .calls "$WORK_DIR/k9/baseline.json") baseline calls ($(jq -r .failed "$WORK_DIR/k9/baseline.json") of them failed), which is $added ms added"

	local i wall cpu peak limits="" worst_cpu=0 over=0
	wall="$(awk -v a="$wall_before" -v b="$wall_after" 'BEGIN { printf "%.1f", b - a }')"
	for i in "${!pids[@]}"; do
		cpu="$(awk -v a="${before[$i]}" -v b="${after[$i]}" 'BEGIN { printf "%.1f", b - a }')"
		peak="$(k9_peak_kb "$rss" "${pids[$i]}")"
		limits="$limits; pid ${pids[$i]}: $cpu s of CPU over $wall s of wall (a share of $(awk -v c="$cpu" -v w="$wall" 'BEGIN { printf "%.2f", c / w }')), peak memory $(awk -v k="$peak" 'BEGIN { printf "%.0f", k / 1024 }') MiB"
		awk -v c="$cpu" -v w="$wall" 'BEGIN { exit !(c <= w / 2) }' || over=$((over + 1))
		[ "${peak:-0}" -le 1048576 ] || over=$((over + 1))
		worst_cpu="$cpu"
	done
	observe "each broker process over the ten minutes${limits}"
	judge "$([ "$over" = 0 ] && echo 0 || echo 1)" \
		"each process's CPU time is at most half its wall time and its peak memory at most 1 GiB" \
		"${limits#; } (the last CPU figure read $worst_cpu s)"

	# The upload, the answer with a gap in it, the upgrade and the clone.
	echo "airlock-check: k9 is uploading 50 MiB, waiting out a 90-second gap and cloning..." >&2
	"$STANDS_BIN" load upload --proxy-file <(printf '%s\n' "$proxy") --host s.airlock.test --ca "$AIRLOCK_CA_CERT_FILE" \
		--header-file <(printf '%s\n' "$PLACEHOLDER") --size $((50 * 1024 * 1024)) --out "$WORK_DIR/k9/upload.json" >/dev/null 2>&1
	"$STANDS_BIN" load gap --proxy-file <(printf '%s\n' "$proxy") --host s.airlock.test --ca "$AIRLOCK_CA_CERT_FILE" \
		--header-file <(printf '%s\n' "$PLACEHOLDER") --gap 90 --out "$WORK_DIR/k9/gap.json" >/dev/null 2>&1
	local s_mark
	s_mark="$(records_count s)"
	"$STANDS_BIN" load upgrade --proxy-file <(printf '%s\n' "$proxy") --host s.airlock.test --ca "$AIRLOCK_CA_CERT_FILE" \
		--header-file <(printf '%s\n' "$PLACEHOLDER") --out "$WORK_DIR/k9/upgrade.json" >/dev/null 2>&1

	# The clone goes through the same proxy on an ordinary CONNECT: github.com is no bound host,
	# so nothing is swapped into it and what is proved is that the tunnel carries a clone.
	local clone_status clone_out
	rm -rf "$WORK_DIR/k9/clone"
	clone_out="$(GIT_CONFIG_COUNT=2 \
		GIT_CONFIG_KEY_0=http.proxy GIT_CONFIG_VALUE_0="$proxy" \
		GIT_CONFIG_KEY_1=http.sslCAInfo GIT_CONFIG_VALUE_1="$AIRLOCK_CA_CERT_FILE" \
		git clone --depth 1 --quiet https://github.com/cybermonklabs/legion "$WORK_DIR/k9/clone" 2>&1 | tail -n 2 | tr '\n' ' ')"
	clone_status=$?
	local cloned=0
	[ -d "$WORK_DIR/k9/clone/.git" ] && cloned=1

	observe "the 50 MiB upload: $(cat "$WORK_DIR/k9/upload.json" | tr -d '\n ')"
	observe "the answer with a 90-second gap in it: $(cat "$WORK_DIR/k9/gap.json" | tr -d '\n ')"
	observe "the shallow clone of cybermonklabs/legion through the tunnel exited $clone_status and left a checkout: $cloned ($clone_out)"
	local upload_ok gap_ok
	upload_ok="$(jq -r '.status // 0' "$WORK_DIR/k9/upload.json")"
	gap_ok="$(jq -r '.second // 0' "$WORK_DIR/k9/gap.json")"
	judge "$([ "$upload_ok" = 200 ] && [ "$gap_ok" = 200 ] && [ "$cloned" = 1 ] && echo 0 || echo 1)" \
		"the upload, the answer with the gap and the clone finish" \
		"the upload answered $upload_ok, the second event after the 90-second gap answered $gap_ok, and the clone left a checkout: $cloned"

	local upgrade_recs upgrade_header upgrade_status
	upgrade_recs="$(records s | jq --argjson n "$s_mark" '.[$n:]')"
	upgrade_header="$(printf '%s' "$upgrade_recs" | jq -r '[.[] | select(.path == "/socket") | .header.Authorization // [] | .[]] | .[0] // ""')"
	upgrade_status="$(jq -r '.status // 0' "$WORK_DIR/k9/upgrade.json")"
	observe "the WebSocket upgrade: $(cat "$WORK_DIR/k9/upgrade.json" | tr -d '\n' | head -c 300); S recorded its Upgrade header as $(printf '%s' "$upgrade_recs" | jq -r '[.[] | select(.path == "/socket") | .header.Upgrade // [] | .[]] | .[0] // ""') and its Authorization as $(shape "$upgrade_header") against the stored $(shape "$demo_value") (compared by SHA-256 and length)"
	judge "$([ "$upgrade_status" = 101 ] && contains "$demo_value" "$upgrade_header" && contains "the service read" "$(jq -r '.frames // ""' "$WORK_DIR/k9/upgrade.json")" && echo 0 || echo 1)" \
		"the WebSocket upgrade reaches S with the real value in its header, and frames pass both ways" \
		"S answered $upgrade_status, its Authorization carried the real value ($(shape "$upgrade_header") against the stored $(shape "$demo_value"), compared by SHA-256 and length), and the frame that came back was: $(jq -r '.frames // ""' "$WORK_DIR/k9/upgrade.json")"

	# One broker stopped while a connection through it is open, and then the next call. The
	# connection is this run's own gap connection on the second broker's proxy port, so what is
	# stopped is the process carrying it.
	local stopped="${pids[-1]}" after_stop
	"$STANDS_BIN" load gap --proxy-file <(proxy_for "${BROKER_PROXY_ADDRS[-1]}") \
		--host s.airlock.test --ca "$AIRLOCK_CA_CERT_FILE" --header-file <(printf '%s\n' "$PLACEHOLDER") --gap 8 \
		--out "$WORK_DIR/k9/stopped.json" >/dev/null 2>&1 &
	local gap_pid=$!
	sleep 3
	kill "$stopped" 2>/dev/null || true
	wait "$gap_pid" 2>/dev/null || true
	# Four calls, not one: the stack's proxy front is a round-robin over both brokers' ports
	# that reads its backends from a file and asks nobody whether a backend is alive, so every
	# other connection still goes to the stopped process and is reset. In a cluster the Service
	# drops a terminating pod from its EndpointSlice; here nothing does, so what this reads is
	# that a call through the front reaches the broker that is still up.
	local after_stop="" status ok=0 i
	for i in 1 2 3 4; do
		status="$(printf 'Authorization: Bearer %s' "$PLACEHOLDER" | curl -sS -o /dev/null -w '%{http_code}' --noproxy '' --cacert "$AIRLOCK_CA_CERT_FILE" \
			-K <(printf 'proxy = "%s"\n' "$proxy") -H @- "$AIRLOCK_S_URL/ok" 2>&1 | tr -d '\n')"
		after_stop="$after_stop $status"
		[ "$status" = 200 ] && ok=$((ok + 1))
	done
	local still_up=0
	kill -0 "$stopped" 2>/dev/null && still_up=1
	observe "with broker $stopped stopped while it carried a connection: that connection answered $(cat "$WORK_DIR/k9/stopped.json" | tr -d '\n ') and the four calls after it answered$after_stop (the stopped process is still up: $still_up)"
	judge "$([ "$ok" -gt 0 ] && [ -z "$(jq -r '.second // ""' "$WORK_DIR/k9/stopped.json")" ] && [ -n "$(jq -r '.second_error // .error // ""' "$WORK_DIR/k9/stopped.json")" ] && echo 0 || echo 1)" \
		"the stream on the stopped process ends after the drain, and the next call succeeds" \
		"the connection on the stopped process ended $(jq -r 'if .second then "with its second event answering " + (.second|tostring) else "with " + (.second_error // .error // "no answer") end' "$WORK_DIR/k9/stopped.json"), and $ok of the four calls after it answered 200 ($after_stop); the ones that did not are the connections the front still handed to the stopped process, which it keeps in its backends file with no health check of its own"

	stop_stack

	# The negative control: a stack of its own whose proxy cuts an idle connection at 60 seconds,
	# which is what the 90-second gap is measured against.
	start_stack --idle-seconds 60
	stack_facts
	release AIRLOCK_DEMO_TOKEN 30m
	"$STANDS_BIN" load gap --proxy-file <(proxy_for "${AIRLOCK_PROXY_URL##*://}") --host s.airlock.test \
		--ca "$AIRLOCK_CA_CERT_FILE" --header-file <(printf '%s\n' "$PLACEHOLDER") --gap 90 \
		--out "$WORK_DIR/k9/control-gap.json" >/dev/null 2>&1
	local control_second
	control_second="$(jq -r '.second // ""' "$WORK_DIR/k9/control-gap.json")"
	control "with --idle-seconds 60 the same answer with a 90-second gap in it: $(cat "$WORK_DIR/k9/control-gap.json" | tr -d '\n ')"
	judge "$([ -s "$WORK_DIR/k9/control-gap.json" ] && [ -z "$control_second" ] && [ -n "$(jq -r '.second_error // .error // ""' "$WORK_DIR/k9/control-gap.json")" ] && echo 0 || echo 1)" \
		"negative control: with the idle limit at 60 seconds the answer with the 90-second gap is cut" \
		"its second event $(jq -r 'if .second then "answered " + (.second|tostring) else "did not arrive: " + (.second_error // .error // "no answer") end' "$WORK_DIR/k9/control-gap.json")"

	stop_stack
}

###############################################################################################
# k47
###############################################################################################
#
# The anthropic kind on the local stack. dev-airlock.sh declares the kind as the spec writes it,
# stores the two anthropic-federation secrets (N, AIRLOCK_ANTHROPIC_NARROWED, proxy-narrowed with
# one profile of the kind's three rows; K, AIRLOCK_ANTHROPIC_KIND, with neither), binds each to a
# Google account of its own, points the minter at the iam and anthropic-token stands, and has
# api.anthropic.com resolve to the Admin API stand. Every call this check makes to
# api.anthropic.com names that stand's loopback address with curl's --resolve too, which curl
# uses only for a call it makes directly: a call that leaves the proxy out reaches the stand, not
# Anthropic, and is read there as a call that never reached the proxy.
#
# Each grant is a person's: the stack's approver approves it on the broker's page as each
# human-tier check does (approve_watch, release_approved). The broker hands back a live grant of
# the same name and lifetime with no new request, so the runs after the first of a secret reuse
# its grant, and the 3601 run asks for another lifetime to get a grant, and a mint, of its own.
#
# The two controls that need other code are brokers built from a copy of this module with one
# defect put in (k47_control_tree), started beside the stack's on its database, profiles file and
# stand-ins, with the stack's two fronts pointed at them for that step alone.

# K47_KIND_WANT is the anthropic kind of spec v70 as k47_kind writes a kind: its hosts, its
# headers (lower-cased, since the airlock compares header names after an ASCII fold), its allow
# rows, its ways, its variables and its max_grant.
K47_KIND_WANT='hosts=api.anthropic.com headers=authorization allow=GET /v1/organizations/,POST /v1/organizations/,DELETE /v1/organizations/ ways=mint variables=ANTHROPIC_ADMIN_TOKEN max_grant=1h'

# k47_kind writes the anthropic kind of a profiles file on one line, in K47_KIND_WANT's form, and
# nothing for a file with no such kind. A kind that leaves headers out takes the default header,
# authorization, as proxyrules.Kind.HeaderNames reads it.
k47_kind() { # <profiles file>
	jq -r '[.kinds[]? | select(.name == "anthropic")][0] // empty
		| "hosts=\(.hosts // [] | join(",")) headers=\(.headers // ["authorization"] | map(ascii_downcase) | join(",")) allow=\(.allow // [] | map("\(.method) \(.pathPrefix)") | join(",")) ways=\(.ways // [] | join(",")) variables=\(.variables // [] | join(",")) max_grant=\(.max_grant // "")"' "$1" 2>/dev/null
}

# k47_lines reads broker log lines, one JSON object each, on standard input, and writes what they
# say of one secret's calls to api.anthropic.com: the lines in all (each carried call's call line
# and each refused call's refusal record), the carried ones and of those the ones that name the
# way mint, the refused ones and of those the ones whose reason names an allow rule, the method
# and path of each refused one, and the mint lines of the secret, how many of them hold a SHA-256
# and each hash. A line that is no JSON object is left out.
k47_lines() { # <secret>
	jq -Rrs --arg n "$1" '
		[split("\n")[] | fromjson? | select(type == "object")] as $all
		| [$all[] | select(.message == "airlock proxy: a call to a bound host" and .secret == $n and .host == "api.anthropic.com")] as $calls
		| [$all[] | select(.message == "broker: answer refused" and .caller_class == "airlock" and .host == "api.anthropic.com" and ((.secrets // []) | index($n)) != null)] as $refused
		| [$all[] | select(.message == "broker: a token was minted for a call" and .secret == $n)] as $mints
		| "lines=\(($calls + $refused) | length) allowed=\([$calls[] | select(.allowed == true)] | length) allowed_mint=\([$calls[] | select(.allowed == true and .way == "mint")] | length) refused=\($refused | length) refused_rule=\([$refused[] | select((.reason // "") | test("not allowed by"))] | length) refused_methods=\([$refused[] | "\(.method) \(.path)"] | join(",")) mints=\($mints | length) mints_hashed=\([$mints[] | select((.sha256 // "") | test("^[0-9a-f]{64}$"))] | length) mint_hashes=\([$mints[] | .sha256 // ""] | join(",")) grants=\([$calls[] | .grant // ""] | unique | join(","))"'
}

# k47_api writes what the Admin API stand's records of one run say against the tokens the token
# exchange stand answered for one secret's service account: the records in all, those of the
# three requests the kind allows and their methods, those of the three it refuses (POST
# /v1/oauth/token, POST /v1/messages, a PUT), how many of the allowed ones carry in Authorization a
# token the exchange answered for that service account, how many distinct values those
# Authorization headers hold, and how many records hold a placeholder anywhere.
k47_api() { # <records json file> <exchange tokens json file> <service_account_id>
	jq -rn --slurpfile recs "$1" --slurpfile toks "$2" --arg s "$3" '
		([$toks[0][]? | select(.service_account_id == $s) | .access_token]) as $mine
		| ($recs[0] // []) as $r
		| [$r[] | select((.method + " " + .path) as $m | ["GET /v1/organizations/workspaces", "POST /v1/organizations/workspaces", "DELETE /v1/organizations/workspaces/w1"] | index($m) != null)] as $allowed
		| [$allowed[] | ((.header.Authorization // [])[0] // "") | ltrimstr("Bearer ")] as $auth
		| "records=\($r | length) allowed=\($allowed | length) allowed_methods=\([$allowed[] | .method] | join(",")) refused_reached=\([$r[] | select(.path == "/v1/oauth/token" or .path == "/v1/messages" or .method == "PUT")] | length) token_ok=\([$auth[] | select(. as $a | $mine | index($a) != null)] | length) distinct=\($auth | unique | length) placeholders=\([$r[] | tostring | select(test("agent-secrets-placeholder-"))] | length)"'
}

# k47_exchanges writes what the token exchange stand's records say of one secret: the exchanges
# that named its service account, how many of them name its organization, federation rule and
# workspace and carry as their assertion an identity token the iam stand minted for its bound
# account and Anthropic's audience, how many such identity tokens the iam stand minted, and how
# many it minted for that account for any other audience.
k47_exchanges() { # <exchange records json file> <iam tokens json file> <account> <service_account_id> <organization_id> <federation_rule_id> <workspace_id>
	jq -rn --slurpfile recs "$1" --slurpfile ids "$2" --arg acct "$3" --arg s "$4" --arg org "$5" --arg rule "$6" --arg ws "$7" '
		([$ids[0][]? | select(.account == $acct and .audience == "https://api.anthropic.com") | .token]) as $theirs
		| [($recs[0] // [])[] | .body | fromjson? | select(type == "object" and .service_account_id == $s)] as $mine
		| "exchanges=\($mine | length) matching=\([$mine[] | select(.organization_id == $org and .federation_rule_id == $rule and .workspace_id == $ws and (.assertion as $a | $theirs | index($a)) != null)] | length) identity_tokens=\($theirs | length) other_audiences=\([$ids[0][]? | select(.account == $acct and .audience != "https://api.anthropic.com")] | length)"'
}

# k47_hits writes how many times the files named hold the opening of an Anthropic token,
# sk-ant-oat01-, and how many bytes they hold in all: a search of nothing finds nothing, so the
# bytes are what says the search had something to read.
k47_hits() { # <file>...
	printf 'hits=%s bytes=%s' "$(cat "$@" 2>/dev/null | grep -o 'sk-ant-oat01-' | wc -l | tr -d ' ')" "$(cat "$@" 2>/dev/null | wc -c | tr -d ' ')"
}

# k47_secrets_json writes the memory store's secrets as `gcloud secrets list
# --format='json(name,annotations)'` lists them, which `envoy-broker profiles check
# --secrets-json` reads: each a name ending in /secrets/agent-secrets-<slug> and its tags as its
# annotations. A profile with no proxy string takes its kind from its source's proxy tag, which
# only that list gives the rules test.
k47_secrets_json() { # <memory secrets file>
	jq '[.secrets[] | {name: ("projects/000000000000/secrets/agent-secrets-" + (.name | sub("^.*/"; ""))), annotations: .tags}]' "$1"
}

# k47_field reads one field of a k47_* line: the word after <name>= up to the next " <word>=".
k47_field() { # <line> <name>
	printf '%s\n' "$1" | sed -n "s/.*\(^\| \)$2=\([^=]*\)\( [a-z_]*=.*\)\?\$/\2/p"
}

# k47_control_tree copies this module (packages/envoy) to <directory> and puts one defect in it
# (k47_control_edit). The copy leaves out the module root's build products and the Lean model's
# build directory, which no build of cmd/cipherd reads.
k47_control_tree() { # <directory> <kind-allow|lifetime>
	mkdir -p "$1"
	(cd "$ENVOY_DIR" && tar -cf - --exclude=./out --exclude=./dispatch-e2e --exclude=./node_modules --exclude=./internal/cipher/proxyrules/lean/.lake .) | tar -xf - -C "$1"
	k47_control_edit "$1" "$2"
}

# k47_control_edit puts one defect into a module tree: kind-allow takes the kind's allow out of
# the decision (proxyrules check), so the proxy reads a profile's allow and not its kind's;
# lifetime takes the lifetime bound out of the anthropic-federation minter, so it takes a token of
# any lifetime. It answers 1 unless the text it takes out was in the file before the edit and is
# gone after it: a patch that matched nothing builds the broker this check already has, whose
# control would then fail for the wrong reason or pass for none.
k47_control_edit() { # <directory> <kind-allow|lifetime>
	local file text before left
	case "$2" in
	kind-allow)
		file="$1/internal/cipher/proxyrules/airlock.go" text='case !allowOK(k.Allow, r):'
		before="$(grep -cF "$text" "$file" 2>/dev/null)"
		perl -0777 -pi -e 's/\n\tcase !allowOK\(k\.Allow, r\):\n\t\treturn nil, "not allowed by rule"\n/\n/' "$file" 2>/dev/null
		;;
	lifetime)
		file="$1/internal/cipher/secrets/anthropicfederation.go" text='	if lifetime > federationLifetimeMax {'
		before="$(grep -cF "$text" "$file" 2>/dev/null)"
		perl -0777 -pi -e 's/\tif lifetime > federationLifetimeMax \{/\tif false && lifetime > federationLifetimeMax {/' "$file" 2>/dev/null
		;;
	*) return 1 ;;
	esac
	left="$(grep -cF "$text" "$file" 2>/dev/null)"
	[ "${before:-0}" = 1 ] && [ "${left:-1}" = 0 ]
}

# k47_control_broker builds one control broker (k47_control_tree) and starts it beside the stack's,
# leaving its addresses in EXTRA_API_ADDR and EXTRA_PROXY_ADDR; it answers 1, with why in
# K47_CONTROL_WHY, when the tree or the build failed.
k47_control_broker() { # <kind-allow|lifetime>
	local tree="$WORK_DIR/k47-tree-$1" binary="$WORK_DIR/k47-broker-$1"
	K47_CONTROL_WHY=""
	if ! k47_control_tree "$tree" "$1"; then
		K47_CONTROL_WHY="the $1 edit left the text it takes out in the copy, so a broker built from it would be the stack's own"
		return 1
	fi
	if ! (cd "$tree" && GOWORK=off go build -o "$binary" ./cmd/cipherd) >"$WORK_DIR/k47-build-$1.log" 2>&1; then
		K47_CONTROL_WHY="the $1 broker did not build: $(tail -n 3 "$WORK_DIR/k47-build-$1.log" | tr '\n' ' ')"
		return 1
	fi
	EXTRA_BROKER_BIN="$binary"
	start_extra_broker "k47-$1"
	EXTRA_BROKER_BIN=""
}

# k47_log_mark remembers how many lines each broker log holds, the stack's and this run's own
# brokers', and k47_log_since writes every line each of them gained since: one run's lines, read
# from logs both stack brokers write to.
k47_log_mark() {
	K47_LOG_MARK=""
	local f
	for f in "$AIRLOCK_DIR"/broker*.log "$WORK_DIR"/broker-*.log; do
		[ -f "$f" ] && K47_LOG_MARK+="$f $(wc -l <"$f")"$'\n'
	done
}
k47_log_since() {
	local f n
	for f in "$AIRLOCK_DIR"/broker*.log "$WORK_DIR"/broker-*.log; do
		[ -f "$f" ] || continue
		n="$(printf '%s' "$K47_LOG_MARK" | awk -v f="$f" '$1 == f { print $2 }')"
		tail -n +"$((${n:-0} + 1))" "$f"
	done
}

# k47_steps writes the command one agent-secrets run starts: it reads the grant's placeholder from
# the variable named as <name>, notes whether ANTHROPIC_ADMIN_TOKEN holds it, the child's NO_PROXY,
# and its whole environment, and makes the calls <mode> names, each with the placeholder as a
# Bearer token, each line of its output file <step>=<status> <what the answer and curl said>.
# all is the six calls of (a) to (d); get is (a)'s GET; messages is (c); gated is (a)'s GET once
# the driver has made the go file, after the command has made the ready file.
k47_steps() { # <label> <name> <all|get|messages|gated>
	local label="$1" name="$2" mode="$3" d="$WORK_DIR/k47"
	{
		cat <<EOF
set -u
P="\${$name:-}"
out="$d/out-$label"
: >"\$out"
say() { printf '%s\n' "\$1" >>"\$out"; }
say "admin_token=\$(if [ -z "\${ANTHROPIC_ADMIN_TOKEN:-}" ]; then echo unset; elif [ "\$ANTHROPIC_ADMIN_TOKEN" = "\$P" ]; then echo placeholder; else echo other; fi)"
say "placeholder=\$(case "\$P" in agent-secrets-placeholder-*) echo yes ;; *) echo no ;; esac)"
say "no_proxy=\${NO_PROXY:-}"
env >"$d/env-$label.txt"
call() {
	local code
	code="\$(printf 'Authorization: Bearer %s' "\$P" | curl -sS --max-time 60 --resolve api.anthropic.com:443:$AIRLOCK_ANTHROPIC_ADDRESS -o "$d/body-$label-\$1" -w '%{http_code}' -X "\$2" -H @- -H 'Content-Type: application/json' \${4:+--data "\$4"} "$AIRLOCK_ANTHROPIC_URL\$3" 2>"$d/err-$label-\$1")"
	say "\$1=\$code \$(cat "$d/body-$label-\$1" "$d/err-$label-\$1" 2>/dev/null | tr '\n' ' ' | cut -c1-240)"
}
EOF
		case "$mode" in
		all)
			printf '%s\n' "call get GET /v1/organizations/workspaces" \
				"call post POST /v1/organizations/workspaces '{\"name\":\"k47\"}'" \
				"call delete DELETE /v1/organizations/workspaces/w1" \
				"call token POST /v1/oauth/token '{\"grant_type\":\"k47\"}'" \
				"call messages POST /v1/messages '{\"model\":\"k47\"}'" \
				"call put PUT /v1/organizations/workspaces/w1 '{\"name\":\"k47\"}'"
			;;
		get) printf '%s\n' "call get GET /v1/organizations/workspaces" ;;
		messages) printf '%s\n' "call messages POST /v1/messages '{\"model\":\"k47\"}'" ;;
		gated)
			printf '%s\n' ": >\"$d/ready-$label\"" \
				"for i in \$(seq 1 300); do [ -e \"$d/go-$label\" ] && break; sleep 1; done" \
				"call get GET /v1/organizations/workspaces"
			;;
		esac
	} >"$d/steps-$label.sh"
}

# k47_run runs one agent-secrets run of <name> with <ttl> and a reason naming k47, its command
# k47_steps', its stderr where approve_watch reads the page of a request that waits for a person,
# and reads the command's output into K47OUT.
declare -A K47OUT
k47_run() { # <label> <name> <ttl> <what the run does>
	local d="$WORK_DIR/k47" key value
	agent-secrets "$2" --ttl "$3" --wait 5m --reason "airlock check k47: $4" -- bash "$d/steps-$1.sh" >>"$d/runs.log" 2>>"$d/cli.err"
	K47_EXIT=$?
	K47OUT=()
	while IFS='=' read -r key value; do [ -n "$key" ] && K47OUT["$key"]="$value"; done <"$d/out-$1" 2>/dev/null
	sleep 1
}

# k47_code is the status of one call of K47OUT, empty for a call the run did not make. The script
# runs under set -u, so a missing key reads as empty rather than ending the run.
k47_code() {
	local line="${K47OUT[$1]:-}"
	printf '%s' "${line%% *}"
}

check_k47() {
	expect "the anthropic kind binds api.anthropic.com alone, names the header Authorization, allows GET, POST and DELETE under /v1/organizations/, takes the way mint, names the variable ANTHROPIC_ADMIN_TOKEN, and has a max_grant of 1 hour"
	expect "for each of the two secrets, the three requests of (a) reach the stand-in API with the exchange's token in Authorization and no placeholder"
	expect "for each of the two secrets, (b), (c) and (d) are refused 403 with an error that names the rule, with no record at the stand-in API; secret K has no profile, so its refusals come from the kind's allow alone"
	expect "the identity reader records each secret's bound account and the audience https://api.anthropic.com"
	expect "the exchange records one exchange for each secret's three allowed requests, with that reader's token as its assertion, and with the organization_id, federation_rule_id, service_account_id and workspace_id of that secret's stored value"
	expect "the command's environment holds the placeholder in ANTHROPIC_ADMIN_TOKEN (the variables rule, deferred to the slice that builds it), and neither the environment nor the release answer holds a string that starts with sk-ant-oat01-"
	expect "the call from the parent whose NO_PROXY holds api.anthropic.com reaches the proxy, and that parent's own NO_PROXY is unchanged"
	expect "the request after the exchange answers an expires_in of 3601 is refused, and the stand-in API records nothing for it"
	expect "the broker logs one line for each request, allowed or refused with its reason, and each allowed line names the way mint; each mint line holds the SHA-256 of the token and not the token"
	expect "the rules test refuses the copy whose anthropic kind allows GET under /v1/organizations/ alone, and names each profile row its kind's allow does not hold, POST and DELETE under /v1/organizations/"
	expect "the negative controls: a build whose proxy reads a profile's allow and not its kind's lets K's POST /v1/messages reach the stand-in API with the exchange's token; a build whose minter takes any lifetime lets the request after the 3601 answer reach it; a parent run with a grant of another kind keeps the NO_PROXY entry in the child, and the child's call does not reach the proxy; and the search for sk-ant-oat01- over the stand-in API's record of (a) finds the token"

	# One broker, not the stack's two, for the reason k5 gives: each pod mints and holds its own
	# token for a grant, and the front gives each connection whichever pod it pleases, so with two
	# the three allowed requests of one secret carry one token or two by where the front sent
	# them. "One exchange serves the three allowed requests" is read on the pod that served them,
	# and neither the check's words nor its controls name a second process.
	start_stack --one-broker
	stack_facts
	local d="$WORK_DIR/k47"
	mkdir -p "$d"
	: >"$d/cli.err"
	: >"$d/runs.log"
	approve_watch "$d/cli.err" &
	HELPER_PIDS+=($!)

	# --- The kind, as the head's profiles file declares it and as the broker reads it. ---
	local kind
	kind="$(k47_kind "$AIRLOCK_PROFILES_FILE")"
	observe "the anthropic kind of the head's profiles file: ${kind:-none}"
	observe "the broker's own reading of it (envoy-broker profiles check): $("$BROKER_BIN" profiles check "$AIRLOCK_PROFILES_FILE" 2>&1 | grep '^kind "anthropic"' | tr '\n' ';')"
	judge "$([ -n "$kind" ] && [ "$kind" = "$K47_KIND_WANT" ] && echo 0 || echo 1)" \
		"the kind binds api.anthropic.com alone, names the header Authorization, allows GET, POST and DELETE under /v1/organizations/, takes the way mint, names the variable ANTHROPIC_ADMIN_TOKEN, and has a max_grant of 1 hour" \
		"it reads '${kind:-no anthropic kind}'"

	# --- (a) to (d), once for each secret. ---
	local label name account value svac org rule ws api_mark exchange_mark lines api exchanges token env_hits release_hits
	local n_grants="" n_api_file=""
	for label in narrowed kind; do
		case "$label" in
		narrowed) name="$AIRLOCK_ANTHROPIC_NARROWED_SECRET" account="$AIRLOCK_ANTHROPIC_NARROWED_ACCOUNT" ;;
		kind) name="$AIRLOCK_ANTHROPIC_KIND_SECRET" account="$AIRLOCK_ANTHROPIC_KIND_ACCOUNT" ;;
		esac
		value="$(stored_value "${STACK_SECRETS_PREFIX}airlock-anthropic-$label")"
		svac="$(printf '%s' "$value" | jq -r .service_account_id)"
		org="$(printf '%s' "$value" | jq -r .organization_id)"
		rule="$(printf '%s' "$value" | jq -r .federation_rule_id)"
		ws="$(printf '%s' "$value" | jq -r .workspace_id)"
		api_mark="$(records_count anthropic)"
		exchange_mark="$(records_count anthropic-token)"
		k47_log_mark
		k47_steps "$label" "$name" all
		k47_run "$label" "$name" 1h "secret $name sends the Admin API's three allowed requests and three it refuses"
		k47_log_since >"$d/log-$label.jsonl"
		records anthropic | jq --argjson n "$api_mark" '.[$n:]' >"$d/api-$label.json"
		records anthropic-token | jq --argjson n "$exchange_mark" '.[$n:]' >"$d/exchange-$label.json"
		curl -sS "$AIRLOCK_ANTHROPIC_TOKENS_URL" >"$d/tokens.json"
		curl -sS "$AIRLOCK_IAM_TOKENS_URL" >"$d/identities.json"
		lines="$(k47_lines "$name" <"$d/log-$label.jsonl")"
		api="$(k47_api "$d/api-$label.json" "$d/tokens.json" "$svac")"
		exchanges="$(k47_exchanges "$d/exchange-$label.json" "$d/identities.json" "$account" "$svac" "$org" "$rule" "$ws")"
		token="$(jq -r '[.[] | (.header.Authorization // [])[0] // "" | ltrimstr("Bearer ")][0] // ""' "$d/api-$label.json")"
		release_approved "$name" 1h "airlock check k47: read the release answer of secret $name" >/dev/null 2>&1
		printf '%s' "$RELEASE_JSON" >"$d/release-$label.json"
		env_hits="$(k47_hits "$d/env-$label.txt")"
		release_hits="$(k47_hits "$d/release-$label.json")"
		[ "$label" = narrowed ] && n_grants="$(k47_field "$lines" grants)" && n_api_file="$d/api-$label.json"

		observe "$name: agent-secrets exited $K47_EXIT; the placeholder variable held a placeholder: ${K47OUT[placeholder]:-unread}; get ${K47OUT[get]:-}; post ${K47OUT[post]:-}; delete ${K47OUT[delete]:-}; token ${K47OUT[token]:-}; messages ${K47OUT[messages]:-}; put ${K47OUT[put]:-}"
		observe "$name: the Admin API stand's records of this run: $api; the token it got is $(shape "$token") (compared by SHA-256 and length)"
		observe "$name: the broker's lines for it: $lines"
		observe "$name: the exchange's records: $exchanges"
		observe "$name: ANTHROPIC_ADMIN_TOKEN in the command's environment: ${K47OUT[admin_token]:-unread}; sk-ant-oat01- in the environment: $env_hits; in the release answer: $release_hits"

		judge "$([ "$(k47_code get)" = 200 ] && [ "$(k47_code post)" = 200 ] && [ "$(k47_code delete)" = 200 ] && [ "$(k47_field "$api" allowed)" = 3 ] && [ "$(k47_field "$api" token_ok)" = 3 ] && [ "$(k47_field "$api" placeholders)" = 0 ] && echo 0 || echo 1)" \
			"$name: the three requests of (a) reach the stand-in API with the exchange's token in Authorization and no placeholder" \
			"statuses $(k47_code get) $(k47_code post) $(k47_code delete); the stand recorded $(k47_field "$api" allowed) of them ($(k47_field "$api" allowed_methods)), $(k47_field "$api" token_ok) carrying a token the exchange answered for $svac, and $(k47_field "$api" placeholders) records holding a placeholder"
		local rule_words="not allowed by"
		[ "$label" = kind ] && rule_words="not allowed by rule"
		judge "$([ "$(k47_code token)" = 403 ] && [ "$(k47_code messages)" = 403 ] && [ "$(k47_code put)" = 403 ] && contains "$rule_words" "${K47OUT[token]:-}" && contains "$rule_words" "${K47OUT[messages]:-}" && contains "$rule_words" "${K47OUT[put]:-}" && [ "$(k47_field "$api" refused_reached)" = 0 ] && echo 0 || echo 1)" \
			"$name: (b), (c) and (d) are refused 403 with an error that names the rule, with no record at the stand-in API$([ "$label" = kind ] && echo "; with no profile, the kind's allow refuses them")" \
			"token ${K47OUT[token]:-}; messages ${K47OUT[messages]:-}; put ${K47OUT[put]:-}; the stand recorded $(k47_field "$api" refused_reached) of them"
		judge "$([ "$(k47_field "$exchanges" identity_tokens)" -ge 1 ] 2>/dev/null && [ "$(k47_field "$exchanges" other_audiences)" = 0 ] && echo 0 || echo 1)" \
			"$name: the identity reader records its bound account and the audience https://api.anthropic.com" \
			"the iam stand minted $(k47_field "$exchanges" identity_tokens) identity token(s) of $account for https://api.anthropic.com and $(k47_field "$exchanges" other_audiences) for any other audience"
		judge "$([ "$(k47_field "$exchanges" exchanges)" -ge 1 ] 2>/dev/null && [ "$(k47_field "$exchanges" matching)" = "$(k47_field "$exchanges" exchanges)" ] && [ "$(k47_field "$api" distinct)" = 1 ] && [ "$(k47_field "$api" token_ok)" = 3 ] && echo 0 || echo 1)" \
			"$name: one exchange serves its three allowed requests, with the reader's token as its assertion and the ids of its stored value" \
			"the three requests carried $(k47_field "$api" distinct) distinct token(s), one the exchange answered for $svac; the exchange was asked $(k47_field "$exchanges" exchanges) time(s) for $svac in this run (the session's release mints once to learn its slots, the proxy once for its calls), $(k47_field "$exchanges" matching) of them with the reader's token for $account and organization $org, rule $rule, workspace $ws"
		deferred "$name: the command's environment holds the placeholder in ANTHROPIC_ADMIN_TOKEN" "the variables slice (s-vars, SC2)" \
			"ANTHROPIC_ADMIN_TOKEN read '${K47OUT[admin_token]:-unread}' against the placeholder in $name"
		judge "$([ "$(k47_field "$env_hits" hits)" = 0 ] && [ "$(k47_field "$env_hits" bytes)" -gt 0 ] 2>/dev/null && [ "$(k47_field "$release_hits" hits)" = 0 ] && [ "$(k47_field "$release_hits" bytes)" -gt 0 ] 2>/dev/null && echo 0 || echo 1)" \
			"$name: neither the command's environment nor the release answer holds a string that starts with sk-ant-oat01-" \
			"environment $env_hits; release answer $release_hits"
		judge "$([ "$(k47_field "$lines" lines)" = 6 ] && [ "$(k47_field "$lines" allowed)" = 3 ] && [ "$(k47_field "$lines" allowed_mint)" = 3 ] && [ "$(k47_field "$lines" refused)" = 3 ] && [ "$(k47_field "$lines" refused_rule)" = 3 ] && echo 0 || echo 1)" \
			"$name: the broker logs one line for each of the six requests, allowed or refused with its reason, and each allowed line names the way mint" \
			"$(k47_field "$lines" lines) lines, $(k47_field "$lines" allowed) allowed ($(k47_field "$lines" allowed_mint) naming mint), $(k47_field "$lines" refused) refused ($(k47_field "$lines" refused_rule) naming an allow rule: $(k47_field "$lines" refused_methods))"
		local hash
		hash="$(printf '%s' "$token" | sha256sum | cut -d' ' -f1)"
		judge "$([ -n "$token" ] && contains "$hash" "$(k47_field "$lines" mint_hashes)" && [ "$(k47_field "$lines" mints)" = "$(k47_field "$lines" mints_hashed)" ] && echo 0 || echo 1)" \
			"$name: a mint line holds the SHA-256 of the token the proxy swapped in" \
			"$(k47_field "$lines" mints) mint line(s), $(k47_field "$lines" mints_hashed) with a SHA-256; one is the token's own hash: $(contains "$hash" "$(k47_field "$lines" mint_hashes)" && echo yes || echo no)"
	done
	local log_hits
	log_hits="$(k47_hits "$AIRLOCK_DIR"/broker*.log)"
	observe "sk-ant-oat01- in every line the stack's brokers logged: $log_hits"
	judge "$([ "$(k47_field "$log_hits" hits)" = 0 ] && [ "$(k47_field "$log_hits" bytes)" -gt 0 ] 2>/dev/null && echo 0 || echo 1)" \
		"no mint line, and no other line, holds a token: the brokers' logs hold no sk-ant-oat01-" "$log_hits"
	local api_hits
	api_hits="$(k47_hits "$n_api_file")"
	control "the same search over the stand-in API's record of N's (a): $api_hits"
	judge "$([ "$(k47_field "$api_hits" hits)" -ge 1 ] 2>/dev/null && echo 0 || echo 1)" \
		"negative control: the search for sk-ant-oat01- over the stand-in API's record of (a) finds the token" "$api_hits"

	# --- The parent whose NO_PROXY holds api.anthropic.com, with N's grant (handed back). ---
	local before_parent after_parent parent_lines parent_api
	before_parent="localhost,api.anthropic.com"
	api_mark="$(records_count anthropic)"
	k47_log_mark
	k47_steps parent "$AIRLOCK_ANTHROPIC_NARROWED_SECRET" get
	after_parent="$(
		export NO_PROXY="$before_parent" no_proxy="$before_parent"
		k47_run parent "$AIRLOCK_ANTHROPIC_NARROWED_SECRET" 1h "a parent whose NO_PROXY names api.anthropic.com sends (a)'s GET" >/dev/null 2>&1
		printf '%s|%s' "$NO_PROXY" "$no_proxy"
	)"
	k47_read_out parent
	parent_lines="$(k47_log_since | k47_lines "$AIRLOCK_ANTHROPIC_NARROWED_SECRET")"
	records anthropic | jq --argjson n "$api_mark" '.[$n:]' >"$d/api-parent.json"
	parent_api="$(k47_api "$d/api-parent.json" "$d/tokens.json" "$(stored_value "${STACK_SECRETS_PREFIX}airlock-anthropic-narrowed" | jq -r .service_account_id)")"
	observe "a parent with NO_PROXY=$before_parent: the child's NO_PROXY was '${K47OUT[no_proxy]:-}', its GET ${K47OUT[get]:-}; the broker's lines: $parent_lines; the stand: $parent_api; the parent's NO_PROXY and no_proxy after the run: $after_parent"
	judge "$([ "$(k47_code get)" = 200 ] && [ "$(k47_field "$parent_lines" allowed)" = 1 ] && [ "$(k47_field "$parent_api" token_ok)" = 1 ] && [ "$after_parent" = "$before_parent|$before_parent" ] && echo 0 || echo 1)" \
		"the call from the parent whose NO_PROXY holds api.anthropic.com reaches the proxy, and that parent's own NO_PROXY is unchanged" \
		"the GET answered $(k47_code get), the broker carried $(k47_field "$parent_lines" allowed) call of it with the minted token ($(k47_field "$parent_api" token_ok) at the stand), and the parent's NO_PROXY and no_proxy read '$after_parent' after it"

	# --- Its control: the same parent with a grant of another kind keeps the entry. ---
	local other_lines other_api
	api_mark="$(records_count anthropic)"
	k47_log_mark
	k47_steps other AIRLOCK_DEMO_TOKEN get
	(
		export NO_PROXY="$before_parent" no_proxy="$before_parent"
		k47_run other AIRLOCK_DEMO_TOKEN 30m "a parent whose NO_PROXY names api.anthropic.com, with a grant of another kind, calls it" >/dev/null 2>&1
	)
	k47_read_out other
	other_lines="$(k47_log_since | jq -Rc 'fromjson? | select(.host == "api.anthropic.com")' | wc -l | tr -d ' ')"
	records anthropic | jq --argjson n "$api_mark" '.[$n:]' >"$d/api-other.json"
	other_api="$(k47_api "$d/api-other.json" "$d/tokens.json" none)"
	control "a parent with NO_PROXY=$before_parent and a grant of AIRLOCK_DEMO_TOKEN (kind stest): the child's NO_PROXY was '${K47OUT[no_proxy]:-}', its GET ${K47OUT[get]:-}; the brokers wrote $other_lines line(s) for api.anthropic.com; the stand, which the call reaches directly at its --resolve address when it leaves the proxy out: $other_api"
	judge "$(case ",${K47OUT[no_proxy]:-}," in *,api.anthropic.com,*) [ "$other_lines" = 0 ] && echo 0 || echo 1 ;; *) echo 1 ;; esac)" \
		"negative control: with a grant of another kind the child keeps the NO_PROXY entry, and its call to api.anthropic.com does not reach the proxy" \
		"the child's NO_PROXY read '${K47OUT[no_proxy]:-}' and the brokers logged $other_lines line(s) for the host"

	# --- The 3601 answer: a new grant of N (another lifetime, so no live grant is handed back),
	# released while the exchange answers 3600, and its command's first call made only once the
	# exchange answers 3601, so the proxy's own mint is the one that meets it. ---
	local pid i tokens_before fresh_lines fresh_api fresh_tokens n_svac
	n_svac="$(stored_value "${STACK_SECRETS_PREFIX}airlock-anthropic-narrowed" | jq -r .service_account_id)"
	api_mark="$(records_count anthropic)"
	k47_log_mark
	k47_steps fresh "$AIRLOCK_ANTHROPIC_NARROWED_SECRET" gated
	rm -f "$d/ready-fresh" "$d/go-fresh"
	k47_run fresh "$AIRLOCK_ANTHROPIC_NARROWED_SECRET" 50m "a new grant whose first call meets an exchange that answers expires_in 3601" &
	pid=$!
	for ((i = 0; i < 600; i++)); do
		[ -e "$d/ready-fresh" ] && break
		kill -0 "$pid" 2>/dev/null || break
		sleep 0.5
	done
	tokens_before="$(curl -sS "$AIRLOCK_ANTHROPIC_TOKENS_URL" | jq length)"
	curl -sS -X POST -H 'Content-Type: application/json' --data '{"expires_in": 3601}' "$AIRLOCK_ANTHROPIC_ANSWER_URL" >"$d/answer-3601.json"
	: >"$d/go-fresh"
	wait "$pid"
	k47_read_out fresh
	curl -sS -X POST -H 'Content-Type: application/json' --data '{"expires_in": 3600}' "$AIRLOCK_ANTHROPIC_ANSWER_URL" >/dev/null
	fresh_lines="$(k47_log_since | k47_lines "$AIRLOCK_ANTHROPIC_NARROWED_SECRET")"
	records anthropic | jq --argjson n "$api_mark" '.[$n:]' >"$d/api-fresh.json"
	fresh_api="$(k47_api "$d/api-fresh.json" "$d/tokens.json" "$n_svac")"
	fresh_tokens="$(curl -sS "$AIRLOCK_ANTHROPIC_TOKENS_URL" | jq --argjson n "${tokens_before:-0}" --arg s "$n_svac" '[.[$n:][] | select(.service_account_id == $s and .expires_in == 3601)] | length')"
	observe "after the exchange answered $(jq -c . "$d/answer-3601.json" 2>/dev/null): the new grant's GET ${K47OUT[get]:-not made}; the exchange answered $fresh_tokens token(s) of 3601 seconds for $n_svac after the switch; the broker's lines: $fresh_lines (earlier grants of N: $n_grants); the stand: $fresh_api"
	judge "$([ -e "$d/ready-fresh" ] && [ "$fresh_tokens" -ge 1 ] 2>/dev/null && [ "$(k47_code get)" = 403 ] && [ "$(k47_field "$fresh_api" records)" = 0 ] && echo 0 || echo 1)" \
		"the request after the exchange answers an expires_in of 3601 is refused, and the stand-in API records nothing for it" \
		"the command reached its call: $([ -e "$d/ready-fresh" ] && echo yes || echo no); a fresh mint met the 3601 answer ($fresh_tokens token(s)); the GET answered ${K47OUT[get]:-nothing}; the stand recorded $(k47_field "$fresh_api" records) request(s)"

	# --- The rules test on a copy whose anthropic kind allows GET alone. ---
	local copy_out copy_status head_status
	jq '(.kinds[] | select(.name == "anthropic") | .allow) = [{"method": "GET", "pathPrefix": "/v1/organizations/"}]' "$AIRLOCK_PROFILES_FILE" >"$d/get-only.json"
	k47_secrets_json "$AIRLOCK_MEMORY_SECRETS_FILE" >"$d/secrets.json"
	copy_out="$("$BROKER_BIN" profiles check "$d/get-only.json" --secrets-json "$d/secrets.json" 2>&1)"
	copy_status=$?
	"$BROKER_BIN" profiles check "$AIRLOCK_PROFILES_FILE" --secrets-json "$d/secrets.json" >"$d/head-check.txt" 2>&1
	head_status=$?
	observe "the rules test on the GET-only copy exited $copy_status: $(printf '%s' "$copy_out" | grep -i 'outside' | tr '\n' ' ')"
	observe "the same test on the head's file exited $head_status"
	judge "$([ "$copy_status" != 0 ] && [ "$head_status" = 0 ] && contains "$AIRLOCK_ANTHROPIC_NARROWED_SECRET" "$copy_out" && contains "POST /v1/organizations/" "$copy_out" && contains "DELETE /v1/organizations/" "$copy_out" && echo 0 || echo 1)" \
		"the rules test refuses the copy, and names each profile row its kind's allow does not hold, POST and DELETE under /v1/organizations/" \
		"the copy exited $copy_status naming $AIRLOCK_ANTHROPIC_NARROWED_SECRET's rows: $(printf '%s' "$copy_out" | grep -c 'outside') line(s); the head's file exited $head_status"

	# --- The control of the kind's allow: a broker whose proxy reads a profile's allow alone. ---
	local ctl_api
	if k47_control_broker kind-allow; then
		front_backends "$EXTRA_API_ADDR" "$EXTRA_PROXY_ADDR"
		api_mark="$(records_count anthropic)"
		k47_steps ctl-kind "$AIRLOCK_ANTHROPIC_KIND_SECRET" messages
		k47_run ctl-kind "$AIRLOCK_ANTHROPIC_KIND_SECRET" 1h "secret K's POST /v1/messages at a broker that reads a profile's allow alone"
		front_backends_stack
		records anthropic | jq --argjson n "$api_mark" '.[$n:]' >"$d/api-ctl-kind.json"
		curl -sS "$AIRLOCK_ANTHROPIC_TOKENS_URL" >"$d/tokens.json"
		ctl_api="$(jq --slurpfile toks "$d/tokens.json" '[.[] | select(.path == "/v1/messages") | ((.header.Authorization // [])[0] // "" | ltrimstr("Bearer ")) as $a | select($toks[0] | map(.access_token) | index($a) != null)] | length' "$d/api-ctl-kind.json")"
		control "a broker built from a copy of this module whose decision skips the kind's allow (proxyrules check, 'not allowed by rule' taken out): K's POST /v1/messages answered ${K47OUT[messages]:-nothing}, and the stand recorded $ctl_api POST /v1/messages carrying a token the exchange answered"
		judge "$([ "$(k47_code messages)" = 200 ] && [ "$ctl_api" -ge 1 ] 2>/dev/null && echo 0 || echo 1)" \
			"negative control: with the kind's allow out of the decision, K's POST /v1/messages reaches the stand-in API with the exchange's token" \
			"it answered $(k47_code messages) and the stand recorded $ctl_api such request(s)"
	else
		control "UNKNOWN: $K47_CONTROL_WHY"
		fail "negative control: with the kind's allow out of the decision, K's POST /v1/messages reaches the stand-in API — UNKNOWN, $K47_CONTROL_WHY"
	fi

	# --- The control of the lifetime bound: a broker whose minter takes any lifetime. ---
	local life_api
	if k47_control_broker lifetime; then
		front_backends "$EXTRA_API_ADDR" "$EXTRA_PROXY_ADDR"
		curl -sS -X POST -H 'Content-Type: application/json' --data '{"expires_in": 3601}' "$AIRLOCK_ANTHROPIC_ANSWER_URL" >/dev/null
		tokens_before="$(curl -sS "$AIRLOCK_ANTHROPIC_TOKENS_URL" | jq length)"
		api_mark="$(records_count anthropic)"
		k47_steps ctl-life "$AIRLOCK_ANTHROPIC_NARROWED_SECRET" get
		k47_run ctl-life "$AIRLOCK_ANTHROPIC_NARROWED_SECRET" 50m "the new grant's GET after a 3601 answer at a broker whose minter takes any lifetime"
		front_backends_stack
		curl -sS -X POST -H 'Content-Type: application/json' --data '{"expires_in": 3600}' "$AIRLOCK_ANTHROPIC_ANSWER_URL" >/dev/null
		records anthropic | jq --argjson n "$api_mark" '.[$n:]' >"$d/api-ctl-life.json"
		curl -sS "$AIRLOCK_ANTHROPIC_TOKENS_URL" >"$d/tokens.json"
		life_api="$(jq --slurpfile toks "$d/tokens.json" --argjson n "${tokens_before:-0}" '[.[] | select(.path == "/v1/organizations/workspaces") | ((.header.Authorization // [])[0] // "" | ltrimstr("Bearer ")) as $a | select($toks[0][$n:] | map(select(.expires_in == 3601) | .access_token) | index($a) != null)] | length' "$d/api-ctl-life.json")"
		control "a broker built from a copy of this module whose anthropic-federation minter takes any lifetime: the GET after the 3601 answer answered ${K47OUT[get]:-nothing}, and the stand recorded $life_api GET carrying a 3601-second token"
		judge "$([ "$(k47_code get)" = 200 ] && [ "$life_api" -ge 1 ] 2>/dev/null && echo 0 || echo 1)" \
			"negative control: with the minter taking any lifetime, the request after the 3601 answer reaches the stand-in API" \
			"it answered $(k47_code get) and the stand recorded $life_api such request(s)"
	else
		control "UNKNOWN: $K47_CONTROL_WHY"
		fail "negative control: with the minter taking any lifetime, the request after the 3601 answer reaches the stand-in API — UNKNOWN, $K47_CONTROL_WHY"
	fi

	stop_stack
}

# k47_read_out reads one run's output file into K47OUT, for a run whose k47_run ran in a subshell
# or in the background, where the K47OUT it set is not this shell's.
k47_read_out() { # <label>
	local key value
	K47OUT=()
	while IFS='=' read -r key value; do [ -n "$key" ] && K47OUT["$key"]="$value"; done <"$WORK_DIR/k47/out-$1" 2>/dev/null
}

###############################################################################################

# From here on a step that answers non-zero is a property that did not pass, not the end of the
# run: a check must report every one of its properties, and a refused request, a command that
# exited 1 and a grep that found nothing are all ordinary answers a step reads. Everything the
# run needs before this point - its arguments, its work directory and its stack - is still
# under set -e, and await ends the run itself when a stack does not come up.
#
# No check below turns it back on. A `set -e` in one of them re-arms it for every step of every
# check after it, and the step it would then end the run at is the one a failing run most needs
# reported: k47's reading of a control broker that did not build, say, which would leave the
# run with no result block at all.
set +e

case "$CHECK_ID" in
k9) check_k9 ;;
k47) check_k47 ;;
esac

report
