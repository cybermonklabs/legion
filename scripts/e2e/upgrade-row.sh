#!/usr/bin/env bash
# shellcheck disable=SC2154,SC2329 # lib/rig.sh (with the files it sources) and lib/dispatch-identity.sh assign the <name>_pid, port, DSN, started_at, setting_flags and dispatch_identity_* variables; the EXIT trap, until_true, soft_wait and "run_case_$name" call the functions
# Person's Sends across the first relaunch of a Claude Code tmux pane onto this checkout's bridge,
# from a daemon whose bridge keeps no journal. The gates: no accepted Send is lost, none reaches the
# model twice, none comes back as a card in place of the person's own turn, and the relaunched pane
# resumes the same session.
#
# The rig is a real `legion start` daemon under `runtime: tmux`, real Claude Code (the pinned
# native build), the Envoy listener, Dispatch and NATS, every service this checkout's, and a
# Messages stand-in of the run's own as every pane's model (upgrade-row.ts provider). The tree's
# root architect is lib/pane-stub.py, the stub Oh My Pi that answers the boot gate and sleeps; the
# implementer is the pane under test (`worker_backends: {implementer: claude}`). The panes reach
# Dispatch as a tmux deployment's do, through DISPATCH_URL and DISPATCH_TOKEN_FILE, here given as
# provider keys: a daemon with a dispatch_url opens the workflow, which logs in as GitHub Apps.
#
# Cases (UPGRADE_ROW_CASES, comma-separated; A,W,R by default):
#   A  the daemon built at UPGRADE_ROW_OLD_ROOT starts the pane with claude-envoy 7.3.0
#      (UPGRADE_ROW_LEGACY_TGZ, held to its sha256) in LEGION_CLAUDE_PLUGIN_DIR; that daemon
#      stops, the directory takes this checkout's plugin, and this checkout's daemon boots on the
#      same state directory, whose stale-plugin lane relaunches the pane.
#   C  as A, with the claude-envoy of UPGRADE_ROW_OLD_ROOT behind that commit's daemon, which must
#      be main at its merge base with HEAD, as git reads it from origin: its bridge keeps no journal
#      and its contract is below the head's, so the head daemon's boot moves the pane onto this
#      checkout's plugin across contracts.
#   D  as W, with C's plugin and daemon.
#   E  as A, with claude-envoy 8.3.3 behind the daemon of 8.3.3's own commit (contract 343): the
#      head daemon's boot moves the pane onto this checkout's plugin across contracts.
#   F  claude-envoy 9.0.2 behind the daemon of 9.0.2's own commit, which must declare the head's
#      contract: LEGION_CLAUDE_PLUGIN_DIR keeps 9.0.2 across the head daemon's boot, and the pane's
#      Claude Code is killed with S1's turn in flight, so the daemon's own resume starts this
#      checkout's bridge with the kept plugin; where the contracts differ the case fails before it
#      starts, and where that start is not on both, the run fails UNSTAGED.
#   W  as A, with S0's turn in flight across the restart: the lane holds the relaunch to the turn's
#      end, S1 arrives during that turn.
#   O  this checkout's plugin behind the daemon of UPGRADE_ROW_OLD_ROOT at another contract (C's
#      commit): that daemon refuses the registration, and the case records the refusal and what a
#      Send the pane took before it shows, judged by no Send gate (run_case_O).
#   R  as A, but the directory keeps 7.3.0 at the head daemon's boot, so the head refuses the first
#      start's registration, and the head's plugin takes the directory at that refusal (run_case_R).
#   M  as A, with the false-match, count, folded and late-frame Sends behind S1's turn and the
#      ordinary restart after the relaunch (run_case_M); FM, X, Y and Z are judged cannot-tell, and
#      every other Send by the ordinary gates.
#   N  as M, with C's plugin and daemon in place of 7.3.0's, so main's own claude-envoy takes the
#      moved Sends on the old pane (run_case_N).
#   P  as A, with PT and PC behind S1's held turn, which 7.3.0 accepts and answers with its
#      moved-Send reply as it closes at the relaunch; the relaunched pane stands for a new pod,
#      whose claude-envoy starts once the old pane's has exited, on plugin data of its own that
#      holds no turn file (run_case_P). PT is judged by the ordinary gates, PC cannot-tell, and the
#      run is UNSTAGED where either was not so moved.
#   T  no daemon: Claude Code interactive in a tmux pane with this checkout's claude-envoy as a
#      terminal session loads it, whose mod writes each Send. S1 is written into S0's held turn, and
#      the restart (Claude Code killed, `claude --resume` on the same plugin data) comes while the
#      case's Dispatch proxy holds S1's write receipt; S1 is judged by the receipt gate
#      (run_case_T, upgrade-row-r2.ts). T needs no UPGRADE_ROW_OLD_ROOT.
#   B0 no daemon: the claude-bridge of UPGRADE_ROW_OLD_ROOT, which takes no receipts, over this
#      checkout's claude-envoy. A0 goes while the session is idle, so that bridge writes it at once
#      and the model answers it; the restart waits for A0's receipt; A0 is judged by the receipt
#      gate (run_case_B0).
#   B1 as B0, but S2's turn is still held at the stand-in when the restart comes, and a second
#      restart follows; S2 is judged by the one-run gate (run_case_B1).
#   B2 as B1, with one restart and S3 queued at that bridge behind S2's held turn, so its line dies
#      with the bridge; S3 is judged by the cannot-tell gate (run_case_B2).
#   B3 as B0, upgraded: S1's row is taken by its words and its write saved, and
#      the restart, while the case's Dispatch proxy holds S1's write receipt, starts this checkout's
#      claude-bridge, which takes receipts; S1 is judged by the receipt gate (run_case_B3).
#   TW as T with no restart: Claude Code stopped by its pid past the mod's held poll, then W, whose
#      every offer fails not sent; over two offers W waits, each offer's handoff record cleared, and
#      the card reads the waiting line; then Claude Code continues (run_case_TW).
#   TC as TW, the stopped Claude Code then killed by the same pid after two offers, so the session
#      goes with the record cleared and W reads "Not delivered" (run_case_TC).
#   TG as T with no restart: S handed over and written, Claude Code killed while the case's proxy
#      holds S's write receipt, so the session goes with S's handoff recorded (run_case_TG).
#   VG as TG on B0's rig: the released bridge writes S, and that bridge is killed (run_case_VG).
#   VN on B0's rig: G held by the released bridge behind F's held turn, F released at once; where
#      the bridge answers G not taken, G runs at most once (run_case_VN).
#   VB as VN, F held past B's bound, so B's cannot-tell posts while its write is open; F's release
#      lets the bridge answer B taken, and the plugin posts the taken status (run_case_VB).
#   TC, TG and VG end their session for real, so the listener and Dispatch run with short session
#      windows, and no daemon case runs beside them.
# Sends, each a person's through Dispatch with a token of its own: an anchor before the upgrade
# (A0), S1 and S2 at the relaunch as each case says, and an anchor after (A1); in T, B1 and B2, the
# Send whose turn is held (S0, S2) is judged by the one-run gate, and B1, B2 and B3 send no A0.
# The last line is `upgrade row: <case>/<Send> <verdict>, …`, and the exit is 1 where a gate fails;
# table.md in the evidence holds the per-Send and per-case table.
#
# Inputs: UPGRADE_ROW_PIN (2.1.310 or 2.1.311), UPGRADE_ROW_OLD_ROOT (for C, D, N and O, a checkout
# of main's merge base with HEAD; for B0, B1, B2, B3, VN, VB and VG, a checkout whose claude-bridge
# takes no receipts and names no attempt rows; T, TW, TC and TG need none), UPGRADE_ROW_LEGACY_TGZ (a
# published claude-envoy package held to its sha256: 7.3.0 for A, M, P, R and W, 8.3.3 for E, 9.0.2
# for F), UPGRADE_ROW_EVIDENCE (kept), UPGRADE_ROW_TMUX_SRC (tmux sources for lib/build-tmux.sh, read
# only where no tmux is on PATH),
# LEGION_TEST_PG_DSN (a loopback PostgreSQL the run creates and drops its databases on).
set -Eeuo pipefail
# shellcheck source-path=SCRIPTDIR source=lib/subreaper.sh disable=SC1091 # followed under shellcheck -x
. "$(dirname "$0")/lib/subreaper.sh"

cases=${UPGRADE_ROW_CASES:-A,W,R}
pin=${UPGRADE_ROW_PIN:-}
old_root=${UPGRADE_ROW_OLD_ROOT:-}
legacy_tgz=${UPGRADE_ROW_LEGACY_TGZ:-}
evidence=${UPGRADE_ROW_EVIDENCE:-}
tmux_src=${UPGRADE_ROW_TMUX_SRC:-}
for variable in $(compgen -e); do
  case $variable in
    LEGION_E2E_SUBREAPER | LEGION_TEST_PG_DSN) ;;
    DISPATCH_* | ENVOY_* | LEGION_* | NATS_* | OMP* | PI_* | TMUX* | ANTHROPIC_* | CLAUDE_* | PGHOSTADDR | PGSERVICE | PGSERVICEFILE) unset "$variable" ;;
  esac
done

root=$(cd "$(dirname "$0")/../.." && pwd)
check=setup
# shellcheck disable=SC2034 # until_true (lib/rig.sh) reads it
timeout_hook=
person=upgrade-row
note() { printf '   %s\n' "$*"; }
begin() {
  check=$1
  printf '== %s %s\n' "$(date -u +%FT%T.%3NZ)" "$check"
}
fail() {
  printf 'FAIL %s: %s\n' "$check" "$*" >&2
  [ -z "${cev:-}" ] || [ ! -d "$cev" ] || printf '%s\n%s' "$check" "$*" | mark_abort "$cev" || true
  exit 1
}
[ -n "$evidence" ] || evidence=$(mktemp -d "${TMPDIR:-/tmp}/upgrade-row-evidence.XXXXXX")
mkdir -p "$evidence/logs"
# Each B case's bridge opens its log under the evidence path after changing directory.
evidence=$(cd "$evidence" && pwd)
work=$(mktemp -d "${TMPDIR:-/tmp}/ur.XXXXXX")
export LEGION_E2E_RUN=$work
# shellcheck source-path=SCRIPTDIR source=lib/rig.sh disable=SC1091 # followed under shellcheck -x
. "$root/scripts/e2e/lib/rig.sh"
# shellcheck source-path=SCRIPTDIR source=lib/dispatch-identity.sh disable=SC1091 # followed under shellcheck -x
. "$root/scripts/e2e/lib/dispatch-identity.sh"
# shellcheck source-path=SCRIPTDIR source=lib/upgrade-row-case.sh disable=SC1091 # followed under shellcheck -x
. "$root/scripts/e2e/lib/upgrade-row-case.sh"

daemons=()
tmux_servers=()
databases=()
# The watchers and samplers a case of a Send no restart decides runs until it ends (end_watchers).
case_watchers=()
case_name='' cdir='' cev='' state='' token='' session='' cli='' ptoken='' judged=''
cleanup() {
  local status=$? name
  trap - EXIT
  set +e
  if [ "$status" != 0 ] && [ -z "$judged" ]; then
    # fail records its own stop; a step that set -e ended left none, and its case stopped short all
    # the same.
    if [ -n "${cev:-}" ] && [ -d "$cev" ] && [ ! -e "$cev/aborted.json" ]; then
      printf '%s\nexit %s at: %s' "$check" "$status" "$BASH_COMMAND" | mark_abort "$cev"
    fi
    if [ -n "${cev:-}" ] && [ -z "$token" ]; then
      r2_collect >/dev/null 2>&1
    elif [ -n "${cev:-}" ]; then
      { claim_json >"$cev/claim-final.json.next" && mv -f "$cev/claim-final.json.next" "$cev/claim-final.json" && collect; } >/dev/null 2>&1
    fi
    for name in "${daemons[@]}"; do
      printf '== the last 20 lines of logs/%s.log\n' "$name"
      tail -n 20 "$evidence/logs/$name.log" | cut -c1-700
    done
  fi
  for name in "${daemons[@]}"; do stop_pid "${daemon_pids[$name]:-}"; done
  for name in "${tmux_servers[@]}"; do
    TMUX_TMPDIR=${name%%|*} "$tmux_bin" -L "${name#*|}" kill-server >/dev/null 2>&1
  done
  if [ "$status" != 0 ] && [ -z "$judged" ] && [ -n "${dispatch_url:-}" ] && [ -s "$evidence/provider.jsonl" ]; then
    printf '== the per-Send table so far\n'
    helper read --evidence "$evidence" --dispatch "$dispatch_url" --user "$person" 2>&1 | tail -n 40
  fi
  stop_pid "${monitor_pid:-}"
  stop_pid "${provider_pid:-}"
  stop_pid "${dispatch_pid:-}"
  stop_pid "${listener_pid:-}"
  stop_pid "${dispatch_identity_issuer_pid:-}"
  stop_pid "${natsd_pid:-}"
  stop_pid "${case_proxy_pid:-}"
  stop_pid "${case_bridge_pid:-}"
  for name in "${case_watchers[@]}"; do stop_pid "$name"; done
  for name in "${!keeper_pids[@]}"; do stop_pid "${keeper_pids[$name]}"; done
  stop_marked_processes "$work" || echo "the sweep of the run's processes failed" >&2
  for name in "${databases[@]}"; do
    psql_env LEGION_TEST_PG_DSN -X -q -c "drop database if exists \"$name\" with (force)" >>"$evidence/logs/psql.log" 2>&1
  done
  rm -rf -- "$work"
  printf 'upgrade row: driver exit %s (evidence %s)\n' "$status" "$evidence"
  exit "$status"
}
trap cleanup EXIT
declare -A keeper_pids=() daemon_pids=()
tmux_bin=

# ---- prerequisites ------------------------------------------------------------------------------
begin prerequisites
for tool in bun go jq curl psql python3 tar sha256sum od; do
  command -v "$tool" >/dev/null || fail "$tool is not on PATH"
