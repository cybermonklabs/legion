#!/usr/bin/env bash
# The live proof that every mention, direct message and broadcast Dispatch commits is delivered
# exactly once, from the delivery intent its own write committed, however the server dies around
# it. It runs the real stack in the pod: a NATS server of the run's own
# (packages/envoy/internal/testnats/cmd/natsd), provisioned with the operator-managed buckets
# (internal/testnats/cmd/fixturebuckets), the real Envoy listener built from this checkout
# (packages/envoy/cmd/listener) rather than the harness's fake one, the dev OIDC issuer that gives
# Dispatch the identity a listener takes a role-marked send from (lib/dispatch-identity.sh), and
# envoy-dispatch on a database of its own in the loopback PostgreSQL LEGION_TEST_PG_DSN names.
#
#   LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
#     bash scripts/e2e/dispatch-delivery-intents.sh [--timing [--build-from <commit>]]
#   # → "dispatch delivery intents e2e: PASS in <n>s", exit 0
#
# Two sessions register at the listener through POST /v1/interests/subscribe, each asking for its
# own consumer, and the driver beside this script (dispatch-delivery-intents.ts) stands in for
# both: it answers every relay frame on `notifications.envoy.deliver.<session>` as a plugin does
# and counts the copies each session's consumer was handed. One of them holds a role, claimed
# through POST /v1/roles/set. The driver also owns the envoy-dispatch process, since every case
# kills it at a moment only the driver knows, and each case counts the copies of its own write:
#
#   mention-session            a comment mentioning the first session: one copy for it
#   mention-session-killed     the same with the server SIGKILLed on its answer and started again
#   mention-role               a comment mentioning the role: one copy for its holder
#   mention-role-moved         the same, the claim moved to the other session while the server is
#                              down: the holder at delivery gets it, the holder at the write none
#   message-direct             a direct message to a running session, whose create answers the
#                              attempt sent: one copy
#   message-direct-during-registration
#                              a message left pending, the server restarted while a live peer it
#                              does not share keys with holds it at admission, and a second
#                              message sent while it waits: no publisher hold and no send before
#                              admission, then one copy of each
#   message-direct-killed      the same as message-direct with the server SIGKILLed on its answer:
#                              still one copy
#   broadcast                  a broadcast to both sessions: one copy each
#   broadcast-killed           the same with the server SIGKILLed on its answer
#   order-burst                10 direct messages, each sent once the one before answered: each
#                              once in the session's stream, in the order they were written
#   order-burst-killed         the same with the run holding the outbox's publisher hold while the
#                              person writes and the server SIGKILLed on the last answer
#   rolled-back                a write under DISPATCH_TEST_DELIVERY_COMMIT=rollback: no copy, and
#                              no delivery intent
#   killed-before-the-commit   a write held inside its transaction
#                              (DISPATCH_TEST_DELIVERY_COMMIT=hold) with the server SIGKILLed once
#                              it logs the hold: no copy, and no delivery intent
#
# Those run at DISPATCH_ROLE_DELIVERY=listener. The next seven run at service, where Dispatch sends to
# a role through Envoy's role service (packages/envoy/cmd/role-service), which the driver owns too:
#
#   mention-role-service       as mention-role
#   mention-role-moved-service as mention-role-moved
#   role-held                  a comment, a message and an event for a held role while the role
#                              service is stopped: no copy until it runs, then one of each
#   role-unheld                a comment and two events for a role that nobody holds: one copy of each
#                              for the session that claims it, the events in their order
#   controller-feed            an event of the controller feed while no controller runs: nothing in
#                              the stream until a session claims the role, then one copy
#   claimed-role-kept          a comment that mentions a role whose holder has claimed the issue and
#                              stopped: the comment is stored once
#   claimed-role-moved         the same with a running holder and a role that the role service serves:
#                              the last case to run, since it leaves the roles there
#
# The last five run at DISPATCH_SESSION_DELIVERY=envoy too, where Dispatch reaches sessions through
# NATS alone, with the endpoints of a second listener at which no session registers. Its ENVOY_URL is
# then a server of the driver's that refuses and records every request, and a recorded request fails
# the case, as does a message of Dispatch's to a session on the subject of the listener's send route:
#
#   native-running             a message, a mention and a followed issue's event: one copy of each
#   native-stopped             a message to a session that has stopped: one copy once it starts again
#   native-private             a comment on a private project that mentions two sessions: one copy for
#                              the one whose token names the project, and none for the other
#   native-role                two messages to a role: one copy of the one whose mode the holder
#                              takes, and the other fails with the name of the holder
#   native-claimed-role        as claimed-role-moved, and the last but one to run
#
# --timing runs no case: it sends 200 direct messages to a running session and prints p50, p95 and
# p99 of the server's own time of each create, read from the server's own access lines
# (`dispatch: request`, elapsed_ms). At this checkout's build it holds them to its bounds,
# p95 at most 500 ms and p99 at most 2 s. It then sends a burst of 10 and a burst of 40 direct
# messages at once to that session, each on a server started just before it (SIGTERM to the one
# before, which hands the outbox's publisher hold back, and the new one's /healthz reporting
# outbox_publisher), and prints each pool's open and idle connections before the burst (`pools:`,
# from pg_stat_activity), then what the creates answered and p50, p95 and p99 of their server
# time, to read beside the same burst at the base (the head's p99 at most the base's plus the 1 s
# the create waits for the relay). At any build a burst fails the run when its
# creates left fewer access lines than the burst sent, when an answer is neither an outcome of the
# relay nor pending, or when a copy does not reach the session exactly once.
# --build-from <commit> runs the timing against an envoy-dispatch built from that commit instead
# of this checkout's, for the numbers to read beside this build's; those numbers are judged by
# nothing here. It takes a `git worktree` of that commit under TMPDIR, and so needs a repository
# that holds the commit: this checkout's, or the one DELIVERY_INTENTS_E2E_BASE_REPO names, for a
# tree extracted without its history. It is given with --timing alone: the cases of a build before
# this change fail by design, and this script claims no negative control.
#
# Inputs, each with its default:
#   LEGION_TEST_PG_DSN                 required: a loopback PostgreSQL with pgvector and with
#                                      pg_textsearch in shared_preload_libraries. The run creates
#                                      two databases of its own there, Dispatch's and the broker's,
#                                      and drops both on exit
#   DELIVERY_INTENTS_E2E_BASE_REPO     this checkout, the repository --build-from takes its
#                                      worktree from
#   DELIVERY_INTENTS_E2E_BINARIES      unset, which builds every program from this checkout: a
#                                      directory holding listener, natsd, fixturebuckets, dispatch,
#                                      dev-oidc-issuer, broker and role-service
#                                      (//packages/envoy:delivery_intents_binaries), which the run
#                                      takes and builds nothing; a relative path is read under
#                                      TEST_SRCDIR, as a Bazel target's $(rlocationpath) names it
#   DELIVERY_INTENTS_E2E_CASE          every case: one case's name above runs the setup and that
#                                      case alone; a name that is no case runs nothing and fails
#   DELIVERY_INTENTS_E2E_DECLARED_CASES unset: when set, the case names Bazel declares a target
#                                      for (DELIVERY_INTENTS_CASES in scripts/BUILD.bazel), and
#                                      the run fails unless they are exactly the driver's cases
#   DELIVERY_INTENTS_E2E_DRIVER        scripts/e2e/dispatch-delivery-intents.ts of this checkout:
#                                      the driver Bun runs, such as its bundle with the nats client
#                                      built in (//scripts:delivery_intents_driver_bundle); a
#                                      relative path is read under TEST_SRCDIR
#   DELIVERY_INTENTS_E2E_EVIDENCE_DIR  TEST_UNDECLARED_OUTPUTS_DIR under bazel test, else unset:
#                                      when set, the directory each program writes its log in, the
#                                      Dispatch server's as dispatch.log, on a pass or a failure
#
# The listener and the server each serve on a port the kernel chose, held from that choice until
# the service serves on it (lib/rig.sh's start_held and keep_port): the server's is a keeper's for
# the whole run, so each of the driver's restarts serves that same port and nothing else can take
# it between two servers.
#
# Exit status: 0 every case passed; 1 a case failed, or a step failed (`FAIL <step>: …`), a
# missing input or tool among them; 2 an argument is not understood; 130, 143 on SIGINT, SIGTERM.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
started=$SECONDS
check=setup

