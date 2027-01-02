#!/usr/bin/env bash
# shellcheck disable=SC2317,SC2329 # cleanup is trap-invoked and each reader is invoked by name
set -euo pipefail
set +x

refuse_old_bash() {
  if (($1 < 5 || ($1 == 5 && $2 < 1))); then
    echo "dev-stack: needs bash 5.1 or newer (for wait -n -p), and this is bash $3" >&2
    exit 2
  fi
}
refuse_old_bash "${BASH_VERSINFO[0]}" "${BASH_VERSINFO[1]}" "$BASH_VERSION"

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ENVOY_DIR="$(cd "$SCRIPT_DIR/.." && pwd)"
REPO_ROOT="$(cd "$ENVOY_DIR/../.." && pwd)"
HELD_PORT="$REPO_ROOT/scripts/e2e/lib/held-port.py"
# shellcheck source-path=SCRIPTDIR source=lib/pg-url.sh
. "$SCRIPT_DIR/lib/pg-url.sh"
# shellcheck source-path=SCRIPTDIR source=lib/exec-env.sh
. "$SCRIPT_DIR/lib/exec-env.sh"
# shellcheck source-path=SCRIPTDIR source=../../../scripts/e2e/lib/host-tools.sh
. "$REPO_ROOT/scripts/e2e/lib/host-tools.sh"
# shellcheck source-path=SCRIPTDIR source=../../../scripts/e2e/lib/loopback-dsn.sh
. "$REPO_ROOT/scripts/e2e/lib/loopback-dsn.sh"

DEFAULT_STOP_GRACE_SECONDS=10
DEFAULT_READINESS_REQUEST_SECONDS=5

usage() {
  cat <<'EOF'
Usage: dev-stack.sh [--database-url <postgres url>] [--binaries <dir>] [--callout [--without-dispatch]]
                    [--project-access] [--approve [--approve-allow-all]]
                    [--no-private-projects-bucket] [--broker-bin <file>] [--dispatch-bin <file>]
                    [--person-signin <issuer file>] [--help]
       dev-stack.sh --build-only <dir>

Boot dev-oidc-issuer, the secrets broker, a throwaway NATS, the Envoy listener and the Dispatch
server on one machine, each on a port the kernel chooses, and print the exports a second shell
drives them with. The Postgres URL is this one option, else LEGION_TEST_PG_DSN, else
DATABASE_URL, and it must name this machine's loopback: 127.0.0.1, localhost or ::1. This run
creates and drops two databases of its own on that server. Prefer either variable to the option
for a URL that holds a password: a process's arguments are in the process list for any user of the
machine to read, and its environment is not.

With --binaries, run the prebuilt broker, dev-oidc-issuer, dispatch, listener, agent-secrets,
agent-secrets-helper, natsd, natsprobe and fixturebuckets in <dir> in place of building them, and
dev-airlock-stands too under --project-access; a directory short of any of them, or holding one
that is not an executable file, is refused, naming each, before anything is created or started.
Build them from this revision: a natsd built before -claim-for existed refuses it, and this run
passes it at the first start, then -a and -p at each restart.

With --build-only, build those binaries into <dir> and stop. It needs no Postgres URL.

With --callout, run the hub behind the NATS auth service in two brokers, and the listener and
Dispatch with NATS service tokens rather than no credential. The hub then takes WebSocket clients
over TLS too, at DEV_STACK_NATS_WSS_URL, by a certificate that DEV_STACK_NATS_WSS_CA trusts.

With --callout --without-dispatch, run only the services the session callout tests use.
The stack leaves out the Dispatch process, its database and its machine sign-in route.
The fixture starts with a complete list of private projects, which is empty for this run.

With --no-private-projects-bucket, leave the private-projects topology bucket absent for a
cold-start test. Otherwise fixturebuckets provisions it before Dispatch and the listener start.

With --project-access, the broker asks this run's Dispatch whether a project is private and who
may see it (BROKER_PROJECT_ACCESS_URL, with a token of its own account for Dispatch's audience),
and Dispatch admits that account to its access routes. The run also starts the airlock: the
broker's proxy, and dev-airlock-stands in a docker container, so it needs docker. Without the
option none of this runs, as before.

--callout and --project-access cannot run together: the airlock proxy's front points at the
first broker's proxy alone, and --callout starts two. The pair is refused with exit 2 before
anything is created or started.

With --approve, a box sign-in whose token lacks approve can approve through Cipher's proxy
(scripts/lib/approve-stack.sh):
the broker gets its proxy port and the dpop block DISPATCH_APPROVE_TOKEN, bound to
dispatch.approve.test and sent to this run's Dispatch on loopback, and Dispatch serves under
https://dispatch.approve.test, the origin the proxy signs its proofs for. --approve-allow-all opens
that block's allow list to every method on /api/. --approve runs alone of --callout and
--project-access, each of which takes the proxy's port.

--broker-bin and --dispatch-bin run the given file as the broker or Dispatch in place of the one
built or copied, for a check's control build.

With --person-signin <issuer file>, Dispatch signs people in at a real OpenID Connect issuer by
its group rule, in place of the dev sign-in: the file is the JSON line that
packages/dispatch/e2e/test-person/start-issuer.sh prints (issuer, client_id, client_secret_file,
group). Dispatch still serves at http://127.0.0.1:<port> with cookies that plain http carries, and
a person signs in at DISPATCH_URL/auth/start. The option needs Dispatch and runs without --approve,
which moves Dispatch's origin to https. The rest of the stack is as without it.
EOF
  cat <<EOF
DEV_STACK_STOP_GRACE_SECONDS ($DEFAULT_STOP_GRACE_SECONDS unless set) is how long the stop gives
each process after its SIGTERM before it kills it, and DEV_STACK_READINESS_REQUEST_SECONDS
($DEFAULT_READINESS_REQUEST_SECONDS unless set) how long each readiness request waits for an
answer. Each is a whole number of seconds from 1 to 9999, written without a leading zero; any
other value, an empty one among them, is refused with exit 2 before anything is created or
started.

DEV_STACK_LOG_DIR (the work directory's logs/ unless set) is the directory each process writes
its log in while it runs, created if missing; the run's tokens, keys and secrets stay in the work
directory.
EOF
}

CALLOUT=false
WITH_DISPATCH=true
PRIVATE_PROJECTS_BUCKET=true
DATABASE_URL_OPTION=""
BINARIES_OPTION=""
BUILD_ONLY=""
PROJECT_ACCESS=false
APPROVE=false
APPROVE_ALLOW_ALL=false
BROKER_BIN_OPTION=""
DISPATCH_BIN_OPTION=""
PERSON_SIGNIN_FILE=""
while [ "$#" -gt 0 ]; do
  case "$1" in
    --database-url)
      if [ "$#" -lt 2 ]; then
        echo "dev-stack: --database-url needs a postgres:// URL" >&2
        exit 2
      fi
      DATABASE_URL_OPTION="$2"
      shift 2
      ;;
    --database-url=*)
      DATABASE_URL_OPTION="${1#--database-url=}"
      shift
      ;;
    --callout)
      CALLOUT=true
      shift
      ;;
    --without-dispatch)
      WITH_DISPATCH=false
      shift
      ;;
    --no-private-projects-bucket)
      PRIVATE_PROJECTS_BUCKET=false
      shift
      ;;
    --binaries)
      if [ "$#" -lt 2 ] || [ -z "$2" ]; then
        echo "dev-stack: --binaries needs the directory that holds the stack's binaries" >&2
        exit 2
      fi
      BINARIES_OPTION="$2"
      shift 2
      ;;
    --binaries=*)
      BINARIES_OPTION="${1#--binaries=}"
      if [ -z "$BINARIES_OPTION" ]; then
        echo "dev-stack: --binaries needs the directory that holds the stack's binaries" >&2
        exit 2
      fi
      shift
      ;;
    --build-only)
      if [ "$#" -lt 2 ] || [ -z "$2" ]; then
        echo "dev-stack: --build-only needs the directory to build the stack's binaries in" >&2
        exit 2
      fi
      BUILD_ONLY="$2"
      shift 2
      ;;
    --project-access)
      PROJECT_ACCESS=true
      shift
      ;;
    --approve)
      APPROVE=true
      shift
      ;;
    --approve-allow-all)
      APPROVE_ALLOW_ALL=true
      shift
      ;;
    --broker-bin | --dispatch-bin)
      if [ "$#" -lt 2 ] || [ ! -f "$2" ] || [ ! -x "$2" ]; then
        echo "dev-stack: $1 needs an executable file" >&2
        exit 2
      fi
      if [ "$1" = --broker-bin ]; then BROKER_BIN_OPTION="$2"; else DISPATCH_BIN_OPTION="$2"; fi
      shift 2
      ;;
    --person-signin)
      if [ "$#" -lt 2 ] || [ ! -f "$2" ] || [ ! -r "$2" ]; then
        echo "dev-stack: --person-signin needs the readable JSON file that start-issuer.sh printed" >&2
        exit 2
      fi
      PERSON_SIGNIN_FILE="$2"
      shift 2
      ;;
    --help | -h)
      usage
      exit 0
      ;;
    *)
      echo "dev-stack: unexpected argument $1" >&2
      usage >&2
      exit 2
      ;;
  esac
