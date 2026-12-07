#!/usr/bin/env bash
# Live proof for stopping a turn. Run on Linux with Go, Bun, Git history, Chromium, the
# pinned Oh My Pi and a loopback LEGION_TEST_PG_DSN with pgvector. Claude checks use a real gateway.
# LIVE_STOP_OLD_WEB_COMMIT is required: use the production Dispatch healthz commit.
# See scripts/e2e/docs/dispatch-live-stop.md for comparison builds, check selection and evidence.
set +x
set -euo pipefail
umask 077

# Only rig inputs and the tool lookup survive. In particular, no pane identity, proxy,
# provider key, PostgreSQL override or user configuration reaches a service or browser.
for name in $(compgen -e); do
  case $name in
    PATH | HOME | XDG_CACHE_HOME | TMPDIR | LEGION_TEST_PG_DSN | LEGION_E2E_NATS_BIN | LEGION_TEST_OMP | LIVE_STOP_ONLY | LIVE_STOP_BASE_COMMIT | LIVE_STOP_OLD_WEB_COMMIT | LIVE_STOP_RELEASED_PI_ENVOY | LIVE_STOP_CHROMIUM | LIVE_STOP_BUILD_CACHE) ;;
    LIVE_STOP_CLAUDE_GATEWAY | ANTHROPIC_BASE_URL | LIVE_STOP_CLAUDE_KEY_FILE | LIVE_STOP_CLAUDE_MODEL | LIVE_STOP_CLAUDE_TMUX | LIVE_STOP_CLAUDE_KIND) ;;
    *) unset "$name" ;;
  esac
done
export -n LEGION_TEST_PG_DSN
# Retain the route and key-file path as shell inputs, never exported to builds or Chromium.
claude_gateway=${LIVE_STOP_CLAUDE_GATEWAY:-${ANTHROPIC_BASE_URL:-}}
claude_key_file=${LIVE_STOP_CLAUDE_KEY_FILE:-/var/run/model-gateway-key/key}
unset ANTHROPIC_BASE_URL LIVE_STOP_CLAUDE_GATEWAY LIVE_STOP_CLAUDE_KEY_FILE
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
sha256sum -- "$omp" >"$evidence/omp-executable.sha256"
printf '%s\n' "$omp" >"$evidence/omp-executable-path.txt"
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
for part in dispatch-live-stop live-stop-claude live-stop-model live-stop-stand-in session-settings-omp session-settings-services; do
  cp -- "$root/scripts/e2e/lib/$part.ts" "$work/head/scripts/e2e/lib/"
done
cp -- "$root/scripts/e2e/claude-bridge-stop-probe.ts" "$work/head/scripts/e2e/"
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
    go build -ldflags "-X main.buildCommit=$head" -o "$work/dispatch" ./cmd/dispatch
) >"$evidence/logs/build-go.log" 2>&1 || fail 'Dispatch or the listener did not build; see build-go.log'

