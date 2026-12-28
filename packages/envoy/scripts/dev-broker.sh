#!/usr/bin/env bash
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ENVOY_DIR="$(cd "$SCRIPT_DIR/.." && pwd)"
# shellcheck source-path=SCRIPTDIR source=lib/pg-url.sh
. "$SCRIPT_DIR/lib/pg-url.sh"
# shellcheck source-path=SCRIPTDIR source=lib/await.sh
. "$SCRIPT_DIR/lib/await.sh"
await_as dev-broker ' (see %s)'

POSTGRES_CONTAINER="dispatch-pg"

LISTEN_ADDR="127.0.0.1:0"
PUBLIC_URL="http://127.0.0.1:0"
APPROVER_LOGIN="ada@example.com"

if [ -n "${DEV_BROKER_POSTGRES_URL:-}" ] && ! [[ "$DEV_BROKER_POSTGRES_URL" =~ ^(postgres(ql)?://[^/?]+)/[^/?]*(\?.*)?$ ]]; then
  echo "dev-broker: DEV_BROKER_POSTGRES_URL must be postgres://<user>@<host>:<port>/<database>" >&2
  exit 2
fi
POSTGRES_SERVER="${BASH_REMATCH[1]:-}"
POSTGRES_QUERY="${BASH_REMATCH[3]:-}"
if { [ -n "${DEV_BROKER_GCP_PREFIX:-}" ] && [ -z "${DEV_BROKER_GCP_KMS_KEY_NAME:-}" ]; } ||
  { [ -z "${DEV_BROKER_GCP_PREFIX:-}" ] && [ -n "${DEV_BROKER_GCP_KMS_KEY_NAME:-}" ]; }; then
  echo "dev-broker: DEV_BROKER_GCP_PREFIX and DEV_BROKER_GCP_KMS_KEY_NAME are set together or not at all" >&2
  exit 2
fi
if { [ -n "${DEV_BROKER_ONEPASSWORD_VAULT:-}" ] && [ -z "${DEV_BROKER_ONEPASSWORD_TOKEN_FILE:-}" ]; } ||
  { [ -z "${DEV_BROKER_ONEPASSWORD_VAULT:-}" ] && [ -n "${DEV_BROKER_ONEPASSWORD_TOKEN_FILE:-}" ]; }; then
  echo "dev-broker: DEV_BROKER_ONEPASSWORD_VAULT and DEV_BROKER_ONEPASSWORD_TOKEN_FILE are set together or not at all" >&2
  exit 2
fi
if [ -n "${DEV_BROKER_ONEPASSWORD_DAILY_REQUESTS:-}" ] && [ -z "${DEV_BROKER_ONEPASSWORD_VAULT:-}" ]; then
  echo "dev-broker: DEV_BROKER_ONEPASSWORD_DAILY_REQUESTS is the budget of a broker on a 1Password vault, and DEV_BROKER_ONEPASSWORD_VAULT is not set" >&2
  exit 2
fi
if [ -n "${DEV_BROKER_GCP_PREFIX:-}" ] && [ -n "${DEV_BROKER_ONEPASSWORD_VAULT:-}" ]; then
  echo "dev-broker: DEV_BROKER_GCP_* and DEV_BROKER_ONEPASSWORD_* each choose the broker's store: set one of them" >&2
  exit 2
fi
if [ -n "${DEV_BROKER_PROXIED_GITHUB_IP:-}" ] && ! [[ "$DEV_BROKER_PROXIED_GITHUB_IP" =~ ^(loopback|127\.[0-9]{1,3}\.[0-9]{1,3}\.[0-9]{1,3})$ ]]; then
  echo "dev-broker: DEV_BROKER_PROXIED_GITHUB_IP must be a loopback address of 127.0.0.0/8, on whose port 443 the stands serve the proxied GitHub, or loopback for the first that has that port free" >&2
  exit 2
fi
if [ -n "${DEV_BROKER_POLICY_STORE:-}" ] && [ "$DEV_BROKER_POLICY_STORE" != 1 ]; then
  echo "dev-broker: DEV_BROKER_POLICY_STORE is 1 or unset" >&2
  exit 2
fi
if [ -n "${DEV_BROKER_POLICY_STORE:-}" ] && [ -n "${DEV_BROKER_GCP_PREFIX:-}${DEV_BROKER_ONEPASSWORD_VAULT:-}" ]; then
  echo "dev-broker: DEV_BROKER_POLICY_STORE converts the github-app secrets this script stores, and this script does not know which ones the store of DEV_BROKER_GCP_* or DEV_BROKER_ONEPASSWORD_* holds" >&2
  exit 2
fi
if [ -n "${DEV_BROKER_BROKER_BIN:-}" ] && { [ ! -f "$DEV_BROKER_BROKER_BIN" ] || [ ! -x "$DEV_BROKER_BROKER_BIN" ]; }; then
  echo "dev-broker: DEV_BROKER_BROKER_BIN ($DEV_BROKER_BROKER_BIN) is no executable file" >&2
  exit 2
fi

WORK_DIR="$(mktemp -d "${TMPDIR:-/tmp}/agent-secrets-dev.XXXXXX")"
BIN_DIR="$WORK_DIR/bin"
BROKER_BIN="$BIN_DIR/broker"
MEMORY_SECRETS_FILE="$WORK_DIR/memory-secrets.json"
SECRETS_STORE="memory"
SECRETS_PREFIX="example/agent-secrets/"
SECRETS_KMS_KEY_NAME=""
ONEPASSWORD_VAULT=""
ONEPASSWORD_TOKEN_FILE=""
ONEPASSWORD_DAILY_REQUESTS=""
STORE_LINE="the memory secrets file below (BROKER_SECRETS_STORE=memory)"
if [ -n "${DEV_BROKER_GCP_PREFIX:-}" ]; then
  SECRETS_STORE="gcp-secret-manager"
  SECRETS_PREFIX="$DEV_BROKER_GCP_PREFIX"
  SECRETS_KMS_KEY_NAME="$DEV_BROKER_GCP_KMS_KEY_NAME"
  MEMORY_SECRETS_FILE=""
  STORE_LINE="gcp-secret-manager under $SECRETS_PREFIX, key $SECRETS_KMS_KEY_NAME, read under Application Default Credentials; this stack's sessions are served that prefix's real secrets, so point it at a scratch project (the demo secrets below are not served)"
fi
if [ -n "${DEV_BROKER_ONEPASSWORD_VAULT:-}" ]; then
  SECRETS_STORE="onepassword"
  SECRETS_PREFIX="agent-secrets-"
  ONEPASSWORD_VAULT="$DEV_BROKER_ONEPASSWORD_VAULT"
  ONEPASSWORD_TOKEN_FILE="$DEV_BROKER_ONEPASSWORD_TOKEN_FILE"
  ONEPASSWORD_DAILY_REQUESTS="${DEV_BROKER_ONEPASSWORD_DAILY_REQUESTS:-900}"
  MEMORY_SECRETS_FILE=""
  STORE_LINE="onepassword vault $ONEPASSWORD_VAULT under $SECRETS_PREFIX, $ONEPASSWORD_DAILY_REQUESTS requests a day; the broker serves none of the demo secrets below"
fi
BROKER_LOG="$WORK_DIR/broker.log"
OPERATOR_FILE="$WORK_DIR/operator"
PROFILES_FILE="$WORK_DIR/profiles.json"
# A driver that writes its own table exports BROKER_POLICY_GATE_OWNERS, and the broker below is
# started with the file it names: a table this script wrote instead would convert the credentials
# under owners that driver's scenarios do not hold.
OWNERS_FILE="${BROKER_POLICY_GATE_OWNERS:-$WORK_DIR/cipher-owner-table.json}"
PROXY_FRONT_JSON="$WORK_DIR/proxy-front.json"
PROXY_FRONT_LOG="$WORK_DIR/proxy-front.log"
API_FRONT_JSON="$WORK_DIR/api-front.json"
API_FRONT_LOG="$WORK_DIR/api-front.log"
API_BACKENDS="$WORK_DIR/api-backends"
PROXY_BACKENDS="$WORK_DIR/proxy-backends"
STANDS_BIN="$BIN_DIR/dev-airlock-stands"
STANDS_DIR="$WORK_DIR/stands"
STANDS_JSON="$WORK_DIR/stands.json"
STANDS_LOG="$WORK_DIR/stands.log"
GITHUB_OWNER="acme-org"
GITHUB_INSTALLATION=7
# The App is installed on $GITHUB_CASE_OWNER once. GitHub logins ignore case, so it cannot hold
# two installations whose logins differ only in case, and the conversion's gate refuses to convert
# a population it cannot read. That rule is covered in Go, by
# TestAValueTokenProfileOfAnAccountWithTwoInstallationsIsRefusedBeforeAnyToken
# (internal/cipher/secrets/githubapp_profile_test.go), which builds a stand holding both.
GITHUB_CASE_OWNER="ada"
GITHUB_CASE_INSTALLATION=8
GITHUB_PROXIED_HOST="api.github.test"
GITHUB_KIND="github"
GITHUB_SECRET="DEMO_GITHUB_APP"
GITHUB_CASE_SECRET="DEMO_GITHUB_APP_CASE_PAIR"
GITHUB_HUMAN_SECRET="DEMO_GITHUB_APP_HUMAN"
GITHUB_PROXIED_SECRET="DEMO_GITHUB_APP_PROXIED"
GITHUB_READ_PROFILE="DEMO_GITHUB_READ"
GITHUB_ADMIN_READ_PROFILE="DEMO_GITHUB_ADMIN_READ"
# Two installations-valued profiles behind the proxy, which the proxy binds to the named owner's
# installation for each request and so decides each request of (proxy/bound.go): a bare-token
# profile's release is bound before any request and is decided at its grant alone.
GITHUB_INSTALLATIONS_PROFILE="DEMO_GITHUB_INSTALLATIONS_READ"
GITHUB_HELD_PROFILE="DEMO_GITHUB_INSTALLATIONS_HELD"
ISSUER_BIN="$BIN_DIR/dev-oidc-issuer"
ISSUER_LOG="$WORK_DIR/issuer.log"
BROKER_AUDIENCE="legion-broker-pod"
EXCHANGE_AUDIENCE="legion-broker-exchange"
API_ACCOUNT="system:serviceaccount:example-ns:example-dispatch"
LISTENER_ACCOUNT="system:serviceaccount:example-ns:example-listener"
EXCHANGE_ACCOUNT="system:serviceaccount:example-ns:example-worker"
REGISTRAR_ACCOUNT="system:serviceaccount:example-ns:example-daemon"
SERVICE="legion-daemon"
EXCHANGE_PROJECT="EXAMPLE"
EXCHANGE_SESSION="example-worker-session"
READ_ACCOUNT="system:serviceaccount:example-ns:example-reader"
READ_SERVICE="example-reader"
READ_SESSION="example-reader-session"
JUDGE_EXCHANGE_ACCOUNT="system:serviceaccount:example-ns:dispatch-judge"
JOB_ACCOUNT="system:serviceaccount:example-ns:example-job"
JOB_SESSION="example-job-session"
JOB_REPOSITORY="example-org/example-repo"
JOB_WORKFLOW=".github/workflows/example-job.yaml"
JOB_REF="refs/heads/main"
JOB_WORKFLOW_RUN="$JOB_REPOSITORY/$JOB_WORKFLOW@$JOB_REF"
WORKFLOW_SESSION="example-workflow-session"
WORKFLOW_AUDIENCE="legion-broker-github"
ACCOUNT_TOKEN_FILE="$WORK_DIR/account-token"
LISTENER_TOKEN_FILE="$WORK_DIR/listener-token"
EXCHANGE_TOKEN_FILE="$WORK_DIR/exchange-token"
READ_TOKEN_FILE="$WORK_DIR/read-token"
JUDGE_EXCHANGE_TOKEN_FILE="$WORK_DIR/judge-exchange-token"
JOB_TOKEN_FILE="$WORK_DIR/job-token"
ACTIONS_REQUEST_TOKEN_FILE="$WORK_DIR/actions-request-token"
REGISTRAR_TOKEN_FILE="$WORK_DIR/registrar-token"
POD_TOKEN_FILE="$WORK_DIR/pod-token"
SIGNIN_CLIENT_ID="dev-broker"
SIGNIN_SECRET_FILE="$WORK_DIR/signin-client-secret"
SIGNIN_DOMAIN="${APPROVER_LOGIN#*@}"
DB_NAME="dev_broker_$(printf '%s' "${WORK_DIR##*.}" | tr '[:upper:]' '[:lower:]')"
if [ -n "${DEV_BROKER_POSTGRES_URL:-}" ]; then
  POSTGRES_URL="${POSTGRES_SERVER}/${DB_NAME}${POSTGRES_QUERY}"
  POSTGRES_WHERE="the server DEV_BROKER_POSTGRES_URL names"
  admin_psql() { pg_url_run "$DEV_BROKER_POSTGRES_URL" psql -v ON_ERROR_STOP=1 -q "$@"; }
else
  POSTGRES_URL="postgres://postgres:dispatch@127.0.0.1:55432/${DB_NAME}?sslmode=disable"
  POSTGRES_WHERE="the shared $POSTGRES_CONTAINER container, left running ('docker stop $POSTGRES_CONTAINER' tears it down)"
  admin_psql() { docker exec "$POSTGRES_CONTAINER" psql -U postgres -v ON_ERROR_STOP=1 -q "$@"; }
fi

BROKER_PID=""
ISSUER_PID=""
STANDS_PID=""
PROXY_FRONT_PID=""
API_FRONT_PID=""
CREATED_DB=false
cleanup() {
  local pid
  await_stop_line
  for pid in "$BROKER_PID" "$API_FRONT_PID" "$PROXY_FRONT_PID" "$ISSUER_PID" "$STANDS_PID"; do
    if [ -n "$pid" ] && kill -0 "$pid" 2>/dev/null; then
      kill "$pid" 2>/dev/null || true
      wait "$pid" 2>/dev/null || true
    fi
  done
  finish_log_mirrors
  if [ "$CREATED_DB" = true ]; then
    if admin_psql -c "drop database if exists ${DB_NAME};" 2>/dev/null; then
      echo "dev-broker: dropped this instance's database $DB_NAME in $POSTGRES_WHERE" >&2
    else
      echo "dev-broker: could not drop this instance's database $DB_NAME in $POSTGRES_WHERE; drop it by hand" >&2
    fi
  fi
  echo "dev-broker: workdir kept at $WORK_DIR (rm -rf it once its helper has stopped)" >&2
}
trap cleanup EXIT

echo "dev-broker: workdir $WORK_DIR" >&2

if [ -z "${DEV_BROKER_POSTGRES_URL:-}" ]; then
  echo "dev-broker: Postgres via dev-postgres.sh..." >&2
  "$SCRIPT_DIR/dev-postgres.sh" >&2
  pg_ready=(docker exec "$POSTGRES_CONTAINER" pg_isready -h 127.0.0.1 -U postgres)
  awaiting "$POSTGRES_CONTAINER to accept connections over TCP"
  until "${pg_ready[@]}" >/dev/null 2>&1; do
    if ! running="$(docker container inspect -f '{{.State.Running}}' "$POSTGRES_CONTAINER" 2>"$WORK_DIR/postgres-inspect.err")"; then
      await_fail "docker container inspect $POSTGRES_CONTAINER failed while waiting for it to accept connections: $(cat "$WORK_DIR/postgres-inspect.err")"
    fi
    if [ "$running" != true ]; then
      await_fail "$POSTGRES_CONTAINER stopped before it accepted connections"
    fi
    sleep 1
  done
  awaited
fi

admin_psql -c "create database ${DB_NAME};"
CREATED_DB=true
echo "dev-broker: created isolated database $DB_NAME" >&2

if [ -n "${DEV_BROKER_POSTGRES_URL:-}" ]; then
  connected="$(pg_url_run "$POSTGRES_URL" psql -v ON_ERROR_STOP=1 -Atqc 'select current_database()')"
  if [ "$connected" != "$DB_NAME" ]; then
    echo "dev-broker: refused: the broker's database URL connects to '$connected', not this run's $DB_NAME; drop any dbname= from DEV_BROKER_POSTGRES_URL's query string" >&2
    exit 1
  fi
fi
DISPLAY_URL="$(pg_url_without_password "$POSTGRES_URL")"

echo "dev-broker: building broker, dev-oidc-issuer, dev-airlock-stands, agent-secrets, agent-secrets-helper and agent-secrets-devrelay..." >&2
mkdir -p "$BIN_DIR"
for entry in broker=cipherd dev-oidc-issuer=dev-oidc-issuer dev-airlock-stands=dev-proxy-stands \
  agent-secrets=cipher agent-secrets-helper=cipher-helper agent-secrets-devrelay=cipher-devrelay; do
  if [ "${entry%%=*}" = broker ] && [ -n "${DEV_BROKER_BROKER_BIN:-}" ]; then
    cp "$DEV_BROKER_BROKER_BIN" "$BROKER_BIN"
    continue
  fi
  ( cd "$ENVOY_DIR" && GOTOOLCHAIN=auto go build -o "$BIN_DIR/${entry%%=*}" "./cmd/${entry#*=}" )
done
if [ -n "${DEV_BROKER_BROKER_BIN:-}" ]; then
  echo "dev-broker: built five into $BIN_DIR, and the broker is a copy of DEV_BROKER_BROKER_BIN ($DEV_BROKER_BROKER_BIN)" >&2
else
  echo "dev-broker: built all six into $BIN_DIR" >&2
fi

STANDS_ARGS=(--dir "$STANDS_DIR"
  --installation "$GITHUB_OWNER=$GITHUB_INSTALLATION"
  --installation "$GITHUB_CASE_OWNER=$GITHUB_CASE_INSTALLATION"
  # The conversion's gate samples the repositories of every account a converted profile names,
  # and reports an account with none as a population it could not read, which stops a broker that
  # converts (DEV_BROKER_POLICY_STORE).
  --installation-repositories "$GITHUB_OWNER=proofs,records,a,k1,widgets"
  --installation-repositories "$GITHUB_CASE_OWNER=notes"
  --host "github-tls=$GITHUB_PROXIED_HOST")
if [ -n "${DEV_BROKER_PROXIED_GITHUB_IP:-}" ]; then
  STANDS_ARGS+=(--address "github-tls=$DEV_BROKER_PROXIED_GITHUB_IP:443")
fi
read -r -a held_permissions <<<"${DEV_BROKER_GITHUB_PERMISSIONS:-}"
for held in "${held_permissions[@]+"${held_permissions[@]}"}"; do
  STANDS_ARGS+=(--installation-permissions "$held")
done
echo "dev-broker: starting dev-airlock-stands (its GitHub stand mints the github-app secrets)..." >&2
: >"$STANDS_LOG"
"$STANDS_BIN" "${STANDS_ARGS[@]}" \
  >"$STANDS_JSON" 2>"$STANDS_LOG" &
STANDS_PID=$!
mirror_log "$STANDS_PID" "$STANDS_LOG"
await "dev-airlock-stands" "$STANDS_LOG" 'stands listening records=' "$STANDS_PID"
stand() { jq -r "$1" "$STANDS_JSON"; }
GITHUB_URL="$(stand '.stands.github.url')"
GITHUB_RECORDS_URL="$(stand '.stands.github.records_url')"
GITHUB_TLS_RECORDS_URL="$(stand '.stands["github-tls"].records_url')"
GITHUB_PROXIED_URL="https://$GITHUB_PROXIED_HOST"
GITHUB_ANSWER_URL="$(stand .github_answer_url)"
GITHUB_APP_ID="$(stand .github_app_id)"
GITHUB_APP_KEY_FILE="$(stand .github_app_key_file)"
GITHUB_COMMIT_SHA="$(stand .github_commit_sha)"
CA_CERT_FILE="$(stand .ca_cert_file)"
CA_KEY_FILE="$(stand .ca_key_file)"

if [ -n "$MEMORY_SECRETS_FILE" ]; then
  jq -n \
    --arg prefix "$SECRETS_PREFIX" \
    --arg approver "$APPROVER_LOGIN" --arg service "$SERVICE" \
    --arg appid "$GITHUB_APP_ID" --rawfile appkey "$GITHUB_APP_KEY_FILE" \
    --arg owner "$GITHUB_OWNER" --arg casepair "$GITHUB_CASE_OWNER" --arg kind "$GITHUB_KIND" \
    '{secrets: [
       {name: ($prefix + "demo-read-token"),
        tags: {owner: $approver, tier: "agent"}, value: "demo-read-token-value"},
       {name: ($prefix + "demo-api-key"),
        tags: {owner: $approver, tier: "human"}, value: "demo-api-key-value"},
       {name: ($prefix + "demo-service-token"),
        tags: {owner: $service, tier: "agent"}, value: "demo-service-token-value"},
       {name: ($prefix + "demo-github-app"),
        tags: {owner: $service, tier: "agent", type: "github-app", "github-owners": $owner},
        value: ({app_id: $appid, private_key: $appkey} | tojson)},
       {name: ($prefix + "demo-github-app-proxied"),
        tags: {owner: $service, tier: "agent", type: "github-app", "github-owners": $owner, proxy: $kind},
        value: ({app_id: $appid, private_key: $appkey} | tojson)},
       {name: ($prefix + "github_demo"),
        tags: {owner: $service, tier: "agent", type: "github-app", "github-owners": $owner, proxy: $kind},
        value: ({app_id: $appid, private_key: $appkey} | tojson)},
       {name: ($prefix + "demo-github-app-case-pair"),
        tags: {owner: $service, tier: "agent", type: "github-app", "github-owners": $casepair},
        value: ({app_id: $appid, private_key: $appkey} | tojson)},
       {name: ($prefix + "demo-github-app-human"),
        tags: {owner: $approver, tier: "human", type: "github-app", "github-owners": $owner},
        value: ({app_id: $appid, private_key: $appkey} | tojson)}
     ]}' >"$MEMORY_SECRETS_FILE"
  chmod 600 "$MEMORY_SECRETS_FILE"
fi
echo "$APPROVER_LOGIN" >"$OPERATOR_FILE"

# The broker converts only when its profiles file names every App of its store and no other, so the
# names are read back from the secrets file it lists, each as the broker spells it
# (policy.SlugToName).
CONVERTED_APPS=null
POLICY_STORE_LINE="not converted  (the profiles file holds no policy_store; DEV_BROKER_POLICY_STORE=1 starts a stack that converts its github-app credentials)"
if [ -n "${DEV_BROKER_POLICY_STORE:-}" ]; then
  CONVERTED_APPS="$(jq -c --arg prefix "$SECRETS_PREFIX" \
    '[.secrets[] | select(.tags.type == "github-app" or .tags.type == "github-app-kms")
      | .name | ltrimstr($prefix)
      | if contains("_") then gsub("_"; ".") else (ascii_upcase | gsub("-"; "_")) end]' \
    "$MEMORY_SECRETS_FILE")"
  POLICY_STORE_LINE="converted at this start  (the profiles file's policy_store names $(jq -r 'join(", ")' <<<"$CONVERTED_APPS"))"
fi

if [ -z "$MEMORY_SECRETS_FILE" ]; then
  printf '{"profiles": []}\n' >"$PROFILES_FILE"
else
  jq -n --arg without "${DEV_BROKER_PROFILES_WITHOUT_NAMESPACES:-}" --argjson apps "$CONVERTED_APPS" \
    --arg app "$GITHUB_SECRET" --arg casepair "$GITHUB_CASE_SECRET" --arg human "$GITHUB_HUMAN_SECRET" \
    --arg proxied "$GITHUB_PROXIED_SECRET" --arg kind "$GITHUB_KIND" \
    --arg read "$GITHUB_READ_PROFILE" --arg adminread "$GITHUB_ADMIN_READ_PROFILE" \
    --arg installations "$GITHUB_INSTALLATIONS_PROFILE" --arg held "$GITHUB_HELD_PROFILE" \
    --arg owner "$GITHUB_OWNER" --arg caseowner "$GITHUB_CASE_OWNER" --arg host "$GITHUB_PROXIED_HOST" \
    '{"actions": "read", "attestations": "read", "checks": "read", "contents": "read",
      "issues": "read", "metadata": "read", "pull_requests": "read", "statuses": "read"} as $reads
     | {kinds: [
         {name: $kind, hosts: [$host], ways: ["mint"],
          allow: [{"method": "GET", "pathPrefix": "/"}, {"method": "HEAD", "pathPrefix": "/"}]}
       ],
       namespaces: ["demo"],
       profiles: [
         {name: $app, github: {accounts: [$owner], permissions: {
           "contents": "write", "issues": "read", "metadata": "read", "pull_requests": "write",
           "statuses": "write", "workflows": "write"}}},
         {name: $read, source: $proxied,
          github: {accounts: [$owner], permissions: $reads, value: "token"}},
         {name: $adminread, source: $proxied,
          github: {accounts: [$owner], value: "token", permissions: ($reads + {
            "administration": "read", "members": "read", "organization_administration": "read"})}},
         {name: $installations, source: $proxied,
          github: {accounts: [$owner], permissions: $reads, value: "installations"}},
         {name: $held, source: $proxied,
          github: {accounts: [$owner], permissions: $reads, value: "installations"}},
         {name: $casepair, github: {accounts: [$caseowner], permissions: {"contents": "read", "metadata": "read"}}},
         {name: $human, github: {accounts: [$owner], permissions: {"contents": "read", "metadata": "read"}}},
         {name: "github.demo.app", source: "github.demo",
          github: {accounts: [$owner], permissions: {"metadata": "read"}, value: "app"}}
       ]}
     | if $without != "" then del(.namespaces) | .profiles |= map(select(.name != "github.demo.app")) else . end
     | if $apps == null then . else .policy_store = {github_apps: $apps} end' \
    >"$PROFILES_FILE"
