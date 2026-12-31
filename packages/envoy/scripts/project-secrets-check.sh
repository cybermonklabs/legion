#!/usr/bin/env bash
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
# shellcheck source=packages/envoy/scripts/lib/rig-banner.sh
source "$SCRIPT_DIR/lib/rig-banner.sh"
REPO_ROOT="$(cd "$SCRIPT_DIR/../../.." && pwd)"
PRINT_TRADE="$REPO_ROOT/packages/cipher-client/scripts/print-trade.ts"
# shellcheck source-path=SCRIPTDIR source=lib/pg-url.sh
. "$SCRIPT_DIR/lib/pg-url.sh"
# shellcheck source-path=SCRIPTDIR source=../../../scripts/e2e/lib/host-tools.sh
. "$REPO_ROOT/scripts/e2e/lib/host-tools.sh"

BOB="bob@example.com"
ALICE="alice@example.com"
PUB_SECRET="PUB_KEY"
K3_CACHE_WAIT=35
REGISTER_WAIT=20
F_TRADE_REFUSAL="machine_not_registered"
F_ENROLL_REFUSAL="MACHINE_NOT_REGISTERED"
STACK_ROWS=16
LIVE_ROWS=4

usage() {
  cat <<'EOF'
usage: project-secrets-check.sh [--database-url <postgres url>] [--binaries <dir>]
                                [--control untagged]
       project-secrets-check.sh --broker-url <url> --secret <NAME> [--machine-login]

Drive dispatch://INFRA-3862's R11 on the binaries production runs: a private project's secret goes
only to a credential that names the project. With no --broker-url it starts one dev-stack.sh run
of its own and drives every caller against it.

  --database-url   the Postgres server dev-stack.sh creates this run's databases on; else
                   LEGION_TEST_PG_DSN, else DATABASE_URL. Prefer either variable for a URL that
                   holds a password: a process's arguments are in the process list for any user
                   of the machine to read, and its environment is not
  --binaries       prebuilt binaries, as dev-stack.sh --project-access takes them, so
                   dev-airlock-stands among them
  --control untagged
                   write PRIV_KEY with no dispatch-project tag: every caller then gets it and this
                   run fails, naming the first caller that should have been refused
  --broker-url, --secret
                   live mode: drive the session half against a running deployment, writing
                   nothing. Its environment names the pod's exchange token
                   (AGENT_SECRETS_MACHINE_TOKEN_FILE), the pod's key dir (AGENT_SECRETS_KEY_DIR),
                   the operator's helper (AGENT_SECRETS_HELPER_SOCK) and an account token the
                   broker lets introspect (AGENT_SECRETS_ACCOUNT_TOKEN_FILE). Run it outside every
                   session of that helper, and once for each address of the broker: one run
                   shows nothing of the others
  --machine-login
                   live mode: say that the helper holds the machine login of a full member who sees
                   the pod's project, on a registered machine on which nobody is signed in with
                   agent-secrets login. No command shows which login a helper enrolled under, so
                   without this the helper's request is UNKNOWN, whatever the broker answered
EOF
}

DATABASE_URL_OPTION=""
BINARIES_OPTION=""
CONTROL=""
LIVE_BROKER_URL=""
LIVE_SECRET=""
MACHINE_LOGIN=false
while [ "$#" -gt 0 ]; do
  case "$1" in
    --database-url) DATABASE_URL_OPTION="${2:-}"; shift 2 ;;
    --database-url=*) DATABASE_URL_OPTION="${1#--database-url=}"; shift ;;
    --binaries) BINARIES_OPTION="${2:-}"; shift 2 ;;
    --binaries=*) BINARIES_OPTION="${1#--binaries=}"; shift ;;
    --control)
      CONTROL="${2:-}"
      if [ "$CONTROL" != untagged ]; then
        echo "project-secrets-check: --control takes untagged, not '${CONTROL}'" >&2
        exit 2
      fi
      shift 2
      ;;
    --broker-url) LIVE_BROKER_URL="${2:-}"; shift 2 ;;
    --secret) LIVE_SECRET="${2:-}"; shift 2 ;;
    --machine-login) MACHINE_LOGIN=true; shift ;;
    --help | -h) usage; exit 0 ;;
    *)
      echo "project-secrets-check: unexpected argument $1" >&2
      usage >&2
      exit 2
      ;;
  esac
done

LIVE=false
if [ -n "$LIVE_BROKER_URL$LIVE_SECRET" ]; then
  LIVE=true
  if [ -z "$LIVE_BROKER_URL" ] || [ -z "$LIVE_SECRET" ]; then
    echo "project-secrets-check: live mode needs --broker-url and --secret together" >&2
    exit 2
  fi
  if [ -n "$CONTROL" ]; then
    echo "project-secrets-check: --control writes a secret, which live mode never does" >&2
    exit 2
  fi
  if [ -n "$DATABASE_URL_OPTION$BINARIES_OPTION" ]; then
    echo "project-secrets-check: live mode starts no stack, so --database-url and --binaries are not its" >&2
    exit 2
  fi
  missing=()
  for name in AGENT_SECRETS_MACHINE_TOKEN_FILE AGENT_SECRETS_KEY_DIR AGENT_SECRETS_HELPER_SOCK; do
    [ -n "${!name:-}" ] || missing+=("$name")
  done
  if [ "${#missing[@]}" -gt 0 ]; then
    echo "project-secrets-check: live mode reads the pod and the operator from its environment, and it names no ${missing[*]}" >&2
    exit 2
  fi
elif [ "$MACHINE_LOGIN" = true ]; then
  echo "project-secrets-check: --machine-login speaks of live mode's helper, so it needs --broker-url and --secret" >&2
  exit 2