# Claude runs are opt-in, leaving every existing Oh My Pi check and its model unchanged.
claude_manifest=null
if [[ ,${LIVE_STOP_ONLY:-}, == *,claude-* ]]; then
  check=claude-builds
  [ -n "$claude_gateway" ] || fail 'set LIVE_STOP_CLAUDE_GATEWAY or ANTHROPIC_BASE_URL for real Claude'
  [ -r "$claude_key_file" ] || fail 'LIVE_STOP_CLAUDE_KEY_FILE must name the mounted model key file'
  command -v bunx >/dev/null || fail 'bunx is required for the exact Claude Code pin'
  claude_pin=$(jq -er '.dependencies["@anthropic-ai/claude-code"]' "$work/head/packages/daemon/docker/claude-code/package.json")
  claude_base=5b588242a2ecb93bbdec78643e035dfe5dfa0dc0
  claude_model=${LIVE_STOP_CLAUDE_MODEL:-claude-haiku-4-5}
  claude_tmux=${LIVE_STOP_CLAUDE_TMUX:-}
  claude_tmux_version=unused
  if [[ ${LIVE_STOP_ONLY:-} == *tmux* || ${LIVE_STOP_CLAUDE_KIND:-bridge} == tmux ]]; then
    if [ -z "$claude_tmux" ]; then
      TMUX_BUILD_PREFIX="$work/tmux" bash "$work/head/scripts/e2e/lib/build-tmux.sh" >"$evidence/logs/tmux-build.log" 2>&1 ||
        fail 'tmux did not build; see tmux-build.log'
      claude_tmux=$work/tmux/bin/tmux
    fi
    [ -x "$claude_tmux" ] || fail 'LIVE_STOP_CLAUDE_TMUX must name the private tmux 3.5a executable'
    claude_tmux_version=$("$claude_tmux" -V)
    [ "$claude_tmux_version" = 'tmux 3.5a' ] || fail 'the Claude proof requires tmux 3.5a'
  fi
  bunx_bin=$(command -v bunx)
  (
    cd -- "$work/head" &&
      bun packages/claude-envoy/scripts/build.ts --out "$work/claude-plugin-head" &&
      cd packages/daemon && go build -o "$work/legion-head" ./cmd/legion
  ) >"$evidence/logs/claude-head-build.log" 2>&1 || fail 'the head Claude plugin or bridge did not build'
  if [[ ${LIVE_STOP_ONLY:-} == *claude-base-* ]]; then
    archive "$claude_base" "$work/claude-base"
    install_tree claude-base
    (
      cd -- "$work/claude-base" &&
        bun packages/claude-envoy/scripts/build.ts --out "$work/claude-plugin-base" &&
        cd packages/daemon && go build -o "$work/legion-base" ./cmd/legion
    ) >"$evidence/logs/claude-base-build.log" 2>&1 || fail 'the pre-change Claude plugin or bridge did not build'
  fi
  if [[ ${LIVE_STOP_ONLY:-} == *claude-released-plugin* ]]; then
    git -C "$root" ls-remote --tags origin 'refs/tags/claude-envoy-v*' >"$work/claude-tags"
    newest=$(cut -f2 "$work/claude-tags" | sort -V |
      jq -Rsr 'split("\n") | map(select(test("^refs/tags/claude-envoy-v[0-9]+\\.[0-9]+\\.[0-9]+$"))) | last // empty')
    [ -n "$newest" ] || fail 'the remote has no stable claude-envoy release'
    claude_release_commit=$(jq -Rsr --arg tag "$newest" \
      'split("\n") | map(split("\t")) | map(select(.[1] == ($tag + "^{}") or .[1] == $tag)) | last | .[0]' \
      "$work/claude-tags")
    [[ $claude_release_commit =~ ^[0-9a-f]{40}$ ]] || fail 'the released Claude tag names no commit'
    claude_release_tag=${newest#refs/tags/}
    claude_release_version=${claude_release_tag#claude-envoy-v}
    claude_release_asset=sjawhar-claude-envoy-$claude_release_version.tgz
    claude_release_url="https://github.com/cybermonklabs/legion/releases/download/$claude_release_tag/$claude_release_asset"
    printf '%s %s\n%s\n' "$newest" "$claude_release_commit" "$claude_release_url" >"$evidence/claude-release.txt"
    curl --fail --silent --show-error --location --max-time 120 \
      "$claude_release_url" -o "$work/$claude_release_asset" >"$evidence/logs/claude-released-package.log" 2>&1 ||
      fail 'the published Claude package did not download; see claude-released-package.log'
    sha256sum -- "$work/$claude_release_asset" >"$evidence/claude-released-package.sha256" ||
      fail 'could not checksum the published Claude package'
    mkdir -p "$work/claude-plugin-released"
    tar -xzf "$work/$claude_release_asset" --strip-components=1 -C "$work/claude-plugin-released" \
      >>"$evidence/logs/claude-released-package.log" 2>&1 ||
      fail 'the published Claude package did not extract; see claude-released-package.log'
    jq -e --arg version "$claude_release_version" \
      '.name == "@sjawhar/claude-envoy" and .version == $version' \
      "$work/claude-plugin-released/package.json" >/dev/null ||
      fail "the published Claude package manifest does not match @sjawhar/claude-envoy@$claude_release_version"
  fi
  if [[ ${LIVE_STOP_ONLY:-} == *claude-tmux-note-control* ]]; then
    archive "$head" "$work/note-control"
    install_tree note-control
    writer=packages/claude-envoy/hooks/mod-writer.ts
    bun "$work/head/scripts/e2e/lib/live-stop-claude.ts" remove-note "$work/note-control/$writer"
    mutation_status=0
    git diff --no-index -- "$work/head/$writer" "$work/note-control/$writer" >"$evidence/note-only-mutation.diff" ||
      mutation_status=$?
    [ "$mutation_status" = 1 ] || fail 'the note-only mutation produced no exact diff'
    (cd -- "$work/note-control" &&
      bun packages/claude-envoy/scripts/build.ts --out "$work/claude-plugin-no-note") \
      >"$evidence/logs/claude-note-control-build.log" 2>&1 || fail 'the note-only control did not build'
  fi
  printf 'head %s\nbase %s\nClaude %s\nmodel %s\ntmux %s (%s)\n' \
    "$head" "$claude_base" "$claude_pin" "$claude_model" "$claude_tmux" "$claude_tmux_version" >"$evidence/claude-build-inputs.txt"
  sha256sum -- "$work/legion-head" "$work/head/packages/claude-envoy/hooks/mod-writer.ts" \
    >>"$evidence/claude-build-inputs.txt"
  claude_manifest=$(jq -n --arg work "$work" --arg tmp "$scratch" --arg pin "$claude_pin" \
    --arg bunx "$bunx_bin" --arg tmux "$claude_tmux" --arg model "$claude_model" \
    --arg gateway "$claude_gateway" --arg key "$claude_key_file" '{
      tmpRoot: $tmp, pin: $pin, bunx: $bunx, tmux: $tmux, model: $model,
      gateway: $gateway, keyFile: $key, headBridge: ($work + "/legion-head"),
      baseBridge: ($work + "/legion-base"), plugin: ($work + "/claude-plugin-head"),
      basePlugin: ($work + "/claude-plugin-base"), releasedPlugin: ($work + "/claude-plugin-released"),
      noteControlPlugin: ($work + "/claude-plugin-no-note")
    }')
fi

check=services
start_process nats "$nats_bin" -js -a 127.0.0.1 -p -1 -sd "$work/nats-store"
until_true 60 'NATS to be ready' grep -q 'Server is ready' "$evidence/logs/nats.log"
nats_url="nats://127.0.0.1:$(report_port "$evidence/logs/nats.log" 'Listening for client connections on [^ ]*:')"
[[ $nats_url =~ ^nats://127\.0\.0\.1:[0-9]+$ ]] || fail 'NATS did not report its loopback port'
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
  --arg envoy "$envoy_url" --arg nats "$nats_url" --arg released "$release_dir" \
  --argjson claude "$claude_manifest" '{
    work: $work, evidence: $evidence, omp: $omp, chromium: $chromium, dispatchUrl: $dispatch,
    oldDispatchUrl: $old, envoyUrl: $envoy, natsUrl: $nats, releasedPlugin: $released,
    claude: $claude,
    plugin: ($work + "/plugin-head"), basePlugin: ($work + "/plugin-base"),
    home: ($work + "/home"), agentDir: ($work + "/agent"), sessionCwd: ($work + "/session"),
    tmp: ($work + "/tmp"), envoyTokenFile: ($work + "/envoy-token"),
    dispatchTokenFile: ($work + "/dispatch-token"), pidFile: ($work + "/omp.pids")
  }' >"$work/rig.json"
note "NATS $nats_url, listener $envoy_url, Dispatch ports $dispatch_port and $old_dispatch_port, model port $model_port"
check=checks
bun "$work/head/scripts/e2e/lib/dispatch-live-stop.ts" "$work/rig.json" || fail 'the driver failed (see the named check above)'
run_end