done
[[ $pin == 2.1.310 || $pin == 2.1.311 ]] || fail "UPGRADE_ROW_PIN is '$pin'; it is 2.1.310 or 2.1.311"
[ -n "${LEGION_TEST_PG_DSN:-}" ] || fail "LEGION_TEST_PG_DSN is required"
# The keys are quoted: shfmt, which lib/source-scan.ts parses every e2e script with, reads an
# unquoted [7.3.0] as arithmetic and refuses the file.
declare -A package_sha256=(
  ["7.3.0"]=9dc441313fbbcf606536b56df3ac1b16695c38e01dbdea9ea0c726fc3428a127
  ["8.3.3"]=cb57e9742fe6cdfdd96577487bcc87626e81c86b4d589a8a2c8bff2437e90b8c
  ["9.0.2"]=de7b7802e968d8e9819e1f533abafbc0ebabc91d37ddbdbb85294746fa8e61b4
)
legacy_version=
if [ -n "$legacy_tgz" ]; then
  [ -r "$legacy_tgz" ] || fail "UPGRADE_ROW_LEGACY_TGZ $legacy_tgz is not readable"
  legacy_sum=$(sha256sum "$legacy_tgz" | cut -d' ' -f1)
  for version in "${!package_sha256[@]}"; do
    [ "${package_sha256[$version]}" != "$legacy_sum" ] || legacy_version=$version
  done
  [ -n "$legacy_version" ] || fail "UPGRADE_ROW_LEGACY_TGZ (sha256 $legacy_sum) is none of the published claude-envoy packages ${!package_sha256[*]}"
