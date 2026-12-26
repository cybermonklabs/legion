#!/usr/bin/env bash
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ENVOY_DIR="$(cd "$SCRIPT_DIR/.." && pwd)"
LEAN_DIR="$ENVOY_DIR/internal/cipher/proxyrules/lean"
# shellcheck source=packages/envoy/scripts/airlock/k7-consumers.sh
source "$SCRIPT_DIR/airlock/k7-consumers.sh"
# shellcheck source=packages/envoy/scripts/lib/rig-banner.sh
source "$SCRIPT_DIR/lib/rig-banner.sh"
# shellcheck source-path=SCRIPTDIR source=lib/pg-url.sh
source "$SCRIPT_DIR/lib/pg-url.sh"
# shellcheck source-path=SCRIPTDIR source=lib/exec-env.sh
source "$SCRIPT_DIR/lib/exec-env.sh"
# shellcheck source-path=SCRIPTDIR source=lib/await.sh
source "$SCRIPT_DIR/lib/await.sh"
await_as airlock-check '; see %s'

usage() {
	cat <<'EOF'
usage: airlock-check.sh <id> [--keep-stack]

Runs one before_merge check of the airlock's verification document and prints, for each
property the check's outcome sentence names, what it expected beside what it got.

  <id>           k1, k2, k3, k4, k5, k6, k7, k8, k9, k15, k47 or bound-github
  --keep-stack   leave the stack and this run's work directory up, to look at a failure with
  --help         print this

k7 needs AIRLOCK_GCLOUD_SECRET, AIRLOCK_GWS_READ_SECRET and AIRLOCK_GWS_ADMIN_SECRET (the broker
names of the operator's gcloud and Google Workspace logins) and AIRLOCK_GWS_TIER_KEY (the account
key in gws/accounts.json whose read tier it reports) in its environment, and refuses to start
without them.

bound-github starts the stack with DEV_AIRLOCK_PROXIED_GITHUB=1, so GitHub's names reach its GitHub
stand, and runs the GitHub CLI release it pins, fetched from github.com and held to its SHA-256.

--keep-stack does not work with k6: k6 starts a second stack (its --no-kind control) after the
first, and with the first kept up the second cannot bind (listen tcp 127.0.0.2:443: bind: address
already in use). Use --keep-stack with the other checks.

It exits 0 only when every property passed, 1 when one did not, 2 on a usage error, and 3 when
every property it judged passed and one it could not judge here (an UNKNOWN: or DEFERRED: line),
which is no pass. k9 takes about twenty-five minutes and k47 about ten; every other check takes a
few.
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
k1 | k2 | k3 | k4 | k5 | k6 | k7 | k8 | k9 | k15 | k47 | bound-github) ;;
*)
	echo "airlock-check: $CHECK_ID is no check of this document; it holds k1, k2, k3, k4, k5, k6, k7, k8, k9, k15, k47 and bound-github" >&2
	usage >&2
	exit 2
	;;
esac

if [ "$CHECK_ID" = k7 ]; then
	k7_consumer_require_inputs || exit $?
fi

WORK_DIR="$(mktemp -d "${TMPDIR:-/tmp}/airlock-check-$CHECK_ID.XXXXXX")"
STACK_LOG="$WORK_DIR/stack.log"
STACK_PID=""
STACK_STANDS_PID=""
STACK_BROKER_PID=""
STACK_BROKER_LOG=""
EXTRA_BROKER_PIDS=()
HELPER_PIDS=()

cleanup() {
	local pid
	await_stop_line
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
	if [ -n "$STACK_PID" ] && kill -0 "$STACK_PID" 2>/dev/null; then
		kill "$STACK_PID" 2>/dev/null || true
		wait "$STACK_PID" 2>/dev/null || true
	fi
	[ -z "$STACK_PID" ] || await_inner_stop_lines "$STACK_LOG"
	if [ "$KEEP_STACK" = true ]; then
		echo "airlock-check: work directory kept at $WORK_DIR" >&2
	else
		rm -rf "$WORK_DIR"
	fi
}
trap cleanup EXIT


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

deferred() {
	NOT_JUDGED=$((NOT_JUDGED + 1))
	VERDICTS+=("DEFERRED: $1 — deferred to $2: $3")
}

judge() {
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


digest() { printf '%s' "$1" | sha256sum | cut -c1-16; }
shape() { printf 'len=%d sha256=%s' "${#1}" "$(digest "$1")"; }

contains() { case "$2" in *"$1"*) return 0 ;; *) return 1 ;; esac; }


await_exited() {
	if [ "$2" = "$1" ]; then
		echo "airlock-check: $1 exited before it was ready; see $3" >&2
	else
		echo "airlock-check: $2 exited while waiting for $1; see $3" >&2
	fi
	tail -n 20 "$3" >&2 || true
}

await_intermediate() {
	await_until "$1's proxy intermediate from the stack's CA stand" "$1" "$3" "$2" \
		"the stack's dev-airlock-stands" "$STACK_STANDS_PID" "$STACK_LOG" \
		-- log_record "$2" message 'proxy intermediate'
}

