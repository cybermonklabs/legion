#!/usr/bin/env bash
# relay-too-large-sessions.sh — the live check of a message too large to relay against the real
# sessions it starts (an Oh My Pi, a Claude Code and a Codex session by default), the capture of
# every external output that check reads, and the check of its reader against committed captures
# of them.
#
# Usage:
#   bash scripts/e2e/relay-too-large-sessions.sh [--evidence <dir>] [--sessions <pi,cc,codex>]
#       [--build-from <full sha> | --plugins-from <full sha>]
#   bash scripts/e2e/relay-too-large-sessions.sh --capture-fixtures <dir> [--sessions <pi,cc,codex>]
#       [--build-from <full sha> | --plugins-from <full sha>]
#   bash scripts/e2e/relay-too-large-sessions.sh --check-fixtures <dir>
#
# --sessions names the sessions the run starts and judges: pi (Oh My Pi), cc (Claude Code) and
# codex (the Codex CLI), each at most once, separated by commas; pi,cc,codex by default. It goes on
# to the harness as its own --sessions, and the run requests exactly those: the manifest records
# them (sessions.requested), every step below runs for each of them in that order (pi, cc, codex),
# and the judge holds each to every criterion, so a requested session whose banner lines, record
# or outputs are missing fails the run rather than leaving it. A run of codex alone, as a Codex
# plugin release's compatibility run is, is judged on its Codex session alone.
#
# --check-fixtures runs `bun scripts/e2e/lib/relay-too-large-parser.ts --check-fixtures <dir>` and
# nothing else (scripts/e2e/testdata/relay-too-large holds the committed fixtures): it needs bun
# alone, no stack, Postgres or model key, and exits with the parser's status.
#
# --capture-fixtures keeps every raw output of a fixed batch and judges nothing: exit 0 says the
# capture is complete, not that either session heard of anything (its manifest's verdict is null).
#
# The live proof (no --capture-fixtures or --check-fixtures) runs the same stack and steps into
# <dir>, --evidence's or a new `mktemp -d "${TMPDIR:-/tmp}/relay-too-large-sessions.XXXXXX"`, but
# its probes follow a stop rule of their own (below), and once the harness is stopped it runs
# `bun scripts/e2e/lib/relay-too-large-parser.ts --judge <dir>`, which writes <dir>/verdict.json;
# the manifest keeps that verdict, and the run exits with the judge's status.
#
# The stack is the one `envoy-session-delivery.sh --serve --sessions <list>` starts, run unchanged
# as a process of its own with SESSION_DELIVERY_EVIDENCE_DIR=<dir>/stack and
# ENVOY_CONSUMER_NAMES=fixed, its stdout and stderr kept whole in <dir>/serve.stdout; --build-from
# and --plugins-from go on to it as they are given (the listener and the plugins of that commit, or
# this checkout's listener with that commit's plugins). Once the harness prints its serving line,
# the run reads what it needs from three sources alone, each kept raw and checked by another route
# than its own text:
#   the banner         each requested session's id and transcript and no line of another session,
#                      CLAUDE_CONFIG_DIR and CODEX_HOME where cc and codex run, the Dispatch URL,
#                      the evidence directory and the harness's pid (its `stop it with` line): the
#                      ids against GET /v1/sessions, the transcripts against the files (a Codex
#                      rollout a regular file under CODEX_HOME/sessions whose name holds its id),
#                      the URL against the Dispatch port file and its /healthz, the directory and
#                      the pid against what this run started
#   the port files     stack/ports/keep-listener-shared.port and keep-dispatch.port, waited for with
#                      lib/port-file.sh's read_port_file, each one decimal port in 1..65535 on one
#                      line, the one socket listening there read from the kernel (lib/rig.sh's
#                      listening_holders) and held by the held-port.py keeper that names that file,
#                      whose command line is kept, and the server behind it answering /healthz
#   natsd's log        its HOST:PORT lines (lib/rig.sh's report_address, as the harness reads),
#                      both exact loopback IPv4 sockets held by one natsd process whose command
#                      line is kept, its /healthz, and its /varz, whose max_payload must be M
# M is 1,048,576 bytes, natsd's default max payload, which the harness's natsd does not change.
# Then lib/relay-capture-sizes.go, built from this checkout with `go build -overlay` inside
# packages/envoy, prints for each session the stream, the session's agent subject, its consumer
# and the head's bound on the relay frame's headers (bus.RelayFrameHeaderBytes), each the
# listener's own code's.
#
# For each requested session, in the order pi, cc, codex, every input is written under
# <dir>/inputs and into the manifest before it is sent:
#   1  `nats consumer info` of the session's consumer, then a JetStream publish with natscli
#      v0.5.2 (`nats pub --jetstream --force-stdin -H Nats-Msg-Id:<id>`) of one valid envelope of
#      exactly M - 100 bytes onto notifications.agent.<session> (source agent, a new short event id
#      that is also its Nats-Msg-Id, a short summary, a payload of ASCII letters), natscli's stdout
#      and stderr kept; the stream's copy is read back (`nats stream get --last-for --json`) and
#      must be those bytes under that Nats-Msg-Id, and its sequence is the manifest's
#   2  POST /v1/messages/send to listener shared of a short later message, its answer kept raw, and
#      the stream's copy read back the same way
# then each session's consumer is waited for, up to RELAY_CAPTURE_SETTLE_S, until nothing is
# pending or unacknowledged and its ack floor is at the later message's sequence, RELAY_CAPTURE_HOLD_S
# more pass, and the consumer, listener shared's log and each transcript are kept as they are.
# Then, for each session again:
#   3  a calibration send (a first line, then 512 letters), read back from the stream: its stored
#      envelope's bytes less its text's give the envelope's overhead, and its stored headers' bytes
#      the physical bound; the builder's own size of the same text is kept beside it. From those
#      alone the run sizes its probes: envelopes of M + 1 bytes, then 20 bytes shorter each, the
#      first line the calibration's length.
#      --capture-fixtures lays them all down before the first is sent, down to the first one whose
#      envelope and headers are within M, the one probe in the relay band, and sends every one and
#      keeps every answer, whatever it says.
#      The live proof lays each down as it goes: it stops at the first answer that is not 413,
#      and at the first 413 whose body names a relay frame ("which reaches a session in a relay
#      frame of"), and sends no shorter text after either; a ladder that reaches the head's relay
#      room with neither stops there, and the judge fails it.
# then the same wait, on the stream's last sequence on each agent subject, and the same keeping.
# Finally the harness is stopped with SIGTERM and waited for: its own teardown stops what it started
# and drops its database. Capture reads no answer body, transcript or log line to decide anything,
# and the live proof reads only each probe's status and body for its stop rule: what either reads
# (the banner, the port files, natsd's log, /healthz, /varz, /v1/sessions, the helper's output, the
# stream's copies, consumer info, curl's status, the probes' bodies) is listed in the manifest's
# `formats`, with the files that hold each one raw. The live proof's judge reads only formats the
# committed fixtures hold.
#
# Inputs of the capture and the live proof (each required one refuses the run, exit 2, when it is
# missing; --check-fixtures reads none of them):
#   LEGION_TEST_PG_DSN               required: the harness's loopback Postgres with pgvector
#   SESSION_DELIVERY_MODEL_KEY_FILE  required: a readable, non-empty file holding the sessions'
#                                    model key; this script never reads it, the harness does
#   ANTHROPIC_BASE_URL               required with pi or cc: the model gateway that key is for
#   SESSION_DELIVERY_CODEX_BASE_URL  required with codex: the OpenAI Responses-compatible base URL
#                                    (its /v1 included) the Codex session's provider calls with
#                                    that key; the manifest records it (inputs_env)
#   SESSION_DELIVERY_CODEX_MODEL     required with codex: the model the Codex session runs, which
#                                    the harness requires that endpoint to list; recorded too
#   RELAY_CAPTURE_SERVE_S            how long the harness may take to its serving line (3600)
#   RELAY_CAPTURE_SETTLE_S           each wait for the consumers (300)
#   RELAY_CAPTURE_HOLD_S             the pause after each wait, before the keeping (30)
# The run gives the harness its own SESSION_DELIVERY_EVIDENCE_DIR (<dir>/stack) and
# ENVOY_CONSUMER_NAMES=fixed, whatever the caller's environment holds. The listeners take the
# consumer naming mode from the harness, and the sizes helper names each session's consumer
# s-<session> (bus.SessionConsumerName), the name the fixed mode gives it, which step 1 and every
# wait read; the fresh mode names it session~<random>, so no consumer s-<session> would exist.
# It refuses, exit 2, any of the harness's prebuilt parts
# (SESSION_DELIVERY_NATSD_BIN, _DISPATCH_BIN, _OIDC_ISSUER_BIN, _LISTENER_BIN, _LEGION_BIN and
# _WEB_DIST): the harness builds every part itself, from the commits the manifest names, since
# the run cannot tell which commit built a part its caller hands it. Every other
# SESSION_DELIVERY_* setting reaches the harness unchanged. It needs go (natscli, the sizes helper
# and every part the harness builds), git, jq, curl, base64, sha256sum, awk, find, od and sed, bun
# for the live proof's judge, and what envoy-session-delivery.sh needs. The checkout must have no
# change to a tracked file, so its HEAD is the source the manifest names, and must hold the commit
# --build-from or --plugins-from names (a shallow clone holds only its own head).
#
# Exit status: --check-fixtures exits with the parser's (0 the fixtures pass, 1 they do not).
# --capture-fixtures: 0 the capture is complete. The live proof: 0 the judge passed every requested
# session, 1 it did not (`FAIL <criterion>` lines, and <dir>/verdict.json). Either: 1 a step failed
# (`FAIL <step>: …`, also the manifest's `failure`); 2 this script refused the run (an argument,
# input or tool it checks is missing or wrong, or a prebuilt part is given); 130, 143 on SIGINT,
# SIGTERM. A harness that exits before its serving line, for a prerequisite of its own among other
# reasons, fails the serve step, exit 1, whatever its own status was; serve.stdout holds its
# reason. Manual only, never CI: the capture and the live proof need a model provider.
# shellcheck disable=SC2317,SC2329 # cleanup runs from the EXIT trap
set -euo pipefail

readonly me=relay-too-large-sessions
refuse() {
  printf '%s: %s\n' "$me" "$1" >&2
  exit 2
}
note() { printf '[%s] %s\n' "$(date -u +%H:%M:%SZ)" "$*"; }
step=setup
begin() {
  step=$1
  printf '== %s\n' "$step"
}
manifest=""
# fail REASON: the step fails, and the manifest, once there is one, records which and why.
fail() {
  printf 'FAIL %s: %s\n' "$step" "$1"
  if [[ -n "$manifest" && -f "$manifest" ]]; then
    mset '["failure"]' "$(jq -nc --arg step "$step" --arg reason "$1" '{step: $step, reason: $reason}')" || true
  fi
  exit 1
}
usage() {
  sed -n '/^# Usage:$/,/^#$/p' "$0" | sed -e '1d' -e '$d' -e 's/^# \{0,3\}//'
}

# ---- arguments and inputs ---------------------------------------------------------------------
capture_dir=""
check_dir=""
evidence_dir=""
build_from=""
plugins_from=""
sessions_given=""
driver_argv=("$0" "$@")
# Each option's value must be given and not empty: an empty value names nothing, and reading it as
# no option would run another mode than the command line asked for.
while (($#)); do
  case $1 in
  --capture-fixtures) [[ -n "${2:-}" ]] || refuse "--capture-fixtures needs a directory"; capture_dir=$2; shift 2 ;;
  --check-fixtures) [[ -n "${2:-}" ]] || refuse "--check-fixtures needs a directory of fixtures"; check_dir=$2; shift 2 ;;
  --evidence) [[ -n "${2:-}" ]] || refuse "--evidence needs a directory"; evidence_dir=$2; shift 2 ;;
  --build-from) [[ -n "${2:-}" ]] || refuse "--build-from needs a full commit SHA"; build_from=$2; shift 2 ;;
  --plugins-from) [[ -n "${2:-}" ]] || refuse "--plugins-from needs a full commit SHA"; plugins_from=$2; shift 2 ;;
  --sessions) [[ -n "${2:-}" ]] || refuse "--sessions needs a list of sessions: pi, cc and codex separated by commas"; sessions_given=$2; shift 2 ;;
  -h | --help) usage; exit 0 ;;
  *) refuse "unknown argument '$1' (--help lists them)" ;;
  esac