fi
IFS=, read -r -a wanted <<<"$cases"
ends_session=
for name in "${wanted[@]}"; do
  case $name in
    A | C | D | E | F | M | N | O | P | R | W) [ -d "$old_root/packages/daemon" ] || fail "case $name needs UPGRADE_ROW_OLD_ROOT, a checkout of the daemon that starts the pane" ;;
    B0 | B1 | B2 | B3 | VN | VB | VG)
      [ -d "$old_root/packages/daemon/internal/claudebridge" ] || fail "case $name needs UPGRADE_ROW_OLD_ROOT, a checkout of the claude-bridge that runs the pane"
      # The plugin writes a line under its message's tag only to a bridge that takes no receipts and
      # names no attempt rows, as every released bridge does.
      ! grep -q -s -E 'LEGION_CLAUDE_INBOX_(RECEIPTS|ATTEMPT_ROWS)' "$old_root"/packages/daemon/internal/claudebridge/*.go ||
        fail "case $name needs a claude-bridge that takes no receipts and names no attempt rows; the one at UPGRADE_ROW_OLD_ROOT names LEGION_CLAUDE_INBOX_RECEIPTS or LEGION_CLAUDE_INBOX_ATTEMPT_ROWS"
      ;;
    T | TW | TC | TG) ;;
    *) fail "'$name' is no case; the cases are A, B0, B1, B2, B3, C, D, E, F, M, N, O, P, R, T, TC, TG, TW, VB, VG, VN and W" ;;
  esac
  case $name in TC | TG | VG) ends_session=1 ;; esac
  package=
  case $name in A | M | P | R | W) package=7.3.0 ;; E) package=8.3.3 ;; F) package=9.0.2 ;; esac
  [ -z "$package" ] || [ "$legacy_version" = "$package" ] ||
    fail "case $name needs UPGRADE_ROW_LEGACY_TGZ, the claude-envoy $package tarball; it is ${legacy_version:-not given}"
done
if [ -n "$ends_session" ]; then
  for name in "${wanted[@]}"; do
    case $name in
      A | C | D | E | F | M | N | O | P | R | W)
        fail "case $name runs a daemon's pane, whose server beats too seldom for the short session windows cases TC, TG and VG run under; run those cases apart from it"
        ;;
    esac
  done
fi
if command -v tmux >/dev/null; then
  tmux_bin=$(command -v tmux)
else
  [ -r "$tmux_src" ] || fail "no tmux on PATH and no UPGRADE_ROW_TMUX_SRC to build one from"
  mkdir -p "$work/tmux-build/src"
  tar -xzf "$tmux_src" -C "$work/tmux-build/src"
  tmux_bin=$(TMUX_BUILD_PREFIX="$work/tmux-build" bash "$root/scripts/e2e/lib/build-tmux.sh" 2>"$evidence/logs/tmux-build.log")/tmux ||
    fail "tmux did not build; see logs/tmux-build.log"
fi
note "tmux $("$tmux_bin" -V) at $tmux_bin; work $work; evidence $evidence"
head_commit=$(git -C "$root" rev-parse HEAD 2>/dev/null || echo unknown)
old_commit=$( [ -z "$old_root" ] || git -C "$old_root" rev-parse HEAD 2>/dev/null || echo unknown)
note "head $head_commit (parent $(git -C "$root" rev-parse --verify -q 'HEAD^' 2>/dev/null || echo 'not fetched')), old $old_commit, pin $pin, cases $cases"
if [[ ,$cases, == *,C,* || ,$cases, == *,D,* || ,$cases, == *,N,* || ,$cases, == *,O,* ]]; then
  # shellcheck source-path=SCRIPTDIR source=lib/merge-base.sh disable=SC1091 # followed under shellcheck -x
  . "$root/scripts/e2e/lib/merge-base.sh"
  main_base=$(merge_base_with_main "$root" "$head_commit" "$work") ||
    fail "git could not read the merge base of main and $head_commit from origin"
  [ "$old_commit" = "$main_base" ] ||
    fail "cases C, D, N and O run main's own daemon and plugin at main's merge base with the head, $main_base; UPGRADE_ROW_OLD_ROOT is at $old_commit"
  note "main's merge base with the head is $main_base, the old daemon's commit"
fi

# ---- builds -------------------------------------------------------------------------------------
begin build
mkdir -p "$work/bin" "$work/old" "$work/plugins" "$work/claude"
{
  go -C "$root/packages/daemon" build -o "$work/bin/legion" ./cmd/legion &&
    go -C "$root/packages/envoy" build -o "$work/bin/envoy-listener" ./cmd/listener &&
    go -C "$root/packages/envoy" build -ldflags "-X main.buildCommit=$head_commit" -o "$work/bin/dispatch" ./cmd/dispatch &&
    go -C "$root/packages/envoy" build -o "$work/bin/natsd" ./internal/testnats/cmd/natsd &&
    go -C "$root/packages/envoy" build -o "$work/bin/fixturebuckets" ./internal/testnats/cmd/fixturebuckets
} >"$evidence/logs/go-head.log" 2>&1 || fail "the head's Go builds failed; see logs/go-head.log"
if [ -n "$old_root" ]; then
  go -C "$old_root/packages/daemon" build -o "$work/old/legion" ./cmd/legion >"$evidence/logs/go-old.log" 2>&1 ||
    fail "the old daemon did not build; see logs/go-old.log"
fi
(cd "$root" && bun install --frozen-lockfile) >"$evidence/logs/bun-install.log" 2>&1 || fail "bun install failed; see logs/bun-install.log"
bun "$root/packages/claude-envoy/scripts/build.ts" --out "$work/plugins/head" >"$evidence/logs/plugin-head.log" 2>&1 ||
  fail "the head's claude-envoy did not build; see logs/plugin-head.log"
head_contract=$(bash "$root/scripts/daemon-contract.sh")
old_contract=
[ -z "$old_root" ] || old_contract=$(bash "$old_root/scripts/daemon-contract.sh")
if [[ ,$cases, == *,C,* || ,$cases, == *,D,* || ,$cases, == *,N,* ]]; then
  (cd "$old_root" && bun install --frozen-lockfile) >"$evidence/logs/bun-install-old.log" 2>&1 || fail "bun install at the old checkout failed"
  bun "$old_root/packages/claude-envoy/scripts/build.ts" --out "$work/plugins/old" >"$evidence/logs/plugin-old.log" 2>&1 ||
    fail "the old checkout's claude-envoy did not build; see logs/plugin-old.log"
fi
if [ -n "$legacy_tgz" ]; then
  printf '%s  %s\n' "${package_sha256[$legacy_version]}" "$legacy_tgz" | sha256sum --check >"$evidence/legacy-sha256.txt" ||
    fail "the legacy tarball is not the published @sjawhar/claude-envoy@$legacy_version"
  mkdir -p "$work/plugins/legacy"
  tar -xzf "$legacy_tgz" -C "$work/plugins/legacy" --strip-components=1
  jq -e --arg v "$legacy_version" '.name == "@sjawhar/claude-envoy" and .version == $v' "$work/plugins/legacy/package.json" >/dev/null ||
    fail "the legacy tarball is not claude-envoy $legacy_version"
fi
for dir in "$work"/plugins/*; do
  note "plugin $(basename "$dir"): $(jq -c '{name, version, daemonApiVersion: .legion.daemonApiVersion}' "$dir/package.json")"
done
bun "$root/scripts/e2e/claude-crash-recovery/fetch-claude.ts" "$work/claude" "$pin" >"$evidence/logs/claude-fetch.log" 2>&1 ||
  fail "Claude Code $pin was not fetched; see logs/claude-fetch.log"
claude_bin=$work/claude/claude-$pin
note "Claude Code $("$claude_bin" --version) at $claude_bin; contracts: head $head_contract, old ${old_contract:-none}"
sha256sum "$work/bin/legion" "$work/old/legion" "$claude_bin" 2>/dev/null | tee "$evidence/build-sha256.txt" | sed 's/^/   /'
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
# A case that ends its session for real (TC, TG, VG) reads what Dispatch's own gone deadline leaves
# of its Send, so the listener and Dispatch take the session windows claude-served-rows.sh gives
# them: a session that beats every second, as each R2 case's server does (ENVOY_HEARTBEAT_MS),
# reads live, gone 30 s after its last beat, and Dispatch's gone deadline is that horizon. The
# listener reaps every second.
session_windows=() reap_window=() gone_horizon_ms=3600000
if [ -n "$ends_session" ]; then
  session_windows=(ENVOY_SESSION_LIVE_WINDOW=10s ENVOY_SESSION_GONE_HORIZON=30s)
  reap_window=(ENVOY_SESSION_REAP_INTERVAL=1s)
  gone_horizon_ms=30000
fi
listener_settings=(PATH="$PATH" HOME=/nonexistent LEGION_E2E_RUN="$work" ENVOY_API_TOKEN="$(cat "$work/envoy-token")"
  ENVOY_LISTEN_HOST=127.0.0.1 ENVOY_MACHINE_ID="upgrade-row-$$" NATS_URLS="$nats_url" "${session_windows[@]}" "${reap_window[@]}"
  "${dispatch_identity_listener_env[@]}")
setting_flags "${listener_settings[@]}"
start_held listener listener_port ENVOY_LISTEN_FD "${setting_flags[@]}" --env 'PORT={port}' -- "$work/bin/envoy-listener"
envoy_url=http://127.0.0.1:$listener_port
until_true 60 "the listener" curl -fsS --max-time 2 -H "@$work/envoy-auth-header" "$envoy_url/v1/sessions"
dispatch_database=ur_dispatch_$$
psql_env LEGION_TEST_PG_DSN -X -q -v ON_ERROR_STOP=1 -c "create database \"$dispatch_database\"" >>"$evidence/logs/psql.log" 2>&1 ||
  fail "could not create $dispatch_database"
databases+=("$dispatch_database")
run_database_url_env dispatch_dsn LEGION_TEST_PG_DSN "$dispatch_database" "the run creates and drops a database there" || fail "$dispatch_dsn"
dispatch_settings=(PATH="$PATH" HOME=/nonexistent LEGION_E2E_RUN="$work" DATABASE_URL="$dispatch_dsn"
  DISPATCH_AGENT_TOKEN="$(cat "$work/dispatch-token")" DISPATCH_LISTEN_HOST=127.0.0.1 DISPATCH_IDENTITY=header:X-Dispatch-User
  DISPATCH_IDENTITY_HEADER_TRUSTED=1 DISPATCH_SIGNING_KEY="$(od -An -N32 -tx1 /dev/urandom | tr -d ' \n')"
  ENVOY_URL="$envoy_url" ENVOY_TOKEN="$(cat "$work/envoy-token")" NATS_URLS="$nats_url" "${session_windows[@]}"
  "${dispatch_identity_dispatch_env[@]}")
setting_flags "${dispatch_settings[@]}"
start_held dispatch dispatch_port DISPATCH_LISTEN_FD "${setting_flags[@]}" --env 'DISPATCH_PORT={port}' \
  --env 'DISPATCH_SERVER_URL=http://127.0.0.1:{port}' -- "$work/bin/dispatch"
dispatch_url=http://127.0.0.1:$dispatch_port
until_true 120 Dispatch sh -c 'curl -fsS --max-time 2 "$1/healthz" | jq -e ".ok and .nats"' _ "$dispatch_url"
# The windows each service runs with, read from its own environment: the setup fact of each case
# that ends its session (sendCaseVerdict in upgrade-row-r2.ts).
if [ -n "$ends_session" ]; then
  jq -n --arg live "$(env_of "$listener_pid" ENVOY_SESSION_LIVE_WINDOW || true)" \
    --arg gone "$(env_of "$listener_pid" ENVOY_SESSION_GONE_HORIZON || true)" \
    --arg reap "$(env_of "$listener_pid" ENVOY_SESSION_REAP_INTERVAL || true)" \
    --arg dispatchLive "$(env_of "$dispatch_pid" ENVOY_SESSION_LIVE_WINDOW || true)" \
    --arg dispatchGone "$(env_of "$dispatch_pid" ENVOY_SESSION_GONE_HORIZON || true)" \
    '{listener: {ENVOY_SESSION_LIVE_WINDOW: $live, ENVOY_SESSION_GONE_HORIZON: $gone, ENVOY_SESSION_REAP_INTERVAL: $reap},
      dispatch: {ENVOY_SESSION_LIVE_WINDOW: $dispatchLive, ENVOY_SESSION_GONE_HORIZON: $dispatchGone}}' >"$evidence/session-windows.json"
  note "session windows: $(jq -c . "$evidence/session-windows.json")"
fi
start_process provider bun "$root/scripts/e2e/upgrade-row.ts" provider --log "$evidence/provider.jsonl" --port-file "$work/provider.port"
until_true 30 "the Messages stand-in" test -s "$work/provider.port"
provider_url=http://127.0.0.1:$(cat "$work/provider.port")
# Each case's LEGION_BUN_PATH, the wrapper case_setup writes, which the monitor passes over until it
# runs bun.
plugin_wrapper='plugin-bun'
start_process monitor bun "$root/scripts/e2e/upgrade-row.ts" monitor --out "$evidence/processes.jsonl" --mark "$work" \
  --legion "$work/bin/legion,$work/old/legion" --claude "$claude_bin" --plugin-wrapper "$plugin_wrapper"
note "NATS $nats_url, listener $envoy_url, Dispatch $dispatch_url, Messages stand-in $provider_url"

# ---- one case's rig -----------------------------------------------------------------------------
helper() { bun "$root/scripts/e2e/upgrade-row.ts" "$@"; }
token_of() { printf 'UR%s%s-%s' "$1" "$2" "$(od -An -N5 -tx1 /dev/urandom | tr -d ' \n')"; }

# case_setup NAME lays out one case: its project, state directory, database, kept port, the
# implementer claim's Claude Code directory (model and key helper), the provider keys and
# legion.yaml. The case's own variables are globals the steps below read.
case_setup() {
  case_name=$1
  cdir=$work/case-$1
  cev=$evidence/case-$1
  mkdir -p "$cdir"/{home,tmp,xdg,stub,provider} "$cev/sends" "$cev/watch"
  mkdir -m 0700 "$cdir/tmux" "$cdir/state"
  state=$cdir/state
  project=UR$1$((RANDOM % 90000 + 10000))
  ptoken=${project,,}
  issue_root=UPG-1
  issue=UPG-2
  token=legion-$ptoken-upg-2-implementer
  plugin_live=$cdir/plugin
  tmux_servers+=("$cdir/tmux|legion-$ptoken")
  local db=ur_${1,,}_$$
  psql_env LEGION_TEST_PG_DSN -X -q -v ON_ERROR_STOP=1 -c "create database \"$db\"" >>"$evidence/logs/psql.log" 2>&1 || fail "could not create $db"
  databases+=("$db")
  run_database_url_env daemon_dsn LEGION_TEST_PG_DSN "$db" "the run creates and drops a database there" || fail "$daemon_dsn"
  keep_port "keeper_$1" daemon_port
  # keep_port starts the keeper as this shell's last background job (start_process), so $! is its pid.
  keeper_pids[$1]=$!
  (umask 077 && printf 'upgrade-row-operator-%s\n' "$project" >"$cdir/operator-token")
  (
    umask 077
    printf '%s' "$dispatch_url" >"$cdir/provider/DISPATCH_URL"
    printf '%s' "$work/dispatch-token" >"$cdir/provider/DISPATCH_TOKEN_FILE"
  )
  printf '#!/bin/sh\necho upgrade-row-stand-in-key\n' >"$cdir/claude-key-command"
  chmod 0700 "$cdir/claude-key-command"
  # Every daemon runs the claude-envoy server as LEGION_BUN_PATH with the plugin's
  # dist/envoy-channel.js (claudelaunch.MCPConfig). This wrapper, named there, copies each server's
  # stderr (its envoy-channel: lines) into plugin-stderr-gen<generation>-<pid>.log beside the case's
  # other evidence, by the pane's LEGION_GENERATION and the server's pid as processes.jsonl records
  # it; the server's stderr stays a pipe that Claude Code reads. With -p the copy goes on once
  # Claude Code has exited, so the lines of a stop that outlasts it are kept too.
  # shellcheck disable=SC2016 # the wrapper expands these, not this shell
  printf '#!/usr/bin/env bash\nexec %q "$@" 2> >(tee -p -a %q/plugin-stderr-gen"$LEGION_GENERATION"-$$.log >&2)\n' \
    "$bun_bin" "$cev" >"$cdir/$plugin_wrapper"
  chmod 0755 "$cdir/$plugin_wrapper"
  mkdir -p "$state/claude/$token"
  jq -n --arg helper "$cdir/claude-key-command" --arg model claude-sonnet-4-5 '{apiKeyHelper: $helper, model: $model}' \
    >"$state/claude/$token/settings.json"
  printf 'You are the implementer of a Legion upgrade proof. Answer each message in one line.\n' >"$cdir/role-prompt.md"
  printf '{"ignore_sigterm": [], "hostile": {"issues": []}, "reads": []}\n' >"$cdir/stub/instructions.json"
  local pane_path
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
  jq -n --arg case "$1" --arg project "$project" --arg token "$token" --arg head "$head_commit" --arg old "$old_commit" \
    --arg pin "$pin" --arg headContract "$head_contract" --arg oldContract "$old_contract" --arg package "$legacy_version" \
    '{case: $case, project: $project, token: $token, head: $head, old: $old, pin: $pin, headContract: $headContract, oldContract: $oldContract, legacyPackage: $package}' \
    >"$cev/case.json"
  note "case $1: project $project, claim $token, state $state"
}

# gate_for CHECKOUT CONTRACT writes the stub Oh My Pi from CHECKOUT's lib/pane-stub.py and the two
# plugin manifests its boot gate reads, pi-legion's declaring CONTRACT (lib/pane-rig.sh's).
gate_for() {
  local checkout=$1 contract=$2 plugins=$cdir/home/.omp/plugins/node_modules/@sjawhar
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
  ' "$cdir/stub/instructions.json" >"$cdir/stub/omp.next"
  cat "$checkout/scripts/e2e/lib/pane-stub.py" >>"$cdir/stub/omp.next"
  chmod 0755 "$cdir/stub/omp.next"
  mv -f "$cdir/stub/omp.next" "$cdir/stub/omp"
  mkdir -p "$plugins/pi-legion" "$plugins/pi-envoy"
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
  ' "$checkout/packages/pi-legion/package.json" "$plugins/pi-legion/package.json" "$contract"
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
  ' "$checkout/packages/pi-envoy/package.json" "$plugins/pi-envoy/package.json"
}

# put_plugin SOURCE replaces the case's LEGION_CLAUDE_PLUGIN_DIR with a copy of SOURCE by a rename,
# keeping the directory it replaces beside it.
put_plugin() {
  rm -rf -- "$plugin_live.next"
  cp -a "$1" "$plugin_live.next"
  if [ -e "$plugin_live" ]; then mv "$plugin_live" "$plugin_live.$(date +%s%N)"; fi
  mv "$plugin_live.next" "$plugin_live"
  note "LEGION_CLAUDE_PLUGIN_DIR $plugin_live now holds $(jq -c '{version, daemonApiVersion: .legion.daemonApiVersion}' "$plugin_live/package.json")"
}

# start_daemon NAME BINARY starts BINARY's `legion start` on the case's legion.yaml and kept port.
start_daemon() {
  local name=$1 binary=$2
  daemons+=("$name")
  cli=$binary
  start_kept "$name" "keeper_$case_name" LEGION_LISTEN_FD -- env -i PATH="$(legion_path "$state" "$PATH")" LEGION_E2E_RUN="$work" \
    LEGION_LISTEN_FD=3 HOME="$cdir/home" TERM=dumb TMPDIR="$cdir/tmp" TMUX_TMPDIR="$cdir/tmux" XDG_STATE_HOME="$cdir/xdg" \
    LEGION_OMP_PATH="$cdir/stub/omp" LEGION_TMUX_PATH="$tmux_bin" LEGION_CLAUDE_PATH="$claude_bin" LEGION_BUN_PATH="$cdir/$plugin_wrapper" \
    LEGION_CLAUDE_PLUGIN_DIR="$plugin_live" "$binary" start --config "$cdir/legion.yaml"
  # start_kept starts the daemon as this shell's last background job (start_process), so $! is its pid.
  daemon_pids[$name]=$!
  await_start "$name" "${daemon_pids[$name]}" 300 "the daemon $name to answer /healthz" curl -fsS --max-time 5 "http://127.0.0.1:$daemon_port/healthz"
  note "daemon $name ($binary) serves on 127.0.0.1:$daemon_port"
}

stop_daemon() {
  local name=$1 pid start i
  pid=${daemon_pids[$name]}
  start=${started_at[$pid]}
  freeze_if "$pid" "$start" TERM || fail "the daemon $name could not be sent SIGTERM"
  for ((i = 0; i < 600; i++)); do
    [ "$(proc_start "$pid")" = "$start" ] || break
    sleep 0.2
  done
  [ "$(proc_start "$pid")" != "$start" ] || fail "the daemon $name did not exit within 120 s of SIGTERM"
  note "the daemon $name exited on SIGTERM"
}

claims() { "$cli" claims "$1" --config "$cdir/legion.yaml" --operator-token-file "$cdir/operator-token" "${@:2}"; }
claim_json() { claims list --json 2>>"$cev/legion-cli.log" | jq -ce --arg t "$token" '.claims[] | select(.token == $t)'; }
claim_is() { claim_json | jq -e "$1" >/dev/null; }
spawn() {
  claims spawn --json --tree "$issue_root" --issue "$1" --role "$2" --prompt-file "$cdir/role-prompt.md" \
    >"$cev/spawn-$1-$2.json" 2>>"$cev/legion-cli.log" || fail "the spawn of $2 on $1 was refused; see $cev/legion-cli.log"
  note "spawned $(jq -r .token "$cev/spawn-$1-$2.json")"
}
envoy_live() {
  curl -fsS --max-time 3 -H "@$work/envoy-auth-header" "$envoy_url/v1/registry/$1?include=unresponsive" | jq -e '.state == "live"' >/dev/null
}
dispatch_knows() {
  curl -fsS --max-time 5 -H "X-Dispatch-User: $person" "$dispatch_url/api/v1/agents" |
    jq -e --arg s "$1" '(if type == "array" then . else (.agents // []) end) | any(.session_id == $s)' >/dev/null
}
# answered TOKEN: the stand-in answered a conversation request whose newest user text names TOKEN.
answered() {
  jq -s -e --arg t "$1" '([.[] | select(.kind == "request" and .main and (.lastUserTokens | index($t))) | .seq]) as $s
    | any(.[]; .kind == "answered" and ((.seq as $q | $s | index($q)) != null))' "$evidence/provider.jsonl" >/dev/null
}
requested() {
  jq -s -e --arg t "$1" 'any(.[]; .kind == "request" and .main and (.lastUserTokens | index($t)))' "$evidence/provider.jsonl" >/dev/null
}
settled() {
  curl -fsS --max-time 5 -H "X-Dispatch-User: $person" "$dispatch_url/api/v1/messages/$1" |
    jq -e '.message.deliveries[-1] | (.accepted_as != null or .write_receipt == "written" or .reply_id != null or .state == "failed")' >/dev/null
}
accepted() {
  curl -fsS --max-time 5 -H "X-Dispatch-User: $person" "$dispatch_url/api/v1/messages/$1" |
    jq -e '.message.deliveries[-1].accepted_as == "user_turn"' >/dev/null
}
# A case with no claim (T, B0, B1, B2, B3) has no claim to be at rest.
at_rest() { [ -z "$token" ] || claim_is '(.state == "idle" or .state == "ready") and .pending == null'; }
delay() { printf '{"token":"%s","ms":%s}' "$1" "$2" | curl -fsS -X POST -H 'content-type: application/json' --data @- "$provider_url/__ur/delay" >/dev/null; }
spec() {
  jq -cn --arg label "$1" --arg case "$case_name" --arg token "$2" --arg text "$3" --arg session "${4:-}" \
    '{label: $label, case: $case, token: $token, text: $text, session: $session}'
}
send_now() {
  helper send --dispatch "$dispatch_url" --user "$person" --spec "$1" --out "$cev/sends/$2.json" --deadline-ms 60000 ||
    fail "the Send $2 was not stored; see $cev/sends/$2.json"
}
# soft_wait SECONDS DESCRIPTION COMMAND… is until_true for a wait whose running out is a finding,
# not the end of the run: it notes the timeout and returns 1.
soft_wait() {
  local limit=$1 what=$2 began=$SECONDS
  shift 2
  while ((SECONDS - began < limit)); do
    if "$@" >/dev/null 2>&1; then return 0; fi
    sleep 0.5
  done
  note "NOTE: ${limit}s passed and $what did not happen"
  return 1
}
# anchor LABEL: an ordinary Send, waited for until the stand-in answered it, the claim is at rest and
# Dispatch holds an outcome for it.
anchor() {
  local label=$1 tok id
  tok=$(token_of "$case_name" "$label")
  send_now "$(spec "$label" "$tok" "Upgrade row case $case_name, anchor $label: reply with $tok." "$session")" "$label"
  id=$(jq -r .id "$cev/sends/$label.json")
  until_true 180 "the stand-in to answer $label" answered "$tok"
  until_true 120 "the claim to be at rest after $label" at_rest
  soft_wait 60 "Dispatch to hold an outcome for $label" settled "$id" || true
}
# quiet SECONDS LIMIT waits, bounded by LIMIT, for SECONDS with no new model request while the
# claim is at rest: what a late redelivery would break.
quiet_since() {
  local last
  last=$(jq -s '[.[] | select(.kind == "request") | .at] | max // 0' "$evidence/provider.jsonl")
  [ $(($(date +%s%3N) - last)) -ge $(($1 * 1000)) ] && at_rest
}
quiet() {
  until_true "$2" "${1}s with no model request and the claim at rest" quiet_since "$1"
  mark_settled "$cev"
}
pipe_pane() {
  local pane
  pane=$(claim_json | jq -r '.locator.tmux.pane // empty') || return 0
  [ -n "$pane" ] || return 0
  TMUX_TMPDIR=$cdir/tmux "$tmux_bin" -L "legion-$ptoken" pipe-pane -o -t "$pane" "cat >>'$cev/pane-$1.log'" 2>>"$cev/legion-cli.log" || true
}
generation() { claim_json | jq -r .generation; }
record() { claim_json >"$cev/claim-$1.json" || true; }
collect() {
  local file claude_dir=$state/claude/$token
  claims list --json >"$cev/claims.json" 2>>"$cev/legion-cli.log" || true
  file=$(jq -r '.sessionFile // empty' "$cev/claim-final.json" 2>/dev/null)
  [ -z "$file" ] || cp -- "$file" "$cev/transcript.jsonl" || true
  curl -fsS --max-time 10 -H "X-Dispatch-User: $person" "$dispatch_url/api/v1/agents/$session/messages" >"$cev/dispatch-thread.json" || true
  [ ! -d "$claude_dir/legion-bridge" ] || cp -a "$claude_dir/legion-bridge" "$cev/bridge-journal" || true
  [ ! -d "$claude_dir/envoy-plugin-data" ] || cp -a "$claude_dir/envoy-plugin-data" "$cev/plugin-data" || true
  cp "$cdir/legion.yaml" "$cev/legion.yaml.txt"
}
end_case() {
  local name=$1
  stop_daemon "$name"
  TMUX_TMPDIR=$cdir/tmux "$tmux_bin" -L "legion-$ptoken" kill-server >/dev/null 2>&1 || true
}
# the_pane: spawn the root and the implementer, and wait for the implementer's registered session.
the_pane() {
  spawn "$issue_root" architect
  spawn "$issue" implementer
  [ "$(jq -r .token "$cev/spawn-$issue-implementer.json")" = "$token" ] || fail "the implementer's token is not $token"
  until_true 300 "the implementer to register" claim_is '(.state == "ready" or .state == "idle") and (.session // "") != "" and (.sessionFile // "") != ""'
  session=$(claim_json | jq -r .session)
  until_true 120 "the session $session to read live at the listener" envoy_live "$session"
  until_true 120 "Dispatch to list the session $session" dispatch_knows "$session"
  record gen1
  pipe_pane gen1
  note "pane generation $(generation), session $session, plugin contract $(claim_json | jq -r .pluginContract)"
}

# ---- cases A, C and E: a pane an older daemon started, relaunched by the head daemon's boot -------
# A is 7.3.0 behind 7.3.0's daemon, E 8.3.3 behind 8.3.3's and C main's own claude-envoy behind
# main's daemon; each plugin declares its daemon's contract, below the head's. The head daemon's
# boot pass runs before its API serves (bootStalePlugins), and posts the claim, which the store
# holds idle since S1's turn began while no daemon ran (refreshStalePlugins); its machine relaunches
# an idle claim on another contract at once (refreshPlugin, relaunchStale), cutting S1's turn.
run_case_A() { relaunched_at_boot A "$work/plugins/legacy"; }
run_case_C() { relaunched_at_boot C "$work/plugins/old"; }
run_case_E() { relaunched_at_boot E "$work/plugins/legacy"; }
plugin_contract() { jq -r '.legion.daemonApiVersion // "none"' "$1/package.json"; }
# across_contracts NAME PLUGIN: PLUGIN declares the old daemon's contract and not the head's, which
# is what makes the head daemon's lane move the pane.
across_contracts() {
  local declared
  declared=$(plugin_contract "$2")
  [ "$declared" = "$old_contract" ] && [ "$declared" != "$head_contract" ] ||
    fail "case $1 relaunches across contracts: claude-envoy $(jq -r .version "$2/package.json") declares $declared, the old daemon speaks $old_contract and the head $head_contract"
}
relaunched_at_boot() {
  local name=$1 plugin=$2 s1 s2 gen1 claude_pid
  across_contracts "$name" "$plugin"
  case_setup "$name"
  put_plugin "$plugin"
  gate_for "$old_root" "$old_contract"
  start_daemon "${name}_daemon_old" "$work/old/legion"
  the_pane
  anchor A0
  gen1=$(generation)
  stop_daemon "${name}_daemon_old"
  claude_pid=$(pane_claude | jq -r '.pid // empty')
  note "the old daemon is down; the pane's Claude Code runs on: ${claude_pid:-NOT FOUND}"
  s1=$(token_of "$name" S1)
  delay "$s1" 45000
  send_now "$(spec S1 "$s1" "Upgrade row case $name, Send S1, sent while no daemon runs so its turn is in flight when the head daemon boots: reply with $s1." "$session")" S1
  soft_wait 90 "S1's turn to reach the stand-in" requested "$s1" || true
  put_plugin "$work/plugins/head"
  gate_for "$root" "$head_contract"
  s2=$(token_of "$name" S2)
  helper watch-a --log "$evidence/logs/${name}_daemon_head.log" --claim "$token" --dispatch "$dispatch_url" --user "$person" \
    --spec "$(spec S2 "$s2" "Upgrade row case $name, Send S2, sent the moment the head daemon logs the stale-plugin relaunch: reply with $s2." "$session")" \
    --sent "$cev/sends/S2.json" --out "$cev/watch/watch-a.jsonl" --deadline-ms 900000 &
  local watcher=$!
  start_daemon "${name}_daemon_head" "$work/bin/legion"
  wait "$watcher" || note "watch-a ended $?: see $cev/watch/watch-a.jsonl"
  until_true 600 "the relaunched pane to register on the head plugin" \
    claim_is "(.generation > $gen1) and (.pluginContract == $head_contract) and (.state == \"ready\" or .state == \"idle\" or .state == \"working\")"
  delay "$s1" 0
  record gen2
  pipe_pane gen2
  quiet 30 300
  anchor A1
  quiet 150 400
  record final
  collect
  end_case "${name}_daemon_head"
}

# ---- case F: a pane at the head's contract that keeps its plugin onto the head's bridge ----------
# Equal contracts leave the stale-plugin lane idle, so the relaunch is staged: F kills the pane's
# Claude Code with S1's turn in flight and the daemon resumes the claim itself.
# old_pane_under_head NAME PLUGIN: the old daemon starts the pane on PLUGIN, which the directory
# keeps across the head daemon's boot.
old_pane_under_head() {
  case_setup "$1"
  put_plugin "$2"
  gate_for "$old_root" "$old_contract"
  start_daemon "$1_daemon_old" "$work/old/legion"
  the_pane
  anchor A0
  gen1=$(generation)
  stop_daemon "$1_daemon_old"
  gate_for "$root" "$head_contract"
  start_daemon "$1_daemon_head" "$work/bin/legion"
  until_true 120 "the head daemon to hold the claim at rest" at_rest
  sleep 15
  record boot
  note "after the head daemon's boot: generation $(generation) (was $gen1), plugin contract $(claim_json | jq -r .pluginContract)"
  [ "$(generation)" = "$gen1" ] || note "NOTE: the head daemon's boot relaunched the claim itself"
}
after_relaunch() {
  until_true 600 "the relaunched pane to register" claim_is "(.generation > $gen1) and (.state == \"ready\" or .state == \"idle\" or .state == \"working\")"
  delay "$1" 0
  record gen2
  pipe_pane gen2
  quiet 30 300
  anchor A1
  quiet 150 400
  record final
  collect
  end_case "${case_name}_daemon_head"
}
pane_claude() { pane_claude_of "$evidence/processes.jsonl" "$issue"; }
argv_unread() { jq -R -s -c --arg i "$issue" '[split("\n")[] | fromjson? | select(.kind == "start" and .issue == $i and .argvUnread != null) | {pid, argvUnread}]' "$evidence/processes.jsonl"; }
# The monitor records a Claude Code process only once its argv names its session, so a pane started
# a moment ago may not be in its record yet.
recorded_pane_claude() {
  local claude deadline=$((SECONDS + 10))
  until claude=$(pane_claude) && [ "$claude" != null ]; do
    [ "$SECONDS" -lt "$deadline" ] || fail "the monitor recorded no live Claude Code of $issue whose argv names its session in 10 s; unread: $(argv_unread)"
    sleep 0.2
  done
  printf '%s\n' "$claude"
}

killed_in_flight() {
  local s1 s2 claude pid
  s1=$(token_of "$case_name" S1)
  delay "$s1" 60000
  send_now "$(spec S1 "$s1" "Upgrade row case $case_name, Send S1, taken and in flight when the pane's Claude Code is killed: reply with $s1." "$session")" S1
  soft_wait 90 "S1's turn to reach the stand-in" requested "$s1" || true
  claude=$(recorded_pane_claude) || exit 1
  pid=$(jq -r .pid <<<"$claude")
  [ "$(proc_start "$pid")" = "$(jq -r .start <<<"$claude")" ] || fail "the pane's Claude Code $pid is not the process the monitor recorded"
  kill -KILL "$pid"
  note "SIGKILLed the pane's Claude Code $pid at $(date +%s%3N)"
  s2=$(token_of "$case_name" S2)
  send_now "$(spec S2 "$s2" "Upgrade row case $case_name, Send S2, sent right after the kill while the bridge winds down: reply with $s2." "$session")" S2
  after_relaunch "$s1"
}

run_case_F() {
  local declared
  declared=$(plugin_contract "$work/plugins/legacy")
  [ "$declared" = "$old_contract" ] && [ "$declared" = "$head_contract" ] ||
    fail "case F keeps the plugin only at equal contracts: claude-envoy $legacy_version declares $declared, the old daemon speaks $old_contract and the head $head_contract"
  old_pane_under_head F "$work/plugins/legacy"
  killed_in_flight
  kept_start
}
# kept_start writes whether case F staged its start: the session's first Claude Code started with
# --resume (the daemon's resume after the kill) is a child of this checkout's claude-bridge and the
# parent of the kept package's MCP server. Where it is not, the case is UNSTAGED and the run fails.
kept_start() {
  jq -R -s --arg s "$session" --arg head "$work/bin/legion" --arg version "$legacy_version" --argjson contract "$head_contract" '
    [split("\n")[] | fromjson? | select(.kind == "start")] as $r
    | ([range(0; $r | length) | select($r[.].program == "claude" and $r[.].session == $s and $r[.].resume)] | first) as $at
    | if $at == null then {verdict: "UNSTAGED: no Claude Code of the session was started with --resume"} else
        $r[$at] as $claude
        | ([$r[:$at][] | select(.pid == $claude.ppid)] | last) as $bridge
        | ([$r[$at:][] | select(.program == "plugin" and .ppid == $claude.pid)] | first) as $plugin
        | {claude: $claude, bridge: $bridge, plugin: $plugin}
        | .verdict = if (($bridge.exe // "") | sub(" \\(deleted\\)$"; "")) != $head or ((($bridge.subcommand // "") | startswith("claude-bridge")) | not) then
              "UNSTAGED: the parent of the resumed Claude Code \($claude.pid) is \($bridge.exe // "unrecorded") \($bridge.subcommand // ""), not the head legion claude-bridge"
            elif $plugin.manifestAtStart.version != $version or $plugin.manifestAtStart.daemonApiVersion != $contract then
              "UNSTAGED: the MCP server of the resumed Claude Code \($claude.pid) declares \($plugin.manifestAtStart // "nothing recorded" | tojson), not claude-envoy \($version) at contract \($contract)"
            else "staged: the resumed Claude Code \($claude.pid) runs under the head claude-bridge \($bridge.pid) with claude-envoy \($version) (pid \($plugin.pid))" end
      end' "$evidence/processes.jsonl" >"$cev/staging.json" || fail "the process record could not be read for case F's staging"
  note "case-F staging: $(jq -r .verdict "$cev/staging.json")"
  jq -e '.verdict | startswith("staged")' "$cev/staging.json" >/dev/null || fail "$(jq -r .verdict "$cev/staging.json")"
}

# ---- cases W and D: a phase worker in a turn when the stale-plugin relaunch is due ----------------
# As A and C, but S0's turn is in flight under the old daemon and held there across the restart, so
# the store holds the claim working at the head daemon's boot: the boot pass posts it with no credit
# (refreshStalePlugins), and its machine holds the relaunch to the turn's end (refreshPlugin,
# holdStaleRelaunch), which runs it then (afterTurn). S1 arrives during that turn, then S0 is
# released, and S2 goes the moment that relaunch is logged. W runs 7.3.0 behind 7.3.0's daemon, D
# main's own claude-envoy behind main's.
run_case_W() { relaunched_at_turn_end W "$work/plugins/legacy"; }
run_case_D() { relaunched_at_turn_end D "$work/plugins/old"; }
relaunched_at_turn_end() {
  local name=$1 plugin=$2 s0 s1 s2 gen1
  across_contracts "$name" "$plugin"
  case_setup "$name"
  put_plugin "$plugin"
  gate_for "$old_root" "$old_contract"
  start_daemon "${name}_daemon_old" "$work/old/legion"
  the_pane
  anchor A0
  gen1=$(generation)
  s0=$(token_of "$name" S0)
  delay "$s0" 1800000
  send_now "$(spec S0 "$s0" "Upgrade row case $name, Send S0, whose turn is in flight across the daemon's restart: reply with $s0." "$session")" S0
  until_true 90 "S0's turn to reach the stand-in" requested "$s0"
  until_true 60 "the old daemon to hold the claim working" claim_is '.state == "working"'
  record working
  stop_daemon "${name}_daemon_old"
  put_plugin "$work/plugins/head"
  gate_for "$root" "$head_contract"
  s2=$(token_of "$name" S2)
  helper watch-a --log "$evidence/logs/${name}_daemon_head.log" --claim "$token" --dispatch "$dispatch_url" --user "$person" \
    --spec "$(spec S2 "$s2" "Upgrade row case $name, Send S2, sent the moment the head daemon logs the relaunch the turn's end runs: reply with $s2." "$session")" \
    --sent "$cev/sends/S2.json" --out "$cev/watch/watch-a.jsonl" --deadline-ms 900000 &
  local watcher=$!
  start_daemon "${name}_daemon_head" "$work/bin/legion"
  soft_wait 120 "the head daemon to log that the relaunch waits for the turn's end" \
    grep -q "its relaunch waits for the agent's turn to end" "$evidence/logs/${name}_daemon_head.log" || true
  record boot
  s1=$(token_of "$name" S1)
  send_now "$(spec S1 "$s1" "Upgrade row case $name, Send S1, arriving during the turn the relaunch waits for: reply with $s1." "$session")" S1
  sleep 10
  delay "$s0" 0
  note "released S0's held model request at $(date +%s%3N)"
  wait "$watcher" || note "watch-a ended $?: see $cev/watch/watch-a.jsonl"
  until_true 600 "the relaunched pane to register on the head plugin" \
    claim_is "(.generation > $gen1) and (.pluginContract == $head_contract) and (.state == \"ready\" or .state == \"idle\" or .state == \"working\")"
  record gen2
  pipe_pane gen2
  quiet 30 300
  anchor A1
  quiet 150 400
  record final
  collect
  end_case "${name}_daemon_head"
}

# ---- case O: the head's plugin behind the daemon of main, at another contract ----------------------
# The plugin-first rollout's older-bridge half where the two do not speak one contract: main's daemon
# starts the pane with this checkout's plugin, whose registration that daemon refuses. The pane runs
# main's bridge, and S3 reaches it while the daemon is held stopped from the session's first sight at
# the listener until the pane has taken S3; the daemon then refuses the registration, relaunches the
# pane on the same plugin, and refuses it again until the claim fails. The case records the refusal's
# reason, the claim's end, and what S3 shows: the model requests that carried it, its transcript rows
# and Dispatch's record.
run_case_O() {
  local s3 from daemon_pid staging
  case_setup O
  put_plugin "$work/plugins/head"
  gate_for "$old_root" "$old_contract"
  start_daemon O_daemon_old "$work/old/legion"
  daemon_pid=$O_daemon_old_pid
  spawn "$issue_root" architect
  from=$(stat -c %s "$evidence/logs/O_daemon_old.log")
  s3=$(token_of O S3)
  # S3's model request stays open, so its turn is in flight when the daemon refuses the pane.
  delay "$s3" 60000
  helper watch-b --log "$evidence/logs/O_daemon_old.log" --from "$from" --claim "$token" --issue "$issue" --mark "$work" \
    --claude "$claude_bin" --plugin-live "$plugin_live" \
    --envoy "$envoy_url" --envoy-auth-header "$work/envoy-auth-header" --dispatch "$dispatch_url" --user "$person" \
    --daemon-pid "$daemon_pid" --daemon-start "${started_at[$daemon_pid]}" --claude-config "$state/claude/$token" \
    --provider-log "$evidence/provider.jsonl" --hold-ms 30000 \
    --spec "$(spec S3 "$s3" "Upgrade row case O, Send S3, taken by the pane while main's daemon has not yet answered its registration: reply with $s3.")" \
    --sent "$cev/sends/S3.json" --out "$cev/watch/watch-b.jsonl" --deadline-ms 600000 &
  local watcher=$!
  spawn "$issue" implementer
  wait "$watcher" || note "watch-b ended $?: see $cev/watch/watch-b.jsonl"
  session=$(jq -R -s -r '[split("\n")[] | fromjson? | select(.kind == "session-found") | .session] | first // empty' "$cev/watch/watch-b.jsonl")
  # Each later refusal costs one launch failure, so the fourth fails the claim.
  soft_wait 900 "the claim to fail after its refused registrations" claim_is '.state == "failed"' || true
  delay "$s3" 0
  soft_wait 120 "Dispatch to hold an outcome for S3" settled "$(jq -r '.id // empty' "$cev/sends/S3.json")" || true
  record final
  collect
  # A pane whose registration was refused may leave no session file on its claim, so the session's
  # transcript is read from the pane's Claude Code directory.
  [ -s "$cev/transcript.jsonl" ] || cp -- "$state/claude/$token"/projects/*/"$session.jsonl" "$cev/transcript.jsonl" 2>/dev/null || true
  end_case O_daemon_old
  staging=$(helper stage-b --case O --send-token "$s3" --claim "$token" --session "$session" --daemon-log "$evidence/logs/O_daemon_old.log" \
    --transcript "$cev/transcript.jsonl" --provider-log "$evidence/provider.jsonl" --processes "$evidence/processes.jsonl" \
    --watch "$cev/watch/watch-b.jsonl" --out "$cev/staging.json") || true
  note "$staging"
}

