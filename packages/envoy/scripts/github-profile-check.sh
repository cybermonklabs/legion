#!/usr/bin/env bash




set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
# shellcheck source=packages/envoy/scripts/lib/rig-banner.sh
source "$SCRIPT_DIR/lib/rig-banner.sh"
# shellcheck source-path=SCRIPTDIR source=lib/await.sh
source "$SCRIPT_DIR/lib/await.sh"

usage() {
	cat <<'EOF'
usage: [DEV_BROKER_POSTGRES_URL=postgres://<user>@<host>:<port>/<database>] \
         github-profile-check.sh [--keep-stack]

Runs checks p1 to p6 of the broker's named GitHub profiles on a local stack of its own and prints
one PASS or FAIL line for each property they name.

  --keep-stack   leave the stack and this run's work directory up, to look at a failure with
  --help         print this

DEV_BROKER_BROKER_BIN names a broker binary to run in place of the one the stack builds, which is
how the negative control swaps the broker, and DEV_BROKER_PROFILES_WITHOUT_NAMESPACES=1, which
that control sets too, is how it drops the namespaces list and github.demo.app for that broker:
it has the stack write its profiles file without them, and without policy_store, for a broker that
reads neither.

It exits 0 only when every property passed, 1 when one did not, 2 on a usage error and 3 when
the stack did not start (UNKNOWN).
EOF
}

KEEP_STACK=false
while [ $# -gt 0 ]; do
	case "$1" in
	--keep-stack) KEEP_STACK=true ;;
	--help | -h)
		usage
		exit 0
		;;
	*)
		echo "github-profile-check: unexpected argument $1" >&2
		usage >&2
		exit 2
		;;
	esac
	shift
done

INSTALLATION_PERMISSIONS="acme-org=actions:read,checks:read,contents:read,issues:write,metadata:read,pull_requests:read,statuses:write,administration:read,members:read ada=metadata:read"
APP_CUT='{"contents":"read","issues":"read","metadata":"read","pull_requests":"read","statuses":"write"}'
APP_LEFT_OUT="contents:write pull_requests:write workflows"
READ_CUT='{"actions":"read","checks":"read","contents":"read","issues":"read","metadata":"read","pull_requests":"read","statuses":"read"}'

WORK_DIR="$(mktemp -d "${TMPDIR:-/tmp}/github-profile-check.XXXXXX")"
STACK_LOG="$WORK_DIR/stack.log"
KEY_DIR="$WORK_DIR/session-key"
CHILD="$WORK_DIR/child.sh"
STACK_PID=""

cleanup() {
	if [ "$KEEP_STACK" = true ] && [ -n "$STACK_PID" ]; then
		echo "github-profile-check: the stack is still up (dev-broker.sh pid $STACK_PID, log $STACK_LOG);" >&2
		echo "github-profile-check: stop it with kill -- -$STACK_PID, its process group, which drops its database and ends any build it is still running" >&2
		return
	fi
	if [ -n "$STACK_PID" ]; then
		kill -TERM -- "-$STACK_PID" 2>/dev/null || true
		wait "$STACK_PID" 2>/dev/null || true
		await_inner_stop_lines "$STACK_LOG"
	fi
	if [ "$KEEP_STACK" = true ]; then
		echo "github-profile-check: work directory kept at $WORK_DIR" >&2
	else
		rm -rf "$WORK_DIR"
	fi
}
trap cleanup EXIT

unknown() {
	printf 'UNKNOWN %s\n' "$1"
	if [ -n "${2:-}" ]; then
		tail -n 20 "$2" >&2 || true
	fi
	exit 3
}


PASSED=0
TOTAL=0

judge() {
	local what="$1"
	shift
	TOTAL=$((TOTAL + 1))
	if "$@"; then
		PASSED=$((PASSED + 1))
		printf 'PASS %s\n' "$what"
		return 0
	fi
	printf 'FAIL %s\n' "$what"
	return 0
}

holds() { case "$2" in *"$1"*) return 0 ;; *) return 1 ;; esac; }
is() { [ "$1" = "$2" ]; }
counted() { [ "${1:-0}" -gt 0 ]; }
printed_ran() { grep -qx ran <<<"$1"; }
ran() { is "$1" "$2" && printed_ran "$3"; }
failed_without_running() { ! is 0 "$1" && ! printed_ran "$2"; }
both() { "$1" "$2" "$3" && "$4" "$5" "$6"; }