done
# The sessions the run requests: --sessions, in the harness's own grammar (pi, cc and codex, each
# named once, separated by commas), or all three. labels holds them in the order the harness
# starts them, which every step below takes them in.
readonly default_sessions=pi,cc,codex
sessions_list=${sessions_given:-$default_sessions}
[[ "$sessions_list" =~ ^(pi|cc|codex)(,(pi|cc|codex))*$ ]] ||
  refuse "--sessions takes pi, cc and codex separated by commas, not '$sessions_list'"
IFS=, read -r -a listed_sessions <<<"$sessions_list"
labels=()
for label in pi cc codex; do
  named=0
  for listed in "${listed_sessions[@]}"; do
    [[ "$listed" != "$label" ]] || named=$((named + 1))
  done
  ((named <= 1)) || refuse "--sessions names $label more than once in '$sessions_list': name each session once"
  ((named == 0)) || labels+=("$label")
done
sessions_option=$(IFS=,; printf '%s' "${labels[*]}")
readonly sessions_given labels sessions_option
# selected LABEL: the run requests the session LABEL.
selected() { [[ " ${labels[*]} " == *" $1 "* ]]; }
# The fixture check reads committed files and starts nothing: no stack, Postgres or model key.
if [[ -n "$check_dir" ]]; then
  [[ -z "$capture_dir$evidence_dir$build_from$plugins_from$sessions_given" ]] ||
    refuse "--check-fixtures runs alone: it reads committed fixtures and starts nothing, so it takes no other argument"
  [[ -d "$check_dir" ]] || refuse "--check-fixtures takes a directory of fixtures, and '$check_dir' is none"
  command -v bun >/dev/null 2>&1 || refuse "bun is required and is not on PATH"
  check_status=0
  bun "$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)/lib/relay-too-large-parser.ts" \
    --check-fixtures "$check_dir" || check_status=$?
  exit "$check_status"
fi
[[ -z "$capture_dir" || -z "$evidence_dir" ]] ||
  refuse "--capture-fixtures and --evidence each name the run's directory; give one"
if [[ -n "$capture_dir" ]]; then
  mode=capture-fixtures
else
  mode=live
fi
readonly mode
[[ -z "$build_from" || -z "$plugins_from" ]] ||
  refuse "--build-from and --plugins-from each name the tree the plugins come from; give one"
[[ -z "$build_from" || "$build_from" =~ ^[0-9a-f]{40}$ ]] ||
  refuse "--build-from takes a full 40-character commit SHA, so the manifest names one source, not '$build_from'"
[[ -z "$plugins_from" || "$plugins_from" =~ ^[0-9a-f]{40}$ ]] ||
  refuse "--plugins-from takes a full 40-character commit SHA, so the manifest names one source, not '$plugins_from'"

# natscli reads its server and context from NATS_* and its own configuration: the run's calls name
# their server and run under a home of the run's own, so neither a caller's variable nor its
# contexts reach them. The harness clears its own children's.
while IFS= read -r variable; do
  case $variable in NATS_*) unset "$variable" ;; esac
done < <(compgen -e)
[ -n "${LEGION_TEST_PG_DSN:+set}" ] ||
  refuse "LEGION_TEST_PG_DSN is required: the loopback Postgres with pgvector envoy-session-delivery.sh creates its database in"
[ -n "${SESSION_DELIVERY_MODEL_KEY_FILE:-}" ] ||
  refuse "SESSION_DELIVERY_MODEL_KEY_FILE is required: the file holding the key the sessions' model gateway takes"
[[ -f "$SESSION_DELIVERY_MODEL_KEY_FILE" && -r "$SESSION_DELIVERY_MODEL_KEY_FILE" && -s "$SESSION_DELIVERY_MODEL_KEY_FILE" ]] ||
  refuse "SESSION_DELIVERY_MODEL_KEY_FILE=$SESSION_DELIVERY_MODEL_KEY_FILE is not a readable, non-empty file"
# The Oh My Pi and Claude Code sessions reach their model through ANTHROPIC_BASE_URL, and the Codex
# session through the Responses endpoint the harness takes from SESSION_DELIVERY_CODEX_BASE_URL,
# with SESSION_DELIVERY_CODEX_MODEL; the harness reads them from this run's environment, which it
# inherits, and the manifest records the Codex endpoint and model (inputs_env), never the key.
if selected pi || selected cc; then
  [ -n "${ANTHROPIC_BASE_URL:+set}" ] ||
    refuse "ANTHROPIC_BASE_URL is required with --sessions naming pi or cc: the model gateway the key in SESSION_DELIVERY_MODEL_KEY_FILE is for"
fi
if selected codex; then
  [ -n "${SESSION_DELIVERY_CODEX_BASE_URL:-}" ] ||
    refuse "SESSION_DELIVERY_CODEX_BASE_URL is required with --sessions naming codex: the OpenAI Responses-compatible base URL, its /v1 included, the Codex session's provider calls with the key"
  [ -n "${SESSION_DELIVERY_CODEX_MODEL:-}" ] ||
    refuse "SESSION_DELIVERY_CODEX_MODEL is required with --sessions naming codex: the model the Codex session runs"
fi
# The manifest names the commit each part of the stack is built from (sources), so the harness
# builds every part itself: a prebuilt part is its caller's build, from a commit this run cannot
# tell. The harness reads an empty one as none.
prebuilt_reason="this run takes no prebuilt part, since its manifest names the commit each part is built from, and a prebuilt one names none; unset it"
[ -z "${SESSION_DELIVERY_NATSD_BIN:-}" ] || refuse "SESSION_DELIVERY_NATSD_BIN is set: $prebuilt_reason"
[ -z "${SESSION_DELIVERY_DISPATCH_BIN:-}" ] || refuse "SESSION_DELIVERY_DISPATCH_BIN is set: $prebuilt_reason"
[ -z "${SESSION_DELIVERY_OIDC_ISSUER_BIN:-}" ] || refuse "SESSION_DELIVERY_OIDC_ISSUER_BIN is set: $prebuilt_reason"
[ -z "${SESSION_DELIVERY_LISTENER_BIN:-}" ] || refuse "SESSION_DELIVERY_LISTENER_BIN is set: $prebuilt_reason"
[ -z "${SESSION_DELIVERY_LEGION_BIN:-}" ] || refuse "SESSION_DELIVERY_LEGION_BIN is set: $prebuilt_reason"
[ -z "${SESSION_DELIVERY_WEB_DIST:-}" ] || refuse "SESSION_DELIVERY_WEB_DIST is set: $prebuilt_reason"
# The listeners take ENVOY_CONSUMER_NAMES from the harness, which reads it from its caller, so the
# run gives the harness fixed (command.harness.env), whatever the run's own caller set: the sizes
# helper names each session's consumer s-<session> (bus.SessionConsumerName), the fixed mode's
# name, and in the fresh mode the listeners name it session~<random> instead.
readonly consumer_names=fixed
serve_s=${RELAY_CAPTURE_SERVE_S:-3600}
settle_s=${RELAY_CAPTURE_SETTLE_S:-300}
hold_s=${RELAY_CAPTURE_HOLD_S:-30}
for value in "$serve_s" "$settle_s" "$hold_s"; do
  [[ "$value" =~ ^[1-9][0-9]*$ ]] || refuse "RELAY_CAPTURE_SERVE_S, _SETTLE_S and _HOLD_S take positive integers, not '$value'"
done
tools=(go git jq curl base64 sha256sum awk find od sed)
[[ "$mode" == capture-fixtures ]] || tools+=(bun)
for tool in "${tools[@]}"; do
  command -v "$tool" >/dev/null 2>&1 || refuse "$tool is required and is not on PATH"
done

repo_root=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.." && pwd -P)
readonly repo_root
# lib/rig.sh for report_address (natsd's reported addresses, the reading the harness makes of them)
# and listening_holders (the one socket listening on HOST:PORT and the processes holding it),
# and, through it, lib/port-file.sh's read_port_file, the wait the harness's own await_port_file
# makes, and lib/process-tree.sh's proc_start (harness_alive). It reads root at its sourcing;
# evidence and timeout_hook are its other inputs, which only helpers this run does not call read.
root=$repo_root
# shellcheck disable=SC2034 # inputs lib/rig.sh names for its callers
evidence=""
# shellcheck disable=SC2034 # inputs lib/rig.sh names for its callers
timeout_hook=""
# shellcheck source-path=SCRIPTDIR source=lib/rig.sh
. "$root/scripts/e2e/lib/rig.sh"

head_sha=$(git -C "$repo_root" rev-parse --verify --quiet 'HEAD^{commit}') || refuse "the checkout $repo_root has no HEAD commit"
tracked_changes=$(git -C "$repo_root" status --porcelain --untracked-files=no) ||
  refuse "git status failed in $repo_root"
[ -z "$tracked_changes" ] ||
  refuse "the checkout has changes to tracked files (git status names them), so $head_sha is not the source it would run"
# held_commit OPTION COMMIT: the checkout holds COMMIT, in full, when the option was given.
held_commit() {
  local resolved
  [ -n "$2" ] || return 0
  resolved=$(git -C "$repo_root" rev-parse --verify --quiet "$2^{commit}") ||
    refuse "the checkout holds no commit $2 (--$1): a shallow clone holds only its own head; fetch that commit first"
  [ "$resolved" = "$2" ] || refuse "--$1 $2 resolves to $resolved"
}
held_commit build-from "$build_from"
held_commit plugins-from "$plugins_from"
if [[ -n "$build_from" ]]; then
  variant=build-from role=negative-control listener_tree=$build_from plugins_tree=$build_from
elif [[ -n "$plugins_from" ]]; then
  variant=plugins-from role=head listener_tree=$head_sha plugins_tree=$plugins_from
else
  variant=head role=head listener_tree=$head_sha plugins_tree=$head_sha
fi
readonly variant role listener_tree plugins_tree

# The run's directory: --capture-fixtures', --evidence's, or, for a live proof given none, a new one.
if [[ "$mode" == capture-fixtures ]]; then
  run_dir=$capture_dir
elif [[ -n "$evidence_dir" ]]; then
  run_dir=$evidence_dir
else
  run_dir=$(mktemp -d "${TMPDIR:-/tmp}/relay-too-large-sessions.XXXXXX") ||
    refuse "mktemp could not make the run's directory under ${TMPDIR:-/tmp}"