fi
if [ -z "$MEMORY_SECRETS_FILE" ]; then
  OWNERS_FILE=""
elif [ -n "${BROKER_POLICY_GATE_OWNERS:-}" ]; then
  echo "dev-broker: the owner table of BROKER_POLICY_GATE_OWNERS ($OWNERS_FILE) is used as it is" >&2
else
  jq -n --arg approver "$APPROVER_LOGIN" --arg group "group:demo-apps@$SIGNIN_DOMAIN" \
    --arg app "$GITHUB_SECRET" --arg proxied "$GITHUB_PROXIED_SECRET" \
    --arg casepair "$GITHUB_CASE_SECRET" --arg human "$GITHUB_HUMAN_SECRET" \
    '{($app): $group, ($proxied): $group, ($casepair): $group, "github.demo": $group, ($human): $approver}' \
    >"$OWNERS_FILE"
fi

( umask 077 && od -An -N32 -tx1 /dev/urandom | tr -d ' \n' >"$SIGNIN_SECRET_FILE" )

echo "dev-broker: starting dev-oidc-issuer..." >&2
: >"$ISSUER_LOG"
"$ISSUER_BIN" \
  --token "$BROKER_AUDIENCE=$API_ACCOUNT=$ACCOUNT_TOKEN_FILE" \
  --token "$BROKER_AUDIENCE=$LISTENER_ACCOUNT=$LISTENER_TOKEN_FILE" \
  --token "$EXCHANGE_AUDIENCE=$EXCHANGE_ACCOUNT=$EXCHANGE_TOKEN_FILE" \
  --token "$EXCHANGE_AUDIENCE=$READ_ACCOUNT=$READ_TOKEN_FILE" \
  --token "$EXCHANGE_AUDIENCE=$JUDGE_EXCHANGE_ACCOUNT=$JUDGE_EXCHANGE_TOKEN_FILE" \
  --token "$EXCHANGE_AUDIENCE=$JOB_ACCOUNT=$JOB_TOKEN_FILE" \
  --token "$BROKER_AUDIENCE=$EXCHANGE_ACCOUNT=$POD_TOKEN_FILE" \
  --token "$BROKER_AUDIENCE=$REGISTRAR_ACCOUNT=$REGISTRAR_TOKEN_FILE" \
  --code-flow "$SIGNIN_CLIENT_ID=$SIGNIN_SECRET_FILE=http://127.0.0.1/signin/callback" \
  --sign-in-as "$APPROVER_LOGIN" \
  --actions-token "$JOB_REPOSITORY=$JOB_WORKFLOW=$JOB_REF=$ACTIONS_REQUEST_TOKEN_FILE" \
  >"$ISSUER_LOG" 2>&1 &
