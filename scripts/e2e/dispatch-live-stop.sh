#!/usr/bin/env bash
# Live proof for stopping a turn. Run on Linux with Go, Bun, Git history, Chromium, the
# pinned Oh My Pi and a loopback LEGION_TEST_PG_DSN with pgvector. No provider key is used.
# LIVE_STOP_OLD_WEB_COMMIT is required: use the production Dispatch healthz commit.
# See scripts/e2e/README.md for comparison builds, check selection and evidence.
set +x
set -euo pipefail
umask 077

# Only rig inputs and the tool lookup survive. In particular, no pane identity, proxy,
# provider key, PostgreSQL override or user configuration reaches a service or browser.
for name in $(compgen -e); do
  case $name in
    PATH | HOME | XDG_CACHE_HOME | TMPDIR | LEGION_TEST_PG_DSN | LEGION_E2E_NATS_BIN | LEGION_TEST_OMP | LIVE_STOP_ONLY | LIVE_STOP_BASE_COMMIT | LIVE_STOP_OLD_WEB_COMMIT | LIVE_STOP_RELEASED_PI_ENVOY | LIVE_STOP_CHROMIUM | LIVE_STOP_BUILD_CACHE) ;;
    *) unset "$name" ;;
  esac
done
export -n LEGION_TEST_PG_DSN
root=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.." && pwd -P)
started=$SECONDS
check=setup
note() { printf '   %s\n' "$*"; }
fail() { printf 'FAIL %s: %s\n' "$check" "$*" >&2; exit 1; }

scratch=$(realpath -- "${TMPDIR:-/tmp}")
cache=${LIVE_STOP_BUILD_CACHE:-}
if [ -n "$cache" ]; then
  cache=$(realpath -e -- "$cache") || fail 'LIVE_STOP_BUILD_CACHE must be an existing directory under TMPDIR'
  [[ -d $cache && $cache == "$scratch/"* ]] || fail 'LIVE_STOP_BUILD_CACHE must be an existing directory under TMPDIR'
fi
work=$(mktemp -d "$scratch/legion-e2e-live-stop.XXXXXXXX")
evidence=$(mktemp -d "$scratch/legion-e2e-live-stop-evidence.XXXXXXXX")
mkdir -p "$evidence/logs" "$evidence/checks" "$evidence/sessions"
# shellcheck source-path=SCRIPTDIR source=lib/omp-home.sh
. "$root/scripts/e2e/lib/omp-home.sh"
natives=$(omp_natives_dir)
tool_home=${HOME:-}
unset XDG_CACHE_HOME
export HOME="$work/home" TMPDIR="$work/tmp" LEGION_E2E_RUN="$work"
cache=${cache:-$work/cache}
export GOCACHE="$cache/go-build" GOMODCACHE="$cache/go-mod" BUN_INSTALL_CACHE_DIR="$cache/bun"
export GOFLAGS=-modcacherw
export CGO_ENABLED=0
export GOMAXPROCS=2
export GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_GLOBAL=/dev/null
mkdir -p "$HOME/.omp/natives" "$TMPDIR" "$work/bin" "$work/session" "$work/agent"

# shellcheck source-path=SCRIPTDIR source=lib/transcript.sh
. "$root/scripts/e2e/lib/transcript.sh"
transcript_to "$evidence/transcript.log"
timeout_hook=
# shellcheck source-path=SCRIPTDIR source=lib/rig.sh
. "$root/scripts/e2e/lib/rig.sh"
# shellcheck source-path=SCRIPTDIR source=lib/run-verdict.sh
. "$root/scripts/e2e/lib/run-verdict.sh"
# shellcheck source-path=SCRIPTDIR source=lib/dispatch-identity.sh
. "$root/scripts/e2e/lib/dispatch-identity.sh"

