#!/usr/bin/env bash
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
# shellcheck source=packages/envoy/scripts/lib/rig-banner.sh
source "$SCRIPT_DIR/lib/rig-banner.sh"
# shellcheck source-path=SCRIPTDIR source=lib/pg-url.sh
. "$SCRIPT_DIR/lib/pg-url.sh"

usage() {
  cat <<'EOF'
usage: dev-airlock.sh [--keep-values] [--no-kind] [--idle-seconds N] [--one-broker]
                      [--judge-skip-checks]

Starts the airlock's whole local stack - dev-broker.sh's Postgres, issuer and broker, the
stand-in services, a certificate authority, a profiles file, two brokers behind one API front and
one proxy front, and an enrolled pod session - and prints the exports a check needs.

With DEV_AIRLOCK_PROXIED_GITHUB=1, GitHub's names reach the stack's stand. Request
GITHUB_ROUTED_TEST for the two-installation App or GITHUB_PUBLIC_TEST for the stored token.

  --keep-values     BROKER_AIRLOCK_TEST_KEEP_VALUES=true, check k5's negative control
  --no-kind         BROKER_AIRLOCK_TEST_NO_KIND=true, check k6's negative control
  --idle-seconds N  BROKER_AIRLOCK_IDLE_SECONDS, between 10 and 3600; check k9's control sets 60
  --one-broker      start one broker rather than two
  --judge-skip-checks
                    BROKER_JUDGE_TEST_SKIP_CHECKS=true, the model judge's negative control
  --help            print this
EOF
}

KEEP_VALUES=false
NO_KIND=false
IDLE_SECONDS=300
BROKER_COUNT=2
JUDGE_SKIP_CHECKS=false
while [ $# -gt 0 ]; do
  case "$1" in
    --keep-values) KEEP_VALUES=true ;;
    --no-kind) NO_KIND=true ;;
    --idle-seconds)
      if [ $# -lt 2 ] || ! [[ "${2:-}" =~ ^[0-9]+$ ]]; then
        echo "dev-airlock: --idle-seconds wants a number of seconds" >&2
        exit 2
      fi
      IDLE_SECONDS="$2"
      if [ "$IDLE_SECONDS" -lt 10 ] || [ "$IDLE_SECONDS" -gt 3600 ]; then
        echo "dev-airlock: --idle-seconds is between 10 and 3600, the bounds BROKER_AIRLOCK_IDLE_SECONDS takes" >&2
        exit 2
      fi
      shift
      ;;
    --one-broker) BROKER_COUNT=1 ;;
    --judge-skip-checks) JUDGE_SKIP_CHECKS=true ;;
    --help|-h)
      usage
      exit 0
      ;;
    *)
      echo "dev-airlock: unexpected argument $1" >&2
      usage >&2
      exit 2
      ;;
  esac
  shift
done

WORK_DIR="$(mktemp -d "${TMPDIR:-/tmp}/agent-secrets-airlock.XXXXXX")"
STANDS_DIR="$WORK_DIR/stands"
STANDS_JSON="$WORK_DIR/stands.json"
STANDS_LOG="$WORK_DIR/stands.log"
DEV_BROKER_LOG="$WORK_DIR/dev-broker.log"
PROFILES_FILE="$WORK_DIR/profiles.json"
MEMORY_SECRETS_FILE="$WORK_DIR/memory-secrets.json"
AZURE_TOKEN_FILE="$WORK_DIR/azure-identity-token"
KEY_DIR="$WORK_DIR/session-key"
ENROLL_JSON="$WORK_DIR/enrollment.json"
RENEW_LOG="$WORK_DIR/renew.log"
API_FRONT_JSON="$WORK_DIR/api-front.json"
API_FRONT_LOG="$WORK_DIR/api-front.log"
API_BACKENDS="$WORK_DIR/api-backends"
PROXY_FRONT_JSON="$WORK_DIR/proxy-front.json"
PROXY_FRONT_LOG="$WORK_DIR/proxy-front.log"
PROXY_BACKENDS="$WORK_DIR/proxy-backends"
CLOCK_OFFSET_FILE="$WORK_DIR/clock-offset"
TRUST_FILE="$WORK_DIR/trust.pem"
CA_POOL="projects/example-project/locations/us-west1/caPools/proxy"

SECRETS_PREFIX="example/agent-secrets/"
SERVICE="legion-daemon"
S_HOST="s.airlock.test"
S_ADDRESS="127.0.0.2:443"
T_HOST="t.airlock.test"
T_ADDRESS="127.0.0.3:443"
MICROSOFT_HOST="microsoft.airlock.test"
AZURE_RESOURCE_HOST="azure-resource.airlock.test"
MICROSOFT_ADDRESS="127.0.0.4:443"
AWS_HOST="aws.airlock.test"
AWS_ADDRESS="127.0.0.5:443"
ANTHROPIC_HOST="api.anthropic.com"
ANTHROPIC_ADDRESS="127.0.0.6:443"
GITHUB_OWNER="acme-org"
GITHUB_INSTALLATION=7
DEMO_SECRET="AIRLOCK_DEMO_TOKEN"
SCOPED_SECRET="AIRLOCK_SCOPED_TOKEN"
GITHUB_SECRET="AIRLOCK_GITHUB_APP"
PLAIN_GITHUB_PROFILE="AIRLOCK_PLAIN_GITHUB"
PLAIN_GITHUB_SOURCE="AIRLOCK_PLAIN_GITHUB_APP"
GITHUB_PERMISSIONS='{"contents": "read", "metadata": "read"}'
POD_GITHUB_PROFILE="POD_GITHUB_WRITE"
POD_GITHUB_SOURCE="AIRLOCK_POD_GITHUB_APP"
POD_GITHUB_KIND="podgithub"
POD_GITHUB_OWNER="acme"
POD_GITHUB_INSTALLATION=8
POD_GITHUB_PERMISSIONS='{"actions": "write", "attestations": "read", "checks": "read", "contents": "write", "issues": "write", "metadata": "read", "pull_requests": "write", "security_events": "read", "statuses": "read", "workflows": "write"}'
GITHUB_NAMES=(github.com api.github.com uploads.github.com)
GITHUB_PROXIED_ADDRESS="127.0.0.7:443"
ROUTED_GITHUB_PROFILE="GITHUB_ROUTED_TEST"
ROUTED_GITHUB_SOURCE="AIRLOCK_ROUTED_GITHUB_APP"
SECOND_GITHUB_OWNER="beta-org"
SECOND_GITHUB_INSTALLATION=9
GITHUB_REPOSITORY="$GITHUB_OWNER/a"
GITHUB_REPOSITORY_ID=700000101
SECOND_GITHUB_REPOSITORY="$SECOND_GITHUB_OWNER/b"
SECOND_GITHUB_REPOSITORY_ID=900000202
PUBLIC_GITHUB_PROFILE="GITHUB_PUBLIC_TEST"
PUBLIC_GITHUB_SOURCE="AIRLOCK_PUBLIC_GITHUB_TOKEN"
PUBLIC_GITHUB_KIND="githubswap"
PUBLIC_GITHUB_OWNER="upstream"
PUBLIC_GITHUB_REPOSITORY="$PUBLIC_GITHUB_OWNER/u"
PUBLIC_GITHUB_VALUE="the-real-airlock-public-repos-token-5c7e"
GOOGLE_SECRET="AIRLOCK_GOOGLE_LOGIN"
AZURE_SECRET="AIRLOCK_AZURE_LOGIN"
AWS_SECRET="AIRLOCK_AWS_KEY"
ANTHROPIC_NARROWED_SECRET="AIRLOCK_ANTHROPIC_NARROWED"
ANTHROPIC_KIND_SECRET="AIRLOCK_ANTHROPIC_KIND"
ANTHROPIC_NARROWED_ACCOUNT="anthropic-narrowed@airlock-stack.iam.gserviceaccount.com"
ANTHROPIC_KIND_ACCOUNT="anthropic-kind@airlock-stack.iam.gserviceaccount.com"
ANTHROPIC_MAX_GRANT="1h"
ANTHROPIC_ALLOW='[{"method": "GET", "pathPrefix": "/v1/organizations/"}, {"method": "POST", "pathPrefix": "/v1/organizations/"}, {"method": "DELETE", "pathPrefix": "/v1/organizations/"}]'
JUDGED_SECRET="AIRLOCK_JUDGED_TOKEN"
UNJUDGED_SECRET="AIRLOCK_UNJUDGED_TOKEN"
SHARED_SECRET="AIRLOCK_SHARED_TOKEN"
ADMIN_SECRET="AIRLOCK_ADMIN_TOKEN"
SECOND_JUDGED_SECRET="AIRLOCK_SECOND_JUDGED_TOKEN"
ADMIN_MAX_GRANT="1h"
JUDGE_SECONDS=900
SECOND_JUDGE_SECONDS=600
JUDGE_GUIDANCE="grant for the stack check runs that name the run in the reason"
SECOND_JUDGE_GUIDANCE="grant for the stack release job"
JUDGE_MODEL="the-stand-in-judge-model"
JUDGE_MODEL_PROTOCOL="anthropic-messages"
JUDGE_MODEL_AUDIENCE="https://model.airlock.test"
DEMO_VALUE="the-real-airlock-demo-token-9f3a7c"
SCOPED_VALUE="the-real-airlock-scoped-token-4b1e"
JUDGED_VALUE="the-real-airlock-judged-token-7c2d"
UNJUDGED_VALUE="the-real-airlock-unjudged-token-5a8b"
SHARED_VALUE="the-real-airlock-shared-token-2e6f"
ADMIN_VALUE="the-real-airlock-admin-token-8d41"
SECOND_JUDGED_VALUE="the-real-airlock-second-judged-token-6b19"
AWS_SESSION_TOKEN="the-stand-in-aws-session-token"
AZURE_FEDERATED_TOKEN="eyJhbGciOiJSUzI1NiJ9.eyJleHAiOjQxMDI0NDQ4MDB9.c2lnbmF0dXJl"

