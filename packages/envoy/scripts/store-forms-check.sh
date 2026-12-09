#!/usr/bin/env bash
# packages/envoy/scripts/store-forms-check.sh --store memory|gcp|onepassword [--control vanished]
#
# Runs every secret form of agent-secrets against a running broker on one store, the surface check
# of the CLI and the broker reading the same store. It starts dev-broker.sh in that store's mode
# (memory: the default; gcp: DEV_BROKER_GCP_PREFIX and DEV_BROKER_GCP_KMS_KEY_NAME, which the
# caller sets, under whatever Google credential the caller's environment gives agent-secrets;
# onepassword: DEV_BROKER_ONEPASSWORD_VAULT and DEV_BROKER_ONEPASSWORD_TOKEN_FILE, which the
# caller sets, the forms signing in as 1Password's own tools do, OP_SERVICE_ACCOUNT_TOKEN or the
# caller's op), waits for its banner's required exports, takes the exports, enrolls a pod session under the stack's
# registrar (dev-airlock-stands enroll-pod, as the banner's own example does) whose key directory
# AGENT_SECRETS_KEY_DIR names, and with the agent-secrets the stack built runs, on a fresh name
# STORE_CHECK_<hex>, in order:
#
#   create (the value piped in), show, list --json, set, retag --tier human, delete, restore
#
# Each row passes when the form exits 0 and prints what it must; on show, the secret; on list
# --json, the secret in its array. Each write rereads the name it wrote (POST
# /v1/secrets/NAME/reread) signed with that session, which the broker answers with what it now
# serves, and its row needs that answer as the form prints it: `broker: serving NAME from ` after
# create, set, retag and restore, and `broker: NAME is deleted in ` after delete. The line of a
# reread the broker only accepted (HTTP 202, `broker: rereading NAME from `), its answer to an
# unsigned one, fails the row: it says nothing of what the broker serves. A write's row also reads
# its effect back: `secret show NAME --json` must show the tier retag set, the deletion delete
# scheduled and restore cleared (a restore passes only after a delete that was seen), and the
# store itself, read without the CLI (the memory secrets file, Secret Manager through gcloud, or
# the vault through op), must hold the value create and set wrote. On a 1Password vault, which has
# no call that restores an item, the restore row passes on the form's refusal naming the 1Password
# app's Archive, and the run leaves the item there, archived. It asks no reread of its own: the broker holds rereads
# to a budget (secretstore.DefaultRereadBudget), and a second reread per write would spend it on
# the check rather than on the forms.
#
# --control vanished removes the secret behind the CLI's back after create (memory: from the
# memory secrets file the broker follows; gcp: `gcloud secrets delete`; onepassword: `op item
# delete`, which deletes the item for good), and the run must then fail
# on show: a check that still passes there reads no store at all.
#
# It prints one `PASS <row>` (for a write, `PASS <row>: <what it observed>`) or `FAIL <row>: <why>`
# per form and then `store-forms-check: <n> rows ran, <m> passed`, and exits 0 only when all seven
# rows ran and passed; a stack that never printed its banner's exports, or one it could not enroll
# the session in, runs no row and exits 1. It stops the stack when it ends.
#
# Needs bash, jq and setsid (the stack runs in a session of its own), what dev-broker.sh needs (go,
# a Postgres: DEV_BROKER_POSTGRES_URL or Docker), and, for --store gcp, gcloud, or for --store
# onepassword, op; it refuses, naming the tool, before it starts anything when one of jq, setsid,
# gcloud or op is missing. On 1Password it refuses the same way the vault named Agent, by its name
# or by an id op names Agent, and a vault op cannot name (the guard below). dev-broker.sh,
# agent-secrets, dev-airlock-stands and op are taken from PATH where a test puts stand-ins there,
# else from this directory and the stack.
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
usage="usage: store-forms-check.sh --store memory|gcp|onepassword [--control vanished]"

store=""
control=""
while [ "$#" -gt 0 ]; do
  case "$1" in
  --store)
    store="${2:-}"
    shift 2 || true
    ;;
  --control)
    control="${2:-}"
    shift 2 || true
    ;;
  *)
    echo "store-forms-check: unknown argument $1; $usage" >&2
    exit 2
    ;;
  esac