nats_pid='' listener_pid='' dispatch_pid='' old_dispatch_pid='' model_pid='' database_created=''
cleanup() {
  local status=$? pid start
  set +e
  if [ -f "$work/omp.pids" ]; then
    while read -r pid start; do
      if [ -n "$start" ] && names_dir "$work" "${run_marks[@]}" "$pid"; then
        started_at[$pid]=$start
        stop_pid "$pid"
      fi
    done <"$work/omp.pids"
  fi
  stop_pid "$old_dispatch_pid"
  stop_pid "$dispatch_pid"
  stop_pid "$listener_pid"
  stop_pid "$dispatch_identity_issuer_pid"
  stop_pid "$model_pid"
  stop_pid "$nats_pid"
  if [ -n "$database_created" ]; then
    psql_env LEGION_TEST_PG_DSN -Xq -v ON_ERROR_STOP=1 -c "drop database \"$database\" with (force)" >"$evidence/logs/drop-database.log" 2>&1 || {
      printf 'Could not drop the rig database %s; see drop-database.log\n' "$database" >&2
      status=1
    }
  fi
  rm -rf -- "$work" || status=1
  run_verdict "$status" \
    "dispatch live Stop e2e: PASS in $((SECONDS - started))s (evidence: $evidence)" \
    "dispatch live Stop e2e: FAIL at $check after $((SECONDS - started))s (evidence: $evidence)"
}
trap cleanup EXIT
trap 'exit 129' HUP
trap 'exit 130' INT
trap 'exit 143' TERM

echo '== setup'
note "evidence: $evidence"
for tool in bun go git jq curl psql tar python3; do
  command -v "$tool" >/dev/null || fail "$tool is not on PATH"
done
[ -n "${LEGION_TEST_PG_DSN:-}" ] || fail 'LEGION_TEST_PG_DSN must name a loopback PostgreSQL with pgvector'
[ -n "${LIVE_STOP_OLD_WEB_COMMIT:-}" ] || fail 'LIVE_STOP_OLD_WEB_COMMIT must name the production Dispatch healthz commit'
head=$(git -C "$root" rev-parse HEAD)
base=${LIVE_STOP_BASE_COMMIT:-$(git -C "$root" merge-base HEAD origin/main)}
base=$(git -C "$root" rev-parse --verify "$base^{commit}") || fail 'no base commit; set LIVE_STOP_BASE_COMMIT'
old_web=$(git -C "$root" rev-parse --verify "$LIVE_STOP_OLD_WEB_COMMIT^{commit}") || fail 'LIVE_STOP_OLD_WEB_COMMIT is not in this checkout'
released=${LIVE_STOP_RELEASED_PI_ENVOY:-21.71.0}
[[ $released =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]] || fail 'LIVE_STOP_RELEASED_PI_ENVOY must be an exact release version'
tag=pi-envoy-v$released
if [ "$released" = 21.71.0 ]; then
  released_commit=3e331b0a103d8df92610595d1b49761c4bcf3ce9
else
  released_commit=$(git -C "$root" rev-parse --verify "refs/tags/$tag^{commit}") || fail "load the $tag tag before overriding the released plugin"