ISSUER_PID=$!
mirror_log "$ISSUER_PID" "$ISSUER_LOG"
await "dev-oidc-issuer" "$ISSUER_LOG" 'issuer listening url=[^ ]' "$ISSUER_PID"
ISSUER_URL="$(grep -om1 'issuer listening url=[^ ]*' "$ISSUER_LOG" | cut -d= -f2-)"

issuer_value() {
  ISSUER_FILE="$1" ISSUER_MARKER="$2" awk '
    {
      prefix = "dev-oidc-issuer: " ENVIRON["ISSUER_FILE"] " holds "
      if (index($0, prefix) != 1) next
      rest = substr($0, length(prefix) + 1)
      marker = " (" ENVIRON["ISSUER_MARKER"] " "
      at = index(rest, marker)
      if (at && substr(rest, length(rest), 1) == ")") {
        print substr(rest, at + length(marker), length(rest) - at - length(marker))
        exit
      }
    }
  ' "$ISSUER_LOG"
}

POD_UID="$(issuer_value "$POD_TOKEN_FILE" pod)"
if [ -z "$POD_UID" ]; then
  echo "dev-broker: dev-oidc-issuer logged no pod uid for $POD_TOKEN_FILE" >&2
  exit 1
fi
ACTIONS_REQUEST_URL="$(issuer_value "$ACTIONS_REQUEST_TOKEN_FILE" 'request URL')"
if [ -z "$ACTIONS_REQUEST_URL" ]; then
  echo "dev-broker: dev-oidc-issuer logged no request URL for $ACTIONS_REQUEST_TOKEN_FILE" >&2
  exit 1