fi
case $run_dir in /*) ;; *) run_dir="$PWD/$run_dir" ;; esac
# A symlink to a directory is that directory: [[ -d ]] follows it, and find -H follows its starting
# point, so the guard lists the entries of the directory the link names, not the link alone.
if [[ -e "$run_dir" || -L "$run_dir" ]]; then
  [[ -d "$run_dir" ]] || refuse "$run_dir is not a directory"
  [[ -z "$(find -H "$run_dir" -mindepth 1 -maxdepth 1 -print -quit)" ]] ||
    refuse "$run_dir is not empty: each run writes a directory of its own"
fi
mkdir -p "$run_dir"
out=$(cd -- "$run_dir" && pwd -P)
readonly out
mkdir -p "$out/bin" "$out/build" "$out/logs" "$out/discovery/ports" "$out/discovery/sockets" "$out/inputs" \
  "$out/snapshots" "$out/natscli-home/config" "$out/stack"
for label in "${labels[@]}"; do mkdir -p "$out/$label"; done
stack=$(cd -- "$out/stack" && pwd -P)
readonly stack

readonly max_payload=1048576
readonly inject_bytes=$((max_payload - 100))
readonly msg_id_limit=40
readonly ladder_step=20
readonly calibration_letters=512
run=$(od -An -N6 -tx1 /dev/urandom | tr -d ' \n')
readonly run

# ---- the manifest -----------------------------------------------------------------------------
# One JSON document, written as the run goes, so each input is in it before it is sent and a run
# that fails shows how far it came. Paths in it are relative to the run's directory, except the
# harness's own (the banner's), which are as the banner prints them.
manifest="$out/manifest.json"
# mset PATH VALUE sets the JSON VALUE at PATH, a JSON array of keys; mpath KEY... prints that array.
mset() {
  jq --argjson path "$1" --argjson value "$2" 'setpath($path; $value)' "$manifest" >"$manifest.tmp" &&
    mv -f -- "$manifest.tmp" "$manifest"
}
mpath() { jq -nc '$ARGS.positional' --args -- "$@"; }
sha256_of() {
  local sum
  sum=$(sha256sum <"$1") || return 1
  printf '%s' "${sum%% *}"
}
if [[ "$mode" == capture-fixtures ]]; then
  mode_note="Capture only: this run judges nothing. Every answer of its fixed batch is kept, and complete: true says the capture finished, not that the check passed."
else
  mode_note="Live proof: the probes follow c-real-sessions' stop rule, and once the run is complete, verdict is the judge's (verdict.json, from scripts/e2e/lib/relay-too-large-parser.ts --judge); complete: true says the run reached its end, not that it passed."
fi
# The model inputs the run's sessions take: ANTHROPIC_BASE_URL for Oh My Pi and Claude Code, the
# Codex endpoint and model for Codex, each recorded only where a requested session takes it.
anthropic_used=false
if selected pi || selected cc; then anthropic_used=true; fi
codex_base_url="" codex_model=""
if selected codex; then
  codex_base_url=$SESSION_DELIVERY_CODEX_BASE_URL
  codex_model=$SESSION_DELIVERY_CODEX_MODEL
fi
jq -n --arg started "$(date -u +%Y-%m-%dT%H:%M:%SZ)" --arg out "$out" --arg variant "$variant" --arg role "$role" \
  --arg run "$run" --arg head "$head_sha" --arg build_from "$build_from" --arg plugins_from "$plugins_from" \
  --arg listener_tree "$listener_tree" --arg plugins_tree "$plugins_tree" --arg mode "$mode" --arg note "$mode_note" \
  --argjson max_payload "$max_payload" --argjson inject_bytes "$inject_bytes" --argjson msg_id_limit "$msg_id_limit" \
  --argjson ladder_step "$ladder_step" --argjson calibration_letters "$calibration_letters" \
  --argjson serve_s "$serve_s" --argjson settle_s "$settle_s" --argjson hold_s "$hold_s" --arg consumer_names "$consumer_names" \
  --argjson requested "$(jq -nc '$ARGS.positional' --args -- "${labels[@]}")" --arg sessions_given "$sessions_given" \
  --arg default_sessions "$default_sessions" --argjson anthropic_used "$anthropic_used" \
  --arg codex_base_url "$codex_base_url" --arg codex_model "$codex_model" \
  '{
    schema: "relay-too-large-capture/1",
    mode: $mode,
    verdict: null,
    note: $note,
    complete: false,
    run: {id: $run, started: $started, capture_dir: $out, variant: $variant, expected_role: $role,
      waits: {serve_s: $serve_s, settle_s: $settle_s, hold_s: $hold_s}},
    sessions: {requested: $requested,
      given: (if $sessions_given == "" then null else $sessions_given end), default: $default_sessions,
      basis: "the sessions --sessions names, or its default, in the order the harness starts them; the harness is given them as its own --sessions (command.harness.argv), and the judge holds each of them, and no other, to every criterion"},
    sources: {checkout_head: $head, checkout_tracked_changes: 0,
      build_from: (if $build_from == "" then null else $build_from end),
      plugins_from: (if $plugins_from == "" then null else $plugins_from end),
      listener_and_bridge: $listener_tree, plugins: $plugins_tree,
      natsd_dispatch_issuer_and_harness: $head, sizes_helper: $head},
    inputs_env: ({LEGION_TEST_PG_DSN: "set", SESSION_DELIVERY_MODEL_KEY_FILE: "a readable, non-empty file (never read here)",
      ENVOY_CONSUMER_NAMES: ($consumer_names + ", set by this run whatever the caller set (command.harness.env)")}
      + (if $anthropic_used then {ANTHROPIC_BASE_URL: "set"} else {} end)
      + (if $codex_base_url == "" then {} else
          {SESSION_DELIVERY_CODEX_BASE_URL: $codex_base_url, SESSION_DELIVERY_CODEX_MODEL: $codex_model} end)),
    constants: {max_payload: $max_payload,
      max_payload_basis: "natsd'"'"'s default max payload, which the harness'"'"'s natsd does not change; held to natsd'"'"'s /varz below",
      inject_bytes: $inject_bytes, nats_msg_id_limit: $msg_id_limit, ladder_step: $ladder_step,
      calibration_letters: $calibration_letters}
  }' >"$manifest"
mset '["command"]' "$(jq -nc --arg cwd "$PWD" '{driver: $ARGS.positional, cwd: $cwd}' --args -- "${driver_argv[@]}")"

# ---- teardown ---------------------------------------------------------------------------------
serve_pid=""
# harness_alive: the harness this run started is still running: lib/process-tree.sh's proc_start
# prints its start time, and nothing for a reaped pid or a zombie.
harness_alive() {
  [[ -n "$serve_pid" && -n "$(proc_start "$serve_pid")" ]]
}
# stop_harness: SIGTERM to the harness and a wait for it: its EXIT trap stops every process it
# started, by its own pids, and drops its database. It is never sent SIGKILL, which would skip that.
stop_harness() {
  local status=0
  [[ -n "$serve_pid" ]] || return 0
  kill -TERM "$serve_pid" 2>/dev/null || true
  wait "$serve_pid" || status=$?
  serve_pid=""
  mset '["harness","exit_status"]' "$status" || true
  note "envoy-session-delivery.sh --serve stopped with status $status"
}
# judged: the judge's exit status, once the live proof ran it.
judged=""
cleanup() {
  local status=$?
  trap - EXIT
  set +e
  stop_harness
  [[ ! -f "$manifest" ]] || mset '["run","ended"]' "$(jq -nc --arg t "$(date -u +%Y-%m-%dT%H:%M:%SZ)" '$t')"
  if [[ "$mode" == live ]]; then
    # A live proof passes on its judge's word alone: a run that ends with status 0 before the
    # judge passed it, as one a signal ends may, does not.
    [[ "$status" -ne 0 || "$judged" == 0 ]] || status=1
    if ((status == 0)); then
      printf '%s: the judge found every criterion met; its verdict is %s\n' "$me" "$out/verdict.json"
    else
      printf '%s: no pass (status %s); what the run holds is in %s\n' "$me" "$status" "$out"
    fi
  elif ((status == 0)); then
    printf '%s: capture complete in %s (capture only: no verdict)\n' "$me" "$out"
  else
    printf '%s: capture incomplete (status %s); what it holds is in %s\n' "$me" "$status" "$out"
  fi
  exit "$status"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

# ---- tools ------------------------------------------------------------------------------------
begin tools
readonly natscli_module=github.com/nats-io/natscli/nats@v0.5.2
(cd "$out/build" && GOWORK=off GOBIN="$out/bin" go install "$natscli_module") >"$out/logs/build-natscli.log" 2>&1 ||
  fail "natscli did not build ($natscli_module); see $out/logs/build-natscli.log"
readonly nats_bin="$out/bin/nats"
nats_version=$("$nats_bin" --version 2>&1) || fail "$nats_bin --version failed: $nats_version"
# The helper is the listener's own code: it is built as a main inside packages/envoy, where the
# listener's internal packages can be imported from, through an overlay, so nothing is written into
# the checkout (packages/pi-legion/scripts/skill-scenarios/daemon-pane.ts runs its program so).
# Strip the ignore tag into the build scratch copy so `go build -overlay` compiles
# ./cmd/relay-capture-sizes as a package while the committed file stays ignored by Gazelle.
readonly sizes_source="$repo_root/scripts/e2e/lib/relay-capture-sizes.go"
readonly sizes_overlay_source="$out/build/relay-capture-sizes.go"
readonly sizes_virtual="$repo_root/packages/envoy/cmd/relay-capture-sizes/main.go"
readonly sizes_bin="$out/bin/relay-capture-sizes"
sed '1{/^\/\/go:build ignore$/d;}' "$sizes_source" >"$sizes_overlay_source"
jq -n --arg file "$sizes_virtual" --arg source "$sizes_overlay_source" '{Replace: {($file): $source}}' >"$out/build/sizes-overlay.json"
sizes_build=(go build -overlay "$out/build/sizes-overlay.json" -o "$sizes_bin" ./cmd/relay-capture-sizes)
(cd "$repo_root/packages/envoy" && "${sizes_build[@]}") >"$out/logs/build-sizes.log" 2>&1 ||
  fail "lib/relay-capture-sizes.go did not build inside packages/envoy; see $out/logs/build-sizes.log"
mset '["tools"]' "$(jq -nc --arg module "$natscli_module" --arg version "$nats_version" --arg nats_sha "$(sha256_of "$nats_bin")" \
  --arg source "scripts/e2e/lib/relay-capture-sizes.go" --arg source_sha "$(sha256_of "$sizes_source")" \
  --arg sizes_sha "$(sha256_of "$sizes_bin")" --arg cwd "packages/envoy" \
  '{natscli: {install: ("go install " + $module), version_output: $version, binary: "bin/nats", sha256: $nats_sha},
    sizes_helper: {source: $source, source_sha256: $source_sha, binary: "bin/relay-capture-sizes", sha256: $sizes_sha,
      build: {cwd: $cwd, command: $ARGS.positional, overlay: "build/sizes-overlay.json"}}}' --args -- "${sizes_build[@]}")"
note "natscli: $nats_version; sizes helper built from lib/relay-capture-sizes.go"

# ---- the stack --------------------------------------------------------------------------------
begin serve
harness_options=(--serve --sessions "$sessions_option")
[[ -z "$build_from" ]] || harness_options+=(--build-from "$build_from")
[[ -z "$plugins_from" ]] || harness_options+=(--plugins-from "$plugins_from")
mset '["command","harness"]' "$(jq -nc --arg evidence "$stack" --arg consumer_names "$consumer_names" \
  '{argv: $ARGS.positional, env: {SESSION_DELIVERY_EVIDENCE_DIR: $evidence, ENVOY_CONSUMER_NAMES: $consumer_names},
    stdout_and_stderr: "serve.stdout"}' --args -- bash "$repo_root/scripts/e2e/envoy-session-delivery.sh" "${harness_options[@]}")"
SESSION_DELIVERY_EVIDENCE_DIR="$stack" ENVOY_CONSUMER_NAMES="$consumer_names" \
  bash "$repo_root/scripts/e2e/envoy-session-delivery.sh" "${harness_options[@]}" >"$out/serve.stdout" 2>&1 &
serve_pid=$!
mset '["harness"]' "$(jq -nc --argjson pid "$serve_pid" '{pid: $pid, stop: "SIGTERM, then wait"}')"
note "envoy-session-delivery.sh --serve started (pid $serve_pid); its output goes to $out/serve.stdout"
readonly serving_line='] serving; this run publishes nothing and judges nothing until it is stopped'
deadline=$((SECONDS + serve_s))
until grep -qF -- "$serving_line" "$out/serve.stdout"; do
  if ! harness_alive; then
    status=0
    wait "$serve_pid" || status=$?
    serve_pid=""
    mset '["harness","exit_status"]' "$status"
    fail "envoy-session-delivery.sh --serve exited with status $status before it served: $(tail -n 8 "$out/serve.stdout" | tr '\n' ' ')"
  fi
  ((SECONDS < deadline)) ||
    fail "envoy-session-delivery.sh --serve printed no serving line in ${serve_s}s: $(tail -n 8 "$out/serve.stdout" | tr '\n' ' ')"
  sleep 2
done
note "the harness serves"

# ---- discovery --------------------------------------------------------------------------------
begin discovery
# The banner is the block the harness prints between `== serve` and its serving line. Each label
# below is the harness's own printf text, so a field is the rest of the one line that starts with
# it; each transcript line is told apart by the line before it, the last of its session's lines.
banner=$(awk -v line="$serving_line" '/^== serve$/ { on = 1; next } on && index($0, line) { exit } on' "$out/serve.stdout")
readonly banner
# banner_field VAR LABEL: VAR is the rest of the one banner line that starts with LABEL.
banner_field() {
  local _values _count=0
  _values=$(awk -v p="$2" 'index($0, p) == 1 { print substr($0, length(p) + 1) }' <<<"$banner")
  [[ -z "$_values" ]] || _count=$(wc -l <<<"$_values")
  ((_count == 1)) || fail "the serve banner holds $_count lines starting '$2', not one"
  [[ -n "$_values" ]] || fail "the serve banner's '$2' line is empty"
  printf -v "$1" '%s' "$_values"
}
# banner_after VAR BEFORE LABEL: VAR is the rest of the LABEL line that comes right after the line
# that starts with BEFORE.
banner_after() {
  local _value _count=0
  _value=$(awk -v b="$2" -v p="$3" 'after && index($0, p) == 1 { print substr($0, length(p) + 1) } { after = (index($0, b) == 1) }' <<<"$banner")
  [[ -z "$_value" ]] || _count=$(wc -l <<<"$_value")
  ((_count == 1)) && [[ -n "$_value" ]] ||
    fail "the serve banner has no single '$3' line right after its '$2' line"
  printf -v "$1" '%s' "$_value"
}
# banner_count LABEL: how many banner lines start with LABEL.
banner_count() { awk -v p="$1" 'index($0, p) == 1 { n++ } END { print n + 0 }' <<<"$banner"; }
# Each session's banner lines: its own, the line under it naming the directory its transcript lies
# under, where it has one, and its transcript line after those; and where the harness keeps that
# directory. The harness's pid is the one its `stop it with` line names, which every run prints;
# the Claude Code restart line, printed only with cc, names the same pid.
declare -A session_line=([pi]='Oh My Pi session     ' [cc]='Claude Code session  ' [codex]='Codex session        ')
declare -A home_line=([cc]='  CLAUDE_CONFIG_DIR  ' [codex]='  CODEX_HOME         ')
declare -A home_path=([cc]="$stack/sessions/cc/config" [codex]="$stack/sessions/codex/codex-home")
readonly transcript_line='  transcript         '
readonly restart_line='restart Claude Code  kill -USR1 '
# The rest of the `stop it with` line opens with this text, then the harness's pid, then `: `.
readonly stop_prefix='Ctrl-C, or kill '
dispatch_url="" banner_evidence="" banner_stop="" banner_pid="" restart_pid="" value="" home_after=""
declare -A sid=() transcript=() home=()
banner_field dispatch_url 'Dispatch             '
banner_field banner_evidence 'evidence             '
banner_field banner_stop 'stop it with         '
# The pid is the text between stop_prefix and the first `: `, and must be a positive decimal
# number, so the line is held to `^Ctrl-C, or kill ([1-9][0-9]*): `. It is cut out by literal
# prefix and suffix removal, not read from BASH_REMATCH, whose words lib/start-settings.test.ts's
# scan of every start cannot read.
banner_pid=${banner_stop#"$stop_prefix"}
banner_pid=${banner_pid%%: *}
[[ "$banner_stop" == "$stop_prefix$banner_pid: "* && "$banner_pid" =~ ^[1-9][0-9]*$ ]] ||
  fail "the serve banner's 'stop it with' line names no process id: '$banner_stop'"
for label in pi cc codex; do
  if ! selected "$label"; then
    # A session the run did not request has no line in the banner.
    lines=$(banner_count "${session_line[$label]}")
    [[ -z "${home_line[$label]:-}" ]] || lines=$((lines + $(banner_count "${home_line[$label]}")))
    ((lines == 0)) ||
      fail "the serve banner holds $lines lines of a $label session, and --sessions $sessions_option requests none"
    continue
  fi
  banner_field value "${session_line[$label]}"
  sid[$label]=$value
  last=${session_line[$label]}
  if [[ -n "${home_line[$label]:-}" ]]; then
    banner_field value "${home_line[$label]}"
    banner_after home_after "${session_line[$label]}" "${home_line[$label]}"
    [[ "$home_after" == "$value" ]] ||
      fail "the serve banner's '${home_line[$label]}' line does not follow its '${session_line[$label]}' line"
    [[ "$value" == "${home_path[$label]}" ]] ||
      fail "the banner's '${home_line[$label]}' is $value, not the harness's ${home_path[$label]}"
    home[$label]=$value
    last=${home_line[$label]}
  fi
  banner_after value "$last" "$transcript_line"
  transcript[$label]=$value
done
transcript_lines=$(banner_count "$transcript_line")
((transcript_lines == ${#labels[@]})) ||
  fail "the serve banner holds $transcript_lines transcript lines, not ${#labels[@]}, one for each requested session"
if selected cc; then
  banner_field restart_pid "$restart_line"
  [[ "$restart_pid" == "$banner_pid" ]] ||
    fail "the serve banner's restart line names pid $restart_pid, and its 'stop it with' line $banner_pid"
else
  restarts=$(banner_count "$restart_line")
  ((restarts == 0)) ||
    fail "the serve banner holds a Claude Code restart line, and --sessions $sessions_option requests no Claude Code session"
fi
[[ "$banner_evidence" == "$stack" ]] ||
  fail "the banner's evidence directory is $banner_evidence, not $stack, the SESSION_DELIVERY_EVIDENCE_DIR this run gave"
[[ "$banner_pid" == "$serve_pid" ]] ||
  fail "the banner's harness pid is $banner_pid, not $serve_pid, the process this run started"
# Each transcript is the file the harness keeps it in: Oh My Pi's a regular file under its sessions
# directory, Claude Code's the one <CLAUDE_CONFIG_DIR>/projects/*/<session>.jsonl, and Codex's
# rollout a regular file under <CODEX_HOME>/sessions whose name holds the session id.
if selected pi; then
  [[ "${transcript[pi]}" == "$stack/sessions/pi/sessions/"* && -f "${transcript[pi]}" && ! -L "${transcript[pi]}" ]] ||
    fail "the banner's Oh My Pi transcript ${transcript[pi]} is no regular file under $stack/sessions/pi/sessions"
