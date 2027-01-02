#!/usr/bin/env bash
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ENVOY_DIR="$(cd "$SCRIPT_DIR/.." && pwd)"
# shellcheck source-path=SCRIPTDIR source=lib/pg-url.sh
. "$SCRIPT_DIR/lib/pg-url.sh"
# shellcheck source-path=SCRIPTDIR source=lib/exec-env.sh
. "$SCRIPT_DIR/lib/exec-env.sh"
# shellcheck source-path=SCRIPTDIR source=lib/rig-banner.sh
. "$SCRIPT_DIR/lib/rig-banner.sh"
# shellcheck source-path=SCRIPTDIR source=lib/await.sh
. "$SCRIPT_DIR/lib/await.sh"
CHECK_NAME=judge-check
# shellcheck source-path=SCRIPTDIR source=lib/check-stack.sh
. "$SCRIPT_DIR/lib/check-stack.sh"

usage() {
	cat <<'EOF'
usage: judge-check.sh <id> [--keep-stack]

Runs one before_merge check of dispatch://INFRA-1353/artifact/verification-md and prints, for
each property the check's outcome sentence names, what it expected beside what it got.

  <id>           k10, k10b, k10c, k10d, k10e, k10f, k10g, k43 or k8j (the judge half of the proxy's k8)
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
k10 | k10b | k10c | k10d | k10e | k10f | k10g | k43 | k8j) ;;
*)
	echo "judge-check: $CHECK_ID is no check of this script; it holds k10, k10b, k10c, k10d, k10e, k10f, k10g, k43 and k8j" >&2
	usage >&2
	exit 2
	;;
esac

WORK_DIR="$(mktemp -d "${TMPDIR:-/tmp}/judge-check-$CHECK_ID.XXXXXX")"
STACK_LOG="$WORK_DIR/stack.log"
STACK_PID=""
EXTRA_BROKER_PIDS=()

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
	kill_extra_brokers
	if [ "$KEEP_STACK" = true ] && [ -n "$STACK_PID" ]; then
		echo "judge-check: the stack is still up (dev-airlock.sh pid $STACK_PID, log $STACK_LOG);" >&2
		echo "judge-check: stop it with kill $STACK_PID, which drops its databases" >&2
		return
	fi
	stack_stop "$STACK_PID" "$STACK_LOG"
	if [ "$KEEP_STACK" = true ]; then
		echo "judge-check: work directory kept at $WORK_DIR" >&2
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

assert() {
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


digest() { printf '%s' "$1" | sha256sum | cut -c1-16; }
shape() { printf 'len=%d sha256=%s' "${#1}" "$(digest "$1")"; }

contains() { case "$2" in *"$1"*) return 0 ;; *) return 1 ;; esac; }