fi

echo "dev-broker: starting the proxy's front..." >&2
: >"$PROXY_FRONT_LOG"
: >"$PROXY_BACKENDS"
"$STANDS_BIN" front --listen 127.0.0.1:0 --backends-file "$PROXY_BACKENDS" \
  >"$PROXY_FRONT_JSON" 2>"$PROXY_FRONT_LOG" &
PROXY_FRONT_PID=$!
mirror_log "$PROXY_FRONT_PID" "$PROXY_FRONT_LOG"
await "the proxy's front" "$PROXY_FRONT_LOG" 'front listening addr=' "$PROXY_FRONT_PID"
PROXY_URL="$(jq -r .url "$PROXY_FRONT_JSON")"
API_FRONT_URL=""
if [ "$SECRETS_STORE" != "memory" ]; then
  : >"$API_FRONT_LOG"
  : >"$API_BACKENDS"
  "$STANDS_BIN" front --listen 127.0.0.1:0 --backends-file "$API_BACKENDS" \
    >"$API_FRONT_JSON" 2>"$API_FRONT_LOG" &
  API_FRONT_PID=$!
  mirror_log "$API_FRONT_PID" "$API_FRONT_LOG"
  await "the broker's front" "$API_FRONT_LOG" 'front listening addr=' "$API_FRONT_PID"
  API_FRONT_URL="$(jq -r .url "$API_FRONT_JSON")"
  PUBLIC_URL="$API_FRONT_URL"
