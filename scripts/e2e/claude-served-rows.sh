#!/usr/bin/env bash
# shellcheck disable=SC2154,SC2317 # lib/rig.sh's starts and keepers and lib/loopback-dsn.sh assign the <name>_pid, port and DSN variables; the EXIT trap calls cleanup
# The served stack's rows of the Claude Code bridge: real Claude Code (the pinned native builds
# 2.1.310 and 2.1.311) under the release `legion claude-bridge`, with the claude-envoy server and
# the role plugins as a Legion launch names them, behind one Envoy listener on NATS, Dispatch
# serving its web app, and Chromium on Dispatch's live view. claude-served-rows.ts runs the rows;
# scripts/e2e/docs/claude-served-rows.md says what each asserts.
#
# This script builds the stack from the checkout and starts its services: natsd, one plain
# listener on a port a keeper holds (so a restart serves the same port), Dispatch on a database of
# the run's own, and dev-oidc-issuer for Dispatch's identity at the listener. The driver owns the
# sessions, the Messages stand-in, the TCP proxy in front of the session store and the browser.
#
#   bash scripts/e2e/claude-served-rows.sh --out <dir> [--rows <row>[,<row>…]] [--pins <pin>[,<pin>]]
#       [--control <name>] [--no-dispatch-proxy] [--main-stack] [--token-seed <seed>]
#
# --rows takes the driver's row names (`bun scripts/e2e/claude-served-rows.ts --list-rows`), every
# row by default; --pins takes 2.1.310 and 2.1.311, both by default. --control <name> applies
# scripts/e2e/claude-served-rows/controls/<name>.patch to the checkout before the builds and
# reverts it at the end, and runs only the rows that control is the negative control of: such a
# run must fail them, and the driver's report names the assertion each failed. --no-dispatch-proxy
# has each session reach Dispatch directly, not through its Dispatch proxy, so a row's outcome
# can be compared with and without the proxy.
#
# A run that selects handoff-main-dispatch also starts main's Dispatch, on a database of its own,
# for that row's session: the build SERVED_ROWS_MAIN_DISPATCH names, else one this script makes of
# packages/envoy's ./cmd/dispatch with -tags testhooks at the merge base of main and HEAD, which it
# reads from origin.
#
# --main-stack builds every part of the stack (legion, the listener, Dispatch and its web app,
# natsd, fixturebuckets and claude-envoy) from the merge base of main and HEAD, which it reads from
# origin, and runs this checkout's driver against it. Its launch builder's helper is the merge
# base's own where the merge base holds one, and HEAD's otherwise, run in the merge base's tree. It
# runs only the rows the driver names for main's stack (`--main-stack-rows`), builds no seam
# bridge, and takes no control. --token-seed <seed> makes the run's tokens from <seed>, so two runs
# given one seed that run the same rows on the same pins are sent the same answer bytes, as a row
# compared on main's stack and on HEAD's needs.
#
# Needs Linux on x86-64, go, bun, git, jq, curl, psql, python3, tar, sha256sum and od, HTTPS to
# registry.npmjs.org, a loopback PostgreSQL with pgvector (LEGION_TEST_PG_DSN), where the run makes
# and drops its own databases, an absolute TMPDIR of 40 characters at most (the bridge's inbox
# socket lies below it, and a Unix socket path holds 107 bytes), and a Chromium: Playwright's own
# (PLAYWRIGHT_BROWSERS_PATH, as a legion-remote-test --browser pod has it) unless
# SERVED_ROWS_CHROMIUM names another. Manual, never CI: it builds the whole stack, fetches Claude
# Code and drives Chromium, so it runs in a build Job.
#
# Exit status: 0 every selected row passed; 1 a row failed or a step failed (`FAIL <step>: …`);
# 2 refused (an input or tool is missing).
set -Eeuo pipefail
# shellcheck source-path=SCRIPTDIR source=lib/subreaper.sh disable=SC1091 # followed under shellcheck -x
. "$(dirname "$0")/lib/subreaper.sh"

