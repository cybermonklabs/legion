#!/usr/bin/env bash
# shellcheck disable=SC2154,SC2317,SC2329 # lib/rig.sh's starts and keepers and lib/loopback-dsn.sh assign the <name>_pid, port and DSN variables; until_true, soft_wait, drain_wait and the EXIT trap call the functions
# A person's Send behind a session's full in-flight limit of held agent frames, on a real Claude
# Code tmux pane under the real `legion start` daemon: the frames are held because the bridge's
# journal cannot be opened, and the Send waits at the listener behind them.
# What the run asserts (held-in-flight-limit.ts read):
#   1. at its first sight, within 30 s of the Send's wait, Dispatch's live view shows its session
#      line (sessionHeldLine) exactly for the reason shown, with N the bridge's count as Dispatch stores it
#      from the bridge's report (the agent's held_count; data-testid session-held);
#   2. the same after the page is reloaded, and again after the bridge restart, once the new
#      bridge's count has stopped changing, before storage returns;
#   3. the Send's own card shows no Retry control and no "Delivered" at each of those three;
#   4. the line clears within 30 s once storage returns, and does not show again;
#   5. the Send arrives once (one transcript user row, one model request whose newest user text
#      carries it) and after every frame;
#   6. the session consumer's MaxAckPending, read back from JetStream at start and after each
#      listener and plugin restart, is the listener's own (bus.SessionConsumerMaxAckPending);
#   7. as many frames as that window holds are outstanding when the Send is published, and the
#      Send waits behind them.
# The Send's card after the clear is recorded, not judged.
#
# The rig: natsd, one plain Envoy listener on a kept port (so it restarts on the same port),
# Dispatch serving its web app, a Messages stand-in as every pane's model, the daemon under
# `runtime: tmux` with `worker_backends: {implementer: claude}`, real Claude Code (the pinned
# native build) under `legion worker-shim` → `legion claude-bridge`, and Chromium on the live view.
# The pane reaches Dispatch through DISPATCH_URL and DISPATCH_TOKEN_FILE given as provider keys, so
# the bridge reports the session's held count; a daemon with a dispatch_url would open the
# workflow, which logs in as GitHub Apps. The root architect is lib/pane-stub.py.
#
# The steps: a person's Send as an anchor; the session's journal file made unreadable and the
# pane's Claude Code killed, so the daemon's resume starts a bridge whose journal open fails;
# the frames sent to the session through the listener; the Send through Dispatch; the session
# line read, screenshotted, reloaded and screenshotted; the listener restarted; the pane's plugin
# killed; the pane's Claude Code killed again; storage restored; the line read until it clears;
# the Send and every frame waited for.
#
# Inputs:
#   HELD_LIMIT_PIN         Claude Code 2.1.310 or 2.1.311
#   HELD_LIMIT_PLUGIN      current (claude-envoy built from this checkout) or release (the pinned
#                          claude-envoy release, from HELD_LIMIT_RELEASE_TGZ, held to its sha256)
#   HELD_LIMIT_FRAMES      the frames to send; the listener's own window by default
#   HELD_LIMIT_DRAIN_SECONDS  how long after the restore the run waits for the line to clear and the
#                          Send to be answered: 600 + 8 per frame by default (a pane took about 5 s
#                          a frame); a wait also ends after 300 s with no model request
#   HELD_LIMIT_EVIDENCE    the evidence directory, kept (a fresh one under TMPDIR by default)
#   HELD_LIMIT_TMUX_SRC    tmux sources for lib/build-tmux.sh, read only where no tmux is on PATH
#   HELD_LIMIT_CHROMIUM    a Chromium to launch; Playwright's own browser by default
#   LEGION_TEST_PG_DSN     a loopback PostgreSQL with pgvector the run creates and drops databases on
# The last line is `held in-flight limit: <verdict> …`; report.md and report.json in the evidence
# hold each assertion with the values it was judged on.
set -Eeuo pipefail
# shellcheck source-path=SCRIPTDIR source=lib/subreaper.sh disable=SC1091 # followed under shellcheck -x
. "$(dirname "$0")/lib/subreaper.sh"

pin=${HELD_LIMIT_PIN:-}
plugin=${HELD_LIMIT_PLUGIN:-}
release_tgz=${HELD_LIMIT_RELEASE_TGZ:-}
frames=${HELD_LIMIT_FRAMES:-}
evidence=${HELD_LIMIT_EVIDENCE:-}
tmux_src=${HELD_LIMIT_TMUX_SRC:-}
chromium=${HELD_LIMIT_CHROMIUM:-}
drain_seconds=${HELD_LIMIT_DRAIN_SECONDS:-}
for variable in $(compgen -e); do
  case $variable in
    LEGION_E2E_SUBREAPER | LEGION_TEST_PG_DSN) ;;
    DISPATCH_* | ENVOY_* | LEGION_* | NATS_* | OMP* | PI_* | TMUX* | ANTHROPIC_* | CLAUDE_* | HELD_LIMIT_* | PGHOSTADDR | PGSERVICE | PGSERVICEFILE) unset "$variable" ;;
  esac
done

# The release the older plugin is: the newest claude-envoy release with no take_receipts mark that
# this head accepts at its contract, pinned to its published asset.
release_version=10.0.6
release_sha256=6519a276a14b606fcc7e7a6d0b4f78472957a5612056516112f49d679e4e0121