# ---- case R: a first start refused at registration, then a start on a matching plugin -------------
# As A, but the plugin directory still holds 7.3.0 when the head daemon boots: the boot pass
# relaunches the pane onto it, the head bridge's first start runs and the head daemon refuses its
# registration at 340 (staleRegistration), and the head's plugin takes the directory at that
# refusal, so the launch the refusal raises is the first on a matching plugin. Its journal is the
# refused start's, and the first-start rule must still decide S1, which the old pane took.
run_case_R() {
  local plugin=$work/plugins/legacy s1 s2 gen1 swapper watcher
  across_contracts R "$plugin"
  case_setup R
  put_plugin "$plugin"
  gate_for "$old_root" "$old_contract"
  start_daemon R_daemon_old "$work/old/legion"
  the_pane
  anchor A0
  gen1=$(generation)
  stop_daemon R_daemon_old
  s1=$(token_of R S1)
  delay "$s1" 45000
  send_now "$(spec S1 "$s1" "Upgrade row case R, Send S1, sent while no daemon runs so its turn is in flight when the head daemon boots: reply with $s1." "$session")" S1
  soft_wait 90 "S1's turn to reach the stand-in" requested "$s1" || true
  rm -rf -- "$cdir/plugin.head"
  cp -a "$work/plugins/head" "$cdir/plugin.head"
  gate_for "$root" "$head_contract"
  helper swap-on-refusal --log "$evidence/logs/R_daemon_head.log" --claim "$token" --plugin-live "$plugin_live" \
    --plugin-next "$cdir/plugin.head" --plugin-kept "$cdir/plugin.refused" --out "$cev/watch/swap.jsonl" --deadline-ms 900000 &
  swapper=$!
  s2=$(token_of R S2)
  helper watch-a --log "$evidence/logs/R_daemon_head.log" --claim "$token" --dispatch "$dispatch_url" --user "$person" \
    --spec "$(spec S2 "$s2" "Upgrade row case R, Send S2, sent the moment the head daemon logs the stale-plugin relaunch: reply with $s2." "$session")" \
    --sent "$cev/sends/S2.json" --out "$cev/watch/watch-a.jsonl" --deadline-ms 900000 &
  watcher=$!
  start_daemon R_daemon_head "$work/bin/legion"
  wait "$watcher" || note "watch-a ended $?: see $cev/watch/watch-a.jsonl"
  wait "$swapper" || note "swap-on-refusal ended $?: see $cev/watch/swap.jsonl"
  until_true 900 "the pane to register on the head plugin after the refused start" \
    claim_is "(.generation > $gen1) and (.pluginContract == $head_contract) and (.state == \"ready\" or .state == \"idle\" or .state == \"working\")"
  delay "$s1" 0
  record gen2
  pipe_pane gen2
  quiet 30 300
  anchor A1
  quiet 150 400
  record final
  collect
  end_case R_daemon_head
}