done
case "$store" in
memory | gcp | onepassword) ;;
*)
  echo "store-forms-check: --store must be memory, gcp or onepassword; $usage" >&2
  exit 2
  ;;
esac
if [ -n "$control" ] && [ "$control" != vanished ]; then
  echo "store-forms-check: --control takes vanished alone; $usage" >&2
  exit 2
fi
if [ "$store" = gcp ] && { [ -z "${DEV_BROKER_GCP_PREFIX:-}" ] || [ -z "${DEV_BROKER_GCP_KMS_KEY_NAME:-}" ]; }; then
  echo "store-forms-check: --store gcp needs DEV_BROKER_GCP_PREFIX and DEV_BROKER_GCP_KMS_KEY_NAME" >&2
  exit 2
fi
if [ "$store" = onepassword ] && { [ -z "${DEV_BROKER_ONEPASSWORD_VAULT:-}" ] || [ -z "${DEV_BROKER_ONEPASSWORD_TOKEN_FILE:-}" ]; }; then
  echo "store-forms-check: --store onepassword needs DEV_BROKER_ONEPASSWORD_VAULT and DEV_BROKER_ONEPASSWORD_TOKEN_FILE" >&2
  exit 2
fi
# The stack runs on the one store asked for: dev-broker.sh refuses the settings of two.
if [ "$store" != gcp ]; then
  unset DEV_BROKER_GCP_PREFIX DEV_BROKER_GCP_KMS_KEY_NAME
fi
if [ "$store" != onepassword ]; then
  unset DEV_BROKER_ONEPASSWORD_VAULT DEV_BROKER_ONEPASSWORD_TOKEN_FILE DEV_BROKER_ONEPASSWORD_DAILY_REQUESTS
fi
tools=(jq setsid)
if [ "$store" = gcp ]; then
  tools+=(gcloud)
fi
if [ "$store" = onepassword ]; then
  # The check reads the vault itself through op, and --control vanished deletes an item with it.
  tools+=(op)
fi
for tool in "${tools[@]}"; do
  command -v "$tool" >/dev/null || {
    echo "store-forms-check: $tool is required on PATH" >&2
    exit 2
  }
done