begin() { check=$1; echo "== $check"; }
note() { echo "   $*"; }
pass() { echo "ok $check, $((SECONDS - started))s into the run"; }
fail() { echo "FAIL $check: $*" >&2; exit 1; }
refuse() { echo "dispatch-delivery-intents: $*" >&2; exit 2; }

prepare_database_urls() {
  local -
  set +x
  database_url=$(database_url_of "$database") && broker_database_url=$(database_url_of "$broker_database")
}
database_url_of() {
  python3 "$root/scripts/e2e/lib/loopback-dsn.py" LEGION_TEST_PG_DSN \
    "this run creates and drops a database there" --dbname "$1" 2>/dev/null
}

evidence=''
timeout_hook=''
# shellcheck source-path=SCRIPTDIR source=lib/rig.sh
. "$root/scripts/e2e/lib/rig.sh"
# shellcheck source-path=SCRIPTDIR source=lib/run-verdict.sh
. "$root/scripts/e2e/lib/run-verdict.sh"
# shellcheck source-path=SCRIPTDIR source=lib/dispatch-identity.sh
. "$root/scripts/e2e/lib/dispatch-identity.sh"

timing=''
build_from=''
while [ $# -gt 0 ]; do
  case $1 in
    --timing)
      timing=1
      shift
      ;;
    --build-from)
      [ $# -ge 2 ] || refuse "--build-from needs a commit"
      build_from=$2
      shift 2
      ;;
    -h | --help)
      sed -n '/^#   LEGION_TEST_PG_DSN=/,/^#   # →/p' "$0" | sed 's/^# \{0,2\}//'
      exit 0
      ;;
    *) refuse "unknown argument '$1' (--help shows the usage)" ;;
  esac
