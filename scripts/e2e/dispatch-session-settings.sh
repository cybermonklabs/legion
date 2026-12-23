#!/usr/bin/env bash
# Pass late-direct-send to run the browser delivery check and the late model-switch control
# using a local model fixture instead of provider credentials.
set -euo pipefail
for variable in $(compgen -e); do
  case $variable in
    DISPATCH_* | ENVOY_* | NATS_* | OMP* | PI_* | PGHOSTADDR | PGSERVICE | PGSERVICEFILE) unset "$variable" ;;
  esac
done

anthropic_key=${ANTHROPIC_API_KEY:-}
openai_key=${OPENAI_API_KEY:-}
unset ANTHROPIC_API_KEY OPENAI_API_KEY
anthropic_url=${SESSION_SETTINGS_ANTHROPIC_BASE_URL:-}
openai_url=${SESSION_SETTINGS_OPENAI_BASE_URL:-}
unset SESSION_SETTINGS_ANTHROPIC_BASE_URL SESSION_SETTINGS_OPENAI_BASE_URL

case $# in
  0) ;;
  1) [ "$1" = late-direct-send ] || { echo 'usage: dispatch-session-settings.sh [late-direct-send]' >&2; exit 2; } ;;
  *) echo 'usage: dispatch-session-settings.sh [late-direct-send]' >&2; exit 2 ;;
esac
if [ "$#" -eq 1 ]; then
  anthropic_key= openai_key= anthropic_url= openai_url=
fi
nats_version=v2.15.4

root=$(cd "$(dirname "$0")/../.." && pwd)
nats_envoy=$root/packages/envoy
started=$SECONDS
evidence=${SESSION_SETTINGS_EVIDENCE_DIR:-$(mktemp -d "${TMPDIR:-/tmp}/legion-e2e-session-settings-evidence.XXXXXXXX")}
mkdir -p "$evidence/logs" "$evidence/checks"
# shellcheck source-path=SCRIPTDIR source=lib/transcript.sh
. "$root/scripts/e2e/lib/transcript.sh"
transcript_to "$evidence/transcript.log"

work=$(mktemp -d "${TMPDIR:-/tmp}/legion-e2e-session-settings.$$.XXXXXXXX")
export LEGION_E2E_RUN=$work
driver=$root/scripts/e2e/lib/dispatch-session-settings.ts
check=setup
timeout_hook=
nats_pid=
listener_pid=
dispatch_pid=
holder_pid=
model_pid=
database=
database_created=

note() { echo "   $*"; }
fail() { echo "FAIL $check: $*" >&2; exit 1; }
# shellcheck source-path=SCRIPTDIR source=lib/rig.sh
. "$root/scripts/e2e/lib/rig.sh"
# shellcheck source-path=SCRIPTDIR source=../../packages/envoy/scripts/lib/nats-host.sh
. "$root/packages/envoy/scripts/lib/nats-host.sh"
# shellcheck source-path=SCRIPTDIR source=lib/run-verdict.sh
. "$root/scripts/e2e/lib/run-verdict.sh"
# shellcheck source-path=SCRIPTDIR source=lib/dispatch-identity.sh
. "$root/scripts/e2e/lib/dispatch-identity.sh"
# shellcheck source-path=SCRIPTDIR source=lib/omp-home.sh
. "$root/scripts/e2e/lib/omp-home.sh"
# shellcheck source-path=SCRIPTDIR source=lib/model-endpoint.sh
. "$root/scripts/e2e/lib/model-endpoint.sh"
# shellcheck source-path=SCRIPTDIR source=lib/nats-server.sh
. "$root/scripts/e2e/lib/nats-server.sh"

stop_omp() {
  names_dir "$work" "${run_marks[@]}" "$1" || return 0
  signalable "$1" || return 0
  kill -CONT "$1" 2>/dev/null || true
  stop_pid "$1"
}