# The forms create, change and archive an item, and --control vanished deletes one for good, so on
# a 1Password vault the run refuses the vault named Agent, which holds the agents' website logins,
# as the live tests do (guardLiveVault in onepassword/live_guard_test.go): given by its name, or by
# an id op names Agent, in any case and with spaces around it; and it refuses a vault op cannot
# name, since it cannot then see which vault it would write. op signs in as the forms do.
protected_vault() {
  local name="$1"
  name="${name#"${name%%[![:space:]]*}"}"
  name="${name%"${name##*[![:space:]]}"}"
  [ "$(printf '%s' "$name" | tr '[:upper:]' '[:lower:]')" = agent ]
}
if [ "$store" = onepassword ]; then
  if protected_vault "$DEV_BROKER_ONEPASSWORD_VAULT"; then
    echo "store-forms-check: DEV_BROKER_ONEPASSWORD_VAULT names the vault Agent, which holds the agents' website logins; the forms write to their vault: make a vault of their own" >&2
    exit 2
  fi
  if ! vault_name="$(op vault get "$DEV_BROKER_ONEPASSWORD_VAULT" --format json 2>/dev/null | jq -er '.name')"; then
    echo "store-forms-check: op cannot say which vault DEV_BROKER_ONEPASSWORD_VAULT names, so the forms refuse to write to it" >&2
    exit 2
  fi
  if protected_vault "$vault_name"; then
    echo "store-forms-check: DEV_BROKER_ONEPASSWORD_VAULT is the vault Agent, which holds the agents' website logins; the forms write to their vault: make a vault of their own" >&2
    exit 2
  fi
fi

work="$(mktemp -d)"
broker_pid=""
# The stack runs in a session of its own (setsid), so it leads a process group whose id is the pid
# $! names, and cleanup stops the whole group with SIGTERM: dev-broker.sh's EXIT trap stops its
# processes and drops its database, and a go build it is still running is a process of its own
# that a signal to dev-broker.sh alone would leave running.
cleanup() {
  if [ -n "$broker_pid" ]; then
    kill -TERM -- "-$broker_pid" 2>/dev/null || true
    wait "$broker_pid" 2>/dev/null || true
  fi
  rm -rf "$work"
}
trap cleanup EXIT

ran=0
passed=0
pass() {
  ran=$((ran + 1))
  passed=$((passed + 1))
  echo "PASS $1${2:+: $2}"
}
fail() {
  ran=$((ran + 1))
  echo "FAIL $1: $2"
}
summary() {
  echo "store-forms-check: $ran rows ran, $passed passed"
  if [ "$ran" -eq 7 ] && [ "$passed" -eq 7 ]; then
    exit 0
  fi
  exit 1
}

dev_broker="$(command -v dev-broker.sh || echo "$SCRIPT_DIR/dev-broker.sh")"
DEV_BROKER_AGENT_SECRETS_BIN="${DEV_BROKER_AGENT_SECRETS_BIN:-}" setsid bash "$dev_broker" >"$work/broker.out" 2>"$work/broker.err" &
broker_pid=$!
# dev-broker.sh builds the broker and its clients first, which a cold build cache makes slow: the
# wait is 30 minutes, and ends at once when the stack exits.
# The ready line precedes the exports. Read complete lines again on each poll until this producer
# has supplied the URL, directory, enrollment fields and client PATH; inherited session settings
# cannot establish readiness. Apply the exports only once, so PATH's suffix is expanded once.
ready=false
for _ in $(seq 1 3600); do
  if grep -q '^dev-broker: ready\.' "$work/broker.out" 2>/dev/null; then
    banner_exports=()
    banner_url="" banner_dir="" banner_service="" banner_pod_uid="" banner_path=""
    while IFS= read -r line; do
      if [[ "$line" =~ ^\ \ export\ ([A-Z_][A-Z0-9_]*)=(.*)$ ]]; then
        name="${BASH_REMATCH[1]}"
        value="${BASH_REMATCH[2]}"
        case "$name" in
        AGENT_SECRETS_URL) banner_url="$value" ;;
        DEV_BROKER_DIR) banner_dir="$value" ;;
        DEV_BROKER_SERVICE) banner_service="$value" ;;
        DEV_BROKER_POD_UID) banner_pod_uid="$value" ;;
        PATH)
          banner_path="$value"
          value="${value%:\$PATH}:$PATH"
          ;;
        esac
        banner_exports+=("$name=$value")
      fi
    done <"$work/broker.out"
    if [ -n "$banner_url" ] && [ -n "$banner_dir" ] && [ -n "$banner_service" ] &&
      [ -n "$banner_pod_uid" ] && [ -n "$banner_path" ]; then
      export "${banner_exports[@]}"
      ready=true
      break
    fi
  fi
  if ! kill -0 "$broker_pid" 2>/dev/null; then
    break
  fi
  sleep 0.5
done
if [ "$ready" != true ]; then
  echo "store-forms-check: the stack printed no complete banner with AGENT_SECRETS_URL, DEV_BROKER_DIR, DEV_BROKER_SERVICE, DEV_BROKER_POD_UID and PATH, so no form ran" >&2
  tail -20 "$work/broker.err" >&2 || true
  summary
fi

# Identify the exact client selected by the stack, not a different one on the caller's PATH.
client="$(command -v agent-secrets)"
echo "store-forms-check: agent-secrets version: $("$client" --version)"
if command -v sha256sum >/dev/null; then
  client_sha="$(sha256sum "$client")"
else
  client_sha="$(shasum -a 256 "$client")"
fi
echo "store-forms-check: agent-secrets sha256: ${client_sha%% *}"