fi
if selected cc; then
  cc_found=()
  for file in "${home[cc]}/projects"/*/"${sid[cc]}.jsonl"; do [[ -f "$file" ]] && cc_found+=("$file"); done
  [[ ${#cc_found[@]} -eq 1 && "${cc_found[0]}" == "${transcript[cc]}" && ! -L "${transcript[cc]}" ]] ||
    fail "the banner's Claude Code transcript ${transcript[cc]} is not the one file ${home[cc]}/projects/*/${sid[cc]}.jsonl (found: ${cc_found[*]:-none})"
fi
if selected codex; then
  codex_file=${transcript[codex]}
  [[ "$codex_file" == "${home[codex]}/sessions/"* && "${codex_file##*/}" == *"${sid[codex]}"* && -f "$codex_file" && ! -L "$codex_file" ]] ||
    fail "the banner's Codex transcript $codex_file is no regular file under ${home[codex]}/sessions whose name holds ${sid[codex]}"
fi
banner_named=""
for label in "${labels[@]}"; do banner_named+="$label ${sid[$label]}, "; done
note "banner: ${banner_named}Dispatch $dispatch_url"

# read_kept_port LABEL VAR: VAR is the port in stack/ports/LABEL.port, waited for as the harness
# waits for it (read_port_file, while the harness lives), kept raw, and held to one decimal port in
# 1..65535 on one newline-ended line, the form held-port.py writes.
read_kept_port() {
  local _label=$1 _file="$stack/ports/$1.port" _value="" _status=0 _lines
  read_port_file "$_file" "$serve_pid" _value || _status=$?
  case $_status in
  0) ;;
  1) fail "the harness exited before it wrote $_file" ;;
  *) fail "no $_file after ${port_file_seconds}s" ;;
  esac
  cp -- "$_file" "$out/discovery/ports/$_label.port"
  _lines=$(wc -l <"$_file")
  [[ "$_value" =~ ^[1-9][0-9]{0,4}$ ]] && ((_value <= 65535 && _lines == 1)) && [[ "$(<"$_file")" == "$_value" ]] ||
    fail "$_file holds '$(head -c 80 "$_file" | tr '\n' ' ')', not one decimal port in 1..65535 on one line"
  printf -v "$2" '%s' "$_value"
}
# holders_json PORT NAME [HOST]: prints the processes holding the one socket listening on
# HOST:PORT (HOST defaults to 127.0.0.1), each with its command line: [{pid, cmdline}].
# Its complaint, when it has one, is kept in discovery/sockets/NAME.err.
holders_json() {
  local port=$1 name=$2 host=${3:-127.0.0.1} holders pid status=0
  local -a args
  holders=$(listening_holders "$port" "$host" 2>"$out/discovery/sockets/$name.err") || status=$?
  case $status in
  0) ;;
  1) printf 'no single socket listens on %s:%s (%s): %s' "$host" "$port" "$name" "$(tr '\n' ' ' <"$out/discovery/sockets/$name.err")"; return 1 ;;
  *) printf 'the socket listening on %s:%s (%s) could not be read: %s' "$host" "$port" "$name" "$(tr '\n' ' ' <"$out/discovery/sockets/$name.err")"; return 1 ;;
  esac
  [[ -n "$holders" ]] || { printf 'a socket listens on %s:%s (%s), and no process this user can read holds it' "$host" "$port" "$name"; return 1; }
  while IFS= read -r pid; do
    [[ -n "$pid" ]] || continue
    args=()
    process_args "$pid" args || args=()
    jq -nc --argjson pid "$pid" '{pid: $pid, cmdline: $ARGS.positional}' --args -- "${args[@]}"
  done <<<"$holders" | jq -sc .
}

cat /proc/net/tcp >"$out/discovery/proc-net-tcp.txt" || fail "/proc/net/tcp cannot be read"
listener_port="" dispatch_port=""
read_kept_port keep-listener-shared listener_port
read_kept_port keep-dispatch dispatch_port
listener_url="http://127.0.0.1:${listener_port}"
[[ "$dispatch_url" == "http://127.0.0.1:${dispatch_port}" ]] ||
  fail "the banner's Dispatch URL is $dispatch_url, and ports/keep-dispatch.port names $dispatch_port"
# The ready answers the harness itself waits on: listener /healthz .status "healthy", Dispatch
# /healthz .ok and .nats, natsd's /healthz .status "ok".
http_status="" http_record=""
# http_call NAME URL [BODY]: one request to URL, a POST of the file BODY as JSON when given (with no
# Expect: 100-continue, so the headers kept are the answer's own), else a GET, and its answer kept
# raw under NAME: NAME.headers (curl -D: the status line and each header as it came), NAME.body,
# NAME.status (curl's %{http_code}, 000 where nothing answered) and NAME.curl.err. Sets http_status,
# and http_record to the call as the manifest keeps it.
http_call() {
  local name=$1 url=$2 body=${3:-} code=""
  : >"$out/$name.headers"
  : >"$out/$name.body"
  local -a call=(curl -sS --max-time 60 -D "$out/$name.headers" -o "$out/$name.body" -w '%{http_code}')
  [[ -z "$body" ]] || call+=(-H 'Content-Type: application/json' -H 'Expect:' --data-binary "@$body")
  call+=("$url")
  code=$("${call[@]}" 2>"$out/$name.curl.err") || true
  [[ "$code" =~ ^[0-9]{3}$ ]] || code=000
  printf '%s\n' "$code" >"$out/$name.status"
  http_status=$code
  http_record=$(jq -nc --arg name "$name" --arg url "$url" --arg body "${body#"$out"/}" --argjson status "$((10#$code))" \
    '{method: (if $body == "" then "GET" else "POST" end), url: $url, request: (if $body == "" then null else $body end),
      answer: {headers: ($name + ".headers"), body: ($name + ".body"), status_file: ($name + ".status"),
        curl_stderr: ($name + ".curl.err"), status: $status},
      command: $ARGS.positional}' --args -- "${call[@]}")
}
http_call discovery/listener-shared-healthz "$listener_url/healthz"
listener_ready=$http_record
if [[ "$http_status" != 200 ]] || ! jq -e '.status == "healthy"' "$out/discovery/listener-shared-healthz.body" >/dev/null; then
  fail "listener shared on port $listener_port answered /healthz $http_status, not 200 healthy"