root=$(cd "$(dirname "$0")/../.." && pwd)
check=setup
# shellcheck disable=SC2034 # until_true (lib/rig.sh) reads it
timeout_hook=
person='held-limit'
note() { printf '   %s\n' "$*"; }
begin() {
  check=$1
  printf '== %s %s\n' "$(date -u +%FT%T.%3NZ)" "$check"
}
fail() {
  printf 'FAIL %s: %s\n' "$check" "$*" >&2
  exit 1
}
[ -n "$evidence" ] || evidence=$(mktemp -d "${TMPDIR:-/tmp}/held-limit-evidence.XXXXXX")
mkdir -p "$evidence/logs" "$evidence/sends" "$evidence/browser"
work=$(mktemp -d "${TMPDIR:-/tmp}/hl.XXXXXX")
export LEGION_E2E_RUN=$work
# shellcheck source-path=SCRIPTDIR source=lib/rig.sh disable=SC1091 # followed under shellcheck -x
. "$root/scripts/e2e/lib/rig.sh"
# shellcheck source-path=SCRIPTDIR source=lib/dispatch-identity.sh disable=SC1091 # followed under shellcheck -x
. "$root/scripts/e2e/lib/dispatch-identity.sh"

helper() { bun "$root/scripts/e2e/held-in-flight-limit.ts" "$@"; }
mark() { jq -nc --arg name "$1" --argjson at "$(date +%s%3N)" --arg detail "${2:-}" '{at: $at, name: $name, detail: $detail}' >>"$evidence/marks.jsonl"; }

dispatch_url='' daemon_started='' journal_file='' journal_mode='' session='' token='' cli='' cdir='' state='' ptoken='' tmux_bin='' listener_window='' reported=''
databases=()
cleanup() {
  local status=$? name
  trap - EXIT
  set +e
  [ -z "$journal_mode" ] || chmod "$journal_mode" "$journal_file" 2>/dev/null
  if [ "$status" != 0 ] && [ -n "$session" ] && [ -z "$reported" ]; then
    { claim_json >"$evidence/claim-final.json" && collect; } >/dev/null 2>&1
    [ -z "$daemon_started" ] || { printf '== the last 20 lines of logs/daemon.log\n' && tail -n 20 "$evidence/logs/daemon.log" | cut -c1-700; }
  fi
  [ -z "${live_pid:-}" ] || { printf 'quit\n' >>"$work/live.control" && sleep 3; }
  [ -z "$daemon_started" ] || stop_pid "${daemon_pid:-}"
  [ -z "$cdir" ] || TMUX_TMPDIR=$cdir/tmux "$tmux_bin" -L "legion-$ptoken" kill-server >/dev/null 2>&1
  if [ "$status" != 0 ] && [ -n "$dispatch_url" ] && [ -s "$evidence/provider.jsonl" ] && [ -z "$reported" ]; then
    printf '== the report so far\n'
    helper read --evidence "$evidence" --dispatch "$dispatch_url" --user "$person" --expect "$listener_window" --frames "$frames" 2>&1 | tail -n 20
  fi
  stop_pid "${live_pid:-}"
  stop_pid "${monitor_pid:-}"
  stop_pid "${provider_pid:-}"
  stop_pid "${dispatch_pid:-}"
  stop_pid "${listener_pid:-}"
  stop_pid "${dispatch_identity_issuer_pid:-}"
  stop_pid "${natsd_pid:-}"
  stop_pid "${daemon_keeper_pid:-}"
  stop_pid "${listener_keeper_pid:-}"
  stop_marked_processes "$work" || echo "the sweep of the run's processes failed" >&2
  for name in "${databases[@]}"; do
    psql_env LEGION_TEST_PG_DSN -X -q -c "drop database if exists \"$name\" with (force)" >>"$evidence/logs/psql.log" 2>&1
  done
  chmod -R u+rwx "$work" 2>/dev/null
  rm -rf -- "$work"
  printf 'held in-flight limit: driver exit %s (evidence %s)\n' "$status" "$evidence"
  exit "$status"
}
trap cleanup EXIT

# ---- prerequisites ------------------------------------------------------------------------------
begin prerequisites
for tool in bun go jq curl psql python3 tar sha256sum od; do
  command -v "$tool" >/dev/null || fail "$tool is not on PATH"
done
[[ $pin == 2.1.310 || $pin == 2.1.311 ]] || fail "HELD_LIMIT_PIN is '$pin'; it is 2.1.310 or 2.1.311"
case $plugin in
  current) ;;
  release) [ -r "$release_tgz" ] || fail "HELD_LIMIT_PLUGIN=release needs HELD_LIMIT_RELEASE_TGZ, the claude-envoy $release_version tarball" ;;
  *) fail "HELD_LIMIT_PLUGIN is '$plugin'; it is current or release" ;;
esac
[ -n "${LEGION_TEST_PG_DSN:-}" ] || fail "LEGION_TEST_PG_DSN is required"
# The window a plain listener gives every session consumer, read from the checkout it builds.
listener_window=$(sed -n 's/^[[:space:]]*SessionConsumerMaxAckPending = \([0-9][0-9]*\)$/\1/p' "$root/packages/envoy/internal/bus/session_consumers.go")
[ -n "$listener_window" ] || fail "packages/envoy/internal/bus/session_consumers.go declares no SessionConsumerMaxAckPending"
frames=${frames:-$listener_window}
[[ $frames =~ ^[1-9][0-9]*$ ]] || fail "HELD_LIMIT_FRAMES is '$frames'; it is a positive number"
drain_seconds=${drain_seconds:-$((600 + 8 * frames))}
[[ $drain_seconds =~ ^[1-9][0-9]*$ ]] || fail "HELD_LIMIT_DRAIN_SECONDS is '$drain_seconds'; it is a positive number of seconds"
if command -v tmux >/dev/null; then
  tmux_bin=$(command -v tmux)
else
  [ -r "$tmux_src" ] || fail "no tmux on PATH and no HELD_LIMIT_TMUX_SRC to build one from"
  mkdir -p "$work/tmux-build/src"
  tar -xzf "$tmux_src" -C "$work/tmux-build/src"
  tmux_bin=$(TMUX_BUILD_PREFIX="$work/tmux-build" bash "$root/scripts/e2e/lib/build-tmux.sh" 2>"$evidence/logs/tmux-build.log")/tmux ||
    fail "tmux did not build; see logs/tmux-build.log"