cleanup() {
  local status=$? pid start
  trap '' HUP
  set +e
  if [ -f "$work/omp.pids" ]; then
    while read -r pid start; do
      [ -z "$start" ] || started_at[$pid]=$start
      stop_omp "$pid"
    done <"$work/omp.pids"
  fi
  stop_pid "$dispatch_pid"
  stop_pid "$listener_pid"
  stop_pid "$dispatch_identity_issuer_pid"
  stop_pid "$holder_pid"
  stop_pid "$model_pid"
  stop_pid "$nats_pid"
  release_nats_host
  if [ -n "$database_created" ]; then
    psql_env LEGION_TEST_PG_DSN -X -q -v ON_ERROR_STOP=1 -c "drop database if exists \"$database\" with (force)" >/dev/null ||
      echo "could not drop database $database; drop it by hand" >&2
  fi
  rm -rf "$work"
  run_verdict "$status" \
    "dispatch session settings e2e: PASS in $((SECONDS - started))s (evidence: $evidence)" \
    "dispatch session settings e2e: FAIL at $check after $((SECONDS - started))s (evidence: $evidence)"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

echo "== setup"
[ -n "${LEGION_TEST_PG_DSN:+set}" ] ||
  fail "LEGION_TEST_PG_DSN is required: a loopback PostgreSQL with pgvector (postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable) the run creates its own database in. This script starts no database; docs/solutions/testing/the-real-dispatch-stack-runs-inside-a-legion-pod-with-no-postgres-no-docker-and-no-root-INFRA-42.md starts one without root."
for tool in go bun jq curl psql tar python3 perl; do
  command -v "$tool" >/dev/null || fail "$tool is required and is not on PATH"
done
database=legion_e2e_session_settings_$$_$(od -An -N3 -tx1 /dev/urandom | tr -d ' \n')
database_url=''
run_database_url_env database_url LEGION_TEST_PG_DSN "$database" "the run creates and drops a database there" || fail "$database_url"
omp=${LEGION_TEST_OMP:-$(command -v omp || true)}
if [ -z "$omp" ] && [ -x /opt/omp/bin/omp ]; then omp=/opt/omp/bin/omp; fi
[ -n "$omp" ] || fail "LEGION_TEST_OMP is required: no omp is on PATH and the worker image's /opt/omp/bin/omp is absent"
[ -x "$omp" ] || fail "LEGION_TEST_OMP names $omp, which is not an executable file"
if [ "$#" -eq 1 ]; then
  models=(rig-receipt-proof/receipt-check rig-broken/broken-model)
else
  read -r -a models <<<"${SESSION_SETTINGS_MODELS:-anthropic/claude-haiku-5-5 openai/gpt-5-nano}"
fi
[ "${#models[@]}" -eq 2 ] && [ "${models[0]}" != "${models[1]}" ] ||
  fail "SESSION_SETTINGS_MODELS must name two different provider/id models, not '${SESSION_SETTINGS_MODELS:-}'"
for model in "${models[@]}"; do
  [[ $model =~ ^[A-Za-z0-9._-]+/[^[:space:]]+$ ]] || fail "SESSION_SETTINGS_MODELS holds '$model', which is not provider/id"
  case ${model%%/*} in
    anthropic) [ -n "$anthropic_key" ] || fail "ANTHROPIC_API_KEY is required for $model (SESSION_SETTINGS_MODELS)" ;;
    openai) [ -n "$openai_key" ] || fail "OPENAI_API_KEY is required for $model (SESSION_SETTINGS_MODELS)" ;;
  esac
done
refusal=${anthropic_url:+$(model_base_url_refusal "$anthropic_url")}
[ -z "$refusal" ] || fail "SESSION_SETTINGS_ANTHROPIC_BASE_URL $refusal"
refusal=${openai_url:+$(model_base_url_refusal "$openai_url")}
[ -z "$refusal" ] || fail "SESSION_SETTINGS_OPENAI_BASE_URL $refusal"
chromium=${SESSION_SETTINGS_CHROMIUM:-/usr/bin/chromium}
[ -x "$chromium" ] || fail "SESSION_SETTINGS_CHROMIUM names $chromium, which is not an executable file; name the Chromium Playwright launches"
require_nats_server
note "Oh My Pi $omp ($("$omp" --version 2>/dev/null | head -1)); Chromium $chromium"
note "models ${models[0]} (the profile's default) and ${models[1]}; LEGION_TEST_PG_DSN set (not printed)"
note "keys: ANTHROPIC_API_KEY ${#anthropic_key} chars, OPENAI_API_KEY ${#openai_key} chars (passed to Oh My Pi only)"
anthropic_url_note='unset' openai_url_note='unset'
[ -z "$anthropic_url" ] || anthropic_url_note='set'
[ -z "$openai_url" ] || openai_url_note='set'
note "base URLs: SESSION_SETTINGS_ANTHROPIC_BASE_URL $anthropic_url_note, SESSION_SETTINGS_OPENAI_BASE_URL $openai_url_note (a set one is its provider's baseUrl in models.yml; neither is printed)"

(cd "$root" && bun install --frozen-lockfile --ignore-scripts >"$evidence/logs/bun-install.log" 2>&1) || fail "bun install failed; see $evidence/logs/bun-install.log"
(cd "$root/packages/contracts" && bun run build >"$evidence/logs/build-contracts.log" 2>&1) || fail "@legion/contracts did not build; see $evidence/logs/build-contracts.log"
(cd "$root/packages/envoy" && go build -o "$work/envoy-listener" ./cmd/listener && go build -tags testhooks -o "$work/dispatch" ./cmd/dispatch &&
  go build -o "$work/fixturebuckets" ./internal/testnats/cmd/fixturebuckets) >"$evidence/logs/build-go.log" 2>&1 ||
  fail "the listener, Dispatch or fixturebuckets did not build; see $evidence/logs/build-go.log"
(cd "$root/packages/dispatch" && bun run build:web >"$evidence/logs/build-web.log" 2>&1) || fail "the SPA did not build; see $evidence/logs/build-web.log"
tarball=$(bash "$root/scripts/e2e/lib/pack-plugin.sh" pi-envoy "$work/pack" 2>"$evidence/logs/pack-pi-envoy.log") ||
  fail "pi-envoy did not pack; see $evidence/logs/pack-pi-envoy.log"
mkdir -p "$work/pi-envoy"
tar xzf "$tarball" -C "$work/pi-envoy" --strip-components=1
note "pi-envoy $(jq -r .version "$work/pi-envoy/package.json") from this checkout"

mkdir -p "$work/nats-store"
claim_nats_host "$work/bin" || fail "no loopback address could be claimed for NATS (above)"
: >"$evidence/logs/nats.log"
start_process nats "$nats_bin" -js -a "$nats_host" -p -1 -sd "$work/nats-store"
until_true 60 "the nats-server to be ready" grep -q 'Server is ready' "$evidence/logs/nats.log"
nats_url="nats://$nats_host:$(awk -F: '/Listening for client connections on/ {print $NF; exit}' "$evidence/logs/nats.log")"
provision_fixture_buckets "$work/fixturebuckets" "$nats_url" "$evidence/logs/fixturebuckets.log"

psql_env LEGION_TEST_PG_DSN -X -q -v ON_ERROR_STOP=1 -c "create database \"$database\"" >/dev/null || fail "could not create database $database in LEGION_TEST_PG_DSN"
database_created=1

(umask 077 &&
  od -An -N24 -tx1 /dev/urandom | tr -d ' \n' >"$work/envoy-token" &&
  od -An -N24 -tx1 /dev/urandom | tr -d ' \n' >"$work/dispatch-token" &&
  printf 'Authorization: Bearer %s\n' "$(cat "$work/envoy-token")" >"$work/envoy-auth-header")
listener() { curl -fsS -H "@$work/envoy-auth-header" "$@"; }
envoy_port="" dispatch_port=""
dispatch_identity_start
listener_settings=(PATH="$PATH" HOME=/nonexistent LEGION_E2E_RUN="$work"
  ENVOY_API_TOKEN="$(cat "$work/envoy-token")" ENVOY_LISTEN_HOST=127.0.0.1
  ENVOY_MACHINE_ID="legion-e2e-session-settings-$$" NATS_URLS="$nats_url"
  "${dispatch_identity_listener_env[@]}")
setting_flags "${listener_settings[@]}"
start_held listener envoy_port ENVOY_LISTEN_FD "${setting_flags[@]}" \
  --env 'PORT={port}' -- "$work/envoy-listener"
until_true 60 "the Envoy listener" listener "http://127.0.0.1:$envoy_port/v1/sessions"
case $- in *x*) dispatch_start_traced=1 ;; *) dispatch_start_traced=0 ;; esac
set +x
dispatch_settings=(PATH="$PATH" HOME=/nonexistent LEGION_E2E_RUN="$work"
  XDG_CONFIG_HOME=/nonexistent XDG_DATA_HOME=/nonexistent
  DATABASE_URL="$database_url" DISPATCH_AGENT_TOKEN="$(cat "$work/dispatch-token")"
  DISPATCH_IDENTITY=header:X-Dispatch-User DISPATCH_IDENTITY_HEADER_TRUSTED=1
  DISPATCH_LISTEN_HOST=127.0.0.1
  DISPATCH_SIGNING_KEY="$(od -An -N32 -tx1 /dev/urandom | tr -d ' \n')"
  DISPATCH_WEB_DIST="$root/packages/dispatch/web/dist" ENVOY_URL="http://127.0.0.1:$envoy_port"
  ENVOY_TOKEN="$(cat "$work/envoy-token")" NATS_URLS="$nats_url"
  "${dispatch_identity_dispatch_env[@]}")
setting_flags "${dispatch_settings[@]}"
start_held dispatch dispatch_port DISPATCH_LISTEN_FD "${setting_flags[@]}" \
  --env 'DISPATCH_PORT={port}' --env 'DISPATCH_SERVER_URL=http://127.0.0.1:{port}' -- \
  "$work/dispatch"
((dispatch_start_traced == 0)) || set -x
until_true 120 "Dispatch to serve, with NATS" sh -c "curl -fsS http://127.0.0.1:$dispatch_port/healthz | jq -e '.ok and .nats'"

start_process holder python3 -c 'import socket, sys, time
s = socket.socket()
s.bind(("127.0.0.1", 0))
with open(sys.argv[1], "w") as port:
    print(s.getsockname()[1], file=port)
time.sleep(1e9)' "$work/broken-port"
until_true 30 "the broken provider's port to be held" test -s "$work/broken-port"
broken_port=$(cat "$work/broken-port")

model_port=
if [ "$#" -eq 1 ]; then
  start_process model bun "$root/scripts/e2e/lib/live-stop-model.ts" "$work/model-port" "$evidence/model-requests.jsonl"
  until_true 15 "the local model to report its port" test -s "$work/model-port"
  model_port=$(cat "$work/model-port")
fi

natives=$(omp_natives_dir)
mkdir -p "$natives" "$work/home/.omp" "$work/agent" "$work/session" "$work/tmp"
ln -sfT "$natives" "$work/home/.omp/natives"
models_yml() {
  cat <<EOF
providers:
  rig-broken:
    baseUrl: http://127.0.0.1:$broken_port/v1
    api: openai-completions
    apiKey: rig-broken-literal-key
    models:
      - id: broken-model
        name: Rig broken model
EOF
  if [ -n "$model_port" ]; then
    cat <<EOF
  rig-receipt-proof:
    baseUrl: http://127.0.0.1:$model_port/v1
    api: openai-completions
    apiKey: receipt-proof-fixture-key
    models:
      - id: receipt-check
        name: Receipt proof model
EOF
  fi
  [ -z "$1" ] || printf '  anthropic:\n    baseUrl: %s\n' "$1"
  [ -z "$2" ] || printf '  openai:\n    baseUrl: %s\n' "$2"
}
models_yml "$anthropic_url" "$openai_url" >"$work/agent/models.yml"
{
  echo "defaultThinkingLevel: low"
  echo "modelRoles:"
  for role in default smol slow vision plan commit tiny task advisor review oracle deep; do
    echo "  $role: ${models[0]}"
  done
  echo "retry:"
  echo "  fallbackChains:"
  echo "    rig-broken/broken-model:"
  echo "      - ${models[0]}"
} >"$work/agent/config.yml"
models_yml "${anthropic_url:+SESSION_SETTINGS_ANTHROPIC_BASE_URL}" "${openai_url:+SESSION_SETTINGS_OPENAI_BASE_URL}" \
  >"$evidence/logs/models.yml"
cp "$work/agent/config.yml" "$evidence/logs/"

jq -n --arg work "$work" --arg evidence "$evidence" --arg omp "$omp" --arg chromium "$chromium" \
  --arg dispatch "http://127.0.0.1:$dispatch_port" --arg envoy "http://127.0.0.1:$envoy_port" --arg nats "$nats_url" \
  --arg a "${models[0]}" --arg b "${models[1]}" --arg plugin "$work/pi-envoy" '{
    work: $work, evidence: $evidence, omp: $omp, chromium: $chromium, dispatchUrl: $dispatch,
    envoyUrl: $envoy, natsUrl: $nats, models: [$a, $b], plugin: $plugin,
    home: ($work + "/home"), agentDir: ($work + "/agent"), sessionCwd: ($work + "/session"),
    tmp: ($work + "/tmp"), envoyTokenFile: ($work + "/envoy-token"),
    dispatchTokenFile: ($work + "/dispatch-token"), pidFile: ($work + "/omp.pids"),
    defaultLevel: "low", unkeyedModel: "google/gemini-2.5-flash"
  }' >"$work/rig.json"
note "NATS $nats_url, listener port $envoy_port, Dispatch port $dispatch_port, database $database, broken provider port $broken_port"
note "setup took $((SECONDS - started))s"

check=checks
ANTHROPIC_API_KEY=$anthropic_key OPENAI_API_KEY=$openai_key bun "$driver" run "$work/rig.json" "$@" ||
  fail "the driver failed (the failing check is named above)"
run_end