# The broker identity every form's reread is signed with: a pod session the stack's registrar
# enrolls under its service, as the banner's own example enrolls one, whose key directory
# AGENT_SECRETS_KEY_DIR names. The broker answers a signed reread with what it now serves, where
# it answers an unsigned one 202 before it reads the store; so with this, each write's row reads
# the broker's own answer.
keys="$work/session-key"
mkdir -p "$keys"
if ! thumbprint="$(agent-secrets keygen --out "$keys" 2>"$work/keygen.err")" ||
  ! dev-airlock-stands enroll-pod --url "$AGENT_SECRETS_URL" --service "$DEV_BROKER_SERVICE" \
    --token-file "$DEV_BROKER_DIR/registrar-token" --pod-token-file "$DEV_BROKER_DIR/pod-token" \
    --pod-uid "$DEV_BROKER_POD_UID" --thumbprint "$thumbprint" >"$work/enroll.json" 2>"$work/enroll.err" ||
  ! jq -er .enrollment_id "$work/enroll.json" >"$keys/enrollment" 2>/dev/null; then
  echo "store-forms-check: could not enroll the session each write's reread is signed with, so no form ran" >&2
  cat "$work/keygen.err" "$work/enroll.err" >&2 2>/dev/null || true
  summary
fi
export AGENT_SECRETS_KEY_DIR="$keys"

name="STORE_CHECK_$(od -An -N4 -tx1 /dev/urandom | tr -d ' \n' | tr '[:lower:]' '[:upper:]')"
owner="${AGENT_SECRETS_APPROVER:-ada@example.com}"

form() {
  local row="$1"
  shift
  set +e
  agent-secrets secret "$@" <"$work/$row.in" >"$work/$row.out" 2>"$work/$row.err"
  echo "$?" >"$work/$row.exit"
  set -e
}
said() { grep -qF -- "$2" "$work/$1.out"; }
why() { printf 'exit %s, stdout %s, stderr %s' "$(cat "$work/$1.exit")" "$(tr '\n' '|' <"$work/$1.out")" "$(tr '\n' '|' <"$work/$1.err")"; }
shown() {
  set +e
  agent-secrets secret show "$name" --json </dev/null >"$work/$1.shown" 2>"$work/$1.shown.err"
  local code=$?
  set -e
  if [ "$code" != 0 ]; then : >"$work/$1.shown"; fi
}
# stored_value ROW: the value the store itself holds for the secret ROW.shown names, read without
# the CLI: the memory secrets file the broker follows, Secret Manager's latest version, or the
# 1Password item's credential field.
stored_value() {
  local secret_name
  secret_name="$(jq -r '.secret_name // empty' "$work/$1.shown" 2>/dev/null || true)"
  if [ -z "$secret_name" ]; then return 0; fi
  case "$store" in
  memory)
    jq -r --arg id "$secret_name" '.secrets[] | select(.name == $id) | .value' "$DEV_BROKER_DIR/memory-secrets.json" 2>/dev/null || true
    ;;
  gcp)
    local project="${DEV_BROKER_GCP_PREFIX#projects/}"
    gcloud secrets versions access latest --secret "${secret_name##*/secrets/}" --project "${project%%/*}" 2>/dev/null || true
    ;;
  onepassword)
    # The secret is one item of the vault, titled by its name, its value the credential field.
    op item get "${secret_name##*/}" --vault "$DEV_BROKER_ONEPASSWORD_VAULT" --fields credential --reveal 2>/dev/null || true
    ;;
  esac
}
# write_row ROW WANT EFFECT VALUE ARGS...: a write form, which passes when it exits 0, prints the
# broker's own answer to its signed reread (WANT), and its effect reads back: `secret show --json`
# answers true to the jq filter EFFECT, and, when VALUE is set, the store itself holds VALUE. The
# line of a reread the broker only accepted (HTTP 202, `broker: rereading NAME from `) fails it:
# that says nothing of what the broker serves.
write_row() {
  local row="$1" want="$2" effect="$3" value="$4"
  shift 4
  form "$row" "$@"
  if [ "$(cat "$work/$row.exit")" != 0 ]; then
    fail "$row" "$(why "$row")"
    return
  fi
  if ! said "$row" "$want"; then
    if said "$row" "broker: rereading $name from "; then
      fail "$row" "the broker only accepted its reread (HTTP 202) and said nothing of what it serves, where its answer was to be $want: $(why "$row")"
    else
      fail "$row" "no answer of the broker's to its reread ($want): $(why "$row")"
    fi
    return
  fi
  shown "$row"
  if ! jq -e "$effect" "$work/$row.shown" >/dev/null 2>&1; then
    fail "$row" "show does not read the write back ($effect): $(tr '\n' ' ' <"$work/$row.shown")$(tr '\n' '|' <"$work/$row.shown.err")"
    return
  fi
  if [ -n "$value" ] && [ "$(stored_value "$row")" != "$value" ]; then
    fail "$row" "the store does not hold the value the form wrote"
    return
  fi
  pass "$row" "the broker answered its reread; the store holds the write"
}