done
[ -z "$build_from" ] || [ -n "$timing" ] ||
  refuse "--build-from builds the server of another commit for its timing numbers; give it with --timing"

base_repo=${DELIVERY_INTENTS_E2E_BASE_REPO:-$root}
binaries=${DELIVERY_INTENTS_E2E_BINARIES:-}
case $binaries in
  '' | /*) ;;
  *) binaries=${TEST_SRCDIR:?a relative DELIVERY_INTENTS_E2E_BINARIES is read under TEST_SRCDIR, which bazel test sets}/$binaries ;;
esac
[ -z "$binaries" ] || [ -z "$build_from" ] ||
  refuse "--build-from builds the server of another commit; give it without DELIVERY_INTENTS_E2E_BINARIES"
evidence_dir=${DELIVERY_INTENTS_E2E_EVIDENCE_DIR:-${TEST_UNDECLARED_OUTPUTS_DIR:-}}
driver=${DELIVERY_INTENTS_E2E_DRIVER:-$root/scripts/e2e/dispatch-delivery-intents.ts}
case $driver in
  /*) ;;
  *) driver=${TEST_SRCDIR:?a relative DELIVERY_INTENTS_E2E_DRIVER is read under TEST_SRCDIR, which bazel test sets}/$driver ;;
esac
[ -f "$driver" ] || fail "DELIVERY_INTENTS_E2E_DRIVER names no file: $driver"

# A Legion pane exports the real listener (ENVOY_URL), the real Dispatch (DISPATCH_URL,
# DISPATCH_TOKEN_FILE) and an nkey for the real NATS; nothing this run starts inherits any of it.
mapfile -t inherited < <(compgen -e)
for name in "${inherited[@]}"; do
  case "$name" in
    BROKER_* | DISPATCH_* | ENVOY_* | NATS_* | PGHOSTADDR | PGSERVICE | PGSERVICEFILE) unset "$name" ;;
  esac
done

work=''
database=''
broker_database=''
databases_created=()
base_tree=''
nats_pid=''
broker_pid=''
listener_pid=''
dispatch_keeper_pid=''
envoy_port=''
dispatch_port=''

cleanup() {
  local rc=$1 owned_pid='' owned name
  trap - EXIT INT TERM
  set +e
  if [ -n "$work" ]; then
    for owned in dispatch role-service; do
      ! record_pid_file "$work/$owned.pid" owned_pid || stop_pid "$owned_pid"
    done
  fi
  stop_pid "$listener_pid"
  stop_pid "$broker_pid"
  stop_pid "$dispatch_keeper_pid"
  stop_pid "$dispatch_identity_issuer_pid"
  stop_pid "$nats_pid"
  if [ -n "$base_tree" ]; then
    git -C "$base_repo" worktree remove --force "$base_tree" >/dev/null 2>&1 ||
      rm -rf "${base_tree:?}"
    git -C "$base_repo" worktree prune >/dev/null 2>&1
  fi
  for name in "${databases_created[@]}"; do
    python3 "$root/scripts/e2e/lib/delivery-intents-db.py" env LEGION_TEST_PG_DSN \
      -c "drop database if exists \"$name\" with (force)" >/dev/null 2>&1 ||
      echo "the run's database $name was not dropped" >&2
  done
  if [ -n "$work" ]; then
    rm -f "$work/dispatch-env.json" "$work"/*-token
    rm -rf "${work:?}/callout"
    if run_passed "$rc"; then
      rm -rf "$work"
    else
      rm -rf "${work:?}/bin" "${work:?}/nats-store"
    fi
  fi
  run_verdict "$rc" \
    "dispatch delivery intents e2e: PASS in $((SECONDS - started))s" \
    "dispatch delivery intents e2e: FAIL at $check after $((SECONDS - started))s${work:+ (logs: $work)}"
}
trap 'cleanup "$?"' EXIT
trap 'cleanup 130' INT
trap 'cleanup 143' TERM

begin prerequisites
[ -n "${LEGION_TEST_PG_DSN:+set}" ] ||
  fail "LEGION_TEST_PG_DSN is required: a loopback PostgreSQL with pgvector and pg_textsearch preloaded (postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable), where this run creates a database of its own"
tools=(bun curl python3)
[ -n "$binaries" ] || tools+=(go)
for tool in "${tools[@]}"; do
  command -v "$tool" >/dev/null || fail "$tool is not on PATH"
done
[ -z "$build_from" ] || command -v git >/dev/null || fail "git is not on PATH, and --build-from takes a worktree with it"
database="dintents_$(date -u +%H%M%S)_$$"
broker_database=${database}_broker
database_url=''
broker_database_url=''
prepare_database_urls ||
  fail "LEGION_TEST_PG_DSN refused. Use an explicit loopback host without hostaddr or service and check the libpq configuration"
note "the run's databases are $database and the broker's $broker_database, on the server LEGION_TEST_PG_DSN names (the DSN is not printed)"
pass

begin build
work=$(mktemp -d "${TMPDIR:-/tmp}/dispatch-delivery-intents.XXXXXXXX")
evidence=$work
note "work directory $work"
mkdir -p "$work/bin" "$work/web-dist"
if [ -n "$evidence_dir" ]; then
  { mkdir -p "$evidence_dir" && ln -s "$(cd -- "$evidence_dir" && pwd)" "$work/logs"; } ||
    fail "could not save the programs' logs in $evidence_dir"
else
  mkdir "$work/logs"
fi
if [ -n "$binaries" ]; then
  for program in listener:envoy-listener natsd:natsd fixturebuckets:fixturebuckets \
    dispatch:envoy-dispatch dev-oidc-issuer:dev-oidc-issuer broker:broker role-service:role-service; do
    [ -x "$binaries/${program%%:*}" ] || fail "DELIVERY_INTENTS_E2E_BINARIES ($binaries) holds no program ${program%%:*}"
    ln -s "$binaries/${program%%:*}" "$work/bin/${program#*:}"
    note "${program#*:}: $binaries/${program%%:*}"
  done
  dispatch_bin=$work/bin/envoy-dispatch
  dispatch_identity_issuer_bin=$work/bin/dev-oidc-issuer
else
  go -C "$root/packages/envoy" build -o "$work/bin/envoy-listener" ./cmd/listener ||
    fail "./cmd/listener did not build"
  go -C "$root/packages/envoy" build $("$root/packages/envoy/scripts/nats-server-stamp.sh") -o "$work/bin/natsd" ./internal/testnats/cmd/natsd ||
    fail "./internal/testnats/cmd/natsd did not build"
  go -C "$root/packages/envoy" build $("$root/packages/envoy/scripts/nats-server-stamp.sh") -o "$work/bin/fixturebuckets" ./internal/testnats/cmd/fixturebuckets ||
    fail "./internal/testnats/cmd/fixturebuckets did not build"
  go -C "$root/packages/envoy" build -o "$work/bin/broker" ./cmd/cipherd ||
    fail "./cmd/cipherd did not build"
  go -C "$root/packages/envoy" build -o "$work/bin/role-service" ./cmd/role-service ||
    fail "./cmd/role-service did not build"
  # The server is built from this checkout, or from the commit --build-from names and from nothing
  # else: a run that measures another build's numbers never compiles this checkout's server.
  if [ -n "$build_from" ]; then
    base_tree=$work/base-tree
    git -C "$base_repo" worktree add --detach "$base_tree" "$build_from" >"$work/logs/base-worktree.log" 2>&1 ||
      fail "no worktree of $build_from could be made from $base_repo; see $work/logs/base-worktree.log (set DELIVERY_INTENTS_E2E_BASE_REPO to a repository that holds the commit)"
    dispatch_bin=$work/bin/envoy-dispatch-base
    dispatch_source="$base_tree/packages/envoy, the worktree of $build_from"
    go -C "$base_tree/packages/envoy" build -tags testhooks -o "$dispatch_bin" ./cmd/dispatch ||
      fail "./cmd/dispatch of $build_from did not build"
  else
    dispatch_bin=$work/bin/envoy-dispatch
    dispatch_source="$root/packages/envoy"
    go -C "$root/packages/envoy" build -tags testhooks -o "$dispatch_bin" ./cmd/dispatch ||
      fail "./cmd/dispatch did not build"
  fi
  note "envoy-listener, natsd, fixturebuckets, broker and role-service built from $root/packages/envoy, $(basename "$dispatch_bin") from $dispatch_source"
fi
pass

begin database
for name in "$database" "$broker_database"; do
  python3 "$root/scripts/e2e/lib/delivery-intents-db.py" env LEGION_TEST_PG_DSN -c "create database \"$name\"" >/dev/null ||
    fail "could not create the database $name"
  databases_created+=("$name")
done
pass

begin nats
# The port is the kernel's pick (`-p -1`) and the address natsd's own, both read back from the line
# the server logs once it listens.
callout=$work/callout
nats_static_seed=$callout/static.seed
start_process nats "$work/bin/natsd" -p -1 -store_dir "$work/nats-store" \
  -callout-keys "$callout" -callout-static-seed "$nats_static_seed"
await_start nats "$nats_pid" 60 "natsd to be ready" grep -q 'Server is ready' "$work/logs/nats.log"
nats_address=$(report_address "$work/logs/nats.log" 'Listening for client connections on ') ||
  fail "natsd logged no client address; see $work/logs/nats.log"
nats_url=nats://$nats_address
# Provision the operator-managed buckets so the listener can start serving, and the role service's stores.
FIXTUREBUCKETS_NKEY_SEED_FILE=$nats_static_seed \
  provision_fixture_buckets "$work/bin/fixturebuckets" "$nats_url" "$work/logs/fixturebuckets.log" \
  -role-stores -dispatch-endpoints
note "JetStream on $nats_url, holding the operator-managed buckets, the role service's stores and what the listener's endpoints for Dispatch read"
pass

begin identity
# Dispatch's own identity at the listener, which is what makes the listener take the role-marked
# send of a mention of a role (lib/dispatch-identity.sh).
nats_audience=envoy-nats
listener_account=system:serviceaccount:e2e:listener
dispatch_listener_account=system:serviceaccount:e2e:dispatch-listener
role_service_account=system:serviceaccount:e2e:role-service
dispatch_identity_start \
  --token "$nats_audience=$listener_account=$work/listener-nats-token" \
  --token "$nats_audience=$dispatch_listener_account=$work/dispatch-listener-nats-token" \
  --token "$nats_audience=$dispatch_identity_principal=$work/dispatch-nats-token" \
  --token "$nats_audience=$role_service_account=$work/role-service-nats-token"
pass

begin broker
listener_machine_id=dispatch-delivery-intents
# Dispatch asks the endpoints of the listener that has its own machine id.
dispatch_machine_id=dispatch-delivery-intents-server
printf '{"secrets": []}\n' >"$work/broker-secrets.json"
start_with_settings broker PATH="$PATH" HOME=/nonexistent TMPDIR="$work" \
  BROKER_DATABASE_URL="$broker_database_url" \
  BROKER_DRAIN_SECONDS=0 \
  BROKER_K8S_OIDC_AUDIENCE=envoy-broker-e2e \
  BROKER_K8S_OIDC_ISSUER="$dispatch_identity_issuer_url" \
  BROKER_LISTEN_ADDR=127.0.0.1:0 \
  BROKER_MEMORY_SECRETS_FILE="$work/broker-secrets.json" \
  BROKER_METRICS_LISTEN_ADDR=127.0.0.1:0 \
  BROKER_NATS_ISSUER_SEED_FILE="$callout/issuer.seed" \
  BROKER_NATS_K8S_AUDIENCE="$nats_audience" \
  BROKER_NATS_LEGION_PROJECTS=DIN \
  BROKER_NATS_LISTENER_MACHINE_IDS="$listener_machine_id $dispatch_machine_id" \
  BROKER_NATS_SEED_FILE="$callout/service.seed" \
  BROKER_NATS_SERVICES="listener/$listener_machine_id/*=$listener_account dispatch-listener/$dispatch_machine_id/*=$dispatch_listener_account dispatch/$dispatch_machine_id/*=$dispatch_identity_principal role-service/-/*=$role_service_account role-storage/-/*=$role_service_account" \
  BROKER_NATS_URLS="$nats_url" \
  BROKER_NATS_XKEY_SEED_FILE="$callout/xkey.seed" \
  BROKER_PUBLIC_URL=http://127.0.0.1:0 \
  BROKER_SECRETS_PREFIX=e2e/agent-secrets/ \
  BROKER_SECRETS_STORE=memory \
  BROKER_SIGNIN=off \
  -- "$work/bin/broker"
await_start broker "$broker_pid" 60 "the broker to answer NATS's auth callout" \
  grep -q 'the NATS auth service is answering' "$work/logs/broker.log"
note "NATS admits the two listeners, Dispatch and the role service through the broker"
pass

begin listener
# A listener that verifies Dispatch's identity asks every caller for a credential, so the two
# sessions present this run's own shared token (lib/dispatch-identity.sh says the two stand
# together). It serves on a port the kernel chose, held from that choice until it serves on it
# (lib/rig.sh's start_held). Settings pass through its environment, not process arguments; the
# helper names descriptor 3 itself.
set +x
token_broker_address=${nats_address%:*}:9041
listener_token=$(od -An -N24 -tx1 /dev/urandom | tr -d ' \n')
both_listeners=(PATH="$PATH" HOME=/nonexistent TMPDIR="$work"
  XDG_CACHE_HOME=/nonexistent XDG_CONFIG_HOME=/nonexistent XDG_DATA_HOME=/nonexistent
  ENVOY_LISTEN_HOST=127.0.0.1 ENVOY_API_TOKEN="$listener_token" NATS_URLS="$nats_url"
  "${dispatch_identity_listener_env[@]}")
setting_flags "${both_listeners[@]}" ENVOY_MACHINE_ID="$listener_machine_id" \
  ENVOY_AGENT_SECRETS_URL="http://$token_broker_address" \
  ENVOY_AGENT_SECRETS_ACCOUNT_TOKEN_FILE="$work/listener-nats-token" \
  NATS_SERVICE_TOKEN_FILE="$work/listener-nats-token"
start_held listener envoy_port ENVOY_LISTEN_FD "${setting_flags[@]}" \
  --env 'PORT={port}' --env 'ENVOY_PUBLIC_URL=http://127.0.0.1:{port}' -- "$work/bin/envoy-listener"
listener_url=http://127.0.0.1:$envoy_port
await_start listener "$listener_pid" 60 "the Envoy listener to answer /healthz" \
  curl -fsS --max-time 2 "$listener_url/healthz"
note "the Envoy listener on $listener_url, its stream on $nats_url"
pass

begin dispatch_listener
# The sessions register at the listener above, and this one answers Dispatch alone, as in a stack.
setting_flags "${both_listeners[@]}" ENVOY_MACHINE_ID="$dispatch_machine_id" ENVOY_DISPATCH_ENDPOINTS=on \
  NATS_SERVICE_TOKEN_FILE="$work/dispatch-listener-nats-token"
start_held dispatch_listener dispatch_listener_port ENVOY_LISTEN_FD "${setting_flags[@]}" \
  --env 'PORT={port}' -- "$work/bin/envoy-listener"
await_start dispatch_listener "$dispatch_listener_pid" 60 "the listener beside Dispatch to serve its endpoints" \
  sh -c 'curl -fsS --max-time 2 "$1" | grep -q "\"dispatch_endpoints\":true"' _ "http://127.0.0.1:$dispatch_listener_port/healthz"
note "the listener beside Dispatch on http://127.0.0.1:$dispatch_listener_port"
pass

if [ -n "$timing" ]; then begin timing; else begin cases; fi
# The server's port is one keeper's for the whole run (lib/rig.sh's keep_port): the driver kills
# the server and starts it again about nine times, and each start serves on a copy of that one
# listening socket (held-port.py exec --from, DISPATCH_LISTEN_FD), so nothing else can take the
# port between two servers. Between them the keeper resets each connection, so a poll of a stopped
# server fails at once.
keep_port dispatch_keeper dispatch_port
# The server's whole environment, which the driver starts it with and nothing else: no envoy.json,
# data directory or AWS profile of the caller's is read, and the person every write names is the
# trusted header's (DISPATCH_IDENTITY=header:X-Dispatch-User).
agent_token=$(od -An -N24 -tx1 /dev/urandom | tr -d ' \n')
signing_key=$(od -An -N32 -tx1 /dev/urandom | tr -d ' \n')
dispatch_url=http://127.0.0.1:$dispatch_port
(
  umask 077
  DISPATCH_ENV_JSON=$(
    DINTENTS_PATH="$PATH" \
      DINTENTS_TMPDIR="$work" \
      DINTENTS_DATABASE_URL="$database_url" \
      DINTENTS_AGENT_TOKEN="$agent_token" \
      DINTENTS_SIGNING_KEY="$signing_key" \
      DINTENTS_PORT="$dispatch_port" \
      DINTENTS_SERVER_URL="$dispatch_url" \
      DINTENTS_WEB_DIST="$work/web-dist" \
      DINTENTS_ENVOY_URL="$listener_url" \
      DINTENTS_NATS_URLS="$nats_url" \
      DINTENTS_IDENTITY_ENV="$(printf '%s\n' "${dispatch_identity_dispatch_env[@]}" \
        ENVOY_MACHINE_ID="$dispatch_machine_id" NATS_SERVICE_TOKEN_FILE="$work/dispatch-nats-token")" \
      python3 -c '
import json, os
environment = {
    "PATH": os.environ["DINTENTS_PATH"],
    "TMPDIR": os.environ["DINTENTS_TMPDIR"],
    "HOME": "/nonexistent",
    "XDG_CACHE_HOME": "/nonexistent",
    "XDG_CONFIG_HOME": "/nonexistent",
    "XDG_DATA_HOME": "/nonexistent",
    "DATABASE_URL": os.environ["DINTENTS_DATABASE_URL"],
    "DISPATCH_AGENT_TOKEN": os.environ["DINTENTS_AGENT_TOKEN"],
    "DISPATCH_IDENTITY": "header:X-Dispatch-User",
    "DISPATCH_IDENTITY_HEADER_TRUSTED": "1",
    "DISPATCH_LISTEN_HOST": "127.0.0.1",
    "DISPATCH_NATIVE_REMOVAL_STEP": "off",
    "DISPATCH_PORT": os.environ["DINTENTS_PORT"],
    "DISPATCH_SERVER_URL": os.environ["DINTENTS_SERVER_URL"],
    "DISPATCH_SIGNING_KEY": os.environ["DINTENTS_SIGNING_KEY"],
    "DISPATCH_WEB_DIST": os.environ["DINTENTS_WEB_DIST"],
    "ENVOY_MACHINE_ID": "dispatch-delivery-intents",
    "ENVOY_URL": os.environ["DINTENTS_ENVOY_URL"],
    "NATS_URLS": os.environ["DINTENTS_NATS_URLS"],
}
# The identity variables lib/dispatch-identity.sh gives Dispatch, whole, and the ones of its NATS
# connection: one NAME=VALUE a line, so a second variable that file adds reaches the server too.
# No apostrophe may stand in this program: the shell holds it in single quotes.
for entry in os.environ["DINTENTS_IDENTITY_ENV"].splitlines():
    name, separator, value = entry.partition("=")
    if separator:
        environment[name] = value
print(json.dumps(environment))
'
  ) || exit 1
  printf '%s\n' "$DISPATCH_ENV_JSON" >"$work/dispatch-env.json"
) || fail "the server's environment could not be written"

status=0
(
  DELIVERY_INTENTS_E2E_AGENT_TOKEN=$agent_token \
    DELIVERY_INTENTS_E2E_DATABASE_HELPER=$root/scripts/e2e/lib/delivery-intents-db.py \
    DELIVERY_INTENTS_E2E_DISPATCH_BIN=$dispatch_bin \
    DELIVERY_INTENTS_E2E_DISPATCH_ENV=$work/dispatch-env.json \
    DELIVERY_INTENTS_E2E_DISPATCH_LOG=$work/logs/dispatch.log \
    DELIVERY_INTENTS_E2E_DISPATCH_PID_FILE=$work/dispatch.pid \
    DELIVERY_INTENTS_E2E_DISPATCH_SOCKET=${rig_keeper_socket[dispatch_keeper]} \
    DELIVERY_INTENTS_E2E_HELD_PORT=$root/scripts/e2e/lib/held-port.py \
    DELIVERY_INTENTS_E2E_LISTENER_TOKEN=$listener_token \
    DELIVERY_INTENTS_E2E_MODE=$([ -n "$timing" ] && echo timing || echo cases) \
    DELIVERY_INTENTS_E2E_NATS_SEED_FILE=$nats_static_seed \
    DELIVERY_INTENTS_E2E_PYTHON=$(command -v python3) \
    DELIVERY_INTENTS_E2E_ROLE_SERVICE_ADDRESS=${nats_address%:*}:9040 \
    DELIVERY_INTENTS_E2E_ROLE_SERVICE_BIN=$work/bin/role-service \
    DELIVERY_INTENTS_E2E_ROLE_SERVICE_LOG=$work/logs/role-service.log \
    DELIVERY_INTENTS_E2E_ROLE_SERVICE_PID_FILE=$work/role-service.pid \
    DELIVERY_INTENTS_E2E_ROLE_SERVICE_TOKEN_FILE=$work/role-service-nats-token \
    DELIVERY_INTENTS_E2E_TOKEN_BROKER_ADDRESS=$token_broker_address \
    DELIVERY_INTENTS_E2E_TIMING_BOUNDS=$([ -n "$timing" ] && [ -z "$build_from" ] && echo 1 || echo 0) \
    bun --no-env-file "$driver" "$dispatch_url" "$nats_url" "$listener_url"
) || status=$?
kill -0 "$listener_pid" 2>/dev/null || fail "the Envoy listener exited during the run; see $work/logs/listener.log"
kill -0 "$dispatch_listener_pid" 2>/dev/null || fail "the listener beside Dispatch exited during the run; see $work/logs/dispatch_listener.log"
kill -0 "$broker_pid" 2>/dev/null || fail "the broker exited during the run; see $work/logs/broker.log"
kill -0 "$nats_pid" 2>/dev/null || fail "natsd exited during the run; see $work/logs/nats.log"
case "$status" in
  0) ;;
  1) fail "a case failed (above)" ;;
  *) fail "the driver stopped before its cases (status $status)" ;;
esac
pass
run_end