chromium=${SERVED_ROWS_CHROMIUM:-} main_dispatch_bin=${SERVED_ROWS_MAIN_DISPATCH:-}
for variable in $(compgen -e); do
  case $variable in
    LEGION_E2E_SUBREAPER | LEGION_TEST_PG_DSN) ;;
    DISPATCH_* | ENVOY_* | LEGION_* | NATS_* | OMP* | PI_* | TMUX* | ANTHROPIC_* | CLAUDE_* | SERVED_ROWS_* | PGHOSTADDR | PGSERVICE | PGSERVICEFILE) unset "$variable" ;;
  esac
done

usage() { printf 'usage: bash scripts/e2e/claude-served-rows.sh --out <dir> [--rows <row>[,<row>...]] [--pins <pin>[,<pin>]] [--control <name>] [--no-dispatch-proxy] [--main-stack] [--token-seed <seed>]\n'; }
refuse() {
  printf 'claude-served-rows: %s\n' "$1" >&2
  exit 2
}
out='' rows='' pins='2.1.310,2.1.311' control='' proxy_args=() main_stack='' token_seed=''
while [[ $# -gt 0 ]]; do
  case $1 in
    --help) usage && exit 0 ;;
    --no-dispatch-proxy)
      proxy_args=(--no-dispatch-proxy)
      shift
      ;;
    --main-stack)
      main_stack=1
      shift
      ;;
    --token-seed)
      [[ $# -ge 2 && -n $2 ]] || { usage >&2 && exit 2; }
      token_seed=$2
      shift 2
      ;;
    --out | --rows | --pins | --control)
      [[ $# -ge 2 && -n $2 ]] || { usage >&2 && exit 2; }
      printf -v "${1#--}" '%s' "$2"
      shift 2
      ;;
    *) usage >&2 && exit 2 ;;
  esac
done
[[ -n $out ]] || { usage >&2 && exit 2; }
[[ -z $main_stack || -z $control ]] || refuse "--main-stack takes no control: a control patches this checkout, and main's stack is built from none of it"

root=$(cd "$(dirname "$0")/../.." && pwd -P)
driver=$root/scripts/e2e/claude-served-rows.ts
check=setup
# shellcheck disable=SC2034 # until_true (lib/rig.sh) reads it
timeout_hook=
note() { printf '   %s\n' "$*"; }
begin() {
  check=$1
  printf '== %s %s\n' "$(date -u +%FT%T.%3NZ)" "$check"
}
fail() {
  printf 'FAIL %s: %s\n' "$check" "$*" >&2
  exit 1
}

[[ $(uname -s) == Linux && $(uname -m) == x86_64 ]] || refuse 'Linux on x86-64 is required'
# python3 runs lib/rig.sh's held-port.py and lib/loopback-dsn.sh's loopback-dsn.py.
for tool in bun go git jq curl psql python3 tar sha256sum od; do
  command -v "$tool" >/dev/null || refuse "$tool is required"
done
[[ -n ${LEGION_TEST_PG_DSN:-} ]] || refuse 'LEGION_TEST_PG_DSN names no PostgreSQL server'
[[ ${TMPDIR:-} == /* && -d $TMPDIR && -w $TMPDIR ]] || refuse 'set TMPDIR to a writable absolute scratch directory'
((${#TMPDIR} <= 40)) || refuse "TMPDIR $TMPDIR is longer than 40 characters, too long for the bridge's inbox socket below it"
IFS=, read -r -a wanted_pins <<<"$pins"
for pin in "${wanted_pins[@]}"; do
  [[ $pin == 2.1.310 || $pin == 2.1.311 ]] || refuse "--pins takes 2.1.310 and 2.1.311, not $pin"
done
if [[ -e $out ]]; then
  [[ -d $out && -z $(find "$out" -mindepth 1 -print -quit) ]] || refuse "$out exists and is not an empty directory"
fi
mkdir -p -- "$out"
evidence=$(cd -- "$out" && pwd -P)
mkdir -p "$evidence/logs"
work=$(mktemp -d "${TMPDIR%/}/sr.XXXXXX")
export LEGION_E2E_RUN=$work
# shellcheck source-path=SCRIPTDIR source=lib/rig.sh disable=SC1091 # followed under shellcheck -x
. "$root/scripts/e2e/lib/rig.sh"
# shellcheck source-path=SCRIPTDIR source=lib/dispatch-identity.sh disable=SC1091 # followed under shellcheck -x
. "$root/scripts/e2e/lib/dispatch-identity.sh"

applied='' databases=() driver_status=''
cleanup() {
  local status=$? name
  trap - EXIT
  set +e
  stop_pid "${dispatch_pid:-}"
  stop_pid "${main_dispatch_pid:-}"
  stop_pid "${listener_pid:-}"
  stop_pid "${dispatch_identity_issuer_pid:-}"
  stop_pid "${natsd_pid:-}"
  stop_pid "${listener_keeper_pid:-}"
  stop_marked_processes "$work" || echo "the sweep of the run's processes failed" >&2
  for name in "${databases[@]}"; do
    psql_env LEGION_TEST_PG_DSN -X -q -c "drop database if exists \"$name\" with (force)" >>"$evidence/logs/psql.log" 2>&1
  done
  if [[ -n $applied ]]; then
    git -C "$root" apply -R -- "$applied" || printf 'claude-served-rows: could not revert %s; the checkout keeps the control\n' "$applied" >&2
  fi
  chmod -R u+rwx "$work" 2>/dev/null
  rm -rf -- "$work"
  printf 'claude-served-rows: exit %s (evidence %s)\n' "${driver_status:-$status}" "$evidence"
  exit "${driver_status:-$status}"
}
trap cleanup EXIT

head_commit=$(git -C "$root" rev-parse HEAD 2>/dev/null || echo unknown)
note "head $head_commit; pins $pins; control ${control:-none}; token seed ${token_seed:-none}; work $work; evidence $evidence"

# ---- the rows and the control -------------------------------------------------------------------
# The driver reads its rows only once the workspace's packages are installed, since it loads the
# modules its rows run.
begin install
(cd "$root" && bun install --frozen-lockfile) >"$evidence/logs/bun-install.log" 2>&1 || fail "bun install failed; see logs/bun-install.log"
row_args=()
[[ -z $rows ]] || row_args=(--rows "$rows")
if [[ -n $control ]]; then
  patch=$root/scripts/e2e/claude-served-rows/controls/$control.patch
  [[ -f $patch ]] || refuse "no control $control: $patch does not exist"
  control_rows=$(bun "$driver" --control-rows "$control") || refuse "the driver names no rows for the control $control"
  row_args=(--rows "${rows:-$control_rows}")
fi
if [[ -n $main_stack ]]; then
  main_stack_rows=$(bun "$driver" --main-stack-rows) || refuse "the driver names no rows for main's stack"
  IFS=, read -r -a wanted_rows <<<"$rows"
  for row in "${wanted_rows[@]}"; do
    [[ ,$main_stack_rows, == *,"$row",* ]] || refuse "--main-stack runs only $main_stack_rows, not $row"
  done
  row_args=(--rows "${rows:-$main_stack_rows}")
fi
bun "$driver" --check-rows "${row_args[@]}" >/dev/null || refuse 'the rows given are not the driver'\''s'
# Every row is selected where row_args names none.
want_main_dispatch=''
[[ ${#row_args[@]} -gt 0 && ,${row_args[1]}, != *,handoff-main-dispatch,* ]] || want_main_dispatch=1
if [[ -n $control ]]; then
  begin control
  git -C "$root" apply --check -- "$patch" || fail "the control $control does not apply to $head_commit"
  git -C "$root" apply -- "$patch"
  applied=$patch
  cp -- "$patch" "$evidence/control.patch"
  note "applied the control $control; the whole stack below is built from the checkout with it"
fi

# ---- builds -------------------------------------------------------------------------------------
# take_main_tree puts the tree of the merge base of main and HEAD, which it reads from origin, in
# $main_tree, once.
main_base='' main_tree=$work/main-tree
take_main_tree() {
  [[ -z $main_base ]] || return 0
  # shellcheck source-path=SCRIPTDIR source=lib/merge-base.sh disable=SC1091 # followed under shellcheck -x
  . "$root/scripts/e2e/lib/merge-base.sh"
  main_base=$(merge_base_with_main "$root" "$head_commit" "$work") ||
    fail "git could not read the merge base of main and $head_commit from origin"
  fetch_base_commit "$root" "$main_base" || fail "could not fetch $main_base from origin"
  mkdir -p "$main_tree"
  git -C "$root" archive "$main_base" | tar -x -C "$main_tree" || fail "could not take the tree of $main_base"
}
begin build
mkdir -p "$work/bin" "$work/plugin" "$work/claude"
stack_root=$root stack_commit=$head_commit
if [[ -n $main_stack ]]; then
  take_main_tree
  stack_root=$main_tree stack_commit=$main_base
  (cd "$stack_root" && bun install --frozen-lockfile) >"$evidence/logs/main-bun-install.log" 2>&1 ||
    fail "bun install at the merge base $main_base failed; see logs/main-bun-install.log"
  note "every part of the stack is built at the merge base $main_base; the driver is $head_commit's"
fi
{
  go -C "$stack_root/packages/daemon" build -o "$work/bin/legion" ./cmd/legion &&
    go -C "$stack_root/packages/envoy" build -o "$work/bin/envoy-listener" ./cmd/listener &&
    go -C "$stack_root/packages/envoy" build -tags testhooks -ldflags "-X main.buildCommit=$stack_commit" -o "$work/bin/dispatch" ./cmd/dispatch &&
    go -C "$stack_root/packages/envoy" build -o "$work/bin/natsd" ./internal/testnats/cmd/natsd &&
    go -C "$stack_root/packages/envoy" build -o "$work/bin/fixturebuckets" ./internal/testnats/cmd/fixturebuckets
} >"$evidence/logs/go.log" 2>&1 || fail "the Go builds failed; see logs/go.log"
{
  (cd "$stack_root/packages/contracts" && bun run build) &&
    (cd "$stack_root/packages/dispatch" && NODE_OPTIONS=--max-old-space-size=2048 DISPATCH_BUILD="$stack_commit" bun run build:web)
} >"$evidence/logs/web.log" 2>&1 || fail "Dispatch's web app did not build; see logs/web.log"
web_dist=$stack_root/packages/dispatch/web/dist
[[ -s $web_dist/index.html ]] || fail "the web build wrote no $web_dist/index.html"
bun "$stack_root/packages/claude-envoy/scripts/build.ts" --out "$work/plugin" >"$evidence/logs/plugin.log" 2>&1 ||
  fail "the claude-envoy of $stack_commit did not build; see logs/plugin.log"
for role_plugin in legion superpowers compound-engineering; do
  [[ -d $work/plugin/legion/roles/implementer/$role_plugin ]] || fail "the claude-envoy build wrote no role plugin legion/roles/implementer/$role_plugin"
done
if [[ -n $want_main_dispatch && -z $main_dispatch_bin ]]; then
  take_main_tree
  go -C "$main_tree/packages/envoy" build -tags testhooks -ldflags "-X main.buildCommit=$main_base" -o "$work/bin/main-dispatch" ./cmd/dispatch \
    >"$evidence/logs/main-dispatch-build.log" 2>&1 || fail "main's ./cmd/dispatch at $main_base did not build; see logs/main-dispatch-build.log"
  main_dispatch_bin=$work/bin/main-dispatch
  note "main's Dispatch built at the merge base $main_base"
fi
[[ -z $want_main_dispatch || -x $main_dispatch_bin ]] || refuse "SERVED_ROWS_MAIN_DISPATCH names no executable: $main_dispatch_bin"
# The bridge's command line and environment are the ones the stack's daemon builds for a Claude
# Code implementer's pod launch: TestServedRowsLaunch (internal/runtime/sandbox, under the e2e tag)
# writes what that runtime and internal/claudelaunch build, and each session takes them from there
# (lib/served-rows-session.ts, launchPlan).
launch_path=packages/daemon/internal/runtime/sandbox/servedrowslaunch_test.go
launch_copy=head launch_commit=$head_commit
if [[ -n $main_stack ]]; then
  # A merge base's own copy is built against its own runtime; a merge base older than it has none.
  if [[ -e $stack_root/$launch_path ]]; then
    launch_copy=merge-base launch_commit=$main_base
  else
    cp -- "$root/$launch_path" "$stack_root/$launch_path"
  fi
fi
(cd "$stack_root/packages/daemon" && SERVED_ROWS_LAUNCH_OUT="$work/launch.json" SERVED_ROWS_LEGION="$work/bin/legion" \
  SERVED_ROWS_PLUGIN="$work/plugin" go test -tags e2e -count=1 -run '^TestServedRowsLaunch$' ./internal/runtime/sandbox) \
  >"$evidence/logs/launch.log" 2>&1 || fail "the launch builder's helper failed; see logs/launch.log"
if [[ $launch_copy == merge-base ]]; then
  note "the launch builder's helper built is the merge base's own copy, at $launch_commit"
else
  note "the launch builder's helper built is the head's copy, at $launch_commit${main_stack:+, in the tree of the merge base $main_base}"
fi
[[ -s $work/launch.json ]] || fail "the launch builder's helper wrote no launch.json"
jq '{role, configDir, generationDir, fresh, resumed, mcp, env: [.env[] | sub("=.*"; "=…")]}' "$work/launch.json" >"$evidence/launch-builder.json"
# The seam bridge, for the rows whose fault is local to the bridge's own files (a failed or held
# sync of the journal, of a rewrite of it, or of the transcript), which no outside act gives the
# release bridge: the internal/claudebridge test binary built under the e2e tag, which compiles
# TestServedRowsSeamBridge into it. Each row that runs on it names the seam in its record. Main's
# stack runs no seam row, and its bridge has none of the seams.
seam_bridge=''
if [[ -z $main_stack ]]; then
  (cd "$root/packages/daemon" && go test -c -tags e2e -vet=off -o "$work/bin/seam-bridge.test" ./internal/claudebridge) \
    >"$evidence/logs/seam-bridge.log" 2>&1 || fail "the seam bridge did not build; see logs/seam-bridge.log"
  seam_bridge=$work/bin/seam-bridge.test
fi
bun "$root/scripts/e2e/claude-crash-recovery/fetch-claude.ts" "$work/claude" "${wanted_pins[@]}" \
  >"$evidence/logs/claude-fetch.log" 2>&1 || fail "Claude Code was not fetched; see logs/claude-fetch.log"
claude_pins='{}'
for pin in "${wanted_pins[@]}"; do
  binary=$work/claude/claude-$pin
  claude_pins=$(jq -c --arg pin "$pin" --arg path "$binary" --arg version "$("$binary" --version)" \
    --arg sha256 "$(sha256sum "$binary" | cut -d' ' -f1)" '. + {($pin): {path: $path, version: $version, sha256: $sha256}}' <<<"$claude_pins")
done
plugin_manifest=$(jq -c '{name, version, daemonApiVersion: .legion.daemonApiVersion}' "$work/plugin/package.json")
note "plugin $plugin_manifest; Claude Code $claude_pins; legion sha256 $(sha256sum "$work/bin/legion" | cut -d' ' -f1)"

# ---- services -----------------------------------------------------------------------------------
begin services
# The session windows of the run: a session that beats every second reads live, then gone 30 s
# after its last beat, and Dispatch's gone deadline of an accepted Send (one hour in production)
# is that horizon. The listener reaps every second.
heartbeat_ms=1000 live_window=10s gone_horizon=30s reap_interval=1s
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
setting_flags PATH="$PATH" HOME=/nonexistent LEGION_E2E_RUN="$work" ENVOY_API_TOKEN="$(cat "$work/envoy-token")" \
  ENVOY_LISTEN_HOST=127.0.0.1 ENVOY_MACHINE_ID="served-rows-$$" NATS_URLS="$nats_url" \
  ENVOY_SESSION_LIVE_WINDOW="$live_window" ENVOY_SESSION_GONE_HORIZON="$gone_horizon" ENVOY_SESSION_REAP_INTERVAL="$reap_interval" \
  "${dispatch_identity_listener_env[@]}"
start_kept listener listener_keeper ENVOY_LISTEN_FD "${setting_flags[@]}" -- "$work/bin/envoy-listener"
await_start listener "$listener_pid" 60 "the listener to serve" curl -fsS --max-time 2 -H "@$work/envoy-auth-header" "$envoy_url/v1/sessions"
dispatch_database=sr_dispatch_$$
psql_env LEGION_TEST_PG_DSN -X -q -v ON_ERROR_STOP=1 -c "create database \"$dispatch_database\"" >>"$evidence/logs/psql.log" 2>&1 ||
  fail "could not create $dispatch_database"
databases+=("$dispatch_database")
run_database_url_env dispatch_dsn LEGION_TEST_PG_DSN "$dispatch_database" "the run creates and drops a database there" || fail "$dispatch_dsn"
store_database=sr_store_$$
psql_env LEGION_TEST_PG_DSN -X -q -v ON_ERROR_STOP=1 -c "create database \"$store_database\"" >>"$evidence/logs/psql.log" 2>&1 ||
  fail "could not create $store_database"
databases+=("$store_database")
run_database_url_env store_dsn LEGION_TEST_PG_DSN "$store_database" "the run creates and drops a database there" || fail "$store_dsn"
setting_flags PATH="$PATH" HOME=/nonexistent LEGION_E2E_RUN="$work" DATABASE_URL="$dispatch_dsn" \
  DISPATCH_AGENT_TOKEN="$(cat "$work/dispatch-token")" DISPATCH_LISTEN_HOST=127.0.0.1 DISPATCH_IDENTITY=header:X-Dispatch-User \
  DISPATCH_IDENTITY_HEADER_TRUSTED=1 DISPATCH_SIGNING_KEY="$(od -An -N32 -tx1 /dev/urandom | tr -d ' \n')" \
  DISPATCH_WEB_DIST="$web_dist" ENVOY_URL="$envoy_url" ENVOY_TOKEN="$(cat "$work/envoy-token")" NATS_URLS="$nats_url" \
  ENVOY_SESSION_LIVE_WINDOW="$live_window" ENVOY_SESSION_GONE_HORIZON="$gone_horizon" \
  "${dispatch_identity_dispatch_env[@]}"
start_held dispatch dispatch_port DISPATCH_LISTEN_FD "${setting_flags[@]}" --env 'DISPATCH_PORT={port}' \
  --env 'DISPATCH_SERVER_URL=http://127.0.0.1:{port}' -- "$work/bin/dispatch"
dispatch_url=http://127.0.0.1:$dispatch_port
until_true 120 Dispatch sh -c 'curl -fsS --max-time 2 "$1/healthz" | jq -e ".ok and .nats"' _ "$dispatch_url"
note "NATS $nats_url, listener $envoy_url, Dispatch $dispatch_url"
main_dispatch_url=''
if [[ -n $want_main_dispatch ]]; then
  main_dispatch_database=sr_main_dispatch_$$
  psql_env LEGION_TEST_PG_DSN -X -q -v ON_ERROR_STOP=1 -c "create database \"$main_dispatch_database\"" >>"$evidence/logs/psql.log" 2>&1 ||
    fail "could not create $main_dispatch_database"
  databases+=("$main_dispatch_database")
  run_database_url_env main_dispatch_dsn LEGION_TEST_PG_DSN "$main_dispatch_database" "the run creates and drops a database there" ||
    fail "$main_dispatch_dsn"
  setting_flags PATH="$PATH" HOME=/nonexistent LEGION_E2E_RUN="$work" DATABASE_URL="$main_dispatch_dsn" \
    DISPATCH_AGENT_TOKEN="$(cat "$work/dispatch-token")" DISPATCH_LISTEN_HOST=127.0.0.1 DISPATCH_IDENTITY=header:X-Dispatch-User \
    DISPATCH_IDENTITY_HEADER_TRUSTED=1 DISPATCH_SIGNING_KEY="$(od -An -N32 -tx1 /dev/urandom | tr -d ' \n')" \
    DISPATCH_WEB_DIST="$web_dist" ENVOY_URL="$envoy_url" ENVOY_TOKEN="$(cat "$work/envoy-token")" NATS_URLS="$nats_url" \
    ENVOY_SESSION_LIVE_WINDOW="$live_window" ENVOY_SESSION_GONE_HORIZON="$gone_horizon" \
    "${dispatch_identity_dispatch_env[@]}"
  start_held main_dispatch main_dispatch_port DISPATCH_LISTEN_FD "${setting_flags[@]}" --env 'DISPATCH_PORT={port}' \
    --env 'DISPATCH_SERVER_URL=http://127.0.0.1:{port}' -- "$main_dispatch_bin"
  main_dispatch_url=http://127.0.0.1:$main_dispatch_port
  until_true 120 "main's Dispatch" sh -c 'curl -fsS --max-time 2 "$1/healthz" | jq -e .ok' _ "$main_dispatch_url"
  note "main's Dispatch $main_dispatch_url ($main_dispatch_bin, sha256 $(sha256sum "$main_dispatch_bin" | cut -d' ' -f1))"
fi

# ---- the rows -----------------------------------------------------------------------------------
begin rows
jq -n --arg root "$root" --arg work "$work" --arg evidence "$evidence" --arg head "$head_commit" \
  --arg stackCommit "$stack_commit" --argjson mainStack "$([[ -n $main_stack ]] && echo true || echo false)" --arg tokenSeed "$token_seed" \
  --arg launchCopy "$launch_copy" --arg launchCommit "$launch_commit" \
  --arg legion "$work/bin/legion" --argjson claude "$claude_pins" \
  --arg plugin "$work/plugin" --argjson pluginManifest "$plugin_manifest" --arg bun "$(command -v bun)" \
  --arg nats "$nats_url" --arg envoy "$envoy_url" --arg envoyToken "$work/envoy-token" \
  --arg dispatch "$dispatch_url" --arg mainDispatch "$main_dispatch_url" --arg agentToken "$work/dispatch-token" --arg storeDsn "$store_dsn" \
  --argjson heartbeatMs "$heartbeat_ms" --arg liveWindow "$live_window" --arg goneHorizon "$gone_horizon" \
  --arg control "$control" --arg chromium "$chromium" --arg launch "$work/launch.json" --arg seamBridge "$seam_bridge" \
  '{root: $root, work: $work, evidence: $evidence, head: $head, stackCommit: $stackCommit, mainStack: $mainStack,
    launchHelper: {copy: $launchCopy, commit: $launchCommit},
    tokenSeed: $tokenSeed, legion: $legion, claude: $claude,
    plugin: $plugin, pluginManifest: $pluginManifest, bun: $bun, nats: $nats, envoy: $envoy,
    envoyTokenFile: $envoyToken, dispatch: $dispatch, mainDispatch: $mainDispatch, agentTokenFile: $agentToken, storeDsn: $storeDsn,
    heartbeatMs: $heartbeatMs, liveWindow: $liveWindow, goneHorizon: $goneHorizon, control: $control,
    chromium: $chromium, launch: $launch, seamBridge: $seamBridge}' \
  >"$work/stack.json"
jq 'del(.storeDsn)' "$work/stack.json" >"$evidence/stack.json"
driver_status=0
bun "$driver" --stack "$work/stack.json" --pins "$pins" "${row_args[@]}" "${proxy_args[@]}" || driver_status=$?