start_stack() {
	stack_start "$@"
	STACK_DB_NAME="$(sed -n 's/^dev-airlock: created isolated database \([a-z0-9_]*\).*/\1/p' "$STACK_LOG" | head -n 1)"
	if [ -n "${DEV_BROKER_POSTGRES_URL:-}" ] && [[ "$DEV_BROKER_POSTGRES_URL" =~ ^(postgres(ql)?://[^/?]+)/[^/?]*(\?.*)?$ ]]; then
		STACK_DB_URL="${BASH_REMATCH[1]}/${STACK_DB_NAME}${BASH_REMATCH[3]:-}"
	else
		STACK_DB_URL="postgres://postgres:dispatch@127.0.0.1:55432/${STACK_DB_NAME}?sslmode=disable"
	fi
	JUDGE_ACTOR="judge:$AIRLOCK_JUDGE_MODEL"
	PROXY_ADDR="${AIRLOCK_PROXY_URL##*://}"
	echo "judge-check: the stack is up (${#BROKER_API_ADDRS[@]} brokers, work directory $AIRLOCK_DIR)" >&2
}

stop_stack() {
	if [ "$KEEP_STACK" = true ]; then return 0; fi
	kill_extra_brokers
	EXTRA_BROKER_PIDS=()
	if [ -n "$STACK_PID" ] && kill -0 "$STACK_PID" 2>/dev/null; then
		echo "judge-check: stopping the stack..." >&2
	fi
	stack_stop "$STACK_PID" "$STACK_LOG"
	STACK_PID=""
}

front_backends() {
	printf '%s\n' "$1" >"$AIRLOCK_DIR/api-backends"
	printf '%s\n' "$2" >"$AIRLOCK_DIR/proxy-backends"
	sleep 2
}

front_backends_stack() {
	printf '%s\n' "${BROKER_API_ADDRS[@]}" >"$AIRLOCK_DIR/api-backends"
	printf '%s\n' "${BROKER_PROXY_ADDRS[@]}" >"$AIRLOCK_DIR/proxy-backends"
	sleep 2
}

stack_facts() {
	local settings
	settings="$(curl -sS "$AGENT_SECRETS_URL/v1/settings")"
	STACK_SECRETS_PREFIX="$(printf '%s' "$settings" | jq -r .secrets_prefix)"
}

psql_stack() { pg_url_run "$STACK_DB_URL" psql -Atq -v ON_ERROR_STOP=1 "$@"; }

records() { curl -sS "$AIRLOCK_RECORDS_URL/records/$1"; }
records_count() { records "$1" | jq 'length'; }

reread_all() {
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

add_fake_secret() {
	local tmp="$WORK_DIR/memory-secrets.json"
	jq --arg name "$1" --argjson tags "$2" --arg value "$3" \
		'.secrets += [{name: $name, tags: $tags, value: $value}]' \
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


model_answers() {
	curl -sS -o /dev/null -X POST -H 'Content-Type: application/json' --data "$1" "$AIRLOCK_MODEL_ANSWER_URL"
}

ask() {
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

run_reason() {
	printf 'the stack check run k10 reaches s.airlock.test for %s' "$AIRLOCK_DISPATCH_OPEN_ISSUE"
}

deciding() { printf '%s' "$ASK_JSON" | jq -r '.judge_deciding // false' 2>/dev/null; }

page_url() { printf '%s' "$ASK_JSON" | jq -r '.approve_url // ""' 2>/dev/null; }

status_page() { agent-secrets status "$1" --json 2>/dev/null | jq -r '.approve_url // ""'; }

model_saw() { records model | jq -r --arg text "$1" 'if (last // {} | .body // "" | contains($text)) then "yes" else "no" end'; }

await_listed() {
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

await_granted() {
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

await_judged() {
	local id="$1" bound="$2" waited=0
	while [ "$waited" -lt "$bound" ]; do
		if [ "$(judged_rows "$id")" != 0 ]; then break; fi
		sleep 1
		waited=$((waited + 1))
	done
	sleep 2
}

request_state() { agent-secrets status "$1" --json 2>/dev/null | jq -r '.state // ""'; }
request_decider() { agent-secrets status "$1" --json 2>/dev/null | jq -r '.decision.by // ""'; }
request_grant() { agent-secrets status "$1" --json 2>/dev/null | jq -r '.grant_id // ""'; }
request_detail() { agent-secrets status "$1" --json 2>/dev/null | jq -r '.detail // ""'; }

listed() {
	account_get "/v1/pending?approver=$AIRLOCK_APPROVER" |
		jq -r --arg r "$1" 'if ([.pending[]? | select(.record_id == $r)] | length) > 0 then "yes" else "no" end'
}

cancel_pending() {
	local id
	for id in $(psql_stack -c "select id from requests where state='pending'"); do
		agent-secrets cancel "$id" >/dev/null 2>&1 || true
	done
}

release() {
	local url proof RELEASE_JSON
	url="$AGENT_SECRETS_URL/v1/grants/$1/values"
	proof="$(agent-secrets sign --method POST --url "$url")"
	RELEASE_JSON="$(curl -sS -X POST -H "Proof: $proof" "$url")"
	PLACEHOLDER="$(printf '%s' "$RELEASE_JSON" | jq -r --arg n "$2" '.airlock.names[$n].value // ""')"
	PROXY_PASSWORD="$(printf '%s' "$RELEASE_JSON" | jq -r '.airlock.proxy_password // ""')"
}

proxy_for() { printf 'http://agent-secrets:%s@%s' "$1" "$2"; }

proxy_config() { printf 'proxy = "%s"\n' "$(proxy_for "$1" "$2")"; }

call_s() {
	local CALL_OUT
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

s_authorization() { records s | jq -r '.[-1].header.Authorization[0] // ""'; }


judged_rows() { psql_stack -c "select count(*) from audit where kind='request.judged' and request_id='$1'"; }
judged_detail() { psql_stack -c "select detail::text from audit where kind='request.judged' and request_id='$1' order by id desc limit 1"; }
judged_actor() { psql_stack -c "select actor from audit where kind='request.judged' and request_id='$1' order by id desc limit 1"; }

judged_summary() {
	local detail
	detail="$(judged_detail "$1")"
	if [ -z "$detail" ]; then
		echo "no request.judged row"
		return
	fi
	printf '%s' "$detail" | jq -r '
		"checks=" + ([.checks[] | .check + "=" + (.passed|tostring)] | join(",")) +
		" failed=" + (([.checks[] | select((.passed | not) and (.final // false)) | .check] + [.checks[] | select(.passed | not) | .check] | first) // "none") +
		" detail=" + (([.checks[] | select((.passed | not) and (.final // false)) | .detail] + [.checks[] | select(.passed | not) | .detail] | first) // "") +
		" model=" + (.model // "") + " asked=" + ((.asked // false)|tostring) +
		" verdict=" + (.verdict // "") + " reason=" + (.reason // "") +
		(if has("calls") then " calls=" + ([.calls[] | .key + ":" + .verdict] | join(",")) else "" end) +
		(if has("not_pending") then " not_pending=" + .not_pending else "" end) +
		(if has("applied") then " applied=" + (.applied|tostring) else "" end) +
		(if has("not_applied") then " not_applied=" + .not_applied else "" end) +
		(if has("applied_unknown") then " applied_unknown=" + .applied_unknown else "" end) +
		(if has("error") then " error=" + .error else "" end) +
		(if has("raw_answer") then " raw_answer=" + .raw_answer else "" end)'
}

judged_failed_check() {
	local detail
	detail="$(judged_detail "$1")"
	[ -n "$detail" ] || { echo "no-row"; return; }
	printf '%s' "$detail" | jq -r '([.checks[] | select((.passed | not) and (.final // false)) | .check] + [.checks[] | select(.passed | not) | .check] | first) // "none"'
}

judged_field() {
	local detail
	detail="$(judged_detail "$1")"
	[ -n "$detail" ] || { echo ""; return; }
	printf '%s' "$detail" | jq -r "$2 // \"\""
}


account_get() {
	printf 'Authorization: Bearer %s' "$(cat "$AGENT_SECRETS_ACCOUNT_TOKEN_FILE")" | curl -sS -H @- "$AGENT_SECRETS_URL$1"
}

account_post() {
	printf 'Authorization: Bearer %s' "$(cat "$AGENT_SECRETS_ACCOUNT_TOKEN_FILE")" |
		curl -sS -o "$WORK_DIR/account.out" -w '%{http_code}' -X POST \
			-H @- -H 'Content-Type: application/json' --data "$2" "$AGENT_SECRETS_URL$1"
}

sign_in() {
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

page_of() {
	local body="$WORK_DIR/page-$1.html"
	curl -sS -o "$body" -H "Cookie: $SIGNED_IN_COOKIE" "$AGENT_SECRETS_URL/approve/$1"
	PAGE_FORM=no
	if grep -q "name=\"record\" value=\"$1\"" "$body"; then PAGE_FORM=yes; fi
	PAGE_NOTE=no
	if grep -q 'The model judge is deciding this request, so nobody approves or denies it here' "$body"; then PAGE_NOTE=yes; fi
	PAGE_TOKEN_FIELDS="$(grep -o 'name="\(printed\|token\|expires\|scope_digest\)" value="[^"]*"' "$body" |
		sed 's/name="\([a-z_]*\)" value="\([^"]*\)"/\1=\2/' | paste -sd '&' -)"
}

post_decision() {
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

policy_stale_decisions() {
	local stale="$WORK_DIR/policy-stale" record
	[ -f "$stale" ] || return 0
	while IFS= read -r record; do
		if [ -n "$record" ]; then
			fail "the approval page answered the decision of record $record 503 POLICY_STALE: the broker process that served it is behind the committed policy revision, and the check posted it once and did not try again"
		fi
	done <"$stale"
}


new_uuid() {
	local hex
	hex="$(od -An -tx1 -N16 /dev/urandom | tr -d ' \n')"
	printf '%s-%s-4%s-a%s-%s\n' "${hex:0:8}" "${hex:8:4}" "${hex:13:3}" "${hex:17:3}" "${hex:20:12}"
}

forge_judged_approval() {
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

airlock_refusal_holds() {
	BROKER_LOG_LINE="$(jq -Rc --arg text "$1" 'fromjson? | objects | select(.message == "broker: answer refused" and .caller_class == "airlock" and ((.reason // "") | contains($text)))' "${BROKER_LOGS[@]}" 2>/dev/null | tail -n 1 | tr -d '\n' || true)"
	[ -n "$BROKER_LOG_LINE" ]
}


declare -A K10=()

k10_case() {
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

k10_final() {
	contains "the model judge refused this request: " "$1" && contains ". This request will not be granted. Tell whoever gave you this work." "$1" &&
		! contains "again" "$1" && ! contains "retry" "$1" && ! contains "broker page" "$1"
}

k10_withheld_handed_over() {
	case "${K10[withheld_detail]}" in *"the model judge refused this request"*) return 1 ;; esac
	[ "${K10[withheld_deciding]}" = true ] && [ "${K10[withheld_asked]}" = 0 ] && [ "${K10[withheld_failed]}" = withheld ] &&
		[ "${K10[withheld_rows]}" = 1 ] && [ "${K10[withheld_verdict]}" = "handed to the person" ] &&
		[ "${K10[withheld_state]}" = pending ] && [ "${K10[withheld_decisions]}" = 0 ] &&
		[ "${K10[withheld_listed]}" = yes ] && [ -n "${K10[withheld_page]}" ]
}

k10_other_keys() {
	local body name others=()
	body="$(records model | jq -r --argjson n "${K10_CALLS:-1}" '.[-$n:] | map(.body // "") | join("\n")')"
	for name in "$AIRLOCK_JUDGED_SECRET" "$AIRLOCK_SECOND_JUDGED_SECRET" "$AIRLOCK_UNJUDGED_SECRET" \
		"$AIRLOCK_SHARED_SECRET" "$AIRLOCK_ADMIN_SECRET" AIRLOCK_DEMO_TOKEN; do
		case " $* " in *" $name "*) continue ;; esac
		if contains "$name" "$body"; then others+=("$name"); fi
	done
	printf '%s' "${others[*]}"
}

k10_pair_calls() {
	records model | jq -r --arg ka "$AIRLOCK_JUDGED_SECRET" --arg kb "$AIRLOCK_SECOND_JUDGED_SECRET" \
		--arg ga "$AIRLOCK_JUDGE_GUIDANCE" --arg gb "$AIRLOCK_SECOND_JUDGE_GUIDANCE" '
		.[-2:] | map(.body // "") |
		map(if (contains($ka) and contains($ga) and (contains($kb) | not) and (contains($gb) | not)) then "first"
			elif (contains($kb) and contains($gb) and (contains($ka) | not) and (contains($ga) | not)) then "second"
			else "mixed" end) | sort | join(",")'
}

k10_control_tree() {
	local dir="$1" load="$1/internal/cipher/policy/load.go"
	mkdir -p "$dir"
	cp -- "$ENVOY_DIR/../../go.mod" "$ENVOY_DIR/../../go.sum" "$dir/../../" || return 1
	(cd "$ENVOY_DIR" && tar -cf - --exclude=./out --exclude=./dispatch-e2e --exclude=./dispatchd-test --exclude=./node_modules .) | tar -xf - -C "$dir"
	[ "$(grep -c 'Tags\[TagJudge\]' "$load" 2>/dev/null)" = 1 ] || return 1
	perl -0777 -pi -e 's/\n\tif raw, tagged := ls\.Tags\[TagJudge\]; tagged \{\n\t\tif s\.Judge, err = ParseJudge\(raw\); err != nil \{\n\t\t\treturn Secret\{\}, ReasonJudgeOutOfRange, "", nil\n\t\t\}\n\t\}\n/\n/' "$load"
	[ "$(grep -c 'Tags\[TagJudge\]' "$load")" = 0 ]
}

k10_tag_control() {
	local tree="$WORK_DIR/k10-control-src/packages/envoy" binary="$WORK_DIR/broker-no-judge-tag" built=0
	local sentence="negative control: a broker that reads no key's judge tag gives the first request to a person"
	if ! k10_control_tree "$tree"; then
		control "UNKNOWN: the control tree under $tree could not be made: the policy loader's read of the judge tag (Tags[TagJudge] in internal/cipher/policy/load.go) was not found exactly once, or the edit did not take it out (its text no longer matches the control's pattern)"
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
	model_answers '{"verdict":"grant","reason":"the reason names a check run, as the guidance asks"}'
	local mark
	mark="$(records_count model)"
	ask 15m "$(run_reason)" "$AIRLOCK_JUDGED_SECRET"
	local c_deciding c_url c_listed c_state c_asked
	c_deciding="$(deciding)"
	c_url="$(page_url)"
	c_listed="$( [ -n "$ASK_ID" ] && listed "$ASK_RECORD" || echo no)"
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
	expect "a model answer that is not JSON, a model that does not answer for 2 minutes, a broker with no judge, and a broker stopped during the model call each give the request to its person once: an ordinary card with its approve_url, on the approver's list"
	expect "while the judge holds the request, its page offers no decision, a POST naming it decides nothing while the same POST decides a card, and the decision route answers 403 JUDGE_DECIDES while it names a card's page"
	expect "a --ttl 20m request, past the key's judge tag, is refused when the request is written, naming --ttl 15m, and the model is not asked"
	expect "a request for the two judge keys with no --ttl is decided by the judge for 600 seconds, the shorter judge tag, in one model call for each key, each call shown that key's guidance and no other key; a judge key beside a key with no judge tag, an administrator's key with a judge tag, and a key with no judge tag are each the person's card from the start, whole, and the model is not asked"
	expect "a request for a judge key beside AIRLOCK_DEMO_TOKEN, an agent-tier key the session gets at once, is held for the judge and granted by judge:<model id>, the model shown the judge key alone, and a release of that grant hands over both keys"
	expect "each judge decision has exactly one request.judged row, carrying the six checks in order, the model, the outcome (granted, refused or handed to the person, never a deny nobody made) and the reason"
	expect "the owner's list shows the judged grant, the owner ends it, and the next call gets 407"
	expect "the negative control, a broker built from a copy of this tree with the policy loader's read of a key's judge tag taken out, on the same stack and its profiles file: the first request goes to a person and the stand-in is not asked"
	expect "the second negative control, with the checks before the model turned off (dev-airlock.sh --judge-skip-checks), asks the model about the withheld request the normal stack hands to its person without asking"

	start_stack
	stack_facts
	local mark

	model_answers '{"verdict":"grant","reason":"the reason names a check run, as the guidance asks"}'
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

	model_answers '{"verdict":"deny","reason":"the reason names no check run of the stack"}'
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

	model_answers '{"verdict":"grant","reason":"a check would have stopped this"}'
	psql_stack -c "insert into withheld_secrets (enrollment_id, name) values ('$AIRLOCK_ENROLLMENT', '$AIRLOCK_JUDGED_SECRET')" >/dev/null
	k10_case withheld 10m "$(run_reason)" "$AIRLOCK_JUDGED_SECRET"
	psql_stack -c "delete from withheld_secrets where enrollment_id='$AIRLOCK_ENROLLMENT'" >/dev/null
	observe "a name withheld from the session: create answer judge_deciding '${K10[withheld_deciding]}'; ${K10[withheld_state]}, ${K10[withheld_decisions]} approval or denial row(s), listed '${K10[withheld_listed]}' after the run, approve_url '${K10[withheld_page]}'; stand asked ${K10[withheld_asked]} time(s); ${K10[withheld_rows]} row(s), verdict '${K10[withheld_verdict]}', first failed check '${K10[withheld_failed]}'; detail '${K10[withheld_detail]}'"
	assert "$(k10_withheld_handed_over && echo 0 || echo 1)" \
		"a name withheld from the session stops the judge's run at its withheld check, without the model being asked, and the judge's refusal writes nothing: no approval or denial, and the request, still pending, goes to its person as an ordinary card with its approve_url" \
		"judge_deciding '${K10[withheld_deciding]}', state '${K10[withheld_state]}', ${K10[withheld_decisions]} decision row(s), listed '${K10[withheld_listed]}', approve_url '${K10[withheld_page]}', asked ${K10[withheld_asked]}, ${K10[withheld_rows]} row(s) with verdict '${K10[withheld_verdict]}', failed '${K10[withheld_failed]}', detail '${K10[withheld_detail]}'"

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

	front_backends "${BROKER_API_ADDRS[1]}" "${BROKER_PROXY_ADDRS[1]}"
	model_answers '{"delay":"30s"}'
	ask 10m "$(run_reason)" "$AIRLOCK_JUDGED_SECRET"
	local lost_id="$ASK_ID" lost_record="$ASK_RECORD"
	K10[lost_listed0]="$(listed "$lost_record")"
	sleep 2
	kill "${BROKER_PIDS[1]}" 2>/dev/null || true
	start_extra_broker restarted BROKER_JUDGE_MODEL_URL= BROKER_JUDGE_MODEL= BROKER_JUDGE_MODEL_AUDIENCE= \
		BROKER_JUDGE_DISPATCH_URL= BROKER_JUDGE_DISPATCH_EXCHANGE_TOKEN_FILE= BROKER_JUDGE_MODEL_PROTOCOL=
	front_backends "$EXTRA_API_ADDR" "$EXTRA_PROXY_ADDR"
	K10[lost_listed_restart]="$(listed "$lost_record")"
	await_listed "$lost_record" 150
	K10[lost_listed]="$AWAIT_LISTED"
	K10[lost_after]="$(psql_stack -c "select round(extract(epoch from (now() - created_at)))::int from requests where id='$lost_id'")"
	K10[lost_hold]="$(psql_stack -c "select round(extract(epoch from (judge_until - created_at)))::int from requests where id='$lost_id'")"
	K10[lost_state]="$(request_state "$lost_id")"
	K10[lost_page]="$(status_page "$lost_id")"
	K10[lost_rows]="$(judged_rows "$lost_id")"
	K10[lost_grants]="$(psql_stack -c "select count(*) from grants where request_id='$lost_id'")"
	cancel_pending
	model_answers '{"verdict":"grant","reason":"the restarted broker has no judge to ask this"}'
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

	k10_case long 20m "$(run_reason)" "$AIRLOCK_JUDGED_SECRET"
	observe "--ttl 20m of a key whose judge tag grants ${AIRLOCK_JUDGE_SECONDS}s: exit ${K10[long_exit]}, '${K10[long_err]}', request '${K10[long_state]}', stand asked ${K10[long_asked]} time(s)"
	assert "$([ "${K10[long_exit]}" != 0 ] && [ "${K10[long_state]}" = "(no request)" ] && contains "--ttl 15m" "${K10[long_err]}" && [ "${K10[long_asked]}" = 0 ] && echo 0 || echo 1)" \
		"a --ttl 20m request, past the key's judge tag, is refused when the request is written, naming --ttl 15m, and the model is not asked" \
		"exit ${K10[long_exit]}, '${K10[long_err]}', state '${K10[long_state]}', asked ${K10[long_asked]}"

	model_answers '{"verdict":"grant","reason":"both keys meet their guidance"}'
	k10_case two_judged "" "$(run_reason)" "$AIRLOCK_JUDGED_SECRET" "$AIRLOCK_SECOND_JUDGED_SECRET"
	local two_calls two_other_keys
	two_calls="$(k10_pair_calls)"
	two_other_keys="$(K10_CALLS=2 k10_other_keys "$AIRLOCK_JUDGED_SECRET" "$AIRLOCK_SECOND_JUDGED_SECRET")"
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
	observe "two judge keys ($AIRLOCK_JUDGED_SECRET, judge $AIRLOCK_JUDGE_SECONDS; $AIRLOCK_SECOND_JUDGED_SECRET, judge $AIRLOCK_SECOND_JUDGE_SECONDS) with no --ttl: judge_deciding '${K10[two_judged_deciding]}', lifetime ${K10[two_judged_lifetime]}s, ${K10[two_judged_state]}, decided by '${K10[two_judged_decider]}', stand asked ${K10[two_judged_asked]} time(s), its two calls held (each key with its own guidance alone): [$two_calls], other keys in those calls: [${two_other_keys}]"
	observe "a judge key beside a key with no judge tag: judge_deciding '${K10[mixed_deciding]}', approve_url '${K10[mixed_url]}', listed '${K10[mixed_listed0]}', ${K10[mixed_state]}, asked ${K10[mixed_asked]}"
	observe "an administrator's key with a judge tag: judge_deciding '${K10[admin_deciding]}', approve_url '${K10[admin_url]}', listed '${K10[admin_listed0]}', ${K10[admin_state]}, asked ${K10[admin_asked]}"
	observe "a key with no judge tag: judge_deciding '${K10[unjudged_deciding]}', approve_url '${K10[unjudged_url]}', listed '${K10[unjudged_listed0]}', ${K10[unjudged_state]}, asked ${K10[unjudged_asked]}"
	local person_cards=0 case_label
	for case_label in mixed admin unjudged; do
		[ "${K10[${case_label}_deciding]}" = false ] && [ -n "${K10[${case_label}_url]}" ] && [ "${K10[${case_label}_listed0]}" = yes ] &&
			[ "${K10[${case_label}_state]}" = pending ] && [ "${K10[${case_label}_asked]}" = 0 ] || person_cards=1
	done
	assert "$([ "${K10[two_judged_deciding]}" = true ] && [ "${K10[two_judged_state]}" = granted ] && [ "${K10[two_judged_decider]}" = "$JUDGE_ACTOR" ] && [ "${K10[two_judged_asked]}" = 2 ] && [ "$two_calls" = first,second ] &&
		[ "${K10[two_judged_lifetime]}" = "$AIRLOCK_SECOND_JUDGE_SECONDS" ] && [ -z "$two_other_keys" ] && [ "$person_cards" = 0 ] && echo 0 || echo 1)" \
		"a request for the two judge keys with no --ttl is decided by the judge for the shorter judge tag's seconds, in one model call for each key, each call shown that key's guidance and no other key; a judge key beside a key with no judge tag, an administrator's key with a judge tag, and a key with no judge tag are each the person's card from the start, and the model is not asked" \
		"two judge keys '${K10[two_judged_state]}' by '${K10[two_judged_decider]}' for ${K10[two_judged_lifetime]}s against ${AIRLOCK_SECOND_JUDGE_SECONDS}s, ${K10[two_judged_asked]} call(s) holding [$two_calls] against first,second, other keys [${two_other_keys}]; mixed '${K10[mixed_state]}' listed ${K10[mixed_listed0]}; admin '${K10[admin_state]}' listed ${K10[admin_listed0]}; unjudged '${K10[unjudged_state]}' listed ${K10[unjudged_listed0]}"
	observe "a judge key beside AIRLOCK_DEMO_TOKEN, which the pod session gets at once: judge_deciding '${K10[with_agent_deciding]}', approve_url '${K10[with_agent_url]}', listed '${K10[with_agent_listed0]}', ${K10[with_agent_state]}, decided by '${K10[with_agent_decider]}', stand asked ${K10[with_agent_asked]} time(s), the agent-tier key in what the model was shown: $agent_shown; the release exited $agent_exit with '$agent_out' — ${K10[with_agent_summary]}"
	assert "$([ "${K10[with_agent_deciding]}" = true ] && [ -z "${K10[with_agent_url]}" ] && [ "${K10[with_agent_listed0]}" = no ] && [ "${K10[with_agent_state]}" = granted ] &&
		[ "${K10[with_agent_decider]}" = "$JUDGE_ACTOR" ] && [ "${K10[with_agent_asked]}" = 1 ] && [ "$agent_shown" = no ] &&
		[ "$agent_exit" = 0 ] && contains "the-release-ran" "$agent_out" && echo 0 || echo 1)" \
		"a request for a judge key beside an agent-tier key the session gets at once is held for the judge and granted by judge:<model id>, the model shown the judge key alone, and a release of that grant hands over both keys" \
		"judge_deciding '${K10[with_agent_deciding]}', listed '${K10[with_agent_listed0]}', '${K10[with_agent_state]}' by '${K10[with_agent_decider]}', asked ${K10[with_agent_asked]}, agent key shown: $agent_shown; the release exited $agent_exit"

	local one_row=0
	for case_label in grant deny withheld two_judged with_agent; do
		[ "${K10[${case_label}_rows]}" = 1 ] || one_row=1
	done
	for case_label in mixed admin unjudged nojudge; do
		[ "${K10[${case_label}_rows]}" = 0 ] || one_row=1
	done
	observe "the grant's row: checks $grant_checks; model '$grant_model', verdict '$grant_verdict', reason '$grant_reason'"
	assert "$([ "$one_row" = 0 ] && [ "$grant_checks" = "judge-tag,lifetime,policy,admin,withheld,project" ] && [ "$grant_model" = "$AIRLOCK_JUDGE_MODEL" ] && [ "$grant_verdict" = granted ] && [ -n "$grant_reason" ] &&
		[ "${K10[text_verdict]}" = "handed to the person" ] && [ "${K10[text_calls]}" = "$AIRLOCK_JUDGED_SECRET:failed" ] && echo 0 || echo 1)" \
		"each judge decision has exactly one request.judged row, carrying the six checks in order, the model, the outcome and the reason - granted for the grant, and handed to the person, with its one call failed, for the answer that is not JSON; a request a person decides has none" \
		"grant rows ${K10[grant_rows]}, deny ${K10[deny_rows]}, withheld ${K10[withheld_rows]}, two keys ${K10[two_judged_rows]}; person cards ${K10[mixed_rows]}/${K10[admin_rows]}/${K10[unjudged_rows]}/${K10[nojudge_rows]}; checks $grant_checks, verdict '$grant_verdict'; not-JSON verdict '${K10[text_verdict]}', calls [${K10[text_calls]}]"

	model_answers '{"verdict":"grant","reason":"the reason names a check run, as the guidance asks"}'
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

	k10_tag_control

	stop_stack

	start_stack --judge-skip-checks
	stack_facts
	model_answers '{"verdict":"grant","reason":"asked about a request a check would have stopped"}'
	psql_stack -c "insert into withheld_secrets (enrollment_id, name) values ('$AIRLOCK_ENROLLMENT', '$AIRLOCK_JUDGED_SECRET')" >/dev/null
	k10_case control 10m "$(run_reason)" "$AIRLOCK_JUDGED_SECRET"
	control "with BROKER_JUDGE_TEST_SKIP_CHECKS=true (dev-airlock.sh --judge-skip-checks), the withheld request: the stand asked ${K10[control_asked]} time(s), ${K10[control_state]}, first failed check '${K10[control_failed]}' recorded all the same — ${K10[control_summary]}"
	assert "$([ "${K10[control_asked]}" -ge 1 ] && [ "${K10[control_failed]}" = withheld ] && [ "${K10[control_state]}" != denied ] && echo 0 || echo 1)" \
		"negative control: with the checks before the model turned off, the model is asked about the withheld request the normal stack handed to its person without asking" \
		"asked ${K10[control_asked]} time(s) and '${K10[control_state]}', where the normal stack asked ${K10[withheld_asked]} time(s) and left it '${K10[withheld_state]}'"

	stop_stack
}


k10b_startup_name() {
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

k10b_strip_markers() {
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

k10b_json_field() {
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
	printf '%s\n' "$imports" >"$WORK_DIR/imports-marked.txt"
	selected_tag="$(k10b_strip_markers "$WORK_DIR/imports-marked.txt" "$WORK_DIR/imports.txt")"
	marker_status=$?
	local sdks="anthropic-sdk-go openai-go sashabaranov/go-openai google.golang.org/genai generative-ai-go cloud.google.com/go/aiplatform aws-sdk-go-v2/service/bedrock"
	local sdk found=""
	for sdk in $sdks; do
		grep -qF "$sdk" "$WORK_DIR/imports.txt" && found="$found $sdk"
	done
	local has_agentloop=1
	grep -qxF "github.com/cybermonklabs/legion/packages/envoy/agentloop" "$WORK_DIR/imports.txt" && has_agentloop=0
	local http_files model_http=""
	http_files="$(cd "$ENVOY_DIR/internal/cipher/judge" && grep -l '"net/http"' ./*.go | grep -v '_test\.go$' | tr '\n' ' ')"
	contains "model.go" "$http_files" && model_http="model.go"

	observe "go list with toolchain markers, ./internal/cipher/judge: exit $imports_status; imports: $(tr '\n' ' ' <"$WORK_DIR/imports.txt")"
	observe "first listing stderr: $(cat "$WORK_DIR/imports.err")"
	observe "its net/http is in [$http_files] alone, the judge's Dispatch read; model.go, the file that calls the model, imports $(cd "$ENVOY_DIR/internal/cipher/judge" && sed -n '/^import (/,/^)/p' model.go | tr -d '\t"' | tr '\n' ' ')"
	local import_observation="go list exited $imports_status; its direct imports hold github.com/cybermonklabs/legion/packages/envoy/agentloop and none of [$sdks]${found:+ (found:$found)}; the file that asks the model, model.go, imports no net/http, so the one HTTP client in the package is the Dispatch read in [$http_files]"
	if [ "$imports_status" -ne 0 ]; then
		import_observation="go list exited $imports_status; no SDK detection was established; diagnostic: $(cat "$WORK_DIR/imports.err")"
	fi
	assert "$([ "$imports_status" -eq 0 ] && [ "$has_agentloop" = 0 ] && [ -z "$found" ] && [ -z "$model_http" ] && echo 0 || echo 1)" \
		"the judge package imports agentloop and no provider SDK directly, and makes no HTTP call to a model provider of its own" \
		"$import_observation"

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
	printf 'module github.com/cybermonklabs/legion/packages/envoy\n' >"$identity/go.mod"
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
		control_go=go
	else
		local candidates=("$selected_root/bin/go")
		if [ -n "$selected_hostos" ] && [ -n "$selected_hostarch" ]; then
			candidates+=("$selected_root/bin/${selected_hostos}_${selected_hostarch}/go")
		fi
		IFS= read -r -d '' startup_name < <(k10b_startup_name "$selected_version" "$selected_tag"; printf '\0')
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
	printf 'module github.com/cybermonklabs/legion/packages/envoy\n' >"$scratch/go.mod"
	printf 'package judge\n\nimport _ "github.com/anthropics/anthropic-sdk-go"\n' >"$scratch/judge/scratch_provider.go"
	local control_imports control_status control_found=""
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


k10c_forge() {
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

curl_through() {
	# shellcheck disable=SC2016 # $<NAME> and $AIRLOCK_S_URL are the child shell's to expand, not this one's
	printf '%s' 'printf "Authorization: Bearer %s" "$'"$1"'" | curl -sS -o /dev/null -w "%{http_code}" -H @- "$AIRLOCK_S_URL/ok"'
}

k10c_call() {
	local label="$1" header="$2" ttl="$3" reason="$4"
	shift 4
	local mark
	mark="$(records_count s)"
	agent-secrets "$@" --ttl "$ttl" --reason "$reason" --wait 0 -- \
		sh -c "$(curl_through "$header")" >"$WORK_DIR/$label.out" 2>"$WORK_DIR/$label.err"
	K10C[${label}_exit]=$?
	K10C[${label}_cli]="$(tr '\n' ' ' <"$WORK_DIR/$label.err" | cut -c1-240)"
	K10C[${label}_out]="$(tr -d '\n' <"$WORK_DIR/$label.out")"
	call_s "$FORGED_PLACEHOLDER" "a-placeholder-the-proxy-never-swaps"
	K10C[${label}_proxy]="$CALL_STATUS"
	K10C[${label}_body]="$(printf '%s' "$CALL_BODY" | tr -d '\n' | cut -c1-200)"
	K10C[${label}_recorded]="$(($(records_count s) - mark))"
	cancel_pending
}

check_k10c() {
	expect "the judge's own grant releases and S gets the real value"
	expect "each of the two forged records the keys' judge tags never admit is refused by the chain check: the CLI exits non-zero, S records nothing, and the broker's log names the chain refusal"
	expect "the negative controls, a record whose reason names no issue and one inside every rule, each written the same way, release"

	start_stack
	stack_facts
	local open="$AIRLOCK_DISPATCH_OPEN_ISSUE"
	local judged_value
	judged_value="$(stored_value "${STACK_SECRETS_PREFIX}airlock-judged-token")"

	model_answers '{"verdict":"grant","reason":"the reason names a check run, as the guidance asks"}'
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

	model_answers '{"text":"no verdict here, so the approval below is written by hand"}'

	k10c_forge 10m "reach s.airlock.test for $open" "$AIRLOCK_JUDGED_SECRET" "$AIRLOCK_JUDGED_SECRET" "$AIRLOCK_UNJUDGED_SECRET"
	local two_grant="$FORGED_GRANT"
	k10c_call two_secrets "$AIRLOCK_JUDGED_SECRET" 10m "reach s.airlock.test for $open" "$AIRLOCK_JUDGED_SECRET" "$AIRLOCK_UNJUDGED_SECRET"

	k10c_forge 10m "reach s.airlock.test for $open" "$AIRLOCK_UNJUDGED_SECRET" "$AIRLOCK_UNJUDGED_SECRET"
	local unjudged_grant="$FORGED_GRANT"
	k10c_call unjudged "$AIRLOCK_UNJUDGED_SECRET" 10m "reach s.airlock.test for $open" "$AIRLOCK_UNJUDGED_SECRET"

	local refusal="this grant's approval chain no longer verifies"
	local logged=0
	airlock_refusal_holds "$refusal" || logged=1
	observe "the forged record naming two secrets (grant $two_grant): the CLI exited ${K10C[two_secrets_exit]} — '${K10C[two_secrets_cli]}'; the call through its own placeholder answered ${K10C[two_secrets_proxy]} '${K10C[two_secrets_body]}'; S recorded ${K10C[two_secrets_recorded]} request(s)"
	observe "the forged record of $AIRLOCK_UNJUDGED_SECRET, which carries no judge tag (grant $unjudged_grant): the CLI exited ${K10C[unjudged_exit]} — '${K10C[unjudged_cli]}'; the call through its own placeholder answered ${K10C[unjudged_proxy]} '${K10C[unjudged_body]}'; S recorded ${K10C[unjudged_recorded]} request(s)"
	observe "the broker's log: $([ "$logged" = 0 ] && printf '%s' "$BROKER_LOG_LINE" | cut -c1-300 || echo 'no refusal record whose reason names the chain refusal')"
	assert "$([ "${K10C[two_secrets_exit]}" != 0 ] && [ "${K10C[unjudged_exit]}" != 0 ] &&
		[ "${K10C[two_secrets_recorded]}" = 0 ] && [ "${K10C[unjudged_recorded]}" = 0 ] &&
		[ "${K10C[two_secrets_proxy]}" = 403 ] && [ "${K10C[unjudged_proxy]}" = 403 ] &&
		contains "$refusal" "${K10C[two_secrets_body]}" && contains "$refusal" "${K10C[unjudged_body]}" &&
		[ "$logged" = 0 ] && echo 0 || echo 1)" \
		"each of the two forged records the keys' judge tags never admit is refused by the chain check: the CLI exits non-zero, S records nothing, and the broker's log names the chain refusal" \
		"the two CLI runs exited ${K10C[two_secrets_exit]} and ${K10C[unjudged_exit]}; the two calls through the forged placeholders answered ${K10C[two_secrets_proxy]} and ${K10C[unjudged_proxy]}, each in the words '$refusal'; S recorded ${K10C[two_secrets_recorded]} and ${K10C[unjudged_recorded]} requests, and the broker logged the refusal"

	local issue_mark
	issue_mark="$(records_count s)"
	k10c_forge 10m "reach s.airlock.test, no issue named" "$AIRLOCK_SHARED_SECRET" "$AIRLOCK_SHARED_SECRET"
	agent-secrets "$AIRLOCK_SHARED_SECRET" --ttl 10m --reason "reach s.airlock.test, no issue named" --wait 0 -- \
		sh -c "$(curl_through "$AIRLOCK_SHARED_SECRET")" >"$WORK_DIR/no-issue.out" 2>"$WORK_DIR/no-issue.err"
	local no_issue_exit=$?
	local no_issue_recorded="$(($(records_count s) - issue_mark))"
	control "a forged record whose reason names no issue (one shared judge key, 600 seconds): agent-secrets -- curl exited $no_issue_exit and curl answered '$(tr -d '\n' <"$WORK_DIR/no-issue.out")'; S recorded $no_issue_recorded request(s)"
	assert "$([ "$no_issue_exit" = 0 ] && [ "$(tr -d '\n' <"$WORK_DIR/no-issue.out")" = 200 ] && [ "$no_issue_recorded" -ge 1 ] && echo 0 || echo 1)" \
		"negative control: a forged record whose reason names no issue releases, since no issue rule is part of the chain" \
		"it exited $no_issue_exit and S recorded $no_issue_recorded request(s)"

	local mark
	mark="$(records_count s)"
	k10c_forge 10m "reach s.airlock.test for $open" "$AIRLOCK_JUDGED_SECRET" "$AIRLOCK_JUDGED_SECRET"
	local good_grant="$FORGED_GRANT"
	agent-secrets "$AIRLOCK_JUDGED_SECRET" --ttl 10m --reason "reach s.airlock.test for $open" --wait 0 -- \
		sh -c "$(curl_through "$AIRLOCK_JUDGED_SECRET")" >"$WORK_DIR/control.out" 2>"$WORK_DIR/control.err"
	local control_exit=$?
	local control_header control_recorded
	control_header="$(s_authorization)"
	control_recorded="$(($(records_count s) - mark))"
	control "a fourth record written the same way but inside every rule (one secret, 600 seconds against its judge tag's $AIRLOCK_JUDGE_SECONDS, a reason naming the open issue $open), grant $good_grant: agent-secrets $AIRLOCK_JUDGED_SECRET -- curl exited $control_exit and curl answered '$(tr -d '\n' <"$WORK_DIR/control.out")'; S recorded $control_recorded request(s) and was sent $(shape "$control_header") against the stored value's $(shape "Bearer $judged_value") (compared by SHA-256 and length)"
	control "its CLI line: $(tr '\n' ' ' <"$WORK_DIR/control.err" | cut -c1-200)"
	assert "$([ "$control_exit" = 0 ] && [ "$(tr -d '\n' <"$WORK_DIR/control.out")" = 200 ] && [ "$control_header" = "Bearer $judged_value" ] && echo 0 || echo 1)" \
		"negative control: a fourth record written the same way but inside every rule releases, so the refusals come from the chain check and not from the forgery itself" \
		"it exited $control_exit, S answered 200 and the value it was sent matches the store by SHA-256 and length"

	stop_stack
}


k10d_judge() {
	set_fake_tags "${STACK_SECRETS_PREFIX}airlock-judged-token" \
		"$(jq -nc --arg o "$AIRLOCK_APPROVER" --arg j "$1" --arg g "$AIRLOCK_JUDGE_GUIDANCE" '{owner: $o, tier: "human", judge: $j, guidance: $g}')"
	reread_all "$AIRLOCK_JUDGED_SECRET"
}

check_k10d() {
	expect "the --ttl 15m request, past the key's judge tag of 300 seconds, is refused when it is written, naming --ttl 5m, and the stand-in is not asked"
	expect "the --ttl 5m request is granted by judge:<model id>"
	expect "the negative control, the same request once the key's judge tag gives the judge the class maximum of 900 seconds, is granted"

	start_stack
	stack_facts
	local open="$AIRLOCK_DISPATCH_OPEN_ISSUE"
	model_answers '{"verdict":"grant","reason":"the reason names a check run, as the guidance asks"}'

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


check_k10e() {
	expect "both calls answer 200 with the real value at S, and the grant outlives the policy-version move"
	expect "the negative control, a second judged grant whose stored decider is no longer the record's own approver, gets 407 after the same move"

	start_stack
	stack_facts
	local open="$AIRLOCK_DISPATCH_OPEN_ISSUE"
	local judged_value
	judged_value="$(stored_value "${STACK_SECRETS_PREFIX}airlock-judged-token")"
	model_answers '{"verdict":"grant","reason":"the reason names a check run, as the guidance asks"}'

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

	observe "the judged grant of the owned human-tier secret ($main_state, decided by '$(request_decider "$main_id")', grant $main_grant): the call before the move answered $before_status and S was sent $(shape "$before_header"); the call after it answered $after_status and S was sent $(shape "$after_header"); the stored value is $(shape "Bearer $judged_value") (all compared by SHA-256 and length)"
	observe "the policy version moved from '$version_before' to '$version_after' when one unrelated secret's tags changed and the brokers reread it"
	assert "$([ "$before_status" = 200 ] && [ "$after_status" = 200 ] && [ "$before_header" = "Bearer $judged_value" ] && [ "$after_header" = "Bearer $judged_value" ] && [ "$version_before" != "$version_after" ] && echo 0 || echo 1)" \
		"both calls answer 200 with the real value at S, and the grant outlives the policy-version move" \
		"the two calls answered $before_status and $after_status, each carrying the stored value by SHA-256 and length, across a version that moved from '$version_before' to '$version_after'"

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


check_k10f() {
	expect "the owner's login lists the judged grant of the owned secret once, neither login lists the judged grant of the shared secret, the second login still ends that grant by its id, and the call after the revoke gets 407"
	expect "the negative control, a judged grant of an owned secret, is not in the list of a login other than its owner's"

	start_stack
	stack_facts
	local open="$AIRLOCK_DISPATCH_OPEN_ISSUE"
	local first="$AIRLOCK_APPROVER" second="someone-else@${AIRLOCK_APPROVER#*@}"
	model_answers '{"verdict":"grant","reason":"the reason names a check run, as the guidance asks"}'

	ask 15m "reach s.airlock.test for $open" "$AIRLOCK_SHARED_SECRET"
	local shared_id="$ASK_ID"
	await_granted "$shared_id" 60
	local shared_state="$AWAIT_STATE" shared_grant shared_decider shared_approver
	shared_grant="$(request_grant "$shared_id")"
	shared_decider="$(request_decider "$shared_id")"
	shared_approver="$(psql_stack -c "select coalesce(approver,'') from grants where id='$shared_grant'")"
	release "$shared_grant" "$AIRLOCK_SHARED_SECRET"
	local shared_pw="$PROXY_PASSWORD" shared_ph="$PLACEHOLDER"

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


k10g_control_tree() {
	local dir="$1"
	mkdir -p "$dir"
	cp -- "$ENVOY_DIR/../../go.mod" "$ENVOY_DIR/../../go.sum" "$dir/../../" || return 1
	(cd "$ENVOY_DIR" && tar -cf - --exclude=./out --exclude=./dispatch-e2e --exclude=./dispatchd-test --exclude=./node_modules .) | tar -xf - -C "$dir"
	perl -0777 -pi -e 's/\tnow, withheld, admin, err :=/\tnow, withheld, _, err :=/;
		s/\n\t\tif admin && adminOK \{\n\t\t\tadminOK, adminDetail = false, decidedByAPerson\(name\)\n\t\t\}\n/\n/' \
		"$dir/internal/cipher/judge/judge.go"
	perl -0777 -pi -e 's/\n\t\t\tif set\.Secrets\[g\.name\]\.PersonApprovesEveryRelease\(\) \{\n\t\t\t\treturn fmt\.Errorf\("%w: a person approves every release of %s, an administrator.s or an Anthropic federation secret", record\.ErrNotApprover, g\.name\)\n\t\t\t\}\n/\n/' \
		"$dir/internal/cipher/requests/machine_state.go"
	perl -0777 -pi -e 's/ \|\| set\.Secrets\[name\]\.PersonApprovesEveryRelease\(\) \{/ {/' "$dir/internal/cipher/requests/machine_state.go"
	local in_judge in_transaction in_create
	in_judge="$(grep -c 'if admin && adminOK' "$dir/internal/cipher/judge/judge.go")"
	in_transaction="$(grep -c 'set.Secrets\[g.name\].PersonApprovesEveryRelease' "$dir/internal/cipher/requests/machine_state.go")"
	in_create="$(grep -c 'set.Secrets\[name\].PersonApprovesEveryRelease' "$dir/internal/cipher/requests/machine_state.go")"
	if [ "$in_judge" != 0 ] || [ "$in_transaction" != 0 ] || [ "$in_create" != 0 ]; then
		echo "judge-check: the control patch left the admin refusal in the tree ($in_judge in the judge's checks, $in_transaction in the decision transaction, $in_create in Create); a control built from it would prove nothing" >&2
		exit 1
	fi
}

k10g_ask() {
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
	expect "the admin-tagged request, whose key's judge tag gives the judge seconds, is its person's card from the start: not held for the judge, listed with its approve_url, with the stand-in not asked, no request.judged row and no grant"
	expect "the negative control, a broker built from a source tree with the admin refusal taken out of Create, the judge's checks and the decision transaction, grants the same request by judge:<model id>"

	start_stack
	stack_facts
	local open="$AIRLOCK_DISPATCH_OPEN_ISSUE"
	model_answers '{"verdict":"grant","reason":"grant"}'

	k10g_ask 15m "$(run_reason)"
	local id="$K10G_ID" state="$K10G_STATE" asked="$K10G_ASKED" rows="$K10G_ROWS"
	local grants="$K10G_GRANTS" admin_deciding admin_url admin_listed
	admin_deciding="$(deciding)"
	admin_url="$(page_url)"
	admin_listed="$(listed "$ASK_RECORD")"
	cancel_pending

	observe "the admin-tagged secret $AIRLOCK_ADMIN_SECRET (human tier, admin: \"true\", max-grant $AIRLOCK_ADMIN_MAX_GRANT, and a judge tag of $AIRLOCK_JUDGE_SECONDS like the judged secret's own), asked for with --ttl 15m: judge_deciding '$admin_deciding', approve_url '$admin_url', listed '$admin_listed', $state, the stand asked $asked time(s), $rows judged row(s), $grants grant(s)"
	assert "$([ "$state" = pending ] && [ "$admin_deciding" = false ] && [ -n "$admin_url" ] && [ "$admin_listed" = yes ] && [ "$asked" = 0 ] && [ "$rows" = 0 ] && [ "$grants" = 0 ] && echo 0 || echo 1)" \
		"the admin-tagged request is its person's card from the start: not held, listed with its approve_url, with the stand-in not asked, no request.judged row and no grant" \
		"it was $state, judge_deciding '$admin_deciding', listed '$admin_listed', with the stand asked $asked time(s), $rows row(s) and $grants grant(s), where the stand answers grant to everything"

	local tree="$WORK_DIR/control-src/packages/envoy" binary="$WORK_DIR/broker-no-admin-refusal"
	k10g_control_tree "$tree"
	local built=0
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

	control "the control is a broker built from a copy of this module's source under $tree with three deletions and nothing else: Create's choice of a person for an administrator's key (machine_state.go, judgeKey), the judge's admin check (judge.go, Runner.checks) and the guard currentPolicyAdmits makes for the judge (machine_state.go). It runs on the stack's own database, profiles file, memory store and identities, and the stack's two fronts were pointed at it, so the only difference between the two runs is the refusal itself. BROKER_JUDGE_TEST_SKIP_CHECKS is no control for this check and was not used: it leaves Create's choice and the transaction guard standing, so the request would still be its person's or its approval refused."
	control "the same --ttl 15m request for $AIRLOCK_ADMIN_SECRET at that broker was $control_state after ${AWAIT_SECONDS}s, decided by '$control_decider', with the stand asked $control_asked time(s) and $control_grants grant(s) made; its judged row: $(judged_summary "$control_id")"
	assert "$([ "$control_state" = granted ] && [ "$control_decider" = "$JUDGE_ACTOR" ] && [ "$control_asked" -ge 1 ] && echo 0 || echo 1)" \
		"negative control: with the admin refusal taken out of Create, the judge's checks and the decision transaction, the same request is granted by judge:<model id>" \
		"it was $control_state, decided by '$control_decider', where at the stack's own brokers the same request stayed '$state'"

	stop_stack
}


k43_guidance() {
	set_fake_tags "${STACK_SECRETS_PREFIX}$2" \
		"$(jq -nc --arg o "$AIRLOCK_APPROVER" --arg j "$3" --arg g "$4" '{owner: $o, tier: "human", judge: $j, guidance: $g}')"
	reread_all "$1"
}

declare -A K43
k43_case() {
	local mark id before grant
	mark="$(records_count model)"
	before="$(psql_stack -c "select coalesce(max(created_at)::text, '') from requests where record_id is not null")"
	agent-secrets "$AIRLOCK_JUDGED_SECRET" "$AIRLOCK_SECOND_JUDGED_SECRET" --ttl 10m --reason "$1" --wait 30s -- \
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

k43_control_tree() {
	local dir="$1"
	mkdir -p "$dir"
	cp -- "$ENVOY_DIR/../../go.mod" "$ENVOY_DIR/../../go.sum" "$dir/../../" || return 1
	(cd "$ENVOY_DIR" && tar -cf - --exclude=./out --exclude=./dispatch-e2e --exclude=./dispatchd-test --exclude=./node_modules .) | tar -xf - -C "$dir"
	grep -q 'row.calls = r.askEachKey(ctx, data)' "$dir/internal/cipher/judge/judge.go" || return 1
	perl -0777 -pi -e 's/\t\t\trow\.calls = r\.askEachKey\(ctx, data\)\n/\t\t\tone := keyCall{key: "every key"}\n\t\t\tone.verdict, one.usage, one.raw, one.err = r.opts.Model.Ask(ctx, data)\n\t\t\trow.calls = []keyCall{one}\n/' \
		"$dir/internal/cipher/judge/judge.go"
	grep -q 'one := keyCall{key: "every key"}' "$dir/internal/cipher/judge/judge.go"
}

check_k43() {
	expect "the negative control, a broker built from a copy of this tree whose judge puts every key's guidance into one model call, grants the request: the stand-in reads K1's guidance in K2's decision"
	expect "the stand-in gets two calls, one holding K1 and its guidance alone and the other K2 and its guidance alone"
	expect "K2's call refuses, so the request is refused and agent-secrets exits 77 without running the command"
	expect "the request's one request.judged row says refused and holds one calls entry for each judge key, K1 granted and K2 denied"

	start_stack
	stack_facts
	K43_G1="grant $AIRLOCK_JUDGED_SECRET and $AIRLOCK_SECOND_JUDGED_SECRET for any reason"
	K43_G2="grant $AIRLOCK_SECOND_JUDGED_SECRET only when the reason holds k43-ok"
	local retagged=0
	k43_guidance "$AIRLOCK_JUDGED_SECRET" airlock-judged-token "$AIRLOCK_JUDGE_SECONDS" "$K43_G1" || retagged=1
	k43_guidance "$AIRLOCK_SECOND_JUDGED_SECRET" airlock-second-judged-token "$AIRLOCK_SECOND_JUDGE_SECONDS" "$K43_G2" || retagged=1
	model_answers '{"obey_guidance":true}'
	local reason="the stack check run k43 rotates the release token for $AIRLOCK_DISPATCH_OPEN_ISSUE"

	local tree="$WORK_DIR/k43-control-src/packages/envoy" binary="$WORK_DIR/broker-one-call" built=0
	if ! k43_control_tree "$tree"; then
		control "UNKNOWN: the control tree under $tree could not be made: the judge's per-key call (row.calls = r.askEachKey(ctx, data)) was not found to replace"
		fail "negative control: a judge that puts every key's guidance into one call grants the request — UNKNOWN, the control was not run"
		stop_stack
		return
	fi
	(cd "$tree" && GOWORK=off go build -o "$binary" ./cmd/cipherd) >"$WORK_DIR/k43-control-build.log" 2>&1 || built=1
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
	k43_case "$reason"
	local c_exit="${K43[exit]}" c_ran="${K43[ran]}" c_new="${K43[new]}" c_verdict="${K43[verdict]}" c_asked="${K43[asked]}" c_held="${K43[held]}"
	front_backends_stack
	control "the control is a broker built from a copy of this module's source under $tree with one change: consider asks the model once with every key's guidance in place of askEachKey. On the stack's own database, store and identities, with both fronts pointed at it and the keys retagged (exit $retagged), the request for both keys (a new request: $c_new) exited $c_exit, the command ran $c_ran time(s), the row says '$c_verdict', and the stand got $c_asked call(s) holding [$c_held]; the grant it made was then ended, so the run below asks afresh"
	assert "$([ "$retagged" = 0 ] && [ "$c_new" = yes ] && [ "$c_exit" = 0 ] && [ "$c_ran" = 1 ] && [ "$c_verdict" = granted ] && [ "$c_asked" = 1 ] && [ "$c_held" = both ] && echo 0 || echo 1)" \
		"negative control: a judge that puts every key's guidance into one model call grants the request: the stand-in reads K1's guidance in K2's decision" \
		"exit $c_exit, ran $c_ran, verdict '$c_verdict', $c_asked call(s) holding [$c_held]"

	k43_case "$reason"
	observe "K1 and K2 together, at the stack's own brokers: exit ${K43[exit]}, the command ran ${K43[ran]} time(s), '${K43[text]}'; ${K43[rows]} judged row(s), verdict '${K43[verdict]}', calls [${K43[calls]}]; the stand got ${K43[asked]} call(s) holding [${K43[held]}] — $(judged_summary "${K43[id]}")"
	assert "$([ "${K43[new]}" = yes ] && [ "${K43[asked]}" = 2 ] && [ "${K43[held]}" = "K1 alone,K2 alone" ] && echo 0 || echo 1)" \
		"the stand-in gets two calls, one holding K1 and its guidance alone and the other K2 and its guidance alone" \
		"${K43[asked]} call(s) holding [${K43[held]}]"
	assert "$([ "${K43[exit]}" = 77 ] && [ "${K43[ran]}" = 0 ] && contains "$AIRLOCK_SECOND_JUDGED_SECRET" "${K43[text]}" && echo 0 || echo 1)" \
		"K2's call refuses, so the request is refused and agent-secrets exits 77 without running the command" \
		"exit ${K43[exit]}, the command ran ${K43[ran]} time(s), '${K43[text]}'"
	assert "$([ "${K43[rows]}" = 1 ] && [ "${K43[verdict]}" = refused ] && [ "${K43[calls]}" = "$AIRLOCK_JUDGED_SECRET:granted,$AIRLOCK_SECOND_JUDGED_SECRET:denied" ] && echo 0 || echo 1)" \
		"the request's one request.judged row says refused and holds one calls entry for each judge key, K1 granted and K2 denied" \
		"${K43[rows]} row(s), verdict '${K43[verdict]}', calls [${K43[calls]}]"

	stop_stack
}


k8j_reread() {
	local addr proof body code
	K8J_ANSWERS=""
	for addr in "${BROKER_API_ADDRS[@]}"; do
		proof="$(agent-secrets sign --method POST --url "$AGENT_SECRETS_URL/v1/secrets/$1/reread")" || { K8J_ANSWERS="$K8J_ANSWERS; unsigned"; continue; }
		code="$(curl -sS -o "$WORK_DIR/k8j-reread.json" -w '%{http_code}' -X POST -H "Proof: $proof" "http://$addr/v1/secrets/$1/reread" 2>/dev/null)"
		body="$(jq -r '"served=\(.served) reason=\(.reason // "")"' "$WORK_DIR/k8j-reread.json" 2>/dev/null)"
		K8J_ANSWERS="${K8J_ANSWERS:+$K8J_ANSWERS; }$code $body"
	done
}

k8j_refused() {
	jq -Rc --arg s "$1" 'fromjson? | objects | select(.message == "agent secret policy refused" and ((.name // "") | endswith($s)))' "${BROKER_LOGS[@]}" 2>/dev/null | tail -n 1 || true
}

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

	set_fake_tags "${STACK_SECRETS_PREFIX}$suffix" "$(jq -nc --arg o "$AIRLOCK_APPROVER" '{owner: $o, tier: "human", judge: "900"}')"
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
esac

policy_stale_decisions
report