fi
head_commit=$(git -C "$root" rev-parse HEAD 2>/dev/null || echo unknown)
note "tmux $("$tmux_bin" -V) at $tmux_bin; work $work; evidence $evidence"
note "head $head_commit, pin $pin, plugin $plugin, frames $frames, the listener's own window $listener_window, drain bound ${drain_seconds}s"

# ---- builds -------------------------------------------------------------------------------------
begin build
mkdir -p "$work/bin" "$work/plugin-build" "$work/claude"
{
  go -C "$root/packages/daemon" build -o "$work/bin/legion" ./cmd/legion &&
    go -C "$root/packages/envoy" build -o "$work/bin/envoy-listener" ./cmd/listener &&
    go -C "$root/packages/envoy" build -tags testhooks -ldflags "-X main.buildCommit=$head_commit" -o "$work/bin/dispatch" ./cmd/dispatch &&
    go -C "$root/packages/envoy" build -o "$work/bin/natsd" ./internal/testnats/cmd/natsd &&
    go -C "$root/packages/envoy" build -o "$work/bin/fixturebuckets" ./internal/testnats/cmd/fixturebuckets
} >"$evidence/logs/go.log" 2>&1 || fail "the Go builds failed; see logs/go.log"
(cd "$root" && bun install --frozen-lockfile) >"$evidence/logs/bun-install.log" 2>&1 || fail "bun install failed; see logs/bun-install.log"
{
  (cd "$root/packages/contracts" && bun run build) &&
    (cd "$root/packages/dispatch" && NODE_OPTIONS=--max-old-space-size=2048 DISPATCH_BUILD="$head_commit" bun run build:web)
} >"$evidence/logs/web.log" 2>&1 || fail "Dispatch's web app did not build; see logs/web.log"
web_dist=$root/packages/dispatch/web/dist
[ -s "$web_dist/index.html" ] || fail "the web build wrote no $web_dist/index.html"
head_contract=$(bash "$root/scripts/daemon-contract.sh")
plugin_dir=$work/plugin-build/$plugin
if [ "$plugin" = current ]; then
  bun "$root/packages/claude-envoy/scripts/build.ts" --out "$plugin_dir" >"$evidence/logs/plugin.log" 2>&1 ||
    fail "the checkout's claude-envoy did not build; see logs/plugin.log"
else
  printf '%s  %s\n' "$release_sha256" "$release_tgz" | sha256sum --check >"$evidence/release-sha256.txt" ||
    fail "the release tarball is not the published @sjawhar/claude-envoy@$release_version"
  mkdir -p "$plugin_dir"
  tar -xzf "$release_tgz" -C "$plugin_dir" --strip-components=1
  jq -e --arg v "$release_version" '.name == "@sjawhar/claude-envoy" and .version == $v' "$plugin_dir/package.json" >/dev/null ||
    fail "the release tarball is not claude-envoy $release_version"
  release_contract=$(jq -r '.legion.daemonApiVersion' "$plugin_dir/package.json")
  [ "$release_contract" = "$head_contract" ] ||
    fail "claude-envoy $release_version declares contract $release_contract and this head speaks $head_contract"
fi
plugin_manifest=$(jq -c '{name, version, daemonApiVersion: .legion.daemonApiVersion}' "$plugin_dir/package.json")
note "plugin $plugin: $plugin_manifest; the head's contract $head_contract"
bun "$root/scripts/e2e/claude-crash-recovery/fetch-claude.ts" "$work/claude" "$pin" >"$evidence/logs/claude-fetch.log" 2>&1 ||
  fail "Claude Code $pin was not fetched; see logs/claude-fetch.log"
claude_bin=$work/claude/claude-$pin
claude_version=$("$claude_bin" --version)
claude_sha256=$(sha256sum "$claude_bin" | cut -d' ' -f1)
legion_sha256=$(sha256sum "$work/bin/legion" | cut -d' ' -f1)
note "Claude Code $claude_version, sha256 $claude_sha256; legion sha256 $legion_sha256"
jq -n --arg head "$head_commit" --arg pin "$pin" --arg plugin "$plugin" --argjson manifest "$plugin_manifest" \
  --arg claudeVersion "$claude_version" --arg claudeSha256 "$claude_sha256" --arg legionSha256 "$legion_sha256" \
  --argjson listenerWindow "$listener_window" --argjson frames "$frames" --argjson headContract "$head_contract" \
  --argjson drainSeconds "$drain_seconds" \
  '{head: $head, pin: $pin, plugin: $plugin, pluginManifest: $manifest, claudeVersion: $claudeVersion, claudeSha256: $claudeSha256,
    legionSha256: $legionSha256, listenerWindow: $listenerWindow, frames: $frames, headContract: $headContract,
    drainSeconds: $drainSeconds}' >"$evidence/run.json"
bun_bin=$(command -v bun)

# ---- services -----------------------------------------------------------------------------------
begin services
start_process natsd "$work/bin/natsd" -p -1 -store_dir "$work/nats-store"
await_start natsd "$natsd_pid" 60 "natsd to be ready" grep -q 'Server is ready' "$evidence/logs/natsd.log"
nats_url=nats://$(report_address "$evidence/logs/natsd.log" 'Listening for client connections on ') || fail "natsd logged no address"
provision_fixture_buckets "$work/bin/fixturebuckets" "$nats_url" "$evidence/logs/fixturebuckets.log"
(
  umask 077
  od -An -N24 -tx1 /dev/urandom | tr -d ' \n' >"$work/envoy-token"
  od -An -N24 -tx1 /dev/urandom | tr -d ' \n' >"$work/dispatch-token"
  printf 'Authorization: Bearer %s\n' "$(cat "$work/envoy-token")" >"$work/envoy-auth-header"
)
dispatch_identity_start
listener_port='' dispatch_port=''
keep_port listener_keeper listener_port
envoy_url=http://127.0.0.1:$listener_port
listener_settings=(PATH="$PATH" HOME=/nonexistent LEGION_E2E_RUN="$work" ENVOY_API_TOKEN="$(cat "$work/envoy-token")"
  ENVOY_LISTEN_HOST=127.0.0.1 ENVOY_MACHINE_ID="held-limit-$$" NATS_URLS="$nats_url" "${dispatch_identity_listener_env[@]}")