answered() {
	local status
	status="$(printf '%s\n' "$2" | sed -n "s#^$1 ##p" | head -n 1 || true)"
	printf '%s' "${status:-nothing}"
}

await_stack() {
	local i
	for ((i = 0; i < $2 * 2; i++)); do
		if grep -qE "$4" "$3" 2>/dev/null; then return 0; fi
		if ! kill -0 "$5" 2>/dev/null; then
			unknown "the stack did not start: $1 exited before it was ready; see $3" "$3"
		fi
		sleep 0.5
	done
	unknown "the stack did not start: $1 was not ready within $2 seconds; see $3" "$3"
}


echo "github-profile-check: starting the stack (dev-broker.sh, the proxied GitHub on a free loopback address)..." >&2
: >"$STACK_LOG"
# p1 judges a refusal that only the policy store gives, so the stack converts. The control's broker
# is older than the namespaces list, and so than policy_store, and refuses a file that holds it.
POLICY_STORE=1
if [ -n "${DEV_BROKER_PROFILES_WITHOUT_NAMESPACES:-}" ]; then POLICY_STORE=""; fi
DEV_BROKER_PROXIED_GITHUB_IP=loopback DEV_BROKER_GITHUB_PERMISSIONS="$INSTALLATION_PERMISSIONS" \
	DEV_BROKER_POLICY_STORE="$POLICY_STORE" BROKER_GITHUB_APP_FIELD=off \
	setsid bash "$SCRIPT_DIR/dev-broker.sh" >>"$STACK_LOG" 2>&1 &
STACK_PID=$!
STACK_STARTED=$SECONDS
await_stack "the stack's build" 1800 "$STACK_LOG" '^dev-broker: built ' "$STACK_PID"
echo "github-profile-check: the stack's binaries were built $((SECONDS - STACK_STARTED)) seconds after it was started; waiting for it to start them..." >&2
await_stack "the stack, once built," 150 "$STACK_LOG" "^${DEV_BROKER_BANNER[1]//./\\.}\$" "$STACK_PID"
rig_banner_export "$STACK_LOG" "${DEV_BROKER_BANNER[@]}"
AGENT_SECRETS_BIN="$DEV_BROKER_DIR/bin/agent-secrets"
STANDS_BIN="$DEV_BROKER_DIR/bin/dev-airlock-stands"
BROKER_BIN="$DEV_BROKER_DIR/bin/broker"
BROKER_LOG="$DEV_BROKER_DIR/broker.log"
MEMORY_SECRETS_FILE="$DEV_BROKER_DIR/memory-secrets.json"
OWNER="$DEV_BROKER_GITHUB_OWNER"
echo "github-profile-check: the stack is up (broker $AGENT_SECRETS_URL, proxy $DEV_BROKER_PROXY_URL, GitHub stand $DEV_BROKER_GITHUB_URL and $DEV_BROKER_GITHUB_PROXIED_URL)" >&2

mkdir -p "$KEY_DIR"
THUMBPRINT="$("$AGENT_SECRETS_BIN" keygen --out "$KEY_DIR")" || unknown "the session's key could not be made"
"$STANDS_BIN" enroll-pod \
	--url "$AGENT_SECRETS_URL" \
	--service "$DEV_BROKER_SERVICE" \
	--token-file "$DEV_BROKER_DIR/registrar-token" \
	--pod-token-file "$DEV_BROKER_DIR/pod-token" \
	--pod-uid "$DEV_BROKER_POD_UID" \
	--thumbprint "$THUMBPRINT" \
	>"$WORK_DIR/enrollment.json" 2>"$WORK_DIR/enrollment.err" || unknown "the pod session could not be enrolled" "$WORK_DIR/enrollment.err"
ENROLLMENT_ID="$(jq -r .enrollment_id "$WORK_DIR/enrollment.json")"
if [ -z "$ENROLLMENT_ID" ] || [ "$ENROLLMENT_ID" = null ]; then
	unknown "the enrolment answered no enrollment id"
fi
printf '%s' "$ENROLLMENT_ID" >"$KEY_DIR/enrollment"
export AGENT_SECRETS_KEY_DIR="$KEY_DIR"
echo "github-profile-check: enrolled pod session $ENROLLMENT_ID (pod $DEV_BROKER_POD_UID, service $DEV_BROKER_SERVICE)" >&2