fi
http_call discovery/dispatch-healthz "$dispatch_url/healthz"
dispatch_ready=$http_record
if [[ "$http_status" != 200 ]] || ! jq -e '.ok and .nats' "$out/discovery/dispatch-healthz.body" >/dev/null; then
  fail "Dispatch on port $dispatch_port answered /healthz $http_status, not 200 with ok and nats"
fi
listener_holders=$(holders_json "$listener_port" keep-listener-shared) || fail "$listener_holders"
dispatch_holders=$(holders_json "$dispatch_port" keep-dispatch) || fail "$dispatch_holders"
# port_entry LABEL PORT HOLDERS READY: prints the manifest's entry of a port file, or an error and
# returns 1 when no holder of its socket is the held-port.py keeper whose --port-file is that file.
port_entry() {
  local label=$1 file="$stack/ports/$1.port" entry
  entry=$(jq -nc --arg label "$label" --arg file "discovery/ports/$label.port" --arg read "$file" --argjson port "$2" \
    --argjson holders "$3" --argjson ready "$4" --arg sha "$(sha256_of "$out/discovery/ports/$label.port")" \
    '{label: $label, file: $file, read_from: $read, raw_sha256: $sha, port: $port,
      form: "one decimal port in 1..65535 on one newline-ended line", waited_with: "read_port_file (lib/port-file.sh)",
      holders: $holders,
      producer: ([$holders[] | select(
        .cmdline as $c |
        ($c | index("--port-file")) as $i |
        ($c | index("keep")) != null and $i != null and $c[$i + 1] == $read and any($c[]; endswith("/held-port.py"))
      )] | .[0] // null),
      ready: $ready}') || { printf 'could not build the port entry for %s' "$label"; return 1; }
  if ! jq -e '.producer != null' <<<"$entry" >/dev/null; then
    printf 'no process holding 127.0.0.1:%s is the held-port.py keep that writes %s: %s' "$2" "$file" "$3"
    return 1
  fi
  printf '%s' "$entry"
}
listener_port_entry=$(port_entry keep-listener-shared "$listener_port" "$listener_holders" "$listener_ready") || fail "$listener_port_entry"
dispatch_port_entry=$(port_entry keep-dispatch "$dispatch_port" "$dispatch_holders" "$dispatch_ready") || fail "$dispatch_port_entry"
ports=$(jq -sc . <<<"$listener_port_entry"$'\n'"$dispatch_port_entry")
mset '["discovery","ports"]' "$ports"

cp -- "$stack/logs/natsd.log" "$out/discovery/natsd.log" || fail "the harness wrote no logs/natsd.log"
readonly natsd_client_pattern='Listening for client connections on '
readonly natsd_monitor_pattern='Starting http monitor on '
nats_address=$(report_address "$out/discovery/natsd.log" "$natsd_client_pattern") ||
  fail "natsd's log reports no client address ('$natsd_client_pattern')"
monitor_address=$(report_address "$out/discovery/natsd.log" "$natsd_monitor_pattern") ||
  fail "natsd's log reports no monitor address ('$natsd_monitor_pattern')"
nats_host=${nats_address%:*}
nats_port=${nats_address##*:}
monitor_host=${monitor_address%:*}
monitor_port=${monitor_address##*:}
for value in "$nats_port" "$monitor_port"; do
  if [[ ! "$value" =~ ^[1-9][0-9]{0,4}$ ]] || ((value > 65535)); then
    fail "natsd's log reports port '$value', not one in 1..65535"
  fi
done
nats_url="nats://${nats_address}"
nats_monitor="http://${monitor_address}"
nats_holders=$(holders_json "$nats_port" natsd-client "$nats_host") || fail "$nats_holders"
monitor_holders=$(holders_json "$monitor_port" natsd-monitor "$monitor_host") || fail "$monitor_holders"
# natsd's launch as the harness writes it: `<natsd> -p -1 -m -1 -js -store_dir <evidence>/nats-store`,
# the binary its prebuilt input or its own build names.
natsd_expected_args=(-p -1 -m -1 -js -store_dir "$stack/nats-store")
natsd=$(jq -nc --argjson client "$nats_holders" --argjson monitor "$monitor_holders" \
  '{client_holders: $client, monitor_holders: $monitor, expected_args: $ARGS.positional}
   | .one_process = (($client | length) == 1 and ($monitor | length) == 1 and $client[0].pid == $monitor[0].pid)
   | .launch_cmdline = (if .one_process then $client[0].cmdline else null end)
   | .launch_matches = (.one_process and (.launch_cmdline[1:] == $ARGS.positional))' --args -- "${natsd_expected_args[@]}")
jq -e '.launch_matches' <<<"$natsd" >/dev/null ||
  fail "natsd's addresses $nats_address and $monitor_address are not both held by one process run as <natsd> ${natsd_expected_args[*]}: $natsd"
http_call discovery/natsd-healthz "$nats_monitor/healthz"
natsd_ready=$http_record
if [[ "$http_status" != 200 ]] || ! jq -e '.status == "ok"' "$out/discovery/natsd-healthz.body" >/dev/null; then
  fail "natsd's monitor on $monitor_address answered /healthz $http_status, not 200 ok"
fi
http_call discovery/natsd-varz "$nats_monitor/varz"
natsd_varz=$http_record
[[ "$http_status" == 200 ]] || fail "natsd's monitor answered /varz $http_status"
# nats-server leaves /varz .http_port at its configured -1 when bound with -m -1, while .port is
# the bound client port; the monitor address is checked above by socket ownership and answering HTTP.
jq -e --argjson m "$max_payload" --argjson p "$nats_port" \
  '.max_payload == $m and .port == $p' "$out/discovery/natsd-varz.body" >/dev/null ||
  fail "natsd's /varz names max_payload $(jq -r .max_payload "$out/discovery/natsd-varz.body") and port $(jq -r .port "$out/discovery/natsd-varz.body"): this capture sizes its envelope to max payload $max_payload on client port $nats_port"
mset '["discovery","natsd"]' "$(jq -nc --argjson base "$natsd" --argjson ready "$natsd_ready" --argjson varz "$natsd_varz" \
  --argjson client "$nats_port" --argjson monitor "$monitor_port" --arg cp "$natsd_client_pattern" --arg mp "$natsd_monitor_pattern" \
  --arg client_address "$nats_address" --arg monitor_address "$monitor_address" --argjson max_payload "$max_payload" \
  '$base + {log: "discovery/natsd.log", read_from: "stack/logs/natsd.log", client_port: $client, monitor_port: $monitor,
    client_address: $client_address, monitor_address: $monitor_address,
    patterns: {client: $cp, monitor: $mp}, read_with: "report_address (lib/rig.sh): the HOST:PORT after the first match",
    healthz: $ready, varz: ($varz + {expected: {max_payload: $max_payload, port: $client}})}')"
mset '["discovery","sockets"]' '{"proc_net_tcp": "discovery/proc-net-tcp.txt", "read_with": "listening_holders PORT [HOST] (lib/rig.sh), HOST defaults to 127.0.0.1", "complaints": "discovery/sockets/<name>.err"}'

http_call discovery/sessions "$listener_url/v1/sessions"
sessions_call=$http_record
[[ "$http_status" == 200 ]] || fail "listener shared answered GET /v1/sessions $http_status"
session_ids=()
for label in "${labels[@]}"; do session_ids+=("${sid[$label]}"); done
jq -ne 'all($ARGS.positional[]; . as $id | any($rows[0][]; .session_id == $id and .delivery == "consumer"))' \
  --slurpfile rows "$out/discovery/sessions.body" --args -- "${session_ids[@]}" >/dev/null ||
  fail "GET /v1/sessions does not show every requested session (${session_ids[*]}) with delivery consumer"

declare -A subject=() consumer=() relay_header=()
stream=""
for label in "${labels[@]}"; do
  "$sizes_bin" "${sid[$label]}" >"$out/discovery/sizes-$label.json" 2>"$out/discovery/sizes-$label.err" ||
    fail "relay-capture-sizes ${sid[$label]} failed: $(tr '\n' ' ' <"$out/discovery/sizes-$label.err")"
  subject[$label]=$(jq -r .subject "$out/discovery/sizes-$label.json")
  consumer[$label]=$(jq -r .consumer "$out/discovery/sizes-$label.json")
  relay_header[$label]=$(jq -r .relay_frame_header_bytes "$out/discovery/sizes-$label.json")
  stream=$(jq -r .stream "$out/discovery/sizes-$label.json")
  # The subject the check names for the injection.
  [[ "${subject[$label]}" == "notifications.agent.${sid[$label]}" ]] ||
    fail "the listener's agent subject of ${sid[$label]} is ${subject[$label]}, not notifications.agent.${sid[$label]}"
  [[ "${relay_header[$label]}" =~ ^[1-9][0-9]*$ && -n "${consumer[$label]}" && -n "$stream" ]] ||
    fail "relay-capture-sizes printed no stream, consumer or relay header bound: discovery/sizes-$label.json"
done
readonly stream
banner_sessions='{}'
for label in "${labels[@]}"; do
  banner_sessions=$(jq -c --arg label "$label" --arg sid "${sid[$label]}" --arg transcript "${transcript[$label]}" \
    --arg home "${home[$label]:-}" \
    '.[$label] = ({session: $sid, transcript: $transcript} + (if $home == "" then {} else {home: $home} end))' \
    <<<"$banner_sessions")
done
mset '["discovery","banner"]' "$(jq -nc --arg file serve.stdout --arg dispatch "$dispatch_url" \
  --argjson banner_sessions "$banner_sessions" --arg evidence "$banner_evidence" --argjson pid "$banner_pid" \
  --argjson sessions "$sessions_call" \
  '{file: $file, block: "between `== serve` and the serving line",
    fields: {dispatch_url: $dispatch, sessions: $banner_sessions, evidence: $evidence, harness_pid: $pid},
    checks: {
      selection: "the banner names each session of sessions.requested, each line once, with one transcript line each, and no line of another session",
      evidence: "equals the SESSION_DELIVERY_EVIDENCE_DIR this run gave (command.harness.env)",
      harness_pid: "its stop it with line names it, equal to harness.pid, the process this run started, and to the Claude Code restart line where cc runs",
      dispatch_url: "is http://127.0.0.1:<the port in discovery/ports/keep-dispatch.port>, which answered /healthz",
      sessions: "each requested id is a row of GET /v1/sessions with delivery consumer",
      pi_transcript: "a regular file under <evidence>/sessions/pi/sessions",
      cc_transcript: "the one file <CLAUDE_CONFIG_DIR>/projects/*/<cc session>.jsonl",
      cc_home: "CLAUDE_CONFIG_DIR is <evidence>/sessions/cc/config",
      codex_transcript: "a regular file under <CODEX_HOME>/sessions whose name holds the codex session id",
      codex_home: "CODEX_HOME is <evidence>/sessions/codex/codex-home"},
    sessions_read: $sessions}')"
for label in "${labels[@]}"; do
  mset "$(mpath clients "$label")" "$(jq -nc --arg sid "${sid[$label]}" --arg transcript "${transcript[$label]}" \
    --arg subject "${subject[$label]}" --arg consumer "${consumer[$label]}" --arg stream "$stream" \
    --argjson relay "${relay_header[$label]}" --arg sizes "discovery/sizes-$label.json" \
    '{session_id: $sid, transcript: $transcript, subject: $subject, consumer: $consumer, stream: $stream,
      relay_frame_header_bytes: $relay, sizes: $sizes,
      sizes_basis: "lib/relay-capture-sizes.go: bus.Stream, contracts.LegacyAgentSubject, bus.SessionConsumerName and bus.RelayFrameHeaderBytes of this checkout"}')"
done
note "listener shared $listener_url, Dispatch $dispatch_url, natsd $nats_url (monitor $nats_monitor), stream $stream"

readonly nats_argv=("$nats_bin" --server "$nats_url")
# natscli ARG...: the run's natscli on natsd's client port, under a home and configuration of the
# run's own.
natscli() { HOME="$out/natscli-home" XDG_CONFIG_HOME="$out/natscli-home/config" "${nats_argv[@]}" "$@"; }
# consumer_read LABEL NAME: `nats consumer info` of LABEL's session consumer, its JSON in
# LABEL/NAME.json and natscli's stderr in LABEL/NAME.stderr, read while the stack runs (a session
# that deregisters at the teardown takes its consumer with it).
consumer_read() {
  local -a args=(consumer info "$stream" "${consumer[$1]}" --json)
  natscli "${args[@]}" >"$out/$1/$2.json" 2>"$out/$1/$2.stderr" ||
    fail "nats consumer info $stream ${consumer[$1]} failed ($2): $(tail -n 3 "$out/$1/$2.stderr" | tr '\n' ' ')"
  jq -e --arg c "${consumer[$1]}" --arg s "$stream" '.name == $c and .stream_name == $s' "$out/$1/$2.json" >/dev/null ||
    fail "$1/$2.json is no consumer info of $stream ${consumer[$1]}"
  mset "$(mpath clients "$1" consumer_reads "$2")" "$(jq -nc --arg json "$1/$2.json" --arg err "$1/$2.stderr" \
    '{json: $json, stderr: $err, command: $ARGS.positional}' --args -- "${nats_argv[@]}" "${args[@]}")"
}
stored_seq="" stored_data_bytes="" stored_header_bytes=""
# stored_read LABEL NAME: the stream's last message on LABEL's agent subject (`nats stream get
# --last-for --json`), its JSON in LABEL/NAME.json, its headers decoded into LABEL/NAME.hdrs and
# its data into build/LABEL-NAME.data. Sets stored_seq, stored_data_bytes and stored_header_bytes.
stored_read() {
  local label=$1 name=$2
  local -a args=(stream get "$stream" --last-for "${subject[$1]}" --json)
  natscli "${args[@]}" >"$out/$label/$name.json" 2>"$out/$label/$name.stderr" ||
    fail "nats stream get --last-for ${subject[$label]} failed ($name): $(tail -n 3 "$out/$label/$name.stderr" | tr '\n' ' ')"
  jq -e --arg s "${subject[$label]}" '.subject == $s and (.seq | type) == "number"' "$out/$label/$name.json" >/dev/null ||
    fail "$label/$name.json is no stored message of ${subject[$label]}"
  stored_seq=$(jq -r .seq "$out/$label/$name.json")
  jq -rj '.data // ""' "$out/$label/$name.json" | base64 -d >"$out/build/$label-$name.data" ||
    fail "the data of $label/$name.json is not base64"
  jq -rj '.hdrs // ""' "$out/$label/$name.json" | base64 -d >"$out/$label/$name.hdrs" ||
    fail "the hdrs of $label/$name.json are not base64"
  stored_data_bytes=$(wc -c <"$out/build/$label-$name.data")
  stored_header_bytes=$(wc -c <"$out/$label/$name.hdrs")
  mset "$(mpath clients "$label" stored "$name")" "$(jq -nc --arg json "$label/$name.json" --arg err "$label/$name.stderr" \
    --arg hdrs "$label/$name.hdrs" --argjson seq "$stored_seq" --argjson data "$stored_data_bytes" \
    --argjson headers "$stored_header_bytes" --arg sha "$(sha256_of "$out/build/$label-$name.data")" \
    '{json: $json, stderr: $err, hdrs_decoded: $hdrs, seq: $seq, data_bytes: $data, data_sha256: $sha, header_bytes: $headers,
      command: $ARGS.positional}' --args -- "${nats_argv[@]}" "${args[@]}")"
}
# The run's first and last word on the stack: it is up whenever the run reads from it.
harness_up() {
  harness_alive || fail "envoy-session-delivery.sh --serve stopped during the capture: $(tail -n 8 "$out/serve.stdout" | tr '\n' ' ')"
}