# start_listener starts the listener on the port its keeper holds, so a restart serves the same port.
start_listener() {
  setting_flags "${listener_settings[@]}"
  start_kept listener listener_keeper ENVOY_LISTEN_FD "${setting_flags[@]}" -- "$work/bin/envoy-listener"
  await_start listener "$listener_pid" 60 "the listener to serve" curl -fsS --max-time 2 -H "@$work/envoy-auth-header" "$envoy_url/v1/sessions"
}
start_listener
dispatch_database=hl_dispatch_$$
psql_env LEGION_TEST_PG_DSN -X -q -v ON_ERROR_STOP=1 -c "create database \"$dispatch_database\"" >>"$evidence/logs/psql.log" 2>&1 ||
  fail "could not create $dispatch_database"
databases+=("$dispatch_database")
run_database_url_env dispatch_dsn LEGION_TEST_PG_DSN "$dispatch_database" "the run creates and drops a database there" || fail "$dispatch_dsn"
dispatch_settings=(PATH="$PATH" HOME=/nonexistent LEGION_E2E_RUN="$work" DATABASE_URL="$dispatch_dsn"
  DISPATCH_AGENT_TOKEN="$(cat "$work/dispatch-token")" DISPATCH_LISTEN_HOST=127.0.0.1 DISPATCH_IDENTITY=header:X-Dispatch-User
  DISPATCH_IDENTITY_HEADER_TRUSTED=1 DISPATCH_SIGNING_KEY="$(od -An -N32 -tx1 /dev/urandom | tr -d ' \n')"
  DISPATCH_WEB_DIST="$web_dist" ENVOY_URL="$envoy_url" ENVOY_TOKEN="$(cat "$work/envoy-token")" NATS_URLS="$nats_url"
  "${dispatch_identity_dispatch_env[@]}")
setting_flags "${dispatch_settings[@]}"
start_held dispatch dispatch_port DISPATCH_LISTEN_FD "${setting_flags[@]}" --env 'DISPATCH_PORT={port}' \
  --env 'DISPATCH_SERVER_URL=http://127.0.0.1:{port}' -- "$work/bin/dispatch"
dispatch_url=http://127.0.0.1:$dispatch_port
until_true 120 Dispatch sh -c 'curl -fsS --max-time 2 "$1/healthz" | jq -e ".ok and .nats"' _ "$dispatch_url"
start_process provider bun "$root/scripts/e2e/held-in-flight-limit.ts" provider --log "$evidence/provider.jsonl" --port-file "$work/provider.port"
until_true 30 "the Messages stand-in" test -s "$work/provider.port"
provider_url=http://127.0.0.1:$(cat "$work/provider.port")
start_process monitor bun "$root/scripts/e2e/held-in-flight-limit.ts" monitor --out "$evidence/processes.jsonl" --mark "$work" \
  --legion "$work/bin/legion" --claude "$claude_bin"
note "NATS $nats_url, listener $envoy_url, Dispatch $dispatch_url, Messages stand-in $provider_url"

# ---- the pane -----------------------------------------------------------------------------------
begin pane
cdir=$work/case
mkdir -p "$cdir"/{home,tmp,xdg,stub,provider}
mkdir -m 0700 "$cdir/tmux" "$cdir/state"
state=$cdir/state
project=HL$((RANDOM % 90000 + 10000))
ptoken=${project,,}
issue_root=HLD-1
issue=HLD-2
token=legion-$ptoken-hld-2-implementer
daemon_database=hl_daemon_$$
psql_env LEGION_TEST_PG_DSN -X -q -v ON_ERROR_STOP=1 -c "create database \"$daemon_database\"" >>"$evidence/logs/psql.log" 2>&1 ||
  fail "could not create $daemon_database"
databases+=("$daemon_database")
run_database_url_env daemon_dsn LEGION_TEST_PG_DSN "$daemon_database" "the run creates and drops a database there" || fail "$daemon_dsn"
keep_port daemon_keeper daemon_port
(umask 077 && printf 'held-limit-operator-%s\n' "$project" >"$cdir/operator-token")
(
  umask 077
  printf '%s' "$dispatch_url" >"$cdir/provider/DISPATCH_URL"
  printf '%s' "$work/dispatch-token" >"$cdir/provider/DISPATCH_TOKEN_FILE"
)
printf '#!/bin/sh\necho held-limit-stand-in-key\n' >"$cdir/claude-key-command"
chmod 0700 "$cdir/claude-key-command"
mkdir -p "$state/claude/$token"
jq -n --arg helper "$cdir/claude-key-command" --arg model claude-sonnet-4-5 '{apiKeyHelper: $helper, model: $model}' \
  >"$state/claude/$token/settings.json"