if [ -n "${DEV_BROKER_POSTGRES_URL:-}" ] && ! [[ "$DEV_BROKER_POSTGRES_URL" =~ ^(postgres(ql)?://[^/?]+)/[^/?]*(\?.*)?$ ]]; then
  echo "dev-airlock: DEV_BROKER_POSTGRES_URL must be postgres://<user>@<host>:<port>/<database>" >&2
  exit 2
fi
POSTGRES_SERVER="${BASH_REMATCH[1]:-}"
POSTGRES_QUERY="${BASH_REMATCH[3]:-}"

if [ -n "${DEV_AIRLOCK_PROXIED_GITHUB:-}" ] && [ "$DEV_AIRLOCK_PROXIED_GITHUB" != 1 ]; then
  echo "dev-airlock: DEV_AIRLOCK_PROXIED_GITHUB is 1 or unset" >&2
  exit 2
fi
GITHUB_TOKEN_LIFETIME="${DEV_AIRLOCK_GITHUB_TOKEN_LIFETIME:-1h}"
if ! [[ "$GITHUB_TOKEN_LIFETIME" =~ ^([0-9]+h)?([0-9]+m)?([0-9]+s)?$ ]] || [ -z "$GITHUB_TOKEN_LIFETIME" ]; then
  echo "dev-airlock: DEV_AIRLOCK_GITHUB_TOKEN_LIFETIME is a Go duration of hours, minutes and seconds, such as 5m30s" >&2
  exit 2
fi

DB_NAME="dev_airlock_$(printf '%s' "${WORK_DIR##*.}" | tr '[:upper:]' '[:lower:]')"
POSTGRES_CONTAINER="dispatch-pg"
if [ -n "${DEV_BROKER_POSTGRES_URL:-}" ]; then
  POSTGRES_URL="${POSTGRES_SERVER}/${DB_NAME}${POSTGRES_QUERY}"
  POSTGRES_WHERE="the server DEV_BROKER_POSTGRES_URL names"
  admin_psql() { pg_url_run "$DEV_BROKER_POSTGRES_URL" psql -v ON_ERROR_STOP=1 -q "$@"; }
else
  POSTGRES_URL="postgres://postgres:dispatch@127.0.0.1:55432/${DB_NAME}?sslmode=disable"
  POSTGRES_WHERE="the shared $POSTGRES_CONTAINER container dev-broker.sh started"
  admin_psql() { docker exec "$POSTGRES_CONTAINER" psql -U postgres -v ON_ERROR_STOP=1 -q "$@"; }
fi

DEV_BROKER_PID=""
RENEW_PID=""
STANDS_PID=""
API_FRONT_PID=""
PROXY_FRONT_PID=""
BROKER_PIDS=()
CREATED_DB=false
AWAITING=""

cleanup() {
  local pid
  [ -z "$AWAITING" ] || echo "dev-airlock: stopped while waiting for $AWAITING" >&2
  for pid in "$RENEW_PID" "${BROKER_PIDS[@]+"${BROKER_PIDS[@]}"}" "$API_FRONT_PID" "$PROXY_FRONT_PID" "$STANDS_PID" "$DEV_BROKER_PID"; do
    if [ -n "$pid" ] && kill -0 "$pid" 2>/dev/null; then
      kill "$pid" 2>/dev/null || true
      wait "$pid" 2>/dev/null || true
    fi
  done
  if [ "$CREATED_DB" = true ]; then
    if admin_psql -c "drop database if exists ${DB_NAME};" 2>/dev/null; then
      echo "dev-airlock: dropped this instance's database $DB_NAME in $POSTGRES_WHERE" >&2
    else
      echo "dev-airlock: could not drop this instance's database $DB_NAME in $POSTGRES_WHERE; drop it by hand" >&2
    fi
  fi
  echo "dev-airlock: workdir kept at $WORK_DIR (rm -rf it once nothing reads it)" >&2
}
trap cleanup EXIT

echo "dev-airlock: workdir $WORK_DIR" >&2

echo "dev-airlock: starting dev-broker.sh (Postgres, dev-oidc-issuer, its broker)..." >&2
: >"$DEV_BROKER_LOG"
bash "$SCRIPT_DIR/dev-broker.sh" > >(trap '' TERM INT; exec tee -a "$DEV_BROKER_LOG" >&2) 2>&1 &
DEV_BROKER_PID=$!

await() {
  local what="$1" file="$2" pattern="$3" watch="$4"
  AWAITING="$what (see $file)"
  until grep -qE "$pattern" "$file" 2>/dev/null; do
    if ! kill -0 "$watch" 2>/dev/null; then
      AWAITING=""
      echo "dev-airlock: $what exited during startup (see $file)" >&2
      exit 1
    fi
    sleep 0.5
  done
  AWAITING=""
}

await "dev-broker.sh" "$DEV_BROKER_LOG" "^${DEV_BROKER_BANNER[1]//./\\.}\$" "$DEV_BROKER_PID"

first_match() { grep -oEm1 "$1" "$2" 2>/dev/null | head -n1 || true; }
logged_addr() { jq -Rnr --arg message "$1" '[inputs | fromjson? | select(.message == $message) | .addr][0] // empty' "$2" 2>/dev/null || true; }

BASE_DIR="$(rig_banner_value "$DEV_BROKER_LOG" "${DEV_BROKER_BANNER[@]}" DEV_BROKER_DIR)"
if [ -z "$BASE_DIR" ] || [ ! -d "$BASE_DIR" ]; then
  echo "dev-airlock: dev-broker.sh printed no DEV_BROKER_DIR" >&2
  exit 1
fi
BASE_BIN_DIR="$BASE_DIR/bin"
BROKER_BIN="$BASE_BIN_DIR/broker"
AGENT_SECRETS_BIN="$BASE_BIN_DIR/agent-secrets"
STANDS_BIN="$BASE_BIN_DIR/dev-airlock-stands"
ACCOUNT_TOKEN_FILE="$BASE_DIR/account-token"
LISTENER_TOKEN_FILE="$BASE_DIR/listener-token"
REGISTRAR_TOKEN_FILE="$BASE_DIR/registrar-token"
POD_TOKEN_FILE="$BASE_DIR/pod-token"
JUDGE_EXCHANGE_TOKEN_FILE="$BASE_DIR/judge-exchange-token"
SIGNIN_SECRET_FILE="$BASE_DIR/signin-client-secret"
for needed in "$BROKER_BIN" "$AGENT_SECRETS_BIN" "$STANDS_BIN" "$ACCOUNT_TOKEN_FILE" \
  "$LISTENER_TOKEN_FILE" "$REGISTRAR_TOKEN_FILE" "$POD_TOKEN_FILE" "$JUDGE_EXCHANGE_TOKEN_FILE" "$SIGNIN_SECRET_FILE"; do
  if [ ! -s "$needed" ]; then
    echo "dev-airlock: dev-broker.sh left no $needed; this script reads its work directory" >&2
    exit 1
  fi
done

APPROVER_LOGIN="$(rig_banner_value "$DEV_BROKER_LOG" "${DEV_BROKER_BANNER[@]}" AGENT_SECRETS_APPROVER)"
ISSUER_URL="$(first_match 'issuer listening url=[^[:space:]]+' "$DEV_BROKER_LOG" | cut -d= -f2-)"
if [ -z "$APPROVER_LOGIN" ] || [ -z "$ISSUER_URL" ]; then
  echo "dev-airlock: dev-broker.sh printed no approver or no issuer URL" >&2
  exit 1
fi
SIGNIN_CLIENT_ID="dev-broker"
SIGNIN_DOMAIN="${APPROVER_LOGIN#*@}"

issuer_field() {
  local line
  line="$(grep -m1 -F "dev-oidc-issuer: $1 holds " "$DEV_BROKER_LOG" || true)"
  if [ -z "$line" ]; then
    echo "dev-airlock: dev-oidc-issuer wrote no line for $1" >&2
    exit 1
  fi
  case "$2" in
    account) printf '%s\n' "$line" | sed -E "s/.* holds (.*)'s token for audience .*/\1/" ;;
    audience) printf '%s\n' "$line" | sed -E 's/.* for audience ([^ ]+) \(pod .*/\1/' ;;
    uid) printf '%s\n' "$line" | sed -E 's/.*\(pod ([^)]*)\)$/\1/' ;;
  esac
}
API_ACCOUNT="$(issuer_field "$ACCOUNT_TOKEN_FILE" account)"
LISTENER_ACCOUNT="$(issuer_field "$LISTENER_TOKEN_FILE" account)"
REGISTRAR_ACCOUNT="$(issuer_field "$REGISTRAR_TOKEN_FILE" account)"
POD_ACCOUNT="$(issuer_field "$POD_TOKEN_FILE" account)"
BROKER_AUDIENCE="$(issuer_field "$POD_TOKEN_FILE" audience)"
POD_UID="$(issuer_field "$POD_TOKEN_FILE" uid)"
JUDGE_EXCHANGE_ACCOUNT="$(issuer_field "$JUDGE_EXCHANGE_TOKEN_FILE" account)"
JUDGE_EXCHANGE_AUDIENCE="$(issuer_field "$JUDGE_EXCHANGE_TOKEN_FILE" audience)"

admin_psql -c "create database ${DB_NAME};"
CREATED_DB=true
echo "dev-airlock: created isolated database $DB_NAME" >&2
DISPLAY_URL="$(pg_url_without_password "$POSTGRES_URL")"

echo "dev-airlock: starting dev-airlock-stands..." >&2
: >"$STANDS_LOG"
printf '0s\n' >"$CLOCK_OFFSET_FILE"
POD_GITHUB_HELD="$(jq -r 'to_entries | map(.key + ":" + .value) | join(",")' <<<"$POD_GITHUB_PERMISSIONS")"
STANDS_ARGS=(--dir "$STANDS_DIR" --clock-offset-file "$CLOCK_OFFSET_FILE"
  --address "s=$S_ADDRESS" --host "s=$S_HOST"
  --address "t=$T_ADDRESS" --host "t=$T_HOST"
  --address "microsoft=$MICROSOFT_ADDRESS"
  --host "microsoft=$MICROSOFT_HOST" --host "microsoft=$AZURE_RESOURCE_HOST"
  --address "aws=$AWS_ADDRESS" --host "aws=$AWS_HOST"
  --address "anthropic=$ANTHROPIC_ADDRESS" --host "anthropic=$ANTHROPIC_HOST"
  --installation "$GITHUB_OWNER=$GITHUB_INSTALLATION"
  --installation "$POD_GITHUB_OWNER=$POD_GITHUB_INSTALLATION"
  --installation-permissions "$POD_GITHUB_OWNER=$POD_GITHUB_HELD"
  --installation "$SECOND_GITHUB_OWNER=$SECOND_GITHUB_INSTALLATION"
  --repository "$GITHUB_REPOSITORY=$GITHUB_REPOSITORY_ID"
  --repository "$SECOND_GITHUB_REPOSITORY=$SECOND_GITHUB_REPOSITORY_ID"
  --personal-token "$PUBLIC_GITHUB_REPOSITORY=$PUBLIC_GITHUB_VALUE"
  --github-token-lifetime "$GITHUB_TOKEN_LIFETIME"
  --google-lifetime 7m
  --aws-session-token "$AWS_SESSION_TOKEN"
  --ask-answered-by "$APPROVER_LOGIN")
if [ -n "${DEV_AIRLOCK_PROXIED_GITHUB:-}" ]; then
  STANDS_ARGS+=(--address "github-tls=$GITHUB_PROXIED_ADDRESS")
  for name in "${GITHUB_NAMES[@]}"; do
    STANDS_ARGS+=(--host "github-tls=$name")
  done
fi
"$STANDS_BIN" "${STANDS_ARGS[@]}" \
  >"$STANDS_JSON" 2> >(trap '' TERM INT; exec tee -a "$STANDS_LOG" >&2) &
STANDS_PID=$!
await "dev-airlock-stands" "$STANDS_LOG" 'stands listening records=' "$STANDS_PID"

stand() { jq -r "$1" "$STANDS_JSON"; }
CA_CERT_FILE="$(stand .ca_cert_file)"
CA_KEY_FILE="$(stand .ca_key_file)"
PROXY_ROOT_FILE="$(stand .proxy_root_file)"
CA_URL="$(stand '.stands.ca.url')"
if [ -z "$PROXY_ROOT_FILE" ] || [ "$PROXY_ROOT_FILE" = null ] || [ -z "$CA_URL" ] || [ "$CA_URL" = null ]; then
  echo "dev-airlock: dev-airlock-stands reported no ca stand or proxy root (see $STANDS_JSON)" >&2
  exit 1
fi
cat "$PROXY_ROOT_FILE" "$CA_CERT_FILE" >"$TRUST_FILE"
RECORDS_URL="$(stand .records_url)"
AWS_KEY_ID="$(stand .aws_key_id)"
AWS_SECRET_KEY="$(stand .aws_secret_key)"
GITHUB_APP_ID="$(stand .github_app_id)"
GITHUB_APP_KEY_FILE="$(stand .github_app_key_file)"
GITHUB_URL="$(stand '.stands.github.url')"
GITHUB_GIT_ROOT="$(stand .github_git_root)"
GITHUB_CALLS_URL="$(stand .github_calls_url)"
GITHUB_DROP_URL="$(stand .github_drop_url)"
GOOGLE_URL="$(stand '.stands.google.url')"
ANTHROPIC_TOKEN_URL="$(stand '.stands["anthropic-token"].url')/v1/oauth/token"
IAM_URL="$(stand '.stands.iam.url')"
ANTHROPIC_ANSWER_URL="$(stand .anthropic_answer_url)"
ANTHROPIC_TOKENS_URL="$(stand .anthropic_tokens_url)"
IAM_TOKENS_URL="$(stand .iam_tokens_url)"
MODEL_URL="$(stand '.stands.model.url')"
MODEL_ANSWER_URL="$(stand .model_answer_url)"
DISPATCH_URL="$(stand '.stands.dispatch.url')"
JUDGE_DISPATCH_URL="${AIRLOCK_JUDGE_DISPATCH_URL:-$DISPATCH_URL}"
METADATA_URL="$(stand '.stands.metadata.url')"
METADATA_ADDRESS="$(stand '.stands.metadata.address')"
DISPATCH_OPEN_ISSUE="$(stand .dispatch_open_issue)"
DISPATCH_DONE_ISSUE="$(stand .dispatch_done_issue)"
DISPATCH_ANSWERED_ASK="$(stand .dispatch_answered_ask)"
S_URL="https://${S_HOST}"
T_URL="https://${T_HOST}"
MICROSOFT_URL="https://${MICROSOFT_HOST}"
AZURE_RESOURCE_URL="https://${AZURE_RESOURCE_HOST}"
AWS_URL="https://${AWS_HOST}"
ANTHROPIC_URL="https://${ANTHROPIC_HOST}"
DIAL_ALLOW="${S_HOST}:443 ${T_HOST}:443 ${MICROSOFT_HOST}:443 ${AZURE_RESOURCE_HOST}:443 ${AWS_HOST}:443 ${ANTHROPIC_HOST}:443"
RESOLVE="${S_HOST}=${S_ADDRESS%:*} ${T_HOST}=${T_ADDRESS%:*} ${MICROSOFT_HOST}=${MICROSOFT_ADDRESS%:*} ${AZURE_RESOURCE_HOST}=${MICROSOFT_ADDRESS%:*} ${AWS_HOST}=${AWS_ADDRESS%:*} ${ANTHROPIC_HOST}=${ANTHROPIC_ADDRESS%:*}"
GITHUB_PROXIED=""
if [ -n "${DEV_AIRLOCK_PROXIED_GITHUB:-}" ]; then
  GITHUB_PROXIED="${GITHUB_PROXIED_ADDRESS%:*}"
  for name in "${GITHUB_NAMES[@]}"; do
    RESOLVE+=" ${name}=${GITHUB_PROXIED}"
    DIAL_ALLOW+=" ${name}:443"
  done
fi

GITHUB_NAMES_JSON="$(printf '%s\n' "${GITHUB_NAMES[@]}" | jq -Rnc '[inputs]')"
cat >"$PROFILES_FILE" <<EOF
{"kinds": [
  {"name": "stest", "hosts": ["$S_HOST"], "ways": ["swap"]},
  {"name": "scoped", "hosts": ["$S_HOST"], "headers": ["authorization", "x-key"], "ways": ["swap"],
   "allow": [{"method": "GET", "pathPrefix": "/read"}]},
  {"name": "ghapp", "hosts": ["$S_HOST"], "ways": ["mint"]},
  {"name": "glogin", "hosts": ["$S_HOST"], "ways": ["mint"]},
  {"name": "azure", "hosts": ["$MICROSOFT_HOST", "$AZURE_RESOURCE_HOST"], "ways": ["exchange"]},
  {"name": "aws", "hosts": ["$AWS_HOST"], "ways": ["sign"]},
  {"name": "judged", "hosts": ["$S_HOST"], "ways": ["swap"]},
  {"name": "$POD_GITHUB_KIND", "hosts": $GITHUB_NAMES_JSON, "headers": ["Authorization"], "ways": ["mint"]},
  {"name": "$PUBLIC_GITHUB_KIND", "hosts": $GITHUB_NAMES_JSON, "headers": ["Authorization"], "ways": ["swap"]},
  {"name": "anthropic", "hosts": ["$ANTHROPIC_HOST"], "headers": ["Authorization"], "variables": ["ANTHROPIC_ADMIN_TOKEN"],
   "ways": ["mint"], "max_grant": "$ANTHROPIC_MAX_GRANT", "allow": $ANTHROPIC_ALLOW}
],
"profiles": [
  {"name": "$GITHUB_SECRET", "github": {"accounts": ["$GITHUB_OWNER"], "permissions": $GITHUB_PERMISSIONS}},
  {"name": "$PLAIN_GITHUB_PROFILE", "source": "$PLAIN_GITHUB_SOURCE",
   "github": {"accounts": ["$GITHUB_OWNER"], "permissions": $GITHUB_PERMISSIONS}},
  {"name": "$POD_GITHUB_PROFILE", "source": "$POD_GITHUB_SOURCE", "tier": "agent", "requesters": ["$SERVICE"],
   "github": {"accounts": ["$POD_GITHUB_OWNER"], "permissions": $POD_GITHUB_PERMISSIONS, "value": "token"}},
  {"name": "$ROUTED_GITHUB_PROFILE", "source": "$ROUTED_GITHUB_SOURCE", "tier": "agent", "requesters": ["$SERVICE"],
   "github": {"accounts": ["$GITHUB_OWNER", "$SECOND_GITHUB_OWNER"], "permissions": $GITHUB_PERMISSIONS}},
  {"name": "$PUBLIC_GITHUB_PROFILE", "source": "$PUBLIC_GITHUB_SOURCE", "tier": "agent", "requesters": ["$SERVICE"]},
  {"name": "$ANTHROPIC_NARROWED_SECRET", "allow": $ANTHROPIC_ALLOW}
]}
EOF

POLICY="$(jq -c -f "$SCRIPT_DIR/lib/ca-policy.jq" "$PROFILES_FILE")"
if ! curl -sSf -o /dev/null -X POST -H 'Content-Type: application/json' --data "$POLICY" "$CA_URL/policy"; then
  echo "dev-airlock: the ca stand at $CA_URL refused its policy $POLICY" >&2
  exit 1
fi
echo "dev-airlock: the ca stand's policy names $POLICY" >&2

jq -n \
  --arg prefix "$SECRETS_PREFIX" \
  --arg service "$SERVICE" --arg approver "$APPROVER_LOGIN" \
  --arg demo "$DEMO_VALUE" --arg scoped "$SCOPED_VALUE" \
  --arg judged "$JUDGED_VALUE" --arg unjudged "$UNJUDGED_VALUE" --arg shared "$SHARED_VALUE" \
  --arg admin "$ADMIN_VALUE" --arg second "$SECOND_JUDGED_VALUE" --arg maxgrant "$ADMIN_MAX_GRANT" \
  --arg judge "$JUDGE_SECONDS" --arg secondjudge "$SECOND_JUDGE_SECONDS" \
  --arg guidance "$JUDGE_GUIDANCE" --arg secondguidance "$SECOND_JUDGE_GUIDANCE" \
  --arg appid "$GITHUB_APP_ID" --rawfile appkey "$GITHUB_APP_KEY_FILE" \
  --arg owner "$GITHUB_OWNER" --arg podowner "$POD_GITHUB_OWNER" --arg podkind "$POD_GITHUB_KIND" \
  --arg routedowners "$GITHUB_OWNER $SECOND_GITHUB_OWNER" \
  --arg publickind "$PUBLIC_GITHUB_KIND" --arg publicvalue "$PUBLIC_GITHUB_VALUE" \
  --arg awskey "$AWS_KEY_ID" --arg awssecret "$AWS_SECRET_KEY" --arg awssession "$AWS_SESSION_TOKEN" \
  --arg anthropicgrant "$ANTHROPIC_MAX_GRANT" \
  --arg narrowedaccount "$ANTHROPIC_NARROWED_ACCOUNT" --arg kindaccount "$ANTHROPIC_KIND_ACCOUNT" \
  '{secrets: [
     {name: ($prefix + "airlock-demo-token"),
      tags: {owner: $service, tier: "agent", proxy: "stest"}, value: $demo},
     {name: ($prefix + "airlock-scoped-token"),
      tags: {owner: $service, tier: "agent", proxy: "scoped"}, value: $scoped},
     {name: ($prefix + "airlock-github-app"),
      tags: {owner: $service, tier: "agent", type: "github-app", "github-owners": $owner, proxy: "ghapp"},
      value: ({app_id: $appid, private_key: $appkey} | tojson)},
     {name: ($prefix + "airlock-plain-github-app"),
      tags: {owner: $service, tier: "agent", type: "github-app", "github-owners": $owner},
      value: ({app_id: $appid, private_key: $appkey} | tojson)},
     {name: ($prefix + "airlock-pod-github-app"),
      tags: {owner: $service, tier: "agent", type: "github-app", "github-owners": $podowner, proxy: $podkind},
      value: ({app_id: $appid, private_key: $appkey} | tojson)},
     {name: ($prefix + "airlock-routed-github-app"),
      tags: {owner: $service, tier: "agent", type: "github-app", "github-owners": $routedowners, proxy: $podkind},
      value: ({app_id: $appid, private_key: $appkey} | tojson)},
     {name: ($prefix + "airlock-public-github-token"),
      tags: {owner: $service, tier: "agent", proxy: $publickind}, value: $publicvalue},
     {name: ($prefix + "airlock-google-login"),
      tags: {owner: $service, tier: "agent", type: "google-login", proxy: "glogin"},
      value: ({type: "authorized_user", client_id: "the-stand-in-client",
               client_secret: "the-stand-in-client-secret",
               refresh_token: "the-stand-in-refresh-token"} | tojson)},
     {name: ($prefix + "airlock-azure-login"),
      tags: {owner: $approver, tier: "human", type: "azure-login", proxy: "azure"},
      value: ({tenant_id: "the-stand-in-tenant", client_id: "the-stand-in-application"} | tojson)},
     {name: ($prefix + "airlock-aws-key"),
      tags: {owner: $service, tier: "agent", proxy: "aws"},
      value: ({access_key_id: $awskey, secret_access_key: $awssecret,
               session_token: $awssession} | tojson)},
     {name: ($prefix + "airlock-judged-token"),
      tags: {owner: $approver, tier: "human", judge: $judge, guidance: $guidance, proxy: "judged"}, value: $judged},
     {name: ($prefix + "airlock-unjudged-token"),
      tags: {owner: $approver, tier: "human", proxy: "judged"}, value: $unjudged},
     {name: ($prefix + "airlock-shared-token"),
      tags: {owner: "shared", tier: "human", judge: $judge, proxy: "judged"}, value: $shared},
     {name: ($prefix + "airlock-admin-token"),
      tags: {owner: $approver, tier: "human", admin: "true",
             requesters: ($approver + " " + $service), "max-grant": $maxgrant, judge: $judge, proxy: "judged"},
      value: $admin},
     {name: ($prefix + "airlock-second-judged-token"),
      tags: {owner: $approver, tier: "human", judge: $secondjudge, guidance: $secondguidance, proxy: "judged"}, value: $second},
     {name: ($prefix + "airlock-anthropic-narrowed"),
      tags: {owner: $approver, tier: "human", admin: "true", type: "anthropic-federation",
             requesters: ($approver + " " + $service), "max-grant": $anthropicgrant,
             proxy: "anthropic", "proxy-narrowed": "true"},
      value: ({organization_id: "00000000-0000-4000-8000-0000000000a1", federation_rule_id: "fdrl_01airlocknarrowed",
               service_account_id: "svac_01airlocknarrowed", service_account: $narrowedaccount,
               workspace_id: "wrkspc_01airlocknarrowed"} | tojson)},
     {name: ($prefix + "airlock-anthropic-kind"),
      tags: {owner: $approver, tier: "human", admin: "true", type: "anthropic-federation",
             requesters: ($approver + " " + $service), "max-grant": $anthropicgrant, proxy: "anthropic"},
      value: ({organization_id: "00000000-0000-4000-8000-0000000000a2", federation_rule_id: "fdrl_01airlockkind",
               service_account_id: "svac_01airlockkind", service_account: $kindaccount,
               workspace_id: "wrkspc_01airlockkind"} | tojson)}
   ]}' >"$MEMORY_SECRETS_FILE"
