#!/usr/bin/env bash
# controller-scratch.sh runs the check c-controller-scratch, which the acceptance check
# a-controller-scratch runs at its head, and its four negative controls:
#
#   bash scripts/e2e/controller-scratch.sh [--real-slack]        # the check
#   bash scripts/e2e/controller-scratch.sh --control reread-off  # the re-read off
#   bash scripts/e2e/controller-scratch.sh --control filter-off  # the inbound filter's drop off
#   bash scripts/e2e/controller-scratch.sh --control agent-drop  # a filter that drops source agent
#   bash scripts/e2e/controller-scratch.sh --control no-record   # a request kept in the conversation
#
# The daemon launches the project's controller (`controller: daemon`, `role_profile: rebuilt`) on
# the rig (packages/daemon/internal/daemon/RIG.md, lib/live-rig.sh): the whole daemon through `run`,
# a real Oh My Pi under the real `legion worker-shim` with this checkout's plugins, the listener
# production pins, NATS with production's grants, PostgreSQL (LEGION_TEST_PG_DSN) and a scratch
# Dispatch. The driver is TestTheDaemonLaunchedControllerKeepsItsRequestsAndHearsOnlyWakesLive
# (packages/daemon/internal/daemon/controller_scratch_live_test.go), whose header says what each
# step drives and reads. The daemon's alert route publishes to the scratch Pub/Sub this script
# starts (controller-scratch/pubsubfake), whose push reaches the scratch alert sink it starts
# (controller-scratch/sink.mjs: the deployment repository's alert sink module, fetched from that
# repository's main at the run, over a scratch claim store). The sink posts to Slack only with
# --real-slack, as the Legion bot, to the private scratch channel CONTROLLER_SCRATCH_SLACK_CHANNEL
# names alone, at most once a run; without it, to the deployment repository's own Slack double.
# After the driver the script reads the post back.
#
# Each run exits 0 only when its expectation holds, and non-zero otherwise:
#   the check    every step of the driver passes, and the sink posted the alert once, a post the
#                channel (or the double) reads back naming the alert;
#   a control    the driver fails at the assertion the control's part serves, the line below:
#     reread-off  FAIL the-first-request-after-a-compaction at open-records-after-compaction
#     filter-off  FAIL the-four-inbound-messages at peer-stopped
#     agent-drop  FAIL the-four-inbound-messages at wake-reaches
#     no-record   FAIL a-person-sends-three-requests-and-the-controller-closes-two at record-open-after-requests
# reread-off, filter-off and agent-drop run from a scratch copy of the checkout whose plugin carries
# one mutation (controller-scratch/mutate.mjs says what each changes); no-record is the driver's own
# (the controller makes the open request no record). A control never posts to Slack.
#
# Inputs: LEGION_TEST_PG_DSN and LEGION_OMP_PATH, as lib/live-rig.sh reads them;
# CONTROLLER_SCRATCH_SINK_REPO, required, the deployment repository (<owner>/<repo>) whose alert sink
# the run serves, and gh with read access to it; with --real-slack, CONTROLLER_SCRATCH_SLACK_CHANNEL,
# the Slack id of the private scratch channel the sink may post to, and
# CONTROLLER_SCRATCH_SLACK_CHANNEL_NAME, its name, both required, and agent-secrets, which gives the
# sink LEGION_SLACK_BOT_TOKEN. CONTROLLER_SCRATCH_EVIDENCE_DIR, optional, is the evidence directory
# (a fresh one under TMPDIR by default).
# CONTROLLER_SCRATCH_PREBUILT, optional, is a directory a build Job filled from this same checkout
# (driver, legion, dispatch, envoy-listener, grants.json, pubsubfake), for a box whose rules keep it
# from building the daemon (an issue pod): the run then builds nothing in Go.
# CONTROLLER_SCRATCH_CALL_BOUND_MS is the controller's tool-call bound, 20000 by default: under the
# minute after which Oh My Pi backgrounds a plain shell call itself.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
export LEGION_E2E_REPO_ROOT="$root"
here=$root/scripts/e2e/controller-scratch