printf 'You are the implementer of a Legion delivery proof. Answer each message in one line.\n' >"$cdir/role-prompt.md"
printf '{"ignore_sigterm": [], "hostile": {"issues": []}, "reads": []}\n' >"$cdir/stub/instructions.json"
pane_path=$(legion_path "$state" "$PATH")
(
  umask 077
  cat >"$cdir/legion.yaml" <<EOF
project: $project
port: $daemon_port
postgres_dsn: '${daemon_dsn//\'/\'\'}'
state_dir: $state
operator_token_file: $cdir/operator-token
envoy_url: $envoy_url
envoy_token_file: $work/envoy-token
nats_urls:
  - $nats_url
probe_interval_seconds: 5
worker_wakes_per_minute: 0
# The root architect is a stub that never registers; its registration deadline is three of these.
worker_boot_timeout_seconds: 1200
worker_backends:
  implementer: claude
provider_keys:
  DISPATCH_URL: "file:$cdir/provider/DISPATCH_URL"
  DISPATCH_TOKEN_FILE: "file:$cdir/provider/DISPATCH_TOKEN_FILE"
runtime:
  tmux:
    pane_env:
      PATH: "$pane_path"
      ANTHROPIC_BASE_URL: "$provider_url"
      LEGION_E2E_RUN: "$work"
      XDG_CONFIG_HOME: "$state/home/.config"
      XDG_CACHE_HOME: "$state/home/.cache"
      XDG_DATA_HOME: "$state/home/.local/share"
      XDG_STATE_HOME: "$state/home/.local/state"
EOF
)
cp "$cdir/legion.yaml" "$evidence/legion.yaml.txt"
cp -a "$plugin_dir" "$cdir/plugin"
# The stub Oh My Pi from lib/pane-stub.py and the two plugin manifests its boot gate reads,
# pi-legion's declaring the head's contract (lib/pane-rig.sh's).
gate_plugins=$cdir/home/.omp/plugins/node_modules/@sjawhar
bun -e '
  const path = process.argv[1];
  const quote = path.includes("\x27") && !path.includes("\x22") ? "\x22" : "\x27";
  const escape = (c) => {
    if (c === quote || c === "\\") return "\\" + c;
    if (c === "\t") return "\\t";
    if (c === "\n") return "\\n";
    if (c === "\r") return "\\r";
    if (c === " " || !/[\p{C}\p{Z}]/u.test(c)) return c;
    const code = c.codePointAt(0);
    const [prefix, width] = code <= 0xff ? ["x", 2] : code <= 0xffff ? ["u", 4] : ["U", 8];
    return "\\" + prefix + code.toString(16).padStart(width, "0");
  };
  console.log("#!/usr/bin/env python3");
  console.log("INSTRUCTIONS = " + quote + Array.from(path, escape).join("") + quote);
' "$cdir/stub/instructions.json" >"$cdir/stub/omp"
cat "$root/scripts/e2e/lib/pane-stub.py" >>"$cdir/stub/omp"
chmod 0755 "$cdir/stub/omp"
mkdir -p "$gate_plugins/pi-legion" "$gate_plugins/pi-envoy"
bun -e '
  import { mkdirSync, writeFileSync } from "node:fs";
  import { dirname, resolve } from "node:path";
  const [source, target, contract] = process.argv.slice(1);
  const dumps = (value) => {
    if (Array.isArray(value)) return "[" + value.map(dumps).join(", ") + "]";
    if (value !== null && typeof value === "object") {
      return "{" + Object.entries(value).map(([key, item]) => dumps(key) + ": " + dumps(item)).join(", ") + "}";
    }
    const text = JSON.stringify(value);
    if (text === undefined) throw new TypeError("no JSON for " + String(value));
    return text.replace(/[\x7f-\uffff]/g, (c) => "\\u" + c.charCodeAt(0).toString(16).padStart(4, "0"));
  };
  const pkg = await Bun.file(source).json();
  if (!/^\s*[+-]?\d+\s*$/.test(contract)) throw new Error("the contract " + contract + " is no integer");
  const legion = { ...("legion" in pkg ? pkg.legion : {}), daemonApiVersion: Number(contract) };
  for (const skills of legion.skills || []) mkdirSync(resolve(dirname(target), skills), { recursive: true });
  writeFileSync(target, dumps({ name: pkg.name, version: pkg.version, legion }));
' "$root/packages/pi-legion/package.json" "$gate_plugins/pi-legion/package.json" "$head_contract"
bun -e '
  import { writeFileSync } from "node:fs";
  const [source, target] = process.argv.slice(1);
  const dumps = (value) => {
    if (Array.isArray(value)) return "[" + value.map(dumps).join(", ") + "]";
    if (value !== null && typeof value === "object") {
      return "{" + Object.entries(value).map(([key, item]) => dumps(key) + ": " + dumps(item)).join(", ") + "}";
    }
    const text = JSON.stringify(value);
    if (text === undefined) throw new TypeError("no JSON for " + String(value));
    return text.replace(/[\x7f-\uffff]/g, (c) => "\\u" + c.charCodeAt(0).toString(16).padStart(4, "0"));
  };
  const pkg = await Bun.file(source).json();
  writeFileSync(target, dumps({ name: pkg.name, version: pkg.version }));
' "$root/packages/pi-envoy/package.json" "$gate_plugins/pi-envoy/package.json"
cli=$work/bin/legion
start_kept daemon daemon_keeper LEGION_LISTEN_FD -- env -i PATH="$pane_path" LEGION_E2E_RUN="$work" \
  LEGION_LISTEN_FD=3 HOME="$cdir/home" TERM=dumb TMPDIR="$cdir/tmp" TMUX_TMPDIR="$cdir/tmux" XDG_STATE_HOME="$cdir/xdg" \
  LEGION_OMP_PATH="$cdir/stub/omp" LEGION_TMUX_PATH="$tmux_bin" LEGION_CLAUDE_PATH="$claude_bin" LEGION_BUN_PATH="$bun_bin" \
  LEGION_CLAUDE_PLUGIN_DIR="$cdir/plugin" "$cli" start --config "$cdir/legion.yaml"
daemon_started=1
await_start daemon "$daemon_pid" 300 "the daemon to answer /healthz" curl -fsS --max-time 5 "http://127.0.0.1:$daemon_port/healthz"