cat >"$CHILD" <<'EOF'
#!/usr/bin/env bash
set -u
name="$1" direct="$2" proxied="$3" owner="$4" commit="$5" installation="$6"
shift 6
value="$(printenv "$name")" || exit 1
case "$value" in
"{"*) value="$(printf '%s' "$value" | jq -r --arg owner "$owner" '.installations[$owner].token // ""')" ;;
esac
call() { # <step> <curl arguments...>
	local step="$1"
	shift
	printf '%s %s\n' "$step" "$(printf 'Authorization: Bearer %s' "$value" | curl -s -o /dev/null -w '%{http_code}' -H @- "$@")"
}
status='{"state":"success","context":"github-profile-check"}'
for step in "$@"; do
	case "$step" in
	direct) call direct --noproxy '*' "$direct/repos/$owner/proofs" ;;
	read) call read "$proxied/repos/$owner/proofs" ;;
	keys) call keys "$proxied/repos/$owner/proofs/keys" ;;
	installations) call installations "$proxied/orgs/$owner/installations" ;;
	post) call post -X POST -d "$status" "$proxied/repos/$owner/proofs/statuses/$commit" ;;
	app-get) call app-get "$proxied/app" ;;
	app-post)
		call app-post -w '%{http_code}\napp-post-code %header{cipher-proxy-code}' \
			-X POST -d '{}' "$proxied/app/installations/$installation/access_tokens"
		;;
	status) call status --noproxy '*' -X POST -d "$status" "$direct/repos/$owner/proofs/statuses/$commit" ;;
	status-other) call status-other --noproxy '*' -X POST -d "$status" "$direct/repos/$owner/proofs/statuses/0000000000000000000000000000000000000000" ;;
	ran) echo ran ;;
	esac
done
EOF
chmod +x "$CHILD"

STATUS=0
OUTPUT=""
CHILD_OUT=""
run_agent_secrets() {
	STATUS=0
	"$AGENT_SECRETS_BIN" "$@" >"$WORK_DIR/stdout" 2>"$WORK_DIR/stderr" || STATUS=$?
	CHILD_OUT="$(cat "$WORK_DIR/stdout")"
	OUTPUT="$(cat "$WORK_DIR/stdout" "$WORK_DIR/stderr")"
}

child_of() {
	local profile="$1" variable="${1#*=}"
	shift
	run_agent_secrets "$profile" -- bash "$CHILD" "$variable" "$DEV_BROKER_GITHUB_URL" \
		"$DEV_BROKER_GITHUB_PROXIED_URL" "$OWNER" "$DEV_BROKER_GITHUB_COMMIT" \
		"$DEV_BROKER_GITHUB_INSTALLATION" "$@"
}

records() { curl -sS "$DEV_BROKER_GITHUB_RECORDS_URL"; }
tls_records() { curl -sS "$DEV_BROKER_GITHUB_TLS_RECORDS_URL"; }

token_requests() {
	records | jq --arg id "${1:-}" '[(. // [])[] | select(.method == "POST")
		| select(if $id == "" then .path | test("^/app/installations/[^/]+/access_tokens$")
		         else .path == "/app/installations/\($id)/access_tokens" end)] | length'
}

tls_calls() {
	tls_records | jq --arg method "$1" --arg path "$2" \
		'[(. // [])[] | select(.method == $method and .path == $path)] | length'
}