chmod 600 "$MEMORY_SECRETS_FILE"
printf '%s' "$AZURE_FEDERATED_TOKEN" >"$AZURE_TOKEN_FILE"
chmod 600 "$AZURE_TOKEN_FILE"

FRONT_PID=""
start_front() {
  local name="$1" listen_json="$2" log="$3" backends="$4"
  : >"$log"
  : >"$backends"
  "$STANDS_BIN" front --listen 127.0.0.1:0 --backends-file "$backends" \
    >"$listen_json" 2> >(trap '' TERM INT; exec tee -a "$log" >&2) &
  FRONT_PID=$!
  await "the $name front" "$log" 'front listening addr=' "$FRONT_PID"
}
echo "dev-airlock: starting the API and proxy fronts..." >&2
start_front "API" "$API_FRONT_JSON" "$API_FRONT_LOG" "$API_BACKENDS"
API_FRONT_PID="$FRONT_PID"
start_front "proxy" "$PROXY_FRONT_JSON" "$PROXY_FRONT_LOG" "$PROXY_BACKENDS"
PROXY_FRONT_PID="$FRONT_PID"
API_FRONT_URL="$(jq -r .url "$API_FRONT_JSON")"
PROXY_FRONT_URL="$(jq -r .url "$PROXY_FRONT_JSON")"