claims() { "$cli" claims "$1" --config "$cdir/legion.yaml" --operator-token-file "$cdir/operator-token" "${@:2}"; }
claim_json() { claims list --json 2>>"$evidence/legion-cli.log" | jq -ce --arg t "$token" '.claims[] | select(.token == $t)'; }
claim_is() { claim_json | jq -e "$1" >/dev/null; }
generation() { claim_json | jq -r .generation; }
record() { claim_json >"$evidence/claim-$1.json" || true; }
spawn() {
  claims spawn --json --tree "$issue_root" --issue "$1" --role "$2" --prompt-file "$cdir/role-prompt.md" \
    >"$evidence/spawn-$1-$2.json" 2>>"$evidence/legion-cli.log" || fail "the spawn of $2 on $1 was refused; see legion-cli.log"
}
registry() { curl -fsS --max-time 3 -H "@$work/envoy-auth-header" "$envoy_url/v1/registry/$session?include=unresponsive"; }
envoy_live() { registry | jq -e '.state == "live"' >/dev/null; }
# registered_since MS: the session's last registration at the listener is later than MS.
registered_since() { registry | jq -e --argjson since "$1" '.last_seen > $since' >/dev/null; }
dispatch_knows() {
  curl -fsS --max-time 5 -H "X-Dispatch-User: $person" "$dispatch_url/api/v1/agents" |
    jq -e --arg s "$session" '(if type == "array" then . else (.agents // []) end) | any(.session_id == $s)' >/dev/null
}
# provider_events and process_events read a record a service appends to, skipping a partial last line.
provider_events() { jq -R -s -c '[split("\n")[] | fromjson?]' "$evidence/provider.jsonl"; }
process_events() { jq -R -s -c '[split("\n")[] | fromjson?]' "$evidence/processes.jsonl"; }
# answered TOKEN: the stand-in answered a conversation request whose newest user text names TOKEN.
answered() {
  provider_events | jq -e --arg t "$1" '([.[] | select(.kind == "request" and .main and (.lastUserTokens | index($t))) | .seq]) as $s
    | any(.[]; .kind == "answered" and ((.seq as $q | $s | index($q)) != null))' >/dev/null
}
at_rest() { claim_is '(.state == "idle" or .state == "ready") and .pending == null'; }
last_request_ms() { provider_events | jq '[.[] | select(.kind == "request") | .at] | max // 0'; }
quiet_since() { [ $(($(date +%s%3N) - $(last_request_ms))) -ge $(($1 * 1000)) ] && at_rest; }
# stalled SINCE_MS SECONDS: no model request for SECONDS, counted from SINCE_MS or from the last
# request after it: the bound of a wait that lasts while the pane still works through the frames.
stalled() {
  local last
  last=$(last_request_ms)
  ((last > $1)) || last=$1
  [ $(($(date +%s%3N) - last)) -ge $(($2 * 1000)) ]
}
token_of() { printf 'HL%s-%s' "$1" "$(od -An -N5 -tx1 /dev/urandom | tr -d ' \n')"; }
send_now() {
  helper send --dispatch "$dispatch_url" --user "$person" --out "$evidence/sends/$1.json" --deadline-ms 60000 \
    --spec "$(jq -cn --arg label "$1" --arg token "$2" --arg text "$3" --arg session "$session" '{label: $label, token: $token, text: $text, session: $session}')" ||
    fail "the Send $1 was not stored; see sends/$1.json"
}
# soft_wait SECONDS DESCRIPTION COMMAND… is until_true for a wait whose running out is a finding the
# report judges, not the end of the run: it notes the timeout and returns 1.
soft_wait() {
  local limit=$1 what=$2 began=$SECONDS
  shift 2
  note "waiting up to ${limit}s for $what"
  while ((SECONDS - began < limit)); do
    if "$@" >/dev/null 2>&1; then return 0; fi
    sleep 0.5
  done
  note "NOTE: ${limit}s passed and $what did not happen"
  return 1
}
pane_of() { claim_json | jq -r '.locator.tmux.pane // empty'; }
# pane_log LABEL pipes the pane's screen from now on to pane-LABEL.log, in place of any pipe an
# earlier generation left on the same pane (pipe-pane with no -o replaces it).
pane_log() {
  local pane
  pane=$(pane_of) || return 0
  [ -n "$pane" ] || return 0
  TMUX_TMPDIR=$cdir/tmux "$tmux_bin" -L "legion-$ptoken" pipe-pane -t "$pane" "cat >>'$evidence/pane-$1.log'" 2>>"$evidence/legion-cli.log" || true
}
pane_history() {
  local pane
  pane=$(pane_of) || return 1
  TMUX_TMPDIR=$cdir/tmux "$tmux_bin" -L "legion-$ptoken" capture-pane -p -J -S - -t "$pane" >"$evidence/pane-$1-history.txt" 2>>"$evidence/legion-cli.log"
}
journal_refused() { pane_history "$1" && grep -q 'the journal cannot be opened' "$evidence/pane-$1-history.txt" "$evidence/pane-$1.log"; }
# newest_start PROGRAM: the monitor's newest record of the pane's PROGRAM that it has not seen exit.
# A Claude Code is the one a `legion claude-bridge` started: Claude Code starts short-lived
# children of its own binary with the same arguments, the session among them, and the bridge's
# `claude --version` probe is its child too but names no session.
newest_start() {
  process_events | jq -c --arg i "$issue" --arg p "$1" '
    (map(select(.kind == "exit") | "\(.pid):\(.start)")) as $gone
    | (map(select(.kind == "start" and .program == "legion" and .subcommand == "claude-bridge --") | .pid)) as $bridges
    | [.[] | select(.kind == "start" and .program == $p and .issue == $i
        and ("\(.pid):\(.start)" as $key | $gone | index($key) | not)
        and (.program != "claude" or (.session != null and (.ppid as $parent | $bridges | index($parent)))))] | last'
}
# recorded_live PROGRAM: the monitor's newest record of the pane's PROGRAM is a process that runs now.
recorded_live() {
  local process
  process=$(newest_start "$1")
  [ "$process" != null ] && [ "$(proc_start "$(jq -r .pid <<<"$process")")" = "$(jq -r .start <<<"$process")" ]
}
started_since() { process_events | jq -e --arg i "$issue" --arg p "$1" --argjson since "$2" 'any(.[]; .kind == "start" and .program == $p and .issue == $i and .at > $since)' >/dev/null; }
consumer_read() { helper consumer read --nats "$nats_url" --session "$session" --label "$1" --out "$evidence/consumer.jsonl"; }
collect() {
  local file claude_dir=$state/claude/$token
  claims list --json >"$evidence/claims.json" 2>>"$evidence/legion-cli.log" || true
  file=$(jq -r '.sessionFile // empty' "$evidence/claim-final.json" 2>/dev/null)
  [ -z "$file" ] || cp -- "$file" "$evidence/transcript.jsonl" || true
  curl -fsS --max-time 10 -H "X-Dispatch-User: $person" "$dispatch_url/api/v1/agents/$session/messages" >"$evidence/dispatch-thread.json" || true
  [ ! -d "$claude_dir/legion-bridge" ] || cp -a "$claude_dir/legion-bridge" "$evidence/bridge-journal" || true
  [ ! -d "$claude_dir/envoy-plugin-data" ] || cp -a "$claude_dir/envoy-plugin-data" "$evidence/plugin-data" || true
  pane_history final || true
}