printf 'store-check-value-1\n' >"$work/create.in"
write_row create "broker: serving $name from " '.tier == "agent" and .has_value == true' store-check-value-1 \
  create "$name" --owner "$owner" --tier agent

if [ "$control" = vanished ]; then
  case "$store" in
  memory)
    file="$DEV_BROKER_DIR/memory-secrets.json"
    jq --arg id "example/agent-secrets/$(echo "$name" | tr '[:upper:]_' '[:lower:]-')" \
      '.secrets |= map(select(.name != $id))' "$file" >"$work/vanished.json"
    cat "$work/vanished.json" >"$file"
    ;;
  gcp)
    id="${DEV_BROKER_GCP_PREFIX##*/secrets/}$(echo "$name" | tr '[:upper:]_' '[:lower:]-')"
    project="${DEV_BROKER_GCP_PREFIX#projects/}"
    project="${project%%/*}"
    gcloud secrets delete "$id" --project "$project" --quiet >/dev/null
    ;;
  onepassword)
    op item delete "agent-secrets-$(echo "$name" | tr '[:upper:]_' '[:lower:]-')" --vault "$DEV_BROKER_ONEPASSWORD_VAULT" >/dev/null
    ;;
  esac
  echo "store-forms-check: control vanished: removed $name behind the CLI's back" >&2
fi

: >"$work/show.in"
form show show "$name"
if [ "$(cat "$work/show.exit")" = 0 ] && said show "$name"; then pass show; else fail show "$(why show)"; fi

: >"$work/list.in"
form list list --json
if [ "$(cat "$work/list.exit")" = 0 ] && jq -e --arg n "$name" 'any(.[]; .name == $n)' "$work/list.out" >/dev/null 2>&1; then
  pass list
else
  fail list "$name is not in the list: $(why list)"
fi

printf 'store-check-value-2\n' >"$work/set.in"
write_row set "broker: serving $name from " '.has_value == true' store-check-value-2 set "$name"

: >"$work/retag.in"
write_row retag "broker: serving $name from " '.tier == "human"' "" retag "$name" --tier human

: >"$work/delete.in"
write_row delete "broker: $name is deleted in " '.deleted != null' "" delete "$name"

# A restore can be seen only after a deletion was: with none, `deleted` reads empty either way. The
# deletion is read afresh here, so a delete whose row failed on its reread alone still lets
# restore's row run.
: >"$work/restore.in"
shown before-restore
if ! jq -e '.deleted != null' "$work/before-restore.shown" >/dev/null 2>&1; then
  fail restore "no deletion was seen before it, so a restore would show nothing"
elif [ "$store" = onepassword ]; then
  # 1Password has no call that restores an archived item, so the form must refuse and name the
  # app's Archive; the item stays there for a person to restore by hand.
  form restore restore "$name"
  if [ "$(cat "$work/restore.exit")" = 1 ] && grep -qF "from the 1Password app's Archive" "$work/restore.err"; then
    pass restore
  else
    fail restore "a 1Password vault has no restore, so the form must refuse naming the 1Password app's Archive: $(why restore)"
  fi
else
  write_row restore "broker: serving $name from " '.deleted == null' "" restore "$name"
fi

# The secret this run made is left deleted, so a run leaves nothing a broker serves.
: >"$work/cleanup.in"
form cleanup delete "$name" || true

summary