done

if [ "$CALLOUT" = true ] && [ "$PROJECT_ACCESS" = true ]; then
  echo "dev-stack: --callout and --project-access cannot run together: the airlock proxy's front points at the first broker's proxy alone, and --callout starts two" >&2
  exit 2
fi
if [ "$APPROVE" = true ] && { [ "$CALLOUT" = true ] || [ "$PROJECT_ACCESS" = true ]; }; then
  echo "dev-stack: --approve runs alone of --callout and --project-access: each takes the broker's proxy port" >&2
  exit 2
fi
if [ "$APPROVE_ALLOW_ALL" = true ] && [ "$APPROVE" != true ]; then
  echo "dev-stack: --approve-allow-all opens the allow list of --approve's block, so it needs --approve" >&2
  exit 2
fi
if [ "$WITH_DISPATCH" = false ]; then
  if [ "$CALLOUT" != true ]; then
    echo "dev-stack: --without-dispatch requires --callout" >&2
    exit 2
  fi
  if [ -n "$DISPATCH_BIN_OPTION" ]; then
    echo "dev-stack: --dispatch-bin cannot be used with --without-dispatch" >&2
    exit 2
  fi
fi
if [ -n "$PERSON_SIGNIN_FILE" ]; then
  if [ "$APPROVE" = true ] || [ "$WITH_DISPATCH" = false ]; then
    echo "dev-stack: --person-signin signs people in to this run's Dispatch on http://127.0.0.1, so it runs without --approve and --without-dispatch" >&2
    exit 2
  fi
  if ! jq -e '[.issuer, .client_id, .client_secret_file, .group] | all(type == "string" and length > 0)' \
    "$PERSON_SIGNIN_FILE" >/dev/null 2>&1; then
    echo "dev-stack: $PERSON_SIGNIN_FILE names no issuer, client_id, client_secret_file and group" >&2
    exit 2
  fi
  if [ ! -r "$(jq -r .client_secret_file "$PERSON_SIGNIN_FILE")" ]; then
    echo "dev-stack: the client_secret_file that $PERSON_SIGNIN_FILE names cannot be read" >&2
    exit 2
  fi
fi

for bound in DEV_STACK_STOP_GRACE_SECONDS DEV_STACK_READINESS_REQUEST_SECONDS; do
  if [[ -v $bound ]] && ! [[ ${!bound} =~ ^[1-9][0-9]{0,3}$ ]]; then
    echo "dev-stack: $bound must be a whole number of seconds from 1 to 9999, not '${!bound}'" >&2
    exit 2
  fi
done
READINESS_REQUEST_SECONDS="${DEV_STACK_READINESS_REQUEST_SECONDS:-$DEFAULT_READINESS_REQUEST_SECONDS}"

STACK_ENTRIES=(broker=./cmd/cipherd dev-oidc-issuer=./cmd/dev-oidc-issuer)
if [ "$WITH_DISPATCH" = true ]; then
  STACK_ENTRIES+=(dispatch=./cmd/dispatch)
fi
STACK_ENTRIES+=(listener=./cmd/listener agent-secrets=./cmd/cipher agent-secrets-helper=./cmd/cipher-helper
  natsd=./internal/testnats/cmd/natsd natsprobe=./cmd/natsprobe
  fixturebuckets=./internal/testnats/cmd/fixturebuckets)
if [ "$PROJECT_ACCESS" = true ]; then
  STACK_ENTRIES+=(dev-airlock-stands=./cmd/dev-proxy-stands)
fi
STACK_PACKAGES=()
STACK_SERVER_PACKAGES=()
STACK_BINARIES=()
for stack_entry in "${STACK_ENTRIES[@]}"; do
  STACK_BINARIES+=("${stack_entry%%=*}")
  case "${stack_entry%%=*}" in
    natsd | fixturebuckets) STACK_SERVER_PACKAGES+=("${stack_entry#*=}") ;;
    *) STACK_PACKAGES+=("${stack_entry#*=}") ;;
  esac
done

build_binaries() {
  local out="$1" stack_entry built
  echo "dev-stack: building ${STACK_BINARIES[*]}..." >&2
  (
    cd "$ENVOY_DIR"
    GOTOOLCHAIN=auto go build -o "$out/" "${STACK_PACKAGES[@]}"
    GOTOOLCHAIN=auto go build $(scripts/nats-server-stamp.sh) -o "$out/" "${STACK_SERVER_PACKAGES[@]}"
  )
  for stack_entry in "${STACK_ENTRIES[@]}"; do
    built="${stack_entry#*=}"
    built="${built##*/}"
    [ "$built" = "${stack_entry%%=*}" ] || mv "$out/$built" "$out/${stack_entry%%=*}"
  done
}
if [ -n "$BUILD_ONLY" ]; then
  mkdir -p "$BUILD_ONLY"
  build_binaries "$(cd "$BUILD_ONLY" && pwd)"
  exit 0
fi

ADMIN_URL="${DATABASE_URL_OPTION:-${LEGION_TEST_PG_DSN:-${DATABASE_URL:-}}}"
if [ -z "$ADMIN_URL" ]; then
  cat >&2 <<'EOF'
dev-stack: no Postgres server to create this run's databases on. Name one with --database-url, or
set LEGION_TEST_PG_DSN (a Legion pod already has it) or DATABASE_URL, as
postgres://<user>@<host>:<port>/<database> naming a login that may create and drop databases. On a
box with Docker, scripts/dev-postgres.sh starts the shared dispatch-pg container and its server is
postgres://postgres:dispatch@127.0.0.1:55432/postgres?sslmode=disable.
EOF
  exit 2
fi
unset PGHOSTADDR PGSERVICE PGSERVICEFILE
url_inputs="--database-url, LEGION_TEST_PG_DSN or DATABASE_URL"
db_host=''
require_loopback_env db_host ADMIN_URL "this run creates and drops databases there" --reject-sslpassword ||
  { printf 'dev-stack: %s: %s\n' "$url_inputs" "${db_host#ADMIN_URL }" >&2; exit 2; }