fi
GITHUB_RESOLVE=""
GITHUB_DIAL_ALLOW=""
if [ -n "${DEV_BROKER_PROXIED_GITHUB_IP:-}" ]; then
  GITHUB_PROXIED_ADDRESS="$(stand '.stands["github-tls"].address')"
  GITHUB_RESOLVE="$GITHUB_PROXIED_HOST=${GITHUB_PROXIED_ADDRESS%:*}"
  GITHUB_DIAL_ALLOW="$GITHUB_PROXIED_HOST:443"
fi
TEST_GITHUB_URL="$GITHUB_URL"
TEST_GITHUB_HOST="$GITHUB_PROXIED_HOST"
TEST_CA_FILE="$CA_CERT_FILE"
if [ "$SECRETS_STORE" != "memory" ]; then
  TEST_GITHUB_URL=""
  TEST_GITHUB_HOST=""
  TEST_CA_FILE=""
  GITHUB_RESOLVE=""
  GITHUB_DIAL_ALLOW=""
fi

echo "dev-broker: starting broker..." >&2
: >"$BROKER_LOG"
BROKER_DATABASE_URL="$POSTGRES_URL" \
BROKER_PUBLIC_URL="$PUBLIC_URL" \
BROKER_MACHINE_LOGIN_URL="http://127.0.0.1/credentials/machine" \
BROKER_SECRETS_STORE="$SECRETS_STORE" \
BROKER_SECRETS_PREFIX="$SECRETS_PREFIX" \
BROKER_SECRETS_KMS_KEY_NAME="$SECRETS_KMS_KEY_NAME" \
BROKER_MEMORY_SECRETS_FILE="$MEMORY_SECRETS_FILE" \
BROKER_ONEPASSWORD_VAULT="$ONEPASSWORD_VAULT" \
BROKER_ONEPASSWORD_TOKEN_FILE="$ONEPASSWORD_TOKEN_FILE" \
BROKER_ONEPASSWORD_DAILY_REQUESTS="$ONEPASSWORD_DAILY_REQUESTS" \
BROKER_DRAIN_SECONDS=0 \
BROKER_LISTEN_ADDR="$LISTEN_ADDR" \
BROKER_METRICS_LISTEN_ADDR="127.0.0.1:0" \
BROKER_K8S_OIDC_ISSUER="$ISSUER_URL" \
BROKER_K8S_OIDC_AUDIENCE="$BROKER_AUDIENCE" \
BROKER_API_ACCOUNTS="dispatch=$API_ACCOUNT listener=$LISTENER_ACCOUNT" \
BROKER_SIGNIN_ISSUER="$ISSUER_URL" \
BROKER_SIGNIN_CLIENT_ID="$SIGNIN_CLIENT_ID" \
BROKER_SIGNIN_CLIENT_SECRET_FILE="$SIGNIN_SECRET_FILE" \
BROKER_SIGNIN_DOMAIN="$SIGNIN_DOMAIN" \
BROKER_EXCHANGE_K8S_AUDIENCE="$EXCHANGE_AUDIENCE" \
BROKER_EXCHANGE_ACCOUNTS="$EXCHANGE_ACCOUNT=$EXCHANGE_PROJECT=$APPROVER_LOGIN" \
BROKER_EXCHANGE_READ_ACCOUNTS="$READ_ACCOUNT=$READ_SERVICE=$READ_SESSION" \
BROKER_EXCHANGE_JOB_ACCOUNTS="$JOB_ACCOUNT=$EXCHANGE_PROJECT=$JOB_SESSION" \
BROKER_EXCHANGE_JOB_WORKFLOWS="$JOB_REPOSITORY=$JOB_WORKFLOW=$JOB_REF=public=$WORKFLOW_SESSION" \
BROKER_EXCHANGE_GITHUB_ISSUER="$ISSUER_URL" \
BROKER_EXCHANGE_GITHUB_AUDIENCE="$WORKFLOW_AUDIENCE" \
BROKER_SERVICE_LOGINS="$SERVICE=$REGISTRAR_ACCOUNT" \
BROKER_POD_REGISTRARS="$REGISTRAR_ACCOUNT=$EXCHANGE_ACCOUNT" \
BROKER_SERVICES="$SERVICE=$EXCHANGE_ACCOUNT" \
BROKER_AIRLOCK_TEST_GITHUB_API_BASE="$TEST_GITHUB_URL" \
BROKER_AIRLOCK_TEST_GITHUB_API_HOST="$TEST_GITHUB_HOST" \
BROKER_PROFILES_FILE="$PROFILES_FILE" \
BROKER_POLICY_GATE_PERSONS="records" \
BROKER_POLICY_GATE_OWNERS="$OWNERS_FILE" \
BROKER_AIRLOCK_LISTEN_ADDR="127.0.0.1:0" \
BROKER_AIRLOCK_PROXY_URL="$PROXY_URL" \
BROKER_AIRLOCK_CA_CERT_FILE="$CA_CERT_FILE" \
BROKER_AIRLOCK_CA_KEY_FILE="$CA_KEY_FILE" \
BROKER_PROXY_CA_POOL='' \
BROKER_PROXY_TEST_CA_URL='' \
BROKER_PROXY_TEST_RENEWAL_MARGIN='' \
BROKER_AIRLOCK_TEST_UPSTREAM_CA_FILE="$TEST_CA_FILE" \
BROKER_AIRLOCK_TEST_RESOLVE="$GITHUB_RESOLVE" \
BROKER_AIRLOCK_TEST_DIAL_ALLOW="$GITHUB_DIAL_ALLOW" \
KUBERNETES_SERVICE_HOST='' \
"$BROKER_BIN" >"$BROKER_LOG" 2>&1 &
BROKER_PID=$!
mirror_log "$BROKER_PID" "$BROKER_LOG"