# bridge_restart LABEL kills the pane's Claude Code, so its bridge ends with it and the daemon's own
# resume starts a new bridge, Claude Code and plugin on the same session, and waits for that
# generation's registration.
bridge_restart() {
  local before claude pid at
  before=$(generation)
  until_true 30 "the monitor to record the pane's running Claude Code" recorded_live claude
  claude=$(newest_start claude)
  pid=$(jq -r .pid <<<"$claude")
  [ "$(proc_start "$pid")" = "$(jq -r .start <<<"$claude")" ] || fail "the pane's Claude Code $pid is not the process the monitor recorded"
  at=$(date +%s%3N)
  mark "bridge-restart-$1" "Claude Code $pid of generation $before"
  kill -KILL "$pid"
  until_true 600 "the daemon to resume the claim in a new generation" \
    claim_is "(.generation > $before) and (.session == \"$session\") and (.state == \"ready\" or .state == \"idle\" or .state == \"working\")"
  record "$1"
  pane_log "$1"
  until_true 180 "the session's plugin to register again" registered_since "$at"
  note "generation $(generation), plugin contract $(claim_json | jq -r .pluginContract)"
}

spawn "$issue_root" architect
spawn "$issue" implementer
[ "$(jq -r .token "$evidence/spawn-$issue-implementer.json")" = "$token" ] || fail "the implementer's token is not $token"
until_true 300 "the implementer to register" claim_is '(.state == "ready" or .state == "idle") and (.session // "") != "" and (.sessionFile // "") != ""'
session=$(claim_json | jq -r .session)
until_true 120 "the session $session to read live at the listener" envoy_live
until_true 120 "Dispatch to list the session $session" dispatch_knows
record gen1
pane_log gen1
note "pane generation $(generation), session $session, plugin contract $(claim_json | jq -r .pluginContract)"