start_broker() {
  local n="$1" log="$2"
  : >"$log"
  BROKER_DATABASE_URL="$POSTGRES_URL" \
  BROKER_PUBLIC_URL="$API_FRONT_URL" \
  BROKER_LISTEN_ADDR="127.0.0.1:0" \
  BROKER_METRICS_LISTEN_ADDR="127.0.0.1:0" \
  BROKER_MACHINE_LOGIN_URL="http://127.0.0.1/credentials/machine" \
  BROKER_SECRETS_STORE="memory" \
  BROKER_SECRETS_PREFIX="$SECRETS_PREFIX" \
  BROKER_MEMORY_SECRETS_FILE="$MEMORY_SECRETS_FILE" \
  BROKER_DRAIN_SECONDS=0 \
  BROKER_K8S_OIDC_ISSUER="$ISSUER_URL" \
  BROKER_K8S_OIDC_AUDIENCE="$BROKER_AUDIENCE" \
  BROKER_EXCHANGE_K8S_AUDIENCE="$JUDGE_EXCHANGE_AUDIENCE" \
  BROKER_EXCHANGE_READ_ACCOUNTS="$JUDGE_EXCHANGE_ACCOUNT=dispatch-judge=dispatch-judge" \
  BROKER_API_ACCOUNTS="dispatch=$API_ACCOUNT listener=$LISTENER_ACCOUNT" \
  BROKER_SERVICE_LOGINS="$SERVICE=$REGISTRAR_ACCOUNT" \
  BROKER_SERVICES="$SERVICE=$POD_ACCOUNT" \
  BROKER_SIGNIN_ISSUER="$ISSUER_URL" \
  BROKER_SIGNIN_CLIENT_ID="$SIGNIN_CLIENT_ID" \
  BROKER_SIGNIN_CLIENT_SECRET_FILE="$SIGNIN_SECRET_FILE" \
  BROKER_SIGNIN_DOMAIN="$SIGNIN_DOMAIN" \
  BROKER_AZURE_TOKEN_FILE="$AZURE_TOKEN_FILE" \
  BROKER_AZURE_LOGIN_SECRET="$AZURE_SECRET" \
  BROKER_SERVICE_ACCOUNT_SECRETS="$ANTHROPIC_NARROWED_SECRET=$ANTHROPIC_NARROWED_ACCOUNT $ANTHROPIC_KIND_SECRET=$ANTHROPIC_KIND_ACCOUNT" \
  BROKER_PROFILES_FILE="$PROFILES_FILE" \
  BROKER_AIRLOCK_LISTEN_ADDR="127.0.0.1:0" \
  BROKER_AIRLOCK_PROXY_URL="$PROXY_FRONT_URL" \
  BROKER_PROXY_CA_POOL="$CA_POOL" \
  BROKER_PROXY_TEST_CA_URL="$CA_URL" \
  BROKER_PROXY_TEST_CLOCK_OFFSET_FILE="$CLOCK_OFFSET_FILE" \
  BROKER_AIRLOCK_IDLE_SECONDS="$IDLE_SECONDS" \
  BROKER_AIRLOCK_TEST_GITHUB_API_BASE="$GITHUB_URL" \
  BROKER_AIRLOCK_TEST_GOOGLE_TOKEN_URL="$GOOGLE_URL/token" \
  BROKER_AIRLOCK_TEST_ANTHROPIC_TOKEN_URL="$ANTHROPIC_TOKEN_URL" \
  BROKER_AIRLOCK_TEST_IAM_CREDENTIALS_URL="$IAM_URL" \
  BROKER_AIRLOCK_TEST_UPSTREAM_CA_FILE="$CA_CERT_FILE" \
  BROKER_AIRLOCK_TEST_DIAL_ALLOW="$DIAL_ALLOW" \
  BROKER_AIRLOCK_TEST_RESOLVE="$RESOLVE" \
  BROKER_AIRLOCK_TEST_KEEP_VALUES="$KEEP_VALUES" \
  BROKER_AIRLOCK_TEST_NO_KIND="$NO_KIND" \
  BROKER_AIRLOCK_TEST_AZURE_AUTHORITY="$MICROSOFT_HOST" \
  BROKER_JUDGE_MODEL_URL="$MODEL_URL" \
  BROKER_JUDGE_MODEL="$JUDGE_MODEL" \
  BROKER_JUDGE_MODEL_PROTOCOL="$JUDGE_MODEL_PROTOCOL" \
  BROKER_JUDGE_MODEL_AUDIENCE="$JUDGE_MODEL_AUDIENCE" \
  BROKER_JUDGE_DISPATCH_URL="$JUDGE_DISPATCH_URL" \
  BROKER_JUDGE_DISPATCH_EXCHANGE_TOKEN_FILE="$JUDGE_EXCHANGE_TOKEN_FILE" \
  BROKER_JUDGE_TEST_SKIP_CHECKS="$JUDGE_SKIP_CHECKS" \
  GCE_METADATA_HOST="$METADATA_ADDRESS" \
  KUBERNETES_SERVICE_HOST='' \
  "$BROKER_BIN" > >(trap '' TERM INT; exec tee -a "$log" >&2) 2>&1 &
  BROKER_PIDS[n]=$!
}