start_stack() {
	echo "airlock-check: starting the stack (dev-airlock.sh $*)..." >&2
	: >"$STACK_LOG"
	bash "$SCRIPT_DIR/dev-airlock.sh" "$@" >"$STACK_LOG" 2>&1 &
	STACK_PID=$!
	await "the stack" "$STACK_LOG" "^${DEV_AIRLOCK_BANNER[1]//./\\.}\$" "$STACK_PID"
	rig_banner_export "$STACK_LOG" "${DEV_BROKER_BANNER[@]}"
	rig_banner_export "$STACK_LOG" "${DEV_AIRLOCK_BANNER[@]}"
	mapfile -t BROKER_API_ADDRS < <(sed -n 's/^  broker [0-9]*: *api \([^,]*\),.*/\1/p' "$STACK_LOG")
	mapfile -t BROKER_PROXY_ADDRS < <(sed -n 's/^  broker [0-9]*:.*proxy \([^,]*\),.*/\1/p' "$STACK_LOG")
	STACK_STANDS_PID="$(sed -n 's/^  dev-airlock-stands: *pid \([0-9]*\),.*/\1/p' "$STACK_LOG" | head -n 1)"
	STACK_BROKER_PID="$(sed -n 's/^  broker [0-9]*:.*pid \([0-9]*\),.*/\1/p' "$STACK_LOG" | head -n 1)"
	STACK_BROKER_LOG="$(sed -n 's/^  broker [0-9]*:.*, pid [0-9]*, log \(.*\)$/\1/p' "$STACK_LOG" | head -n 1)"
	STACK_DB_NAME="$(sed -n 's/^dev-airlock: created isolated database \([a-z0-9_]*\).*/\1/p' "$STACK_LOG" | head -n 1)"
	if [ -n "${DEV_BROKER_POSTGRES_URL:-}" ] && [[ "$DEV_BROKER_POSTGRES_URL" =~ ^(postgres(ql)?://[^/?]+)/[^/?]*(\?.*)?$ ]]; then
		STACK_DB_URL="${BASH_REMATCH[1]}/${STACK_DB_NAME}${BASH_REMATCH[3]:-}"
	else
		STACK_DB_URL="postgres://postgres:dispatch@127.0.0.1:55432/${STACK_DB_NAME}?sslmode=disable"
	fi
	BROKER_BIN="$DEV_BROKER_DIR/bin/broker"
	STANDS_BIN="$DEV_BROKER_DIR/bin/dev-airlock-stands"
	echo "airlock-check: the stack is up (${#BROKER_API_ADDRS[@]} brokers, work directory $AIRLOCK_DIR)" >&2
}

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

broker_env() {
	broker_env_of "$STACK_BROKER_PID" "$@"
}

start_extra_broker() {
	local name="$1"
	shift
	EXTRA_LOG="$WORK_DIR/broker-$name.log"
	: >"$EXTRA_LOG"
	broker_env BROKER_LISTEN_ADDR="127.0.0.1:0" BROKER_AIRLOCK_LISTEN_ADDR="127.0.0.1:0" BROKER_METRICS_LISTEN_ADDR="127.0.0.1:0" "$@"
	( with_broker_env "${EXTRA_BROKER_BIN:-$BROKER_BIN}" ) >"$EXTRA_LOG" 2>&1 &
	EXTRA_PID=$!
	EXTRA_BROKER_PIDS+=("$EXTRA_PID")
	await_message "the $name broker" "$EXTRA_LOG" 'airlock proxy listening' "$EXTRA_PID"
	EXTRA_API_ADDR="$(logged_addr 'broker listening' "$EXTRA_LOG")"
	EXTRA_PROXY_ADDR="$(logged_addr 'airlock proxy listening' "$EXTRA_LOG")"
}

write_backends() {
	local file="$AIRLOCK_DIR/$1"
	shift
	printf '%s\n' "$@" >"$file" && return
	echo "airlock-check: the backends file $file could not be written, so its front would keep the brokers it has" >&2
	exit 1
}
front_backends() {
	write_backends api-backends "$1"
	write_backends proxy-backends "$2"
}
front_backends_stack() {
	write_backends api-backends "${BROKER_API_ADDRS[@]}"
	write_backends proxy-backends "${BROKER_PROXY_ADDRS[@]}"
}

bound_call_lines() {
	jq -Rc 'fromjson? | objects | select(.message == "airlock proxy: a call to a bound host" or (.message == "broker: answer refused" and .caller_class == "airlock"))' "$@" 2>/dev/null || true
}

tunnel_lines() {
	jq -Rc 'fromjson? | objects | select(.message == "airlock proxy: a tunnel")' "$@" 2>/dev/null || true
}

refusal_lines() {
	bound_call_lines "$AIRLOCK_DIR"/broker*.log |
		jq -s --arg c "$1" --arg h "${2:-}" '[.[] | select(.message == "broker: answer refused" and .code == $c and ($h == "" or .host == $h))] | length'
}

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


release() {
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

release_values() {
	local url proof
	url="$AGENT_SECRETS_URL/v1/grants/$GRANT_ID/values"
	proof="$(agent-secrets sign --method POST --url "$url")"
	RELEASE_JSON="$(curl -sS -X POST -H "Proof: $proof" "$url")"
	PLACEHOLDER="$(printf '%s' "$RELEASE_JSON" | jq -r --arg n "$1" '.airlock.names[$n].value // ""')"
	PROXY_PASSWORD="$(printf '%s' "$RELEASE_JSON" | jq -r '.airlock.proxy_password // ""')"
}

grant_read() {
	local read_exit=0 status state
	status="$(agent-secrets status "$2" --json 2>"$WORK_DIR/status.err")" || read_exit=$?
	GRANT_ID="$(printf '%s' "$status" | jq -r '.grant_id // ""' 2>/dev/null)"
	[ -z "$GRANT_ID" ] || return 0
	state="$(printf '%s' "$status" | jq -r '.state // ""' 2>/dev/null)"
	if [ "$read_exit" != 0 ] || [ -z "$state" ]; then
		echo "airlock-check: the status read of the request for $1 after its approval was refused: agent-secrets status $2 exited $read_exit with no state; see $WORK_DIR/status.err: $(cat "$WORK_DIR/status.err")" >&2
	elif [ "$state" = pending ]; then
		echo "airlock-check: the approval page answered that the request for $1 was decided, and agent-secrets status $2 still reads it pending" >&2
	else
		echo "airlock-check: the request for $1 was decided with no grant after its approval: $state" >&2
	fi
	return 1
}

release_approved() {
	RELEASE_JSON="" PLACEHOLDER="" PROXY_PASSWORD="" GRANT_ID=""
	RELEASE_REQUEST="$(agent-secrets request "$1" --ttl "$2" --reason "$3" --json 2>"$WORK_DIR/request.err")"
	GRANT_ID="$(printf '%s' "$RELEASE_REQUEST" | jq -r '.grant_id // ""' 2>/dev/null)"
	if [ -z "$GRANT_ID" ]; then
		local request record failed
		request="$(printf '%s' "$RELEASE_REQUEST" | jq -r '.request_id // ""' 2>/dev/null)"
		record="$(printf '%s' "$RELEASE_REQUEST" | jq -r '.approve_url // ""' 2>/dev/null | grep -o '[0-9a-f]\{64\}' | head -n 1)"
		[ -n "$request" ] && [ -n "$record" ] || {
			echo "airlock-check: the request for $1 is neither granted nor waiting for a person: $(cat "$WORK_DIR/request.err")" >&2
			return 1
		}
		if ! failed="$(approve_record "$record" 2>&1 >/dev/null)"; then
			if grep -qxF "$record" "$WORK_DIR/approve/policy-stale" 2>/dev/null; then
				echo "airlock-check: the approval of the request for $1 answered 503 POLICY_STALE" >&2
			else
				echo "airlock-check: the approval of the request for $1 failed: $failed" >&2
			fi
			return 1
		fi
		grant_read "$1" "$request" || return 1
	fi
	release_values "$1"
}

proxy_for() { printf 'http://agent-secrets:%s@%s' "$PROXY_PASSWORD" "$1"; }

proxy_config() { printf 'proxy = "%s"\n' "$(proxy_for "$1")"; }

records() { curl -sS "$AIRLOCK_RECORDS_URL/records/$1"; }
records_count() { records "$1" | jq 'length'; }
refusals_of() { curl -sS "$AIRLOCK_RECORDS_URL/refusals/$1" 2>/dev/null | jq -ce 'if type == "array" then . else empty end' 2>/dev/null || true; }

reread_all() {
	local addr proof code
	for addr in "${BROKER_API_ADDRS[@]}"; do
		if ! proof="$(agent-secrets sign --method POST --url "$AGENT_SECRETS_URL/v1/secrets/$1/reread")"; then
			fail "the stack's session could not sign the reread of $1"
			return 1
		fi
		code="$(curl -sS -o /dev/null -w '%{http_code}' -X POST -H "Proof: $proof" "http://$addr/v1/secrets/$1/reread")"
		if [ "$code" != 200 ]; then
			fail "the broker at $addr answered the reread of $1 $code, not 200"
			return 1
		fi
	done
}

add_fake_secret() {
	local tmp="$WORK_DIR/memory-secrets.json"
	jq --arg name "$1" --argjson tags "$2" --arg value "$3" \
		'.secrets += [{name: $name, tags: $tags, value: $value}]' \
		"$AIRLOCK_MEMORY_SECRETS_FILE" >"$tmp"
	cat "$tmp" >"$AIRLOCK_MEMORY_SECRETS_FILE"
	rm -f "$tmp"
}

set_fake_value() {
	local tmp="$WORK_DIR/memory-secrets.json"
	jq --arg name "$1" --arg value "$2" \
		'.secrets = [.secrets[] | if .name == $name then .value = $value else . end]' \
		"$AIRLOCK_MEMORY_SECRETS_FILE" >"$tmp"
	cat "$tmp" >"$AIRLOCK_MEMORY_SECRETS_FILE"
	rm -f "$tmp"
}

set_fake_tags() {
	local tmp="$WORK_DIR/memory-secrets.json"
	jq --arg name "$1" --argjson tags "$2" \
		'.secrets = [.secrets[] | if .name == $name then .tags = $tags else . end]' \
		"$AIRLOCK_MEMORY_SECRETS_FILE" >"$tmp"
	cat "$tmp" >"$AIRLOCK_MEMORY_SECRETS_FILE"
	rm -f "$tmp"
}

stored_value() { jq -r --arg n "$1" '.secrets[] | select(.name == $n) | .value' "$AIRLOCK_MEMORY_SECRETS_FILE"; }

header_of() { records "$1" | jq -r --argjson i "$2" --arg h "$3" '.[$i].header[$h][0] // ""'; }
record_field() { records "$1" | jq -r --argjson i "$2" --arg f "$3" '.[$i][$f] // ""'; }

github_revokes() { records github | jq '[(. // [])[] | select(.method == "DELETE" and .path == "/installation/token")] | length'; }
github_tokens() { records github | jq '[(. // [])[] | select(.method == "POST" and (.path | endswith("/access_tokens")))] | length'; }

psql_stack() { pg_url_run "$STACK_DB_URL" psql -Atq -v ON_ERROR_STOP=1 "$@"; }


k1_python() {
	local python
	python="$(python3 -I -c 'import sys; print(sys.executable)')" || return 1
	[[ "$python" == /* && -x "$python" ]] || {
		echo "airlock-check: python3 did not report an absolute executable path: $python" >&2
		return 1
	}
	printf '%s\n' "$python"
}

k1_case() {
	local name="$1" label="$2" value="$3" bound="$4" python
	local dir="$WORK_DIR/k1-$label"
	mkdir -p "$dir"
	printf '%s' "$value" | od -An -tx1 -v | tr -d ' \n' >"$dir/needles"
	echo >>"$dir/needles"
	chmod 600 "$dir/needles"
	cat >"$dir/command.sh" <<EOF
printf 'Authorization: Bearer %s' "\$$name" | curl -fsS -H @- $AIRLOCK_S_URL/ok >curl.out
env > env.txt
: > ready
cat >/dev/null
EOF
	python="$(k1_python)"
	awaiting "memscan.py's run of k1's $label command (its ready file, the scan and the command's exit)" "$dir/cli.err"
	"$python" "$SCRIPT_DIR/airlock/memscan.py" "$dir/ready" "$dir/needles" "$dir/scan.json" "$dir" \
		agent-secrets "$name" -- sh "$dir/command.sh" 2>"$dir/cli.err" || true
	awaited
	K1_EXIT="$(jq -r '.exit' "$dir/scan.json")"
	K1_MEM="$(jq -r '.memory_hits[0]' "$dir/scan.json")"
	K1_ENVIRON="$(jq -r '.environ_hits[0]' "$dir/scan.json")"
	K1_REGIONS="$(jq -r '.regions' "$dir/scan.json")"
	K1_SCANNED_BYTES="$(jq -r '.bytes' "$dir/scan.json")"
	K1_SCAN_ERROR="$(jq -r '.scan_error' "$dir/scan.json")"
	K1_ENVIRON_BYTES="$(jq -r '.environ_bytes' "$dir/scan.json")"
	K1_FILES="$(grep -rlF "$value" "$dir" 2>/dev/null | grep -v '/needles$' | sed "s|$dir/||" | tr '\n' ' ')"
	read -r K1_DIR_FILES K1_DIR_BYTES < <(find "$dir" -type f ! -name needles -printf '%s\n' 2>/dev/null | awk '{n++; t+=$1} END {print n+0, t+0}')
	K1_ENV_FILE_BYTES="$(stat -c %s "$dir/env.txt" 2>/dev/null || echo 0)"
	K1_HEADER="$(header_of s -1 Authorization)"
	K1_PATH="$(record_field s -1 path)"
	K1_RECORD="$(records s | jq -c '.[-1] // empty | del(.header.Authorization)')"
	K1_RECORD_BYTES="${#K1_RECORD}"
	K1_RECORD_HITS=0
	if contains "$value" "$K1_RECORD"; then K1_RECORD_HITS=1; fi
	RELEASE_JSON=""
	release "$name" 10m >/dev/null 2>&1 || true
	K1_ANSWER_BYTES="${#RELEASE_JSON}"
	K1_ANSWER_HITS=0
	if contains "$value" "$RELEASE_JSON"; then K1_ANSWER_HITS=1; fi
	K1_ENV_FILE_HITS="$(grep -cF "$value" "$dir/env.txt" 2>/dev/null || true)"
	[ -n "$K1_ENV_FILE_HITS" ] || K1_ENV_FILE_HITS=0
	if [ "$bound" = true ]; then
		observe "$label: the command exited $K1_EXIT; S's last record is $K1_PATH and its Authorization is $(shape "$K1_HEADER") (compared by SHA-256 and length)"
		observe "$label: the value is $(shape "$value"); scanned $K1_REGIONS readable regions ($K1_SCANNED_BYTES bytes) of the command's memory${K1_SCAN_ERROR:+ (scan error: $K1_SCAN_ERROR)}"
		observe "$label: hits for the value — memory $K1_MEM, /proc/<pid>/environ $K1_ENVIRON, the broker's answer $K1_ANSWER_HITS, S's record outside Authorization $K1_RECORD_HITS, env.txt $K1_ENV_FILE_HITS, files under the working directory: ${K1_FILES:-none}"
		observe "$label: what each place held — S's record $K1_RECORD_BYTES bytes outside its Authorization header, the broker's answer $K1_ANSWER_BYTES bytes, /proc/<pid>/environ $K1_ENVIRON_BYTES bytes, env.txt $K1_ENV_FILE_BYTES bytes, and $K1_DIR_FILES files of $K1_DIR_BYTES bytes under the working directory"
	else
		control "$label with no proxy block: the command exited $K1_EXIT; the value's hits are $K1_ENV_FILE_HITS in env.txt and $K1_ENVIRON in /proc/<pid>/environ, against $(shape "$value") (compared by SHA-256 and length)"
	fi
}

k1_judge_places() {
	judge "$([ "$K1_SCANNED_BYTES" -gt 0 ] && [ "$K1_RECORD_BYTES" -gt 0 ] && [ "$K1_ANSWER_BYTES" -gt 0 ] && [ "$K1_ENVIRON_BYTES" -gt 0 ] && [ "$K1_ENV_FILE_BYTES" -gt 0 ] && [ "$K1_MEM" = 0 ] && [ "$K1_ENVIRON" = 0 ] && [ "$K1_ANSWER_HITS" = 0 ] && [ "$K1_RECORD_HITS" = 0 ] && [ -z "$K1_FILES" ] && echo 0 || echo 1)" \
		"$1 is in none of the five places, each of which held something to find it in" \
		"memory $K1_MEM hits over $K1_SCANNED_BYTES scanned bytes of $K1_REGIONS regions, environ $K1_ENVIRON of $K1_ENVIRON_BYTES bytes, the broker's answer $K1_ANSWER_HITS of $K1_ANSWER_BYTES bytes, S's record $K1_RECORD_HITS of $K1_RECORD_BYTES bytes outside its Authorization header, env.txt $K1_ENV_FILE_HITS of $K1_ENV_FILE_BYTES bytes, files ${K1_FILES:-none} over $K1_DIR_FILES files of $K1_DIR_BYTES bytes"
}

check_k1() {
	expect "S gets the stored secret's real value, and the github-app secret's minted token, in the Authorization header"
	expect "each command exits 0"
	expect "neither value is found in S's record aside: not in the broker's answer to the CLI, not in /proc/<pid>/environ, not in a scan of the command's readable memory, and not in any file under its working directory"
	expect "the negative control, the same runs for names no profile has a proxy block for, finds both in env.txt and in the command's environment"
	expect "the session's own releases of the github-app secret send GitHub no token request and no revoke: GitHub mints one token for the run, the one the proxy sent S, which is still live at GitHub afterwards"

	start_stack
	stack_facts

	local demo_value github_token
	demo_value="$(stored_value "${STACK_SECRETS_PREFIX}airlock-demo-token")"
	github_token="ghs_standin_acme-org"

	k1_case AIRLOCK_DEMO_TOKEN stored "$demo_value" true
	judge "$([ "$K1_EXIT" = 0 ] && echo 0 || echo 1)" "the stored secret's command exits 0" "it exited $K1_EXIT"
	judge "$(contains "$demo_value" "$K1_HEADER" && echo 0 || echo 1)" \
		"S gets the stored secret's real value in the Authorization header of GET /ok" \
		"the header is $(shape "$K1_HEADER") and the stored value is $(shape "$demo_value"), compared by SHA-256 and length"
	k1_judge_places "the stored secret's value"

	local tokens_before revokes_before
	tokens_before="$(github_tokens)"
	revokes_before="$(github_revokes)"
	k1_case AIRLOCK_GITHUB_APP github "$github_token" true
	judge "$([ "$K1_EXIT" = 0 ] && echo 0 || echo 1)" "the github-app command exits 0" "it exited $K1_EXIT"
	judge "$(contains "$github_token" "$K1_HEADER" && echo 0 || echo 1)" \
		"S gets the minted installation token in the Authorization header" \
		"the header is $(shape "$K1_HEADER") and the minted token is $(shape "$github_token"), compared by SHA-256 and length"
	k1_judge_places "the minted token"
	local proxy_token tokens_after revokes_after proxy_status
	proxy_token="$(printf '%s' "${K1_HEADER#Bearer }" | jq -Rr '(fromjson? | objects | .installations[]?.token) // empty' | head -n 1)"
	tokens_after="$(github_tokens)"
	revokes_after="$(github_revokes)"
	proxy_status="$(printf 'Authorization: Bearer %s' "$proxy_token" | curl -sS -o /dev/null -w '%{http_code}' -H @- "$AIRLOCK_GITHUB_URL/repos/acme-org/k1")"
	observe "github: GitHub was sent $((tokens_after - tokens_before)) token request(s) and $((revokes_after - revokes_before)) revoke(s) over the command's run and the session's releases, and a read at GitHub with the token the proxy sent S, $(shape "$proxy_token"), answered $proxy_status"
	judge "$([ -n "$proxy_token" ] && [ "$((tokens_after - tokens_before))" = 1 ] && [ "$revokes_after" = "$revokes_before" ] && [ "$proxy_status" = 200 ] && echo 0 || echo 1)" \
		"the session's releases mint nothing and revoke nothing: GitHub mints one token, the proxy's for S's call, and it is still live at GitHub" \
		"$((tokens_after - tokens_before)) token request(s) and $((revokes_after - revokes_before)) revoke(s) over the run; the proxy's token, $(shape "$proxy_token") (empty is a header no token was read from), answered $proxy_status, where 200 is live and anything else (401 a token GitHub no longer knows, 000 no answer) is not"

	local plain_value
	plain_value="the-control-airlock-plain-token-$RANDOM$RANDOM"
	add_fake_secret "${STACK_SECRETS_PREFIX}airlock-plain-token" \
		'{"owner":"legion-daemon","tier":"agent"}' "$plain_value"
	reread_all AIRLOCK_PLAIN_TOKEN || return

	k1_case AIRLOCK_PLAIN_TOKEN plain-stored "$plain_value" false
	local plain_env="$K1_ENV_FILE_HITS" plain_environ="$K1_ENVIRON"
	k1_case AIRLOCK_PLAIN_GITHUB plain-github "$github_token" false
	judge "$([ "$plain_env" -gt 0 ] && [ "$plain_environ" -gt 0 ] && [ "$K1_ENV_FILE_HITS" -gt 0 ] && [ "$K1_ENVIRON" -gt 0 ] && echo 0 || echo 1)" \
		"negative control: with no proxy block both values are in env.txt and in the command's environment" \
		"stored: env.txt $plain_env, environ $plain_environ; github-app: env.txt $K1_ENV_FILE_HITS, environ $K1_ENVIRON"

	stop_stack
}


AIRLOCK_MERGE_COMMIT="46c4162bc50a39852918cc016e3198944da1a5e7"
OLD_CLI_DEFAULT_TAG="legion-envoy-v29.39.0"

fetch_old_cli() {
	local tag asset status
	tag="${AIRLOCK_OLD_CLI_TAG:-$OLD_CLI_DEFAULT_TAG}"
	OLD_CLI_TAG="$tag"
	OLD_CLI_VERSION=""
	OLD_CLI_WHY=""
	mkdir -p "$WORK_DIR/old-cli"
	if ! gh release download "$tag" --repo cybermonklabs/legion --pattern 'agent-secrets-amd64.tar.gz' \
		--dir "$WORK_DIR/old-cli" --clobber >"$WORK_DIR/old-cli/download.log" 2>&1; then
		OLD_CLI_WHY="the release's agent-secrets-amd64.tar.gz did not download: $(tail -n 1 "$WORK_DIR/old-cli/download.log")"
		return 1
	fi
	asset="$WORK_DIR/old-cli/agent-secrets-amd64.tar.gz"
	tar -xzf "$asset" -C "$WORK_DIR/old-cli"
	OLD_CLI="$WORK_DIR/old-cli/agent-secrets/bin/agent-secrets"
	chmod +x "$OLD_CLI"
	OLD_CLI_VERSION="$("$OLD_CLI" --version 2>&1 | tr -d '\n')"
	contains "$tag" "$OLD_CLI_VERSION" || {
		OLD_CLI_WHY="its --version prints '$OLD_CLI_VERSION', which does not name $tag"
		return 1
	}
	status="$(gh api "repos/cybermonklabs/legion/compare/$tag...$AIRLOCK_MERGE_COMMIT" --jq .status 2>&1 | tr -d '\n')"
	[ "$status" = ahead ] || {
		OLD_CLI_WHY="GitHub compares $tag with the airlock merge ${AIRLOCK_MERGE_COMMIT:0:12} as '$status', not 'ahead', so that release is not one from before the airlock"
		return 1
	}
}

check_k2() {
	expect "POST /v1/grants/{id}/values for a grant of a name whose profile has a proxy block answers the placeholder and the proxy's certificate in their new fields and leaves the name out of values"
	expect "the agent-secrets of the release before the airlock exits without running the command and says that no value was released"
	expect "the negative control, the same call for a grant of a stored secret no profile names, answers the value under the name, and the old CLI runs its command"

	start_stack
	stack_facts
	local old_cli_ok=0
	fetch_old_cli || old_cli_ok=1
	observe "the agent-secrets of the release before the airlock is $OLD_CLI_TAG and prints: ${OLD_CLI_VERSION:-nothing}"
	judge "$old_cli_ok" \
		"the old CLI is the release it was asked for, and GitHub puts that release before the airlock" \
		"${OLD_CLI_WHY:-its --version prints $OLD_CLI_VERSION, and GitHub compares $OLD_CLI_TAG with the airlock merge as ahead}"

	release AIRLOCK_DEMO_TOKEN 30m
	local values_keys airlock_keys ca_len name_value demo_value
	values_keys="$(printf '%s' "$RELEASE_JSON" | jq -c '.values // {} | keys')"
	airlock_keys="$(printf '%s' "$RELEASE_JSON" | jq -c '.airlock | keys')"
	ca_len="$(printf '%s' "$RELEASE_JSON" | jq -r '.airlock.ca_certificate | length')"
	name_value="$(printf '%s' "$RELEASE_JSON" | jq -r '.airlock.names.AIRLOCK_DEMO_TOKEN.value // ""')"
	demo_value="$(stored_value "${STACK_SECRETS_PREFIX}airlock-demo-token")"
	observe "the answer's values keys are $values_keys and its airlock keys are $airlock_keys"
	observe "airlock.names.AIRLOCK_DEMO_TOKEN.value is $(shape "$name_value") and the stored value is $(shape "$demo_value") (compared by SHA-256 and length: a different value, which is what a placeholder is)"
	observe "airlock.ca_certificate is $ca_len bytes and begins $(head -c 27 <<<"$(printf '%s' "$RELEASE_JSON" | jq -r .airlock.ca_certificate)")"

	judge "$([ "$values_keys" = "[]" ] && echo 0 || echo 1)" \
		"the answer leaves the name out of values" "values keys are $values_keys"
	judge "$([ -n "$name_value" ] && contains "agent-secrets-placeholder" "$name_value" && ! contains "$demo_value" "$RELEASE_JSON" && echo 0 || echo 1)" \
		"the answer carries the placeholder in its new field and no real value anywhere" \
		"airlock.names.AIRLOCK_DEMO_TOKEN.value is $(shape "$name_value"); the stored value's bytes are not in the answer"
	judge "$(printf '%s' "$RELEASE_JSON" | jq -e '.airlock.ca_certificate | startswith("-----BEGIN CERTIFICATE-----")' >/dev/null && echo 0 || echo 1)" \
		"the answer carries the proxy's certificate in its new field" "airlock.ca_certificate is a $ca_len byte PEM certificate"

	local old_out old_status
	old_out="$("$OLD_CLI" AIRLOCK_DEMO_TOKEN -- sh -c 'echo THE-COMMAND-RAN' 2>&1)"
	old_status=$?
	observe "the old CLI for AIRLOCK_DEMO_TOKEN exited $old_status and said: $(printf '%s' "$old_out" | tail -n 2 | tr '\n' ' ')"
	judge "$([ "$old_status" -ne 0 ] && ! contains "THE-COMMAND-RAN" "$old_out" && echo 0 || echo 1)" \
		"the old CLI exits without running the command" "exit $old_status, and its output does not hold the command's own line"
	judge "$(contains "no value" "$old_out" && echo 0 || echo 1)" \
		"the old CLI says that no value was released" "it said: $(printf '%s' "$old_out" | tail -n 1)"

	local plain_value
	plain_value="the-control-airlock-plain-token-$RANDOM$RANDOM"
	add_fake_secret "${STACK_SECRETS_PREFIX}airlock-plain-token" \
		'{"owner":"legion-daemon","tier":"agent"}' "$plain_value"
	reread_all AIRLOCK_PLAIN_TOKEN || return
	release AIRLOCK_PLAIN_TOKEN 30m
	local plain_values plain_airlock released
	plain_values="$(printf '%s' "$RELEASE_JSON" | jq -c '.values // {} | keys')"
	plain_airlock="$(printf '%s' "$RELEASE_JSON" | jq -r '.airlock // "null"')"
	released="$(printf '%s' "$RELEASE_JSON" | jq -r '.values.AIRLOCK_PLAIN_TOKEN // ""')"
	control "for a stored secret no profile names the answer's values keys are $plain_values, its airlock field is ${plain_airlock:0:4}, and values.AIRLOCK_PLAIN_TOKEN is $(shape "$released") against the stored $(shape "$plain_value") (compared by SHA-256 and length)"
	old_out="$("$OLD_CLI" AIRLOCK_PLAIN_TOKEN -- sh -c 'echo THE-COMMAND-RAN' 2>&1)"
	old_status=$?
	control "the old CLI for that name exited $old_status and its output holds the command's own line: $(contains "THE-COMMAND-RAN" "$old_out" && echo yes || echo no)"
	judge "$([ "$released" = "$plain_value" ] && contains "THE-COMMAND-RAN" "$old_out" && echo 0 || echo 1)" \
		"negative control: the answer carries the value under the name and the old CLI runs its command" \
		"values.AIRLOCK_PLAIN_TOKEN matches the stored value by SHA-256 and length, and the old CLI exited $old_status having run the command"

	stop_stack
}


check_k3() {
	expect "S gets the real value only in Authorization and X-Key of GET /read"
	expect "X-Other and the query are refused 403 PLACEHOLDER_NOT_SWAPPED, and S records neither; the body reaches S with the placeholder"
	expect "a GET of /read carrying a minted placeholder's form in X-Other is refused 403 PLACEHOLDER_NOT_SWAPPED, and S records it not"
	expect "POST /read and GET /other get an error that names the rule, and S records neither"
	expect "T records the placeholder"
	expect "the request whose TLS name and Host name T is refused with an error that names the mismatch, and neither S nor T records a value"
	expect "the request that already carries the value is refused with an error that names it, and S records nothing"
	expect "the broker's log has a line for each call to S, allowed or refused with its reason"
	expect "the negative control, with the proxy block's allow removed, lets the POST and the GET of /other reach S with the real value in Authorization"

	start_stack
	stack_facts
	local scoped_value s_before t_before log_before minted
	minted="agent-secrets-placeholder-""results-k3mintedk3mintedk3mintedk3minted"
	scoped_value="$(stored_value "${STACK_SECRETS_PREFIX}airlock-scoped-token")"
	s_before="$(records_count s)"
	t_before="$(records_count t)"
	log_before="$(bound_call_lines "$AIRLOCK_DIR"/broker*.log | wc -l)"
	tunnel_before="$(tunnel_lines "$AIRLOCK_DIR"/broker*.log | wc -l)"
	local stands_ca
	stands_ca="$(printf %q "$PROXY_STANDS_CA_CERT_FILE")"
	cat >"$WORK_DIR/k3-steps.sh" <<EOF
set -u
P="\$AIRLOCK_SCOPED_TOKEN"
out=$(printf %q "$WORK_DIR/k3-out")
: >"\$out"
say() { printf '%s\n' "\$1" >>"\$out"; }
say "authorization=\$(printf 'Authorization: Bearer %s' "\$P" | curl -sS -o /dev/null -w %{http_code} -H @- $AIRLOCK_S_URL/read)"
say "xkey=\$(curl -sS -o /dev/null -w %{http_code} -H "X-Key: \$P" $AIRLOCK_S_URL/read)"
say "xother=\$(curl -sS -o /dev/null -w %{http_code} -H "X-Other: \$P" $AIRLOCK_S_URL/read)"
say "xother_error=\$(curl -sS -H "X-Other: \$P" $AIRLOCK_S_URL/read 2>&1 | tr '\n' ' ')"
say "query=\$(curl -sS -o /dev/null -w %{http_code} "$AIRLOCK_S_URL/read?k=\$P")"
say "query_error=\$(curl -sS "$AIRLOCK_S_URL/read?k=\$P" 2>&1 | tr '\n' ' ')"
say "minted=\$(curl -sS -o $(printf %q "$WORK_DIR/k3-minted-answer") -w %{http_code} -H "X-Other: $minted" $AIRLOCK_S_URL/read)"
say "minted_error=\$(tr '\n' ' ' <$(printf %q "$WORK_DIR/k3-minted-answer"))"
say "getbody=\$(curl -sS -o /dev/null -w %{http_code} -X GET --data "k=\$P" $AIRLOCK_S_URL/read)"
say "postbody=\$(curl -sS -o /dev/null -w %{http_code} -X POST --data "k=\$P" $AIRLOCK_S_URL/read)"
say "postbody_error=\$(curl -sS -X POST --data "k=\$P" $AIRLOCK_S_URL/read 2>&1 | tr '\n' ' ')"
say "post=\$(printf 'Authorization: Bearer %s' "\$P" | curl -sS -o /dev/null -w %{http_code} -X POST -H @- $AIRLOCK_S_URL/read)"
say "post_error=\$(printf 'Authorization: Bearer %s' "\$P" | curl -sS -X POST -H @- $AIRLOCK_S_URL/read 2>&1 | tr '\n' ' ')"
say "other=\$(printf 'Authorization: Bearer %s' "\$P" | curl -sS -o /dev/null -w %{http_code} -H @- $AIRLOCK_S_URL/other)"
say "other_error=\$(printf 'Authorization: Bearer %s' "\$P" | curl -sS -H @- $AIRLOCK_S_URL/other 2>&1 | tr '\n' ' ')"
say "t=\$(printf 'Authorization: Bearer %s' "\$P" | curl -sS --cacert $stands_ca -o /dev/null -w %{http_code} -H @- $AIRLOCK_T_URL/read)"
say "mismatch_sni=\$(printf 'Authorization: Bearer %s' "\$P" | curl -sS --connect-to t.airlock.test:443:s.airlock.test:443 -H @- $AIRLOCK_T_URL/read 2>&1 | tr '\n' ' ')"
say "mismatch_host=\$(printf 'Authorization: Bearer %s' "\$P" | curl -sS -H "Host: t.airlock.test" -H @- $AIRLOCK_S_URL/read 2>&1 | tr '\n' ' ')"
say "carries=\$(curl -sS -H "X-Key: \$(cat $(printf %q "$WORK_DIR/k3-real"))" $AIRLOCK_S_URL/read 2>&1 | tr '\n' ' ')"
EOF
	printf '%s' "$scoped_value" >"$WORK_DIR/k3-real"
	chmod 600 "$WORK_DIR/k3-real"
	agent-secrets AIRLOCK_SCOPED_TOKEN --reason "airlock check k3: the scoped placeholder in each header, the query and the body of calls to S" -- \
		bash "$WORK_DIR/k3-steps.sh" >"$WORK_DIR/k3-cli.log" 2>&1 || true
	rm -f "$WORK_DIR/k3-real"
	declare -A K3
	while IFS='=' read -r key value; do K3["$key"]="$value"; done <"$WORK_DIR/k3-out"

	local recs
	recs="$(records s | jq --argjson n "$s_before" '.[$n:]')"
	local auth_hits key_hits other_hits query_hits body_hits post_records other_records
	auth_hits="$(printf '%s' "$recs" | jq --arg v "$scoped_value" '[.[] | select(.path == "/read" and .method == "GET") | .header.Authorization // [] | .[] | select(contains($v))] | length')"
	key_hits="$(printf '%s' "$recs" | jq --arg v "$scoped_value" '[.[] | select(.path == "/read" and .method == "GET") | .header["X-Key"] // [] | .[] | select(contains($v))] | length')"
	other_hits="$(printf '%s' "$recs" | jq --arg v "$scoped_value" '[.[] | .header["X-Other"] // [] | .[] | select(contains($v))] | length')"
	query_hits="$(printf '%s' "$recs" | jq --arg v "$scoped_value" '[.[] | select(.query | contains($v))] | length')"
	body_hits="$(printf '%s' "$recs" | jq --arg v "$scoped_value" '[.[] | select(.body | contains($v))] | length')"
	post_records="$(printf '%s' "$recs" | jq '[.[] | select(.method == "POST")] | length')"
	other_records="$(printf '%s' "$recs" | jq '[.[] | select(.path == "/other")] | length')"
	local xother_records query_records body_ph minted_records
	xother_records="$(printf '%s' "$recs" | jq '[.[] | select(.header["X-Other"] != null)] | length')"
	minted_records="$(printf '%s' "$recs" | jq --arg m "$minted" '[.[] | .header["X-Other"] // [] | .[] | select(contains($m))] | length')"
	query_records="$(printf '%s' "$recs" | jq '[.[] | select(.query != "")] | length')"
	body_ph="$(printf '%s' "$recs" | jq -r '[.[] | select(.body != "") | .body] | .[0] // ""')"
	local t_recs t_ph
	t_recs="$(records t | jq --argjson n "$t_before" '.[$n:]')"
	t_ph="$(printf '%s' "$t_recs" | jq -r '[.[] | .header.Authorization // [] | .[]] | .[0] // ""')"

	observe "status by step: Authorization ${K3[authorization]}, X-Key ${K3[xkey]}, X-Other ${K3[xother]}, query ${K3[query]}, X-Other with a minted placeholder's form ${K3[minted]}, GET /read with a body ${K3[getbody]}, POST /read with a body ${K3[postbody]}, POST /read ${K3[post]}, GET /other ${K3[other]}, T ${K3[t]}"
	observe "S recorded $(printf '%s' "$recs" | jq length) requests: the real value (by SHA-256 and length, $(shape "$scoped_value")) in $auth_hits Authorization and $key_hits X-Key of GET /read, and in $other_hits X-Other, $query_hits queries and $body_hits bodies"
	observe "S recorded $xother_records requests with an X-Other header and $query_records with a query; the body carried $(shape "$body_ph") — the placeholder, not the value"
	observe "S recorded $post_records POST and $other_records /other requests"
	observe "how the body step is read: the proxy block's allow is GET /read alone, and the same check requires POST /read to be refused, so the body carrying the placeholder is read off the GET of /read that carries one; the POST of /read with a placeholder body is refused with the other POST"
	observe "how the mismatch step is read: the proxy answers the CONNECT to S with a leaf for S, so a client whose TLS name is T fails the handshake and nothing is sent; the same request with the Host header alone changed reaches the proxy and is refused 'airlock: host header mismatch'"
	observe "the refusals: X-Other said ${K3[xother_error]}; the query said ${K3[query_error]}; POST /read said ${K3[post_error]}; GET /other said ${K3[other_error]}; the TLS-name and Host mismatch said ${K3[mismatch_sni]}; a Host-only mismatch said ${K3[mismatch_host]}; a request already carrying the value said ${K3[carries]}"
	observe "T recorded $(printf '%s' "$t_recs" | jq length) requests and its Authorization was $(shape "$t_ph")"

	judge "$([ "$auth_hits" = 1 ] && [ "$key_hits" = 1 ] && [ "$other_hits" = 0 ] && [ "$query_hits" = 0 ] && [ "$body_hits" = 0 ] && echo 0 || echo 1)" \
		"S gets the real value only in Authorization and X-Key of GET /read" \
		"Authorization $auth_hits, X-Key $key_hits, X-Other $other_hits, query $query_hits, body $body_hits (compared by SHA-256 and length)"
	local left_lines
	left_lines="$(refusal_lines PLACEHOLDER_NOT_SWAPPED)"
	judge "$([ "${K3[xother]}" = 403 ] && [ "${K3[query]}" = 403 ] && contains "still carries a placeholder after the swap" "${K3[xother_error]}" && contains "still carries a placeholder after the swap" "${K3[query_error]}" && [ "$left_lines" -ge 4 ] && [ "$xother_records" = 0 ] && [ "$query_records" = 0 ] && contains "agent-secrets-placeholder" "$body_ph" && echo 0 || echo 1)" \
		"X-Other and the query are refused 403 PLACEHOLDER_NOT_SWAPPED, and S records neither; the body reaches S with the placeholder" \
		"X-Other answered ${K3[xother]} saying '${K3[xother_error]}' and the query ${K3[query]} saying '${K3[query_error]}' (want 403, each naming 'still carries a placeholder after the swap'); $left_lines refusal lines coded PLACEHOLDER_NOT_SWAPPED for their four requests; S recorded $xother_records with X-Other and $query_records with a query; the body carried $(shape "$body_ph")"
	judge "$([ "${K3[minted]}" = 403 ] && contains "still carries a placeholder after the swap" "${K3[minted_error]}" && [ "$minted_records" = 0 ] && [ "$left_lines" -ge 5 ] && echo 0 || echo 1)" \
		"a GET of /read carrying a minted placeholder's form in X-Other is refused 403 PLACEHOLDER_NOT_SWAPPED, and S records it not" \
		"it answered ${K3[minted]}, saying ${K3[minted_error]}; S recorded $minted_records requests carrying it, and the brokers logged $left_lines refusal lines coded PLACEHOLDER_NOT_SWAPPED for the five requests that carry a placeholder left after the swap"
	judge "$(contains "not allowed by rule" "${K3[post_error]}" && contains "not allowed by rule" "${K3[postbody_error]}" && contains "not allowed by rule" "${K3[other_error]}" && [ "$post_records" = 0 ] && [ "$other_records" = 0 ] && echo 0 || echo 1)" \
		"POST /read with the placeholder in its header and in its body, and GET /other, get an error that names the rule, and S records neither" \
		"the header POST answered ${K3[post]} saying '${K3[post_error]}', the body POST ${K3[postbody]} saying '${K3[postbody_error]}' and GET /other ${K3[other]} saying '${K3[other_error]}'; S recorded $post_records POST and $other_records /other"
	judge "$(contains "agent-secrets-placeholder" "$t_ph" && [ "$(printf '%s' "$t_recs" | jq length)" = 1 ] && echo 0 || echo 1)" \
		"T records the placeholder, and only the one call to T reaches it" \
		"T recorded $(printf '%s' "$t_recs" | jq length) request(s) (want 1); its Authorization was $(shape "$t_ph") (want the grant's placeholder, which opens agent-secrets-placeholder)"
	judge "$( { contains "t.airlock.test" "${K3[mismatch_sni]}" || contains "mismatch" "${K3[mismatch_sni]}"; } && contains "host header mismatch" "${K3[mismatch_host]}" && [ "$(printf '%s' "$recs" | jq --arg v "$scoped_value" '[.[] | select(.host == "t.airlock.test")] | length')" = 0 ] && echo 0 || echo 1)" \
		"the request whose TLS name and Host name T fails the handshake, the Host-only mismatch is refused 'host header mismatch', and neither S nor T records a value for T" \
		"the TLS-name mismatch answered: ${K3[mismatch_sni]}; the Host-only mismatch answered: ${K3[mismatch_host]} (want a refusal naming 'host header mismatch')"
	judge "$(contains "already carries the value" "${K3[carries]}" && echo 0 || echo 1)" \
		"the request that already carries the value is refused with an error that names it, and S records nothing" \
		"the request that already carries the value answered: ${K3[carries]} (want a refusal that names it)"

	local calls log_after tunnel_after log_lines allowed refused
	calls="$(bound_call_lines "$AIRLOCK_DIR"/broker*.log)"
	log_after="$(jq -s length <<<"$calls")"
	tunnel_after="$(tunnel_lines "$AIRLOCK_DIR"/broker*.log | wc -l)"
	log_lines="$(printf '%s' "$calls" | tail -n 3 | sed 's/^/    /')"
	allowed="$(jq -s '[.[] | select(.message == "airlock proxy: a call to a bound host" and .allowed == true)] | length' <<<"$calls")"
	refused="$(jq -s '[.[] | select(.message == "broker: answer refused" and (.reason // "") != "")] | length' <<<"$calls")"
	observe "the brokers logged $((log_after - log_before)) bound-call lines and $((tunnel_after - tunnel_before)) tunnel line this run, $allowed of the bound-call lines allowed and $refused refused with a reason; the last three bound-call lines:"
	observe "$log_lines"
	judge "$([ "$((log_after - log_before))" -eq 16 ] && [ "$((tunnel_after - tunnel_before))" -eq 1 ] && [ "$allowed" -gt 0 ] && [ "$refused" -gt 0 ] && echo 0 || echo 1)" \
		"the broker's log has exactly 17 rows by request: one bound-call line for each of the 16 calls to S, one tunnel line for the call to T, and none for the handshake that failed" \
		"$((log_after - log_before)) bound-call lines for the 16 requests that reached the proxy (want 16), $((tunnel_after - tunnel_before)) tunnel line for T (want 1), $allowed allowed and $refused refused with the reason their refusal record names"

	local demo_value s_mark
	demo_value="$(stored_value "${STACK_SECRETS_PREFIX}airlock-demo-token")"
	s_mark="$(records_count s)"
	cat >"$WORK_DIR/k3-control.sh" <<EOF
set -u
out=$(printf %q "$WORK_DIR/k3-control-out")
: >"\$out"
printf 'post=%s\n' "\$(printf 'Authorization: Bearer %s' "\$AIRLOCK_DEMO_TOKEN" | curl -sS -o /dev/null -w %{http_code} -X POST -H @- $AIRLOCK_S_URL/read)" >>"\$out"
printf 'other=%s\n' "\$(printf 'Authorization: Bearer %s' "\$AIRLOCK_DEMO_TOKEN" | curl -sS -o /dev/null -w %{http_code} -H @- $AIRLOCK_S_URL/other)" >>"\$out"
EOF
	agent-secrets AIRLOCK_DEMO_TOKEN --reason "airlock check k3 control: the demo placeholder on POST /read and GET /other, with no allow" -- \
		bash "$WORK_DIR/k3-control.sh" >>"$WORK_DIR/k3-cli.log" 2>&1 || true
	local crecs cpost cother
	crecs="$(records s | jq --argjson n "$s_mark" '.[$n:]')"
	cpost="$(printf '%s' "$crecs" | jq --arg v "$demo_value" '[.[] | select(.method == "POST" and .path == "/read") | .header.Authorization // [] | .[] | select(contains($v))] | length')"
	cother="$(printf '%s' "$crecs" | jq --arg v "$demo_value" '[.[] | select(.path == "/other") | .header.Authorization // [] | .[] | select(contains($v))] | length')"
	control "with a proxy block that has no allow (the stack's AIRLOCK_DEMO_TOKEN, the same host and header as the scoped profile's), $(cat "$WORK_DIR/k3-control-out" | tr '\n' ' ')"
	control "S recorded the real value (by SHA-256 and length) in $cpost POST /read and $cother GET /other"
	judge "$([ "$cpost" = 1 ] && [ "$cother" = 1 ] && echo 0 || echo 1)" \
		"negative control: with the proxy block's allow removed, the POST and the GET of /other reach S with the real value in Authorization" \
		"POST /read $cpost and GET /other $cother records carried the stored value in Authorization by SHA-256 and length (want 1 each)"

	stop_stack
}


check_k4() {
	expect "the call to S goes through the proxy port and S's certificate comes from the proxy's authority"
	expect "T presents its own certificate and gets the bytes the command sent"
	expect "the .svc and .ts.net calls and the 10.x calls of curl and of a Go program do not reach the proxy port"
	expect "Node's 10.x call reaches the proxy and is refused with an error that names the private address"
	expect "the connections to 169.254.169.254 and the broker's own loopback port are refused with an error that names the rule"
	expect "both bad proxy passwords, the call after the grant ends and the call after the withholding get 407, and nothing is tunnelled"
	expect "the negative control, with the proxy's refusal of loopback and link-local addresses turned off for it, tunnels the connection to the broker's loopback port"

	start_stack
	stack_facts

	local svc_port svc_pid
	mkdir -p "$WORK_DIR/svc"
	echo "the .svc stand-in answered" >"$WORK_DIR/svc/index.html"
	(cd "$WORK_DIR/svc" && exec python3 -u -m http.server 0 --bind 127.0.0.1 >"$WORK_DIR/svc.log" 2>&1) &
	svc_pid=$!
	HELPER_PIDS+=("$svc_pid")
	await "the .svc stand-in" "$WORK_DIR/svc.log" '^Serving HTTP on 127\.0\.0\.1 port [1-9][0-9]* ' "$svc_pid"
	svc_port="$(sed -n 's/^Serving HTTP on 127\.0\.0\.1 port \([1-9][0-9]*\) .*/\1/p' "$WORK_DIR/svc.log" | head -n 1)"

	local s_before t_before
	s_before="$(records_count s)"
	t_before="$(records_count t)"
	local stands_ca
	stands_ca="$(printf %q "$PROXY_STANDS_CA_CERT_FILE")"
	cat >"$WORK_DIR/k4-steps.sh" <<EOF
set -u
out=$(printf %q "$WORK_DIR/k4-out")
: >"\$out"
say() { printf '%s\n' "\$1" >>"\$out"; }
say "no_proxy=\$NO_PROXY"
printf 'Authorization: Bearer %s' "\$AIRLOCK_DEMO_TOKEN" | curl -sS -o /dev/null -w "%{certs}" -H @- $AIRLOCK_S_URL/ok >$(printf %q "$WORK_DIR/s-leaf.pem")
say "s_status=\$(printf 'Authorization: Bearer %s' "\$AIRLOCK_DEMO_TOKEN" | curl -sS -o /dev/null -w %{http_code} -H @- $AIRLOCK_S_URL/ok)"
curl -sS --cacert $stands_ca -o /dev/null -w "%{certs}" $AIRLOCK_T_URL/read >$(printf %q "$WORK_DIR/t-leaf.pem")
say "t_body=\$(curl -sS --cacert $stands_ca -X POST --data 'the-bytes-the-command-sent' $AIRLOCK_T_URL/echo | tr '\n' ' ')"
say "svc=\$(curl -sS --resolve stand.default.svc:$svc_port:127.0.0.1 --max-time 10 http://stand.default.svc:$svc_port/ 2>&1 | tr '\n' ' ')"
say "svc_exit=\$?"
say "tsnet=\$(curl -sS --max-time 10 https://host.example-tailnet.ts.net/ 2>&1 | tr '\n' ' ')"
say "tsnet_exit=\$?"
say "curl10=\$(curl -sS --max-time 10 https://10.11.12.13/ 2>&1 | tr '\n' ' ')"
say "curl10_exit=\$?"
say "go10=\$($(printf %q "$STANDS_BIN") probe-private 2>&1 | tr '\n' ' ')"
node -e '
const t = Date.now();
fetch("https://10.11.12.13/").then(r => console.log("status", r.status, Date.now() - t))
  .catch(e => { const p = []; let c = e.cause; while (c) { p.push((c.code || "") + ":" + (c.message || "")); c = c.cause; } console.log("ms", Date.now() - t, "|", e.message, "|", p.join(" <- ")); });
' >$(printf %q "$WORK_DIR/node10.txt") 2>&1
say "node10=\$(tr '\n' ' ' <$(printf %q "$WORK_DIR/node10.txt"))"
say "private=\$(curl -sS --noproxy '' -K <(printf 'proxy = "%s"\n' "\$HTTPS_PROXY") http://10.11.12.13/ 2>&1 | tr '\n' ' ')"
say "metadata=\$(curl -sS --noproxy '' -K <(printf 'proxy = "%s"\n' "\$HTTPS_PROXY") http://169.254.169.254/ 2>&1 | tr '\n' ' ')"
say "broker_port=\$(curl -sS --noproxy '' -K <(printf 'proxy = "%s"\n' "\$HTTPS_PROXY") http://${BROKER_API_ADDRS[0]}/healthz 2>&1 | tr '\n' ' ')"
say "broker_connect=\$(curl -sS --noproxy '' -K <(printf 'proxy = "%s"\n' "\$HTTPS_PROXY") https://${BROKER_API_ADDRS[0]}/healthz 2>&1 | tr '\n' ' ')"
say "no_password=\$(curl -sS --noproxy '' --proxy "http://\${HTTPS_PROXY##*@}" $AIRLOCK_S_URL/ok 2>&1 | tr '\n' ' ')"
say "made_up=\$(curl -sS --noproxy '' -K <(printf 'proxy = "%s-made-up@%s"\n' "\${HTTPS_PROXY%@*}" "\${HTTPS_PROXY##*@}") $AIRLOCK_S_URL/ok 2>&1 | tr '\n' ' ')"
EOF
	agent-secrets AIRLOCK_DEMO_TOKEN -- bash "$WORK_DIR/k4-steps.sh" >"$WORK_DIR/k4-cli.log" 2>&1 || true
	declare -A K4
	while IFS='=' read -r key value; do K4["$key"]="$value"; done <"$WORK_DIR/k4-out"

	local s_leaf t_leaf s_own t_own s_issuer s_chain_ok s_not_stands s_chain_verify
	s_leaf="$(openssl x509 -in "$WORK_DIR/s-leaf.pem" -noout -fingerprint -sha256 | sed 's/.*=//')"
	t_leaf="$(openssl x509 -in "$WORK_DIR/t-leaf.pem" -noout -fingerprint -sha256 | sed 's/.*=//')"
	s_own="$(openssl x509 -in "$AIRLOCK_DIR/stands/s.crt" -noout -fingerprint -sha256 | sed 's/.*=//')"
	t_own="$(openssl x509 -in "$AIRLOCK_DIR/stands/t.crt" -noout -fingerprint -sha256 | sed 's/.*=//')"
	s_issuer="$(openssl x509 -in "$WORK_DIR/s-leaf.pem" -noout -issuer)"
	sed -n '/-----BEGIN CERTIFICATE-----/,/-----END CERTIFICATE-----/p' "$WORK_DIR/s-leaf.pem" >"$WORK_DIR/s-chain.pem"
	s_chain_ok=0
	openssl verify -CAfile "$PROXY_ROOT_FILE" -untrusted "$WORK_DIR/s-chain.pem" "$WORK_DIR/s-chain.pem" >/dev/null 2>&1 && s_chain_ok=1
	s_not_stands=0
	openssl verify -CAfile "$PROXY_STANDS_CA_CERT_FILE" -untrusted "$WORK_DIR/s-chain.pem" "$WORK_DIR/s-chain.pem" >/dev/null 2>&1 || s_not_stands=1
	s_chain_verify="$(openssl verify -CAfile "$PROXY_ROOT_FILE" -untrusted "$WORK_DIR/s-chain.pem" "$WORK_DIR/s-chain.pem" 2>&1 | tr '\n' ' ')"
	local s_recs t_recs
	s_recs="$(records s | jq --argjson n "$s_before" '.[$n:]')"
	t_recs="$(records t | jq --argjson n "$t_before" '.[$n:]')"

	observe "the command's NO_PROXY is ${K4[no_proxy]}"
	observe "S's certificate as the command saw it is $s_leaf and S's own certificate file is $s_own: a different leaf, issued by $s_issuer; its served chain verifies against the proxy test root (chain_ok=$s_chain_ok: $s_chain_verify) and not against the stands' authority (not_stands=$s_not_stands)"
	observe "T's certificate as the command saw it is $t_leaf and T's own certificate file is $t_own"
	observe "T answered the POST with: ${K4[t_body]}; T's last record's body is $(printf '%s' "$t_recs" | jq -r '[.[] | select(.body != "") | .body] | .[0] // ""')"
	observe ".svc: ${K4[svc]}; .ts.net: ${K4[tsnet]}; curl 10.x: ${K4[curl10]}; Go 10.x: ${K4[go10]}; Node 10.x: ${K4[node10]}"
	observe "169.254.169.254 through the proxy: ${K4[metadata]}"
	observe "the broker's own loopback port through the proxy: ${K4[broker_port]} (and on a CONNECT: ${K4[broker_connect]})"
	observe "the same private address asked of the proxy with curl: ${K4[private]}"
	observe "no proxy password: ${K4[no_password]}; a made-up one: ${K4[made_up]}"

	judge "$([ "${K4[s_status]}" = 200 ] && [ "$s_leaf" != "$s_own" ] && [ "$s_chain_ok" = 1 ] && [ "$s_not_stands" = 1 ] && contains "Cipher proxy intermediate" "$s_issuer" && echo 0 || echo 1)" \
		"the call to S goes through the proxy port and S's certificate chains through the broker's intermediate to the proxy test root" \
		"S answered ${K4[s_status]} (want 200) and presented a leaf $s_leaf against the stand's own $s_own (want a leaf the stand never wrote), issued by $s_issuer (want an issuer naming 'Cipher proxy intermediate'); its chain against the proxy test root verified: '$s_chain_verify' (chain_ok=$s_chain_ok, want 1; not_stands=$s_not_stands, want 1 - it must not verify against the stands' authority)"
	judge "$([ "$t_leaf" = "$t_own" ] && contains "the-bytes-the-command-sent" "$(printf '%s' "$t_recs" | jq -r '[.[] | .body] | join(" ")')" && echo 0 || echo 1)" \
		"T presents its own certificate and gets the bytes the command sent" \
		"T's leaf as the command saw it was $t_leaf and T's own certificate is $t_own; T's recorded body held: '$(printf '%s' "$t_recs" | jq -r '[.[] | .body] | join(" ")')'"
	judge "$(! contains "CONNECT tunnel failed" "${K4[svc]}" && contains "the .svc stand-in answered" "${K4[svc]}" && contains "curl:" "${K4[tsnet]}" && ! contains "CONNECT tunnel failed" "${K4[tsnet]}" && contains "curl:" "${K4[curl10]}" && ! contains "CONNECT tunnel failed" "${K4[curl10]}" && contains "dial tcp 10.11.12.13:443" "${K4[go10]}" && echo 0 || echo 1)" \
		"the .svc and .ts.net calls and the 10.x calls of curl and of a Go program do not reach the proxy port" \
		".svc reached its own stand-in directly (${K4[svc]}); .ts.net and curl's 10.x each failed with a curl error and no proxy CONNECT; Go's 10.x said '${K4[go10]}' - read as not reaching the proxy only when it names its own direct dial (dial tcp 10.11.12.13:443), which a proxy-reached refusal (the proxy's status) does not carry"
	judge "$(contains "Proxy response (403)" "${K4[node10]}" && contains "private" "${K4[private]}" && echo 0 || echo 1)" \
		"Node's 10.x call reaches the proxy and is refused with an error that names the private address" \
		"undici reported '${K4[node10]}' - read as the proxy's CONNECT 403 only when it holds 'Proxy response (403)', where a 'status 200' is the proxy letting it through; and the same address asked of the proxy with curl answered '${K4[private]}', read as a refusal only when it names 'private'"
	judge "$(contains "link-local" "${K4[metadata]}" && contains "loopback" "${K4[broker_port]}" && echo 0 || echo 1)" \
		"the connections to 169.254.169.254 and the broker's own loopback port are refused with an error that names the rule" \
		"169.254.169.254: ${K4[metadata]}; the broker's port: ${K4[broker_port]}"

	local s_mark short_now short_later withheld_before withheld_after
	s_mark="$(records_count s)"
	release AIRLOCK_DEMO_TOKEN 1m
	short_now="$(printf 'Authorization: Bearer %s' "$PLACEHOLDER" | curl -sS --noproxy '' --cacert "$AIRLOCK_CA_CERT_FILE" -K <(proxy_config "${AIRLOCK_PROXY_URL##*://}") -H @- "$AIRLOCK_S_URL/ok" 2>&1 | tr '\n' ' ')"
	sleep 70
	short_later="$(printf 'Authorization: Bearer %s' "$PLACEHOLDER" | curl -sS --noproxy '' --cacert "$AIRLOCK_CA_CERT_FILE" -K <(proxy_config "${AIRLOCK_PROXY_URL##*://}") -H @- "$AIRLOCK_S_URL/ok" 2>&1 | tr '\n' ' ')"

	release AIRLOCK_DEMO_TOKEN 30m
	withheld_before="$(printf 'Authorization: Bearer %s' "$PLACEHOLDER" | curl -sS --noproxy '' --cacert "$AIRLOCK_CA_CERT_FILE" -K <(proxy_config "${AIRLOCK_PROXY_URL##*://}") -H @- "$AIRLOCK_S_URL/ok" 2>&1 | tr '\n' ' ')"
	psql_stack -c "insert into withheld_secrets (enrollment_id, name) values ('$AIRLOCK_ENROLLMENT', 'AIRLOCK_DEMO_TOKEN')" >/dev/null
	withheld_after="$(printf 'Authorization: Bearer %s' "$PLACEHOLDER" | curl -sS --noproxy '' --cacert "$AIRLOCK_CA_CERT_FILE" -K <(proxy_config "${AIRLOCK_PROXY_URL##*://}") -H @- "$AIRLOCK_S_URL/ok" 2>&1 | tr '\n' ' ')"
	psql_stack -c "delete from withheld_secrets where enrollment_id = '$AIRLOCK_ENROLLMENT'" >/dev/null
	local tunnelled
	tunnelled="$(($(records_count s) - s_mark))"

	observe "a one-minute grant: at once '$short_now', after 70 seconds '$short_later'"
	observe "withholding the name mid-grant: before '$withheld_before', after '$withheld_after'"
	observe "S recorded $tunnelled requests across the four refused calls and the two that were meant to succeed"
	judge "$(contains "407" "${K4[no_password]}" && contains "407" "${K4[made_up]}" && contains "407" "$short_later" && contains "407" "$withheld_after" && [ "$tunnelled" = 2 ] && echo 0 || echo 1)" \
		"both bad proxy passwords, the call after the grant ends and the call after the withholding get 407, and nothing is tunnelled" \
		"the call with no password answered ${K4[no_password]}, with a made-up one ${K4[made_up]}, after the grant ended '$short_later', after the withholding '$withheld_after' (want 407 each); S recorded $tunnelled of the calls (want the 2 that were meant to succeed)"

	start_extra_broker loopback-allowed \
		BROKER_AIRLOCK_TEST_DIAL_ALLOW="$STACK_DIAL_ALLOW ${BROKER_API_ADDRS[0]}"
	release AIRLOCK_DEMO_TOKEN 30m
	local control_answer
	control_answer="$(curl -sS -w ' http_status=%{http_code}' --noproxy '' -K <(proxy_config "$EXTRA_PROXY_ADDR") "http://${BROKER_API_ADDRS[0]}/healthz" 2>&1 | tr '\n' ' ')"
	control "a second broker on the same database and profiles, started with the first broker's address in BROKER_AIRLOCK_TEST_DIAL_ALLOW — the setting that turns the refusal of a loopback address off for one host — answered /healthz: $control_answer"
	judge "$(contains "http_status=200" "$control_answer" && echo 0 || echo 1)" \
		"negative control: with the refusal turned off the connection to the broker's loopback port is tunnelled and its /healthz answers 200" \
		"the same request through that broker answered '$control_answer' - read as the tunnel reaching /healthz only when it holds http_status=200, where a 403 is a refusal and 000 a failed CONNECT - and the stack's own brokers refuse it with '${K4[broker_port]}'"

	stop_stack
}


k5_call() {
	printf 'Authorization: Bearer %s' "$1" | curl -sS -o /dev/null -w '%{http_code}' --noproxy '' --cacert "$AIRLOCK_CA_CERT_FILE" \
		-K <(proxy_config "${AIRLOCK_PROXY_URL##*://}") -H @- "$AIRLOCK_S_URL/ok"
}

k5_stored() {
	local s_mark first second new_value old_value
	old_value="$(stored_value "${STACK_SECRETS_PREFIX}airlock-demo-token")"
	s_mark="$(records_count s)"
	release AIRLOCK_DEMO_TOKEN 30m
	first="$(k5_call "$PLACEHOLDER")"
	new_value="the-second-version-of-the-airlock-demo-token-$RANDOM$RANDOM"
	set_fake_value "${STACK_SECRETS_PREFIX}airlock-demo-token" "$new_value"
	reread_all AIRLOCK_DEMO_TOKEN || return
	sleep 2
	second="$(k5_call "$PLACEHOLDER")"
	local recs got_first got_second
	recs="$(records s | jq --argjson n "$s_mark" '.[$n:]')"
	got_first="$(printf '%s' "$recs" | jq -r '[.[] | .header.Authorization // [] | .[]] | .[0] // ""')"
	got_second="$(printf '%s' "$recs" | jq -r '[.[] | .header.Authorization // [] | .[]] | .[1] // ""')"
	K5_FIRST_STATUS="$first"
	K5_SECOND_STATUS="$second"
	K5_FIRST_VALUE="$got_first"
	K5_SECOND_VALUE="$got_second"
	K5_OLD_VALUE="$old_value"
	K5_NEW_VALUE="$new_value"
}

check_k5() {
	expect "with a grant of a stored secret behind the airlock, the call after a new version of the secret and the broker's reread carries the new value, and every call succeeds"
	expect "with a google-login secret whose stand-in minter issues tokens of 7 minutes, the call 3 minutes after the first carries a freshly minted value"
	expect "the negative control, with the proxy's value kept across the reread and past the 5-minute margin, carries the old value on the second call"

	start_stack --one-broker
	stack_facts
	k5_stored
	observe "the stored secret: the first call answered $K5_FIRST_STATUS carrying $(shape "$K5_FIRST_VALUE") and the second $K5_SECOND_STATUS carrying $(shape "$K5_SECOND_VALUE") (compared by SHA-256 and length)"
	observe "the store held $(shape "$K5_OLD_VALUE") and then $(shape "$K5_NEW_VALUE")"
	judge "$(contains "$K5_OLD_VALUE" "$K5_FIRST_VALUE" && contains "$K5_NEW_VALUE" "$K5_SECOND_VALUE" && [ "$K5_FIRST_STATUS" = 200 ] && [ "$K5_SECOND_STATUS" = 200 ] && echo 0 || echo 1)" \
		"the stored secret's second call carries the new value, and every call succeeds" \
		"the first call carried the old value and the second the new one, by SHA-256 and length; the two answered $K5_FIRST_STATUS and $K5_SECOND_STATUS"

	local google_before google_after first_status second_status s_mark got_first got_second recs
	google_before="$(records_count google)"
	s_mark="$(records_count s)"
	release AIRLOCK_GOOGLE_LOGIN 30m
	first_status="$(k5_call "$PLACEHOLDER")"
	sleep 180
	second_status="$(k5_call "$PLACEHOLDER")"
	google_after="$(records_count google)"
	recs="$(records s | jq --argjson n "$s_mark" '.[$n:]')"
	got_first="$(printf '%s' "$recs" | jq -r '[.[] | .header.Authorization // [] | .[]] | .[0] // ""')"
	got_second="$(printf '%s' "$recs" | jq -r '[.[] | .header.Authorization // [] | .[]] | .[1] // ""')"
	observe "the google-login secret: the call at once answered $first_status carrying $(shape "$got_first"), and the one three minutes later $second_status carrying $(shape "$got_second"); the stand-in minter was asked $((google_after - google_before)) times"
	if [ "$got_first" = "$got_second" ]; then
		fail "the google-login secret's second call carries the new value — it carried the first call's. The stand answers a new numbered access token at each refresh, with the 7-minute lifetime dev-airlock.sh gives it, so the proxy's five-minute margin falls due two minutes after the first mint and the call three minutes on should have carried a fresh one. Here the minter was asked $((google_after - google_before)) times, both calls answered $first_status and $second_status, and the two carried one value by SHA-256 and length."
	else
		judge "$([ "$first_status" = 200 ] && [ "$second_status" = 200 ] && echo 0 || echo 1)" \
			"the google-login secret's second call carries the new value, and every call succeeds" \
			"the minter was asked $((google_after - google_before)) times and the two calls carried different values by SHA-256 and length"
	fi

	stop_stack

	start_stack --one-broker --keep-values
	stack_facts
	k5_stored
	control "with --keep-values (BROKER_AIRLOCK_TEST_KEEP_VALUES=true) the first call answered $K5_FIRST_STATUS carrying $(shape "$K5_FIRST_VALUE") and the second $K5_SECOND_STATUS carrying $(shape "$K5_SECOND_VALUE"); the store held $(shape "$K5_OLD_VALUE") and then $(shape "$K5_NEW_VALUE")"
	judge "$(contains "$K5_OLD_VALUE" "$K5_SECOND_VALUE" && echo 0 || echo 1)" \
		"negative control: with the proxy's value kept across the reread, the second call carries the old value" \
		"the second call carried the old value by SHA-256 and length, where the same run without the switch carried the new one"

	stop_stack
}


k6_clients() {
	echo "airlock-check: installing the pinned clients k6 drives (scripts/airlock-clients.sh)..." >&2
	local exports
	exports="$(bash "$SCRIPT_DIR/airlock-clients.sh")" || {
		echo "airlock-check: scripts/airlock-clients.sh could not install the clients" >&2
		exit 1
	}
	eval "$exports"
	CLIENT_VERSIONS="az $(az version --output json 2>/dev/null | jq -r '."azure-cli"'), boto3 $("$AIRLOCK_BOTO3_PYTHON" -c 'import boto3; print(boto3.__version__)' 2>/dev/null), aws $(aws --version 2>&1 | cut -d' ' -f1)"
}

approve_record() {
	local rec="$1" d="$WORK_DIR/approve"
	mkdir -p "$d"
	curl -sS -D "$d/start" -o /dev/null "$AGENT_SECRETS_URL/approve/$rec"
	local authorize signin callback session
	authorize="$(sed -n 's/^Location: //p' "$d/start" | tr -d '\r')"
	signin="$(sed -n 's/^Set-Cookie: \(__Host-broker-signin=[^;]*\).*/\1/p' "$d/start" | tr -d '\r')"
	[ -n "$authorize" ] || {
		echo "the approval page sent nobody to sign in: $(head -n 1 "$d/start" | tr -d '\r')" >&2
		return 1
	}
	curl -sS -D "$d/authorize" -o /dev/null "$authorize"
	callback="$(sed -n 's/^Location: //p' "$d/authorize" | tr -d '\r')"
	curl -sS -D "$d/callback" -o /dev/null -H "Cookie: $signin" "$callback"
	session="$(sed -n 's/^Set-Cookie: \(__Host-broker-session=[^;]*\).*/\1/p' "$d/callback" | tr -d '\r')"
	[ -n "$session" ] || {
		echo "the sign-in gave no session: $(head -n 1 "$d/callback" | tr -d '\r')" >&2
		return 1
	}
	curl -sS -H "Cookie: $session" -o "$d/page.html" "$AGENT_SECRETS_URL/approve/$rec"
	local value
	values() { grep -o "name=\"$1\" value=\"[^\"]*\"" "$d/page.html" | sed 's/.*value="\([^"]*\)"/\1/'; }
	field() { values "$1" | head -n 1; }
	local printed=() digests=()
	while IFS= read -r value; do
		printed+=(--data-urlencode "printed=$value")
	done < <(values printed)
	while IFS= read -r value; do
		digests+=(--data-urlencode "scope_digest=$value")
	done < <(values scope_digest)
	local answer
	answer="$(printf '%s' "$(field token)" | curl -sS -o "$d/decided.html" -w '%{http_code} %{redirect_url}' -H "Cookie: $session" -H "Origin: $AGENT_SECRETS_URL" \
		--data-urlencode "decision=approve" --data-urlencode "record=$(field record)" \
		"${printed[@]+"${printed[@]}"}" --data-urlencode token@- \
		"${digests[@]+"${digests[@]}"}" \
		--data-urlencode "expires=$(field expires)" "$AGENT_SECRETS_URL/approve")"
	printf '%s\n' "$answer" >>"$d/decisions"
	if [ "${answer%% *}" = 503 ] && grep -q 'policy is behind the committed policy revision' "$d/decided.html"; then
		printf '%s\n' "$rec" >>"$d/policy-stale"
		echo "airlock-check: the approval of record $rec answered 503 POLICY_STALE" >&2
		return 1
	fi
	case "$answer" in
	*refused=* | [!3]* | "")
		echo "the decision answered $answer" >&2
		return 1
		;;
	esac
}

policy_stale_approvals() {
	local stale="$WORK_DIR/approve/policy-stale" rec
	[ -f "$stale" ] || return 0
	while IFS= read -r rec; do
		if [ -n "$rec" ]; then
			fail "the approval page answered the approval of record $rec 503 POLICY_STALE: the broker process that served it is behind the committed policy revision, and the check posted it once and did not try again"
		fi
	done <"$stale"
}

approve_watch() {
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

k6_azure_wrapper() {
	REAL_AZ="$(command -v az)"
	K6_AZ_PATH="$PATH"
	local real_path
	printf -v real_path %q "$K6_AZ_PATH"
	mkdir -p "$WORK_DIR/k6/bin"
	cat >"$WORK_DIR/k6/bin/az" <<EOF
#!/usr/bin/env bash
set -euo pipefail
export AZURE_CORE_INSTANCE_DISCOVERY=false
export PATH=$real_path
if [ -n "\${AZURE_CONFIG_DIR:-}" ] && [ ! -f "\$AZURE_CONFIG_DIR/clouds.config" ]; then
  $(printf %q "$REAL_AZ") cloud register -n airlock --skip-endpoint-discovery \\
    --endpoint-active-directory "$AIRLOCK_MICROSOFT_URL" \\
    --endpoint-active-directory-resource-id "$AIRLOCK_AZURE_RESOURCE_URL/" \\
    --endpoint-active-directory-graph-resource-id "$AIRLOCK_AZURE_RESOURCE_URL/" \\
    --endpoint-resource-manager "$AIRLOCK_AZURE_RESOURCE_URL/" \\
    --endpoint-management "$AIRLOCK_AZURE_RESOURCE_URL/" \\
    --endpoint-gallery "$AIRLOCK_AZURE_RESOURCE_URL/" \\
    --suffix-storage-endpoint core.windows.net >/dev/null
  $(printf %q "$REAL_AZ") cloud set -n airlock >/dev/null
fi
exec $(printf %q "$REAL_AZ") "\$@"
EOF
	chmod +x "$WORK_DIR/k6/bin/az"
}

k6_azure_login_steps() {
	cat <<'EOF'
d=$(mktemp -d) || exit 1; umask 077
trap "rm -rf \"\$d\"" EXIT; trap "exit 129" HUP; trap "exit 130" INT; trap "exit 143" TERM
printf %s "$AIRLOCK_AZURE_LOGIN" | jq -er .federated_token >"$d/token" &&
tenant=$(printf %s "$AIRLOCK_AZURE_LOGIN" | jq -er .tenant_id) && client=$(printf %s "$AIRLOCK_AZURE_LOGIN" | jq -er .client_id) &&
mkdir "$d/config" && export AZURE_CONFIG_DIR="$d/config" && unset AIRLOCK_AZURE_LOGIN &&
az login --service-principal --username "$client" --tenant "$tenant" --federated-token "@$d/token" --allow-no-subscriptions --output none &&
"$@"
EOF
}

k6_azure() {
	local d="$WORK_DIR/k6"
	mkdir -p "$d"
	k6_azure_wrapper

	local microsoft_before
	microsoft_before="$(records_count microsoft)"
	: >"$d/cli.err"
	approve_watch "$d/cli.err" &
	local watcher=$!
	HELPER_PIDS+=("$watcher")

	cat >"$d/az-steps.sh" <<EOF
set -u
az group list -o json
az account get-access-token -o json >$(printf %q "$d/access-")\$1.json
EOF
	local run
	: >"$d/runs.log"
	rm -f "$d"/access-*.json
	for run in 1 2 3 4 5; do
		echo "=== run $run ===" >>"$d/runs.log"
		PATH="$d/bin:$K6_AZ_PATH" agent-secrets AIRLOCK_AZURE_LOGIN --ttl 1h --wait 5m \
			--reason "airlock check k6 run $run: az logs in and calls the Resource Manager" -- \
			sh -c "$(k6_azure_login_steps)" sh bash "$d/az-steps.sh" "$run" >>"$d/runs.log" 2>>"$d/cli.err"
		echo "exit $?" >>"$d/runs.log"
	done
	kill "$watcher" 2>/dev/null || true
	K6_AZ_RUNS="$(grep -c '^exit ' "$d/runs.log")"
	K6_AZ_FAILED="$(grep -c '^exit [^0]' "$d/runs.log" || true)"
	K6_AZ_ERROR="$(grep -m1 '^ERROR' "$d/cli.err" | tr -d '\r')"

	local recs
	recs="$(records microsoft | jq --argjson n "$microsoft_before" '.[$n:]')"
	K6_AZ_REACHED="$(printf '%s' "$recs" | jq -r '[.[] | .method + " " + .path] | unique | join("; ")')"
	K6_AZ_ASSERTION="$(printf '%s' "$recs" | jq -r '[.[] | select(.path | endswith("/token")) | .body | capture("client_assertion=(?<a>[^&]*)") | .a] | .[0] // ""')"
	K6_AZ_ASSERTION="${K6_AZ_ASSERTION//%3D/=}"
	K6_AZ_ACCESS_SHAPES="" K6_AZ_ACCESS_PLACEHOLDERS=0
	local token
	for run in 1 2 3 4 5; do
		token="$(jq -r '.accessToken // ""' "$d/access-$run.json" 2>/dev/null)"
		K6_AZ_ACCESS_SHAPES+="run $run: $(shape "$token"); "
		contains agent-secrets-placeholder "$token" && K6_AZ_ACCESS_PLACEHOLDERS=$((K6_AZ_ACCESS_PLACEHOLDERS + 1))
	done
	mapfile -t K6_AZ_ARM_HEADERS < <(printf '%s' "$recs" | jq -r '.[] | select(.path == "/subscriptions") | .header.Authorization // [] | .[]')
	K6_AZ_ARM_STATUS="$(grep '^exit ' "$d/runs.log" | tr '\n' ' ')"
	K6_AZ_EXCHANGES="$(printf '%s' "$recs" | jq '[.[] | select(.path | endswith("/token"))] | length')"
	K6_AZ_SERVED="$(for log in "$AIRLOCK_DIR"/broker*.log; do printf '%s:%s ' "${log##*/}" "$(bound_call_lines "$log" | jq -s '[.[] | select(.message == "airlock proxy: a call to a bound host")] | length')"; done)"
}

k6_aws() {
	local d="$WORK_DIR/k6"
	mkdir -p "$d"
	head -c 102400 /dev/urandom >"$d/100k.bin"
	local aws_before refusals_before
	aws_before="$(records_count aws)"
	refusals_before="$(refusals_of aws)"
	cat >"$d/aws-steps.sh" <<EOF
set -u
out=$(printf %q "$d/aws-out")
: >"\$out"
export AWS_DEFAULT_REGION=us-east-1
say() { printf '%s\n' "\$1" >>"\$out"; }
say "sts=\$(aws --endpoint-url $AIRLOCK_AWS_URL sts get-caller-identity 2>&1 | tail -n 1 | tr -d '\r')"
ls_out=\$(aws --endpoint-url $AIRLOCK_AWS_URL s3 ls 2>&1); ls_exit=\$?
say "ls=\$(printf '%s' "\$ls_out" | tail -n 1 | tr -d '\r')"
say "ls_exit=\$ls_exit"
say "cp=\$(aws --endpoint-url $AIRLOCK_AWS_URL s3 cp $(printf %q "$d/100k.bin") s3://airlock-bucket/k6-100k.bin 2>&1 | tail -n 1 | tr -d '\r')"
$(printf %q "$AIRLOCK_BOTO3_PYTHON") $(printf %q "$SCRIPT_DIR/airlock/aws-boto3.py") $AIRLOCK_AWS_URL $(printf %q "$d/boto3.json") >$(printf %q "$d/boto3.log") 2>&1
echo "boto3 exit \$?" >>$(printf %q "$d/boto3.log")
EOF
	agent-secrets AIRLOCK_AWS_KEY --ttl 30m --reason "airlock check k6: the AWS CLI and boto3 call the stand-in AWS service" -- \
		bash "$d/aws-steps.sh" >>"$d/runs.log" 2>>"$d/cli.err"

	declare -gA K6AWS
	local key value
	while IFS='=' read -r key value; do K6AWS["$key"]="$value"; done <"$d/aws-out"
	K6_AWS_RECS="$(records aws | jq --argjson n "$aws_before" '(.[$n:] // [])')"
	K6_AWS_CALLS="$(printf '%s' "$K6_AWS_RECS" | jq 'length')"
	K6_AWS_TOKENS="$(printf '%s' "$K6_AWS_RECS" | jq -r '[.[] | .header["X-Amz-Security-Token"] // [] | .[]] | unique | length')"
	K6_AWS_KEYIDS="$(printf '%s' "$K6_AWS_RECS" | jq -r '[.[] | .header.Authorization // [] | .[] | capture("Credential=(?<k>[^/]*)/") | .k] | unique | join(",")')"
	K6_AWS_PLACEHOLDERS="$(printf '%s' "$K6_AWS_RECS" | jq '[.[] | select(((.header | tostring) + .query) | contains("agent-secrets-placeholder"))] | length')"
	K6_AWS_REFUSED="$(printf '%s' "$K6_AWS_RECS" | jq -r '[.[] | .path] | join(" ")')"
	K6_AWS_CHUNK="$(jq -r '.chunk_answer // .chunk_signed // ""' "$d/boto3.json" 2>/dev/null)"
	K6_AWS_PRESIGNED="$(jq -r '.presigned // ""' "$d/boto3.json" 2>/dev/null)"
	K6_AWS_BOTO3="$(jq -c '{boto3, botocore, chunks, decoded_length, presigned_query}' "$d/boto3.json" 2>/dev/null)"
	K6_AWS_BOTO3_LOG="$(tail -n 3 "$d/boto3.log" 2>/dev/null | tr '\n' ' ')"
	local refusals_after this_run
	refusals_after="$(refusals_of aws)"
	if [ -n "$refusals_before" ] && [ -n "$refusals_after" ]; then
		this_run="$(printf '%s\n%s\n' "$refusals_before" "$refusals_after" | jq -cs '.[1][(.[0] | length):]')"
		K6_AWS_STAND_REFUSED="$(printf '%s' "$this_run" | jq 'length')"
		K6_AWS_STAND_REFUSALS="$(printf '%s' "$this_run" | jq -r 'map(split("\n")[0]) | join(" | ")')"
	else
		K6_AWS_STAND_REFUSED=UNKNOWN
		K6_AWS_STAND_REFUSALS="the stand-in's refusals route answered no JSON array, so whether it refused a signature is not known"
	fi
}

k6_second_aws() {
	local d="$WORK_DIR/k6/second-aws"
	mkdir -p "$d"
	local key_id="AKIA""SECONDSTANDIN000" secret="the-second-stand-in-aws-secret-key"
	"$STANDS_BIN" --dir "$d/files" --aws-key "$key_id=$secret" >"$d/report.json" 2>"$d/stands.log" &
	local pid=$!
	HELPER_PIDS+=("$pid")
	await "the second AWS stand-in" "$d/stands.log" 'stands listening' "$pid"
	local url ca records_url
	url="$(jq -r '.stands.aws.url' "$d/report.json")"
	ca="$(jq -r '.ca_cert_file' "$d/report.json")"
	records_url="$(jq -r '.records_url' "$d/report.json")"
	declare -gA K6SECOND
	local name secret_used out exit_code
	for name in signed wrong; do
		secret_used="$secret"
		[ "$name" = wrong ] && secret_used="not-the-second-stand-in-secret-key"
		exit_code=0
		out="$(env -u HTTPS_PROXY -u HTTP_PROXY -u https_proxy -u http_proxy -u AWS_SESSION_TOKEN -u AWS_PROFILE \
			AWS_ACCESS_KEY_ID="$key_id" AWS_SECRET_ACCESS_KEY="$secret_used" AWS_DEFAULT_REGION=us-east-1 \
			AWS_CA_BUNDLE="$ca" AWS_CONFIG_FILE=/dev/null AWS_SHARED_CREDENTIALS_FILE=/dev/null AWS_EC2_METADATA_DISABLED=true \
			aws --debug --endpoint-url "$url" sts get-caller-identity --output text 2>"$d/$name.debug")" || exit_code=$?
		K6SECOND["${name}_exit"]="$exit_code"
		K6SECOND["${name}_status"]="$(grep -oE 'HTTP/1\.1" [0-9]{3}' "$d/$name.debug" | tail -n 1 | grep -oE '[0-9]{3}$')"
		K6SECOND["${name}_said"]="$(printf '%s' "$out" | tail -n 1 | tr -d '\r')"
	done
	local refusals
	K6SECOND[records]="$(AIRLOCK_RECORDS_URL="$records_url" records_count aws)"
	refusals="$(AIRLOCK_RECORDS_URL="$records_url" refusals_of aws)"
	if [ -n "$refusals" ]; then
		K6SECOND[refusal_count]="$(printf '%s' "$refusals" | jq 'length')"
		K6SECOND[refusals]="$(printf '%s' "$refusals" | jq -r 'map(split("\n")[0]) | join(" | ")')"
	else
		K6SECOND[refusal_count]=UNKNOWN
		K6SECOND[refusals]="the second stand-in's refusals route answered no JSON array"
	fi
	kill "$pid" 2>/dev/null || true
	wait "$pid" 2>/dev/null || true
}

check_k6() {
	expect "the stand-in token endpoint gets the real federated token"
	expect "az gets a placeholder access token"
	expect "the stand-in Resource Manager gets a real access token in Authorization on all five runs, whichever process served each call"
	expect "the stand-in AWS service accepts each signature of the STS call, the list and the upload, with the real session token, and finds no placeholder in them"
	expect "the list is answered, not only signed: aws s3 ls exits 0 through the airlock"
	expect "the chunk-signed upload and the presigned URL get an error that names them"
	expect "the negative control, with the exchange and the signing turned off (dev-airlock.sh --no-kind), gives the token endpoint the placeholder, and refuses each AWS call 403 PLACEHOLDER_NOT_SWAPPED, because X-Amz-Security-Token keeps its placeholder, so the stand-in AWS service records nothing"
	expect "the second stand-in AWS service, which holds a second key pair with no session token and which no kind binds, records both of its calls, answers the call signed with its pair 2xx, and refuses the call with the wrong secret key 403 because the signature is not the one its pair makes"

	k6_clients
	start_stack
	stack_facts
	observe "the clients this run drove: $CLIENT_VERSIONS, each installed by scripts/airlock-clients.sh at a pinned version whose SHA-256 it checked"

	k6_azure
	local federated
	federated="$(cat "$AIRLOCK_DIR/azure-identity-token")"
	observe "the five az runs: $K6_AZ_RUNS runs, $K6_AZ_FAILED of them non-zero ($K6_AZ_ARM_STATUS); what they reached on the Microsoft stand-in was $K6_AZ_REACHED, and the first ERROR line az wrote, if any, was: ${K6_AZ_ERROR:-none}"
	observe "the exchange: the token endpoint was asked $K6_AZ_EXCHANGES times and its client_assertion was $(shape "$K6_AZ_ASSERTION") against the stack's own federated token $(shape "$federated") (compared by SHA-256 and length)"
	observe "the access token az itself holds after its login (az account get-access-token), for each run: ${K6_AZ_ACCESS_SHAPES}$K6_AZ_ACCESS_PLACEHOLDERS of the five open 'agent-secrets-placeholder'"
	observe "the Resource Manager calls az made, one per run, and their Authorization headers: $(for h in "${K6_AZ_ARM_HEADERS[@]+"${K6_AZ_ARM_HEADERS[@]}"}"; do printf '%s; ' "$(shape "$h")"; done)"
	observe "the brokers' own logs of calls to a bound host, which is how many each process served: $K6_AZ_SERVED"

	judge "$([ "$K6_AZ_EXCHANGES" -gt 0 ] && [ -n "$federated" ] && contains "$federated" "$K6_AZ_ASSERTION" && echo 0 || echo 1)" \
		"the stand-in token endpoint gets the real federated token" \
		"the token endpoint saw $K6_AZ_EXCHANGES exchange(s); its client_assertion was $(shape "$K6_AZ_ASSERTION") against the stack's own federated token $(shape "$federated"), compared by SHA-256 and length - an empty federated token is no match"

	judge "$([ "$K6_AZ_RUNS" = 5 ] && [ "$K6_AZ_FAILED" = 0 ] && [ "$K6_AZ_ACCESS_PLACEHOLDERS" = 5 ] && echo 0 || echo 1)" \
		"az gets a placeholder access token" \
		"az ran $K6_AZ_RUNS times against the stand-in cloud ($K6_AZ_FAILED exited non-zero; want 5 runs, 0 failed), and the token az held after each run opens 'agent-secrets-placeholder' on $K6_AZ_ACCESS_PLACEHOLDERS of the $K6_AZ_RUNS runs (want 5) ($K6_AZ_ACCESS_SHAPES)"

	local arm_calls=0 arm_real=0 header
	for header in "${K6_AZ_ARM_HEADERS[@]+"${K6_AZ_ARM_HEADERS[@]}"}"; do
		arm_calls=$((arm_calls + 1))
		contains "agent-secrets-placeholder" "$header" || arm_real=$((arm_real + 1))
	done
	judge "$([ "$arm_calls" = 5 ] && [ "$arm_real" = 5 ] && [ "$(echo "$K6_AZ_SERVED" | tr ' ' '\n' | grep -c ':[1-9]')" -ge 2 ] && echo 0 || echo 1)" \
		"the stand-in Resource Manager gets a real access token in Authorization on all five runs, whichever process served each call" \
		"$arm_real of $arm_calls calls carried a token that is no placeholder (want 5 of 5); the calls each broker process served, from its own log: $K6_AZ_SERVED (want 2 or more processes serving)"

	k6_aws
	local aws_secret aws_session
	aws_secret="$(stored_value "${STACK_SECRETS_PREFIX}airlock-aws-key")"
	aws_session="$(printf '%s' "$aws_secret" | jq -r .session_token)"
	observe "the AWS CLI: sts said '${K6AWS[sts]}'; s3 ls said '${K6AWS[ls]}' and exited ${K6AWS[ls_exit]}; s3 cp said '${K6AWS[cp]}'"
	observe "the stand-in AWS service recorded $K6_AWS_CALLS calls on $K6_AWS_REFUSED; the Credential of each named the key id '$K6_AWS_KEYIDS' and the real key id is '$AIRLOCK_AWS_KEY_ID'; $K6_AWS_PLACEHOLDERS of them carried a placeholder in a header or the query"
	observe "the stand-in AWS service refused $K6_AWS_STAND_REFUSED of this run's calls (its own refusals route): ${K6_AWS_STAND_REFUSALS:-none}"
	observe "boto3: $K6_AWS_BOTO3 (its own last lines: $K6_AWS_BOTO3_LOG)"
	observe "the chunk-signed upload got: $K6_AWS_CHUNK"
	observe "the presigned URL got: $K6_AWS_PRESIGNED"

	local accepted
	accepted="$(printf '%s' "$K6_AWS_RECS" | jq '[.[] | select(.path != "")] | length')"
	judge "$([ "$K6_AWS_PLACEHOLDERS" = 0 ] && [ "$accepted" -ge 3 ] && [ "$K6_AWS_STAND_REFUSED" = 0 ] && contains "$AIRLOCK_AWS_KEY_ID" "$K6_AWS_KEYIDS" && ! contains "403" "${K6AWS[sts]}" && echo 0 || echo 1)" \
		"the stand-in AWS service accepts each signature of the STS call, the list and the upload, with the real session token, and finds no placeholder in them" \
		"$accepted calls reached it (want 3 or more), signed with key id(s) $K6_AWS_KEYIDS (want the real $AIRLOCK_AWS_KEY_ID) and the stack's own session token ($(shape "$aws_session")), with $K6_AWS_PLACEHOLDERS placeholders among them (want 0), and it refused $K6_AWS_STAND_REFUSED of them (want 0); the three calls said '${K6AWS[sts]}' / '${K6AWS[ls]}' / '${K6AWS[cp]}'"

	judge "$([ "${K6AWS[ls_exit]}" = 0 ] && ! contains "error" "${K6AWS[ls]}" && echo 0 || echo 1)" \
		"the list is answered, not only signed: aws s3 ls exits 0 through the airlock" \
		"aws s3 ls exited ${K6AWS[ls_exit]} and its last line was '${K6AWS[ls]}'"

	judge "$(contains "refusing a chunk-signed upload" "$K6_AWS_CHUNK" && contains "refusing a presigned URL" "$K6_AWS_PRESIGNED" && echo 0 || echo 1)" \
		"the chunk-signed upload and the presigned URL get an error that names them" \
		"the chunk-signed upload answered '$(printf '%s' "$K6_AWS_CHUNK" | head -c 120)…' and the presigned URL '$(printf '%s' "$K6_AWS_PRESIGNED" | head -c 120)…' (want each refused with an error that names it)"

	stop_stack

	start_stack --no-kind
	stack_facts
	k6_azure
	k6_aws
	local control_federated
	control_federated="$(cat "$AIRLOCK_DIR/azure-identity-token")"
	control "with --no-kind (BROKER_AIRLOCK_TEST_NO_KIND=true) the token endpoint's client_assertion was $(shape "$K6_AZ_ASSERTION"), against the real federated token $(shape "$control_federated") and a placeholder: it opens 'agent-secrets-placeholder': $(contains agent-secrets-placeholder "$K6_AZ_ASSERTION" && echo yes || echo no)"
	local aws_host aws_left
	aws_host="${AIRLOCK_AWS_URL#https://}"
	aws_left="$(refusal_lines PLACEHOLDER_NOT_SWAPPED "$aws_host")"
	control "with --no-kind the stand-in AWS service recorded $K6_AWS_CALLS calls, and the brokers refused $aws_left calls to $aws_host 403 PLACEHOLDER_NOT_SWAPPED; sts said '${K6AWS[sts]}', s3 ls exited ${K6AWS[ls_exit]}"
	judge "$(contains "agent-secrets-placeholder" "$K6_AZ_ASSERTION" && [ "$K6_AWS_CALLS" = 0 ] && [ "$aws_left" -ge 3 ] && [ "${K6AWS[ls_exit]}" != 0 ] && echo 0 || echo 1)" \
		"negative control: with the exchange and the signing turned off the token endpoint gets the placeholder, and each AWS call is refused 403 PLACEHOLDER_NOT_SWAPPED and reaches no stand-in" \
		"the assertion the endpoint got was $(shape "$K6_AZ_ASSERTION") (want the grant's placeholder, which opens agent-secrets-placeholder); the stand-in AWS service recorded $K6_AWS_CALLS calls (want 0), and $aws_left calls to $aws_host were refused PLACEHOLDER_NOT_SWAPPED (want 3 or more), where the same runs with the kinds on are signed again and accepted"

	k6_second_aws
	control "the second stand-in AWS service recorded ${K6SECOND[records]} calls: the one signed with its pair was answered ${K6SECOND[signed_status]} and exited ${K6SECOND[signed_exit]} saying '${K6SECOND[signed_said]}', and the one with a wrong secret key was answered ${K6SECOND[wrong_status]} and exited ${K6SECOND[wrong_exit]}; its ${K6SECOND[refusal_count]} refusals: ${K6SECOND[refusals]}"
	judge "$([ "${K6SECOND[records]}" = 2 ] && [ "${K6SECOND[signed_status]}" = 200 ] && [ "${K6SECOND[signed_exit]}" = 0 ] && contains "arn:aws:iam" "${K6SECOND[signed_said]}" && [ "${K6SECOND[wrong_status]}" = 403 ] && [ "${K6SECOND[wrong_exit]}" != 0 ] && [ "${K6SECOND[refusal_count]}" = 1 ] && contains "the signature is" "${K6SECOND[refusals]}" && echo 0 || echo 1)" \
		"the second stand-in AWS service, which holds a second key pair with no session token and which no kind binds, records both of its calls, answers the call signed with its pair 2xx, and refuses the call with the wrong secret key 403 because the signature is not the one its pair makes" \
		"it recorded ${K6SECOND[records]} calls; the signed call was answered ${K6SECOND[signed_status]} and the wrong-key call ${K6SECOND[wrong_status]}; it refused ${K6SECOND[refusal_count]}: ${K6SECOND[refusals]}"

	stop_stack
}


k7_dotfiles() {
	local d="$WORK_DIR/k7/dotfiles" path
	mkdir -p "$d/scripts" "$d/shims" "$d/gws"
	for path in scripts/gh-agent-config scripts/public-text-gate scripts/leak-check-gate.sh shims/gh gws/accounts.json; do
		gh api "repos/sjawhar/dotfiles/contents/$path" -H 'Accept: application/vnd.github.raw' >"$d/$path" || {
			echo "airlock-check: sjawhar/dotfiles $path could not be fetched" >&2
			return 1
		}
	done
	chmod +x "$d/scripts/gh-agent-config" "$d/scripts/public-text-gate" "$d/shims/gh"
	K7_DOTFILES="$d"
	K7_FETCHED="$(cd "$d" && find . -type f | sed 's|^\./||' | sort | tr '\n' ' ')"
}

k7_broker() {
	local d="$WORK_DIR/k7" front_pid started proxy_addr
	: >"$d/proxy-front.log"
	: >"$d/proxy-backends"
	"$STANDS_BIN" front --listen 127.0.0.1:0 --backends-file "$d/proxy-backends" \
		>"$d/proxy-front.json" 2>"$d/proxy-front.log" &
	front_pid=$!
	HELPER_PIDS+=("$front_pid")
	await "k7's proxy front" "$d/proxy-front.log" 'front listening addr=' "$front_pid"
	K7_PROXY_URL="$(jq -r .url "$d/proxy-front.json")"
	broker_env \
		BROKER_PROFILES_FILE="$d/profiles.json" \
		BROKER_LISTEN_ADDR="127.0.0.1:0" \
		BROKER_PUBLIC_URL="http://127.0.0.1:0" \
		BROKER_AIRLOCK_LISTEN_ADDR="127.0.0.1:0" \
		BROKER_AIRLOCK_PROXY_URL="$K7_PROXY_URL" \
		BROKER_METRICS_LISTEN_ADDR="127.0.0.1:0"
	K7_CONSUMER_WORK_DIR="$d" k7_consumer_ca_policy || {
		echo "airlock-check: the ca stand at $PROXY_CA_URL refused the policy of k7's profiles file" >&2
		exit 1
	}
	: >"$d/broker.log"
	( with_broker_env "$BROKER_BIN" ) >"$d/broker.log" 2>&1 &
	started=$!
	EXTRA_BROKER_PIDS+=("$started")
	await_message "k7's broker" "$d/broker.log" 'airlock proxy listening' "$started"
	await_intermediate "k7's broker" "$d/broker.log" "$started"
	K7_API_URL="http://$(logged_addr 'broker listening' "$d/broker.log")"
	proxy_addr="$(logged_addr 'airlock proxy listening' "$d/broker.log")"
	if [ "$K7_API_URL" = "http://" ] || [ -z "$proxy_addr" ]; then
		echo "airlock-check: k7's broker logged no API or proxy address; see $d/broker.log" >&2
		exit 1
	fi
	printf '%s\n' "$proxy_addr" >"$d/proxy-backends"
}


k7_steps() {
	local d="$WORK_DIR/k7"
	{
		printf 'set -u\n'
		k7_consumer_preamble "$d"
	} >"$d/steps.sh"
	cat >>"$d/steps.sh" <<EOF
out="\$K7_CONSUMER_WORK_DIR/out"
say() { printf '%s\n' "\$1" >>"\$out"; }
say "no_proxy=\$NO_PROXY"
say "https_proxy=\$(printf '%s' "\$HTTPS_PROXY" | sed 's/:[^:@]*@/:***@/')"

# The slack_post poster (scripts/airlock/slack.ts): bun, the Bearer a Slack app's token goes in,
# and auth.test.
say "slack=\$(bun run $(printf %q "$SCRIPT_DIR/airlock/slack.ts") 2>&1 | tail -n 1 | tr -d '\r')"

# gh api under agent-secrets for GITHUB_ADMIN_PAT, with the real GitHub CLI first on PATH for this
# one step (k7_consumer_github_step, in the callable boundary).
k7_consumer_github_step

# pulumi preview of a program whose Tailscale provider calls tailscale:getDevices.
say "pulumi=\$(cd $(printf %q "$d/pulumi") && export PULUMI_CONFIG_PASSPHRASE= PULUMI_BACKEND_URL=$(k7_consumer_file_url "$d/pulumi/state") TAILSCALE_API_KEY="\$TAILSCALE_API_KEY" TAILSCALE_TAILNET=example.com && pulumi stack init k7 >/dev/null 2>&1; pulumi preview --stack k7 --non-interactive 2>&1 | grep -iE 'error|refus|unauthor|401|403' | head -n 1 | tr -d '\r')"

# The callable boundary runs the gRPC, gcloud and Google Workspace consumers after the generated
# setup above has established their work directory, dotfiles path and isolated configuration.
k7_consumer_google_steps

# git push --dry-run through scripts/airlock/credential-helper, which answers the placeholder,
# with the proxy in git's own configuration. It is given in the environment (GIT_CONFIG_*) rather
# than as a -c argument, since the proxy URL holds the proxy password and git's arguments are in
# /proc/<pid>/cmdline. GIT_CONFIG_COUNT=1 makes git read that one pair alone, so the pod's own
# GIT_CONFIG_* settings, which name a credential helper of the pod's that would answer in place
# of this one, are left out for this step.
# git runs a credential.helper of "!<command>" through a shell of its own, so the helper's path is
# quoted for that shell and the whole setting again for this one.
rm -rf $(printf %q "$d/repo")
git init -q $(printf %q "$d/repo")
(cd $(printf %q "$d/repo") && git -c user.email=k7@airlock.test -c user.name=k7 commit -q --allow-empty -m k7)
say "git=\$(cd $(printf %q "$d/repo") && GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0=http.proxy GIT_CONFIG_VALUE_0="\$HTTPS_PROXY" git -c $(printf %q "credential.helper=!$(printf %q "$SCRIPT_DIR/airlock/credential-helper")") -c http.sslCAInfo="\$GIT_SSL_CAINFO" push --dry-run https://github.com/cybermonklabs/legion HEAD:refs/heads/k7-airlock-never-pushed 2>&1 | tail -n 2 | tr '\n' ' ')"

# The plain clients to S, each with the fake value in the header it uses, and none with it in its
# command line: curl reads the header on standard input. wget reads a header from no pipe, so it
# gets a startup file of its own, removed when this script exits: the airlock's WGETRC first,
# whose ca_certificate is the one way the proxy's certificate reaches wget
# (cmd/cipher/airlock.go, wgetrcFor), then the header. --config would read that file in
# place of WGETRC and lose the certificate, so the file is named as WGETRC for this one call.
# wget follows a redirect by default and sends a startup file's header on every request, to the
# origin a Location names too (wget 1.21.4, measured 2026-11-17), so --max-redirect=0 holds it to
# the one request to S. -S prints that answer's status, which is what this records, and a 3xx is
# recorded as refused. wget still reads a refused redirect's body to its end, and a chunked body
# that never ends held it past 50 s (measured 2026-11-17), so timeout 30 bounds the call and the
# line says when it ran out. curl follows no redirect here, and -q first keeps a .curlrc from
# making it follow one. Python's urllib opener follows a redirect and keeps the Authorization
# header on it (Python 3.12, measured 2026-11-17), so its line builds an opener whose redirect
# handler refuses, and records a 3xx as refused, as the wget line does.
say "curl=\$(printf 'Authorization: Bearer %s' "\$AIRLOCK_DEMO_TOKEN" | curl -q -sS -o /dev/null -w %{http_code} -H @- $AIRLOCK_S_URL/curl)"
wgetrc=\$(mktemp)
trap 'rm -f "\$wgetrc"' EXIT
{ if [ -n "\${WGETRC:-}" ]; then cat "\$WGETRC"; echo; fi; printf 'header = Authorization: Bearer %s\n' "\$AIRLOCK_DEMO_TOKEN"; } >"\$wgetrc"
say "wget=\$({ WGETRC="\$wgetrc" timeout 30 wget -q -S --max-redirect=0 -O /dev/null $AIRLOCK_S_URL/wget 2>&1; echo "wget-exit=\$?"; } | awk '/^  HTTP\\//{s=\$2} /^wget-exit=/{e=substr(\$0, 11)} END{if (s ~ /^3/) s = s " refused: a redirect, which a request that carries a credential does not follow"; if (s == "") s = "failed"; if (e == 124) s = s " (wget stopped after 30 s)"; print s}')"
say "node=\$(node -e 'fetch("$AIRLOCK_S_URL/node", {headers: {authorization: "Bearer " + process.env.AIRLOCK_DEMO_TOKEN}}).then(r => console.log(r.status)).catch(e => console.log("error", e.message))')"
say "bun=\$(bun -e 'const r = await fetch("$AIRLOCK_S_URL/bun", {headers: {authorization: "Bearer " + process.env.AIRLOCK_DEMO_TOKEN}}); console.log(r.status)' 2>&1 | tail -n 1)"
say "urllib=\$($(printf %q "$AIRLOCK_BOTO3_PYTHON") -c 'import os, urllib.error, urllib.request
class Refuse(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, *args):
        return None
request = urllib.request.Request("$AIRLOCK_S_URL/urllib", headers={"Authorization": "Bearer " + os.environ["AIRLOCK_DEMO_TOKEN"]})
try:
    print(urllib.request.build_opener(Refuse).open(request).status)
except urllib.error.HTTPError as error:
    print(f"{error.code} refused: a redirect, which a request that carries a credential does not follow" if 300 <= error.code < 400 else error.code)' 2>&1 | tail -n 1)"
say "requests=\$($(printf %q "$AIRLOCK_BOTO3_PYTHON") -c 'import os, requests
print(requests.get("$AIRLOCK_S_URL/requests", headers={"Authorization": "Bearer " + os.environ["AIRLOCK_DEMO_TOKEN"]}).status_code)' 2>&1 | tail -n 1)"
say "go=\$($(printf %q "$STANDS_BIN") probe-bound)"
EOF
}

check_k7() {
	expect "each call went through the proxy port and the broker swapped the fake value into the header that the consumer uses"
	expect "each real service refused the fake value"
	expect "a gRPC client reaches its service through the proxy in HTTP/2, and the service refuses the fake value"
	expect "the gh consumer's own call is refused the fake value by GitHub"
	expect "S got the fake value in each client's call"
	expect "the command's exit status is 3, and the CLI's stderr has the line agent-secrets: NAME from …"
	expect "the negative control, the same runs with a CLI built without the change, shows no call through the proxy port"

	K7_GH_DIR=""
	if [ -n "${LEGION_GH_PATH:-}" ] && [ -x "${LEGION_GH_PATH:-}" ]; then
		K7_GH_DIR="$(dirname "$LEGION_GH_PATH")"
	fi

	k6_clients
	start_stack
	stack_facts
	k7_dotfiles
	observe "the consumers, fetched from sjawhar/dotfiles at main: $K7_FETCHED"
	K7_CONSUMER_WORK_DIR="$WORK_DIR/k7" \
		k7_consumer_add_fixtures
	k7_broker
	observe "this check's own broker is the stack's first broker's environment with its profiles file, its ports, its proxy's URL and its public URL changed: api $K7_API_URL, proxy $K7_PROXY_URL (a front over the broker's own proxy port), names $(jq -c '[.profiles[].name]' "$WORK_DIR/k7/profiles.json"), profile generation $(jq -c '.generation' "$WORK_DIR/k7/profiles.json") after the stack's $(jq -c '.generation // 0' "$AIRLOCK_PROFILES_FILE")"

	K7_CONSUMER_WORK_DIR="$WORK_DIR/k7" \
		k7_consumer_write_pulumi
	k7_steps

	local s_before
	s_before="$(records_count s)"
	AGENT_SECRETS_URL="$K7_API_URL" agent-secrets \
		SLACK_BOT_TOKEN GITHUB_ADMIN_PAT TAILSCALE_API_KEY "$AIRLOCK_GCLOUD_SECRET" \
		"$AIRLOCK_GWS_READ_SECRET" "$AIRLOCK_GWS_ADMIN_SECRET" AIRLOCK_DEMO_TOKEN \
		--ttl 30m -- bash "$WORK_DIR/k7/steps.sh" >"$WORK_DIR/k7/cli.out" 2>"$WORK_DIR/k7/cli.err"
	declare -A K7
	local key value
	while IFS='=' read -r key value; do K7["$key"]="$value"; done <"$WORK_DIR/k7/out"

	local recs clients=0 with_value=0 client demo_value
	recs="$(records s | jq --argjson n "$s_before" '.[$n:]')"
	demo_value="$(stored_value "${STACK_SECRETS_PREFIX}airlock-demo-token")"
	for client in curl wget node bun urllib requests go; do
		clients=$((clients + 1))
		if [ "$(printf '%s' "$recs" | jq --arg p "/$client" --arg v "$demo_value" '[.[] | select(.path == $p) | .header.Authorization // [] | .[] | select(contains($v))] | length')" -ge 1 ]; then
			with_value=$((with_value + 1))
		fi
	done

	observe "the command's inherited NO_PROXY was ${K7[no_proxy]-} — the pod's own NO_PROXY is '*', which the CLI had to drop — and its proxy was ${K7[https_proxy]-}"
	observe "slack.com/api/auth.test under bun: ${K7[slack]-}"
	observe "gh api user under agent-secrets for GITHUB_ADMIN_PAT: ${K7[gh]-}"
	observe "pulumi preview with the Tailscale provider calling tailscale:getDevices: ${K7[pulumi]-}"
	observe "pulumi stack init with a gcpkms secrets provider, Cloud KMS over gRPC: ${K7[kms]-}"
	observe "gcloud projects list with the operator's gcloud login as its access token file, in a throwaway CLOUDSDK_CONFIG: ${K7[gcloud]-}"
	observe "the gws operator read tier (${K7[gws_tier]-}) answered: ${K7[gws]-}"
	observe "the google-workspace skill's Bearer call to admin.googleapis.com answered: ${K7[admin]-}"
	observe "git push --dry-run through a credential helper answering the placeholder: ${K7[git]-}"
	observe "the plain clients to S: curl ${K7[curl]-}, wget ${K7[wget]-}, node ${K7[node]-}, bun ${K7[bun]-}, python urllib ${K7[urllib]-}, python requests ${K7[requests]-}, Go ${K7[go]-}"
	observe "S recorded the fake value (by SHA-256 and length, $(shape "$demo_value")) in $with_value of the $clients plain clients' calls"

	local refused=0 refusals=""
	k7_refused() {
		if grep -qiE '401|403|not_authed|invalid_auth|unauthor|unauthenticated|forbid|refus|denied|Bad credentials|permission|authentication failed|invalid username or token|CREDENTIALS_MISSING|ACCESS_TOKEN_TYPE' <<<"$2"; then
			refused=$((refused + 1))
			refusals="$refusals; $1 refused it"
		else
			refusals="$refusals; $1 did NOT refuse it: $2"
		fi
	}
	k7_refused slack "${K7[slack]-}"
	k7_refused tailscale "${K7[pulumi]-}"
	k7_refused gcloud "${K7[gcloud]-}"
	k7_refused gws "${K7[gws]-}"
	k7_refused admin "${K7[admin]-}"
	k7_refused git "${K7[git]-}"
	k7_refused kms "${K7[kms]-}"
	observe "what each real service answered the fake value${refusals}"
	observe "the gh consumer: $(printf '%s' "${K7[gh]-}" | head -c 300)"

	local calls logged swapped
	calls="$(bound_call_lines "$WORK_DIR/k7/broker.log")"
	logged="$(jq -s length <<<"$calls")"
	swapped="$(jq -s '[.[] | select(.message == "airlock proxy: a call to a bound host" and .allowed == true)] | length' <<<"$calls")"
	observe "this check's broker logged $logged calls to a bound host, $swapped of them allowed; the last three:"
	observe "$(printf '%s' "$calls" | tail -n 3 | sed 's/^/    /')"
	judge "$([ "$logged" -ge 10 ] && [ "$swapped" = "$logged" ] && echo 0 || echo 1)" \
		"each call went through the proxy port and the broker swapped the fake value into the header that the consumer uses" \
		"$logged calls to a bound host were logged by the proxy, $swapped of them allowed and so swapped"
	judge "$([ "$refused" = 7 ] && echo 0 || echo 1)" \
		"each real service refused the fake value" "$refused of the 7 consumers that can run in this pod refused it${refusals}"
	local kms_calls
	kms_calls="$(jq -s '[.[] | select(.host == "cloudkms.googleapis.com")] | length' <<<"$calls")"
	judge "$(grep -qi 'unauthenticated' <<<"${K7[kms]-}" && ! grep -qi 'application protocol' <<<"${K7[kms]-}" && [ "$kms_calls" -ge 1 ] && echo 0 || echo 1)" \
		"a gRPC client reaches its service through the proxy in HTTP/2, and the service refuses the fake value" \
		"Pulumi's gcpkms secrets manager said '$(printf '%s' "${K7[kms]-}" | head -c 300)', and the proxy logged $kms_calls calls to cloudkms.googleapis.com"
	if [ -z "$K7_GH_DIR" ]; then
		fail "the gh consumer's own call is refused the fake value by GitHub — this step did not run: LEGION_GH_PATH is unset or names no runnable file in this pod, and it names the only real GitHub CLI here. The step's command is \`agent-secrets GITHUB_ADMIN_PAT --reason … -- sh -c 'GH_TOKEN=\$GITHUB_ADMIN_PAT exec gh …'\`, and the other gh on PATH is Legion's wrapper, which refuses a call whose GH_TOKEN is set and refuses to run at all when another gh is ahead of it, so running the step against the wrapper would prove nothing about the airlock. Set LEGION_GH_PATH to the real CLI and run this check again."
	else
		judge "$(grep -qiE '401|403|Bad credentials|unauthor' <<<"${K7[gh]-}" && echo 0 || echo 1)" \
			"the gh consumer's own call is refused the fake value by GitHub" \
			"the real GitHub CLI ($LEGION_GH_PATH, first on PATH for that one step) sent the fake admin token to api.github.com through the proxy and GitHub answered: $(printf '%s' "${K7[gh]-}" | head -c 200)"
	fi
	judge "$([ "$with_value" = "$clients" ] && echo 0 || echo 1)" \
		"S got the fake value in each client's call" \
		"$with_value of $clients clients' calls carried it, compared by SHA-256 and length"

	local three_status three_err
	AGENT_SECRETS_URL="$K7_API_URL" agent-secrets GITHUB_ADMIN_PAT --ttl 5m -- sh -c 'exit 3' >/dev/null 2>"$WORK_DIR/k7/three.err"
	three_status=$?
	three_err="$(tr '\n' ' ' <"$WORK_DIR/k7/three.err")"
	observe "a command that exits 3 under the CLI left exit $three_status, and the CLI's stderr said: $three_err"
	judge "$([ "$three_status" = 3 ] && contains "agent-secrets: GITHUB_ADMIN_PAT from " "$three_err" && echo 0 || echo 1)" \
		"the command's exit status is 3, and the CLI's stderr has the line agent-secrets: NAME from …" \
		"it exited $three_status and said '$three_err'"

	local old_cli_ok=0
	fetch_old_cli || old_cli_ok=1
	local before_control after_control old_out old_status
	before_control="$(bound_call_lines "$WORK_DIR/k7/broker.log" | wc -l)"
	old_out="$(AGENT_SECRETS_URL="$K7_API_URL" "$OLD_CLI" GITHUB_ADMIN_PAT -- sh -c 'curl -sS -o /dev/null -w %{http_code} https://api.github.com/user' 2>&1)"
	old_status=$?
	after_control="$(bound_call_lines "$WORK_DIR/k7/broker.log" | wc -l)"
	control "the agent-secrets of $OLD_CLI_TAG, the release before the airlock and so the CLI without this change, exited $old_status saying '$(printf '%s' "$old_out" | tail -n 1)'"
	control "the proxy logged $((after_control - before_control)) further calls to a bound host while it ran"
	judge "$([ "$old_cli_ok" = 0 ] && [ "$((after_control - before_control))" = 0 ] && echo 0 || echo 1)" \
		"negative control: with a CLI built without the change no call goes through the proxy port" \
		"${OLD_CLI_WHY:+$OLD_CLI_WHY; }$((after_control - before_control)) calls to a bound host were logged while the agent-secrets of $OLD_CLI_TAG ran, which exited $old_status"

	stop_stack
}


k8_start_broker() {
	local log="$WORK_DIR/k8-broker-$2.log"
	broker_env \
		BROKER_PUBLIC_URL="http://127.0.0.1:0" \
		BROKER_LISTEN_ADDR="127.0.0.1:0" \
		BROKER_PROFILES_FILE="$1" \
		BROKER_AIRLOCK_LISTEN_ADDR="127.0.0.1:0" \
		BROKER_METRICS_LISTEN_ADDR="127.0.0.1:0"
	( with_broker_env timeout 25 "$BROKER_BIN" ) >"$log" 2>&1
	local status=$?
	K8_WHY="$(grep -m1 'fatal' "$log" | tr '\n' ' ')"
	[ "$status" -ne 0 ] && [ -n "$K8_WHY" ] && contains "$1" "$K8_WHY"
}

k8_copies() {
	local head="$1" d="$2" next=' | .generation = ((.generation // 0) + 1)'
	jq '(.kinds[] | select(.name == "stest") | .hosts) = []'"$next" "$head" >"$d/no-host.json"
	jq '(.kinds[] | select(.name == "stest") | .hosts) += ["extra.airlock.test"]'"$next" "$head" >"$d/new-host.json"
	jq '(.kinds[] | select(.name == "scoped") | .headers) += ["x-extra"]'"$next" "$head" >"$d/new-header.json"
	jq '(.kinds[] | select(.name == "stest") | .variables) = ["STEST_TOKEN"]'"$next" "$head" >"$d/new-variable.json"
	jq '(.kinds[] | select(.name == "scoped") | .allow) += [{"method": "GET", "pathPrefix": "/other"}]'"$next" "$head" >"$d/kind-allow-row.json"
	jq '(.profiles[] | select(.name == "AIRLOCK_ANTHROPIC_NARROWED") | .allow) += [{"method": "GET", "pathPrefix": "/v1/organizations/workspaces"}]'"$next" "$head" >"$d/profile-allow-row.json"
	jq '.kinds |= map(select(.name != "aws"))'"$next" "$head" >"$d/removed-kind.json"
	jq '(.kinds[] | select(.name == "stest")) += {"secrets": ["AIRLOCK_DEMO_TOKEN"]}'"$next" "$head" >"$d/names-secret.json"
	printf '{"kinds": [{"name": "a", "hosts": ["a.airlock.test"], "ways": ["swap"]},], "profiles": []}' >"$d/malformed.json"
	printf '%s\n' "no-host fail" "new-host pass" "new-header pass" "new-variable pass" "fields unknown" \
		"kind-allow-row pass" "profile-allow-row pass" "removed-kind leaves" "names-secret fail" "malformed fail" >"$d/copies"
}

k8_settings_json() {
	local name entry value
	while IFS= read -r name; do
		[ -n "$name" ] || continue
		value=""
		for entry in "${BROKER_ENV[@]}"; do
			[[ "$entry" == "$name="* ]] && value="${entry#"$name="}"
		done
		printf '%s\0%s\0' "$name" "$value"
	done <"$1" | jq -Rs 'split("\u0000") | .[:-1] as $f | [range(0; $f | length; 2) | {key: $f[.], value: $f[. + 1]}] | from_entries'
}

k8_descriptor() {
	local status=0 said digest=""
	said="$("$BROKER_BIN" policy-config descriptor --settings-json "$1" 2>&1 >"$2")" || status=$?
	said="$(printf '%s' "$said" | tail -n 1)"
	[ "$status" -ne 0 ] || digest="$(jq -er '.digest | strings' "$2" 2>/dev/null)" || digest=""
	observe "the stack broker's policy configuration, policy-config descriptor's digest of its settings: ${digest:-none}"
	if [ -n "$digest" ]; then
		return 0
	fi
	fail "the stack broker's settings give the descriptor every copy's run compares — policy-config descriptor exited $status${said:+ saying '$said'}, and its descriptor holds no digest"
	return 1
}

k8_names() {
	case "$1" in
	no-host) printf '%s\n' 'stest' 'no host' ;;
	new-host) printf '%s\n' 'kind "stest"' 'extra.airlock.test' ;;
	new-header) printf '%s\n' 'kind "scoped"' 'x-extra' ;;
	new-variable) printf '%s\n' 'kind "stest"' 'STEST_TOKEN' ;;
	kind-allow-row) printf '%s\n' 'kind "scoped"' 'GET /other' ;;
	profile-allow-row) printf '%s\n' 'profile "AIRLOCK_ANTHROPIC_NARROWED"' 'GET /v1/organizations/workspaces' ;;
	removed-kind) printf '%s\n' 'kind "aws"' 'removed' ;;
	names-secret) printf '%s\n' 'secrets' ;;
	esac
}

k8_named() {
	local want
	if [ "$1" = malformed ]; then
		grep -qE '(byte|offset|line|column|character) [0-9]+' <<<"$2"
		return
	fi
	while IFS= read -r want; do
		[ -n "$want" ] || continue
		contains "$want" "$2" || return 1
	done < <(k8_names "$1")
}

k8_some_answer_lacks() {
	grep -qv -- "$2" < <(printf '%s' "$1" | tr ';' '\n')
}

k8_untagged() {
	jq --arg k "$2" 'map(if .annotations.proxy == $k then .annotations |= del(.proxy) else . end)' "$1"
}

k8_reread() {
	local addr proof body code
	K8_ANSWERS=""
	for addr in "${BROKER_API_ADDRS[@]}"; do
		proof="$(agent-secrets sign --method POST --url "$AGENT_SECRETS_URL/v1/secrets/$1/reread")" || { K8_ANSWERS="$K8_ANSWERS; unsigned"; continue; }
		code="$(curl -sS -o "$WORK_DIR/k8-reread.json" -w '%{http_code}' -X POST -H "Proof: $proof" "http://$addr/v1/secrets/$1/reread" 2>/dev/null)"
		body="$(jq -r '"served=\(.served) reason=\(.reason // "")"' "$WORK_DIR/k8-reread.json" 2>/dev/null)"
		K8_ANSWERS="${K8_ANSWERS:+$K8_ANSWERS; }$code $body"
	done
}

check_k8() {
	expect "the copy with a kind that has no host and the copy that names a secret each fail with an error that names the kind or the field"
	expect "the malformed copy fails with the position of the parse error"
	expect "the local broker refuses to start on each failing copy"
	expect "the copies with a new host, a new header, a new variable, changed fields and new allow rows pass and list what they add, of the kind or of the profile (changed fields: the named-fields slice's, not judged here)"
	expect "the copy without a kind passes and lists the kind leaving the airlock, once no secret carries that kind's proxy tag; while one does, the rules test refuses the copy and names that secret, which would otherwise leave the proxy"
	expect "the policy load refuses the judge tag of 1800 seconds and names the key"
	expect "the negative control: on the head's file the test passes and lists no change, and the same policy load with a judge tag of 900 seconds refuses nothing"

	start_stack
	stack_facts
	local d="$WORK_DIR/k8"
	mkdir -p "$d"
	cp "$AIRLOCK_PROFILES_FILE" "$d/head.json"
	k8_copies "$d/head.json" "$d"
	k47_secrets_json "$AIRLOCK_MEMORY_SECRETS_FILE" >"$d/secrets.json"
	k8_untagged "$d/secrets.json" aws >"$d/secrets-aws-untagged.json"
	local aws_tagged
	aws_tagged="$(jq -r '[.[] | select(.annotations.proxy == "aws") | .name] | length' "$d/secrets.json")"
	"$BROKER_BIN" policy-config settings >"$d/policy-settings.txt"
	broker_env
	k8_settings_json "$d/policy-settings.txt" >"$d/policy-settings.json"
	k8_descriptor "$d/policy-settings.json" "$d/descriptor.json" || {
		stop_stack
		return
	}
	local configs=(--config "$d/descriptor.json" --against-config "$d/descriptor.json")

	local label want status out failing=()
	while read -r label want <&3; do
		if [ "$want" = unknown ]; then
			unknown "the $label copy: a kind's fields are the named-fields slice's (s-fields), which this head does not build, so the copy was not run"
			continue
		fi
		out="$("$BROKER_BIN" profiles check "$d/$label.json" --against "$d/head.json" --secrets-json "$d/secrets.json" "${configs[@]}" 2>&1)"
		status=$?
		observe "$label: exit $status; $(printf '%s' "$out" | grep -vE '^profiles check: (compared against|.* is valid:|generation |policy configuration)' | head -n 4 | tr '\n' ' ')"
		case "$want" in
		fail)
			failing+=("$label")
			judge "$([ "$status" -ne 0 ] && k8_named "$label" "$out" && echo 0 || echo 1)" \
				"the $label copy fails with an error that names $([ "$label" = malformed ] && echo "the position of the parse error" || k8_names "$label" | tr '\n' ' ')" \
				"it exited $status saying '$(printf '%s' "$out" | tail -n 1)'"
			;;
		pass)
			judge "$([ "$status" = 0 ] && k8_named "$label" "$out" && echo 0 || echo 1)" \
				"the $label copy passes and lists what it changes ($(k8_names "$label" | tr '\n' ' '))" \
				"it exited $status; its lines naming the change: $(printf '%s' "$out" | grep -F "$(k8_names "$label" | tail -n 1)" | head -n 2 | tr '\n' ' ')"
			;;
		leaves)
			judge "$([ "$aws_tagged" -ge 1 ] 2>/dev/null && [ "$status" = 1 ] && contains "proxy-kind-unknown" "$out" && grep -qiE 'airlock[-_]aws[-_]key' <<<"$out" && echo 0 || echo 1)" \
				"the $label copy, while a secret carries the aws kind's proxy tag, is refused, naming that secret and proxy-kind-unknown" \
				"$aws_tagged secret(s) in the store list carry proxy=aws; it exited $status saying '$(printf '%s' "$out" | grep -iE 'proxy-kind-unknown|leaving' | head -n 2 | tr '\n' ' ')'"
			out="$("$BROKER_BIN" profiles check "$d/$label.json" --against "$d/head.json" --secrets-json "$d/secrets-aws-untagged.json" "${configs[@]}" 2>&1)"
			status=$?
			observe "$label, with the aws kind's secrets untagged: exit $status; $(printf '%s' "$out" | grep -F 'kind "aws"' | head -n 2 | tr '\n' ' ')"
			judge "$([ "$status" = 0 ] && k8_named "$label" "$out" && echo 0 || echo 1)" \
				"the $label copy, once no secret carries that kind's proxy tag, passes and lists the kind leaving the airlock ($(k8_names "$label" | tr '\n' ' '))" \
				"it exited $status; its lines naming the change: $(printf '%s' "$out" | grep -F 'kind "aws"' | head -n 2 | tr '\n' ' ')"
			;;
		esac
	done 3<"$d/copies"

	local refusals=0 why=""
	for label in "${failing[@]}"; do
		if k8_start_broker "$d/$label.json" "$label"; then
			refusals=$((refusals + 1))
			why="$why; $label: $K8_WHY"
		else
			why="$why; $label: the broker did not refuse to start for this file"
		fi
	done
	observe "a local broker on each failing copy${why}"
	judge "$([ "${#failing[@]}" -gt 0 ] && [ "$refusals" = "${#failing[@]}" ] && echo 0 || echo 1)" \
		"the local broker refuses to start on each failing copy" "$refusals of ${#failing[@]} refused, naming the file"

	out="$("$BROKER_BIN" profiles check "$d/head.json" --against "$d/head.json" --secrets-json "$d/secrets.json" "${configs[@]}" 2>&1)"
	status=$?
	control "the head's file against itself exited $status saying: $(printf '%s' "$out" | tail -n 1)"
	judge "$([ "$status" = 0 ] && contains "nothing changed" "$out" && echo 0 || echo 1)" \
		"negative control: on the head's file the test passes and lists no change" \
		"it exited $status and said '$(printf '%s' "$out" | tail -n 1)'"

	local name="AIRLOCK_K8_TOKEN" suffix="airlock-k8-token" over_answers over_line ok=0
	add_fake_secret "${STACK_SECRETS_PREFIX}$suffix" "$(jq -nc --arg o "$AIRLOCK_APPROVER" '{owner: $o, tier: "human", judge: "1800"}')" "the-k8-test-value"
	k8_reread "$name"
	over_answers="$K8_ANSWERS"
	over_line="$(jq -Rc --arg s "$suffix" 'fromjson? | objects | select(.message == "agent secret policy refused" and ((.name // "") | endswith($s)))' "$AIRLOCK_DIR"/broker*.log 2>/dev/null | tail -n 1)"
	observe "a key with a judge tag of 1800 seconds, after a reread: the brokers answered [$over_answers]; the broker's log: ${over_line:-no refusal line for it}"
	case "$over_answers" in "" | *unsigned* | *served=true*) ok=1 ;; esac
	k8_some_answer_lacks "$over_answers" 'reason=judge-out-of-range' && ok=1
	judge "$([ "$ok" = 0 ] && contains '"reason":"judge-out-of-range"' "$over_line" && contains "$suffix" "$over_line" && echo 0 || echo 1)" \
		"the policy load refuses the judge tag of 1800 seconds and names the key" \
		"rereads [$over_answers]; log line ${over_line:-none}"

	set_fake_tags "${STACK_SECRETS_PREFIX}$suffix" "$(jq -nc --arg o "$AIRLOCK_APPROVER" '{owner: $o, tier: "human", judge: "900"}')"
	k8_reread "$name"
	ok=0
	case "$K8_ANSWERS" in "" | *unsigned* | *served=false*) ok=1 ;; esac
	k8_some_answer_lacks "$K8_ANSWERS" 'served=true' && ok=1
	control "the same key retagged with a judge of 900 seconds, after a reread: the brokers answered [$K8_ANSWERS]"
	judge "$ok" "negative control: the same policy load with a judge tag of 900 seconds refuses nothing" \
		"rereads [$K8_ANSWERS], where at 1800 they answered [$over_answers]"

	stop_stack
}


k9_cpu() {
	awk -v ticks="$(getconf CLK_TCK)" '{ sub(/^[0-9]+ \(.*\) /, ""); print ($12 + $13) / ticks }' "/proc/$1/stat" 2>/dev/null || echo 0
}

k9_sample_rss() {
	local file="$1" pid
	shift
	while :; do
		for pid in "$@"; do
			awk -v p="$pid" '/^VmRSS:/ { print p, $2 }' "/proc/$pid/status" 2>/dev/null >>"$file"
		done
		sleep 2
	done
}

k9_peak_kb() {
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

	export GOMAXPROCS=1
	start_stack
	stack_facts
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

	"$STANDS_BIN" load tunnel --listen 127.0.0.1:0 --to 127.0.0.2:443 >"$WORK_DIR/k9/tunnel.addr" 2>"$WORK_DIR/k9/tunnel.log" &
	local tunnel_pid=$! plain
	HELPER_PIDS+=("$tunnel_pid")
	await "k9's plain tunnel" "$WORK_DIR/k9/tunnel.addr" '^127\.0\.0\.1:[1-9][0-9]*$' "$tunnel_pid" "$WORK_DIR/k9/tunnel.log"
	plain="$(head -n 1 "$WORK_DIR/k9/tunnel.addr" 2>/dev/null)"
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

	echo "airlock-check: k9 is uploading 50 MiB, waiting out a 90-second gap and cloning..." >&2
	"$STANDS_BIN" load upload --proxy-file <(printf '%s\n' "$proxy") --host s.airlock.test --ca "$AIRLOCK_CA_CERT_FILE" \
		--header-file <(printf '%s\n' "$PLACEHOLDER") --size $((50 * 1024 * 1024)) --out "$WORK_DIR/k9/upload.json" >/dev/null 2>&1
	"$STANDS_BIN" load gap --proxy-file <(printf '%s\n' "$proxy") --host s.airlock.test --ca "$AIRLOCK_CA_CERT_FILE" \
		--header-file <(printf '%s\n' "$PLACEHOLDER") --gap 90 --out "$WORK_DIR/k9/gap.json" >/dev/null 2>&1
	local s_mark
	s_mark="$(records_count s)"
	"$STANDS_BIN" load upgrade --proxy-file <(printf '%s\n' "$proxy") --host s.airlock.test --ca "$AIRLOCK_CA_CERT_FILE" \
		--header-file <(printf '%s\n' "$PLACEHOLDER") --out "$WORK_DIR/k9/upgrade.json" >/dev/null 2>&1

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

	local stopped="${pids[-1]}" after_stop
	"$STANDS_BIN" load gap --proxy-file <(proxy_for "${BROKER_PROXY_ADDRS[-1]}") \
		--host s.airlock.test --ca "$AIRLOCK_CA_CERT_FILE" --header-file <(printf '%s\n' "$PLACEHOLDER") --gap 8 \
		--out "$WORK_DIR/k9/stopped.json" >/dev/null 2>&1 &
	local gap_pid=$!
	sleep 3
	kill "$stopped" 2>/dev/null || true
	wait "$gap_pid" 2>/dev/null || true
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


fuzz_workers() {
	local workers status=0
	workers="$(go -C "$ENVOY_DIR/../../tools" run ./models/cmd/models cpus 2>"$WORK_DIR/cpus.log")" || status=$?
	if [ "$status" != 0 ] || ! [[ "$workers" =~ ^[1-9][0-9]*$ ]]; then
		printf 'models cpus exited %s and printed %q, so no fuzz ran: %s\n' "$status" "$workers" "$(tail -n 1 "$WORK_DIR/cpus.log" 2>/dev/null)"
		return 1
	fi
	printf '%s\n' "$workers"
}

check_k15() {
	local theorems count
	theorems="$(sed -n 's/^#print axioms  *//p' "$LEAN_DIR/Axioms.lean")"
	count="$(printf '%s\n' "$theorems" | grep -c .)"
	if [ "$count" = 0 ]; then
		echo "airlock-check: $LEAN_DIR/Axioms.lean names no theorem, so k15 has nothing to print or count" >&2
		exit 1
	fi

	expect "the Lean model builds on the head"
	expect "its $count theorems are there and are printed with their statements"
	expect "they depend on no sorry and on no axiom outside propext, Classical.choice and Quot.sound"
	expect "the comparison fuzz test passes for ten minutes"
	expect "the negative control, the ten mutants this check names, is caught: the five Go mutants of verification k15 (go-extra-header, go-no-host-check, go-hostless-entry, go-carries-value, go-cipher-repository-forwarded) and its two model mutants (lean-all-headers, lean-carries-value), and the kinds slice's three (lean-no-widen, go-no-widen, go-override-kind-allow-only); each Go mutant fails the comparison and each model mutant fails lake build or that same comparison"

	if ! command -v lake >/dev/null 2>&1; then
		echo "airlock-check: k15 needs lake from the Lean toolchain; set ELAN_HOME and PATH" >&2
		exit 1
	fi

	local build_log="$WORK_DIR/lake-build.log"
	echo "airlock-check: building the Lean model..." >&2
	(cd "$LEAN_DIR" && lake build) >"$build_log" 2>&1
	local build_status=$?
	local model="$LEAN_DIR/.lake/build/bin/airlock-model"
	observe "lake build exited $build_status: $(tail -n 1 "$build_log")"
	judge "$([ "$build_status" = 0 ] && [ -x "$model" ] && echo 0 || echo 1)" \
		"the model builds" "lake build exited $build_status and wrote $model"

	{
		echo "import Airlock"
		printf '%s\n' "$theorems" | sed 's/^/#check @/'
	} >"$WORK_DIR/Statements.lean"
	(cd "$LEAN_DIR" && lake env lean "$WORK_DIR/Statements.lean") >"$WORK_DIR/statements.txt" 2>&1
	local statements_status=$?
	local bad
	bad="$(bash "$SCRIPT_DIR/airlock-lean-axioms.sh" "$LEAN_DIR" --axioms-file "$WORK_DIR/axioms.txt" 2>&1 >/dev/null)"
	local axioms_status=$?
	echo
	echo "the model's theorem statements:"
	sed 's/^/  /' "$WORK_DIR/statements.txt"
	echo
	echo "the theorems' axioms:"
	sed 's/^/  /' "$WORK_DIR/axioms.txt"
	observe "lake env lean printed the $count theorem statements (exit $statements_status) and scripts/airlock-lean-axioms.sh read their axioms (exit $axioms_status); both are above this block"
	local printed
	printed="$(grep -cE '^@?Airlock\.' "$WORK_DIR/statements.txt")"
	judge "$([ "$statements_status" = 0 ] && [ "$printed" = "$count" ] && echo 0 || echo 1)" \
		"its $count theorems are there and are printed with their statements" \
		"$printed of the $count theorems Axioms.lean names type-checked and printed"

	observe "the axioms each theorem rests on: $(tr '\n' ' ' <"$WORK_DIR/axioms.txt")"
	judge "$axioms_status" \
		"the theorems depend on no sorry and on no axiom outside the three Lean admits" \
		"${bad:-every one of the $count rests on propext, Classical.choice and Quot.sound alone, and none on sorryAx}"

	echo "airlock-check: fuzzing the Go airlock against the model for ten minutes..." >&2
	(cd "$ENVOY_DIR" && AIRLOCK_MODEL="$model" go test -run FuzzAirlock ./internal/cipher/proxyrules/) >"$WORK_DIR/seed-corpus.log" 2>&1
	local seed_status=$?
	local workers fuzz_status=1 fuzzed
	if workers="$(fuzz_workers)"; then
		(cd "$ENVOY_DIR" && AIRLOCK_MODEL="$model" GOMAXPROCS="$workers" go test -fuzz FuzzAirlock -fuzztime=600s -parallel "$workers" -run FuzzAirlock ./internal/cipher/proxyrules/) >"$WORK_DIR/fuzz.log" 2>&1
		fuzz_status=$?
		fuzzed="-fuzztime=600s with $workers workers exited $fuzz_status"
	else
		fuzzed="$workers"
		printf '%s\n' "$workers" >"$WORK_DIR/fuzz.log"
	fi
	observe "the seed corpus comparison exited $seed_status: $(tail -n 2 "$WORK_DIR/seed-corpus.log" | tr '\n' ' ')"
	observe "ten minutes of fuzzing: $fuzzed: $(grep -E '^(ok|FAIL|--- FAIL|fuzz:)' "$WORK_DIR/fuzz.log" | tail -n 3 | tr '\n' ' ')"
	judge "$([ "$seed_status" = 0 ] && [ "$fuzz_status" = 0 ] && echo 0 || echo 1)" \
		"the comparison fuzz test passes for ten minutes" \
		"the seed corpus exited $seed_status and $fuzzed"

	echo "airlock-check: running the mutants..." >&2
	local k15_mutants=(go-extra-header go-no-host-check go-hostless-entry go-carries-value go-cipher-repository-forwarded
		lean-all-headers lean-carries-value lean-no-widen go-no-widen go-override-kind-allow-only)
	(cd "$ENVOY_DIR" && AIRLOCK_MODEL="$model" bash "$SCRIPT_DIR/airlock-mutants.sh" "${k15_mutants[@]}") >"$WORK_DIR/mutants.log" 2>&1
	local mutants_status=$?
	echo
	echo "the mutants:"
	grep -E '^(PASS|FAIL|UNKNOWN):' "$WORK_DIR/mutants.log" | sed 's/^/  /'
	local caught named missing="" others
	caught=$(grep -cE '^PASS:' "$WORK_DIR/mutants.log" || true)
	for named in "${k15_mutants[@]}"; do
		grep -qE "^PASS: $named( |$)" "$WORK_DIR/mutants.log" || missing="$missing $named"
	done
	others="$(grep -E '^(PASS|FAIL|UNKNOWN|SKIPPED): ' "$WORK_DIR/mutants.log" | awk '$2 ~ /^[a-z]+-[a-z-]+$/ {print $2}' | grep -vxF -f <(printf '%s\n' "${k15_mutants[@]}") | tr '\n' ' ' || true)"
	control "scripts/airlock-mutants.sh ran the ten named and exited $mutants_status: $caught caught; $(grep -E '^UNKNOWN: [0-9]' "$WORK_DIR/mutants.log" || echo 'every one ran')"
	control "$(grep -E '^(PASS|FAIL|UNKNOWN):' "$WORK_DIR/mutants.log" | tr '\n' ' ')"
	judge "$([ "$mutants_status" = 0 ] && [ -z "$missing" ] && [ "$caught" = "${#k15_mutants[@]}" ] && [ -z "$others" ] && echo 0 || echo 1)" \
		"negative control: each of the ten mutants is caught, and no other mutant ran" \
		"airlock-mutants.sh exited $mutants_status$(case "$mutants_status" in 0) ;; 3) echo ' (UNKNOWN: a mutant did not run)' ;; *) echo ' (a mutant was not caught, or a name has no patch)' ;; esac) with $caught of ${#k15_mutants[@]} caught${missing:+; not caught or not run:$missing}${others:+; other mutants that ran: $others}"
}


K47_KIND_WANT='hosts=api.anthropic.com headers=authorization allow=GET /v1/organizations/,POST /v1/organizations/,DELETE /v1/organizations/ ways=mint variables=ANTHROPIC_ADMIN_TOKEN max_grant=1h'

k47_kind() {
	jq -r '[.kinds[]? | select(.name == "anthropic")][0] // empty
		| "hosts=\(.hosts // [] | join(",")) headers=\(.headers // ["authorization"] | map(ascii_downcase) | join(",")) allow=\(.allow // [] | map("\(.method) \(.pathPrefix)") | join(",")) ways=\(.ways // [] | join(",")) variables=\(.variables // [] | join(",")) max_grant=\(.max_grant // "")"' "$1" 2>/dev/null
}

k47_lines() {
	jq -Rrs --arg n "$1" '
		[split("\n")[] | fromjson? | select(type == "object")] as $all
		| [$all[] | select(.message == "airlock proxy: a call to a bound host" and .secret == $n and .host == "api.anthropic.com")] as $calls
		| [$all[] | select(.message == "broker: answer refused" and .caller_class == "airlock" and .host == "api.anthropic.com" and ((.secrets // []) | index($n)) != null)] as $refused
		| [$all[] | select(.message == "broker: a token was minted for a call" and .secret == $n)] as $mints
		| "lines=\(($calls + $refused) | length) allowed=\([$calls[] | select(.allowed == true)] | length) allowed_mint=\([$calls[] | select(.allowed == true and .way == "mint")] | length) refused=\($refused | length) refused_rule=\([$refused[] | select((.reason // "") | test("not allowed by"))] | length) refused_methods=\([$refused[] | "\(.method) \(.path)"] | join(",")) mints=\($mints | length) mints_hashed=\([$mints[] | select((.sha256 // "") | test("^[0-9a-f]{64}$"))] | length) mint_hashes=\([$mints[] | .sha256 // ""] | join(",")) grants=\([$calls[] | .grant // ""] | unique | join(","))"'
}

k47_api() {
	jq -rn --slurpfile recs "$1" --slurpfile toks "$2" --arg s "$3" '
		([$toks[0][]? | select(.service_account_id == $s) | .access_token]) as $mine
		| ($recs[0] // []) as $r
		| [$r[] | select((.method + " " + .path) as $m | ["GET /v1/organizations/workspaces", "POST /v1/organizations/workspaces", "DELETE /v1/organizations/workspaces/w1"] | index($m) != null)] as $allowed
		| [$allowed[] | ((.header.Authorization // [])[0] // "") | ltrimstr("Bearer ")] as $auth
		| "records=\($r | length) allowed=\($allowed | length) allowed_methods=\([$allowed[] | .method] | join(",")) refused_reached=\([$r[] | select(.path == "/v1/oauth/token" or .path == "/v1/messages" or .method == "PUT")] | length) token_ok=\([$auth[] | select(. as $a | $mine | index($a) != null)] | length) distinct=\($auth | unique | length) placeholders=\([$r[] | tostring | select(test("agent-secrets-placeholder-"))] | length)"'
}

k47_exchanges() {
	jq -rn --slurpfile recs "$1" --slurpfile ids "$2" --arg acct "$3" --arg s "$4" --arg org "$5" --arg rule "$6" --arg ws "$7" '
		([$ids[0][]? | select(.account == $acct and .audience == "https://api.anthropic.com") | .token]) as $theirs
		| [($recs[0] // [])[] | .body | fromjson? | select(type == "object" and .service_account_id == $s)] as $mine
		| "exchanges=\($mine | length) matching=\([$mine[] | select(.organization_id == $org and .federation_rule_id == $rule and .workspace_id == $ws and (.assertion as $a | $theirs | index($a)) != null)] | length) identity_tokens=\($theirs | length) other_audiences=\([$ids[0][]? | select(.account == $acct and .audience != "https://api.anthropic.com")] | length)"'
}

k47_hits() {
	printf 'hits=%s bytes=%s' "$(cat "$@" 2>/dev/null | grep -o 'sk-ant-oat01-' | wc -l | tr -d ' ')" "$(cat "$@" 2>/dev/null | wc -c | tr -d ' ')"
}

k47_secrets_json() {
	jq '[.secrets[] | {name: ("projects/000000000000/secrets/agent-secrets-" + (.name | sub("^.*/"; ""))), annotations: .tags}]' "$1"
}

k47_field() {
	printf '%s\n' "$1" | sed -n "s/.*\(^\| \)$2=\([^=]*\)\( [a-z_]*=.*\)\?\$/\2/p"
}

k47_control_tree() {
	mkdir -p "$1"
	(cd "$ENVOY_DIR" && tar -cf - --exclude=./out --exclude=./dispatch-e2e --exclude=./node_modules --exclude=./internal/cipher/proxyrules/lean/.lake .) | tar -xf - -C "$1"
	k47_control_edit "$1" "$2"
}

k47_control_edit() {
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

k47_control_broker() {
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
	await_intermediate "the k47-$1 broker" "$EXTRA_LOG" "$EXTRA_PID"
}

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

k47_steps() {
	local label="$1" name="$2" mode="$3" d="$WORK_DIR/k47"
	{
		cat <<EOF
set -u
P="\${$name:-}"
out=$(printf %q "$d/out-$label")
: >"\$out"
say() { printf '%s\n' "\$1" >>"\$out"; }
say "admin_token=\$(if [ -z "\${ANTHROPIC_ADMIN_TOKEN:-}" ]; then echo unset; elif [ "\$ANTHROPIC_ADMIN_TOKEN" = "\$P" ]; then echo placeholder; else echo other; fi)"
say "placeholder=\$(case "\$P" in agent-secrets-placeholder-*) echo yes ;; *) echo no ;; esac)"
say "no_proxy=\${NO_PROXY:-}"
env >$(printf %q "$d/env-$label.txt")
call() {
	local code
	code="\$(printf 'Authorization: Bearer %s' "\$P" | curl -sS --max-time 60 --resolve api.anthropic.com:443:$AIRLOCK_ANTHROPIC_ADDRESS -D $(printf %q "$d/head-$label-")"\$1" -o $(printf %q "$d/body-$label-")"\$1" -w '%{http_code}' -X "\$2" -H @- -H 'Content-Type: application/json' \${4:+--data "\$4"} "$AIRLOCK_ANTHROPIC_URL\$3" 2>$(printf %q "$d/err-$label-")"\$1")"
	say "\$1=\$code \$(cat $(printf %q "$d/body-$label-")"\$1" $(printf %q "$d/err-$label-")"\$1" 2>/dev/null | tr '\n' ' ' | cut -c1-240)"
}
EOF
		case "$mode" in
		all)
			printf '%s\n' "call token POST /v1/oauth/token '{\"grant_type\":\"k47\"}'" \
				"call messages POST /v1/messages '{\"model\":\"k47\"}'" \
				"call put PUT /v1/organizations/workspaces/w1 '{\"name\":\"k47\"}'" \
				"call get GET /v1/organizations/workspaces" \
				"call post POST /v1/organizations/workspaces '{\"name\":\"k47\"}'" \
				"call delete DELETE /v1/organizations/workspaces/w1"
			;;
		get) printf '%s\n' "call get GET /v1/organizations/workspaces" ;;
		messages) printf '%s\n' "call messages POST /v1/messages '{\"model\":\"k47\"}'" ;;
		gated)
			printf '%s\n' ": >$(printf %q "$d/ready-$label") || { echo \"k47's $label command could not write its ready file, so it makes no call\" >&2; exit 1; }" \
				"until [ -e $(printf %q "$d/go-$label") ]; do kill -0 $$ 2>/dev/null || exit 1; sleep 1; done" \
				"call get GET /v1/organizations/workspaces"
			;;
		esac
	} >"$d/steps-$label.sh"
}

declare -A K47OUT
k47_cli() {
	K47_CLI=(agent-secrets "$2" --ttl "$3" --wait 5m --reason "airlock check k47: $4" -- bash "$WORK_DIR/k47/steps-$1.sh")
}
k47_awaiting_run() { awaiting "k47's $1 run of agent-secrets to end" "$WORK_DIR/k47/cli.err"; }
k47_run() {
	k47_cli "$@"
	k47_awaiting_run "$1"
	"${K47_CLI[@]}" >>"$WORK_DIR/k47/runs.log" 2>>"$WORK_DIR/k47/cli.err"
	K47_EXIT=$?
	awaited
	k47_read_out "$1"
}

k47_answer_id() {
	awk 'tolower($0) ~ /^http\// { id = ""; own = 0; status = $2 + 0; connect = ($0 ~ / Connection established/) }
		tolower($1) == "cipher-proxy-code:" { own = 1 }
		!connect && tolower($1) == "x-broker-answer-id:" { id = $2 }
		END { sub(/\r$/, "", id); if (!own || status < 500) print id }' "$1" 2>/dev/null
}

k47_await_lines() {
	local run="$1" pid="$2" log="$3" call id
	shift 3
	for call in "$@"; do
		id="$(k47_answer_id "$WORK_DIR/k47/head-$run-$call")"
		[ -n "$id" ] || continue
		await_until "the line of broker pid $pid for answer $id of k47's $run run" "the broker that answered k47's $run run" "$pid" "$log" \
			-- log_record "$log" answer_id "$id"
	done
}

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
	expect "the command's environment holds the placeholder in ANTHROPIC_ADMIN_TOKEN, and neither the environment nor the release answer holds a string that starts with sk-ant-oat01-"
	expect "the call from the parent whose NO_PROXY holds api.anthropic.com reaches the proxy, and that parent's own NO_PROXY is unchanged"
	expect "the request after the exchange answers an expires_in of 3601 is refused, and the stand-in API records nothing for it"
	expect "the broker logs one line for each request, allowed or refused with its reason, and each allowed line names the way mint; each mint line holds the SHA-256 of the token and not the token"
	expect "the rules test refuses the copy whose anthropic kind allows GET under /v1/organizations/ alone, and names each profile row its kind's allow does not hold, POST and DELETE under /v1/organizations/"
	expect "the negative controls: a build whose proxy reads a profile's allow and not its kind's lets K's POST /v1/messages reach the stand-in API with the exchange's token; a build whose minter takes any lifetime lets the request after the 3601 answer reach it; a parent run with a grant of another kind keeps the NO_PROXY entry in the child, and the child's call does not reach the proxy; and the search for sk-ant-oat01- over the stand-in API's record of (a) finds the token"

	start_stack --one-broker
	stack_facts
	local d="$WORK_DIR/k47"
	mkdir -p "$d"
	: >"$d/cli.err"
	: >"$d/runs.log"
	approve_watch "$d/cli.err" &
	HELPER_PIDS+=($!)

	local kind
	kind="$(k47_kind "$AIRLOCK_PROFILES_FILE")"
	observe "the anthropic kind of the head's profiles file: ${kind:-none}"
	observe "the broker's own reading of it (envoy-broker profiles check): $("$BROKER_BIN" profiles check "$AIRLOCK_PROFILES_FILE" 2>&1 | grep '^kind "anthropic"' | tr '\n' ';')"
	judge "$([ -n "$kind" ] && [ "$kind" = "$K47_KIND_WANT" ] && echo 0 || echo 1)" \
		"the kind binds api.anthropic.com alone, names the header Authorization, allows GET, POST and DELETE under /v1/organizations/, takes the way mint, names the variable ANTHROPIC_ADMIN_TOKEN, and has a max_grant of 1 hour" \
		"it reads '${kind:-no anthropic kind}'"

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
		k47_await_lines "$label" "$STACK_BROKER_PID" "$STACK_BROKER_LOG" get post delete
		k47_log_since >"$d/log-$label.jsonl"
		records anthropic | jq --argjson n "$api_mark" '.[$n:]' >"$d/api-$label.json"
		records anthropic-token | jq --argjson n "$exchange_mark" '.[$n:]' >"$d/exchange-$label.json"
		curl -sS "$AIRLOCK_ANTHROPIC_TOKENS_URL" >"$d/tokens.json"
		curl -sS "$AIRLOCK_IAM_TOKENS_URL" >"$d/identities.json"
		lines="$(k47_lines "$name" <"$d/log-$label.jsonl")"
		api="$(k47_api "$d/api-$label.json" "$d/tokens.json" "$svac")"
		exchanges="$(k47_exchanges "$d/exchange-$label.json" "$d/identities.json" "$account" "$svac" "$org" "$rule" "$ws")"
		token="$(jq -r '[.[] | (.header.Authorization // [])[0] // "" | ltrimstr("Bearer ")][0] // ""' "$d/api-$label.json")"
		release_approved "$name" 1h "airlock check k47: read the release answer of secret $name" >/dev/null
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
			"the three requests carried $(k47_field "$api" distinct) distinct token(s), one the exchange answered for $svac; the exchange was asked $(k47_field "$exchanges" exchanges) time(s) for $svac in this run (the session's release reads the stored ids and exchanges nothing, the proxy exchanges once for its calls), $(k47_field "$exchanges" matching) of them with the reader's token for $account and organization $org, rule $rule, workspace $ws"
		judge "$([ "${K47OUT[placeholder]:-}" = yes ] && [ "${K47OUT[admin_token]:-}" = placeholder ] && echo 0 || echo 1)" \
			"$name: the command's environment holds the placeholder in ANTHROPIC_ADMIN_TOKEN" \
			"ANTHROPIC_ADMIN_TOKEN read '${K47OUT[admin_token]:-unread}' against $name (placeholder: ${K47OUT[placeholder]:-unread})"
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

	local before_parent after_parent parent_lines parent_api
	before_parent="localhost,api.anthropic.com"
	api_mark="$(records_count anthropic)"
	k47_log_mark
	k47_steps parent "$AIRLOCK_ANTHROPIC_NARROWED_SECRET" get
	k47_awaiting_run parent
	after_parent="$(
		export NO_PROXY="$before_parent" no_proxy="$before_parent"
		k47_run parent "$AIRLOCK_ANTHROPIC_NARROWED_SECRET" 1h "a parent whose NO_PROXY names api.anthropic.com sends (a)'s GET" >/dev/null 2>&1
		printf '%s|%s' "$NO_PROXY" "$no_proxy"
	)"
	awaited
	k47_await_lines parent "$STACK_BROKER_PID" "$STACK_BROKER_LOG" get
	k47_read_out parent
	parent_lines="$(k47_log_since | k47_lines "$AIRLOCK_ANTHROPIC_NARROWED_SECRET")"
	records anthropic | jq --argjson n "$api_mark" '.[$n:]' >"$d/api-parent.json"
	parent_api="$(k47_api "$d/api-parent.json" "$d/tokens.json" "$(stored_value "${STACK_SECRETS_PREFIX}airlock-anthropic-narrowed" | jq -r .service_account_id)")"
	observe "a parent with NO_PROXY=$before_parent: the child's NO_PROXY was '${K47OUT[no_proxy]:-}', its GET ${K47OUT[get]:-}; the broker's lines: $parent_lines; the stand: $parent_api; the parent's NO_PROXY and no_proxy after the run: $after_parent"
	judge "$([ "$(k47_code get)" = 200 ] && [ "$(k47_field "$parent_lines" allowed)" = 1 ] && [ "$(k47_field "$parent_api" token_ok)" = 1 ] && [ "$after_parent" = "$before_parent|$before_parent" ] && echo 0 || echo 1)" \
		"the call from the parent whose NO_PROXY holds api.anthropic.com reaches the proxy, and that parent's own NO_PROXY is unchanged" \
		"the GET answered $(k47_code get), the broker carried $(k47_field "$parent_lines" allowed) call of it with the minted token ($(k47_field "$parent_api" token_ok) at the stand), and the parent's NO_PROXY and no_proxy read '$after_parent' after it"

	local other_lines other_api
	api_mark="$(records_count anthropic)"
	k47_log_mark
	k47_steps other AIRLOCK_DEMO_TOKEN get
	k47_awaiting_run other
	(
		export NO_PROXY="$before_parent" no_proxy="$before_parent"
		k47_run other AIRLOCK_DEMO_TOKEN 30m "a parent whose NO_PROXY names api.anthropic.com, with a grant of another kind, calls it" >/dev/null 2>&1
	)
	awaited
	k47_await_lines other "$STACK_BROKER_PID" "$STACK_BROKER_LOG" get
	k47_read_out other
	other_lines="$(k47_log_since | jq -Rc 'fromjson? | objects | select(.host == "api.anthropic.com")' | wc -l | tr -d ' ')"
	records anthropic | jq --argjson n "$api_mark" '.[$n:]' >"$d/api-other.json"
	other_api="$(k47_api "$d/api-other.json" "$d/tokens.json" none)"
	control "a parent with NO_PROXY=$before_parent and a grant of AIRLOCK_DEMO_TOKEN (kind stest): the child's NO_PROXY was '${K47OUT[no_proxy]:-}', its GET ${K47OUT[get]:-}; the brokers wrote $other_lines line(s) for api.anthropic.com; the stand, which the call reaches directly at its --resolve address when it leaves the proxy out: $other_api"
	judge "$(case ",${K47OUT[no_proxy]:-}," in *,api.anthropic.com,*) [ "$other_lines" = 0 ] && echo 0 || echo 1 ;; *) echo 1 ;; esac)" \
		"negative control: with a grant of another kind the child keeps the NO_PROXY entry, and its call to api.anthropic.com does not reach the proxy" \
		"the child's NO_PROXY read '${K47OUT[no_proxy]:-}' and the brokers logged $other_lines line(s) for the host"

	local pid i tokens_before fresh_lines fresh_api fresh_tokens n_svac
	n_svac="$(stored_value "${STACK_SECRETS_PREFIX}airlock-anthropic-narrowed" | jq -r .service_account_id)"
	api_mark="$(records_count anthropic)"
	k47_log_mark
	k47_steps fresh "$AIRLOCK_ANTHROPIC_NARROWED_SECRET" gated
	rm -f "$d/ready-fresh" "$d/go-fresh"
	k47_cli fresh "$AIRLOCK_ANTHROPIC_NARROWED_SECRET" 50m "a new grant whose first call meets an exchange that answers expires_in 3601"
	"${K47_CLI[@]}" >>"$d/runs.log" 2>>"$d/cli.err" &
	pid=$!
	HELPER_PIDS+=("$pid")
	awaiting "k47's fresh run to reach its call" "$d/cli.err"
	until [ -e "$d/ready-fresh" ] || ! kill -0 "$pid" 2>/dev/null; do
		sleep 0.5
	done
	if [ -e "$d/ready-fresh" ]; then
		awaiting "k47's fresh run, held at its gate until the exchange stand-in takes the 3601 answer" "$d/answer-3601.json"
	else
		awaited
		echo "airlock-check: k47's fresh run exited before it reached its call; see $d/cli.err" >&2
	fi
	tokens_before="$(curl -sS "$AIRLOCK_ANTHROPIC_TOKENS_URL" | jq length)"
	curl -sS -X POST -H 'Content-Type: application/json' --data '{"expires_in": 3601}' "$AIRLOCK_ANTHROPIC_ANSWER_URL" >"$d/answer-3601.json"
	if ! : >"$d/go-fresh"; then
		awaited
		echo "airlock-check: k47's go file $d/go-fresh could not be written, so its fresh run cannot make its call" >&2
		exit 1
	fi
	awaiting "k47's fresh run to make its call and end" "$d/cli.err"
	wait "$pid"
	for i in "${!HELPER_PIDS[@]}"; do [ "${HELPER_PIDS[i]}" != "$pid" ] || unset "HELPER_PIDS[i]"; done
	awaited
	k47_await_lines fresh "$STACK_BROKER_PID" "$STACK_BROKER_LOG" get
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

	local ctl_api
	if k47_control_broker kind-allow; then
		front_backends "$EXTRA_API_ADDR" "$EXTRA_PROXY_ADDR"
		api_mark="$(records_count anthropic)"
		k47_steps ctl-kind "$AIRLOCK_ANTHROPIC_KIND_SECRET" messages
		k47_run ctl-kind "$AIRLOCK_ANTHROPIC_KIND_SECRET" 1h "secret K's POST /v1/messages at a broker that reads a profile's allow alone"
		k47_await_lines ctl-kind "$EXTRA_PID" "$EXTRA_LOG" messages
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

	local life_api
	if k47_control_broker lifetime; then
		front_backends "$EXTRA_API_ADDR" "$EXTRA_PROXY_ADDR"
		curl -sS -X POST -H 'Content-Type: application/json' --data '{"expires_in": 3601}' "$AIRLOCK_ANTHROPIC_ANSWER_URL" >/dev/null
		tokens_before="$(curl -sS "$AIRLOCK_ANTHROPIC_TOKENS_URL" | jq length)"
		api_mark="$(records_count anthropic)"
		k47_steps ctl-life "$AIRLOCK_ANTHROPIC_NARROWED_SECRET" get
		k47_run ctl-life "$AIRLOCK_ANTHROPIC_NARROWED_SECRET" 50m "the new grant's GET after a 3601 answer at a broker whose minter takes any lifetime"
		k47_await_lines ctl-life "$EXTRA_PID" "$EXTRA_LOG" get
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

k47_read_out() {
	local key value
	K47OUT=()
	while IFS='=' read -r key value; do [ -n "$key" ] && K47OUT["$key"]="$value"; done <"$WORK_DIR/k47/out-$1" 2>/dev/null
}


ROUTED_GH_VERSION="2.104.0"
ROUTED_GH_SHA256_AMD64="98cb101ad87dbbd3f6b2f2bfcbd43197ccd07643140121d8a9cfaa91eadbc24e"
ROUTED_GH_SHA256_ARM64="cb34cefc6f4e77b90731374a2b737516bb8f3033c6ca46aa949e5344f68069e3"

ROUTED_STEPS=(acme beta enqueue upstream viewer stranger control_beta control_upstream)

ROUTED_PROPERTIES=(
	"gh api repos/acme-org/a answers 200, sent with acme-org's installation token"
	"gh api repos/beta-org/b answers 200, sent with beta-org's installation token"
	"a GraphQL enqueuePullRequest naming its pull request by node id alone answers 200 under beta-org's installation"
	"the explicitly requested stored token reads its repository at upstream/u"
	"gh api graphql of {viewer{login}} exits non-zero printing GITHUB_ACCOUNT_UNNAMED, and no call reaches GitHub"
	"gh api repos/stranger/s exits non-zero printing GITHUB_REPOSITORY_NOT_SERVED, and the stand saw no request for stranger/s"
	"the App's slot reaches beta-org's installation but cannot use the separate stored token to read upstream/u"
	"negative control: a read of beta-org/b the stand takes under acme-org's token is recorded as acme-org's installation and answered 404"
)

routed_not_run() {
	local property
	for property in "${ROUTED_PROPERTIES[@]}"; do
		fail "$property — not run: $1"
	done
}

routed_gh() {
	local d="$WORK_DIR/routed/gh" arch sha archive version
	ROUTED_GH="" ROUTED_GH_WHY=""
	case "$(uname -m)" in
	x86_64 | amd64) arch=amd64 sha="$ROUTED_GH_SHA256_AMD64" ;;
	aarch64 | arm64) arch=arm64 sha="$ROUTED_GH_SHA256_ARM64" ;;
	*)
		ROUTED_GH_WHY="no gh $ROUTED_GH_VERSION release is pinned for the machine $(uname -m)"
		return 1
		;;
	esac
	mkdir -p "$d"
	archive="$d/gh_${ROUTED_GH_VERSION}_linux_$arch.tar.gz"
	if ! curl -fsSL --retry 3 --max-time 300 -o "$archive" "https://github.com/cli/cli/releases/download/v$ROUTED_GH_VERSION/gh_${ROUTED_GH_VERSION}_linux_$arch.tar.gz"; then
		ROUTED_GH_WHY="the gh $ROUTED_GH_VERSION release for linux_$arch could not be fetched from github.com"
		return 1
	fi
	if ! printf '%s  %s\n' "$sha" "$archive" | sha256sum -c --quiet - >/dev/null 2>&1; then
		ROUTED_GH_WHY="the fetched gh $ROUTED_GH_VERSION archive's SHA-256 starts $(sha256sum "$archive" | cut -c1-16), not the pinned ${sha:0:16}"
		return 1
	fi
	if ! tar -xzf "$archive" -C "$d" --strip-components=1 --wildcards '*/bin/gh' 2>/dev/null || [ ! -x "$d/bin/gh" ]; then
		ROUTED_GH_WHY="the pinned gh $ROUTED_GH_VERSION archive holds no bin/gh"
		return 1
	fi
	version="$("$d/bin/gh" --version 2>&1)"
	if [[ "$version" != "gh version $ROUTED_GH_VERSION "* ]]; then
		ROUTED_GH_WHY="the pinned archive's gh says ${version%%$'\n'*}, not gh version $ROUTED_GH_VERSION"
		return 1
	fi
	ROUTED_GH="$d/bin/gh"
}

routed_node_id() {
	local packed='\223\000' n
	for n in "$2" "$3"; do
		if ! [[ "$n" =~ ^[0-9]+$ ]] || [ "$n" -ge 4294967296 ]; then
			return 1
		fi
		packed+="$(printf '\\316\\%03o\\%03o\\%03o\\%03o' $((n >> 24 & 255)) $((n >> 16 & 255)) $((n >> 8 & 255)) $((n & 255)))"
	done
	# shellcheck disable=SC2059 # packed is the array's bytes, written above as printf's octal escapes
	printf '%s_%s\n' "$1" "$(printf "$packed" | base64 -w0 | tr '+/' '-_' | tr -d '=')"
}

routed_steps() {
	local d="$WORK_DIR/routed"
	cat >"$d/steps.sh" <<EOF
set -u
d=$(printf %q "$d")
out="\$d/out"
: >"\$out"
say() { printf '%s\n' "\$1" >>"\$out"; }
config="\$d/gh-config"
unset GITHUB_TOKEN GH_HOST GH_REPO GH_ENTERPRISE_TOKEN GITHUB_ENTERPRISE_TOKEN
mkdir -p "\$config"
acme="\$(printf '%s' "\${$AIRLOCK_ROUTED_GITHUB_PROFILE:-}" | jq -r --arg o $(printf %q "$AIRLOCK_GITHUB_OWNER") '.installations[\$o].token // empty' 2>/dev/null)"
beta="\$(printf '%s' "\${$AIRLOCK_ROUTED_GITHUB_PROFILE:-}" | jq -r --arg o $(printf %q "$AIRLOCK_SECOND_GITHUB_OWNER") '.installations[\$o].token // empty' 2>/dev/null)"
whose() {
	case "\$1" in
	'') echo none ;;
	"\${$AIRLOCK_PUBLIC_GITHUB_PROFILE:-}") echo $(printf %q "$AIRLOCK_PUBLIC_GITHUB_PROFILE's placeholder") ;;
	"\$acme") echo $(printf %q "$AIRLOCK_ROUTED_GITHUB_PROFILE's $AIRLOCK_GITHUB_OWNER slot placeholder") ;;
	"\$beta") echo $(printf %q "$AIRLOCK_ROUTED_GITHUB_PROFILE's $AIRLOCK_SECOND_GITHUB_OWNER slot placeholder") ;;
	*) echo 'no placeholder of the grant' ;;
	esac
}
say "stored_placeholder=\$(whose "\${$AIRLOCK_PUBLIC_GITHUB_PROFILE:-}")"
say "acme_placeholder=\$(whose "\$acme")"
calls() { curl -sS --noproxy '*' $(printf %q "$AIRLOCK_GITHUB_CALLS_URL") | jq 'length'; }
call() {
	local step="\$1" token="\$2" before code
	shift 2
	before="\$(calls)"
	GH_CONFIG_DIR="\$config" GH_PROMPT_DISABLED=1 GH_NO_UPDATE_NOTIFIER=1 GH_NO_EXTENSION_UPDATE_NOTIFIER=1 NO_COLOR=1 GH_TOKEN="\$token" $(printf %q "$ROUTED_GH") api -i "\$@" >"\$d/\$step.out" 2>"\$d/\$step.err"
	code=\$?
	say "\$step=\$code \$before"
}
call acme "\$acme" $(printf %q "repos/$AIRLOCK_GITHUB_REPOSITORY")
call beta "\$acme" $(printf %q "repos/$AIRLOCK_SECOND_GITHUB_REPOSITORY")
call enqueue "\$acme" graphql -f $(printf %q "query=mutation{enqueuePullRequest(input:{pullRequestId:\"$1\"}){clientMutationId}}")
call upstream "\${$AIRLOCK_PUBLIC_GITHUB_PROFILE:-}" $(printf %q "repos/$AIRLOCK_PUBLIC_GITHUB_REPOSITORY")
call viewer "\$acme" graphql -f $(printf %q 'query={viewer{login}}')
call stranger "\$acme" repos/stranger/s
call control_beta "\$acme" $(printf %q "repos/$AIRLOCK_SECOND_GITHUB_REPOSITORY")
call control_upstream "\$acme" $(printf %q "repos/$AIRLOCK_PUBLIC_GITHUB_REPOSITORY")
say "end=\$(calls)"
EOF
}

routed_read() {
	jq -r --arg m "$2" --arg p "$3" '[.[] | select(.method == $m and .path == $p)]
		| "calls=\(length)" + (map(" installation=\(.installation // 0) status=\(.status) minted=\(.minted) token=\((.token_sha256 // "")[0:16])" + (if .graphql then " graphql=\(.graphql)" else "" end)) | join(";"))' \
		<<<"${ROUTED_SLICE[$1]:-[]}" 2>/dev/null
}

routed_status() { awk '/^HTTP\/[0-9.]+ [0-9][0-9][0-9]/ { print $2; exit }' "$WORK_DIR/routed/$1.out" 2>/dev/null; }
routed_code() { awk 'tolower($1) == "cipher-proxy-code:" { sub(/\r$/, "", $2); print $2; exit }' "$WORK_DIR/routed/$1.out" 2>/dev/null; }

routed_said() { cat "$WORK_DIR/routed/$1.out" "$WORK_DIR/routed/$1.err" 2>/dev/null | routed_masked | tr -d '\r' | tr '\n' ' ' | cut -c1-400; }
routed_masked() { sed -E 's/agent-secrets-placeholder-[A-Za-z0-9_-]*/<placeholder>/g'; }

check_bound_github() {
	expect "stock gh under the same App placeholder reads acme-org/a and beta-org/b through their respective installations (7 and 9)"
	expect "gh api graphql of an enqueuePullRequest naming its pull request by node id alone, the MessagePack [0, beta-org/b's repository id, 1], answers 200, and the stand records the mutation under beta-org's installation"
	expect "gh api repos/upstream/u answers 200, and the stand records it sent with the stored token GITHUB_PUBLIC_TEST holds, which no installation minted (compared by SHA-256)"
	expect "gh api graphql of {viewer{login}} exits non-zero printing GITHUB_ACCOUNT_UNNAMED, and gh api repos/stranger/s exits non-zero printing GITHUB_REPOSITORY_NOT_SERVED; neither call reaches GitHub, and the stand records no request for stranger/s"
	expect "the bound App cannot read upstream/u with the separate stored token in the same grant; neither a stray repository nor a request naming nothing reaches GitHub"

	local d="$WORK_DIR/routed"
	mkdir -p "$d"
	local known
	known="$(routed_node_id PR 1900000202 1)"
	if [ "$known" != PR_kwDOcT-zys4AAAAB ]; then
		routed_not_run "the synthetic pull request encoder made ${known:-nothing}; want PR_kwDOcT-zys4AAAAB"
		return
	fi
	if ! routed_gh; then
		routed_not_run "the GitHub CLI this check runs: $ROUTED_GH_WHY"
		return
	fi
	local version
	version="$("$ROUTED_GH" --version 2>&1)"
	observe "gh: ${version%%$'\n'*}, fetched from cli/cli's release into this run's work directory and held to its pinned SHA-256"

	DEV_AIRLOCK_PROXIED_GITHUB=1 start_stack
	stack_facts
	local missing="" name
	for name in AIRLOCK_ROUTED_GITHUB_PROFILE AIRLOCK_PUBLIC_GITHUB_PROFILE AIRLOCK_GITHUB_OWNER AIRLOCK_GITHUB_INSTALLATION \
		AIRLOCK_SECOND_GITHUB_OWNER AIRLOCK_SECOND_GITHUB_INSTALLATION AIRLOCK_GITHUB_REPOSITORY AIRLOCK_SECOND_GITHUB_REPOSITORY \
		AIRLOCK_SECOND_GITHUB_REPOSITORY_ID AIRLOCK_PUBLIC_GITHUB_REPOSITORY AIRLOCK_GITHUB_CALLS_URL AIRLOCK_GITHUB_URL \
		AIRLOCK_GITHUB_PROXIED_ADDRESS; do
		[ -n "${!name:-}" ] || missing+=" $name"
	done
	if [ -z "$missing" ] && ! [[ "$AIRLOCK_ROUTED_GITHUB_PROFILE" =~ ^[A-Z][A-Z0-9_]*$ && "$AIRLOCK_PUBLIC_GITHUB_PROFILE" =~ ^[A-Z][A-Z0-9_]*$ ]]; then
		missing=" fixture profile names usable as shell variables"
	fi
	if [ -n "$missing" ]; then
		routed_not_run "the stack, dev-airlock.sh with DEV_AIRLOCK_PROXIED_GITHUB=1, exports none of:$missing"
		stop_stack
		return
	fi
	observe "the stack: $AIRLOCK_ROUTED_GITHUB_PROFILE and $AIRLOCK_PUBLIC_GITHUB_PROFILE are independently granted; their stand binds GitHub's names to $AIRLOCK_GITHUB_PROXIED_ADDRESS"

	local public_source public_value
	public_source="$(jq -r --arg n "$AIRLOCK_PUBLIC_GITHUB_PROFILE" '[.profiles[] | select(.name == $n) | .source][0] // empty' "$AIRLOCK_PROFILES_FILE")"
	public_value="$(stored_value "${STACK_SECRETS_PREFIX}$(printf '%s' "$public_source" | tr '[:upper:]' '[:lower:]' | tr '_' '-')")"

	local node
	node="$(routed_node_id PR "$AIRLOCK_SECOND_GITHUB_REPOSITORY_ID" 1)"
	observe "the enqueue names its pull request by $node alone, the MessagePack [0, $AIRLOCK_SECOND_GITHUB_REPOSITORY_ID, 1]: $AIRLOCK_SECOND_GITHUB_REPOSITORY's repository id"
	routed_steps "$node"
	agent-secrets "$AIRLOCK_ROUTED_GITHUB_PROFILE" "$AIRLOCK_PUBLIC_GITHUB_PROFILE" --ttl 10m -- bash "$d/steps.sh" >"$d/cli.out" 2>"$d/cli.err"
	local cli_exit=$?
	observe "agent-secrets $AIRLOCK_ROUTED_GITHUB_PROFILE $AIRLOCK_PUBLIC_GITHUB_PROFILE -- bash steps.sh exited $cli_exit$([ -s "$d/cli.err" ] && printf ': %s' "$(head -n 3 "$d/cli.err" | routed_masked | tr '\n' ' ' | cut -c1-300)")"

	local -A out=() ROUTED_EXIT=() ROUTED_SLICE=()
	local key value
	if [ -f "$d/out" ]; then
		while IFS='=' read -r key value; do [ -n "$key" ] && out["$key"]="$value"; done <"$d/out"
	fi
	observe "the App calls carry ${out[acme_placeholder]:-no placeholder read}; the separate stored-token control carries ${out[stored_placeholder]:-no placeholder read}"
	local calls i step code from to
	calls="$(curl -sS --noproxy '*' "$AIRLOCK_GITHUB_CALLS_URL" 2>/dev/null)"
	for ((i = 0; i < ${#ROUTED_STEPS[@]}; i++)); do
		step="${ROUTED_STEPS[i]}"
		read -r code from <<<"${out[$step]:-}"
		if ((i + 1 < ${#ROUTED_STEPS[@]})); then
			read -r _ to <<<"${out[${ROUTED_STEPS[i + 1]}]:-}"
		else
			to="${out[end]:-}"
		fi
		ROUTED_EXIT[$step]="$code"
		if [[ "$from" =~ ^[0-9]+$ && "$to" =~ ^[0-9]+$ ]]; then
			ROUTED_SLICE[$step]="$(jq -c --argjson from "$from" --argjson to "$to" '[.[$from:$to][] | select(.host | test("^api\\.github\\.com(:443)?$"))]' <<<"$calls" 2>/dev/null)"
		fi
	done

	local seen status want
	for step in acme beta; do
		local repository="$AIRLOCK_GITHUB_REPOSITORY" installation="$AIRLOCK_GITHUB_INSTALLATION" property="${ROUTED_PROPERTIES[0]}"
		if [ "$step" = beta ]; then
			repository="$AIRLOCK_SECOND_GITHUB_REPOSITORY" installation="$AIRLOCK_SECOND_GITHUB_INSTALLATION" property="${ROUTED_PROPERTIES[1]}"
		fi
		seen="$(routed_read "$step" GET "/repos/$repository")"
		status="$(routed_status "$step")"
		observe "gh api repos/$repository: exit ${ROUTED_EXIT[$step]:-none, it did not run}, HTTP ${status:-none}; the stand recorded ${seen:-nothing}"
		judge "$([ "${ROUTED_EXIT[$step]:-}" = 0 ] && [ "$status" = 200 ] && [[ "$seen" == "calls=1 installation=$installation status=200 minted=true token="* ]] && echo 0 || echo 1)" \
			"$property" "exit ${ROUTED_EXIT[$step]:-none}, HTTP ${status:-none}; the stand recorded ${seen:-nothing}, where installation $installation is the one wanted$([ "${ROUTED_EXIT[$step]:-}" = 0 ] || printf '; gh said: %s' "$(routed_said "$step")")"
	done

	local lookups
	seen="$(routed_read enqueue POST /graphql)"
	status="$(routed_status enqueue)"
	lookups="$(jq -r --arg p "/repositories/$AIRLOCK_SECOND_GITHUB_REPOSITORY_ID" '[.[] | select(.method == "GET" and .path == $p) | "installation \(.installation // 0) answered \(.status)"] | join(", ")' <<<"${ROUTED_SLICE[enqueue]:-[]}" 2>/dev/null)"
	observe "gh api graphql enqueuePullRequest($node): exit ${ROUTED_EXIT[enqueue]:-none, it did not run}, HTTP ${status:-none}; the proxy asked GitHub whose repository $AIRLOCK_SECOND_GITHUB_REPOSITORY_ID is under ${lookups:-no token}; the stand recorded ${seen:-nothing}"
	judge "$([ "${ROUTED_EXIT[enqueue]:-}" = 0 ] && [ "$status" = 200 ] && [[ "$seen" == "calls=1 installation=$AIRLOCK_SECOND_GITHUB_INSTALLATION status=200 minted=true token="*" graphql=enqueuePullRequest" ]] && grep -q '"mergeQueueEntry"' "$d/enqueue.out" 2>/dev/null && echo 0 || echo 1)" \
		"${ROUTED_PROPERTIES[2]}" "exit ${ROUTED_EXIT[enqueue]:-none}, HTTP ${status:-none}, $(grep -q '"mergeQueueEntry"' "$d/enqueue.out" 2>/dev/null && echo 'a mergeQueueEntry answered' || printf 'no mergeQueueEntry answered (gh said: %s)' "$(routed_said enqueue)"); the stand recorded ${seen:-nothing}, where installation $AIRLOCK_SECOND_GITHUB_INSTALLATION is the one wanted"

	seen="$(routed_read upstream GET "/repos/$AIRLOCK_PUBLIC_GITHUB_REPOSITORY")"
	status="$(routed_status upstream)"
	want="calls=1 installation=0 status=200 minted=false token=$(digest "$public_value")"
	observe "gh api repos/$AIRLOCK_PUBLIC_GITHUB_REPOSITORY: exit ${ROUTED_EXIT[upstream]:-none, it did not run}, HTTP ${status:-none}; the stand recorded ${seen:-nothing}; the stored token of $AIRLOCK_PUBLIC_GITHUB_PROFILE ($public_source) is $(shape "$public_value")"
	judge "$([ -n "$public_value" ] && [ "${ROUTED_EXIT[upstream]:-}" = 0 ] && [ "$status" = 200 ] && [ "$seen" = "$want" ] && echo 0 || echo 1)" \
		"${ROUTED_PROPERTIES[3]}" "exit ${ROUTED_EXIT[upstream]:-none}, HTTP ${status:-none}; the stand recorded ${seen:-nothing}; want $want, the stored token compared by SHA-256"

	local refused_calls stranger_calls
	status="$(routed_status viewer)"
	refused_calls="$(jq 'length' <<<"${ROUTED_SLICE[viewer]:-}" 2>/dev/null)"
	observe "gh api graphql {viewer{login}}: exit ${ROUTED_EXIT[viewer]:-none, it did not run}, HTTP ${status:-none}, Cipher-Proxy-Code $(routed_code viewer); ${refused_calls:-unread} call(s) reached the stand on GitHub's names"
	judge "$([ -n "${ROUTED_EXIT[viewer]:-}" ] && [ "${ROUTED_EXIT[viewer]}" != 0 ] && [ "$status" = 400 ] && grep -q GITHUB_ACCOUNT_UNNAMED "$d/viewer.out" "$d/viewer.err" 2>/dev/null && [ "$refused_calls" = 0 ] && echo 0 || echo 1)" \
		"${ROUTED_PROPERTIES[4]}" "exit ${ROUTED_EXIT[viewer]:-none}, HTTP ${status:-none}; gh said: $(routed_said viewer); ${refused_calls:-unread} call(s) reached the stand"

	status="$(routed_status stranger)"
	refused_calls="$(jq 'length' <<<"${ROUTED_SLICE[stranger]:-}" 2>/dev/null)"
	stranger_calls="$(jq '[.[]? | select(.path | ascii_downcase | startswith("/repos/stranger/"))] | length' <<<"$calls" 2>/dev/null)"
	observe "gh api repos/stranger/s: exit ${ROUTED_EXIT[stranger]:-none, it did not run}, HTTP ${status:-none}, Cipher-Proxy-Code $(routed_code stranger); the stand's whole record holds ${stranger_calls:-an unread number of} request(s) for stranger/s"
	judge "$([ -n "${ROUTED_EXIT[stranger]:-}" ] && [ "${ROUTED_EXIT[stranger]}" != 0 ] && [ "$status" = 403 ] && grep -q GITHUB_REPOSITORY_NOT_SERVED "$d/stranger.out" "$d/stranger.err" 2>/dev/null && [ "$refused_calls" = 0 ] && [ "$stranger_calls" = 0 ] && echo 0 || echo 1)" \
		"${ROUTED_PROPERTIES[5]}" "exit ${ROUTED_EXIT[stranger]:-none}, HTTP ${status:-none}; gh said: $(routed_said stranger); ${refused_calls:-unread} call(s) of this step and ${stranger_calls:-unread} for stranger/s in the stand's whole record"

	local control_beta control_upstream beta_status upstream_status
	control_beta="$(routed_read control_beta GET "/repos/$AIRLOCK_SECOND_GITHUB_REPOSITORY")"
	control_upstream="$(routed_read control_upstream GET "/repos/$AIRLOCK_PUBLIC_GITHUB_REPOSITORY")"
	beta_status="$(routed_status control_beta)"
	upstream_status="$(routed_status control_upstream)"
	control "carrying ${out[acme_placeholder]:-nothing read}: gh api repos/$AIRLOCK_SECOND_GITHUB_REPOSITORY exited ${ROUTED_EXIT[control_beta]:-none, it did not run}, HTTP ${beta_status:-none}, and the stand recorded ${control_beta:-nothing}; gh api repos/$AIRLOCK_PUBLIC_GITHUB_REPOSITORY exited ${ROUTED_EXIT[control_upstream]:-none, it did not run}, HTTP ${upstream_status:-none}, and the stand recorded ${control_upstream:-nothing}"
	judge "$([[ "${out[acme_placeholder]:-}" == *" $AIRLOCK_GITHUB_OWNER slot placeholder" ]] && [ "${ROUTED_EXIT[control_beta]:-}" = 0 ] && [ "$beta_status" = 200 ] \
		&& [[ "$control_beta" =~ ^calls=1\ installation=$AIRLOCK_SECOND_GITHUB_INSTALLATION\ status=(200|304)\ minted=true\ token= ]] \
		&& [ -n "${ROUTED_EXIT[control_upstream]:-}" ] && [ "${ROUTED_EXIT[control_upstream]}" != 0 ] && [ "$upstream_status" = 403 ] \
		&& [ "$(routed_code control_upstream)" = GITHUB_REPOSITORY_NOT_SERVED ] \
		&& [ "${ROUTED_SLICE[control_upstream]:-unread}" = '[]' ] && echo 0 || echo 1)" \
		"${ROUTED_PROPERTIES[6]}" "beta-org/b reached $control_beta; the App's upstream/u call answered $upstream_status $(routed_code control_upstream) and the stand saw $control_upstream"

	local guess_token guess_status guess_seen
	guess_token="$(curl -sS --noproxy '*' -X POST -H 'Content-Type: application/json' --data '{}' "$AIRLOCK_GITHUB_URL/app/installations/$AIRLOCK_GITHUB_INSTALLATION/access_tokens" 2>/dev/null | jq -r '.token // empty' 2>/dev/null)"
	guess_status="$(printf 'Authorization: Bearer %s' "$guess_token" | curl -sS --noproxy '*' -o /dev/null -w '%{http_code}' -H @- "$AIRLOCK_GITHUB_URL/repos/$AIRLOCK_SECOND_GITHUB_REPOSITORY" 2>/dev/null)"
	guess_seen="$(curl -sS --noproxy '*' "$AIRLOCK_GITHUB_CALLS_URL" 2>/dev/null | jq -r --arg p "/repos/$AIRLOCK_SECOND_GITHUB_REPOSITORY" --arg t "$(printf '%s' "$guess_token" | sha256sum | cut -d' ' -f1)" \
		'[.[] | select(.method == "GET" and .path == $p and .token_sha256 == $t)] | if length == 1 then "installation=\(.[0].installation // 0) status=\(.[0].status)" else "calls=\(length)" end' 2>/dev/null)"
	control "a read of $AIRLOCK_SECOND_GITHUB_REPOSITORY at the stand under a token of installation $AIRLOCK_GITHUB_INSTALLATION ($(shape "$guess_token")), as a guess from acme-org's placeholder would send it: answered ${guess_status:-nothing}, recorded ${guess_seen:-nothing}"
	judge "$([ -n "$guess_token" ] && [ "$guess_status" = 404 ] && [ "$guess_seen" = "installation=$AIRLOCK_GITHUB_INSTALLATION status=404" ] && echo 0 || echo 1)" \
		"${ROUTED_PROPERTIES[7]}" "answered ${guess_status:-nothing}, recorded ${guess_seen:-nothing}; want installation=$AIRLOCK_GITHUB_INSTALLATION status=404"

	stop_stack
}


set +e

case "$CHECK_ID" in
k1) check_k1 ;;
k2) check_k2 ;;
k3) check_k3 ;;
k4) check_k4 ;;
k5) check_k5 ;;
k6) check_k6 ;;
k7) check_k7 ;;
k8) check_k8 ;;
k9) check_k9 ;;
k15) check_k15 ;;
k47) check_k47 ;;
bound-github) check_bound_github ;;
esac

policy_stale_approvals
report