if ! [[ "$ADMIN_URL" =~ ^(postgres(ql)?://[^/?]+)/[^/?]*(\?.*)?$ ]]; then
  echo "dev-stack: $url_inputs: must be postgres://<user>@<host>:<port>/<database>" >&2
  exit 2
fi
POSTGRES_SERVER="${BASH_REMATCH[1]}"
POSTGRES_QUERY="${BASH_REMATCH[3]:-}"

if [ -n "$BINARIES_OPTION" ]; then
  unusable=()
  for binary in "${STACK_BINARIES[@]}"; do
    file="$BINARIES_OPTION/$binary"
    if [ ! -e "$file" ]; then
      unusable+=("  $file: missing")
    elif [ ! -f "$file" ] || [ ! -x "$file" ]; then
      unusable+=("  $file: not an executable file")
    fi
  done
  if [ "${#unusable[@]}" -gt 0 ]; then
    echo "dev-stack: refused: --binaries $BINARIES_OPTION does not hold the ${#STACK_BINARIES[@]} binaries this stack runs (${STACK_BINARIES[*]}), each an executable file:" >&2
    printf '%s\n' "${unusable[@]}" >&2
    exit 2
  fi
fi

required_tools=(psql curl jq python3)
if [ -z "$BINARIES_OPTION" ]; then
  required_tools=(go "${required_tools[@]}")
fi
if [ "$PROJECT_ACCESS" = true ]; then
  required_tools+=(docker)
fi
if [ "$APPROVE" = true ]; then
  required_tools+=(openssl)
fi
for tool in "${required_tools[@]}"; do
  command -v "$tool" >/dev/null || {
    echo "dev-stack: $tool is required on PATH" >&2
    exit 1
  }
done
PYTHON3_BIN="$(host_tool python3)" || exit 1

WORK_DIR="$(mktemp -d "${TMPDIR:-/tmp}/dev-stack.XXXXXX")"
RUN_SUFFIX="$(printf '%s' "${WORK_DIR##*.}" | tr '[:upper:]' '[:lower:]')"
BIN_DIR="$WORK_DIR/bin"
LOG_DIR="${DEV_STACK_LOG_DIR:-$WORK_DIR/logs}"
mkdir -p "$BIN_DIR" "$LOG_DIR" "$WORK_DIR/keys" "$WORK_DIR/dispatch-home"

ISSUER_LOG="$LOG_DIR/dev-oidc-issuer.log"
BROKER_LOG="$LOG_DIR/broker.log"
NATS_LOG="$LOG_DIR/natsd.log"
NATS_BUCKETS_LOG="$LOG_DIR/natsd-buckets.log"
FIXTUREBUCKETS_LOG="$LOG_DIR/fixturebuckets.log"
LISTENER_LOG="$LOG_DIR/listener.log"
DISPATCH_LOG="$LOG_DIR/dispatch.log"
KEEPER_LOG="$LOG_DIR/dispatch-port-keeper.log"
KEEPER_SOCKET="$WORK_DIR/dispatch-port.sock"
KEEPER_PORT_FILE="$WORK_DIR/dispatch-port"
LISTENER_KEEPER_LOG="$LOG_DIR/listener-port-keeper.log"
LISTENER_KEEPER_SOCKET="$WORK_DIR/listener-port.sock"
LISTENER_KEEPER_PORT_FILE="$WORK_DIR/listener-port"

BROKER_AUDIENCE="legion-broker-pod"
EXCHANGE_AUDIENCE="legion-broker-exchange"
API_ACCOUNT="system:serviceaccount:example-ns:example-dispatch"
LISTENER_ACCOUNT="system:serviceaccount:example-ns:example-listener"
EXCHANGE_ACCOUNT="system:serviceaccount:example-ns:example-worker"
REGISTRAR_ACCOUNT="system:serviceaccount:example-ns:example-daemon"
EXCHANGE_PROJECT="EXAMPLE"
EXCHANGE_SESSION="example-worker-session"
ACCOUNT_TOKEN_FILE="$WORK_DIR/account-token"
LISTENER_TOKEN_FILE="$WORK_DIR/listener-token"
EXCHANGE_TOKEN_FILE="$WORK_DIR/exchange-token"
REGISTRAR_TOKEN_FILE="$WORK_DIR/registrar-token"
POD_TOKEN_FILE="$WORK_DIR/pod-token"
LISTENER_AUDIENCE="legion-envoy-listener"
DISPATCH_LISTENER_TOKEN_FILE="$WORK_DIR/dispatch-listener-token"
APPROVER_LOGIN="ada@example.com"
OPERATOR_FILE="$WORK_DIR/operator"
MEMORY_SECRETS_FILE="$WORK_DIR/memory-secrets.json"
# shellcheck source=lib/project-access-stack.sh
. "$SCRIPT_DIR/lib/project-access-stack.sh"
# shellcheck source=lib/approve-stack.sh
. "$SCRIPT_DIR/lib/approve-stack.sh"
SECRETS_PREFIX="example/agent-secrets/"
SIGNIN_CLIENT_ID="dev-stack-broker"
SIGNIN_SECRET_FILE="$WORK_DIR/signin-client-secret"
SIGNIN_DOMAIN="${APPROVER_LOGIN#*@}"
DEVICE_CLIENT_ID="dev-stack-device"
DEVICE_SECRET_FILE="$WORK_DIR/device-client-secret"
MACHINE_CLIENT_ID="dev-stack-machine"
MACHINE_SECRET_FILE="$WORK_DIR/machine-client-secret"
FLEET_SERVICE="example-fleet"
FLEET_ACCOUNT="example-fleet@example-project.iam.gserviceaccount.com"
PERSON_FLEET_SERVICE="example-controller"
PERSON_FLEET_ACCOUNT="example-controller@example-project.iam.gserviceaccount.com"
METADATA_SCRIPT="$WORK_DIR/dev-metadata.py"

BOX2_DIR="$WORK_DIR/box-two"
BOX2_HOME="$BOX2_DIR/home"
BOX2_RUNTIME_DIR="$BOX2_DIR/run"
BOX2_STATE_DIR="$BOX2_DIR/state"
BOX2_KEY_DIR="$BOX2_DIR/keys"
BOX2_SIGNIN_DIR="$BOX2_DIR/signins"
BOX2_MACHINE_FILE="$BOX2_DIR/machine.json"
BOX2_STATE_FILE="$BOX2_DIR/sessions.json"
BOX2_OPERATOR_FILE="$BOX2_DIR/operator"
BOX2_HELPER_SOCK="$BOX2_DIR/helper.sock"
BOX2_METADATA_PORT_FILE="$BOX2_DIR/metadata-port"
BOX2_METADATA_LOG="$LOG_DIR/dev-metadata-box-two.log"
BOX2_HELPER_LOG="$LOG_DIR/agent-secrets-helper-box-two.log"
BOX2_SESSION="dev-stack-box-two"

BROKER_DB="dev_stack_broker_${RUN_SUFFIX}"
DISPATCH_DB="dev_stack_dispatch_${RUN_SUFFIX}"
BROKER_DATABASE_URL="${POSTGRES_SERVER}/${BROKER_DB}${POSTGRES_QUERY}"
DISPATCH_DATABASE_URL="${POSTGRES_SERVER}/${DISPATCH_DB}${POSTGRES_QUERY}"
# shellcheck source-path=SCRIPTDIR source=lib/callout-stack.sh
. "$SCRIPT_DIR/lib/callout-stack.sh"

server_psql() { pg_url_run "$1" psql "${@:2}"; }

admin_psql() { server_psql "$ADMIN_URL" -v ON_ERROR_STOP=1 -q "$@"; }

KEEPER_PID=""
ISSUER_PID=""
BROKER_PID=""
BROKER2_PID=""
NATS_PID=""
LISTENER_PID=""
LISTENER_KEEPER_PID=""
DISPATCH_PID=""
BROKER_DB_CREATED=false
DISPATCH_DB_CREATED=false

running_child() {
  local child stat=""
  local -a fields
  for child in $(jobs -rp); do
    [ "$child" = "$1" ] || continue
    if [ -d /proc/self ]; then
      { IFS= read -r -d '' stat <"/proc/$1/stat"; } 2>/dev/null || :
      [ -n "$stat" ] || return 1
      read -r -a fields <<<"${stat##*) }"
      [ "${fields[1]}" = "$$" ] && return 0
      return 1
    fi
    [ "$(ps -o ppid= -p "$1" 2>/dev/null | tr -d ' ')" = "$$" ] && return 0
    return 1
  done
  return 1
}

stop_bounded() {
  local name="$1" pid="$2" grace="${DEV_STACK_STOP_GRACE_SECONDS:-$DEFAULT_STOP_GRACE_SECONDS}"
  local termed deadline waited
  local naps=(0.02 0.03 0.05) nap=0
  if [ -z "$pid" ] || ! running_child "$pid"; then
    return 0
  fi
  kill "$pid" 2>/dev/null
  termed=${EPOCHREALTIME//[!0-9]/}
  deadline=$((termed + grace * 1000000))
  while running_child "$pid" && ((${EPOCHREALTIME//[!0-9]/} < deadline)); do
    sleep "${naps[nap]:-0.1}"
    nap=$((nap + 1))
  done
  if running_child "$pid"; then
    waited=$((${EPOCHREALTIME//[!0-9]/} - termed))
    printf 'dev-stack: %s (pid %s) did not stop within %s s of its SIGTERM; killing it %d.%03d s after it\n' \
      "$name" "$pid" "$grace" $((waited / 1000000)) $((waited % 1000000 / 1000)) >&2
    kill -KILL "$pid" 2>/dev/null
  fi
  wait "$pid" 2>/dev/null
}

cleanup_running=false
cleanup() {
  local rc="$1"
  if [ "$cleanup_running" = true ]; then
    return 0
  fi
  cleanup_running=true
  trap - EXIT
  trap '' HUP INT TERM PIPE
  set +e
  stop_bounded dispatch "$DISPATCH_PID"
  stop_bounded listener "$LISTENER_PID"
  stop_bounded 'the listener port keeper' "$LISTENER_KEEPER_PID"
  stop_bounded 'the second broker' "$BROKER2_PID"
  stop_bounded broker "$BROKER_PID"
  stop_bounded "the airlock proxy's front" "${AIRLOCK_FRONT_PID:-}"
  stop_bounded natsd "$NATS_PID"
  stop_bounded dev-oidc-issuer "$ISSUER_PID"
  stop_bounded 'the Dispatch port keeper' "$KEEPER_PID"
  if [ -n "${AIRLOCK_STANDS_CONTAINER:-}" ]; then
    airlock_stands_stop
  fi
  if [ "$BROKER_DB_CREATED" = true ]; then
    admin_psql -c "drop database if exists ${BROKER_DB} with (force);" >/dev/null 2>&1
    echo "dev-stack: dropped this run's broker database $BROKER_DB" >&2
  fi
  if [ "$DISPATCH_DB_CREATED" = true ]; then
    admin_psql -c "drop database if exists ${DISPATCH_DB} with (force);" >/dev/null 2>&1
    echo "dev-stack: dropped this run's Dispatch database $DISPATCH_DB" >&2
  fi
  echo "dev-stack: stopped; logs kept in $LOG_DIR" >&2
  exit "$rc"
}
trap 'cleanup "$?"' EXIT
trap 'cleanup 130' INT
trap 'cleanup 143' TERM
if [ "$(trap -p INT)" = "trap -- '' SIGINT" ]; then
  echo "dev-stack: SIGINT was ignored when this run started, so Ctrl-C cannot stop it; stop it with TERM" >&2
fi
RESTARTS=""
trap 'RESTARTS="$RESTARTS natsd"' USR1
trap 'RESTARTS="$RESTARTS listener"' USR2

echo "dev-stack: workdir $WORK_DIR" >&2

admin_psql -c "create database ${BROKER_DB};"
BROKER_DB_CREATED=true
database_urls=("$BROKER_DATABASE_URL")
databases="$BROKER_DB"
if [ "$WITH_DISPATCH" = true ]; then
  admin_psql -c "create database ${DISPATCH_DB};"
  DISPATCH_DB_CREATED=true
  database_urls+=("$DISPATCH_DATABASE_URL")
  databases="$BROKER_DB and $DISPATCH_DB"
fi
echo "dev-stack: created databases $databases" >&2

for url in "${database_urls[@]}"; do
  want="${url%%\?*}"
  want="${want##*/}"
  connected="$(server_psql "$url" -v ON_ERROR_STOP=1 -Atqc 'select current_database()')"
  if [ "$connected" != "$want" ]; then
    echo "dev-stack: refused: a database URL of this run connects to '$connected', not $want; drop any dbname= from the Postgres URL's query string" >&2
    exit 1
  fi
done
DISPLAY_SERVER="$(pg_url_without_password "$POSTGRES_SERVER")"

if [ -n "$BINARIES_OPTION" ]; then
  echo "dev-stack: copying ${STACK_BINARIES[*]} from $BINARIES_OPTION..." >&2
  for binary in "${STACK_BINARIES[@]}"; do
    cp "$BINARIES_OPTION/$binary" "$BIN_DIR/$binary"
  done
else
  build_binaries "$BIN_DIR"
fi
if [ -n "$BROKER_BIN_OPTION" ]; then
  echo "dev-stack: running $BROKER_BIN_OPTION as the broker" >&2
  cp "$BROKER_BIN_OPTION" "$BIN_DIR/broker"
fi
if [ -n "$DISPATCH_BIN_OPTION" ]; then
  echo "dev-stack: running $DISPATCH_BIN_OPTION as Dispatch" >&2
  cp "$DISPATCH_BIN_OPTION" "$BIN_DIR/dispatch"
fi

awaited=""
await() {
  local name="$1" pid="$2" log="$3" source="$4" what="$5"
  shift 5
  local deadline=$((SECONDS + 60))
  local naps=(0.05 0.1 0.2) nap=0
  awaited=""
  while ((SECONDS < deadline)); do
    awaited="$("$@" "$source" 2>/dev/null || true)"
    if [ -n "$awaited" ]; then
      return 0
    fi
    if ! kill -0 "$pid" 2>/dev/null; then
      echo "dev-stack: $name exited during startup" >&2
      cat "$log" >&2 || true
      return 1
    fi
    sleep "${naps[nap]:-0.25}"
    nap=$((nap + 1))
  done
  echo "dev-stack: $name did not report $what within 60s" >&2
  cat "$log" >&2 || true
  return 1
}

answered_at() { curl -sf --max-time "$READINESS_REQUEST_SECONDS" "$1" >/dev/null && echo answered; }

issuer_url_in() { grep -o 'issuer listening url=[^ ]*' "$1" | head -n1 | cut -d= -f2-; }
broker_addr_in() { jq -Rnr '[inputs | fromjson? | objects | select(.message == "broker listening") | .addr][0] // empty' "$1"; }
nats_address_in() {
  grep -q 'Server is ready' "$1" || return 1
  sed -n 's/.*Listening for client connections on \([^ ]*:[0-9][0-9]*\)$/\1/p' "$1" | head -n1
}
listener_addr_in() { jq -Rnr '[inputs | fromjson? | objects | select(.msg == "envoy-listener listening") | .addr][0] // empty' "$1"; }
dispatch_addr_in() {
  jq -Rnr "$entry_fields"'[inputs | line_fields | select(.message == "dispatch: listening") | .addr | strings][0] // empty' "$1"
}
kept_port_in() { grep -o '^[0-9][0-9]*$' "$1" | head -n1; }

dispatch_broker_env=()
if [ "$WITH_DISPATCH" = true ]; then
  entry_fields=$(<"$REPO_ROOT/packages/dispatch/e2e/acceptance/dispatch-lines.jq")
  echo "dev-stack: holding a port for Dispatch..." >&2
  python3 "$HELD_PORT" keep --host 127.0.0.1 --port-file "$KEEPER_PORT_FILE" --socket "$KEEPER_SOCKET" \
    >"$KEEPER_LOG" 2>&1 &
  KEEPER_PID=$!
  await 'the Dispatch port keeper' "$KEEPER_PID" "$KEEPER_LOG" "$KEEPER_PORT_FILE" 'the port it holds' kept_port_in
  DISPATCH_PORT="$awaited"
  DISPATCH_URL="http://127.0.0.1:${DISPATCH_PORT}"
  approve_dispatch_setup
  if [ -n "$PERSON_SIGNIN_FILE" ]; then
    DISPATCH_SIGNIN_SETTINGS=(
      DISPATCH_SIGNIN_ISSUER="$(jq -r .issuer "$PERSON_SIGNIN_FILE")"
      DISPATCH_SIGNIN_CLIENT_ID="$(jq -r .client_id "$PERSON_SIGNIN_FILE")"
      DISPATCH_SIGNIN_CLIENT_SECRET="$(<"$(jq -r .client_secret_file "$PERSON_SIGNIN_FILE")")"
      DISPATCH_SIGNIN_GROUP="$(jq -r .group "$PERSON_SIGNIN_FILE")"
      DISPATCH_INSECURE_COOKIE=1
    )
  fi
  dispatch_broker_env=(BROKER_MACHINE_LOGIN_URL="$DISPATCH_URL/credentials/machine" BROKER_DISPATCH_SIGNIN=on)
fi

(umask 077 && od -An -N32 -tx1 /dev/urandom | tr -d ' \n' >"$SIGNIN_SECRET_FILE")
(umask 077 && od -An -N32 -tx1 /dev/urandom | tr -d ' \n' >"$DEVICE_SECRET_FILE")
(umask 077 && od -An -N32 -tx1 /dev/urandom | tr -d ' \n' >"$MACHINE_SECRET_FILE")
echo "dev-stack: starting dev-oidc-issuer..." >&2
: >"$ISSUER_LOG"
env -i PATH="$PATH" "$BIN_DIR/dev-oidc-issuer" "${callout_issuer_args[@]}" \
  --token "$BROKER_AUDIENCE=$API_ACCOUNT=$ACCOUNT_TOKEN_FILE" \
  --token "$BROKER_AUDIENCE=$LISTENER_ACCOUNT=$LISTENER_TOKEN_FILE" \
  --token "$EXCHANGE_AUDIENCE=$EXCHANGE_ACCOUNT=$EXCHANGE_TOKEN_FILE" \
  --token "$BROKER_AUDIENCE=$EXCHANGE_ACCOUNT=$POD_TOKEN_FILE" \
  --token "$BROKER_AUDIENCE=$REGISTRAR_ACCOUNT=$REGISTRAR_TOKEN_FILE" \
  --token "$EXCHANGE_AUDIENCE=$PRIV_ACCOUNT=$PRIV_EXCHANGE_TOKEN_FILE" \
  --token "$BROKER_AUDIENCE=$PRIV_ACCOUNT=$PRIV_POD_TOKEN_FILE" \
  --token "$DISPATCH_AUDIENCE=$BROKER_ACCESS_ACCOUNT=$BROKER_ACCESS_TOKEN_FILE" \
  --token "$LISTENER_AUDIENCE=$API_ACCOUNT=$DISPATCH_LISTENER_TOKEN_FILE" \
  --code-flow "$SIGNIN_CLIENT_ID=$SIGNIN_SECRET_FILE=http://127.0.0.1/signin/callback" \
  --device-flow "$DEVICE_CLIENT_ID=$DEVICE_SECRET_FILE" \
  --device-flow "$MACHINE_CLIENT_ID=$MACHINE_SECRET_FILE" \
  --sign-in-as "$APPROVER_LOGIN" \
  >"$ISSUER_LOG" 2>&1 &
ISSUER_PID=$!
await dev-oidc-issuer "$ISSUER_PID" "$ISSUER_LOG" "$ISSUER_LOG" 'its URL' issuer_url_in
ISSUER_URL="$awaited"
echo "dev-stack: dev-oidc-issuer $ISSUER_URL" >&2

NATS_HOST=""
start_natsd() {
  local natsd_args=("${callout_natsd_args[@]}") address_args=(-claim-for "$$")
  [ "$CALLOUT" = false ] || natsd_args+=(-m "$2" -callout-wss-port "$3")
  [ -z "$NATS_HOST" ] || address_args=(-a "$NATS_HOST")
  : >"$NATS_LOG"
  env -i PATH="$PATH" TZ=UTC "$BIN_DIR/natsd" "${address_args[@]}" -p "$1" -store_dir "$WORK_DIR/nats-store" \
    "${natsd_args[@]}" >"$NATS_LOG" 2>&1 &
  NATS_PID=$!
  await natsd "$NATS_PID" "$NATS_LOG" "$NATS_LOG" 'its client address' nats_address_in
  NATS_HOST="${awaited%:*}"
  NATS_PORT="${awaited##*:}"
}
provision_buckets() {
  local -a private_args=()
  if [ "$PRIVATE_PROJECTS_BUCKET" = true ]; then
    if [ "$WITH_DISPATCH" = true ]; then
      private_args=(-private-projects)
    else
      private_args=(-private-projects-synced)
    fi
  fi
  if ! env -i PATH="$PATH" "$BIN_DIR/fixturebuckets" -url "$1" -ci-evidence "${private_args[@]}" >"$FIXTUREBUCKETS_LOG" 2>&1; then
    echo "dev-stack: fixturebuckets could not provision $1; see $FIXTUREBUCKETS_LOG" >&2
    exit 1
  fi
}
echo "dev-stack: starting natsd..." >&2
if [ "$CALLOUT" = true ]; then
  : >"$NATS_BUCKETS_LOG"
  env -i PATH="$PATH" "$BIN_DIR/natsd" -claim-for "$$" -p -1 -store_dir "$WORK_DIR/nats-store" >"$NATS_BUCKETS_LOG" 2>&1 &
  NATS_PID=$!
  await natsd "$NATS_PID" "$NATS_BUCKETS_LOG" "$NATS_BUCKETS_LOG" 'its client address' nats_address_in
  NATS_HOST="${awaited%:*}"
  provision_buckets "nats://$awaited"
  stop_bounded natsd "$NATS_PID"
fi
start_natsd -1 -1 -1
NATS_URL="nats://$NATS_HOST:$NATS_PORT"
echo "dev-stack: natsd $NATS_URL" >&2
callout_after_natsd
if [ "$CALLOUT" != true ]; then
  provision_buckets "$NATS_URL"
fi

cat >"$MEMORY_SECRETS_FILE" <<EOF
{"secrets": [
  {"name": "${SECRETS_PREFIX}demo-read-token",
   "tags": {"owner": "${APPROVER_LOGIN}", "tier": "agent"}, "value": "demo-read-token-value"},
  {"name": "${SECRETS_PREFIX}demo-api-key",
   "tags": {"owner": "${APPROVER_LOGIN}", "tier": "human"}, "value": "demo-api-key-value"},
  {"name": "${SECRETS_PREFIX}fleet-token",
   "tags": {"owner": "${FLEET_SERVICE}", "tier": "agent"}, "value": "fleet-token-value"}
]}
EOF
chmod 600 "$MEMORY_SECRETS_FILE"
echo "$APPROVER_LOGIN" >"$OPERATOR_FILE"
project_access_broker_setup
approve_broker_setup
started_pid=""
start_with_only() {
  local log="$1"
  shift
  (exec_with_env "$@") >"$log" 2>&1 &
  started_pid=$!
}
start_broker() {
  : >"$1"
  start_with_only "$1" PATH="$PATH" \
    BROKER_DATABASE_URL="$BROKER_POOL_DATABASE_URL" \
    BROKER_ACCESS_TOKEN_SECONDS="${BROKER_ACCESS_TOKEN_SECONDS:-540}" \
    BROKER_LISTEN_ADDR="127.0.0.1:0" \
    BROKER_PUBLIC_URL="http://127.0.0.1:0" \
    BROKER_METRICS_LISTEN_ADDR="127.0.0.1:0" \
    "${dispatch_broker_env[@]}" \
    BROKER_SECRETS_PREFIX="$SECRETS_PREFIX" \
    BROKER_SECRETS_STORE="memory" \
    BROKER_MEMORY_SECRETS_FILE="$MEMORY_SECRETS_FILE" \
    BROKER_DRAIN_SECONDS=0 \
    BROKER_K8S_OIDC_ISSUER="$ISSUER_URL" \
    BROKER_K8S_OIDC_AUDIENCE="$BROKER_AUDIENCE" \
    BROKER_API_ACCOUNTS="dispatch=$API_ACCOUNT listener=$LISTENER_ACCOUNT" \
    BROKER_SIGNIN_ISSUER="$ISSUER_URL" \
    BROKER_SIGNIN_CLIENT_ID="$SIGNIN_CLIENT_ID" \
    BROKER_SIGNIN_CLIENT_SECRET_FILE="$SIGNIN_SECRET_FILE" \
    BROKER_SIGNIN_DOMAIN="$SIGNIN_DOMAIN" \
    BROKER_EXCHANGE_K8S_AUDIENCE="$EXCHANGE_AUDIENCE" \
    BROKER_EXCHANGE_ACCOUNTS="$EXCHANGE_ACCOUNT=$EXCHANGE_PROJECT=$APPROVER_LOGIN $PRIV_ACCOUNT=$PRIV_PROJECT=$PRIV_OWNER=$PRIV_SESSION" \
    BROKER_GOOGLE_OIDC_ISSUER="$ISSUER_URL" \
    BROKER_GOOGLE_OIDC_AUDIENCE="$MACHINE_CLIENT_ID" \
    BROKER_VM_SERVICES="$FLEET_SERVICE=$FLEET_ACCOUNT $PERSON_FLEET_SERVICE=$PERSON_FLEET_ACCOUNT" \
    BROKER_VM_EXCHANGE_ACCOUNTS="$PERSON_FLEET_ACCOUNT=$EXCHANGE_PROJECT=$APPROVER_LOGIN" \
    BROKER_SIGNIN_DEVICE_AUDIENCE="$DEVICE_CLIENT_ID" \
    BROKER_SERVICE_LOGINS="legion-daemon=$REGISTRAR_ACCOUNT $PRIV_SERVICE=$PRIV_ACCOUNT" \
    BROKER_POD_REGISTRARS="$REGISTRAR_ACCOUNT=$EXCHANGE_ACCOUNT" \
    "${PROJECT_ACCESS_ENV[@]}" \
    "${AIRLOCK_ENV[@]}" \
    "${APPROVE_ENV[@]}" \
    "${callout_broker_env[@]}" \
    -- "$BIN_DIR/broker"
}
echo "dev-stack: starting broker..." >&2
start_broker "$BROKER_LOG"
BROKER_PID=$started_pid
await broker "$BROKER_PID" "$BROKER_LOG" "$BROKER_LOG" 'its bound address' broker_addr_in
BROKER_URL="http://$awaited"
await broker "$BROKER_PID" "$BROKER_LOG" "$BROKER_URL/healthz" 'its health check answering' answered_at
echo "dev-stack: broker $BROKER_URL" >&2
project_access_proxy_check
approve_proxy_check
callout_after_first_broker

registration=$(printf '{"pod_token": "%s", "session": "%s"}' "$(cat "$POD_TOKEN_FILE")" "$EXCHANGE_SESSION")
if ! curl -sf -X POST "$BROKER_URL/v1/oauth/exchange/pod-sessions" \
  -H @<(printf 'Authorization: Bearer %s' "$(cat "$REGISTRAR_TOKEN_FILE")") \
  -H 'Content-Type: application/json' \
  --data @- <<<"$registration" >/dev/null; then
  echo "dev-stack: registering the exchange pod for $EXCHANGE_SESSION failed" >&2
  exit 1
fi

echo "dev-stack: holding a port for the listener..." >&2
python3 "$HELD_PORT" keep --host 127.0.0.1 --port-file "$LISTENER_KEEPER_PORT_FILE" \
  --socket "$LISTENER_KEEPER_SOCKET" >"$LISTENER_KEEPER_LOG" 2>&1 &
LISTENER_KEEPER_PID=$!
await 'the listener port keeper' "$LISTENER_KEEPER_PID" "$LISTENER_KEEPER_LOG" \
  "$LISTENER_KEEPER_PORT_FILE" 'the port it holds' kept_port_in
LISTENER_API_TOKEN="$(od -An -N24 -tx1 /dev/urandom | tr -d ' \n')"
start_listener() {
  local -a listener_settings=(PATH="$PATH"
    ENVOY_LISTEN_HOST=127.0.0.1
    ENVOY_API_TOKEN="$LISTENER_API_TOKEN"
    ENVOY_OIDC_ISSUER="$ISSUER_URL"
    ENVOY_OIDC_AUDIENCE="$LISTENER_AUDIENCE"
    ENVOY_DISPATCH_PRINCIPAL="$API_ACCOUNT"
    ENVOY_MACHINE_ID="$LISTENER_MACHINE_ID"
    ENVOY_HOST_BRIDGE=127.0.0.1
    ENVOY_AGENT_SECRETS_URL="$BROKER_URL"
    ENVOY_AGENT_SECRETS_ACCOUNT_TOKEN_FILE="$LISTENER_TOKEN_FILE"
    NATS_URLS="$NATS_URL"
    "${callout_listener_env[@]}")
  local -a listener_passed=()
  local setting
  for setting in "${listener_settings[@]}"; do
    listener_passed+=(--pass "${setting%%=*}")
  done
  start_with_only "$LISTENER_LOG" "${listener_settings[@]}" -- \
    "$PYTHON3_BIN" "$HELD_PORT" exec --from "$LISTENER_KEEPER_SOCKET" --fd-env ENVOY_LISTEN_FD \
    --env 'ENVOY_PUBLIC_URL=http://127.0.0.1:{port}' "${listener_passed[@]}" -- "$BIN_DIR/listener"
  LISTENER_PID=$started_pid
  await listener "$LISTENER_PID" "$LISTENER_LOG" "$LISTENER_LOG" 'its address' listener_addr_in
  LISTENER_ADDRESS="$awaited"
  await listener "$LISTENER_PID" "$LISTENER_LOG" "http://$LISTENER_ADDRESS/readyz" \
    'its /v1 serving (/readyz answering 200)' answered_at
}
echo "dev-stack: starting listener..." >&2
start_listener
LISTENER_URL="http://$LISTENER_ADDRESS"
echo "dev-stack: listener $LISTENER_URL" >&2

dispatch_exports=""
if [ "$WITH_DISPATCH" = true ]; then
  DISPATCH_TOKEN_VALUE="$(od -An -N24 -tx1 /dev/urandom | tr -d ' \n')"
  project_access_dispatch_env
  echo "dev-stack: starting dispatch at $DISPATCH_URL..." >&2
  : >"$DISPATCH_LOG"
  dispatch_settings=(PATH="$PATH"
    HOME="$WORK_DIR/dispatch-home"
    XDG_CONFIG_HOME="$WORK_DIR/dispatch-home/config"
    XDG_DATA_HOME="$WORK_DIR/dispatch-home/data"
    XDG_CACHE_HOME="$WORK_DIR/dispatch-home/cache"
    DATABASE_URL="$DISPATCH_DATABASE_URL"
    DISPATCH_LISTEN_FD=3
    DISPATCH_LISTEN_HOST=127.0.0.1
    DISPATCH_SERVER_URL="$DISPATCH_SERVER_URL_SETTING"
    DISPATCH_IDENTITY=cookie
    "${DISPATCH_SIGNIN_SETTINGS[@]}"
    DISPATCH_AGENT_TOKEN="$DISPATCH_TOKEN_VALUE"
    DISPATCH_AGENT_SECRETS_URL="$BROKER_URL"
    DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE="$ACCOUNT_TOKEN_FILE"
    DISPATCH_WEB_DIST="$REPO_ROOT/packages/dispatch/web/dist"
    ENVOY_URL="$LISTENER_URL"
    ENVOY_TOKEN="$LISTENER_API_TOKEN"
    ENVOY_ACCOUNT_TOKEN_FILE="$DISPATCH_LISTENER_TOKEN_FILE"
    NATS_URLS="$NATS_URL"
    ENVOY_MACHINE_ID="$DISPATCH_MACHINE_ID"
    "${DISPATCH_ACCESS_ENV[@]}"
    "${callout_dispatch_env[@]}")
  dispatch_passed=()
  for setting in "${dispatch_settings[@]}"; do
    dispatch_passed+=(--pass "${setting%%=*}")
  done
  start_with_only "$DISPATCH_LOG" "${dispatch_settings[@]}" -- \
    "$PYTHON3_BIN" "$HELD_PORT" exec --from "$KEEPER_SOCKET" --fd-env DISPATCH_LISTEN_FD "${dispatch_passed[@]}" -- "$BIN_DIR/dispatch"
  DISPATCH_PID=$started_pid
  await dispatch "$DISPATCH_PID" "$DISPATCH_LOG" "$DISPATCH_LOG" 'the address it serves on' dispatch_addr_in
  DISPATCH_URL="http://$awaited"
  await dispatch "$DISPATCH_PID" "$DISPATCH_LOG" "$DISPATCH_URL/healthz" 'a healthy /healthz' answered_at
  echo "dev-stack: dispatch $DISPATCH_URL" >&2
  dispatch_exports="
  export AGENT_SECRETS_APPROVE_URL=$DISPATCH_URL
  export DISPATCH_URL=$DISPATCH_URL
  export DISPATCH_TOKEN=$DISPATCH_TOKEN_VALUE"
fi

cat >"$METADATA_SCRIPT" <<PY
#!/usr/bin/env python3
"""A stand-in for the Compute Engine metadata server, for dev-stack.sh (which wrote this file).

It answers one path, the instance's identity token, by minting a fresh one at this run's
dev-oidc-issuer through that issuer's device grant: the machine's own claims are queued at the
issuer's loopback sign-in control and the pending code is approved at once, which is this
stack's stand-in for a person typing a code in at Google. The token is cached until it is a
quarter spent, so a renewal gets a token of its own.
"""
import http.server, json, os, socket, sys, threading, time, urllib.parse, urllib.request

ISSUER = "$ISSUER_URL"
CLIENT_ID = "$MACHINE_CLIENT_ID"
SECRET_FILE = "$MACHINE_SECRET_FILE"
# Which machine this stand-in is, and where it writes the port it listens on: the service-only
# fleet and the first box's port file by default, and whatever the caller names otherwise. Two of
# these, on two ports and two port files, is how one stack serves two boxes, so neither variable
# may be baked in: with one port file for both, the second stand-in to start would overwrite the
# first box's port with its own.
ACCOUNT = os.environ.get("DEV_STACK_METADATA_ACCOUNT") or "$FLEET_ACCOUNT"
PORT_FILE = os.environ.get("DEV_STACK_METADATA_PORT_FILE") or "$WORK_DIR/metadata-port"
IDENTITY_PATH = "/computeMetadata/v1/instance/service-accounts/default/identity"
CACHE_SECONDS = 600

lock = threading.Lock()
cached = {"token": "", "at": 0.0}

def post(url, form=None, body=None):
    if form is not None:
        data = urllib.parse.urlencode(form).encode()
        headers = {"Content-Type": "application/x-www-form-urlencoded"}
    else:
        data = json.dumps(body).encode()
        headers = {"Content-Type": "application/json"}
    request = urllib.request.Request(url, data=data, headers=headers, method="POST")
    with urllib.request.urlopen(request, timeout=10) as answer:
        raw = answer.read()
    return json.loads(raw) if raw.strip() else {}

def mint():
    secret = open(SECRET_FILE).read().strip()
    authorization = post(ISSUER + "/device_authorization",
                         form={"client_id": CLIENT_ID, "scope": "openid email"})
    post(ISSUER + "/_dev/sign-in-as",
         body={"sub": ACCOUNT, "email": ACCOUNT, "email_verified": True})
    post(ISSUER + "/_dev/approve-device-code", body={"user_code": authorization["user_code"]})
    answered = post(ISSUER + "/token", form={
        "grant_type": "urn:ietf:params:oauth:grant-type:device_code",
        "device_code": authorization["device_code"],
        "client_id": CLIENT_ID, "client_secret": secret})
    return answered["id_token"]

def identity():
    with lock:
        if cached["token"] and time.time() - cached["at"] < CACHE_SECONDS:
            return cached["token"]
        cached["token"], cached["at"] = mint(), time.time()
        return cached["token"]

class Handler(http.server.BaseHTTPRequestHandler):
    def do_GET(self):
        parsed = urllib.parse.urlparse(self.path)
        query = urllib.parse.parse_qs(parsed.query)
        if parsed.path != IDENTITY_PATH:
            return self.refuse(404, "this stand-in serves the instance identity path alone")
        if self.headers.get("Metadata-Flavor") != "Google":
            return self.refuse(403, "a metadata request carries Metadata-Flavor: Google")
        if query.get("format", [""])[0] != "full":
            return self.refuse(400, "the identity must be asked for with format=full")
        if query.get("audience", [""])[0] != CLIENT_ID:
            return self.refuse(400, "this stand-in mints for one audience: " + CLIENT_ID)
        try:
            token = identity().encode()
        except Exception as failure:  # the issuer is down, or refused this client
            return self.refuse(502, "mint an identity token at " + ISSUER + ": " + str(failure))
        self.send_response(200)
        self.send_header("Content-Type", "text/plain")
        self.send_header("Content-Length", str(len(token)))
        self.end_headers()
        self.wfile.write(token)

    def refuse(self, status, message):
        body = message.encode()
        self.send_response(status)
        self.send_header("Content-Type", "text/plain")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def log_message(self, fmt, *args):
        sys.stderr.write("dev-metadata: " + (fmt % args) + "\n")

server = http.server.ThreadingHTTPServer(("127.0.0.1", 0), Handler)
port = server.socket.getsockname()[1]
with open(PORT_FILE, "w") as handle:
    handle.write(str(port) + "\n")
sys.stderr.write("dev-metadata: listening host=127.0.0.1:%d\n" % port)
sys.stderr.flush()
server.serve_forever()
PY
chmod 700 "$METADATA_SCRIPT"

mkdir -p "$BOX2_HOME" "$BOX2_RUNTIME_DIR" "$BOX2_STATE_DIR" "$BOX2_KEY_DIR" "$BOX2_SIGNIN_DIR"
chmod 700 "$BOX2_DIR" "$BOX2_HOME" "$BOX2_RUNTIME_DIR" "$BOX2_STATE_DIR" "$BOX2_KEY_DIR" "$BOX2_SIGNIN_DIR"
echo "$APPROVER_LOGIN" >"$BOX2_OPERATOR_FILE"

cat <<EOF

dev-stack: ready.

  export PATH=$(printf %q "$BIN_DIR"):\$PATH
  export AGENT_SECRETS_URL=$BROKER_URL
  export AGENT_SECRETS_ACCOUNT_TOKEN_FILE=$(printf %q "$ACCOUNT_TOKEN_FILE")
  export AGENT_SECRETS_APPROVER=$APPROVER_LOGIN$dispatch_exports
  export AGENT_SECRETS_HELPER_SOCK=$(printf %q "$WORK_DIR/helper.sock")
  export AGENT_SECRETS_OPERATOR_FILE=$(printf %q "$OPERATOR_FILE")
  export AGENT_SECRETS_MACHINE_FILE=$(printf %q "$WORK_DIR/machine.json")
  export AGENT_SECRETS_STATE_FILE=$(printf %q "$WORK_DIR/sessions.json")
  export AGENT_SECRETS_KEY_DIR=$(printf %q "$WORK_DIR/keys")
  export ENVOY_URL=$LISTENER_URL
  export ENVOY_TOKEN=$LISTENER_API_TOKEN
  export NATS_URLS=$NATS_URL
  export DEV_STACK_DIR=$(printf %q "$WORK_DIR")
  export DEV_STACK_PID=$$
  export DEV_STACK_ISSUER_URL=$ISSUER_URL
  export DEV_STACK_EXCHANGE_TOKEN_FILE=$(printf %q "$EXCHANGE_TOKEN_FILE")
  export DEV_STACK_POD_TOKEN_FILE=$(printf %q "$POD_TOKEN_FILE")
  export DEV_STACK_REGISTRAR_TOKEN_FILE=$(printf %q "$REGISTRAR_TOKEN_FILE")
  export DEV_STACK_LISTENER_TOKEN_FILE=$(printf %q "$LISTENER_TOKEN_FILE")
  export DEV_STACK_MACHINE_ACCOUNT=$FLEET_ACCOUNT
  export DEV_STACK_PERSON_MACHINE_ACCOUNT=$PERSON_FLEET_ACCOUNT
  export DEV_STACK_METADATA_SCRIPT=$(printf %q "$METADATA_SCRIPT")$callout_exports
$(project_access_exports)
$(approve_exports)
EOF
if [ "$WITH_DISPATCH" = true ]; then
  dispatch_signin_at="$DISPATCH_URL/auth/_dev/signin?login=$APPROVER_LOGIN"
  if [ -n "$PERSON_SIGNIN_FILE" ]; then
    dispatch_signin_at="$DISPATCH_URL/auth/start as a person the issuer of $PERSON_SIGNIN_FILE enrolled"
  fi
  cat <<EOF

  the token clients (Go and TypeScript alike), for a session that trades this machine's identity
  or signs a person in. The exchange's answer is a Dispatch access token acting for
  $APPROVER_LOGIN on the project $EXCHANGE_PROJECT, under the session the caller names:

  export AGENT_SECRETS_MACHINE_IDENTITY=metadata
  export AGENT_SECRETS_MACHINE_AUDIENCE=$MACHINE_CLIENT_ID
  export AGENT_SECRETS_SESSION=<this process's own session name>

  Two machines, and the stand-in is whichever one you start it as. Unset, it is $FLEET_ACCOUNT,
  whose token names its service and no person: it reads that service's secrets and Dispatch
  refuses its every write. With DEV_STACK_METADATA_ACCOUNT=$PERSON_FLEET_ACCOUNT it is the fleet
  BROKER_VM_EXCHANGE_ACCOUNTS lists, whose token acts for $APPROVER_LOGIN and writes
  $EXCHANGE_PROJECT. Start one of each, on ports of their own, to drive both.
  export AGENT_SECRETS_SIGNIN_ISSUER=$ISSUER_URL
  export AGENT_SECRETS_SIGNIN_CLIENT_ID=$DEVICE_CLIENT_ID
  export AGENT_SECRETS_SIGNIN_CLIENT_SECRET_FILE=$(printf %q "$DEVICE_SECRET_FILE")

  binaries:   $BIN_DIR
  logs:       $LOG_DIR  (one per process)
  databases:  $BROKER_DB and $DISPATCH_DB on $DISPLAY_SERVER (created and dropped by this run)
  memory secrets: $MEMORY_SECRETS_FILE  (DEMO_READ_TOKEN at the agent tier and DEMO_API_KEY at the
                human tier, both owned by $APPROVER_LOGIN; FLEET_TOKEN at the agent tier, owned
                by the service $FLEET_SERVICE, which this machine's own sessions read and no
                person's session does)

  This stack has no cloud, so a machine's Google identity token comes from a stand-in for the
  Compute Engine metadata server, written for you at $METADATA_SCRIPT. Start it and point the
  client at it (it mints through dev-oidc-issuer's device grant for $FLEET_ACCOUNT):

    python3 $(printf %q "$METADATA_SCRIPT") >$(printf %q "$LOG_DIR/dev-metadata.log") 2>&1 &
    until [ -s $(printf %q "$WORK_DIR/metadata-port") ]; do sleep 0.1; done
    export GCE_METADATA_HOST=127.0.0.1:\$(cat $(printf %q "$WORK_DIR/metadata-port"))

  With that and the client's variables above, in a shell with no AGENT_SECRETS_HELPER_SOCK,
  \`agent-secrets FLEET_TOKEN -- <command>\` trades this machine's identity for a launcher
  credential, registers a key of its own under it and reads the fleet's secret; and
  \`agent-secrets login\` signs a person in, printing the code to approve with
  POST $ISSUER_URL/_dev/approve-device-code and {"user_code": "..."}, after which that person's
  session reads DEMO_READ_TOKEN as them.

  A second box, for a session that moves from one box to another. A box at the broker is a key —
  launcher_credentials_live_key allows one live launcher credential per key — so this box shares
  nothing with the box above: its own HOME, its own XDG directories, its own key directory,
  machine file, records file, sign-in store, operator file and helper socket, and a metadata
  stand-in of its own on a port of its own. Each is the variable it stands for under
  DEV_STACK_BOX2_:

  export DEV_STACK_BOX2_DIR=$(printf %q "$BOX2_DIR")
  export DEV_STACK_BOX2_HOME=$(printf %q "$BOX2_HOME")
  export DEV_STACK_BOX2_XDG_RUNTIME_DIR=$(printf %q "$BOX2_RUNTIME_DIR")
  export DEV_STACK_BOX2_XDG_STATE_HOME=$(printf %q "$BOX2_STATE_DIR")
  export DEV_STACK_BOX2_AGENT_SECRETS_KEY_DIR=$(printf %q "$BOX2_KEY_DIR")
  export DEV_STACK_BOX2_AGENT_SECRETS_MACHINE_FILE=$(printf %q "$BOX2_MACHINE_FILE")
  export DEV_STACK_BOX2_AGENT_SECRETS_STATE_FILE=$(printf %q "$BOX2_STATE_FILE")
  export DEV_STACK_BOX2_AGENT_SECRETS_SIGNIN_DIR=$(printf %q "$BOX2_SIGNIN_DIR")
  export DEV_STACK_BOX2_AGENT_SECRETS_OPERATOR_FILE=$(printf %q "$BOX2_OPERATOR_FILE")
  export DEV_STACK_BOX2_AGENT_SECRETS_HELPER_SOCK=$(printf %q "$BOX2_HELPER_SOCK")
  export DEV_STACK_BOX2_METADATA_PORT_FILE=$(printf %q "$BOX2_METADATA_PORT_FILE")
  export DEV_STACK_BOX2_SESSION=$BOX2_SESSION

  Its metadata stand-in is the one script above on a port of its own, which it takes from
  DEV_STACK_METADATA_PORT_FILE; with that variable unset a stand-in writes $WORK_DIR/metadata-port,
  the first box's, as it always has. With the block above exported, these start this box's stand-in
  and then its helper:

    DEV_STACK_METADATA_PORT_FILE=\$DEV_STACK_BOX2_METADATA_PORT_FILE \\
      DEV_STACK_METADATA_ACCOUNT=$PERSON_FLEET_ACCOUNT \\
      python3 $(printf %q "$METADATA_SCRIPT") >$(printf %q "$BOX2_METADATA_LOG") 2>&1 &
    until [ -s "\$DEV_STACK_BOX2_METADATA_PORT_FILE" ]; do sleep 0.1; done

    env HOME="\$DEV_STACK_BOX2_HOME" \\
      XDG_RUNTIME_DIR="\$DEV_STACK_BOX2_XDG_RUNTIME_DIR" \\
      XDG_STATE_HOME="\$DEV_STACK_BOX2_XDG_STATE_HOME" \\
      AGENT_SECRETS_KEY_DIR="\$DEV_STACK_BOX2_AGENT_SECRETS_KEY_DIR" \\
      AGENT_SECRETS_MACHINE_FILE="\$DEV_STACK_BOX2_AGENT_SECRETS_MACHINE_FILE" \\
      AGENT_SECRETS_STATE_FILE="\$DEV_STACK_BOX2_AGENT_SECRETS_STATE_FILE" \\
      AGENT_SECRETS_SIGNIN_DIR="\$DEV_STACK_BOX2_AGENT_SECRETS_SIGNIN_DIR" \\
      AGENT_SECRETS_OPERATOR_FILE="\$DEV_STACK_BOX2_AGENT_SECRETS_OPERATOR_FILE" \\
      AGENT_SECRETS_HELPER_SOCK="\$DEV_STACK_BOX2_AGENT_SECRETS_HELPER_SOCK" \\
      AGENT_SECRETS_URL=$BROKER_URL \\
      AGENT_SECRETS_MACHINE_IDENTITY=metadata \\
      AGENT_SECRETS_MACHINE_AUDIENCE=$MACHINE_CLIENT_ID \\
      AGENT_SECRETS_SESSION=\$DEV_STACK_BOX2_SESSION \\
      GCE_METADATA_HOST=127.0.0.1:\$(cat "\$DEV_STACK_BOX2_METADATA_PORT_FILE") \\
      $(printf %q "$BIN_DIR/agent-secrets-helper") serve >$(printf %q "$BOX2_HELPER_LOG") 2>&1 &

  That helper trades this box's identity for a launcher credential of its own, bound to the key it
  keeps under its own HOME, so the broker holds one live credential for each of the two boxes and a
  session can enrol on this one after it enrolled on the first. The same env prefix is how the
  client runs on this box: under it every agent-secrets call reads this box's key directory, its
  helper socket and its sign-in store, and none of the first box's.

  Sign in to Dispatch at $dispatch_signin_at, and approve a
  secret request on the broker's own page, $BROKER_URL/approve/<record>, which signs the same
  person in at dev-oidc-issuer with no page to fill in. The pod $EXCHANGE_ACCOUNT exchanges
  $EXCHANGE_TOKEN_FILE's token for an access token that writes $EXCHANGE_PROJECT as
  $APPROVER_LOGIN, under the session $EXCHANGE_SESSION this run registered it for.

  That access token reaches the listener too: POST \$ENVOY_URL/v1/messages/send under
  \`Authorization: DPoP <token>\` with a DPoP proof of the key it is bound to acts as
  $EXCHANGE_SESSION, and a body naming any other source_session is refused 403. The listener
  checks it at $BROKER_URL as the caller "listener".

  kill -USR1 \$DEV_STACK_PID restarts natsd on the same port and store, and kill -USR2
  \$DEV_STACK_PID the listener on the same port; each prints "dev-stack: <natsd|listener>
  restarted" once the new process serves.

  Press Ctrl-C to stop every process and drop both databases.
EOF
else
  cat <<EOF

  binaries:   $BIN_DIR
  logs:       $LOG_DIR
  database:   $databases on $DISPLAY_SERVER

  kill -USR1 \$DEV_STACK_PID restarts natsd on the same port and store, and kill -USR2
  \$DEV_STACK_PID the listener on the same port.

  Press Ctrl-C to stop every process and drop the broker database.
EOF
fi

stop_process() {
  running_child "$1" || return 0
  kill "$1" 2>/dev/null || true
  while running_child "$1"; do
    wait "$1" 2>/dev/null || true
  done
}

natsd_restarts=0
restart_natsd() {
  local old="$NATS_PID" host="$NATS_HOST" port="$NATS_PORT" monitor="${callout_monitor_url:-}" came_back
  local wss="${callout_wss_url:-}"
  monitor="${monitor##*:}"
  natsd_restarts=$((natsd_restarts + 1))
  echo "dev-stack: restarting natsd (pid $old) on $host:$port..." >&2
  stop_process "$old"
  mv "$NATS_LOG" "$NATS_LOG.$natsd_restarts"
  start_natsd "$port" "$monitor" "${wss##*:}"
  callout_after_natsd
  came_back="${callout_monitor_url:-}"
  came_back="${came_back##*:}"
  if [ "$NATS_HOST" != "$host" ] || [ "$NATS_PORT" != "$port" ] || [ "$came_back" != "$monitor" ] ||
    [ "${callout_wss_url:-}" != "$wss" ]; then
    echo "dev-stack: natsd came back on $NATS_HOST:$NATS_PORT (monitor ${came_back:-none}, WebSocket ${callout_wss_url:-none}), not $host:$port (monitor ${monitor:-none}, WebSocket ${wss:-none}) it served before the restart; stopping" >&2
    return 1
  fi
  echo "dev-stack: natsd restarted (pid $old -> $NATS_PID) $NATS_URL" >&2
}
listener_restarts=0
restart_listener() {
  local old="$LISTENER_PID"
  listener_restarts=$((listener_restarts + 1))
  echo "dev-stack: restarting the listener (pid $old) at $LISTENER_URL..." >&2
  stop_process "$old"
  mv "$LISTENER_LOG" "$LISTENER_LOG.$listener_restarts"
  start_listener
  if [ "http://$LISTENER_ADDRESS" != "$LISTENER_URL" ]; then
    echo "dev-stack: the listener came back at http://$LISTENER_ADDRESS, not $LISTENER_URL it served before the restart; stopping" >&2
    return 1
  fi
  echo "dev-stack: listener restarted (pid $old -> $LISTENER_PID) $LISTENER_URL" >&2
}

while :; do
  requested="$RESTARTS"
  RESTARTS=""
  for restart in $requested; do
    "restart_$restart"
  done
  sleep 1 &
  ticker=$!
  status=0
  wait -n -p stopped "$ticker" ${KEEPER_PID:+"$KEEPER_PID"} "$LISTENER_KEEPER_PID" "$ISSUER_PID" "$NATS_PID" \
    "$BROKER_PID" "$LISTENER_PID" ${DISPATCH_PID:+"$DISPATCH_PID"} || status=$?
  case "${stopped:-}" in
    "" | "$ticker") ;;
    *) break ;;
  esac
done
echo "dev-stack: a process of this stack stopped (status $status); stopping the rest" >&2
exit "$status"