await_logged_addr() {
  await_until "$1" broker "$BROKER_PID" "$BROKER_LOG" -- log_record "$BROKER_LOG" message "$2"
  LOGGED_ADDR="$(logged_addr "$2" "$BROKER_LOG")"
  if [ -z "$LOGGED_ADDR" ]; then
    echo "dev-broker: $1 logged no address (see $BROKER_LOG)" >&2
    exit 1
  fi
}
await_logged_addr "broker" 'broker listening'
BOUND_ADDR="$LOGGED_ADDR"
PUBLIC_URL="http://${BOUND_ADDR}"
LISTEN_ADDR="$BOUND_ADDR"
if [ -n "$API_FRONT_URL" ]; then
  printf '%s\n' "$BOUND_ADDR" >"$API_BACKENDS"
  PUBLIC_URL="$API_FRONT_URL"
fi
await_logged_addr "broker's metrics port" 'broker metrics listening'
METRICS_URL="http://${LOGGED_ADDR}/metrics"
# The broker binds its proxy port when the profiles file's rules hold a kind or a dpop block
# (cmd/cipherd airlockListen over config.AirlockSubjects of Profiles.FileRules): a declared kind,
# a dpop block, or, in a file that declares no kinds, any other proxy block, which the broker serves
# behind a kind of its own (policy.ParseProfiles, the block's policyrev.PrivateKindName). A file
# that declares kinds refuses every block but a dpop one, so any proxy block of a file that loads
# binds the port.
PROXY_BANNER="none  (the profiles file declares no kind and holds no proxy block, so the broker binds no proxy port)"
if jq -e '(.kinds // []) != [] or any(.profiles[]?; .proxy | type == "object")' "$PROFILES_FILE" >/dev/null; then
  PROXY_ADDR="$(logged_addr 'airlock proxy listening' "$BROKER_LOG")"
  if [ -z "$PROXY_ADDR" ]; then
    echo "dev-broker: the broker logged its metrics address and no proxy address before it (see $BROKER_LOG)" >&2
    exit 1
  fi
  printf '%s\n' "$PROXY_ADDR" >"$PROXY_BACKENDS"
  PROXY_BANNER="$PROXY_URL  (BROKER_AIRLOCK_PROXY_URL, a front over the broker's own proxy port $PROXY_ADDR)"
fi

HEALTHZ_WATCHED=(broker "$BROKER_PID" "$BROKER_LOG")
if [ -n "$API_FRONT_PID" ]; then
  HEALTHZ_WATCHED+=("the broker's front" "$API_FRONT_PID" "$API_FRONT_LOG")
fi
await_until "the broker to answer /healthz at $PUBLIC_URL" "${HEALTHZ_WATCHED[@]}" -- answers_healthz "$PUBLIC_URL"

registration=$(printf '{"pod_token": "%s", "session": "%s"}' "$(cat "$POD_TOKEN_FILE")" "$EXCHANGE_SESSION")
if ! curl -sf -X POST "${PUBLIC_URL}/v1/oauth/exchange/pod-sessions" \
  -H @<(printf 'Authorization: Bearer %s' "$(cat "$REGISTRAR_TOKEN_FILE")") \
  -H 'Content-Type: application/json' \
  --data @- <<<"$registration" >/dev/null; then
  echo "dev-broker: registering the exchange pod for $EXCHANGE_SESSION failed" >&2
  exit 1
fi
echo "dev-broker: registered the exchange pod to write under $EXCHANGE_SESSION" >&2

PROXIED_GITHUB_WHERE="nowhere, since DEV_BROKER_PROXIED_GITHUB_IP is unset"
if [ -n "${DEV_BROKER_PROXIED_GITHUB_IP:-}" ]; then
  PROXIED_GITHUB_WHERE="at $GITHUB_PROXIED_ADDRESS"
fi
GITHUB_HOLDS="the stand's own map for each installation"
if [ -n "${DEV_BROKER_GITHUB_PERMISSIONS:-}" ]; then
  GITHUB_HOLDS="$DEV_BROKER_GITHUB_PERMISSIONS"
fi

copy_lines <<EOF