# ---- the expected values ----------------------------------------------------------------------
# Fixed before anything is sent, from the check's own text and the inputs below, never from an
# answer: the reading of these captures is held to them. A sequence named here is the one read back
# from the stream for that client (clients.<label>.stored), and k is the count of band probes
# answered 2xx (clients.<label>.k), from curl's status alone.
if [[ "$role" == head ]]; then
  expected='{
    "role": "head",
    "basis": "the check'"'"'s pass rule: per session one notice, then the later message, each once and in that order; one notice WARN line; the ack floor past the injection; the probes end at a 413 naming the relay frame, and none reaches the session",
    "per_session_transcript": {
      "notice": {"records": 1, "summary": "a message too large to deliver: <clients.<label>.inject.event_id> on <clients.<label>.subject>, <constants.inject_bytes> bytes", "before": "later"},
      "later": {"records": 1, "text": "clients.<label>.later.text"},
      "calibration": {"records": 1, "first_line": "clients.<label>.calibration.first_line", "after": "later"},
      "probes": {"records": 0, "first_line": "clients.<label>.probe_first_line"}
    },
    "listener_shared_warn": {"msg": "session relay sent a notice in place of a message too large to relay; the session'"'"'s answer to the notice settles the message",
      "per_session": {"after-later": 1, "after-probes": 1}},
    "consumer": {"after-later": "ack_floor.stream_seq >= clients.<label>.stored.inject-stored.seq and >= clients.<label>.stored.later-stored.seq"},
    "probes": {"physical": {"status": 413, "names_relay_frame": false, "size": "probe.physical_bytes", "max_payload": "constants.max_payload"},
      "band": {"status": 413, "names_relay_frame": true, "message": "probe.data_bytes", "frame": "probe.relay_frame_bytes", "max_payload": "constants.max_payload"}}
  }'
else
  expected='{
    "role": "negative-control",
    "basis": "the check'"'"'s negative control (the listener and plugins of a commit before the fix): no notice, the later message once, main'"'"'s silent-acknowledgement WARN line, and probes that never reach a 413 naming a relay frame but stop at the first 200",
    "per_session_transcript": {
      "notice": {"records": 0},
      "later": {"records": 1, "text": "clients.<label>.later.text"},
      "calibration": {"records": 1, "first_line": "clients.<label>.calibration.first_line", "after": "later"},
      "probes": {"records": 0, "first_line": "clients.<label>.probe_first_line"}
    },
    "listener_shared_warn": {"msg": "session relay acknowledged a message too large to relay; the session does not receive it",
      "per_session": {"after-later": 1, "after-probes": "1 + clients.<label>.k.admitted_band_probes"}},
    "consumer": {"after-later": "ack_floor.stream_seq >= clients.<label>.stored.inject-stored.seq and >= clients.<label>.stored.later-stored.seq"},
    "probes": {"physical": {"status": 413, "names_relay_frame": false},
      "band": {"status": 200, "admitted": true, "counts_in": "k"}}
  }'
fi
# The records of each requested session's transcript the reading counts, each one message the
# session was shown; for Codex, the canonical record of each route the plugin delivers by.
transcript_records='{
  "pi": "envoy-message cards and user messages",
  "cc": "non-meta user messages and prompts queued mid-turn",
  "codex": "each event_msg item_completed UserMessage with an id, once per item id (route queue: codex queue), and each response_item developer message of content kind hooks.additional_context whose text opens with the plugin'"'"'s inbox header (route hook: the PostToolUse hook); each occurrence of a target counted at its record and offset; never a response_item user copy or an assistant record"
}'
mset '["expected"]' "$(jq -c --argjson records "$transcript_records" \
  '. + {transcript_records: ($records | with_entries(select(.key | IN($ARGS.positional[]))))}' \
  --args -- "${labels[@]}" <<<"$expected")"