# ---- cases M and N: the false-match, count, folded, late-frame and ordinary-restart parts --------
# M runs them on 7.3.0 behind 7.3.0's daemon, N on C's plugin and daemon: main's own claude-envoy
# behind main's, whose bridge also keeps no journal. Each is as A, with more Sends behind S1's held
# turn while no daemon runs: Z1 and Z2, whose words one row holds folded together; FM1, whose words
# a row that no Legion line names holds; X1 and X2 of one text against one such row; and Y1 to Y3
# of one text against two. The old bridges hand a queued line over only at a step of the turn
# running, and the stand-in holds S1's one step open, so the driver writes each such row itself,
# after its Sends' creation, inside the rule's window (append-row): the folded row as Claude Code
# writes inputs that waited behind a turn, one per line. LF is the Send of the stop grace, whose
# Dispatch record is then dated two hours back, so the plugin recovers an attempt older than an
# hour. After the relaunch, T0 holds a turn of the head's bridge, TR waits behind it, a row of TR's
# words is written, and the pane's Claude Code is killed: an ordinary restart, whose journal holds a
# transcript read, so TR runs once.
append_row() { helper append-row --claude-config "$state/claude/$token" --session "$session" --text "$1" >>"$cev/appended-rows.jsonl"; }
run_case_M() { restored_rows M "$work/plugins/legacy"; }
run_case_N() { restored_rows N "$work/plugins/old"; }
restored_rows() {
  local name=$1 plugin=$2 s1 lf gen1 gen z1 z2 fm x y t0 tr text id claude pid watcher
  local fm_text x_text y_text z1_text z2_text tr_text
  across_contracts "$name" "$plugin"
  case_setup "$name"
  put_plugin "$plugin"
  gate_for "$old_root" "$old_contract"
  start_daemon "${name}_daemon_old" "$work/old/legion"
  the_pane
  anchor A0
  gen1=$(generation)
  stop_daemon "${name}_daemon_old"
  s1=$(token_of "$name" S1)
  delay "$s1" 120000
  send_now "$(spec S1 "$s1" "Upgrade row case $name, Send S1, whose turn is in flight when the head daemon boots: reply with $s1." "$session")" S1
  soft_wait 90 "S1's turn to reach the stand-in" requested "$s1" || true
  z1=$(token_of "$name" Z1)
  z2=$(token_of "$name" Z2)
  z1_text="Upgrade row case $name, Send Z1, whose words a folded row holds: reply with $z1."
  z2_text="Upgrade row case $name, Send Z2, whose words a folded row holds: reply with $z2."
  send_now "$(spec Z1 "$z1" "$z1_text" "$session")" Z1
  send_now "$(spec Z2 "$z2" "$z2_text" "$session")" Z2
  fm=$(token_of "$name" FM1)
  fm_text="Upgrade row case $name, Send FM1, whose words a row no Legion line names holds: reply with $fm."
  send_now "$(spec FM1 "$fm" "$fm_text" "$session")" FM1
  x=$(token_of "$name" X)
  x_text="Upgrade row case $name, Sends X1 and X2 of one text, against one row: reply with $x."
  send_now "$(spec X1 "$x" "$x_text" "$session")" X1
  send_now "$(spec X2 "$x" "$x_text" "$session")" X2
  y=$(token_of "$name" Y)
  y_text="Upgrade row case $name, Sends Y1, Y2 and Y3 of one text, against two rows: reply with $y."
  for text in Y1 Y2 Y3; do send_now "$(spec "$text" "$y" "$y_text" "$session")" "$text"; done
  append_row "$fm_text"
  append_row "$x_text"
  append_row "$y_text"
  append_row "$y_text"
  append_row "$z1_text"$'\n'"$z2_text"
  put_plugin "$work/plugins/head"
  gate_for "$root" "$head_contract"
  lf=$(token_of "$name" LF)
  helper watch-a --log "$evidence/logs/${name}_daemon_head.log" --claim "$token" --dispatch "$dispatch_url" --user "$person" \
    --spec "$(spec LF "$lf" "Upgrade row case $name, Send LF, sent the moment the head daemon logs the stale-plugin relaunch and dated two hours back: reply with $lf." "$session")" \
    --sent "$cev/sends/LF.json" --out "$cev/watch/watch-a.jsonl" --deadline-ms 900000 &
  watcher=$!
  start_daemon "${name}_daemon_head" "$work/bin/legion"
  wait "$watcher" || note "watch-a ended $?: see $cev/watch/watch-a.jsonl"
  # The plugin reads the attempt's age from Dispatch's record of the message (handledAttemptOutcome
  # in packages/pi-shared/src/accept-user-turn.ts), so the record is dated back before the relaunched
  # pane's plugin reads it; the evidence says whether the date moved and when.
  id=$(jq -r '.id // empty' "$cev/sends/LF.json")
  if [ -n "$id" ] && psql "$dispatch_dsn" -X -q -v ON_ERROR_STOP=1 -c "update messages set created_at = created_at - interval '2 hours' where id = '$id'" >>"$evidence/logs/psql.log" 2>&1; then
    curl -fsS --max-time 5 -H "X-Dispatch-User: $person" "$dispatch_url/api/v1/messages/$id" |
      jq -c --argjson at "$(date +%s%3N)" '{datedAt: $at, createdAt: .message.created_at, staged: ((.message.created_at | sub("\\.[0-9]+"; "") | sub("\\+00:00$"; "Z") | fromdateiso8601) < (($at / 1000) - 3600))}' >"$cev/late-frame.json" ||
      printf '{"staged": false, "why": "the record could not be read back"}\n' >"$cev/late-frame.json"
  else
    printf '{"staged": false, "why": "LF was not stored or its record could not be dated back"}\n' >"$cev/late-frame.json"
  fi
  until_true 600 "the relaunched pane to register on the head plugin" \
    claim_is "(.generation > $gen1) and (.pluginContract == $head_contract) and (.state == \"ready\" or .state == \"idle\" or .state == \"working\")"
  delay "$s1" 0
  record gen2
  pipe_pane gen2
  quiet 30 300
  anchor A1
  t0=$(token_of "$name" T0)
  delay "$t0" 600000
  send_now "$(spec T0 "$t0" "Upgrade row case $name, Send T0, whose turn holds TR queued until the ordinary restart: reply with $t0." "$session")" T0
  soft_wait 90 "T0's turn to reach the stand-in" requested "$t0" || true
  tr=$(token_of "$name" TR)
  tr_text="Upgrade row case $name, Send TR, whose words a row written before an ordinary restart holds: reply with $tr."
  send_now "$(spec TR "$tr" "$tr_text" "$session")" TR
  sleep 3
  append_row "$tr_text"
  gen=$(generation)
  claude=$(recorded_pane_claude) || exit 1
  pid=$(jq -r .pid <<<"$claude")
  [ "$(proc_start "$pid")" = "$(jq -r .start <<<"$claude")" ] || fail "the pane's Claude Code $pid is not the process the monitor recorded"
  kill -KILL "$pid"
  note "SIGKILLed the pane's Claude Code $pid for the ordinary restart at $(date +%s%3N)"
  until_true 600 "the daemon to resume the claim after the ordinary restart" \
    claim_is "(.generation > $gen) and (.state == \"ready\" or .state == \"idle\" or .state == \"working\")"
  delay "$t0" 0
  record gen3
  pipe_pane gen3
  soft_wait 300 "the stand-in to answer TR" answered "$tr" || true
  quiet 150 400
  record final
  collect
  end_case "${name}_daemon_head"
}