dev-broker: ready.

  export AGENT_SECRETS_URL=$PUBLIC_URL
  export AGENT_SECRETS_ACCOUNT_TOKEN_FILE=$(printf %q "$ACCOUNT_TOKEN_FILE")
  export AGENT_SECRETS_APPROVER=$APPROVER_LOGIN
  export AGENT_SECRETS_HELPER_SOCK=$(printf %q "$WORK_DIR/helper.sock")
  export AGENT_SECRETS_OPERATOR_FILE=$(printf %q "$OPERATOR_FILE")
  export AGENT_SECRETS_MACHINE_FILE=$(printf %q "$WORK_DIR/machine.json")
  export AGENT_SECRETS_STATE_FILE=$(printf %q "$WORK_DIR/sessions.json")
  export AGENT_SECRETS_SIGNIN_DIR=$(printf %q "$WORK_DIR/signins")
  export AGENT_SECRETS_MACHINE_IDENTITY=
  export DEV_BROKER_DIR=$(printf %q "$WORK_DIR")
  export DEV_BROKER_METRICS_URL=$METRICS_URL
  export DEV_BROKER_POD_UID=$POD_UID
  export DEV_BROKER_SERVICE=$SERVICE
  export DEV_BROKER_GITHUB_URL=$GITHUB_URL
  export DEV_BROKER_GITHUB_RECORDS_URL=$GITHUB_RECORDS_URL
  export DEV_BROKER_GITHUB_ANSWER_URL=$GITHUB_ANSWER_URL
  export DEV_BROKER_GITHUB_SECRET=$GITHUB_SECRET
  export DEV_BROKER_GITHUB_OWNER=$GITHUB_OWNER
  export DEV_BROKER_GITHUB_INSTALLATION=$GITHUB_INSTALLATION
  export DEV_BROKER_GITHUB_CASE_SECRET=$GITHUB_CASE_SECRET
  export DEV_BROKER_GITHUB_CASE_OWNER=$GITHUB_CASE_OWNER
  export DEV_BROKER_GITHUB_CASE_INSTALLATIONS=$GITHUB_CASE_INSTALLATION
  export DEV_BROKER_GITHUB_HUMAN_SECRET=$GITHUB_HUMAN_SECRET
  export DEV_BROKER_GITHUB_READ_PROFILE=$GITHUB_READ_PROFILE
  export DEV_BROKER_GITHUB_ADMIN_READ_PROFILE=$GITHUB_ADMIN_READ_PROFILE
  export DEV_BROKER_GITHUB_INSTALLATIONS_PROFILE=$GITHUB_INSTALLATIONS_PROFILE
  export DEV_BROKER_GITHUB_HELD_PROFILE=$GITHUB_HELD_PROFILE
  export DEV_BROKER_GITHUB_PROXIED_URL=$GITHUB_PROXIED_URL
  export DEV_BROKER_GITHUB_TLS_RECORDS_URL=$GITHUB_TLS_RECORDS_URL
  export DEV_BROKER_GITHUB_COMMIT=$GITHUB_COMMIT_SHA
  export DEV_BROKER_PROFILES_FILE=$(printf %q "$PROFILES_FILE")
  export DEV_BROKER_PROXY_URL=$PROXY_URL
  export PATH=$(printf %q "$BIN_DIR"):\$PATH

  binaries:            $BIN_DIR  (broker, dev-oidc-issuer, dev-airlock-stands, agent-secrets, agent-secrets-helper, agent-secrets-devrelay)
  secret store:        $STORE_LINE
  memory secrets file: ${MEMORY_SECRETS_FILE:-none  (the store is $SECRETS_STORE)}  (each secret's tags and value, for confirming a released grant)
  approver login:      $APPROVER_LOGIN (whom the issuer signs in to approve a secret, and whom devrelay names deciding a machine login)
  database:            $DISPLAY_URL  (this instance's own; created and dropped by this script)
  metrics:             $METRICS_URL  (GET: the broker's Prometheus metrics, on a port of its own, BROKER_METRICS_LISTEN_ADDR)
  token issuer:        $ISSUER_URL  (dev-oidc-issuer, logging to $ISSUER_LOG)
  sign-in:             $ISSUER_URL  (the broker's client $SIGNIN_CLIENT_ID, hd $SIGNIN_DOMAIN; secret in $SIGNIN_SECRET_FILE)
  caller token:        $ACCOUNT_TOKEN_FILE  ($API_ACCOUNT, the caller "dispatch")
  listener token:      $LISTENER_TOKEN_FILE  ($LISTENER_ACCOUNT, the caller "listener")
  exchange token:      $EXCHANGE_TOKEN_FILE  ($EXCHANGE_ACCOUNT's pod, audience $EXCHANGE_AUDIENCE)
  pod token:           $POD_TOKEN_FILE  (the same pod, audience $BROKER_AUDIENCE: what its registration named it by)
  read token:          $READ_TOKEN_FILE  ($READ_ACCOUNT's pod, audience $EXCHANGE_AUDIENCE: exchanges under $READ_SESSION for a token of the scope read alone, which Dispatch serves on its read and caller-introspection routes)
                       (other routes answer it 403 READ_ONLY_TOKEN)
  job token:           $JOB_TOKEN_FILE  ($JOB_ACCOUNT's pod, audience $EXCHANGE_AUDIENCE: a job entry, BROKER_EXCHANGE_JOB_ACCOUNTS, that exchanges under $JOB_SESSION for a token naming that account as its service, no person, and the project $EXCHANGE_PROJECT)
  actions request URL: $ACTIONS_REQUEST_URL  (ACTIONS_ID_TOKEN_REQUEST_URL of $JOB_WORKFLOW_RUN's run, served by dev-oidc-issuer in GitHub's place)
  actions request token: $ACTIONS_REQUEST_TOKEN_FILE  (ACTIONS_ID_TOKEN_REQUEST_TOKEN of that run)
  github audience:     $WORKFLOW_AUDIENCE  (BROKER_EXCHANGE_GITHUB_AUDIENCE, the AGENT_SECRETS_MACHINE_AUDIENCE that run asks for; BROKER_EXCHANGE_JOB_WORKFLOWS lists it, and its token exchanges under $WORKFLOW_SESSION for one of the project scope public that names $JOB_WORKFLOW_RUN as its service and no person)
  registrar token:     $REGISTRAR_TOKEN_FILE  ($REGISTRAR_ACCOUNT, the service login "$SERVICE", listed to register $EXCHANGE_ACCOUNT's pods: BROKER_POD_REGISTRARS=$REGISTRAR_ACCOUNT=$EXCHANGE_ACCOUNT)
  registered service:  $SERVICE  (BROKER_SERVICE_LOGINS=$REGISTRAR_ACCOUNT, BROKER_SERVICES=$EXCHANGE_ACCOUNT)
  github stand:        $GITHUB_URL  (BROKER_AIRLOCK_TEST_GITHUB_API_BASE; plain http, since the broker's minter trusts this host's own roots and nothing else)
  github records:      $GITHUB_RECORDS_URL  (GET: every call that stand was sent, as JSON)
  proxied github:      $GITHUB_PROXIED_URL  (the github-tls stand, the same GitHub over TLS, which a command reaches through the proxy: $PROXIED_GITHUB_WHERE; its calls at $GITHUB_TLS_RECORDS_URL)
  github answers:      $GITHUB_ANSWER_URL  (POST {"mode": "ordinary"|"refuse"|"refuse-repository"|"refuse-permissions"|"widen"|"fail-once", "repository": "<name>"}: what each token request is answered from then on; the repository is refuse-repository's own, and fail-once answers the next one 503, which the broker retries, and the rest as ordinary)
  github holds:        $GITHUB_HOLDS  (what the App's installations hold, DEV_BROKER_GITHUB_PERMISSIONS; every commit status is for $GITHUB_COMMIT_SHA)
  profiles file:       $PROFILES_FILE  (BROKER_PROFILES_FILE: the kind $GITHUB_KIND, the namespace demo, the profile each uppercase github-app secret is served as, the four proxied ones and github.demo.app)
  policy store:        $POLICY_STORE_LINE
  owner table:         ${OWNERS_FILE:-none  (the store is $SECRETS_STORE, in which this script writes no github-app secret)}  (BROKER_POLICY_GATE_OWNERS: the person or group that administers each github-app credential once the policy store decides it; the four the service owns are a group's, and $GITHUB_HUMAN_SECRET keeps the owner its tag names. BROKER_POLICY_GATE_PERSONS=records takes this stack's people from its own settings, records and policies, since it reads no directory)
  proxy:               $PROXY_BANNER
  stand-in files:      $STANDS_DIR  (this run's GitHub App key and the stands' certificate authority; the whole report in $STANDS_JSON, its log in $STANDS_LOG)

  One agent-tier secret (DEMO_READ_TOKEN, granted without asking) and two human-tier secrets
  (DEMO_API_KEY, and the github-app secret $GITHUB_HUMAN_SECRET, whose github-owners tag names
  $GITHUB_OWNER), all three owned by $APPROVER_LOGIN, whose sessions ask for them and who
  approves each release of the two human-tier ones, and four agent-tier secrets owned by the
  registered service $SERVICE, which a pod session enrolled under that service gets without
  asking and a person's session never sees: DEMO_SERVICE_TOKEN, a stored value, and the three
  github-app secrets $GITHUB_SECRET, whose github-owners tag names $GITHUB_OWNER, its copy
  $GITHUB_PROXIED_SECRET, which also carries the tag proxy=$GITHUB_KIND, and
  $GITHUB_CASE_SECRET, whose
  tag names $GITHUB_CASE_OWNER, whose one installation of the App holds metadata alone, so the
  cut of that profile's permissions leaves nothing and its release is refused
  PROFILE_MINT_REFUSED. A github-app request reaches a person only through $GITHUB_HUMAN_SECRET: a
  secret the service owns is granted to that service's own sessions and denied to every other,
  and put to nobody. A grant lasts for the --ttl its request names, else 15 minutes for
  the human-tier ones and 12 hours for the agent-tier ones.

  Each github-app secret but $GITHUB_PROXIED_SECRET is served as the profile of its own name in
  the profiles file, whose release is the JSON of its installations, and $GITHUB_PROXIED_SECRET is
  the source of four more, each behind the proxy under the kind $GITHUB_KIND, for GET and HEAD at
  $GITHUB_PROXIED_URL alone: $GITHUB_READ_PROFILE and $GITHUB_ADMIN_READ_PROFILE, each $GITHUB_OWNER's
  bare token, bound at release and decided at the grant alone, and $GITHUB_INSTALLATIONS_PROFILE and
  $GITHUB_HELD_PROFILE, each the installations of $GITHUB_OWNER, which the proxy binds and decides for
  each request. The broker asks GitHub for each profile's permissions cut
  to what the installation holds, names what the cut left out in the release (github_left_out)
  and in its log, and refuses a release whose cut leaves nothing but metadata of a profile that
  asks for more (PROFILE_MINT_REFUSED).
  Drive it with agent-secrets and agent-secrets-helper in another shell;
  press Ctrl-C here to stop the broker, its issuer, its proxy's front and the stand-ins.

  This script enrols no pod session of its own. To take DEMO_SERVICE_TOKEN or a github-app
  secret, enrol one as the deployment's daemon does — the registrar token above, and the pod
  token of the account BROKER_SERVICES binds — from packages/envoy:

    KEYS=\$(mktemp -d)
    dev-airlock-stands enroll-pod --url $PUBLIC_URL --service $SERVICE \\
      --token-file $(printf %q "$REGISTRAR_TOKEN_FILE") --pod-token-file $(printf %q "$POD_TOKEN_FILE") --pod-uid $POD_UID \\
      --thumbprint "\$(agent-secrets keygen --out "\$KEYS")" | jq -r .enrollment_id >"\$KEYS/enrollment"
    AGENT_SECRETS_KEY_DIR=\$KEYS agent-secrets DEMO_SERVICE_TOKEN -- printenv DEMO_SERVICE_TOKEN
    AGENT_SECRETS_KEY_DIR=\$KEYS agent-secrets $GITHUB_SECRET -- \\
      sh -c 'printf %s "\$$GITHUB_SECRET" | jq ".installations | map_values(.installation_id)"'
    AGENT_SECRETS_KEY_DIR=\$KEYS agent-secrets $GITHUB_READ_PROFILE -- \\
      sh -c 'printf "Authorization: Bearer %s" "\$$GITHUB_READ_PROFILE" | curl -fsS -H @- $GITHUB_PROXIED_URL/repos/$GITHUB_OWNER/proofs'

  The last one holds a placeholder in \$$GITHUB_READ_PROFILE, for which the proxy puts the token in the
  request, and it reaches the GitHub stand only where DEV_BROKER_PROXIED_GITHUB_IP gave that
  stand port 443 of a loopback address.

  To approve a pending request for DEMO_API_KEY, open the approve_url agent-secrets prints for
  it (${PUBLIC_URL}/approve/<record>) in a browser: the broker sends you to sign in at
  dev-oidc-issuer, which signs you in as $APPROVER_LOGIN with no page to
  fill in, and brings you back to the record's page, where you Approve or Deny it.

  The broker lists two callers (BROKER_API_ACCOUNTS) and trusts dev-oidc-issuer's ServiceAccount
  tokens (BROKER_K8S_OIDC_ISSUER); the issuer rewrites each token file before its token lapses.
  The caller "dispatch" reaches every named-caller route; the caller "listener" reaches only the
  two routes that read tokens back, POST /v1/oauth/introspect and POST
  /v1/oauth/introspect/batch, so the listener token on an approval or revocation route is
  403 ACCOUNT_LACKS_POWER naming that caller and that route. agent-secrets-devrelay presents the
  caller token (AGENT_SECRETS_ACCOUNT_TOKEN_FILE) to approve or deny a machine login by its code
  (machine-approve) as Dispatch's server does. The RFC 8693 token exchange (POST
  /v1/oauth/token) takes the exchange token as a pod's subject token, with a DPoP proof of the
  caller's own key, and mints an access token that writes $EXCHANGE_PROJECT for $APPROVER_LOGIN.
  That pod exchanges under $EXCHANGE_SESSION and under no other name: this script registered it
  for that one (POST /v1/oauth/exchange/pod-sessions, the registrar token on the Authorization
  header and the pod token in the body, admitted because BROKER_POD_REGISTRARS pairs the
  registrar's account with the pod's), and any other name is refused invalid_grant naming it.
  Registering the same pod for a second name there is all it takes to add one; a registrar no
  entry of that list pairs with the pod's account is refused 403 POD_REGISTRAR_NOT_LISTED,
  naming both accounts. The read token
  exchanges the same way for a token that only reads: service $READ_SERVICE, session
  $READ_SESSION, no person and no project (BROKER_EXCHANGE_READ_ACCOUNTS). Its entry fixes that
  session, so its pod needs no registration and a registration of it is refused 409
  SESSION_FIXED. To drive it against a Dispatch, start one from packages/dispatch with
  DISPATCH_E2E_AGENT_SECRETS_URL=$PUBLIC_URL and
  DISPATCH_E2E_AGENT_SECRETS_ACCOUNT_TOKEN_FILE=$ACCOUNT_TOKEN_FILE before bun run dispatch:local,
  and run e2e/read-token-live.ts as its header says.

  The job token exchanges the same way, naming no session, under $JOB_SESSION for a token that
  names $JOB_ACCOUNT as its service, no person, and the project $EXCHANGE_PROJECT
  (BROKER_EXCHANGE_JOB_ACCOUNTS). The workflow run's token, which a GitHub Actions job asks
  dev-oidc-issuer for at the actions request URL, with the actions request token as its bearer, as
  it would ask GitHub, exchanges under $WORKFLOW_SESSION for a token of the project scope public
  that names $JOB_WORKFLOW_RUN as its service (BROKER_EXCHANGE_JOB_WORKFLOWS). Both entries fix
  their sessions, so neither pod is registered. Against that same Dispatch, e2e/job-token-live.ts
  drives both through dispatch api, as its header says.
EOF

wait "$BROKER_PID"