BROKER_LOGS=()
BROKER_API_ADDRS=()
BROKER_PROXY_ADDRS=()
for n in $(seq 1 "$BROKER_COUNT"); do
  log="$WORK_DIR/broker$n.log"
  BROKER_LOGS[n]="$log"
  echo "dev-airlock: starting broker $n of $BROKER_COUNT..." >&2
  start_broker "$n" "$log"
done
for n in $(seq 1 "$BROKER_COUNT"); do
  await "broker $n" "${BROKER_LOGS[n]}" '"message":"airlock proxy listening"' "${BROKER_PIDS[n]}"
  AWAITING="broker $n's intermediate from dev-airlock-stands' CA stand (see ${BROKER_LOGS[n]})"
  until grep -q '"message":"proxy intermediate"' "${BROKER_LOGS[n]}" 2>/dev/null; do
    if ! kill -0 "${BROKER_PIDS[n]}" 2>/dev/null; then
      AWAITING=""
      echo "dev-airlock: broker $n exited during startup (see ${BROKER_LOGS[n]})" >&2
      exit 1
    fi
    if ! kill -0 "$STANDS_PID" 2>/dev/null; then
      AWAITING=""
      echo "dev-airlock: dev-airlock-stands exited during startup (see $STANDS_LOG)" >&2
      exit 1
    fi
    sleep 0.5
  done
  AWAITING=""
  BROKER_API_ADDRS[n]="$(logged_addr 'broker listening' "${BROKER_LOGS[n]}")"
  BROKER_PROXY_ADDRS[n]="$(logged_addr 'airlock proxy listening' "${BROKER_LOGS[n]}")"
  if [ -z "${BROKER_API_ADDRS[n]}" ] || [ -z "${BROKER_PROXY_ADDRS[n]}" ]; then
    echo "dev-airlock: broker $n logged no API or proxy address" >&2
    exit 1
  fi