# ---- case P: the moved Sends across a pod replacement ---------------------------------------------
# As A, with PT and PC sent behind S1's held turn while no daemon runs: the old bridges hand a queued
# line over only at a step of the turn running, so 7.3.0 accepts each and has not handed it to
# Claude Code when the head daemon's boot relaunches the pane, and as it closes it posts its
# moved-Send reply and returns the frame. A row of PC's words is written after its creation
# (append-row); no row holds PT's. The relaunch stands for a pod replacement (pod_wrapper), so the
# head's claude-envoy finds no turn file that records either Send as handled.
# pod_wrapper rewrites the case's LEGION_BUN_PATH wrapper for that. A pod's claude-envoy keeps its
# turn file (turns/<session>.json) and its other records under CLAUDE_PLUGIN_DATA,
# <configDir>/envoy-plugin-data on the pod's own disk, which dies with the pod, and a new pod starts
# once the old one is gone. So each server writes its generation, pid and start time to pod/pids,
# and a server of a generation after the one pod/replaced names waits up to 10 s for the servers of
# the earlier generations to exit, then runs on pod/data, a directory of its own that starts empty.
# Every start writes what it ran on to plugin-starts.jsonl: its generation and pid, its plugin
# data, whether that is the new pod's, whether the old pane's servers were gone, and the files under
# its turns/.
pod_wrapper() {
  mkdir -p "$cdir/pod/data"
  {
    printf '#!/usr/bin/env bash\nbun=%q evidence=%q pod=%q jq=%q\n' "$bun_bin" "$cev" "$cdir/pod" "$(command -v jq)"
    cat <<'EOF'
# A process's start time, field 22 of its stat read past the last ") ", or nothing once it has exited.
started() {
  local stat=
  { IFS= read -r -d '' stat <"/proc/$1/stat"; } 2>/dev/null
  set -- ${stat##*) }
  [ "${1:-Z}" = Z ] || printf '%s' "${20}"
}
generation=${LEGION_GENERATION:-0}
printf '%s %s %s\n' "$generation" "$$" "$(started $$)" >>"$pod/pids"
new_pod=false old_gone=null
replaced=$(cat "$pod/replaced" 2>/dev/null)
if [ -n "$replaced" ] && [ "$generation" -gt "$replaced" ]; then
  new_pod=true old_gone=true
  deadline=$((SECONDS + 10))
  while read -r owner pid start; do
    [ "$owner" -le "$replaced" ] || continue
    while [ "$(started "$pid")" = "$start" ]; do
      [ "$SECONDS" -lt "$deadline" ] || { old_gone=false; break; }
      sleep 0.1
    done
  done <"$pod/pids"
  export CLAUDE_PLUGIN_DATA=$pod/data
fi
"$jq" -cn --arg generation "$generation" --argjson pid "$$" --arg pluginData "${CLAUDE_PLUGIN_DATA-}" \
  --argjson newPod "$new_pod" --argjson oldPodGone "$old_gone" --arg turns "$(ls -A "${CLAUDE_PLUGIN_DATA-}/turns" 2>/dev/null)" \
  '{at: (now * 1000 | floor), generation: $generation, pid: $pid, pluginData: $pluginData, newPod: $newPod, oldPodGone: $oldPodGone, turns: ($turns | split("\n") | map(select(. != "")))}' \
  >>"$evidence/plugin-starts.jsonl"
exec "$bun" "$@" 2> >(tee -p -a "$evidence/plugin-stderr-gen$generation-$$.log" >&2)
EOF
  } >"$cdir/$plugin_wrapper"
  chmod 0755 "$cdir/$plugin_wrapper"
}
run_case_P() {
  local plugin=$work/plugins/legacy s1 pt pc pc_text gen1 label
  across_contracts P "$plugin"
  case_setup P
  pod_wrapper
  put_plugin "$plugin"
  gate_for "$old_root" "$old_contract"
  start_daemon P_daemon_old "$work/old/legion"
  the_pane
  anchor A0
  gen1=$(generation)
  stop_daemon P_daemon_old
  s1=$(token_of P S1)
  delay "$s1" 120000
  send_now "$(spec S1 "$s1" "Upgrade row case P, Send S1, whose turn is in flight when the head daemon boots: reply with $s1." "$session")" S1
  soft_wait 90 "S1's turn to reach the stand-in" requested "$s1" || true
  pt=$(token_of P PT)
  send_now "$(spec PT "$pt" "Upgrade row case P, Send PT, moved at the relaunch, whose words no row holds: reply with $pt." "$session")" PT
  pc=$(token_of P PC)
  pc_text="Upgrade row case P, Send PC, moved at the relaunch, whose words a row no Legion line names holds: reply with $pc."
  send_now "$(spec PC "$pc" "$pc_text" "$session")" PC
  for label in PT PC; do
    soft_wait 30 "the old pane's claude-envoy to accept $label" accepted "$(jq -r .id "$cev/sends/$label.json")" || true
  done
  append_row "$pc_text"
  put_plugin "$work/plugins/head"
  gate_for "$root" "$head_contract"
  printf '%s\n' "$gen1" >"$cdir/pod/replaced"
  start_daemon P_daemon_head "$work/bin/legion"
  until_true 600 "the relaunched pane to register on the head plugin" \
    claim_is "(.generation > $gen1) and (.pluginContract == $head_contract) and (.state == \"ready\" or .state == \"idle\" or .state == \"working\")"
  delay "$s1" 0
  record gen2
  pipe_pane gen2
  quiet 30 300
  anchor A1
  quiet 150 400
  record final
  collect
  cp -a "$cdir/pod/data" "$cev/pod-plugin-data" || true
  end_case P_daemon_head
}

# ---- the R2 cases: a Send written before a restart ------------------------------------------------
# T, B0, B1, B2 and B3 run no daemon. Each case's claude-envoy reaches Dispatch through a proxy of
# the case's own (upgrade-row-r2.ts dispatch-proxy, DISPATCH_URL); in T and B3 its receipt fault
# holds every write-receipt post at the request until the restart, which drops them unanswered, so
# none reaches Dispatch. A restart kills Claude Code (T) or the bridge (B0 to B3) and every process
# below it (the claude-envoy server among them) and starts it again with --resume on the same
# configuration directory, so on the same plugin data and turn file; in B3 it starts this
# checkout's claude-bridge in place of the old one. restart.json records each restart with what the
# fault held.
written() {
  curl -fsS --max-time 5 -H "X-Dispatch-User: $person" "$dispatch_url/api/v1/messages/$1" |
    jq -e '.message.deliveries[-1].write_receipt == "written"' >/dev/null
}

# r2_setup NAME lays out a case of no daemon: its directories, a fresh session id, Claude Code's
# configuration directory (the stand-in's key helper and model, onboarding and the folder's trust
# settled, envoy.json naming the rig's listener and NATS and the proxy as Dispatch), the MCP config
# that runs this checkout's claude-envoy server with its plugin data under that directory, and the
# case's Dispatch proxy. The claim token is empty, so at_rest holds at once.
r2_setup() {
  case_name=$1 token='' cdir=$work/case-$1 cev=$evidence/case-$1
  session=$(cat /proc/sys/kernel/random/uuid)
  mkdir -p "$cdir"/{home,tmp,cwd} "$cev/sends" "$cev/watch"
  mkdir -m 0700 "$cdir/config" "$cdir/rt" "$cdir/tmux"
  printf '#!/bin/sh\necho upgrade-row-stand-in-key\n' >"$cdir/claude-key-command"
  chmod 0700 "$cdir/claude-key-command"
  jq -n --arg helper "$cdir/claude-key-command" --arg model claude-sonnet-4-5 '{apiKeyHelper: $helper, model: $model}' \
    >"$cdir/config/settings.json"
  jq -n --arg cwd "$cdir/cwd" '{hasCompletedOnboarding: true, numStartups: 3, projects: {($cwd): {hasTrustDialogAccepted: true}}}' |
    tee "$cdir/home/.claude.json" >"$cdir/config/.claude.json"
  start_process case_proxy bun "$root/scripts/e2e/upgrade-row-r2.ts" dispatch-proxy --upstream "$dispatch_url" \
    --log "$cev/dispatch-proxy.jsonl" --port-file "$cdir/proxy.url" --control-file "$cdir/proxy-control.url"
  until_true 30 "the case's Dispatch proxy" test -s "$cdir/proxy-control.url"
  case_dispatch=$(cat "$cdir/proxy.url") proxy_control=$(cat "$cdir/proxy-control.url") receipt_rule='' bridge_claude=$claude_bin
  jq -n --arg envoy "$envoy_url" --arg nats "$nats_url" --arg dispatch "$case_dispatch" \
    '{envoy: {url: $envoy, natsUrls: [$nats]}, dispatch: {enabled: true, serverUrl: $dispatch}}' >"$cdir/config/envoy.json"
  # shellcheck disable=SC2016 # the wrapper expands these, not this shell
  printf '#!/usr/bin/env bash\nexec %q "$@" 2> >(tee -p -a %q/plugin-stderr-$$.log >&2)\n' "$bun_bin" "$cev" >"$cdir/plugin-bun"
  chmod 0755 "$cdir/plugin-bun"
  jq -n --arg command "$cdir/plugin-bun" --arg channel "$work/plugins/head/dist/envoy-channel.js" \
    --arg data "$cdir/config/envoy-plugin-data" --arg runtime "$cdir/rt" \
    '{mcpServers: {legion: {command: $command, args: [$channel], env: {CLAUDE_PLUGIN_DATA: $data, XDG_RUNTIME_DIR: $runtime}}}}' \
    >"$cdir/mcp.json"
  case_env=(PATH="$(dirname "$tmux_bin"):$PATH" HOME="$cdir/home" TMPDIR="$cdir/tmp" XDG_RUNTIME_DIR="$cdir/rt"
    CLAUDE_CONFIG_DIR="$cdir/config" CLAUDE_PROJECT_DIR="$cdir/cwd" ANTHROPIC_BASE_URL="$provider_url"
    ENVOY_URL="$envoy_url" ENVOY_TOKEN_FILE="$work/envoy-token" ENVOY_NATS_URL="$nats_url" ENVOY_HEARTBEAT_MS=1000
    DISPATCH_URL="$case_dispatch" DISPATCH_TOKEN_FILE="$work/dispatch-token" LEGION_E2E_RUN="$work"
    CLAUDE_CODE_DISABLE_CRON=1 DISABLE_AUTOUPDATER=1 DISABLE_TELEMETRY=1 DISABLE_ERROR_REPORTING=1
    DISABLE_NON_ESSENTIAL_MODEL_CALLS=1)
  jq -n --arg case "$1" --arg session "$session" --arg head "$head_commit" --arg old "$old_commit" --arg pin "$pin" \
    '{case: $case, session: $session, head: $head, old: $old, pin: $pin}' >"$cev/case.json"
  note "case $1: session $session, Dispatch proxy $case_dispatch"
}

# hold_receipts arms the receipt fault; held_receipt_of ID says whether it holds a post of message
# ID; drop_receipts closes each post it holds unanswered, ends it, and prints what it held.
hold_receipts() {
  receipt_rule=$(jq -cn '{path: "^/api/v2/messages/[^/]+/deliveries/[0-9]+/write-receipts$"}' |
    curl -fsS -X POST -H 'content-type: application/json' --data @- "$proxy_control/hold" | jq -er .rule) ||
    fail "the case's Dispatch proxy did not arm the receipt fault"
}
held_receipt_of() {
  curl -fsS "$proxy_control/held?rule=$receipt_rule" | jq -e --arg id "$1" 'any(.[]; .path | contains("/messages/\($id)/"))' >/dev/null
}
# drop_receipts runs in a command substitution, so its caller clears receipt_rule.
drop_receipts() {
  if [ -z "$receipt_rule" ]; then
    printf '[]'
    return
  fi
  jq -cn --arg rule "$receipt_rule" '{rule: $rule}' |
    curl -fsS -X POST -H 'content-type: application/json' --data @- "$proxy_control/drop" | jq -ce .dropped
}

# r2_restart N KILL START: the case's Nth restart. KILL ends what runs the session, the fault drops
# what it holds, START starts it again with --resume, and restart.json records the kill's time,
# what the fault held then, and the resume once the session is live again.
r2_restart() {
  local held killed_at
  [ -s "$cev/restart.json" ] || printf '{"restarts": []}\n' >"$cev/restart.json"
  cp -a "$cdir/config/envoy-plugin-data" "$cev/plugin-data-before-restart-$1" 2>/dev/null || true
  "$2"
  killed_at=$(date +%s%3N)
  held=$(drop_receipts) || fail "the case's Dispatch proxy did not drop what the receipt fault held"
  receipt_rule=''
  note "restart $1: killed at $killed_at; the receipt fault held $held"
  "$3" --resume "$session"
  jq --argjson held "$held" --argjson killed "$killed_at" --argjson resumed "$(date +%s%3N)" \
    '.restarts += [{held: $held, killedAt: $killed, resumedAt: $resumed, live: true}]' "$cev/restart.json" >"$cev/restart.json.next"
  mv -f "$cev/restart.json.next" "$cev/restart.json"
}

# r2_live waits for the session to read live at the listener advertising the steer mode, and for
# Dispatch to list it. A session advertises a mode once it can take it (claude-envoy's
# sessionCapabilities), which can come after it reads live, and Dispatch fails a Send to a session
# that does not advertise its mode.
steers() {
  curl -fsS --max-time 3 -H "@$work/envoy-auth-header" "$envoy_url/v1/registry/$1?include=unresponsive" |
    jq -e '.state == "live" and ((.capabilities // []) | index("steer") != null)' >/dev/null
}
r2_live() {
  until_true 120 "the session $session to read live at the listener and advertise steer" steers "$session"
  until_true 120 "Dispatch to list the session $session" dispatch_knows "$session"
}

r2_collect() {
  local file
  file=$(find "$cdir/config/projects" -name "$session.jsonl" -print -quit 2>/dev/null) || true
  [ -z "$file" ] || cp -- "$file" "$cev/transcript.jsonl" || true
  curl -fsS --max-time 10 -H "X-Dispatch-User: $person" "$dispatch_url/api/v1/agents/$session/messages" >"$cev/dispatch-thread.json" || true
  [ ! -d "$cdir/config/envoy-plugin-data" ] || cp -a "$cdir/config/envoy-plugin-data" "$cev/plugin-data" || true
  cp "$cdir/mcp.json" "$cev/mcp.json.txt"
}

# ---- case T: a terminal session's Send written into a turn, and a restart before its receipt ----
# Claude Code runs interactive in a tmux pane of the case's own, with this checkout's claude-envoy
# as a terminal session loads it: the mod from the plugin's directory (--plugin-dir) and the MCP
# server from mcp.json, with no LEGION_CLAUDE_INBOX, LEGION_ROLE or LEGION_ISSUE, so the mod writes
# each Send. S0's turn is held at the stand-in, S1 arrives during it, so the mod writes S1 as a row
# of that turn under Claude Code's own id (hooks/mod-writer.ts writeMessage), and the plugin saves
# the write before it posts S1's receipt, which the fault holds; the restart comes then.
term() { TMUX_TMPDIR=$cdir/tmux "$tmux_bin" -L "ur-$case_name" "$@"; }
# terminal_ready answers the dialogs Claude Code 2.1.310 and 2.1.311 can show before the prompt, as
# lib/live-stop-claude.ts does, and succeeds once the prompt shows.
terminal_ready() {
  local pane
  pane=$(term capture-pane -p -t term) || return 1
  case $pane in
    *"Yes, I trust this folder"*) term send-keys -t term Down Enter ;;
    *"Do you want to use this API key?"*) term send-keys -t term Up Enter ;;
    *"Choose the text style"* | *"New MCP server found"*) term send-keys -t term Enter ;;
    *"Security notes:"*"Press Enter to continue"*) term send-keys -t term Enter ;;
  esac
  [[ $pane == *"shift+tab to cycle"* || $pane == *"? for shortcuts"* ]]
}
first_child() {
  local child=
  read -r child < <(proc_children "$1") || true
  [ -n "$child" ] && printf '%s\n' "$child"
}
# terminal_start ARGS… starts Claude Code in the case's pane, ARGS naming the session (--session-id
# or --resume): the first start makes the pane, and a later one respawns it once Claude Code died.
# tmux runs a command given as several words with no shell, so the pane's process is Claude Code,
# and its pid is the pane's. The start runs in the case's working directory, which the pane takes.
# Where terminal_held is set, the pane's process is a shell that runs Claude Code as its child and
# waits: tmux resumes a pane's process that a SIGSTOP stopped (it sends SIGCONT to each child it
# sees stop, but for SIGTTIN and SIGTTOU), and a shell with no job control never reports its
# child's stop, so Claude Code stays stopped there.
terminal_start() {
  local how=(respawn-pane -k -t term) launch=("$claude_bin" --strict-mcp-config --mcp-config "$cdir/mcp.json" --plugin-dir "$work/plugins/head" "$@") pane
  term has-session -t term 2>/dev/null || how=(new-session -d -s term -x 200 -y 50)
  # shellcheck disable=SC2016 # the holder shell expands these, not this shell
  [ -z "${terminal_held:-}" ] || launch=(sh -c '"$@"; exit "$?"' claude-holder "${launch[@]}")
  (cd "$cdir/cwd" && env -i PATH="$PATH" HOME="$cdir/home" TERM=xterm-256color LEGION_E2E_RUN="$work" TMUX_TMPDIR="$cdir/tmux" \
    "$tmux_bin" -L "ur-$case_name" "${how[@]}" "${pane_env[@]}" "${launch[@]}") || fail "the case's pane did not start Claude Code ($*)"
  pane=$(term display-message -p -t term '#{pane_pid}') || fail "the case's pane names no process"
  claude_pid=$pane
  if [ -n "${terminal_held:-}" ]; then
    until_true 10 "the pane's holder shell $pane to start Claude Code" first_child "$pane"
    claude_pid=$(first_child "$pane")
  fi
  record_start "$claude_pid" || fail "the case's pane names no live Claude Code"
  term set-option -t term remain-on-exit on >/dev/null
  term pipe-pane -t term "cat >>'$cev/terminal.log'" || true
  until_true 120 "Claude Code's prompt in the case's terminal" terminal_ready
  r2_live
  note "Claude Code $claude_pid runs the terminal session $session ($*)"
}
terminal_kill() {
  freeze_if "$claude_pid" "${started_at[$claude_pid]}" STOP || fail "the terminal's Claude Code $claude_pid is not the process its pane started"
  proc_descendants "$claude_pid" "${started_at[$claude_pid]}" >>"$cev/killed.txt" || true
  kill_frozen "$claude_pid" || true
}
# terminal_case NAME [held] lays out case NAME (r2_setup) and starts its terminal session on T's rig,
# under a holder shell where `held` is given (terminal_start).
terminal_case() {
  local setting
  r2_setup "$1"
  terminal_held=${2:-}
  tmux_servers+=("$cdir/tmux|ur-$1")
  pane_env=()
  for setting in "${case_env[@]}" TERM=xterm-256color ENVOY_SESSION_TITLE="Upgrade row case $1"; do pane_env+=(-e "$setting"); done
  terminal_start --session-id "$session"
}
run_case_T() {
  local s0 s1 id
  terminal_case T
  anchor A0
  s0=$(token_of T S0)
  delay "$s0" 600000
  send_now "$(spec S0 "$s0" "Upgrade row case T, Send S0, whose turn S1 is written into: reply with $s0." "$session")" S0
  until_true 90 "S0's turn to reach the stand-in" requested "$s0"
  soft_wait 30 "Dispatch to hold S0's receipt" written "$(jq -r .id "$cev/sends/S0.json")" || true
  hold_receipts
  s1=$(token_of T S1)
  send_now "$(spec S1 "$s1" "Upgrade row case T, Send S1, written into S0's turn and restarted before its receipt posts: reply with $s1." "$session")" S1
  id=$(jq -r .id "$cev/sends/S1.json")
  until_true 90 "the case's Dispatch proxy to hold S1's write receipt" held_receipt_of "$id"
  r2_restart 1 terminal_kill terminal_start
  delay "$s0" 0
  soft_wait 180 "Dispatch to hold S1's receipt after the restart" written "$id" || true
  anchor A1
  quiet 60 300
  r2_collect
  terminal_kill
  stop_pid "$case_proxy_pid"
  term kill-server >/dev/null 2>&1 || true
}