# ---- the live view ------------------------------------------------------------------------------
begin live-view
live_log=$evidence/browser/live.jsonl
: >"$work/live.control"
live_args=(live --dispatch "$dispatch_url" --user "$person" --session "$session" --out "$evidence/browser" --control "$work/live.control")
[ -z "$chromium" ] || live_args+=(--chromium "$chromium")
start_process live bun "$root/scripts/e2e/held-in-flight-limit.ts" "${live_args[@]}"
await_start live "$live_pid" 120 "the live view to open" grep -q '"kind":"ready"' "$live_log"
# Each change of the session line and of the bridge's count Dispatch stores goes to this log too,
# so the log alone shows the count over the run. The pipeline carries the run's mark, so the
# cleanup's sweep of the run's processes ends it.
tail -n +1 -F "$live_log" 2>/dev/null | jq --unbuffered -r 'select(.kind == "line" or .kind == "held")
  | "   live \((.at / 1000 | floor | todate) | sub("Z$"; "")).\(.at % 1000 | tostring | ("00" + .)[-3:])Z \(if .kind == "line" then "line: \(.text // "none")" else "bridge count: \(.count) \(.reason)" end)"' &
# line_is shown|cleared [SINCE_MS]: the last session line the live view logged is a held line or
# none, and was logged at or after SINCE_MS.
line_is() {
  jq -R -s -e --arg want "$1" --argjson since "${2:-0}" '[split("\n")[] | fromjson? | select(.kind == "line")] | last
    | . != null and .at >= $since and (if $want == "shown" then .text != null else .text == null end)' "$live_log" >/dev/null
}
live_logged() { jq -R -s -e --arg kind "$1" --arg name "${2:-}" --argjson since "$3" 'any(split("\n")[] | fromjson?; .kind == $kind and .at >= $since and ($name == "" or .name == $name))' "$live_log" >/dev/null; }
shoot() {
  local since
  since=$(date +%s%3N)
  printf 'shoot %s\n' "$1" >>"$work/live.control"
  until_true 60 "the screenshot $1" live_logged shot "$1" "$since"
}
reload_page() {
  local since
  since=$(date +%s%3N)
  printf 'reload\n' >>"$work/live.control"
  until_true 120 "the live view to reload" live_logged reloaded "" "$since"
  reloaded_at=$(jq -R -s --argjson since "$since" '[split("\n")[] | fromjson? | select(.kind == "reloaded" and .at >= $since)] | first | .at' "$live_log")
}

# ---- an anchor ----------------------------------------------------------------------------------
begin anchor
anchor=$(token_of A0)
send_now A0 "$anchor" "Held-limit anchor A0, before the journal fails: reply with $anchor."
until_true 180 "the stand-in to answer A0" answered "$anchor"
until_true 120 "the claim to be at rest after A0" at_rest

# ---- the journal cannot be opened ---------------------------------------------------------------
begin unwritable-journal
journal_file=$state/claude/$token/legion-bridge/$session.jsonl
[ -s "$journal_file" ] || fail "the bridge kept no journal at $journal_file"
journal_mode=$(stat -c %a "$journal_file")
# OpenJournal sets the journal's directory to 0700 itself before it reads the file, so a read-only
# directory does not keep it from opening; a file this user cannot read does.
chmod 000 "$journal_file"
ls -la "$(dirname "$journal_file")" >"$evidence/journal-unreadable.txt"
mark journal-unreadable "$journal_file, mode $journal_mode"
bridge_restart gen2
until_true 120 "the bridge to log that the journal cannot be opened" journal_refused gen2

# ---- start: the listener's own window -----------------------------------------------------------
begin start
consumer_read start

# ---- the frames ---------------------------------------------------------------------------------
begin fill
mark fill-start "$frames frames"
helper frames --envoy "$envoy_url" --auth-header "$work/envoy-auth-header" --session "$session" --count "$frames" \
  --out "$evidence/frames.jsonl" || fail "the listener did not store every frame; see frames.jsonl"
mark fill-end
helper consumer wait-held --nats "$nats_url" --session "$session" --frames "$frames" --label frames-held \
  --deadline-ms $(((120 + frames / 4) * 1000)) --out "$evidence/consumer.jsonl" ||
  note "NOTE: the consumer did not hold the $frames frames outstanding in time; see consumer.jsonl"

# ---- the Send -----------------------------------------------------------------------------------
begin send
send_token=$(token_of S1)
send_now S1 "$send_token" "Held-limit Send S1, sent behind the held frames: reply with $send_token."
mark send-published "$(jq -r .id "$evidence/sends/S1.json")"
printf 'token %s\n' "$send_token" >>"$work/live.control"
consumer_read send-published
helper consumer outstanding --nats "$nats_url" --session "$session" --label send-published --out "$evidence/outstanding.jsonl"

# ---- the session line, its reload ---------------------------------------------------------------
begin held-line
soft_wait 45 "the live view to show the session line" line_is shown || true
shoot held
reload_page
soft_wait 45 "the session line after the reload" line_is shown "$reloaded_at" || true
shoot reloaded
consumer_read reloaded

# ---- the listener, the plugin and the bridge restart --------------------------------------------
begin listener-restart
mark listener-restart
stop_pid "$listener_pid"
start_listener
# The relay takes the session's consumer back once it holds the durable binding again.
sleep 15
consumer_read after-listener-restart

begin plugin-restart
until_true 30 "the monitor to record the pane's running plugin" recorded_live plugin
plugin_process=$(newest_start plugin)
plugin_pid=$(jq -r .pid <<<"$plugin_process")
[ "$(proc_start "$plugin_pid")" = "$(jq -r .start <<<"$plugin_process")" ] || fail "the pane's plugin $plugin_pid is not the process the monitor recorded"
killed_at=$(date +%s%3N)
mark plugin-kill "plugin $plugin_pid"
kill -KILL "$plugin_pid"
if soft_wait 90 "Claude Code to start its plugin again" started_since plugin "$killed_at"; then
  until_true 180 "the restarted plugin to register" registered_since "$killed_at"
  mark plugin-registered
  consumer_read after-plugin-restart
else
  consumer_read after-plugin-kill
fi

begin bridge-restart
restart_at=$(date +%s%3N)
bridge_restart gen3
soft_wait 120 "the bridge to log that the journal cannot be opened" journal_refused gen3 || true
consumer_read after-bridge-restart
# The new bridge reports its count once for each frame it takes back, faster than the live view's
# reads, so the screenshot waits for the count to stop changing and then for the line to show it.
soft_wait $((120 + frames / 4)) "the bridge's count to hold still for 3 s after the restart" \
  helper settled --live "$live_log" --since "$restart_at" --steady-ms 3000 || true
soft_wait 30 "the session line to show the bridge's count" \
  helper settled --live "$live_log" --since "$restart_at" --steady-ms 3000 --line || true
shoot before-restore

# ---- storage returns ----------------------------------------------------------------------------
begin restore
chmod "$journal_mode" "$journal_file"
mark restore
restored_at=$(date +%s%3N)
drain_until=$((SECONDS + drain_seconds))
# drain_wait DESCRIPTION COMMAND… waits for COMMAND until the drain's bound, ending early once the
# pane has made no model request for 300 s since the restore or its last request, and notes which
# of the three ended it.
drain_wait() {
  local what=$1
  shift
  note "waiting up to $((drain_until - SECONDS))s, the drain's bound, for $what"
  while ((SECONDS < drain_until)); do
    if "$@" >/dev/null 2>&1; then
      note "$what: done"
      return 0
    fi
    if stalled "$restored_at" 300; then
      note "NOTE: $what did not happen, and the pane made no model request for 300 s"
      mark drain-stalled "$what"
      return 1
    fi
    sleep 1
  done
  note "NOTE: the drain's bound of ${drain_seconds}s ran out before $what, with the pane still making model requests"
  mark drain-bound "$what"
  return 1
}
if ! line_is shown; then
  note "NOTE: no session line showed when storage returned"
elif drain_wait "the session line to clear" line_is cleared "$restored_at"; then
  shoot cleared
else
  shoot not-cleared
fi
send_settled() { answered "$send_token" && quiet_since 30; }
drain_wait "the Send to be answered and 30 s with no model request" send_settled || true
consumer_read end

# ---- the report ---------------------------------------------------------------------------------
begin report
record final
collect
printf 'quit\n' >>"$work/live.control"
soft_wait 30 "the live view to close" live_logged quit "" 0 || true
status=0
reported=1
helper read --evidence "$evidence" --dispatch "$dispatch_url" --user "$person" --expect "$listener_window" --frames "$frames" || status=$?
printf 'held in-flight limit: %s, plugin %s, Claude Code %s, %s frames\n' "$( [ "$status" = 0 ] && echo PASS || echo FAIL)" "$plugin_manifest" "$pin" "$frames"
exit "$status"