done

printf '%s\n' "${BROKER_API_ADDRS[@]}" >"$API_BACKENDS"
printf '%s\n' "${BROKER_PROXY_ADDRS[@]}" >"$PROXY_BACKENDS"

AWAITING="the API front to answer /healthz (see $API_FRONT_LOG)"
until curl -sf "${API_FRONT_URL}/healthz" >/dev/null 2>&1; do
  if ! kill -0 "$API_FRONT_PID" 2>/dev/null; then
    AWAITING=""
    echo "dev-airlock: the API front exited during startup (see $API_FRONT_LOG)" >&2
    exit 1
  fi
  for n in "${!BROKER_PIDS[@]}"; do
    if ! kill -0 "${BROKER_PIDS[n]}" 2>/dev/null; then
      AWAITING=""
      echo "dev-airlock: broker $n exited during startup (see ${BROKER_LOGS[n]})" >&2
      exit 1
    fi
  done
  sleep 0.5
done
AWAITING=""

echo "dev-airlock: enrolling a pod session..." >&2
mkdir -p "$KEY_DIR"
THUMBPRINT="$("$AGENT_SECRETS_BIN" keygen --out "$KEY_DIR")"
"$STANDS_BIN" enroll-pod \
  --url "$API_FRONT_URL" \
  --service "$SERVICE" \
  --token-file "$REGISTRAR_TOKEN_FILE" \
  --pod-token-file "$POD_TOKEN_FILE" \
  --pod-uid "$POD_UID" \
  --thumbprint "$THUMBPRINT" \
  >"$ENROLL_JSON"
ENROLLMENT_ID="$(jq -r .enrollment_id "$ENROLL_JSON")"
if [ -z "$ENROLLMENT_ID" ] || [ "$ENROLLMENT_ID" = null ]; then
  echo "dev-airlock: the enrolment answered no enrollment id" >&2
  exit 1
fi
printf '%s' "$ENROLLMENT_ID" >"$KEY_DIR/enrollment"
echo "dev-airlock: enrolled pod session $ENROLLMENT_ID (pod $POD_UID, service $SERVICE)" >&2

AGENT_SECRETS_URL="$API_FRONT_URL" AGENT_SECRETS_KEY_DIR="$KEY_DIR" \
  "$AGENT_SECRETS_BIN" renew --pod-token-file "$POD_TOKEN_FILE" >"$RENEW_LOG" 2>&1 &
RENEW_PID=$!
echo "dev-airlock: renewing pod session $ENROLLMENT_ID's lease (agent-secrets renew, pid $RENEW_PID, log $RENEW_LOG)" >&2