asked_permissions() {
	records | jq -c --arg path "/app/installations/$1/access_tokens" --argjson at "$2" \
		'[(. // [])[] | select(.path == $path)][$at:][] | (.body | (fromjson? | objects) // {} | .permissions // {})' | jq -cS .
}
asked_since() {
	asked_permissions "$DEV_BROKER_GITHUB_INSTALLATION" "$1" | sort -u | tr '\n' ' ' | sed 's/ $//'
}
revokes() {
	records | jq '[(. // [])[] | select(.method == "DELETE" and .path == "/installation/token")] | length'
}
case_token_requests() {
	local installation total=0
	for installation in ${DEV_BROKER_GITHUB_CASE_INSTALLATIONS//,/ }; do
		total=$((total + $(token_requests "$installation")))
	done
	printf '%s' "$total"
}

answers() {
	if ! curl -sS -f -X POST "$DEV_BROKER_GITHUB_ANSWER_URL" -H 'Content-Type: application/json' \
		-d "{\"mode\": \"$1\"}" >/dev/null; then
		unknown "the stand-in GitHub refused the answer $1"
	fi
	echo "github-profile-check: the GitHub stand now answers $1" >&2
}

logged_left_out() {
	jq -Rr --arg name "$1" 'fromjson? | objects | select(.message == "broker: a profile'"'"'s permission was left out, since the installation does not hold it" and .name == $name) | .permission' "$BROKER_LOG" |
		sort -u | tr '\n' ' ' | sed 's/ $//'
}

release() {
	local url proof
	GRANT_ID=""
	RELEASE_JSON="{}"
	RELEASE_STATUS=""
	if ! RELEASE_REQUEST="$("$AGENT_SECRETS_BIN" request "$1" --ttl 30m --json 2>"$WORK_DIR/request.err")"; then
		return 1
	fi
	GRANT_ID="$(printf '%s' "$RELEASE_REQUEST" | jq -r '.grant_id // ""')"
	[ -n "$GRANT_ID" ] || return 1
	url="$AGENT_SECRETS_URL/v1/grants/$GRANT_ID/values"
	proof="$("$AGENT_SECRETS_BIN" sign --method POST --url "$url")" || return 1
	RELEASE_STATUS="$(curl -sS -o "$WORK_DIR/release.json" -w '%{http_code}' -X POST -H "Proof: $proof" "$url")"
	RELEASE_JSON="$(cat "$WORK_DIR/release.json")"
}


p1_digest="$(sha256sum "$DEV_BROKER_PROFILES_FILE" | cut -d' ' -f1)"
p1_count="$(jq '.profiles | length' "$DEV_BROKER_PROFILES_FILE")"
p1_lines="$(jq -Rc 'fromjson? | objects | select(.message == "broker: profiles applied") | {served, refused, file_digest}' "$BROKER_LOG")"
judge "p1 the broker logged one profiles-applied line, serving all $p1_count of the file's profiles and refusing none, with the SHA-256 of the file it read (it logged: ${p1_lines:-no such line})" \
	is "{\"served\":$p1_count,\"refused\":0,\"file_digest\":\"$p1_digest\"}" "$p1_lines"

p1_check_status=0
jq '[.secrets[] | {name: ("projects/1/secrets/agent-secrets-" + (.name | split("/") | last)), annotations: .tags}]' \
	"$MEMORY_SECRETS_FILE" >"$WORK_DIR/store-tags.json"
p1_check="$("$BROKER_BIN" profiles check "$DEV_BROKER_PROFILES_FILE" --secrets-json "$WORK_DIR/store-tags.json" 2>&1)" || p1_check_status=$?
p1_added="$(printf '%s\n' "$p1_check" | sed -n 's/^profile "\([A-Za-z0-9_.-]*\)": added$/\1/p' | sort | tr '\n' ' ' | sed 's/ $//')"
p1_names="$(jq -r '.profiles[].name' "$DEV_BROKER_PROFILES_FILE" | sort | tr '\n' ' ' | sed 's/ $//')"
judge "p1 profiles check of the stack's file exits 0 and reports each of its profiles added (it exited $p1_check_status and reported added: ${p1_added:-none})" \
	both is 0 "$p1_check_status" is "$p1_names" "$p1_added"
judge 'p1 profiles check reports the demo namespace added' \
	holds 'namespace "demo": added' "$p1_check"

jq --arg prefix "example/agent-secrets/" '
	(.secrets[] | select(.name == ($prefix + "demo-github-app"))) as $app
	| .secrets += [$app | .name = ($prefix + "demo-github-app-unprofiled")]' \
	"$MEMORY_SECRETS_FILE" >"$WORK_DIR/memory-secrets.json"
cat "$WORK_DIR/memory-secrets.json" >"$MEMORY_SECRETS_FILE"
p1_reread_url="$AGENT_SECRETS_URL/v1/secrets/DEMO_GITHUB_APP_UNPROFILED/reread"
p1_reread="$(curl -sS -o /dev/null -w '%{http_code}' -X POST -H "Proof: $("$AGENT_SECRETS_BIN" sign --method POST --url "$p1_reread_url")" "$p1_reread_url")"
run_agent_secrets DEMO_GITHUB_APP_UNPROFILED -- sh -c 'echo ran'
judge "p1 a github-app secret stored after the broker booted is refused by its name and runs nothing (its reread answered $p1_reread; agent-secrets exited $STATUS)" \
	failed_without_running "$STATUS" "$CHILD_OUT"
# Before the conversion the reason was github-app-by-name: a profile was all that could serve it.
# After it the policy store decides, and what this secret lacks is a credential row, which its
# owner writes with agent-secrets policy propose, so the reason names that and not a profile.
judge "p1 that refusal is PROFILE_REFUSED and names credential-not-in-policy-store (agent-secrets said: $OUTPUT)" \
	both holds PROFILE_REFUSED "$OUTPUT" holds credential-not-in-policy-store "$OUTPUT"


p2_mark="$(token_requests "$DEV_BROKER_GITHUB_INSTALLATION")"
child_of "$DEV_BROKER_GITHUB_SECRET" ran
p2_status="$STATUS"
p2_asked="$(asked_since "$p2_mark")"
judge "p2 $DEV_BROKER_GITHUB_SECRET is released and its command runs (agent-secrets exited $p2_status)" \
	ran 0 "$p2_status" "$CHILD_OUT"
judge "p2 its token request asked for the profile's permissions cut to what the installation holds, $APP_CUT (it asked: ${p2_asked:-nothing})" \
	is "$APP_CUT" "$p2_asked"
p2_logged="$(logged_left_out "$DEV_BROKER_GITHUB_SECRET")"
judge "p2 the broker logged one left-out line for each entry the cut left out, $APP_LEFT_OUT (it logged: ${p2_logged:-none})" \
	is "$APP_LEFT_OUT" "$p2_logged"
release "$DEV_BROKER_GITHUB_SECRET" || true
p2_answer="$(printf '%s' "$RELEASE_JSON" | jq -r --arg n "$DEV_BROKER_GITHUB_SECRET" --arg o "$OWNER" '(.github_left_out[$n][$o] // []) | sort | join(" ")' 2>/dev/null || true)"
judge "p2 the values answer names the same entries in github_left_out (the release answered ${RELEASE_STATUS:-nothing}; github_left_out: ${p2_answer:-none})" \
	both is 200 "${RELEASE_STATUS:-}" is "$APP_LEFT_OUT" "$p2_answer"
P4_GRANT_ID="$GRANT_ID"

p2_case_before="$(case_token_requests)"
run_agent_secrets "$DEV_BROKER_GITHUB_CASE_SECRET" -- sh -c 'echo ran'
p2_case_status="$STATUS"
p2_case_output="$OUTPUT"
p2_case_child="$CHILD_OUT"
p2_case_after="$(case_token_requests)"
judge "p2 $DEV_BROKER_GITHUB_CASE_SECRET, whose installations hold none of its permissions but metadata, is refused and runs nothing (agent-secrets exited $p2_case_status)" \
	failed_without_running "$p2_case_status" "$p2_case_child"
judge "p2 that empty cut is refused PROFILE_MINT_REFUSED (agent-secrets said: $p2_case_output)" \
	holds PROFILE_MINT_REFUSED "$p2_case_output"
judge "p2 that empty cut sent GitHub no token request (it sent $((p2_case_after - p2_case_before)))" \
	is 0 "$((p2_case_after - p2_case_before))"

answers widen
p2_revokes="$(revokes)"
run_agent_secrets "$DEV_BROKER_GITHUB_SECRET" -- sh -c 'echo ran'
p2_wide_status="$STATUS"
p2_wide_output="$OUTPUT"
p2_wide_child="$CHILD_OUT"
p2_given_back="$(($(revokes) - p2_revokes))"
answers ordinary
judge "p2 a token wider than the request is not released and its command does not run (agent-secrets exited $p2_wide_status)" \
	failed_without_running "$p2_wide_status" "$p2_wide_child"
judge "p2 that refusal is MINT_FAILED (agent-secrets said: $p2_wide_output)" \
	holds MINT_FAILED "$p2_wide_output"
judge "p2 the wider token was given back to GitHub (the stand was sent $p2_given_back revokes)" \
	counted "$p2_given_back"


p3_mark="$(token_requests "$DEV_BROKER_GITHUB_INSTALLATION")"
p3_posts_before="$(tls_records | jq '[(. // [])[] | select(.method == "POST")] | length')"
child_of "$DEV_BROKER_GITHUB_READ_PROFILE" direct read keys post
p3_status="$STATUS"
p3_output="$CHILD_OUT"
judge "p3 $DEV_BROKER_GITHUB_READ_PROFILE's child holds a placeholder, which GitHub refuses when it is sent there straight (agent-secrets exited $p3_status; the direct read answered $(answered direct "$p3_output"))" \
	is 401 "$(answered direct "$p3_output")"
judge "p3 the same child's read through the proxy is served (it answered $(answered read "$p3_output"))" \
	is 200 "$(answered read "$p3_output")"
p3_header="$(tls_records | jq -r --arg path "/repos/$OWNER/proofs" '[(. // [])[] | select(.method == "GET" and .path == $path)] | (last // {}) | .header.Authorization[0] // ""')"
judge "p3 that read reached GitHub carrying a token GitHub minted for $OWNER, not the placeholder (its Authorization header is ${#p3_header} characters)" \
	holds "Bearer ghs_standin_${OWNER}_" "$p3_header"
p3_asked="$(asked_since "$p3_mark")"
judge "p3 the profile's token was asked for with its permissions cut, $READ_CUT (the requests asked: ${p3_asked:-nothing})" \
	is "$READ_CUT" "$p3_asked"
p3_posts="$(($(tls_records | jq '[(. // [])[] | select(.method == "POST")] | length') - p3_posts_before))"
judge "p3 a POST, which the proxy block does not allow, is refused by the proxy (it answered $(answered post "$p3_output"))" \
	is 403 "$(answered post "$p3_output")"
judge "p3 that POST reached GitHub not at all (the proxied GitHub recorded $p3_posts POSTs)" \
	is 0 "$p3_posts"
judge "p3 a deploy-key list, which needs administration, is refused to $DEV_BROKER_GITHUB_READ_PROFILE, which does not ask for it (it answered $(answered keys "$p3_output"))" \
	is 403 "$(answered keys "$p3_output")"

child_of "$DEV_BROKER_GITHUB_ADMIN_READ_PROFILE" keys installations
p3_admin_status="$STATUS"
p3_admin_output="$CHILD_OUT"
judge "p3 the same list is served to $DEV_BROKER_GITHUB_ADMIN_READ_PROFILE, whose cut keeps administration (agent-secrets exited $p3_admin_status; it answered $(answered keys "$p3_admin_output"))" \
	is 200 "$(answered keys "$p3_admin_output")"
judge "p3 an organization's installations, which need organization_administration, are refused to $DEV_BROKER_GITHUB_ADMIN_READ_PROFILE, whose cut left it out (it answered $(answered installations "$p3_admin_output"))" \
	is 403 "$(answered installations "$p3_admin_output")"

child_of "$DEV_BROKER_GITHUB_SECRET" status status-other
p3_app_status="$STATUS"
p3_app_output="$CHILD_OUT"
judge "p3 $DEV_BROKER_GITHUB_SECRET's token, whose cut keeps statuses at write, writes a status for the commit the repository holds (agent-secrets exited $p3_app_status; it answered $(answered status "$p3_app_output"))" \
	is 201 "$(answered status "$p3_app_output")"
judge "p3 the same token is answered 422 for a commit the repository does not hold (it answered $(answered status-other "$p3_app_output"))" \
	is 422 "$(answered status-other "$p3_app_output")"


post_github_app() {
	local proof
	proof="$("$AGENT_SECRETS_BIN" sign --method POST --url "$1")" || unknown "the session could not sign a call"
	P4_STATUS="$(curl -sS -o "$WORK_DIR/p4.json" -w '%{http_code}' -X POST -H "Proof: $proof" -H 'Content-Type: application/json' \
		-d "{\"github_app\": {\"owner\": \"$OWNER\", \"read_only\": true}}" "$1")"
	P4_CODE="$(jq -r '.code // ""' "$WORK_DIR/p4.json" 2>/dev/null || true)"
	P4_MESSAGE="$(jq -r '.error // ""' "$WORK_DIR/p4.json" 2>/dev/null || true)"
}
P4_REMOVED="github_app was removed: name a profile and narrow it with --target ACCOUNT[/REPOSITORY]"
post_github_app "$AGENT_SECRETS_URL/v1/requests"
judge "p4 POST /v1/requests with a github_app body is refused 400 GITHUB_APP_FIELD_REMOVED (it answered $P4_STATUS ${P4_CODE:-with no code})" \
	both is 400 "$P4_STATUS" is GITHUB_APP_FIELD_REMOVED "$P4_CODE"
judge "p4 that refusal's message says what replaces the field (it said: ${P4_MESSAGE:-nothing})" \
	is "$P4_REMOVED" "$P4_MESSAGE"
post_github_app "$AGENT_SECRETS_URL/v1/grants/${P4_GRANT_ID:-none}/values"
judge "p4 POST /v1/grants/{id}/values with a github_app body is refused 400 GITHUB_APP_FIELD_REMOVED (grant ${P4_GRANT_ID:-none}; it answered $P4_STATUS ${P4_CODE:-with no code})" \
	both is 400 "$P4_STATUS" is GITHUB_APP_FIELD_REMOVED "$P4_CODE"


p5_mark="$(token_requests "$DEV_BROKER_GITHUB_INSTALLATION")"
run_agent_secrets github.demo.read --target "$OWNER" -- sh -c 'echo ran'
judge "p5 github.demo.read with --target $OWNER runs its child (agent-secrets exited $STATUS)" \
	ran 0 "$STATUS" "$CHILD_OUT"
p5_asked="$(asked_since "$p5_mark")"
judge "p5 GitHub got a read token request with the cut $READ_CUT (it got: ${p5_asked:-nothing})" \
	is "$READ_CUT" "$p5_asked"

run_agent_secrets github.demo -- sh -c 'echo ran; true'
judge "p5 github.demo by its own name runs nothing (agent-secrets exited $STATUS)" \
	failed_without_running "$STATUS" "$CHILD_OUT"
judge "p5 the App is refused PROFILE_REFUSED with github-app-by-name (agent-secrets said: $OUTPUT)" \
	both holds PROFILE_REFUSED "$OUTPUT" holds 'github-app-by-name' "$OUTPUT"
judge "p5 the own-name refusal names github.demo.push" holds github.demo.push "$OUTPUT"

p5_mark="$(token_requests)"
run_agent_secrets github.demo.push --target other-org -- sh -c 'echo ran; true'
judge "p5 github.demo.push with --target other-org runs nothing (agent-secrets exited $STATUS)" \
	failed_without_running "$STATUS" "$CHILD_OUT"
judge "p5 the out-of-scope target is refused TARGET_REFUSED (agent-secrets said: $OUTPUT)" \
	holds TARGET_REFUSED "$OUTPUT"
p5_mints="$(($(token_requests) - p5_mark))"
judge "p5 the refused target sends GitHub no token request (it sent $p5_mints)" is 0 "$p5_mints"


p6_mint_path="/app/installations/$DEV_BROKER_GITHUB_INSTALLATION/access_tokens"
p6_get_before="$(tls_calls GET /app)"
p6_post_before="$(tls_calls POST "$p6_mint_path")"
child_of github.demo.app=DEMO_APP_TOKEN app-get app-post
p6_get="$(answered app-get "$CHILD_OUT")"
p6_post="$(answered app-post "$CHILD_OUT")"
p6_code="$(answered app-post-code "$CHILD_OUT")"
p6_gets="$(($(tls_calls GET /app) - p6_get_before))"
p6_posts="$(($(tls_calls POST "$p6_mint_path") - p6_post_before))"
judge "p6 GitHub verified the App token on GET /app (agent-secrets exited $STATUS; HTTP $p6_get; GitHub recorded $p6_gets GETs)" \
	both is 200 "$p6_get" is 1 "$p6_gets"
judge "p6 the proxy refused POST $p6_mint_path with 403 APP_TOKEN_REFUSED (it answered $p6_post $p6_code)" \
	both is 403 "$p6_post" is APP_TOKEN_REFUSED "$p6_code"
judge "p6 GitHub received no such POST (it recorded $p6_posts)" is 0 "$p6_posts"

if [ "$PASSED" -eq "$TOTAL" ]; then
	printf 'all %d assertions passed\n' "$TOTAL"
	exit 0
fi
printf '%d of %d assertions failed\n' "$((TOTAL - PASSED))" "$TOTAL"
exit 1
