#!/usr/bin/env bash
# LINUX-2501 c-tool-decision. Run in the remote browser image with a disposable
# loopback LEGION_TEST_PG_DSN (pgvector and pg_textsearch) and both checkouts:
#   "$LEGION_REMOTE_TEST" --ref "$HEAD_COMMIT" --browser --omp \
#     --second-ref e1c9f4d81f5551a8d3ff9a45930fcd12dbe09629 \
#     --artifacts /work/live-requests --script scripts/e2e/dispatch-live-requests.sh approval
# 61 cases and 12 controls share a hard ceiling of 958 scripted responses,
# including titles, summaries and padding. Provider calls: 0.
# EXPECTED_TOKENS=0; no gateway flags or model credentials are needed.
# scripts/e2e/lib/live-requests-model.ts is the loopback endpoint for
# Anthropic /v1/messages (ANTHROPIC_BASE_URL) and Codex /v1/responses (base_url).
# Host environments never inherit a projected key or a non-fixture model URL.
# Stack: scripts/e2e/envoy-session-delivery.sh --services-only (docs/envoy-session-delivery.md).
# Terminal: scripts/e2e/dispatch-live-stop.sh's private lib/build-tmux.sh setup.
set +x
set -euo pipefail
umask 077
fail() { printf 'FAIL approval setup: %s\n' "$*" >&2; exit 2; }
[[ $# == 1 && $1 == approval ]] || fail 'usage: dispatch-live-requests.sh approval'
: "${LEGION_TEST_PG_DSN:?Use the local test database}"
: "${LEGION_TEST_OMP:?Use the pinned Oh My Pi executable}"
: "${RT_SECOND_ROOT:?Pass the fixed pre-R6 --second-ref}"
root=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.." && pwd -P)
old=$(cd -- "$RT_SECOND_ROOT" && pwd -P)
head=$(git -C "$root" rev-parse HEAD)
base=$(git -C "$old" rev-parse HEAD)
[[ $base == e1c9f4d81f5551a8d3ff9a45930fcd12dbe09629 && $head != "$base" ]] || fail 'wrong pre-R6 revision or identical trees'
omp_pin=$(<"$root/.omp-pin")
omp_release=${omp_pin##*@}
omp_reported=$("$LEGION_TEST_OMP" --version)
omp_reported=${omp_reported%%$'\n'*}
[[ $omp_pin == github:cybermonklabs/oh-my-pi@* && $omp_reported == "omp/${omp_release%%-*}" ]] || fail "Oh My Pi $omp_reported does not match $omp_pin"
[[ $(jq -r '.dependencies["@anthropic-ai/claude-code"]' "$root/packages/daemon/docker/claude-code/package.json") == 2.1.311 ]] || fail 'wrong Claude Code pin'
mkdir -p /work/tmp /work/live-requests
scratch=$(mktemp -d /work/tmp/lr.XXXXXXXX)
proof=$(mktemp -d /work/live-requests/approval.XXXXXXXX)
mkdir -p "$scratch/bin" "$scratch/overlays" "$scratch/codex-tmp" "$proof/logs"
legacy=$scratch/old
current=$scratch/head
printf 'head %s\npre-R6 %s\nscripted model limit 958 x 16384\nprovider calls 0\nEXPECTED_TOKENS=0\n' "$head" "$base" | tee "$proof/inputs.txt"
printf 'Oh My Pi %s %s %s\n' "$omp_pin" "$omp_reported" "$(realpath "$LEGION_TEST_OMP")" >>"$proof/inputs.txt"
# shellcheck source=lib/omp-home.sh
. "$root/scripts/e2e/lib/omp-home.sh"
natives=$(omp_natives_dir)
printf 'Evidence: %s\n' "$proof"
pids=()
cleanup() {
  local status=$? pid code
  for pid in "${pids[@]}"; do
    kill -TERM "$pid" 2>/dev/null || true
    code=0
    wait "$pid" || code=$?
    if [[ $code != 143 ]]; then
      printf 'FAIL local stack teardown: %s exited %s\n' "$pid" "$code" >&2
      status=1
    fi
  done
  printf '%s\n' "$status" >"$proof/exit"
  exit "$status"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
install=()
if [[ -x /work/bin/rt-npm-cache ]]; then install=(/work/bin/rt-npm-cache); fi
for tree in "$root" "$old"; do
  (cd -- "$tree" && "${install[@]}" bun install --frozen-lockfile) >>"$proof/logs/dependencies.log" 2>&1
  (cd -- "$tree/packages/contracts" && bun run build) >>"$proof/logs/contracts.log" 2>&1
done
if [[ -z ${LEGION_TEST_CLAUDE:-} ]]; then
  mkdir "$scratch/claude"
  "${install[@]}" bun add --cwd "$scratch/claude" --exact --no-save '@anthropic-ai/claude-code-linux-x64@2.1.311' >"$proof/logs/claude.log" 2>&1
  LEGION_TEST_CLAUDE=$scratch/claude/node_modules/@anthropic-ai/claude-code-linux-x64/claude
fi
printf '%s  %s\n' 86dc1fcc69498159eaf15f446613e847010f9036bfbbdffd4c49350be8489ada "$LEGION_TEST_CLAUDE" |
  sha256sum --check || fail 'expected the pinned native Linux x64 package/claude, not a launcher'
[[ $("$LEGION_TEST_CLAUDE" --version) == '2.1.311 (Claude Code)' ]] || fail 'wrong Claude Code version'
tmux=${LIVE_STOP_CLAUDE_TMUX:-}
if [[ -z $tmux ]]; then
  TMUX_BUILD_PREFIX="$scratch/tmux" bash "$root/scripts/e2e/lib/build-tmux.sh" >"$proof/logs/tmux.log" 2>&1
  tmux=$scratch/tmux/bin/tmux
fi
[[ $("$tmux" -V) == 'tmux 3.5a' ]] || fail 'wrong tmux version'
ln -s "$(realpath "$tmux")" "$scratch/bin/tmux"
# shellcheck source=../../packages/dispatch/e2e/acceptance/outside-agent-codex-install.sh
. "$root/packages/dispatch/e2e/acceptance/outside-agent-codex-install.sh"
# shellcheck source=lib/codex-host.sh
. "$root/scripts/e2e/lib/codex-host.sh"
read -r codex_pin _ <"$root/.codex-pin"
[[ $codex_pin == 0.171.0 && $codex_release == "$codex_pin" ]] || fail 'wrong Codex archive pin'
codex_install_pinned "$scratch/codex" "$proof/logs" fail "$PATH" "$scratch/npm-home"
sha256sum "$LEGION_TEST_OMP" "$LEGION_TEST_CLAUDE" "$codex_bin" "$tmux" >>"$proof/inputs.txt"

build_pair() {
  local tree=$1 work=$2 name=$3 tarball
  mkdir -p "$work/logs" "$work/pi-envoy" "$work/bin" "$work/cli"
  tarball=$(bash "$tree/scripts/e2e/lib/pack-plugin.sh" pi-envoy "$work/pack")
  tar xzf "$tarball" -C "$work/pi-envoy" --strip-components=1
  (cd -- "$tree" && bun packages/claude-envoy/scripts/build.ts --out "$work/claude-envoy")
  codex_build_market "$tree" "$work/claude-envoy/dist"
  (cd -- "$tree/packages/dispatch" && bun --bun run build:web --outDir "$work/web")
  (cd -- "$tree/packages/envoy" && go build -tags testhooks -o "$work/bin/dispatch-server" ./cmd/dispatch)
  [[ -s $work/web/index.html && -s $work/pi-envoy/dist/envoy.js ]]
  printf '%s\n' "$name" >>"$proof/inputs.txt"
  sha256sum "$work/pi-envoy/dist/envoy.js" "$work/claude-envoy/dist/envoy-channel.js" \
    "$work/codex-market/plugins/codex-envoy/dist/envoy-channel.js" "$work/web/index.html" "$work/bin/dispatch-server" >>"$proof/inputs.txt"
}
build_pair "$root" "$current" head >"$proof/logs/head.log" 2>&1
sha256sum "$current/claude-envoy/dist/claude-pane.js" "$current/claude-envoy/dist/mod-dialog.js" >>"$proof/inputs.txt"
build_pair "$old" "$legacy" pre-R6 >"$proof/logs/old.log" 2>&1
# The pre-R6 plugin has no managed CLI. Both pairs use the head's launcher and
# wire observers; only the plugins (or Dispatch and its web) change sides.
bash "$root/packages/envoy-client/scripts/build-dispatch-cli.sh" "$current/cli" >"$proof/logs/cli.log" 2>&1
ln -s "$current/cli/dispatch.js" "$legacy/cli/dispatch.js"
for variant in observe wait no-send; do
  bun "$root/scripts/e2e/lib/live-requests-build.ts" "$root" "$scratch/overlays" "$variant"
done
(
  cd -- "$root/packages/daemon"
  for variant in observe wait; do
    go build -overlay "$scratch/overlays/$variant.json" -o "$scratch/bin/legion-$variant" ./cmd/legion
  done
) >"$proof/logs/bridge.log" 2>&1
(
  cd -- "$root/packages/envoy"
  go build -o "$scratch/bin/" ./internal/testnats/cmd/natsd ./internal/testnats/cmd/fixturebuckets ./cmd/dev-oidc-issuer ./cmd/listener
  go build -tags testhooks -overlay "$scratch/overlays/no-send.json" -o "$scratch/bin/no-send" ./cmd/dispatch
) >"$proof/logs/services.log" 2>&1
sha256sum "$scratch/bin/legion-"* "$scratch/bin/no-send" "$current/cli/dispatch.js" >>"$proof/inputs.txt"
start_stack() {
  local name=$1 server=$2 web=$3 dir=$scratch/stack-$1
  mkdir "$dir"
  ln -s "$web" "$dir/web-dist"
  SESSION_DELIVERY_EVIDENCE_DIR="$dir" SESSION_DELIVERY_DISPATCH_BIN="$server" \
    SESSION_DELIVERY_NATSD_BIN="$scratch/bin/natsd" SESSION_DELIVERY_FIXTUREBUCKETS_BIN="$scratch/bin/fixturebuckets" \
    SESSION_DELIVERY_OIDC_ISSUER_BIN="$scratch/bin/dev-oidc-issuer" SESSION_DELIVERY_LISTENER_BIN="$scratch/bin/listener" \
    bash "$root/scripts/e2e/envoy-session-delivery.sh" --services-only >"$proof/logs/stack-$name.log" 2>&1 &
  pids+=("$!")
}
start_stack head "$current/bin/dispatch-server" "$current/web"
start_stack old "$legacy/bin/dispatch-server" "$legacy/web"
start_stack no-send "$scratch/bin/no-send" "$current/web"
LIVE_REQUESTS_OMP_NATIVES="$natives" LEGION_TEST_CLAUDE="$(realpath "$LEGION_TEST_CLAUDE")" \
  LEGION_TEST_CODEX="$codex_bin" NO_NATIVE_ASK_CODEX_TMP="$scratch/codex-tmp" \
  PATH="$scratch/bin:$PATH" bun "$root/scripts/e2e/lib/live-requests.ts" "$scratch" "$proof" "$head" "$base" "${pids[@]}"