BROKER_BANNER=""
for n in $(seq 1 "$BROKER_COUNT"); do
  if [ -n "$BROKER_BANNER" ]; then
    BROKER_BANNER+=$'\n'
  fi
  BROKER_BANNER+="  broker $n:            api ${BROKER_API_ADDRS[n]}, proxy ${BROKER_PROXY_ADDRS[n]}, pid ${BROKER_PIDS[n]}, log ${BROKER_LOGS[n]}"
done
BROKER_BANNER+=$'\n'"  session renewer:     pid $RENEW_PID, agent-secrets renew --pod-token-file $POD_TOKEN_FILE, log $RENEW_LOG"
BROKER_BANNER+=$'\n'"  dev-airlock-stands:  pid $STANDS_PID, log $STANDS_LOG"
BROKER_BANNER+=$'\n'"  api front:           pid $API_FRONT_PID, log $API_FRONT_LOG"

cat <<EOF

dev-airlock: ready.

  export AGENT_SECRETS_URL=$API_FRONT_URL
  export AGENT_SECRETS_KEY_DIR=$(printf %q "$KEY_DIR")
  export AGENT_SECRETS_ACCOUNT_TOKEN_FILE=$(printf %q "$ACCOUNT_TOKEN_FILE")
  export AIRLOCK_PROXY_URL=$PROXY_FRONT_URL
  export AIRLOCK_DIR=$(printf %q "$WORK_DIR")
  export AIRLOCK_CA_CERT_FILE=$(printf %q "$TRUST_FILE")
  export PROXY_ROOT_FILE=$(printf %q "$PROXY_ROOT_FILE")
  export PROXY_STANDS_CA_CERT_FILE=$(printf %q "$CA_CERT_FILE")
  export PROXY_STANDS_CA_KEY_FILE=$(printf %q "$CA_KEY_FILE")
  export PROXY_CA_URL=$CA_URL
  export PROXY_CA_POOL=$CA_POOL
  export PROXY_CLOCK_OFFSET_FILE=$(printf %q "$CLOCK_OFFSET_FILE")
  export AIRLOCK_PROFILES_FILE=$(printf %q "$PROFILES_FILE")
  export AIRLOCK_MEMORY_SECRETS_FILE=$(printf %q "$MEMORY_SECRETS_FILE")
  export AIRLOCK_RECORDS_URL=$RECORDS_URL
  export AIRLOCK_S_URL=$S_URL
  export AIRLOCK_S_RECORDS=$RECORDS_URL/records/s
  export AIRLOCK_T_URL=$T_URL
  export AIRLOCK_T_RECORDS=$RECORDS_URL/records/t
  export AIRLOCK_GITHUB_URL=$GITHUB_URL
  export AIRLOCK_GITHUB_RECORDS=$RECORDS_URL/records/github
  export AIRLOCK_GOOGLE_URL=$GOOGLE_URL
  export AIRLOCK_GOOGLE_RECORDS=$RECORDS_URL/records/google
  export AIRLOCK_MICROSOFT_URL=$MICROSOFT_URL
  export AIRLOCK_MICROSOFT_RECORDS=$RECORDS_URL/records/microsoft
  export AIRLOCK_AZURE_RESOURCE_URL=$AZURE_RESOURCE_URL
  export AIRLOCK_AWS_URL=$AWS_URL
  export AIRLOCK_AWS_RECORDS=$RECORDS_URL/records/aws
  export AIRLOCK_AWS_KEY_ID=$AWS_KEY_ID
  export AIRLOCK_GITHUB_APP_KEY_FILE=$(printf %q "$GITHUB_APP_KEY_FILE")
  export AIRLOCK_MODEL_URL=$MODEL_URL
  export AIRLOCK_MODEL_RECORDS=$RECORDS_URL/records/model
  export AIRLOCK_MODEL_ANSWER_URL=$MODEL_ANSWER_URL
  export AIRLOCK_DISPATCH_URL=$DISPATCH_URL
  export AIRLOCK_DISPATCH_RECORDS=$RECORDS_URL/records/dispatch
  export AIRLOCK_JUDGE_EXCHANGE_TOKEN_FILE=$(printf %q "$JUDGE_EXCHANGE_TOKEN_FILE")
  export AIRLOCK_DISPATCH_OPEN_ISSUE=$DISPATCH_OPEN_ISSUE
  export AIRLOCK_DISPATCH_DONE_ISSUE=$DISPATCH_DONE_ISSUE
  export AIRLOCK_DISPATCH_ANSWERED_ASK=$DISPATCH_ANSWERED_ASK
  export AIRLOCK_METADATA_URL=$METADATA_URL
  export AIRLOCK_METADATA_RECORDS=$RECORDS_URL/records/metadata
  export AIRLOCK_ANTHROPIC_URL=$ANTHROPIC_URL
  export AIRLOCK_ANTHROPIC_ADDRESS=${ANTHROPIC_ADDRESS%:*}
  export AIRLOCK_ANTHROPIC_RECORDS=$RECORDS_URL/records/anthropic
  export AIRLOCK_ANTHROPIC_TOKEN_URL=$ANTHROPIC_TOKEN_URL
  export AIRLOCK_ANTHROPIC_TOKEN_RECORDS=$RECORDS_URL/records/anthropic-token
  export AIRLOCK_ANTHROPIC_TOKENS_URL=$ANTHROPIC_TOKENS_URL
  export AIRLOCK_ANTHROPIC_ANSWER_URL=$ANTHROPIC_ANSWER_URL
  export AIRLOCK_IAM_URL=$IAM_URL
  export AIRLOCK_IAM_RECORDS=$RECORDS_URL/records/iam
  export AIRLOCK_IAM_TOKENS_URL=$IAM_TOKENS_URL
  export AIRLOCK_ANTHROPIC_NARROWED_SECRET=$ANTHROPIC_NARROWED_SECRET
  export AIRLOCK_ANTHROPIC_KIND_SECRET=$ANTHROPIC_KIND_SECRET
  export AIRLOCK_ANTHROPIC_NARROWED_ACCOUNT=$ANTHROPIC_NARROWED_ACCOUNT
  export AIRLOCK_ANTHROPIC_KIND_ACCOUNT=$ANTHROPIC_KIND_ACCOUNT
  export AIRLOCK_JUDGE_MODEL=$JUDGE_MODEL
  export AIRLOCK_JUDGE_AUDIENCE=$JUDGE_MODEL_AUDIENCE
  export AIRLOCK_JUDGE_SECONDS=$JUDGE_SECONDS
  export AIRLOCK_SECOND_JUDGE_SECONDS=$SECOND_JUDGE_SECONDS
  export AIRLOCK_JUDGED_SECRET=$JUDGED_SECRET
  export AIRLOCK_UNJUDGED_SECRET=$UNJUDGED_SECRET
  export AIRLOCK_SHARED_SECRET=$SHARED_SECRET
  export AIRLOCK_ADMIN_SECRET=$ADMIN_SECRET
  export AIRLOCK_SECOND_JUDGED_SECRET=$SECOND_JUDGED_SECRET
  export AIRLOCK_JUDGE_GUIDANCE='$JUDGE_GUIDANCE'
  export AIRLOCK_SECOND_JUDGE_GUIDANCE='$SECOND_JUDGE_GUIDANCE'
  export AIRLOCK_ADMIN_MAX_GRANT=$ADMIN_MAX_GRANT
  export AIRLOCK_APPROVER=$APPROVER_LOGIN
  export AIRLOCK_SIGNIN_URL=$ISSUER_URL
  export AIRLOCK_ENROLLMENT=$ENROLLMENT_ID
  export AIRLOCK_GITHUB_TLS_RECORDS=$RECORDS_URL/records/github-tls
  export AIRLOCK_GITHUB_CALLS_URL=$GITHUB_CALLS_URL
  export AIRLOCK_GITHUB_GIT_ROOT=$(printf %q "$GITHUB_GIT_ROOT")
  export AIRLOCK_GITHUB_PROXIED_ADDRESS=$GITHUB_PROXIED
  export AIRLOCK_POD_GITHUB_PROFILE=$POD_GITHUB_PROFILE
  export AIRLOCK_POD_GITHUB_OWNER=$POD_GITHUB_OWNER
  export AIRLOCK_POD_GITHUB_INSTALLATION=$POD_GITHUB_INSTALLATION
  export AIRLOCK_GITHUB_DROP_URL=$GITHUB_DROP_URL
  export AIRLOCK_ROUTED_GITHUB_PROFILE=$ROUTED_GITHUB_PROFILE
  export AIRLOCK_PUBLIC_GITHUB_PROFILE=$PUBLIC_GITHUB_PROFILE
  export AIRLOCK_GITHUB_OWNER=$GITHUB_OWNER
  export AIRLOCK_GITHUB_INSTALLATION=$GITHUB_INSTALLATION
  export AIRLOCK_SECOND_GITHUB_OWNER=$SECOND_GITHUB_OWNER
  export AIRLOCK_SECOND_GITHUB_INSTALLATION=$SECOND_GITHUB_INSTALLATION
  export AIRLOCK_GITHUB_REPOSITORY=$GITHUB_REPOSITORY
  export AIRLOCK_GITHUB_REPOSITORY_ID=$GITHUB_REPOSITORY_ID
  export AIRLOCK_SECOND_GITHUB_REPOSITORY=$SECOND_GITHUB_REPOSITORY
  export AIRLOCK_SECOND_GITHUB_REPOSITORY_ID=$SECOND_GITHUB_REPOSITORY_ID
  export AIRLOCK_PUBLIC_GITHUB_REPOSITORY=$PUBLIC_GITHUB_REPOSITORY
  export DEV_BROKER_DIR=$(printf %q "$BASE_DIR")
  export PATH=$(printf %q "$BASE_BIN_DIR"):\$PATH