arm=check slack=fake
while [ $# -gt 0 ]; do
  case $1 in
    --real-slack) slack=real; shift ;;
    --control)
      case "${2:-}" in
        reread-off | filter-off | agent-drop | no-record) arm=$2 ;;
        *)
          echo "FAIL setup: --control takes reread-off, filter-off, agent-drop or no-record, not '${2:-}'" >&2
          exit 2
          ;;
      esac
      shift 2
      ;;
    *)
      echo "FAIL setup: unknown argument '$1': this script takes --real-slack, or --control <name>" >&2
      exit 2
      ;;
  esac
done
if [ "$slack" = real ] && [ "$arm" != check ]; then
  echo "FAIL setup: a control posts to no Slack; --real-slack goes with the check alone" >&2
  exit 2
fi
# The Slack channel the sink may post to: with --real-slack, the private scratch channel the two
# inputs name by its Slack id and its name; with the double, placeholders that name none.
channel=CFAKESCRATCH channel_name=scratch-alerts
if [ "$slack" = real ]; then
  channel=${CONTROLLER_SCRATCH_SLACK_CHANNEL:-}
  [[ $channel =~ ^[CG][A-Z0-9]+$ ]] || {
    echo "FAIL setup: CONTROLLER_SCRATCH_SLACK_CHANNEL is ${channel:-unset}; --real-slack posts to the private scratch channel it names, by its Slack channel id (C…)" >&2
    exit 2
  }
  channel_name=${CONTROLLER_SCRATCH_SLACK_CHANNEL_NAME:-}
  [ -n "$channel_name" ] || {
    echo "FAIL setup: CONTROLLER_SCRATCH_SLACK_CHANNEL_NAME is unset; set it to the name of the private scratch channel CONTROLLER_SCRATCH_SLACK_CHANNEL identifies" >&2
    exit 2
  }
fi
declare -A expected=(
  [reread-off]='FAIL the-first-request-after-a-compaction at open-records-after-compaction'
  [filter-off]='FAIL the-four-inbound-messages at peer-stopped'
  [agent-drop]='FAIL the-four-inbound-messages at wake-reaches'
  [no-record]='FAIL a-person-sends-three-requests-and-the-controller-closes-two at record-open-after-requests'
)
bound=${CONTROLLER_SCRATCH_CALL_BOUND_MS:-20000}
[[ $bound =~ ^[1-9][0-9]*$ ]] || {
  echo "FAIL setup: CONTROLLER_SCRATCH_CALL_BOUND_MS is '$bound', which is no whole number of milliseconds" >&2
  exit 2
}
sink_repo=${CONTROLLER_SCRATCH_SINK_REPO:-}
[[ $sink_repo =~ ^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$ ]] || {
  echo "FAIL setup: CONTROLLER_SCRATCH_SINK_REPO is ${sink_repo:-unset}; set it to the deployment repository whose alert sink the run serves, as <owner>/<repo>" >&2
  exit 2
}
prebuilt=${CONTROLLER_SCRATCH_PREBUILT:-}
if [ -n "$prebuilt" ]; then
  for name in driver legion dispatch envoy-listener grants.json pubsubfake; do
    [ -s "$prebuilt/$name" ] || {
      echo "FAIL setup: CONTROLLER_SCRATCH_PREBUILT names $prebuilt, which holds no $name" >&2
      exit 2
    }
  done
fi
evidence=${CONTROLLER_SCRATCH_EVIDENCE_DIR:-$(mktemp -d "${TMPDIR:-/tmp}/controller-scratch-$arm-evidence.XXXXXXXX")}
mkdir -p "$evidence"
kit=$(mktemp -d "${TMPDIR:-/tmp}/controller-scratch-kit.XXXXXXXX")
started_at=$(date +%s)
sink_pid='' fake_pid='' broker_pid='' copy=''