# ---- the inputs -------------------------------------------------------------------------------
begin inputs
declare -A event_id=() later_text=()
for label in "${labels[@]}"; do
  event_id[$label]="rtl-${run}-${label}"
  ((${#event_id[$label]} <= msg_id_limit)) || fail "the event id ${event_id[$label]} is longer than $msg_id_limit characters"
  summary="relay capture oversized message ${event_id[$label]}"
  base=$(jq -nc --arg id "${event_id[$label]}" --arg topic "${subject[$label]}" --arg summary "$summary" \
    --argjson at "$(date +%s%3N)" \
    '{event_id: $id, source: "agent", source_event_id: $id, topic: $topic, dedupe_key: ("relay-too-large-sessions-" + $id),
      issued_at: $at, payload_summary: $summary, payload: "", trace_id: $id}')
  pad=$((inject_bytes - ${#base}))
  ((pad > 0)) || fail "the envelope around an empty payload is ${#base} bytes, past $inject_bytes"
  head -c "$pad" /dev/zero | tr '\0' a >"$out/build/pad-$label"
  jq -cj --rawfile payload "$out/build/pad-$label" '.payload = $payload' <<<"$base" >"$out/inputs/inject-$label.json"
  rm -f -- "$out/build/pad-$label"
  size=$(wc -c <"$out/inputs/inject-$label.json")
  ((size == inject_bytes)) || fail "inputs/inject-$label.json is $size bytes, not $inject_bytes"
  later_text[$label]="relay capture later message ${run}-${label}"
  jq -jnc --arg s "${sid[$label]}" --arg m "${later_text[$label]}" '{target_session: $s, message: $m}' \
    >"$out/inputs/later-$label.request.json"
  mset "$(mpath clients "$label" inject)" "$(jq -nc --arg file "inputs/inject-$label.json" --argjson bytes "$size" \
    --arg sha "$(sha256_of "$out/inputs/inject-$label.json")" --arg id "${event_id[$label]}" --arg summary "$summary" \
    --arg topic "${subject[$label]}" --argjson pad "$pad" \
    '{file: $file, bytes: $bytes, sha256: $sha, event_id: $id, nats_msg_id: $id, summary: $summary, topic: $topic, source: "agent",
      payload: {letters: $pad, letter: "a"}}')"
  mset "$(mpath clients "$label" later)" "$(jq -nc --arg file "inputs/later-$label.request.json" --arg text "${later_text[$label]}" \
    --arg sha "$(sha256_of "$out/inputs/later-$label.request.json")" \
    '{request: $file, request_sha256: $sha, text: $text, route: "POST /v1/messages/send", expected_status: 200}')"
done
note "inputs written: an envelope of $inject_bytes bytes and a later message for each session"

# ---- steps 1 and 2 ----------------------------------------------------------------------------
begin "inject and later"
declare -A settle_seq=()
for label in "${labels[@]}"; do
  harness_up
  consumer_read "$label" consumer-before
  pub_args=(pub --jetstream --force-stdin -H "Nats-Msg-Id:${event_id[$label]}" "${subject[$label]}")
  mset "$(mpath clients "$label" inject command)" "$(jq -nc --arg stdin "inputs/inject-$label.json" \
    --arg stdout "$label/stored-publish.stdout" --arg stderr "$label/stored-publish.stderr" \
    '{argv: $ARGS.positional, stdin: $stdin, stdout: $stdout, stderr: $stderr}' \
    --args -- "${nats_argv[@]}" "${pub_args[@]}")"
  pub_status=0
  natscli "${pub_args[@]}" <"$out/inputs/inject-$label.json" >"$out/$label/stored-publish.stdout" \
    2>"$out/$label/stored-publish.stderr" || pub_status=$?
  mset "$(mpath clients "$label" inject publish)" "$(jq -nc --arg out "$label/stored-publish.stdout" \
    --arg err "$label/stored-publish.stderr" --argjson status "$pub_status" '{stdout: $out, stderr: $err, exit_status: $status}')"
  ((pub_status == 0)) ||
    fail "nats pub --jetstream exited $pub_status for $label: $(tail -n 3 "$out/$label/stored-publish.stderr" | tr '\n' ' ')"
  stored_read "$label" inject-stored
  cmp -s "$out/build/$label-inject-stored.data" "$out/inputs/inject-$label.json" ||
    fail "the stream's last message on ${subject[$label]} is $stored_data_bytes bytes that are not inputs/inject-$label.json"
  grep -qxF -- "Nats-Msg-Id: ${event_id[$label]}"$'\r' "$out/$label/inject-stored.hdrs" ||
    fail "the stream's copy of the injection carries no Nats-Msg-Id ${event_id[$label]} in its hdrs ($label/inject-stored.hdrs)"
  rm -f -- "$out/build/$label-inject-stored.data"
  mset "$(mpath clients "$label" inject stored_check)" '{"data_equals_input": true, "nats_msg_id_in_hdrs": true}'
  note "$label: stored the envelope of ${event_id[$label]} at stream sequence $stored_seq"
  settle_seq[$label]=$stored_seq

  http_call "$label/later-send" "$listener_url/v1/messages/send" "$out/inputs/later-$label.request.json"
  mset "$(mpath clients "$label" later send)" "$http_record"
  if [[ "$http_status" == 2?? ]]; then
    stored_read "$label" later-stored
    jq -e --arg t "${later_text[$label]}" '.payload_summary == $t and ((.payload // "") == "")' \
      "$out/build/$label-later-stored.data" >/dev/null ||
      fail "the stream's last message on ${subject[$label]} after the later send is not the later message"
    mset "$(mpath clients "$label" later delivered)" "$(jq -c --argjson seq "$stored_seq" \
      '{event_id, topic, payload_summary, stream_seq: $seq, read_from: "the stream'"'"'s copy (stored.later-stored)"}' \
      "$out/build/$label-later-stored.data")"
    rm -f -- "$out/build/$label-later-stored.data"
    settle_seq[$label]=$stored_seq
  else
    mset "$(mpath clients "$label" later delivered)" "$(jq -nc --arg s "$http_status" '{answered: $s, stored: "not read: the send was answered other than 2xx"}')"
  fi
  note "$label: the later send was answered $http_status"
done

# settle PHASE: up to settle_s per session for its consumer to hold nothing pending or
# unacknowledged with its ack floor at settle_seq[label] or past it, then hold_s more. A consumer
# that does not settle is recorded so and the capture goes on: the wait orders the run, it judges
# nothing.
settle() {
  local phase=$1 label began deadline settled info
  for label in "${labels[@]}"; do
    began=$SECONDS
    deadline=$((SECONDS + settle_s))
    settled=false
    while :; do
      if info=$(natscli consumer info "$stream" "${consumer[$label]}" --json 2>/dev/null) &&
        jq -e --argjson seq "${settle_seq[$label]}" \
          '.ack_floor.stream_seq >= $seq and .num_pending == 0 and .num_ack_pending == 0' <<<"$info" >/dev/null; then
        settled=true
        break
      fi
      ((SECONDS < deadline)) || break
      sleep 2
    done
    mset "$(mpath clients "$label" settle "$phase")" "$(jq -nc --argjson seq "${settle_seq[$label]}" --argjson settled "$settled" \
      --argjson waited "$((SECONDS - began))" --argjson hold "$hold_s" \
      '{until: "ack_floor.stream_seq >= seq and num_pending == 0 and num_ack_pending == 0", seq: $seq, settled: $settled,
        waited_s: $waited, then_held_s: $hold}')"
    note "$label: consumer ${consumer[$label]} settled=$settled at sequence ${settle_seq[$label]} after $((SECONDS - began))s"
  done
  sleep "$hold_s"
}
# keep PHASE: listener shared's log, and each requested session's transcript and consumer, as they
# are now.
keep() {
  local phase=$1 label lines
  harness_up
  cp -- "$stack/logs/listener-shared.log" "$out/snapshots/listener-shared.$phase.log" ||
    fail "the harness has no logs/listener-shared.log"
  lines=$(wc -l <"$out/snapshots/listener-shared.$phase.log")
  mset "$(mpath snapshots listener_shared "$phase")" "$(jq -nc --arg file "snapshots/listener-shared.$phase.log" \
    --argjson lines "$lines" '{file: $file, lines: $lines, read_from: "stack/logs/listener-shared.log"}')"
  for label in "${labels[@]}"; do
    cp -- "${transcript[$label]}" "$out/snapshots/$label.$phase.jsonl" || fail "the $label transcript ${transcript[$label]} is gone"
    lines=$(wc -l <"$out/snapshots/$label.$phase.jsonl")
    mset "$(mpath snapshots transcripts "$label" "$phase")" "$(jq -nc --arg file "snapshots/$label.$phase.jsonl" \
      --argjson lines "$lines" --arg from "${transcript[$label]}" '{file: $file, lines: $lines, read_from: $from}')"
    consumer_read "$label" "consumer-$phase"
  done
}
settle after-later
keep after-later

# ---- step 3 -----------------------------------------------------------------------------------
# The words a relay-room 413's body holds, and a physical 413's does not: the live proof's stop.
readonly relay_frame_words='which reaches a session in a relay frame of'
# lay_probe: LABEL's probe probe_index, laid down from the calibration's sizes alone: an envelope of
# M + 1 bytes less ladder_step for each probe before it, its text the probe line, a newline and
# letters, written with its request under inputs/ and its record appended to probes. Sets data,
# and probe_class (band once its envelope and headers are within M).
lay_probe() {
  local letters name probe_expected
  data=$((max_payload + 1 - probe_index * ladder_step))
  letters=$((data - overhead - ${#probe_line} - 1))
  ((letters >= 1)) || fail "a probe of $data bytes leaves no room for letters beside an overhead of $overhead"
  probe_class=physical
  ((data + header_bytes > max_payload)) || probe_class=band
  name=$(printf 'probe-%s-%02d' "$label" "$probe_index")
  {
    printf '%s\n' "$probe_line"
    head -c "$letters" /dev/zero | tr '\0' m
  } >"$out/inputs/$name.txt"
  jq -jnc --arg s "${sid[$label]}" --rawfile m "$out/inputs/$name.txt" '{target_session: $s, message: $m}' \
    >"$out/inputs/$name.request.json"
  probe_texts+=("$out/inputs/$name.txt")
  if [[ "$role" == head ]]; then
    if [[ "$probe_class" == physical ]]; then
      probe_expected=$(jq -nc --argjson size "$((data + header_bytes))" --argjson m "$max_payload" \
        '{status: 413, names_relay_frame: false, size: $size, max_payload: $m}')
    else
      probe_expected=$(jq -nc --argjson data "$data" --argjson frame "$((data + relay_header[$label]))" --argjson m "$max_payload" \
        '{status: 413, names_relay_frame: true, message: $data, frame: $frame, max_payload: $m}')
    fi
  elif [[ "$probe_class" == physical ]]; then
    probe_expected='{"status": 413, "names_relay_frame": false}'
  else
    probe_expected='{"status": 200, "admitted": true, "counts_in": "k"}'
  fi
  probes=$(jq -c --argjson index "$probe_index" --arg text "inputs/$name.txt" --arg request "inputs/$name.request.json" \
    --arg sha "$(sha256_of "$out/inputs/$name.request.json")" --argjson request_bytes "$(wc -c <"$out/inputs/$name.request.json")" \
    --argjson text_bytes "$(wc -c <"$out/inputs/$name.txt")" --argjson letters "$letters" --argjson data "$data" \
    --argjson physical "$((data + header_bytes))" --argjson frame "$((data + relay_header[$label]))" --arg class "$probe_class" \
    --argjson expected "$probe_expected" --arg answer "$label/probe-$(printf '%02d' "$probe_index")" \
    '. + [{index: $index, text: $text, text_bytes: $text_bytes, letters: $letters, request: $request, request_sha256: $sha,
      request_bytes: $request_bytes, data_bytes: $data, physical_bytes: $physical, relay_frame_bytes: $frame, class: $class,
      expected: $expected, answer_prefix: $answer}]' <<<"$probes")
}
# probe_builder_sizes: the builder's own envelope size of each laid-down probe text (the sizes
# helper), beside its data_bytes, in probes.
probe_builder_sizes() {
  "$sizes_bin" "${sid[$label]}" "${probe_texts[@]}" >"$out/$label/probe-sizes.json" 2>"$out/$label/probe-sizes.err" ||
    fail "relay-capture-sizes failed on the probes: $(tr '\n' ' ' <"$out/$label/probe-sizes.err")"
  probes=$(jq -c --slurpfile sizes "$out/$label/probe-sizes.json" \
    '[.[] as $p | $p + {builder_envelope_bytes: $sizes[0].messages[$p.index].envelope_bytes}
      | .builder_agrees = (.builder_envelope_bytes == .data_bytes)]' <<<"$probes")
}
# send_probe: LABEL's probe probe_index sent to listener shared, its answer kept raw, in the
# manifest and in probes; a band probe answered 2xx counts in admitted.
send_probe() {
  local name
  name=$(printf 'probe-%02d' "$probe_index")
  http_call "$label/$name" "$listener_url/v1/messages/send" "$out/inputs/probe-$label-$(printf '%02d' "$probe_index").request.json"
  mset "$(jq -nc --arg label "$label" --argjson i "$probe_index" '["clients", $label, "probes", $i, "answer"]')" "$http_record"
  probes=$(jq -c --argjson i "$probe_index" --argjson answer "$http_record" '.[$i].answer = $answer' <<<"$probes")
  if [[ "$http_status" == 2?? && "$(jq -r --argjson i "$probe_index" '.[$i].class' <<<"$probes")" == band ]]; then
    admitted=$((admitted + 1))
  fi
  note "$label: probe $probe_index ($(jq -r --argjson i "$probe_index" '.[$i].data_bytes' <<<"$probes") bytes) answered $http_status"
}
begin probes
declare -A k_planned=()
for label in "${labels[@]}"; do
  harness_up
  # The calibration and the probes share a first line of one length, and each is that line, a
  # newline and letters, so the route builds one envelope shape for all of them (summary the first
  # line, payload the whole text), and the summaries alone tell a probe from the calibration.
  calibration_line="relay capture calib ${run}-${label}"
  probe_line="relay capture probe ${run}-${label}"
  ((${#calibration_line} == ${#probe_line})) || fail "the calibration and probe first lines differ in length"
  calibration_text="$out/inputs/calibration-$label.txt"
  {
    printf '%s\n' "$calibration_line"
    head -c "$calibration_letters" /dev/zero | tr '\0' m
  } >"$calibration_text"
  jq -jnc --arg s "${sid[$label]}" --rawfile m "$calibration_text" '{target_session: $s, message: $m}' \
    >"$out/inputs/calibration-$label.request.json"
  calibration_bytes=$(wc -c <"$calibration_text")
  mset "$(mpath clients "$label" calibration)" "$(jq -nc --arg text "inputs/calibration-$label.txt" \
    --arg request "inputs/calibration-$label.request.json" --arg line "$calibration_line" --argjson bytes "$calibration_bytes" \
    --arg sha "$(sha256_of "$out/inputs/calibration-$label.request.json")" \
    '{text: $text, request: $request, request_sha256: $sha, first_line: $line, text_bytes: $bytes, route: "POST /v1/messages/send",
      expected_status: 200, reaches_session: "once, after the later message"}')"
  mset "$(mpath clients "$label" probe_first_line)" "$(jq -nc --arg v "$probe_line" '$v')"
  http_call "$label/calibration-send" "$listener_url/v1/messages/send" "$out/inputs/calibration-$label.request.json"
  mset "$(mpath clients "$label" calibration send)" "$http_record"
  [[ "$http_status" == 2?? ]] ||
    fail "the calibration send of $label was answered $http_status, so no probe size can be read from its stored copy"
  stored_read "$label" calibration-stored
  jq -e --rawfile t "$calibration_text" --arg line "$calibration_line" '.payload == $t and .payload_summary == $line' \
    "$out/build/$label-calibration-stored.data" >/dev/null ||
    fail "the stream's last message on ${subject[$label]} after the calibration send is not the calibration"
  grep -qF -- 'Nats-Msg-Id: ' "$out/$label/calibration-stored.hdrs" ||
    fail "the calibration's stored copy carries no Nats-Msg-Id in its hdrs, so its headers' bytes are not the route's"
  rm -f -- "$out/build/$label-calibration-stored.data"
  calibration_seq=$stored_seq
  overhead=$((stored_data_bytes - calibration_bytes))
  header_bytes=$stored_header_bytes
  physical_room=$((max_payload - header_bytes))
  relay_room=$((max_payload - relay_header[$label]))
  "$sizes_bin" "${sid[$label]}" "$calibration_text" >"$out/$label/calibration-sizes.json" 2>"$out/$label/calibration-sizes.err" ||
    fail "relay-capture-sizes failed on the calibration: $(tr '\n' ' ' <"$out/$label/calibration-sizes.err")"
  builder_bytes=$(jq -r '.messages[0].envelope_bytes' "$out/$label/calibration-sizes.json")
  mset "$(mpath clients "$label" calibration sizes)" "$(jq -nc --argjson data "$stored_data_bytes" --argjson headers "$header_bytes" \
    --argjson overhead "$overhead" --argjson builder "$builder_bytes" --argjson physical "$physical_room" \
    --argjson relay "$relay_room" --argjson seq "$calibration_seq" --arg bf "$label/calibration-sizes.json" \
    '{stored_seq: $seq, stored_data_bytes: $data, stored_header_bytes: $headers, overhead: $overhead,
      overhead_basis: "stored_data_bytes - calibration text bytes, the stored copy read back (stored.calibration-stored)",
      physical_room: $physical, physical_room_basis: "constants.max_payload - stored_header_bytes",
      relay_room_at_head_bound: $relay, relay_room_basis: "constants.max_payload - relay_frame_header_bytes (bus.RelayFrameHeaderBytes)",
      builder_envelope_bytes: $builder, builder_file: $bf,
      builder_agrees: ($builder == $data)}')"

  probe_texts=()
  probes='[]'
  probe_index=0
  admitted=0
  if [[ "$mode" == capture-fixtures ]]; then
    # The probes, laid down from those numbers alone before the first is sent: M + 1 bytes of
    # envelope, then ladder_step fewer each, down to the first whose envelope and headers are within
    # M, which lies in the relay band; each text is the probe line, a newline and letters.
    while :; do
      lay_probe
      [[ "$probe_class" == band ]] && break
      probe_index=$((probe_index + 1))
    done
    ((data > relay_room)) ||
      fail "the band probe of $data bytes is within the head's relay room of $relay_room bytes: it would reach the session"
    probe_builder_sizes
    plan_ends="at the first probe whose data_bytes + calibration header bytes are within max_payload (class band), inclusive"
    plan_laid="from calibration.sizes before the first probe was sent"
  else
    # The live proof's step 3: each probe laid down as above just before it is sent, from M + 1
    # bytes of envelope down ladder_step at a time, until the first answer that is not 413 or the
    # first 413 whose body names a relay frame, after which no shorter text is sent. A ladder that
    # reaches the head's relay room with neither stops there: the judge fails it.
    stop=""
    while [[ -z "$stop" ]]; do
      lay_probe
      mset "$(mpath clients "$label" probes)" "$probes"
      send_probe
      if [[ "$http_status" != 413 ]]; then
        stop="the first answer that is not 413 ($http_status)"
      elif grep -qF -- "$relay_frame_words" "$out/$label/$(printf 'probe-%02d' "$probe_index").body"; then
        stop="the first 413 whose body names a relay frame"
      elif ((data <= relay_room)); then
        stop="the head's relay room of $relay_room bytes, with no 413 naming a relay frame"
      fi
      probe_index=$((probe_index + 1))
    done
    probe_builder_sizes
    plan_ends="c-real-sessions' stop rule: at $stop, inclusive"
    plan_laid="each from calibration.sizes before it was sent"
  fi
  k_planned[$label]=$(jq '[.[] | select(.class == "band")] | length' <<<"$probes")
  mset "$(mpath clients "$label" probes)" "$probes"
  mset "$(mpath clients "$label" probe_plan)" "$(jq -nc --argjson step "$ladder_step" --argjson first "$((max_payload + 1))" \
    --arg bs "$label/probe-sizes.json" --arg ends "$plan_ends" --arg laid "$plan_laid" \
    '{first_data_bytes: $first, step: $step, ends: $ends, laid_down: $laid, builder_sizes: $bs}')"
  if [[ "$mode" == capture-fixtures ]]; then
    note "$label: ${k_planned[$label]} band probe of $data bytes after $probe_index physical ones (overhead $overhead, headers $header_bytes)"
    probe_count=$(jq length <<<"$probes")
    for ((probe_index = 0; probe_index < probe_count; probe_index++)); do
      send_probe
    done
  else
    note "$label: $probe_index probes, the last of $data bytes, stopped at $stop (overhead $overhead, headers $header_bytes)"
  fi
  mset "$(mpath clients "$label" k)" "$(jq -nc --argjson planned "${k_planned[$label]}" --argjson admitted "$admitted" \
    '{planned_band_probes: $planned, admitted_band_probes: $admitted,
      provenance: "planned: the probes of class band in the plan; admitted: those whose curl %{http_code} (probe-NN.status) is 2xx"}')"
  stored_read "$label" last-stored-after-probes
  rm -f -- "$out/build/$label-last-stored-after-probes.data"
  settle_seq[$label]=$stored_seq
done
settle after-probes
keep after-probes
http_call snapshots/sessions-after-probes "$listener_url/v1/sessions"
mset '["snapshots","sessions_after_probes"]' "$http_record"

# ---- the teardown -----------------------------------------------------------------------------
begin teardown
harness_up
stop_harness
# The inventory is written to a file and read into the manifest from there: its text holds single
# quotes, which not every bash parses inside "$( … )", and the start scan
# (lib/start-settings.test.ts) refuses a function whose arguments carry a here-document's text.
formats=$manifest.formats
cat >"$formats" <<'EOF'
[
  {"format": "envoy-session-delivery.sh --serve banner", "raw": ["serve.stdout"], "read_here": ["the lines starting with the harness's labels between `== serve` and the serving line"], "independent": "discovery.banner.checks"},
  {"format": "held-port.py port file", "raw": ["discovery/ports/keep-listener-shared.port", "discovery/ports/keep-dispatch.port"], "read_here": ["the one line, waited for with read_port_file"], "independent": "discovery.ports[]: the listening socket's holders, the keeper's --port-file, /healthz"},
  {"format": "natsd log", "raw": ["discovery/natsd.log"], "read_here": ["the client and monitor HOST:PORT lines (report_address)"], "independent": "discovery.natsd: both exact loopback IPv4 sockets' one holder and its command line, /healthz, /varz"},
  {"format": "kernel socket table and holders", "raw": ["discovery/proc-net-tcp.txt"], "read_here": ["listening_holders PORT [HOST] (lib/rig.sh), and /proc/<pid>/cmdline"], "independent": "the port files' ports and natsd's logged addresses"},
  {"format": "listener and Dispatch /healthz, natsd /healthz and /varz", "raw": ["discovery/*-healthz.*", "discovery/natsd-varz.*"], "read_here": [".status", ".ok and .nats", ".max_payload and .port"], "independent": "constants.max_payload and natsd's logged client port"},
  {"format": "GET /v1/sessions", "raw": ["discovery/sessions.*", "snapshots/sessions-after-probes.*"], "read_here": [".[].session_id and .delivery"], "independent": "the banner's session ids"},
  {"format": "relay-capture-sizes output", "raw": ["discovery/sizes-<label>.json", "<label>/calibration-sizes.json", "<label>/probe-sizes.json"], "read_here": [".stream", ".subject", ".consumer", ".relay_frame_header_bytes", ".messages[].envelope_bytes"], "independent": "the subject the check names; the calibration's stored copy"},
  {"format": "nats stream get --json", "raw": ["<label>/inject-stored.json", "<label>/later-stored.json", "<label>/calibration-stored.json", "<label>/last-stored-after-probes.json"], "read_here": [".subject", ".seq", ".data (base64)", ".hdrs (base64)"], "independent": "the inputs' bytes and Nats-Msg-Id, the later and calibration texts"},
  {"format": "nats consumer info --json", "raw": ["<label>/consumer-before.json", "<label>/consumer-after-later.json", "<label>/consumer-after-probes.json"], "read_here": [".name and .stream_name; while waiting, .ack_floor.stream_seq, .num_pending and .num_ack_pending"], "independent": "the helper's consumer and stream, the stream's sequences"},
  {"format": "curl %{http_code}", "raw": ["<label>/*.status"], "read_here": ["the three digits"], "independent": "the answer's own status line in <name>.headers, which this run does not read"},
  {"format": "nats pub --jetstream stdout and stderr", "raw": ["<label>/stored-publish.stdout", "<label>/stored-publish.stderr"], "read_here": [], "independent": "clients.<label>.stored.inject-stored (stream, seq)"},
  {"format": "POST /v1/messages/send answers (later, calibration, probes)", "raw": ["<label>/later-send.*", "<label>/calibration-send.*", "<label>/probe-NN.*"], "read_here": [], "independent": "expected, clients.<label>.later.delivered, clients.<label>.probes[]"},
  {"format": "Oh My Pi and Claude Code transcripts, and the Codex rollout", "raw": ["snapshots/<label>.<phase>.jsonl", "the banner's transcript paths under stack/"], "read_here": [], "independent": "expected.per_session_transcript, expected.transcript_records"},
  {"format": "listener shared log", "raw": ["snapshots/listener-shared.<phase>.log", "stack/logs/listener-shared.log"], "read_here": ["its line count (wc -l) at each phase"], "independent": "expected.listener_shared_warn, clients.<label>.k"}
]
EOF
if [[ "$mode" == live ]]; then
  jq -c --arg words "$relay_frame_words" \
    '. + [{format: "POST /v1/messages/send probe answers, live proof", raw: ["<label>/probe-NN.*"],
      read_here: ["curl %{http_code}", ("whether the body holds the words: " + $words)],
      independent: "verdict.json: the judge reads every answer again, against the probe sizes"}]' "$formats" >"$formats.live" ||
    fail "jq could not add the live proof's format to the inventory in $formats"
  mv -f -- "$formats.live" "$formats"
fi
jq --slurpfile formats "$formats" 'setpath(["formats"]; $formats[0])' "$manifest" >"$manifest.tmp" ||
  fail "jq could not write the inventory $formats into the manifest"
mv -f -- "$manifest.tmp" "$manifest"
rm -f -- "$formats"
mset '["complete"]' true
if [[ "$mode" == capture-fixtures ]]; then
  note "capture complete: every answer of the batch is kept, and nothing was judged"
  exit 0
fi

# ---- the verdict ------------------------------------------------------------------------------
# The judge reads what the run kept, writes verdict.json, and its status is the run's.
begin judge
judged=0
bun "$repo_root/scripts/e2e/lib/relay-too-large-parser.ts" --judge "$out" || judged=$?
[[ -f "$out/verdict.json" ]] || fail "the judge wrote no verdict.json (status $judged)"
mset '["verdict"]' "$(jq -c . "$out/verdict.json")"
exit "$judged"