fi

tools=(bun jq curl)
[ "$LIVE" = true ] || tools+=(psql)
for tool in "${tools[@]}"; do
  command -v "$tool" >/dev/null || {
    echo "project-secrets-check: $tool is required on PATH" >&2
    exit 1
  }
done
BUN_BIN="$(host_tool bun)" || exit 1
[ -f "$PRINT_TRADE" ] || {
  echo "project-secrets-check: the one-shot trade $PRINT_TRADE is missing" >&2
  exit 1
}

rows_run=0
rows_passed=0
FIRST_LEAK=""
PRIV_SECRET="PRIV_KEY"
row_pass() {
  rows_run=$((rows_run + 1))
  rows_passed=$((rows_passed + 1))
  printf 'PASS: %s\n' "$*"
}
row_fail() {
  rows_run=$((rows_run + 1))
  printf 'FAIL: %s\n' "$*"
}
note() { printf '      %s\n' "$*"; }

WORK_DIR="$(mktemp -d "${TMPDIR:-/tmp}/project-secrets-check.XXXXXX")"
mkdir -p "$WORK_DIR/calls"
PIDS=()
# shellcheck disable=SC2329 # run by the EXIT trap below
cleanup() {
  local rc=$? i
  trap '' INT TERM
  for ((i = ${#PIDS[@]} - 1; i >= 0; i--)); do
    kill -TERM "${PIDS[$i]}" 2>/dev/null || true
    wait "${PIDS[$i]}" 2>/dev/null || true
  done
  exit "$rc"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

finish() {
  local status=0
  if [ "$CONTROL" = untagged ]; then
    status=1
    if [ -n "$FIRST_LEAK" ]; then
      printf 'control: the first caller that got %s although it should have been refused: %s\n' "$PRIV_SECRET" "$FIRST_LEAK"
    else
      printf 'control: UNKNOWN: no caller that should have been refused got %s, so this run did not show that the rule can fail\n' "$PRIV_SECRET"
    fi
  elif [ "$rows_run" -eq 0 ]; then
    echo "project-secrets-check: no row ran, so nothing was shown"
    status=1
  elif [ "$rows_run" -ne "$1" ]; then
    echo "project-secrets-check: $rows_run of the $1 rows ran"
    status=1
  elif [ "$rows_passed" -ne "$rows_run" ]; then
    status=1
  fi
  note "this run's calls and logs: $WORK_DIR (kept)"
  printf 'project-secrets-check: %d rows ran, %d passed\n' "$rows_run" "$rows_passed"
  exit "$status"
}
setup_fail() {
  printf 'project-secrets-check: setup failed: %s\n' "$*"
  finish "$STACK_ROWS"
}

OUT="" ERR="" RC=0
capture() {
  OUT="$WORK_DIR/calls/$1.out" ERR="$WORK_DIR/calls/$1.err"
  shift
  RC=0
  "$@" >"$OUT" 2>"$ERR" || RC=$?
}
said() { tr '\n' ' ' <"$ERR" | sed 's/ *$//'; }

trade() {
  local name="$1"
  shift
  capture "$name" env -i "$@" "$BUN_BIN" "$PRINT_TRADE"
}
trade_field() { jq -r "$1" "$OUT" 2>/dev/null || true; }
describe_trade() { printf 'exit %s, answer %s, stderr %s' "$RC" "$(tr -d '\n' <"$OUT")" "$(said)"; }
expect_trade() {
  local scope projects shown
  scope="$(trade_field '.project_scope // ""')"
  projects="$(trade_field '.projects // [] | tojson')"
  shown="$projects"
  [ "$projects" != "[]" ] || shown="no project"
  if [ "$RC" = 0 ] && [ "$(trade_field '.active')" = true ] && { [ -z "$2" ] || [ "$scope" = "$2" ]; } && [ "$projects" = "$3" ]; then
    row_pass "$1: its trade: project scope $scope, $shown"
  else
    row_fail "$1: its trade: want project scope ${2:-any} with $3; got $(describe_trade)"
  fi
}

request_field() { jq -r "$1" "$OUT" 2>/dev/null || true; }
describe_request() {
  printf 'exit %s, state %s, detail %s, stderr %s' "$RC" "$(request_field '.state // "none"')" \
    "$(request_field '.detail // "none"')" "$(said)"
}
expect_granted() {
  if [ "$RC" = 0 ] && [ "$(request_field '.state')" = granted ]; then
    row_pass "$1: $2: granted${3:+ $3}"
  else
    row_fail "$1: $2: want granted${3:+ $3}; got $(describe_request)"
  fi
}
noted_leak() {
  if [ "$2" = "$PRIV_SECRET" ] && [ "$(request_field '.state')" = granted ] && [ -z "$FIRST_LEAK" ]; then
    FIRST_LEAK="$1"
  fi
}
expect_not_named() {
  if [ "$RC" = 77 ] && [ "$(request_field '.state')" = denied ] &&
    [[ "$(request_field '.detail // ""')" == *"$2: project-not-named"* ]]; then
    row_pass "$1: $2: denied project-not-named"
  else
    noted_leak "$1" "$2"
    row_fail "$1: $2: want denied project-not-named; got $(describe_request)"
  fi
}
expect_f_refusal() {
  if [ "$(request_field '.state')" != granted ] && grep -qF -- "$F_ENROLL_REFUSAL" "$ERR"; then
    row_pass "$1: $2: refused at enrollment by F's check ($F_ENROLL_REFUSAL)"
  else
    noted_leak "$1" "$2"
    row_fail "$1: $2: want refused at enrollment by F's check ($F_ENROLL_REFUSAL); got $(describe_request)"
  fi
}

BRANCH=""
expect_listing_trade() {
  BRANCH=before-f
  if [ "$RC" = 3 ] && grep -qF -- "$F_TRADE_REFUSAL" "$ERR"; then
    BRANCH=f
    row_pass "$1: its trade: refused by F's check ($F_TRADE_REFUSAL)"
  elif [ "$RC" = 0 ] && [ "$(trade_field '.active')" = true ] && [ "$(trade_field '.project_scope')" = person ] &&
    [ "$(trade_field '.projects | tojson')" = "[\"$2\"]" ] && [ "$(trade_field '.person')" = "$3" ]; then
    row_pass "$1: its trade: before F's check: project scope person, [\"$2\"] (D1's rule)"
  else
    row_fail "$1: its trade: want F's refusal ($F_TRADE_REFUSAL) or, before F's check, project scope person with [\"$2\"] for $3; got $(describe_trade)"
  fi
  note "the refusal case ran the ${BRANCH} branch"
}

if [ "$LIVE" = true ]; then
  BROKER_URL="$LIVE_BROKER_URL"
  PRIV_SECRET="$LIVE_SECRET"
  note "live mode against the broker $BROKER_URL, secret $PRIV_SECRET"
  mkdir -p "$WORK_DIR/no-signins" "$WORK_DIR/no-keys"
  live_env=(PATH="$PATH" HOME="$HOME" AGENT_SECRETS_URL="$BROKER_URL" AGENT_SECRETS_SIGNIN_DIR="$WORK_DIR/no-signins")
  [ -z "${XDG_RUNTIME_DIR:-}" ] || live_env+=(XDG_RUNTIME_DIR="$XDG_RUNTIME_DIR")
  pod_env=("${live_env[@]}" AGENT_SECRETS_KEY_DIR="$AGENT_SECRETS_KEY_DIR" AGENT_SECRETS_HELPER_SOCK=)
  POD="the pod"
  PROJECT=""
  if [ -z "${AGENT_SECRETS_ACCOUNT_TOKEN_FILE:-}" ]; then
    row_fail "$POD: its trade: UNKNOWN: cannot read the introspection: AGENT_SECRETS_ACCOUNT_TOKEN_FILE names no account token the broker lists in BROKER_API_ACCOUNTS"
  else
    trade_env=("${pod_env[@]}" AGENT_SECRETS_MACHINE_IDENTITY=kubernetes
      AGENT_SECRETS_MACHINE_TOKEN_FILE="$AGENT_SECRETS_MACHINE_TOKEN_FILE"
      AGENT_SECRETS_ACCOUNT_TOKEN_FILE="$AGENT_SECRETS_ACCOUNT_TOKEN_FILE")
    [ -z "${AGENT_SECRETS_SESSION:-}" ] || trade_env+=(AGENT_SECRETS_SESSION="$AGENT_SECRETS_SESSION")
    trade live-pod-trade "${trade_env[@]}"
    if [ "$RC" = 0 ] && [ "$(trade_field '.project_scope')" = named ] && [ "$(trade_field '.projects | length')" = 1 ]; then
      PROJECT="$(trade_field '.projects[0]')"
      row_pass "$POD: its trade: project scope named, [\"$PROJECT\"]"
    else
      row_fail "$POD: its trade: want project scope named with one project; got $(describe_trade)"
    fi
  fi
  capture live-pod-request env -i "${pod_env[@]}" agent-secrets request "$PRIV_SECRET" --json
  expect_granted "$POD" "$PRIV_SECRET"
  pod_state="$(request_field '.state')"
  OPERATOR="a session of the operator's helper listing ${PROJECT:-the project of the pod}"
  if [ -z "$PROJECT" ]; then
    row_fail "$OPERATOR: its enrollment: UNKNOWN: no project to list, since the pod's introspection was not read"
    row_fail "$OPERATOR: $PRIV_SECRET: UNKNOWN: no project to list, since the pod's introspection was not read"
  else
    helper_env=("${live_env[@]}" AGENT_SECRETS_HELPER_SOCK="$AGENT_SECRETS_HELPER_SOCK" AGENT_SECRETS_KEY_DIR="$WORK_DIR/no-keys")
    named="$WORK_DIR/live-operator-named"
    # self also lists the session's requests and grants, so nothing of it is kept or printed: a call
    # that succeeds and names this one project leaves an empty file.
    # shellcheck disable=SC2016 # the inner sh expands its own arguments
    capture live-operator-request env -i "${helper_env[@]}" AGENT_SECRETS_PROJECTS="$PROJECT" \
      agent-secrets register --wait "$REGISTER_WAIT" --exec -- sh -c '
        said="$(agent-secrets self --json 2>/dev/null)" &&
          printf "%s\n" "$said" | jq -es --arg project "$2" "length == 1 and .[0].projects == [\$project]" >/dev/null 2>&1 &&
          : >"$3"
        exec agent-secrets request "$1" --json' sh "$PRIV_SECRET" "$PROJECT" "$named"
    login_unread="UNKNOWN: a refused enrollment shows nothing of a person's machine login; run this with the helper of a registered machine that holds one"
    if grep -qF -- "$F_ENROLL_REFUSAL" "$ERR"; then
      expect_f_refusal "$OPERATOR" "$PRIV_SECRET"
      row_fail "$OPERATOR: $PRIV_SECRET: $login_unread"
    elif [ -e "$named" ]; then
      row_pass "$OPERATOR: its enrollment: taken, naming $PROJECT"
      state="$(request_field '.state // "none"')"
      state="${state:-none}"
      if [ "$pod_state" != granted ]; then
        row_fail "$OPERATOR: $PRIV_SECRET: UNKNOWN: $POD did not get it either, so the state $state shows nothing of this session's login"
      elif [ "$MACHINE_LOGIN" != true ]; then
        row_fail "$OPERATOR: $PRIV_SECRET: UNKNOWN: state $state under an unverified login: a helper enrolls under a sign-in on its machine before its machine login, and no command shows which it used; see --machine-login"
      elif ! env -i "${helper_env[@]}" agent-secrets machine login-status >/dev/null 2>&1; then
        row_fail "$OPERATOR: $PRIV_SECRET: UNKNOWN: state $state, and the helper shows no machine login, though --machine-login says it holds one"
      else
        expect_not_named "$OPERATOR, under the machine login --machine-login states" "$PRIV_SECRET"
        [ "$state" != granted ] || note "any login gets $PRIV_SECRET if its project is public, so read its project before you call this a leak"
      fi
    elif [ "$(request_field '.state')" != granted ] && grep -qF -- PROJECTS_NEED_A_PERSON "$ERR"; then
      row_pass "$OPERATOR: its enrollment: refused, since the helper's login acts for no person (PROJECTS_NEED_A_PERSON)"
      row_fail "$OPERATOR: $PRIV_SECRET: $login_unread"
    else
      row_fail "$OPERATOR: its enrollment: want it taken naming $PROJECT, or refused by F's check ($F_ENROLL_REFUSAL); got $(describe_request)"
      row_fail "$OPERATOR: $PRIV_SECRET: UNKNOWN: this run read no session of the helper that names $PROJECT, so its answer shows nothing of the helper's login"
    fi
  fi
  finish "$LIVE_ROWS"
fi

STACK_LOG="$WORK_DIR/dev-stack.log"
start_stack() {
  : >"$STACK_LOG"
  local -a options=(--project-access)
  [ -z "$BINARIES_OPTION" ] || options+=(--binaries "$BINARIES_OPTION")
  LEGION_TEST_PG_DSN="${DATABASE_URL_OPTION:-${LEGION_TEST_PG_DSN:-}}" \
    bash "$SCRIPT_DIR/dev-stack.sh" "${options[@]}" >"$STACK_LOG" 2>&1 &
  PIDS+=("$!")
  local waited=0
  while [ "$waited" -lt 2400 ]; do
    rig_banner_complete "$STACK_LOG" "${DEV_STACK_BANNER[@]}" && return 0
    kill -0 "${PIDS[0]}" 2>/dev/null || break
    sleep 0.5
    waited=$((waited + 1))
  done
  echo "project-secrets-check: the stack never reached ready; its log:"
  cat "$STACK_LOG"
  setup_fail "dev-stack.sh --project-access did not start"
}

exported() {
  rig_banner_value "$STACK_LOG" "${DEV_STACK_BANNER[@]}" "$1"
}

start_stack
declare -A banner=()
unread=()
for name in AGENT_SECRETS_URL AGENT_SECRETS_ACCOUNT_TOKEN_FILE DISPATCH_URL DEV_STACK_DIR DEV_STACK_ISSUER_URL \
  DEV_STACK_METADATA_SCRIPT AGENT_SECRETS_MACHINE_AUDIENCE AGENT_SECRETS_SIGNIN_ISSUER \
  AGENT_SECRETS_SIGNIN_CLIENT_ID AGENT_SECRETS_SIGNIN_CLIENT_SECRET_FILE DEV_STACK_PROJECT_ACCESS \
  DEV_STACK_PRIV_PROJECT DEV_STACK_PRIV_OWNER DEV_STACK_PRIV_SERVICE DEV_STACK_PRIV_SESSION \
  DEV_STACK_PRIV_EXCHANGE_TOKEN_FILE DEV_STACK_PRIV_POD_TOKEN_FILE DEV_STACK_PRIV_SECRET \
  DEV_STACK_AIRLOCK_KIND DEV_STACK_AIRLOCK_PROXY_URL DEV_STACK_AIRLOCK_BOUND_URL DEV_STACK_AIRLOCK_CA_CERT_FILE; do
  banner[$name]="$(exported "$name")" || setup_fail "the banner of $STACK_LOG was not read"
  [ -n "${banner[$name]}" ] || unread+=("$name")
done
for name in "${unread[@]}"; do
  echo "project-secrets-check: UNKNOWN: the stack's banner names no $name"
done
[ "${#unread[@]}" -eq 0 ] || setup_fail "the banner of $STACK_LOG is not that of dev-stack.sh --project-access"
[ "${banner[DEV_STACK_PROJECT_ACCESS]}" = true ] || setup_fail "the stack runs without --project-access"

BROKER_URL="${banner[AGENT_SECRETS_URL]}"
ACCOUNT_TOKEN_FILE="${banner[AGENT_SECRETS_ACCOUNT_TOKEN_FILE]}"
STACK_DIR="${banner[DEV_STACK_DIR]}"
ISSUER_URL="${banner[DEV_STACK_ISSUER_URL]}"
METADATA_SCRIPT="${banner[DEV_STACK_METADATA_SCRIPT]}"
MACHINE_AUDIENCE="${banner[AGENT_SECRETS_MACHINE_AUDIENCE]}"
PRIV_PROJECT="${banner[DEV_STACK_PRIV_PROJECT]}"
PRIV_OWNER="${banner[DEV_STACK_PRIV_OWNER]}"
PRIV_SERVICE="${banner[DEV_STACK_PRIV_SERVICE]}"
PRIV_SESSION="${banner[DEV_STACK_PRIV_SESSION]}"
PRIV_EXCHANGE_TOKEN_FILE="${banner[DEV_STACK_PRIV_EXCHANGE_TOKEN_FILE]}"
PRIV_POD_TOKEN_FILE="${banner[DEV_STACK_PRIV_POD_TOKEN_FILE]}"
PRIV_SECRET="${banner[DEV_STACK_PRIV_SECRET]}"
AIRLOCK_KIND="${banner[DEV_STACK_AIRLOCK_KIND]}"
AIRLOCK_PROXY_URL="${banner[DEV_STACK_AIRLOCK_PROXY_URL]}"
AIRLOCK_BOUND_URL="${banner[DEV_STACK_AIRLOCK_BOUND_URL]}"
AIRLOCK_CA_CERT_FILE="${banner[DEV_STACK_AIRLOCK_CA_CERT_FILE]}"
BIN_DIR="$STACK_DIR/bin"
MEMORY_SECRETS_FILE="$STACK_DIR/memory-secrets.json"
signin_client_env=(AGENT_SECRETS_SIGNIN_ISSUER="${banner[AGENT_SECRETS_SIGNIN_ISSUER]}"
  AGENT_SECRETS_SIGNIN_CLIENT_ID="${banner[AGENT_SECRETS_SIGNIN_CLIENT_ID]}"
  AGENT_SECRETS_SIGNIN_CLIENT_SECRET_FILE="${banner[AGENT_SECRETS_SIGNIN_CLIENT_SECRET_FILE]}")
note "the stack is ready: $STACK_DIR"
note "broker $BROKER_URL, Dispatch ${banner[DISPATCH_URL]}, airlock proxy $AIRLOCK_PROXY_URL"

ADMIN_URL="${DATABASE_URL_OPTION:-${LEGION_TEST_PG_DSN:-${DATABASE_URL:-}}}"
DISPATCH_DB="$(grep -o 'dev_stack_dispatch_[a-z0-9]*' "$STACK_LOG" | head -n1 || true)"
[ -n "$DISPATCH_DB" ] || setup_fail "the stack's banner names no Dispatch database"
[[ "$ADMIN_URL" =~ ^(postgres(ql)?://[^/?]+)/[^/?]*(\?.*)?$ ]] || setup_fail "the Postgres URL is not postgres://<user>@<host>:<port>/<database>"
DISPATCH_DATABASE_URL="${BASH_REMATCH[1]}/${DISPATCH_DB}${BASH_REMATCH[3]:-}"
dispatch_psql() { pg_url_run "$DISPATCH_DATABASE_URL" psql -v ON_ERROR_STOP=1 -q -At -F '|' "$@"; }
priv_row() {
  dispatch_psql -c "select p.visibility, p.owner, coalesce((select string_agg(a.principal, ' ' order by a.principal) from project_access a where a.project_key = p.key), '') from projects p where p.key = '$PRIV_PROJECT';" 2>&1 || true
}

standin_put_access_private() {
  dispatch_psql \
    -c "insert into projects (key, name, default_assignee, owner, visibility) values ('$PRIV_PROJECT', '$PRIV_PROJECT', '$PRIV_OWNER', '$PRIV_OWNER', 'private') on conflict (key) do update set owner = excluded.owner, visibility = excluded.visibility;" \
    -c "insert into project_access (project_key, principal_kind, principal, added_by) values ('$PRIV_PROJECT', 'person', '$BOB', jsonb_build_object('kind', 'user', 'id', '$PRIV_OWNER')) on conflict do nothing;"
}
standin_put_access_owner() {
  dispatch_psql \
    -c "update projects set owner = '$BOB' where key = '$PRIV_PROJECT';" \
    -c "delete from project_access where project_key = '$PRIV_PROJECT' and principal_kind = 'person' and principal = '$PRIV_OWNER';"
}

priv_tags="$(jq -cn --arg project "$PRIV_PROJECT" --arg kind "$AIRLOCK_KIND" --arg control "$CONTROL" \
  '{owner: "shared", tier: "agent", proxy: $kind} + (if $control == "untagged" then {} else {"dispatch-project": $project} end)')"
store_name() { printf 'example/agent-secrets/%s' "$(printf '%s' "$1" | tr '[:upper:]_' '[:lower:]-')"; }
jq --arg priv "$(store_name "$PRIV_SECRET")" --arg pub "$(store_name "$PUB_SECRET")" --argjson tags "$priv_tags" '
  .secrets |= map(select(.name != $priv and .name != $pub))
  | .secrets += [
      {name: $priv, tags: $tags, value: "priv-key-value"},
      {name: $pub, tags: {owner: "shared", tier: "agent"}, value: "pub-key-value"}
    ]' "$MEMORY_SECRETS_FILE" >"$WORK_DIR/memory-secrets.json" || setup_fail "could not rewrite $MEMORY_SECRETS_FILE"
cat "$WORK_DIR/memory-secrets.json" >"$MEMORY_SECRETS_FILE"
for secret in "$PRIV_SECRET" "$PUB_SECRET"; do
  curl -sf -X POST "$BROKER_URL/v1/secrets/$secret/reread" >/dev/null || setup_fail "the broker would not reread $secret"
done
note "wrote $PRIV_SECRET (tags $priv_tags) and $PUB_SECRET (no project)"

standin_put_access_private >"$WORK_DIR/calls/priv-private.out" 2>&1 ||
  setup_fail "could not make $PRIV_PROJECT private, the stand-in for PUT /api/v1/projects/$PRIV_PROJECT/access: $(tr '\n' ' ' <"$WORK_DIR/calls/priv-private.out")"
read_back="$(priv_row)"
[ "$read_back" = "private|$PRIV_OWNER|$BOB" ] ||
  setup_fail "$PRIV_PROJECT reads back as '$read_back', not private with owner $PRIV_OWNER and $BOB listed"
note "made $PRIV_PROJECT private with owner $PRIV_OWNER and $BOB listed by writing its rows: the stand-in for PUT /api/v1/projects/$PRIV_PROJECT/access {\"visibility\":\"private\"}, which this release refuses, and PUT /api/v1/projects/$PRIV_PROJECT/access/persons/$BOB"

METADATA_PORT_FILE="$WORK_DIR/metadata-port"
PYTHON3_BIN="$(host_tool python3)" || exit 1
env -i PATH="$PATH" HOME="$WORK_DIR" DEV_STACK_METADATA_PORT_FILE="$METADATA_PORT_FILE" \
  "$PYTHON3_BIN" "$METADATA_SCRIPT" >"$WORK_DIR/metadata.log" 2>&1 &
PIDS+=("$!")
for _ in $(seq 120); do
  [ -s "$METADATA_PORT_FILE" ] && break
  sleep 0.5
done
METADATA_PORT="$(tr -dc '0-9' <"$METADATA_PORT_FILE" 2>/dev/null || true)"
[ -n "$METADATA_PORT" ] || setup_fail "the metadata stand-in wrote no port; see $WORK_DIR/metadata.log"
curl -sf -H 'Metadata-Flavor: Google' -o /dev/null \
  "http://127.0.0.1:$METADATA_PORT/computeMetadata/v1/instance/service-accounts/default/identity?audience=$MACHINE_AUDIENCE&format=full" \
  >/dev/null || setup_fail "the metadata stand-in minted no identity token; see $WORK_DIR/metadata.log"
machine_env=(AGENT_SECRETS_MACHINE_IDENTITY=metadata AGENT_SECRETS_MACHINE_AUDIENCE="$MACHINE_AUDIENCE"
  GCE_METADATA_HOST="127.0.0.1:$METADATA_PORT")

box() {
  local dir="$WORK_DIR/boxes/$1"
  mkdir -p "$dir/home" "$dir/run" "$dir/state" "$dir/keys" "$dir/signins" "$dir/session-keys" "$dir/session-signins" "$dir/helper-keys"
  chmod 700 "$dir" "$dir"/*
  printf '%s' "$dir"
}
base_env() {
  printf '%s\n' PATH="$BIN_DIR:$PATH" HOME="$1/home" XDG_RUNTIME_DIR="$1/run" XDG_STATE_HOME="$1/state" AGENT_SECRETS_URL="$BROKER_URL"
}

sign_in() {
  local dir="$1" person="$2" code="" pid rc=0
  local -a env_of
  mapfile -t env_of < <(base_env "$dir")
  : >"$dir/login.out"
  : >"$dir/login.err"
  env -i "${env_of[@]}" "${machine_env[@]}" "${signin_client_env[@]}" AGENT_SECRETS_SIGNIN_DIR="$dir/signins" \
    AGENT_SECRETS_KEY_DIR="$dir/keys" AGENT_SECRETS_HELPER_SOCK= \
    agent-secrets login >"$dir/login.out" 2>"$dir/login.err" &
  pid=$!
  PIDS+=("$pid")
  for _ in $(seq 240); do
    code="$(sed -n 's/.*type the code \([^ ]*\).*/\1/p' "$dir/login.err" | head -n1)"
    [ -z "$code" ] || break
    kill -0 "$pid" 2>/dev/null || break
    sleep 0.5
  done
  [ -n "$code" ] || setup_fail "$person's agent-secrets login printed no code: $(tr '\n' ' ' <"$dir/login.err")"
  curl -sf -X POST "$ISSUER_URL/_dev/sign-in-as" -H 'Content-Type: application/json' \
    -d "$(jq -cn --arg p "$person" '{sub: $p, email: $p, email_verified: true, hd: ($p | split("@")[1])}')" >/dev/null ||
    setup_fail "the issuer would not queue $person's sign-in"
  curl -sf -X POST "$ISSUER_URL/_dev/approve-device-code" -H 'Content-Type: application/json' \
    -d "$(jq -cn --arg c "$code" '{user_code: $c}')" >/dev/null ||
    setup_fail "the issuer would not approve $person's code $code"
  wait "$pid" || rc=$?
  if [ "$rc" != 0 ] || ! grep -qF -- "$person is signed in" "$dir/login.out"; then
    setup_fail "$person's agent-secrets login exited $rc: $(tr '\n' ' ' <"$dir/login.err")"
  fi
}

start_helper() {
  local dir="$1"
  local -a env_of
  mapfile -t env_of < <(base_env "$dir")
  printf '%s\n' "$2" >"$dir/operator"
  env -i "${env_of[@]}" "${machine_env[@]}" "${signin_client_env[@]}" AGENT_SECRETS_SIGNIN_DIR="$dir/signins" \
    AGENT_SECRETS_HELPER_SOCK="$dir/helper.sock" AGENT_SECRETS_KEY_DIR="$dir/helper-keys" \
    AGENT_SECRETS_MACHINE_FILE="$dir/machine.json" AGENT_SECRETS_STATE_FILE="$dir/sessions.json" \
    AGENT_SECRETS_OPERATOR_FILE="$dir/operator" AGENT_SECRETS_SESSION="project-secrets-check-$3-box" \
    agent-secrets-helper serve >"$dir/helper.log" 2>&1 &
  PIDS+=("$!")
  for _ in $(seq 120); do
    [ -e "$dir/helper.sock" ] && return 0
    sleep 0.5
  done
  setup_fail "$3's agent-secrets-helper made no socket; see $dir/helper.log"
}

person_trade_env() {
  base_env "$1"
  printf '%s\n' "${machine_env[@]}" "${signin_client_env[@]}" AGENT_SECRETS_SIGNIN_DIR="$1/signins" \
    AGENT_SECRETS_KEY_DIR="$1/keys" AGENT_SECRETS_HELPER_SOCK= AGENT_SECRETS_ACCOUNT_TOKEN_FILE="$ACCOUNT_TOKEN_FILE"
}
session_env() {
  base_env "$1"
  printf '%s\n' AGENT_SECRETS_HELPER_SOCK="$1/helper.sock" AGENT_SECRETS_SIGNIN_DIR="$1/session-signins" \
    AGENT_SECRETS_KEY_DIR="$1/session-keys"
}
session_request() {
  local -a env_of
  mapfile -t env_of < <(session_env "$2")
  [ -z "$3" ] || env_of+=(AGENT_SECRETS_PROJECTS="$3")
  capture "$1" env -i "${env_of[@]}" agent-secrets register --wait "$REGISTER_WAIT" --exec -- \
    agent-secrets request "$4" --json
}

POD_BOX="$(box pod)"
CAROL_BOX="$(box carol)"
ALICE_BOX="$(box alice)"
MACHINE_BOX="$(box machine)"
sign_in "$CAROL_BOX" "$PRIV_OWNER"
sign_in "$ALICE_BOX" "$ALICE"
start_helper "$CAROL_BOX" "$PRIV_OWNER" carol
start_helper "$ALICE_BOX" "$ALICE" alice
note "$PRIV_OWNER and $ALICE are signed in on boxes of their own, each with its helper"
echo

POD="PRIV's pod"
mapfile -t pod_env < <(base_env "$POD_BOX")
pod_env+=(AGENT_SECRETS_KEY_DIR="$POD_BOX/keys" AGENT_SECRETS_SIGNIN_DIR="$POD_BOX/signins" AGENT_SECRETS_HELPER_SOCK=)
trade pod-trade "${pod_env[@]}" AGENT_SECRETS_MACHINE_IDENTITY=kubernetes \
  AGENT_SECRETS_MACHINE_TOKEN_FILE="$PRIV_EXCHANGE_TOKEN_FILE" AGENT_SECRETS_SESSION="$PRIV_SESSION" \
  AGENT_SECRETS_ACCOUNT_TOKEN_FILE="$ACCOUNT_TOKEN_FILE"
expect_trade "$POD" named "[\"$PRIV_PROJECT\"]"
capture pod-enroll env -i "${pod_env[@]}" agent-secrets enroll --pod --service "$PRIV_SERVICE" \
  --pod-token-file "$PRIV_POD_TOKEN_FILE" --out "$POD_BOX/keys"
[ "$RC" = 0 ] || note "$POD: agent-secrets enroll --pod exited $RC: $(said)"
for secret in "$PRIV_SECRET" "$PUB_SECRET"; do
  capture "pod-$secret" env -i "${pod_env[@]}" agent-secrets request "$secret" --json
  expect_granted "$POD" "$secret"
done

CAROL_LISTING="carol's session listing $PRIV_PROJECT"
mapfile -t carol_trade_env < <(person_trade_env "$CAROL_BOX")
trade carol-listing-trade "${carol_trade_env[@]}" AGENT_SECRETS_PROJECTS="$PRIV_PROJECT"
expect_listing_trade "$CAROL_LISTING" "$PRIV_PROJECT" "$PRIV_OWNER"
for secret in "$PRIV_SECRET" "$PUB_SECRET"; do
  session_request "carol-listing-$secret" "$CAROL_BOX" "$PRIV_PROJECT" "$secret"
  if [ "$BRANCH" = f ]; then
    expect_f_refusal "$CAROL_LISTING" "$secret"
  else
    expect_granted "$CAROL_LISTING" "$secret" "(before F's check)"
  fi
done

ALICE_LISTING="alice's session listing $PRIV_PROJECT"
mapfile -t alice_trade_env < <(person_trade_env "$ALICE_BOX")
trade alice-trade "${alice_trade_env[@]}" AGENT_SECRETS_PROJECTS="$PRIV_PROJECT"
if [ "$RC" = 3 ] && grep -qF -- "cannot see" "$ERR" && grep -qF -- "$PRIV_PROJECT" "$ERR"; then
  row_pass "$ALICE_LISTING: its trade: refused: $(said)"
else
  row_fail "$ALICE_LISTING: its trade: want refused, her person cannot see $PRIV_PROJECT; got $(describe_trade)"
fi
mapfile -t alice_session_env < <(session_env "$ALICE_BOX")
capture alice-enroll env -i "${alice_session_env[@]}" AGENT_SECRETS_PROJECTS="$PRIV_PROJECT" \
  agent-secrets register --wait "$REGISTER_WAIT"
if [ "$RC" != 0 ] && grep -qF -- PROJECT_NOT_VISIBLE "$ERR"; then
  row_pass "$ALICE_LISTING: its enrollment: refused PROJECT_NOT_VISIBLE"
else
  row_fail "$ALICE_LISTING: its enrollment: want refused PROJECT_NOT_VISIBLE; got exit $RC, stdout $(tr '\n' ' ' <"$OUT"), stderr $(said)"
fi

CAROL_NONE="carol's session naming nothing"
trade carol-none-trade "${carol_trade_env[@]}"
expect_trade "$CAROL_NONE" person "[]"
session_request carol-none-pub "$CAROL_BOX" "" "$PUB_SECRET"
expect_granted "$CAROL_NONE" "$PUB_SECRET"
session_request carol-none-priv "$CAROL_BOX" "" "$PRIV_SECRET"
expect_not_named "$CAROL_NONE" "$PRIV_SECRET"

MACHINE="the machine's own session"
mapfile -t machine_session_env < <(base_env "$MACHINE_BOX")
machine_session_env+=("${machine_env[@]}" AGENT_SECRETS_KEY_DIR="$MACHINE_BOX/keys"
  AGENT_SECRETS_SIGNIN_DIR="$MACHINE_BOX/signins" AGENT_SECRETS_HELPER_SOCK=
  AGENT_SECRETS_SESSION=project-secrets-check-machine)
trade machine-trade "${machine_session_env[@]}" AGENT_SECRETS_ACCOUNT_TOKEN_FILE="$ACCOUNT_TOKEN_FILE"
expect_trade "$MACHINE" "" "[]"
capture machine-pub env -i "${machine_session_env[@]}" agent-secrets request "$PUB_SECRET" --json
expect_granted "$MACHINE" "$PUB_SECRET"
capture machine-priv env -i "${machine_session_env[@]}" agent-secrets request "$PRIV_SECRET" --json
expect_not_named "$MACHINE" "$PRIV_SECRET"

AIRLOCK="PRIV's pod behind the airlock"
SERVED="a proxied request is served while $PRIV_OWNER is on $PRIV_PROJECT"
REFUSED="the next proxied request is refused 407 once $PRIV_OWNER is off $PRIV_PROJECT"
placeholder="" password=""
capture airlock-request env -i "${pod_env[@]}" agent-secrets request "$PRIV_SECRET" --ttl 30m --json
grant="$(request_field '.grant_id // ""')"
if [ -n "$grant" ]; then
  values_url="$BROKER_URL/v1/grants/$grant/values"
  capture airlock-sign env -i "${pod_env[@]}" agent-secrets sign --method POST --url "$values_url"
  proof="$(tr -d '\n' <"$OUT")"
  capture airlock-values curl -sS -X POST -H "Proof: $proof" "$values_url"
  placeholder="$(jq -r --arg n "$PRIV_SECRET" '.airlock.names[$n].value // ""' "$OUT" 2>/dev/null || true)"
  password="$(jq -r '.airlock.proxy_password // ""' "$OUT" 2>/dev/null || true)"
fi
proxied() {
  capture "$1" curl -sS --noproxy '' --cacert "$AIRLOCK_CA_CERT_FILE" \
    --proxy "http://${AIRLOCK_PROXY_URL#*://}" -K <(printf 'proxy-user = "agent-secrets:%s"\n' "$password") \
    -H @<(printf 'Authorization: Bearer %s\n' "$placeholder") -o "$WORK_DIR/calls/$1.body" \
    -w '%{http_connect} %{http_code}' "$AIRLOCK_BOUND_URL/ok"
}
if [ -z "$placeholder" ] || [ -z "$password" ]; then
  why="$PRIV_SECRET was released with no airlock placeholder: grant '${grant}', $(tr '\n' ' ' <"$OUT") $(said)"
  row_fail "$AIRLOCK: $PRIV_SECRET: $SERVED: $why"
  row_fail "$AIRLOCK: $PRIV_SECRET: $REFUSED: not run, since $why"
else
  proxied airlock-before
  codes="$(cat "$OUT")"
  body="$(tr '\n' ' ' <"$WORK_DIR/calls/airlock-before.body" 2>/dev/null | sed 's/ *$//' || true)"
  if [ "$codes" = "200 200" ] && [[ "$body" == *"stand-in answered"* ]]; then
    row_pass "$AIRLOCK: $PRIV_SECRET: $SERVED (CONNECT 200, then 200: \"$body\")"
  else
    row_fail "$AIRLOCK: $PRIV_SECRET: $SERVED: want CONNECT 200 then 200 from the bound host; got '$codes', body '$body', stderr $(said)"
  fi
  if standin_put_access_owner >"$WORK_DIR/calls/owner-off.out" 2>&1 && [ "$(priv_row)" = "private|$BOB|$BOB" ]; then
    note "took $PRIV_OWNER off $PRIV_PROJECT by writing its rows: the stand-in for PUT /api/v1/projects/$PRIV_PROJECT/access {\"owner\":\"$BOB\"}"
    note "waiting ${K3_CACHE_WAIT}s: the broker keeps a K3 answer for projectaccess.CacheTTL (30 s)"
    sleep "$K3_CACHE_WAIT"
    proxied airlock-after
    codes="$(cat "$OUT")"
    if [ "${codes%% *}" = 407 ]; then
      row_pass "$AIRLOCK: $PRIV_SECRET: $REFUSED"
    else
      body="$(tr '\n' ' ' <"$WORK_DIR/calls/airlock-after.body" 2>/dev/null | sed 's/ *$//' || true)"
      row_fail "$AIRLOCK: $PRIV_SECRET: $REFUSED: want the CONNECT refused 407; got '$codes', body '$body', stderr $(said)"
    fi
  else
    row_fail "$AIRLOCK: $PRIV_SECRET: $REFUSED: not run, since $PRIV_OWNER could not be taken off $PRIV_PROJECT (the stand-in for PUT /api/v1/projects/$PRIV_PROJECT/access): $(tr '\n' ' ' <"$WORK_DIR/calls/owner-off.out") $(priv_row)"
  fi
fi

echo
finish "$STACK_ROWS"