finish() {
  local status=$?
  for pid in $fake_pid $sink_pid $broker_pid; do
    kill "$pid" 2>/dev/null || true
  done
  for pid in $fake_pid $sink_pid $broker_pid; do
    for _ in 1 2 3 4 5 6 7 8 9 10; do
      kill -0 "$pid" 2>/dev/null || break
      sleep 0.5
    done
    kill -9 "$pid" 2>/dev/null || true
  done
  [ -z "$copy" ] || git -C "$root" worktree remove --force "$copy" >/dev/null 2>&1 || true
  rm -rf "$kit"
  exit "$status"
}
trap finish EXIT

say() { echo "controller-scratch[$arm]: $*" | tee -a "$evidence/run.log"; }
die() {
  say "FAIL $1"
  exit "${2:-1}"
}

say "evidence $evidence; head $(git -C "$root" rev-parse HEAD 2>/dev/null || echo unknown); Slack $slack; tool-call bound ${bound} ms; prebuilt ${prebuilt:-none}"
# shellcheck source-path=SCRIPTDIR source=lib/controller-rig.sh
. "$root/scripts/e2e/lib/controller-rig.sh"
controller_rig_omp_binary

# The sink: the deployment repository's alertsink.go, extract.mjs and fakes.mjs at main's head now.
sink_ref=$(gh api "repos/$sink_repo/commits/main" --jq .sha) || die "could not read the main of the deployment repository (CONTROLLER_SCRATCH_SINK_REPO)"
mkdir -p "$kit/sink/envoy-cluster/testdata/alertsink"
for file in envoy-cluster/alertsink.go envoy-cluster/testdata/alertsink/extract.mjs envoy-cluster/testdata/alertsink/fakes.mjs; do
  gh api "repos/$sink_repo/contents/$file?ref=$sink_ref" -H "Accept: application/vnd.github.raw" >"$kit/sink/$file" ||
    die "could not fetch $file at the deployment repository's $sink_ref"
done
node "$kit/sink/envoy-cluster/testdata/alertsink/extract.mjs" >"$kit/sink/alert.mjs" || die "could not extract the sink's module"
printf 'deployment repository %s\nmodule sha256 %s\n' "$sink_ref" "$(sha256sum "$kit/sink/alert.mjs" | cut -d' ' -f1)" >"$evidence/sink-source.txt"
say "the sink is the deployment repository's alertSinkJS at $sink_ref ($(wc -c <"$kit/sink/alert.mjs") bytes)"

: >"$evidence/sink.jsonl"
sink_env=(CONTROLLER_SCRATCH_SLACK_CHANNEL="$channel" CONTROLLER_SCRATCH_SLACK_CHANNEL_NAME="$channel_name"
  SINK_LOG="$evidence/sink.jsonl" SINK_READY="$kit/sink-ready.json" SINK_SLACK=$slack SINK_POSTS=1
  SINK_FAKES="$kit/sink/envoy-cluster/testdata/alertsink/fakes.mjs" SINK_MODULE="$kit/sink/alert.mjs")
if [ "$slack" = real ]; then
  env "${sink_env[@]}" agent-secrets --wait 120s \
    --reason "a-controller-scratch: the scratch alert sink posts this run's one synthetic Legion alert to the private scratch channel $channel, one post per run, which the run's issue authorizes" \
    LEGION_SLACK_BOT_TOKEN -- node "$here/sink.mjs" >>"$evidence/sink.out" 2>&1 &
  broker_pid=$!
else
  env "${sink_env[@]}" node "$here/sink.mjs" >>"$evidence/sink.out" 2>&1 &
  sink_pid=$!
fi
for _ in $(seq 1 240); do
  [ -s "$kit/sink-ready.json" ] && break
  kill -0 "${sink_pid:-$broker_pid}" 2>/dev/null || break
  sleep 0.5
done
[ -s "$kit/sink-ready.json" ] || die "the sink did not start; see $evidence/sink.out"
sink_url=$(jq -r .url "$kit/sink-ready.json")
[ -n "$sink_pid" ] || sink_pid=$(jq -r .pid "$kit/sink-ready.json")
say "the sink serves $sink_url (pid $sink_pid, Slack $slack)"

# The scratch Pub/Sub.
if [ -n "$prebuilt" ]; then
  cp "$prebuilt/pubsubfake" "$kit/pubsubfake" && chmod 0755 "$kit/pubsubfake" || die "could not take the prebuilt scratch Pub/Sub"