# ---- cases B0 to B3: a pane whose bridge takes no receipts, across a restart -----------------------
# Main's claude-bridge, built at UPGRADE_ROW_OLD_ROOT, runs `claude -p` in stream-json with this
# checkout's claude-envoy as packages/daemon/internal/runtime/tmux/claude.go configures it, with no
# daemon: its stdin, which the shim holds in a pane, is a fifo the driver holds open. That bridge
# sets no receipts or attempt-rows variable, so the plugin writes each line under its message's tag
# (packages/claude-envoy/src/legion-inbox.ts, InboxRows `message`) and syncs rows itself, and the
# bridge writes each line under an id of its own, so no row names the message. B0's A0 is written by
# that bridge and answered before a restart, B1's and B2's S2 written with its turn still held at
# the stand-in, B2's S3 queued behind S2's turn and never written, and B3's S1 written and answered
# before a restart onto this checkout's claude-bridge; B1 restarts twice, B0, B2 and B3 once.
bridge_start() { bridge_run "$work/old/legion" "main's" "$@"; }
head_bridge_start() { bridge_run "$work/bin/legion" "this checkout's" "$@"; }
bridge_run() {
  local legion=$1 whose=$2
  shift 2
  start_process case_bridge sh -c 'in=$1 out=$2 dir=$3; shift 3; cd "$dir" && exec "$@" <"$in" >>"$out" 2>&1' _ \
    "$cdir/shim" "$cev/bridge.log" "$cdir/cwd" \
    env -i "${case_env[@]}" LEGION_ROLE=implementer LEGION_ISSUE=UPG-R2 CLAUDE_CODE_DISABLE_BACKGROUND_TASKS=1 \
    "$legion" claude-bridge -- "$bridge_claude" -p --input-format stream-json --output-format stream-json --verbose \
    --replay-user-messages --thinking-display summarized --strict-mcp-config --mcp-config "$cdir/mcp.json" \
    --plugin-dir "$work/plugins/head" "$@"
  r2_live
  note "$whose claude-bridge $case_bridge_pid runs the session $session ($*)"
}
bridge_kill() {
  freeze_if "$case_bridge_pid" "${started_at[$case_bridge_pid]}" STOP || fail "the case's claude-bridge $case_bridge_pid is not the process the case started"
  proc_descendants "$case_bridge_pid" "${started_at[$case_bridge_pid]}" >>"$cev/killed.txt" || true
  kill_frozen "$case_bridge_pid" || true
}
# B0: A0 goes while the session is idle, so the old bridge writes it at once, under an id of its
# own, answers its line taken, and the model answers it; the plugin takes A0's row by its words and
# that row's sync posts the receipt. The restart waits up to a minute for that receipt, so the take
# comes before the kill wherever the plugin takes the row at all; A0 must not be handed over again.
run_case_B0() {
  local a0 shim id
  r2_setup B0
  mkfifo "$cdir/shim"
  exec {shim}<>"$cdir/shim"
  bridge_start --session-id "$session"
  a0=$(token_of B0 A0)
  send_now "$(spec A0 "$a0" "Upgrade row case B0, Send A0, written by the old bridge before a restart: reply with $a0." "$session")" A0
  id=$(jq -r .id "$cev/sends/A0.json")
  until_true 180 "the stand-in to answer A0" answered "$a0"
  until_true 60 "Dispatch to hold A0 accepted" accepted "$id"
  soft_wait 60 "Dispatch to hold A0's receipt" written "$id" || true
  r2_restart 1 bridge_kill bridge_start
  anchor A1
  quiet 60 300
  r2_collect
  bridge_kill
  exec {shim}>&-
  stop_pid "$case_proxy_pid"
}
# B1 and B2: S2's turn is still held at the stand-in when the restart comes, so the old bridge has
# written S2 and the model has not answered it; S2 must not be handed over again after the restart,
# nor after B1's second. In B2, S3 goes behind S2's held turn, so the old bridge holds S3's line for
# its next step, which never comes before the restart: S3 is handed over, and its line dies with
# that bridge, which writes each line under a fresh id. R2's "still reaches it, once" governs a Send
# known not taken; S3 is known neither way, so its outcome is R3's cannot-tell, and the person can
# send it again.
run_case_B1() { mid_turn_case B1 2 ''; }
run_case_B2() { mid_turn_case B2 1 queued; }
mid_turn_case() {
  local name=$1 restarts=$2 queued=$3 s2 s3 id shim n
  r2_setup "$name"
  mkfifo "$cdir/shim"
  exec {shim}<>"$cdir/shim"
  bridge_start --session-id "$session"
  s2=$(token_of "$name" S2)
  delay "$s2" 600000
  send_now "$(spec S2 "$s2" "Upgrade row case $name, Send S2, whose turn runs at the restart: reply with $s2." "$session")" S2
  until_true 90 "S2's turn to reach the stand-in" requested "$s2"
  until_true 60 "Dispatch to hold S2 accepted" accepted "$(jq -r .id "$cev/sends/S2.json")"
  if [ -n "$queued" ]; then
    s3=$(token_of "$name" S3)
    send_now "$(spec S3 "$s3" "Upgrade row case $name, Send S3, queued at the old bridge behind S2's turn at the restart: reply with $s3." "$session")" S3
    id=$(jq -r .id "$cev/sends/S3.json")
    until_true 60 "the plugin to accept S3" accepted "$id"
    until_true 60 "the old bridge to hold S3's line for its next step" grep -q "Envoy delivery $id waits for the next step" "$cev/bridge.log"
    jq -cn --arg id "$id" --arg line "$(grep -m1 "Envoy delivery $id waits for the next step" "$cev/bridge.log")" --argjson at "$(date +%s%3N)" \
      '{label: "S3", id: $id, line: $line, at: $at}' >"$cev/queued.json"
  fi
  r2_restart 1 bridge_kill bridge_start
  delay "$s2" 0
  [ -z "$queued" ] || soft_wait 180 "Dispatch to hold an outcome for S3 after the restart" settled "$id" || true
  for ((n = 2; n <= restarts; n++)); do
    quiet 30 300
    r2_restart "$n" bridge_kill bridge_start
  done
  anchor A1
  quiet 60 300
  r2_collect
  bridge_kill
  exec {shim}>&-
  stop_pid "$case_proxy_pid"
}
# B3: the upgrade from a released bridge to this checkout's, which takes receipts.
# S1 goes while the session is idle, so the old bridge writes it at once and the model answers it;
# the plugin takes S1's row by its words, and its sync saves the write before the receipt posts,
# which the case's Dispatch proxy holds. That hold is the stage: the restart comes only once the
# proxy holds S1's post, so the write is saved and its receipt has not reached Dispatch. The restart
# starts this checkout's claude-bridge on the same plugin data, where S1's receipt must post once,
# with no reply and no second hand-over.
run_case_B3() {
  local s1 shim id
  r2_setup B3
  mkfifo "$cdir/shim"
  exec {shim}<>"$cdir/shim"
  bridge_start --session-id "$session"
  hold_receipts
  s1=$(token_of B3 S1)
  send_now "$(spec S1 "$s1" "Upgrade row case B3, Send S1, written by the old bridge and restarted onto a bridge that takes receipts before its receipt posts: reply with $s1." "$session")" S1
  id=$(jq -r .id "$cev/sends/S1.json")
  until_true 180 "the stand-in to answer S1" answered "$s1"
  until_true 90 "the case's Dispatch proxy to hold S1's write receipt" held_receipt_of "$id"
  r2_restart 1 bridge_kill head_bridge_start
  soft_wait 180 "Dispatch to hold S1's receipt after the restart" written "$id" || true
  anchor A1
  quiet 60 300
  r2_collect
  bridge_kill
  exec {shim}>&-
  stop_pid "$case_proxy_pid"
}