$BROKER_BANNER
  secrets:             $DEMO_SECRET and $SCOPED_SECRET (stored, kinds stest and scoped, bound to
                       $S_HOST; $SCOPED_SECRET in authorization and x-key, GET /read alone),
                       $GITHUB_SECRET (github-app, kind ghapp, installation $GITHUB_INSTALLATION on
                       $GITHUB_OWNER; $PLAIN_GITHUB_PROFILE is a profile of $PLAIN_GITHUB_SOURCE, the
                       same App with no proxy tag, released as its value; $POD_GITHUB_PROFILE is a
                       value token of $POD_GITHUB_SOURCE on $POD_GITHUB_OWNER, installation
                       $POD_GITHUB_INSTALLATION, behind kind $POD_GITHUB_KIND, GitHub's own names,
                       answered at ${GITHUB_PROXIED:-no address, since DEV_AIRLOCK_PROXIED_GITHUB is unset}), $GOOGLE_SECRET
                       (google-login, kind glogin), $AZURE_SECRET (kind azure, human tier),
                       $AWS_SECRET (kind aws), and $ANTHROPIC_NARROWED_SECRET and $ANTHROPIC_KIND_SECRET
                       (anthropic-federation, kind anthropic, human tier, an administrator's;
                       $ANTHROPIC_NARROWED_SECRET proxy-narrowed with a profile of the kind's three
                       rows, $ANTHROPIC_KIND_SECRET with none), each behind the proxy by its proxy tag;
                       the kinds are in $PROFILES_FILE
  anthropic:           the Admin API stand answers $ANTHROPIC_HOST on ${ANTHROPIC_ADDRESS%:*}; the
                       broker mints at the iam stand ($IAM_URL) and the token exchange stand
                       ($ANTHROPIC_TOKEN_URL), which answers an expires_in of 3600 until a check
                       POSTs {"expires_in": <seconds>} to $ANTHROPIC_ANSWER_URL; what each minted is
                       at $IAM_TOKENS_URL and $ANTHROPIC_TOKENS_URL
  GitHub fixtures:     $ROUTED_GITHUB_PROFILE gives installation slots $GITHUB_INSTALLATION ($GITHUB_OWNER)
                       and $SECOND_GITHUB_INSTALLATION ($SECOND_GITHUB_OWNER); $PUBLIC_GITHUB_PROFILE is separate.
                       Calls are recorded at $GITHUB_CALLS_URL. A POST to $GITHUB_DROP_URL cuts the next
                       comment's answer. GitHub's names reach the stand at
                       ${GITHUB_PROXIED:-no address, since DEV_AIRLOCK_PROXIED_GITHUB is unset}
  judge:               $JUDGE_MODEL at $MODEL_URL, which answers grant until a check
                       POSTs another answer to $MODEL_ANSWER_URL; it reads, as data for the
                       model, $DISPATCH_OPEN_ISSUE (open) and $DISPATCH_DONE_ISSUE (done) at
                       $DISPATCH_URL and the one ask that stand holds, $DISPATCH_ANSWERED_ASK on
                       $DISPATCH_OPEN_ISSUE, answered by $APPROVER_LOGIN, and mints its own
                       credential at the metadata stand on $METADATA_ADDRESS.
                       Who decides each key is its own judge tag: the judge decides up to
                       $JUDGE_SECONDS seconds of $JUDGED_SECRET and $SECOND_JUDGE_SECONDS of
                       $SECOND_JUDGED_SECRET (owned by $APPROVER_LOGIN, each against its guidance
                       tag) and $JUDGE_SECONDS of $SHARED_SECRET (owned by nobody). A request for
                       them alone is the judge's: no approve_url,
                       a read-only page, never listed; granted, or refused for good. No request
                       has to cite anything. $ADMIN_SECRET carries the same $JUDGE_SECONDS-second judge tag
                       and is an administrator's secret (admin: "true", requesters $APPROVER_LOGIN
                       and $SERVICE, max-grant $ADMIN_MAX_GRANT), and $UNJUDGED_SECRET carries no
                       judge tag: each is $APPROVER_LOGIN's card, and so is any request with one of
                       them beside a judge key. Ask with
                       agent-secrets request $JUDGED_SECRET --ttl 10m --reason "<what, naming the stack check run>"
  approver:            $APPROVER_LOGIN, who approves $AZURE_SECRET, $ANTHROPIC_NARROWED_SECRET and
                       $ANTHROPIC_KIND_SECRET on ${API_FRONT_URL}/approve/<record>;
                       the sign-in at $ISSUER_URL signs that person in with no page to fill in,
                       and a POST to ${API_FRONT_URL}/approve needs an Origin header or the page answers 403
  database:            $DISPLAY_URL  (this instance's own; created and dropped by this script)
  stand-ins:           $STANDS_DIR  (each one's certificate; their authority is $CA_CERT_FILE)
  proxy chain:         each broker's intermediate from the ca stand at $CA_URL, under the test root
                       $PROXY_ROOT_FILE; certificates dated by $CLOCK_OFFSET_FILE (now "0s");
                       a client of this stack trusts $TRUST_FILE, both roots
  dev-broker.sh:       $BASE_DIR  (its own broker, issuer, tokens and database, logged to $DEV_BROKER_LOG)

  A command behind the airlock gets a placeholder, not a value: ask for one with
  agent-secrets $DEMO_SECRET -- <command>, whose HTTPS_PROXY is the proxy front above, and read
  what $S_HOST was actually sent at $RECORDS_URL/records/s. Press Ctrl-C here to stop
  every process this script started.

  dev-broker.sh printed a banner of its own above, for its own broker: where the two name the
  same variable - AGENT_SECRETS_URL, AGENT_SECRETS_ACCOUNT_TOKEN_FILE, PATH - this one is the
  airlock's stack and the one to export.
EOF

wait "${BROKER_PIDS[1]}"