else
  (cd "$here/pubsubfake" && GOWORK=off GOMAXPROCS=2 go build -p 1 -o "$kit/pubsubfake" .) >>"$evidence/run.log" 2>&1 ||
    die "the scratch Pub/Sub did not build"
fi
"$kit/pubsubfake" -dir "$evidence/pubsub" -sink "$sink_url" >>"$evidence/pubsub.out" 2>&1 &
fake_pid=$!
for _ in $(seq 1 120); do
  [ -s "$evidence/pubsub/ready.json" ] && break
  kill -0 "$fake_pid" 2>/dev/null || break
  sleep 0.5
done
[ -s "$evidence/pubsub/ready.json" ] || die "the scratch Pub/Sub did not start; see $evidence/pubsub.out"
topic=$(jq -r .topic "$evidence/pubsub/ready.json")
say "the scratch Pub/Sub serves $topic, pushing to the sink (pid $fake_pid)"

# A mutation control runs the same rebuilt launch from a scratch copy of this checkout (a detached
# worktree of HEAD with the working tree's changes and untracked files laid over it), with the
# control's one mutation: the panes' plugins are packed from that copy, and the driver, which no
# mutation changes, is the same. The check and no-record run from this checkout.
run_root=$root
case $arm in
  reread-off | filter-off | agent-drop)
    copy=$kit/copy
    git -C "$root" worktree add -q --detach "$copy" HEAD || die "could not make the scratch copy"
    git -C "$root" diff HEAD --binary | git -C "$copy" apply --allow-empty || die "could not lay the working tree's changes over the copy"
    (cd "$root" && git ls-files --others --exclude-standard -z | xargs -0 -r cp --parents -t "$copy") ||
      die "could not copy the untracked files"
    (cd "$copy" && bun install --frozen-lockfile) >>"$evidence/run.log" 2>&1 || die "bun install in the scratch copy failed"
    node "$here/mutate.mjs" "$copy" "$arm" | tee -a "$evidence/run.log" || die "the $arm mutation did not apply"
    git -C "$copy" diff -- packages >"$evidence/mutation.diff"
    say "the scratch copy $copy carries the $arm mutation ($(grep -c '^[-+][^-+]' "$evidence/mutation.diff") changed lines; $evidence/mutation.diff)"
    run_root=$copy
    ;;
esac

# The rig's run, in a subshell, since lib/live-rig.sh's verdict is its last line. The session's
# own Legion variables name this pod's daemon and issue, which the driver must not reach. A control
# expects the driver to fail; its verdict is the line it fails at, read below.
expect=pass
[ "$arm" = check ] || expect=fail
status=0
(
  controller_rig_unset_session
  export GOMAXPROCS=2 GOFLAGS=-p=1
  export LEGION_ALERT_TOPIC=$topic LEGION_STALL_CALL_BOUND_MS=$bound
  export LEGION_E2E_CONTROLLER_SCRATCH_ARM=$arm LEGION_E2E_CONTROLLER_SCRATCH_PUBSUB_DIR=$evidence/pubsub
  if [ -n "$prebuilt" ]; then
    export LIVE_RIG_PREBUILT=$prebuilt LEGION_E2E_LEGION_BINARY=$prebuilt/legion LEGION_E2E_PREBUILT_ENVOY=$prebuilt
    export LEGION_E2E_CHECKOUT_ROOT=$run_root LEGION_E2E_NATS_BIN=${LEGION_E2E_NATS_BIN:-$(command -v nats-server)}
  fi
  # lib/live-daemon-proof.sh, which lib/live-rig.sh sources, empties `evidence` as it loads.
  root=$run_root rig_evidence=$evidence
  export LEGION_E2E_REPO_ROOT=$run_root
  # shellcheck source-path=SCRIPTDIR source=lib/live-rig.sh
  . "$root/scripts/e2e/lib/live-rig.sh"
  live_rig_proof "controller scratch $arm" "controller-scratch-$arm" \
    '^TestTheDaemonLaunchedControllerKeepsItsRequestsAndHearsOnlyWakesLive$' "$rig_evidence" "$expect" standin
) || status=$?
say "the rig's run exited $status (its transcript: $evidence/transcript.log)"