fi
omp=${LEGION_TEST_OMP:-/opt/omp/bin/omp}
chromium=${LIVE_STOP_CHROMIUM:-/usr/local/bin/chromium}
nats_bin=${LEGION_E2E_NATS_BIN:-$work/bin/nats-server}
[ -x "$omp" ] || fail "LEGION_TEST_OMP is not executable: $omp"
[ -x "$chromium" ] || fail "LIVE_STOP_CHROMIUM is not executable: $chromium"
omp=$(realpath -- "$omp")
chromium=$(realpath -- "$chromium")
database=legion_e2e_live_stop_$$_${work##*.}
database_url=''
run_database_url_env database_url LEGION_TEST_PG_DSN "$database" 'the run creates and drops a database there' || fail "$database_url"
if [ -z "${LEGION_E2E_NATS_BIN:-}" ]; then
  # Resolve the checkout's Go toolchain, then bypass mise so the install honors GOBIN.
  (
    cd -- "$root" &&
      nats_goroot=$(HOME="$tool_home" GOENV=off go env GOROOT) &&
      GOBIN="$work/bin" GOROOT="$nats_goroot" "$nats_goroot/bin/go" install github.com/nats-io/nats-server/v2@v2.15.1
  ) >"$evidence/logs/build-nats.log" 2>&1 ||
    fail 'nats-server did not build; see build-nats.log or set LEGION_E2E_NATS_BIN'
fi
[ -x "$nats_bin" ] || fail "LEGION_E2E_NATS_BIN is not executable: $nats_bin"
# Read the installed native modules without giving Oh My Pi a writable link to the caller's cache.
if [ -d "$natives" ]; then cp -aL --reflink=auto "$natives/." "$HOME/.omp/natives/"; fi
note "checkout $head, base $base, production SPA $old_web"
note "released @sjawhar/pi-envoy@$released: $tag at $released_commit"
note "Oh My Pi $omp; Chromium $chromium; $("$nats_bin" --version)"

check=builds
archive() {
  mkdir -p "$2"
  git -C "$root" archive "$1" | tar -xf - -C "$2"
}
install_tree() {
  (cd -- "$work/$1" && bun install --frozen-lockfile && cd packages/contracts && bun run build) >"$evidence/logs/deps-$1.log" 2>&1 ||
    fail "$1 dependencies or contracts did not build; see deps-$1.log"
}
web() {
  (cd -- "$work/$1/packages/dispatch" && DISPATCH_BUILD="$2" bun run build:web) >"$evidence/logs/web-$1.log" 2>&1 ||
    fail "$1 SPA did not build; see web-$1.log"
}
pack() {
  local archive_path
  archive_path=$(bash "$work/$1/scripts/e2e/lib/pack-plugin.sh" pi-envoy "$work/pack-$1" 2>"$evidence/logs/pack-$1.log") ||
    fail "$1 plugin did not pack; see pack-$1.log"
  mkdir -p "$work/plugin-$1"
  tar -xzf "$archive_path" --strip-components=1 -C "$work/plugin-$1"
}
archive "$head" "$work/head"
archive "$base" "$work/base"
archive "$old_web" "$work/old-web"
# The driver can be run before its own changes have been committed. Its dependencies and both
# SPAs still come from their respective archived trees, so no build writes into the checkout.
for part in dispatch-live-stop live-stop-model live-stop-stand-in session-settings-omp session-settings-services; do
  cp -- "$root/scripts/e2e/lib/$part.ts" "$work/head/scripts/e2e/lib/"
done
for tree in head base old-web; do install_tree "$tree"; done
web head "$head"
web old-web "$old_web"
pack head
pack base
mkdir -p "$work/released"
printf '{"name":"live-stop-release-fixture","private":true}\n' >"$work/released/package.json"
(cd -- "$work/released" && bun add --exact "@sjawhar/pi-envoy@$released") >"$evidence/logs/released.log" 2>&1 ||
  fail 'the released plugin did not install; see released.log'
release_dir=$work/released/node_modules/@sjawhar/pi-envoy
[ "$(jq -r .version "$release_dir/package.json")" = "$released" ] || fail 'the installed release does not match its pin'
(
  cd -- "$work/head/packages/envoy" &&
    go build -o "$work/envoy-listener" ./cmd/listener &&
    go build -ldflags "-X main.buildCommit=$head" -o "$work/dispatch" ./cmd/dispatch &&
    go build -o "$work/fixturebuckets" ./internal/testnats/cmd/fixturebuckets
) >"$evidence/logs/build-go.log" 2>&1 || fail 'Dispatch, the listener or fixturebuckets did not build; see build-go.log'

check=services
start_process nats "$nats_bin" -js -a 127.0.0.1 -p -1 -sd "$work/nats-store"
until_true 60 'NATS to be ready' grep -q 'Server is ready' "$evidence/logs/nats.log"
nats_url="nats://127.0.0.1:$(report_port "$evidence/logs/nats.log" 'Listening for client connections on [^ ]*:')"
[[ $nats_url =~ ^nats://127\.0\.0\.1:[0-9]+$ ]] || fail 'NATS did not report its loopback port'
# No listener creates a bucket it copies: the run provisions its own server with them
# before the listener starts.
provision_fixture_buckets "$work/fixturebuckets" "$nats_url" "$evidence/logs/fixturebuckets.log"
psql_env LEGION_TEST_PG_DSN -Xq -v ON_ERROR_STOP=1 -c "create database \"$database\"" >"$evidence/logs/create-database.log" 2>&1 ||
  fail 'could not create the rig database; see create-database.log'
database_created=1

od -An -N24 -tx1 /dev/urandom | tr -d ' \n' >"$work/envoy-token"
od -An -N24 -tx1 /dev/urandom | tr -d ' \n' >"$work/dispatch-token"
printf 'Authorization: Bearer %s\n' "$(cat "$work/envoy-token")" >"$work/envoy-auth-header"
signing_key=$(od -An -N32 -tx1 /dev/urandom | tr -d ' \n')
root="$work/head" dispatch_identity_start
listener_port='' dispatch_port='' old_dispatch_port=''
start_held listener listener_port ENVOY_LISTEN_FD -- \
  env -i PATH="$PATH" HOME=/nonexistent LEGION_E2E_RUN="$work" ENVOY_LISTEN_FD=3 ENVOY_API_TOKEN="$(cat "$work/envoy-token")" \
  PORT='{port}' ENVOY_LISTEN_HOST=127.0.0.1 ENVOY_MACHINE_ID="live-stop-$$" NATS_URLS="$nats_url" \
  "${dispatch_identity_listener_env[@]}" "$work/envoy-listener"
envoy_url="http://127.0.0.1:$listener_port"
until_true 60 'the listener to serve' curl -fsS --max-time 2 -H "@$work/envoy-auth-header" "$envoy_url/v1/sessions"
dispatch_ready() {
  curl -fsS --max-time 2 "http://127.0.0.1:$1/healthz" | jq -e '.ok and .nats'
}
start_dispatch() {
  start_held "$1" "$2" DISPATCH_LISTEN_FD -- \
    env -i PATH="$PATH" HOME=/nonexistent LEGION_E2E_RUN="$work" DATABASE_URL="$database_url" \
    DISPATCH_AGENT_TOKEN="$(cat "$work/dispatch-token")" DISPATCH_LISTEN_FD=3 DISPATCH_PORT='{port}' \
    DISPATCH_LISTEN_HOST=127.0.0.1 DISPATCH_IDENTITY=header:X-Dispatch-User DISPATCH_IDENTITY_HEADER_TRUSTED=1 \
    DISPATCH_SERVER_URL='http://127.0.0.1:{port}' DISPATCH_SIGNING_KEY="$signing_key" \
    DISPATCH_WEB_DIST="$work/$3/packages/dispatch/web/dist" ENVOY_URL="$envoy_url" \
    ENVOY_TOKEN="$(cat "$work/envoy-token")" NATS_URLS="$nats_url" \
    "${dispatch_identity_dispatch_env[@]}" "$work/dispatch"
  until_true 120 "$1 to serve with NATS" dispatch_ready "${!2}"
}
start_dispatch dispatch dispatch_port head
start_dispatch old_dispatch old_dispatch_port old-web

start_process model bun "$work/head/scripts/e2e/lib/live-stop-model.ts" "$work/model-port"
until_true 15 'the stand-in model to report its port' test -s "$work/model-port"
model_port=$(cat "$work/model-port")
cat >"$work/agent/models.yml" <<EOF
providers:
  live-stop:
    baseUrl: http://127.0.0.1:$model_port/v1
    api: openai-completions
    apiKey: live-stop-fixture-key
    models:
      - id: rig
        name: Live Stop stand-in
EOF
{
  printf 'defaultThinkingLevel: off\nmodelRoles:\n'
  for role in default smol slow vision plan commit tiny task advisor review oracle deep; do
    printf '  %s: live-stop/rig\n' "$role"
  done
} >"$work/agent/config.yml"

jq -n --arg work "$work" --arg evidence "$evidence" --arg omp "$omp" --arg chromium "$chromium" \
  --arg dispatch "http://127.0.0.1:$dispatch_port" --arg old "http://127.0.0.1:$old_dispatch_port" \
  --arg envoy "$envoy_url" --arg nats "$nats_url" --arg released "$release_dir" '{
    work: $work, evidence: $evidence, omp: $omp, chromium: $chromium, dispatchUrl: $dispatch,
    oldDispatchUrl: $old, envoyUrl: $envoy, natsUrl: $nats, releasedPlugin: $released,
    plugin: ($work + "/plugin-head"), basePlugin: ($work + "/plugin-base"),
    home: ($work + "/home"), agentDir: ($work + "/agent"), sessionCwd: ($work + "/session"),
    tmp: ($work + "/tmp"), envoyTokenFile: ($work + "/envoy-token"),
    dispatchTokenFile: ($work + "/dispatch-token"), pidFile: ($work + "/omp.pids")
  }' >"$work/rig.json"
note "NATS $nats_url, listener $envoy_url, Dispatch ports $dispatch_port and $old_dispatch_port, model port $model_port"
check=checks
bun "$work/head/scripts/e2e/lib/dispatch-live-stop.ts" "$work/rig.json" || fail 'the driver failed (see the named check above)'
run_end