# ---- the R2 cases of a Send no restart decides ------------------------------------------------------
# TW, TC and TG run on T's rig, and VN, VB and VG on B0's, each with no restart. Each case's judged
# Send is read by its gate in upgrade-row-r2.ts (SEND_GATES): Dispatch's record of it, read through
# the case (watch-attempt) and at named points (snapshot), and the card's own rule over those reads;
# Dispatch's log of the session's posts of it, and the case's proxy's exchanges; and what the driver
# recorded (facts.json), the servers' stderr and, in VN, VB and VG, the bridge's log. TC, TG and VG
# end their session for real, so Dispatch's own gone deadline decides what the Send reads, under the
# short session windows the run gives its listener and Dispatch for them.
now_ms() { date +%s%3N; }
# fact NAME JSON sets NAME in the case's facts.json.
fact() {
  [ -s "$cev/facts.json" ] || printf '{}\n' >"$cev/facts.json"
  jq --arg name "$1" --argjson value "$2" '.[$name] = $value' "$cev/facts.json" >"$cev/facts.json.next"
  mv -f "$cev/facts.json.next" "$cev/facts.json"
}
# watch_attempt LABEL ID records each change of Dispatch's record of the Send ID, and of whether
# Dispatch lists the session, in watch/attempt-LABEL.jsonl until the case's end_watchers.
watch_attempt() {
  start_process attempt_watch bun "$root/scripts/e2e/upgrade-row-r2.ts" watch-attempt --dispatch "$dispatch_url" \
    --user "$person" --id "$2" --session "$session" --out "$cev/watch/attempt-$1.jsonl"
  case_watchers+=("$attempt_watch_pid")
}
# sample_procs NAME PID START… records each change of each named process's state, held to its start,
# in procs.jsonl until the case's end_watchers.
sample_procs() {
  local specs=()
  while [ $# -ge 3 ]; do
    specs+=(--pid "$2:$3:$1")
    shift 3
  done
  start_process proc_sample bun "$root/scripts/e2e/upgrade-row-r2.ts" sample-procs --out "$cev/procs.jsonl" "${specs[@]}"
  case_watchers+=("$proc_sample_pid")
}
end_watchers() {
  local pid
  for pid in "${case_watchers[@]}"; do stop_pid "$pid"; done
  case_watchers=()
}
# snapshot LABEL ID POINT reads Dispatch's record of the Send ID, and whether it lists the session,
# into snapshot-LABEL-POINT.json: the read the gate judges the card's rule over at POINT.
snapshot() {
  bun "$root/scripts/e2e/upgrade-row-r2.ts" snapshot --dispatch "$dispatch_url" --user "$person" --id "$2" \
    --session "$session" --out "$cev/snapshot-$1-$3.json" || fail "Dispatch's record of $1 could not be read at its $3 point"
}
latest_is() {
  curl -fsS --max-time 5 -H "X-Dispatch-User: $person" "$dispatch_url/api/v1/messages/$1" | jq -e ".message.deliveries[-1] | $2" >/dev/null
}
dispatch_forgot() {
  curl -fsS --max-time 5 -H "X-Dispatch-User: $person" "$dispatch_url/api/v1/agents" |
    jq -e --arg s "$1" '(if type == "array" then . else (.agents // []) end) | all(.session_id != $s)' >/dev/null
}
# end_session KILL ends the session for real with KILL (terminal_kill, bridge_kill), so its server
# beats no more, records the time, and waits for Dispatch to stop listing the session: the session
# gone, as the card reads it.
end_session() {
  killed_at=$(now_ms)
  "$1"
  fact killedAt "$killed_at"
  if soft_wait 150 "Dispatch to stop listing the session $session" dispatch_forgot "$session"; then
    fact goneAt "$(now_ms)"
  fi
}
# past_gone_deadline waits for Dispatch's gone deadline of a Send whose session ended at killed_at to
# pass: twice the gone horizon and 15 s on, as claude-served-rows.sh's gone rows wait.
past_gone_deadline() {
  local left=$((killed_at + 2 * gone_horizon_ms + 15000 - $(now_ms)))
  [ "$left" -le 0 ] || sleep "$((left / 1000)).$(printf '%03d' $((left % 1000)))"
}

# ---- cases TW and TC: a terminal session whose mod polls no more ------------------------------------
stopped_state() {
  case $(proc_stat_field "$1" 3 state) in T | t) return 0 ;; esac
  return 1
}
# stop_mod stops the terminal's Claude Code by its exact pid (freeze_if … STOP), so its mod polls no
# more while the claude-envoy server below it runs on, samples both, and waits past the mod's held
# poll (MOD_POLL_HOLD_MS, 5 s): the held poll has answered empty, and a request then waits in the
# link's queue, where it fails not sent at MOD_REQUEST_TIMEOUT_MS, 30 s (ModRequestNotSentError,
# packages/claude-envoy/src/mod-link.ts). A request handed to a held poll goes at once, and would
# fail unanswered instead.
stop_mod() {
  local server pid start args
  while read -r pid start; do
    process_args "$pid" args || continue
    case " ${args[*]} " in *"/dist/envoy-channel.js "*) server="$pid $start" && break ;; esac
  done < <(proc_descendants "$claude_pid" "${started_at[$claude_pid]}")
  [ -n "${server:-}" ] || fail "no claude-envoy server runs below the terminal's Claude Code $claude_pid"
  server_pid=${server% *}
  freeze_if "$claude_pid" "${started_at[$claude_pid]}" STOP || fail "the terminal's Claude Code $claude_pid is not the process its pane started"
  stopped_at=$(now_ms)
  # Something that resumes the process (as tmux resumes its pane's own process) would let the mod
  # poll on and take the Send, so the stop is read back a second on, before the case goes on.
  sleep 1
  stopped_state "$claude_pid" ||
    fail "Claude Code $claude_pid reads state $(proc_stat_field "$claude_pid" 3 state) a second after SIGSTOP, so something resumed it and its mod would poll on"
  fact stoppedAt "$stopped_at"
  fact processes "$(jq -cn --argjson claude "$claude_pid" --arg claudeStart "${started_at[$claude_pid]}" \
    --argjson server "$server_pid" --arg serverStart "${server#* }" \
    '{claude: {pid: $claude, start: $claudeStart}, server: {pid: $server, start: $serverStart}}')"
  sample_procs claude "$claude_pid" "${started_at[$claude_pid]}" server "$server_pid" "${server#* }"
  sleep 4.5
}
# not_sent_count prints how many frames the case's server's relay logged failed because their mod
# request never left the link's queue: one line each, as the server also logs the failure itself.
not_sent_count() {
  local count
  count=$(grep -c 'consumer delivery: frame [0-9]* failed.* was not sent before its [0-9]* ms timeout$' "$cev/plugin-stderr-$server_pid.log" 2>/dev/null) || true
  printf '%s\n' "${count:-0}"
}
# await_not_sent COUNT SECONDS waits, reading every 0.1 s, for the COUNTth such failure: the clear of
# that offer's record goes out as its refusal arrives, before the frame fails, and the next offer
# comes only after the listener's nak delay, at least a second later.
await_not_sent() {
  local deadline=$((SECONDS + $2))
  until [ "$(not_sent_count)" -ge "$1" ]; do
    if [ "$SECONDS" -ge "$deadline" ]; then
      note "NOTE: ${2}s passed and $(not_sent_count) of $1 offers failed not sent"
      return 1
    fi
    sleep 0.1
  done
}
# unpolled_send LABEL: the Send of TW and TC, past the mod's held poll.
unpolled_send() {
  local tok
  tok=$(token_of "$case_name" "$1")
  fact sentAt "$(now_ms)"
  send_now "$(spec "$1" "$tok" "Upgrade row case $case_name, Send $1, sent once the mod polls no more: reply with $tok." "$session")" "$1"
  watch_attempt "$1" "$(jq -r .id "$cev/sends/$1.json")"
}
# TW: over two offers the Send waits, each offer's record cleared, and the card reads the waiting
# line while the session lives; then Claude Code continues, by the same pid, and what it does with
# the Send is recorded, so a later run counts it once.
run_case_TW() {
  local id
  terminal_case TW held
  anchor A0
  stop_mod
  unpolled_send W
  id=$(jq -r .id "$cev/sends/W.json")
  await_not_sent 2 150 || true
  snapshot W "$id" waiting
  fact continuedAt "$(now_ms)"
  freeze_if "$claude_pid" "${started_at[$claude_pid]}" CONT || fail "the terminal's Claude Code $claude_pid could not be continued"
  soft_wait 120 "W's write receipt after Claude Code continued" latest_is "$id" '.write_receipt == "written"' || true
  quiet 30 180
  end_watchers
  r2_collect
  terminal_kill
  stop_pid "$case_proxy_pid"
  term kill-server >/dev/null 2>&1 || true
}
# TC: as TW for two offers, then the stopped Claude Code is killed by the same pid, with the server
# below it, as the second offer's frame fails, so the session goes with that offer's record cleared
# and Dispatch's gone deadline fails the Send "Not delivered".
run_case_TC() {
  local id
  terminal_case TC held
  anchor A0
  stop_mod
  unpolled_send W
  id=$(jq -r .id "$cev/sends/W.json")
  await_not_sent 2 150 || true
  end_session terminal_kill
  soft_wait 90 "Dispatch's gone deadline to fail W" latest_is "$id" '.state == "failed"' || past_gone_deadline
  snapshot W "$id" gone
  end_watchers
  r2_collect
  stop_pid "$case_proxy_pid"
  term kill-server >/dev/null 2>&1 || true
}

# ---- cases TG and VG: a Send handed over, its session then ended for good ----------------------------
# handed_then_gone KILL: S goes while the session is idle and runs; the case's Dispatch proxy holds
# its write receipt, so the host had it and no receipt reached Dispatch, and KILL ends the session
# then, with nothing started again. Past Dispatch's gone deadline the Send reads what its recorded
# handoff leaves it.
handed_then_gone() {
  local s id held
  hold_receipts
  s=$(token_of "$case_name" S)
  send_now "$(spec S "$s" "Upgrade row case $case_name, Send S, handed over before its session ends for good: reply with $s." "$session")" S
  id=$(jq -r .id "$cev/sends/S.json")
  watch_attempt S "$id"
  until_true 180 "the case's Dispatch proxy to hold S's write receipt" held_receipt_of "$id"
  fact heldAt "$(now_ms)"
  end_session "$1"
  held=$(drop_receipts) || fail "the case's Dispatch proxy did not drop what the receipt fault held"
  receipt_rule=''
  fact dropped "$held"
  past_gone_deadline
  snapshot S "$id" gone
  end_watchers
  r2_collect
  stop_pid "$case_proxy_pid"
}
# TG: the mod writes S, and Claude Code is ended by its exact pid, with the server below it.
run_case_TG() {
  terminal_case TG
  anchor A0
  handed_then_gone terminal_kill
  term kill-server >/dev/null 2>&1 || true
}
# VG: the released bridge writes S, and that bridge is ended with Claude Code and the server below.
run_case_VG() {
  local shim
  r2_setup VG
  tee_claude_stream
  mkfifo "$cdir/shim"
  exec {shim}<>"$cdir/shim"
  bridge_start --session-id "$session"
  handed_then_gone bridge_kill
  exec {shim}>&-
}

# ---- cases VN and VB: a Send the released bridge holds behind F's held turn ---------------------------
# tee_claude_stream has the case's bridge run Claude Code through a wrapper that execs it, keeping
# its pid, with its stdout copied into claude-stream.jsonl: the stream-json lines the bridge reads,
# whose replayed user rows, command rows and results show which of them ended a Send's step.
tee_claude_stream() {
  # shellcheck disable=SC2016 # the wrapper expands these, not this shell
  printf '#!/usr/bin/env bash\nexec %q "$@" > >(tee -a %q)\n' "$claude_bin" "$cev/claude-stream.jsonl" >"$cdir/claude-tee"
  chmod 0755 "$cdir/claude-tee"
  bridge_claude=$cdir/claude-tee
}
# behind_held_turn LABEL: F's turn is held at the stand-in; LABEL's Send goes during it, which the
# released bridge holds for its next step, a step of F's turn, and the driver records that hold and
# the Send's id in HELD_ID.
behind_held_turn() {
  local f tok line
  f=$(token_of "$case_name" F)
  delay "$f" 600000
  send_now "$(spec F "$f" "Upgrade row case $case_name, Send F, whose turn is held: reply with $f." "$session")" F
  until_true 90 "F's turn to reach the stand-in" requested "$f"
  tok=$(token_of "$case_name" "$1")
  send_now "$(spec "$1" "$tok" "Upgrade row case $case_name, Send $1, held by the released bridge behind F's turn: reply with $tok." "$session")" "$1"
  held_id=$(jq -r .id "$cev/sends/$1.json")
  watch_attempt "$1" "$held_id"
  until_true 60 "the plugin to accept $1" accepted "$held_id"
  until_true 60 "the old bridge to hold $1's line for its next step" grep -q "Envoy delivery $held_id waits for the next step" "$cev/bridge.log"
  line=$(grep -m1 "Envoy delivery $held_id waits for the next step" "$cev/bridge.log")
  fact queued "$(jq -cn --arg line "$line" --argjson at "$(now_ms)" '{line: $line, at: $at}')"
  held_turn=$f
}
release_held_turn() {
  delay "$held_turn" 0
  fact releasedAt "$(now_ms)"
}
# VN: F is released at once, so F's step ends and the bridge writes G as its next step; where the
# bridge then answers G not taken, G must run at most once and settle with its words row's receipt
# or the cannot-tell at its bound.
run_case_VN() {
  local shim
  r2_setup VN
  tee_claude_stream
  mkfifo "$cdir/shim"
  exec {shim}<>"$cdir/shim"
  bridge_start --session-id "$session"
  behind_held_turn G
  release_held_turn
  soft_wait 120 "Dispatch to hold G's outcome" latest_is "$held_id" \
    '(.write_receipt == "written" or .write_receipt == "taken" or .reply_reason != null or .reply_id != null or .state == "failed")' || true
  quiet 60 300
  end_watchers
  r2_collect
  bridge_kill
  exec {shim}>&-
  stop_pid "$case_proxy_pid"
}
# VB: F stays held past B's bound, so the cannot-tell posts while B's write to the bridge is open;
# then F is released, the bridge writes B and answers it taken, and the plugin's taken receipt is
# held at the proxy, sent on alone, and read as Dispatch stores it, before any later receipt lands.
run_case_VB() {
  local shim
  r2_setup VB
  tee_claude_stream
  mkfifo "$cdir/shim"
  exec {shim}<>"$cdir/shim"
  bridge_start --session-id "$session"
  behind_held_turn B
  if soft_wait 90 "B's cannot-tell at its bound" latest_is "$held_id" '.reply_reason == "transcript_unread"'; then
    fact untoldSeenAt "$(now_ms)"
  fi
  hold_receipts
  release_held_turn
  if soft_wait 90 "the plugin's write receipt of B after F's release" held_receipt_of "$held_id"; then
    held_now=$(curl -fsS "$proxy_control/held?rule=$receipt_rule") || held_now=null
    fact receiptHeld "$held_now"
    jq -cn --arg rule "$receipt_rule" '{rule: $rule}' |
      curl -fsS -X POST -H 'content-type: application/json' --data @- "$proxy_control/forward" >/dev/null ||
      fail "the case's Dispatch proxy did not send B's held receipt on"
    soft_wait 15 "Dispatch to store B's receipt" latest_is "$held_id" '.write_receipt != "pending"' || true
    snapshot B "$held_id" taken
  fi
  jq -cn --arg rule "$receipt_rule" '{rule: $rule}' |
    curl -fsS -X POST -H 'content-type: application/json' --data @- "$proxy_control/end" >/dev/null ||
    fail "the case's Dispatch proxy did not end its hold of receipts"
  receipt_rule=''
  quiet 30 180
  end_watchers
  r2_collect
  bridge_kill
  exec {shim}>&-
  stop_pid "$case_proxy_pid"
}

# The table is read after each case, so a later case's failure keeps the earlier cases' rows; a gate
# that fails is judged once, at the end. A case done, no later failure marks it stopped short.
for name in "${wanted[@]}"; do
  begin "case-$name"
  "run_case_$name"
  cev=''
  helper read --evidence "$evidence" --dispatch "$dispatch_url" --user "$person" >"$evidence/table.txt" 2>&1 || true
done

begin table
status=0 judged=1
helper read --evidence "$evidence" --dispatch "$dispatch_url" --user "$person" >"$evidence/table.txt" 2>&1 || status=$?
cat "$evidence/table.txt"
printf 'upgrade row: %s\n' "$(jq -r '[(.rows[] | "\(.case)/\(.label) \(.verdict)"), (.cases[] | "\(.case)/\(if .case == "O" then "refusal" elif (.case == "T" or .case == "B0" or .case == "B1" or .case == "B2" or .case == "B3") then "restart" else "session" end) \(.verdict)")] | join(", ")' "$evidence/table.json")"
exit "$status"