if [ "$arm" != check ]; then
  want=${expected[$arm]}
  failed=$(grep -E '^FAIL [a-z0-9-]+ at ' "$evidence/proof.log" 2>/dev/null || true)
  say "the steps that failed: ${failed//$'\n'/; }"
  if grep -qF -- "$want (" "$evidence/proof.log" 2>/dev/null; then
    say "PASS ($arm): the run failed where the control must: $(grep -F -- "$want (" "$evidence/proof.log" | head -1)"
    exit 0
  fi
  die "the control $arm did not fail where it must: no line \"$want\" in $evidence/proof.log"
fi

# The sink's post, and the channel read back: ts, bot id and first line alone.
sleep 5
jq -c 'select(.event == "slack")' "$evidence/sink.jsonl" >"$evidence/slack-calls.jsonl" || true
posted=$(jq -r 'select(.method == "chat.postMessage" and .ok == true and .thread_ts == "") | .ts' "$evidence/slack-calls.jsonl")
posts=$(grep -c . <<<"$posted" || true)
marker=$(cat "$evidence/run-marker.txt" 2>/dev/null || true)
deliveries=$(jq -c 'select(.event == "delivery") | {message_id, status, logs, errors}' "$evidence/sink.jsonl" || true)
say "sink deliveries: ${deliveries:-none}"
say "sink posts ($slack Slack): ${posted:-none}"
readback=''
if [ "$slack" = real ]; then
  readback=$(agent-secrets --wait 120s \
    --reason "a-controller-scratch: read back the scratch channel $channel (ts, bot id and first line of each message since the run began), as the run's issue authorizes" \
    LEGION_SLACK_BOT_TOKEN -- sh -c 'printf "Authorization: Bearer %s" "$LEGION_SLACK_BOT_TOKEN" | curl -sS -H @- "https://slack.com/api/conversations.history?channel='"$channel"'&oldest='"$started_at"'&limit=50"' |
    jq -c 'if .ok then (.messages[] | {ts, bot_id, first: ((.text // "") | split("\n")[0] | .[0:300])}) else {error} end') ||
    die "the read-back of $channel failed"
else
  readback=$(jq -c 'select(.method == "chat.postMessage" and .ok == true) | {ts, bot_id: "fake", first: .text}' "$evidence/slack-calls.jsonl")
fi
printf '%s\n' "$readback" >"$evidence/slack-readback.jsonl"
say "read back from $channel ($slack): ${readback:-nothing}"

slack_ok=no
if [ "$posts" -eq 1 ]; then
  line=$(jq -r --arg ts "$posted" 'select(.ts == $ts) | .first' "$evidence/slack-readback.jsonl")
  if [ -n "$line" ] && [ -n "$marker" ] && [[ $line == *claim-write-refused* && $line == *"$marker"* ]]; then
    slack_ok=yes
  fi
  say "the post $posted reads back as: ${line:-(not found)}; it names the alert (claim-write-refused or $marker): $slack_ok"
else
  say "the sink made $posts posts; the run makes one"
fi
jq -n --arg arm "$arm" --arg slack "$slack" --arg channel "$channel" --arg posted "$posted" --arg marker "$marker" --arg names "$slack_ok" \
  --arg sink "$sink_ref" --slurpfile readback "$evidence/slack-readback.jsonl" \
  '{arm: $arm, slack: $slack, channel: $channel, sink_ref: $sink, alert_marker: $marker, posted_ts: $posted, readback: $readback, post_names_the_alert: $names}' \
  >"$evidence/slack.json" 2>/dev/null || true

if [ "$status" -ne 0 ]; then
  die "the rig's run failed ($status); see $evidence/proof.log" "$status"
fi
[ "$slack_ok" = yes ] || die "the alert does not appear in $channel: the sink's post ($posted) does not name it; see $evidence/slack.json"
say "PASS ($arm) in $(($(date +%s) - started_at))s; evidence $evidence"
