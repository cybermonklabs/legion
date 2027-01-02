#!/usr/bin/env bash
# Task E (INFRA-9487) c-silence deliberate arms. Test-only fixture; run from the checkout root on the remote runner.
# usage: bash scripts/e2e/task-e-silence/arm.sh subject|inbox-only|refusal <route>
#   subject     the eight addressed inputs, the inbox comparison and the Search-after-claim case (driver must exit 0)
#   inbox-only  stores a replay of the listener send in the real inbox; the inbox comparison must reject it
#   refusal R   the fixture commit restores refusal R (listener-send, listener-publish, dispatch-agent-mention,
#               dispatch-agent-reply, agent-task); only that input may be missing (driver must exit 1)
set -euo pipefail
kit=$(cd "$(dirname "$0")" && pwd)
root=$(cd "$kit/../../.." && pwd)
cd "$root"
arm=${1:?arm}
evidence=${TASK_E_EVIDENCE:-/work/evidence}
mkdir -p "$evidence"
git show -s --format='fixture %H tree %T parents %P' HEAD | tee "$evidence/fixture.txt"
say() { printf '%s\n' "$*"; }
settings() {
  local proof=$1
  say "production settings in $proof:"
  grep -cF 'production-intended settings: DISPATCH_CONTROLLER_DELIVERY_GATE=on' "$proof" || true
  grep -F 'production-intended settings: created ENVOY_CONTROLLER_FEED_RECEIPTS' "$proof" | head -1 || true
  grep -F 'setup census ' "$proof" | grep -F ': ' | grep -F 'transcript inputs before the addressed sends' || true
}
case $arm in
  subject)
    dir=$evidence/messages
    status=0
    CONTROLLER_INBOUND_EVIDENCE_DIR="$dir" bash scripts/e2e/controller-inbound-rig.sh --case messages || status=$?
    printf 'subject\t%s\n' "$status" | tee -a "$evidence/arm-exits.tsv"
    settings "$dir/proof.log"
    test "$status" -eq 0
    grep -F 'received exactly 8 addressed inputs and started one turn for each' "$dir/proof.log"
    grep -E 'controller inbox [^ ]+: matched Dispatch message [^ ]+ to its native turn at sequence [1-9]' "$dir/proof.log"
    grep -E 'controller inbox [^ ]+: addressed receipt [^ ]+ and no unexpected receipt after sequence [0-9]+' "$dir/proof.log"
    awk '/deliberate Search message [^ ]+ reached the same live controller holder [^ ]+ as one model input and one turn/ { sent++ }
         /automatic search [^ ]+ settled refused after the target acquired the controller role/ { refused++ }
         END { if (!(sent == 1 && refused == 1)) { print "UNKNOWN: Search-after-claim lines sent=" sent " refused=" refused; exit 1 } }' "$dir/proof.log"
    if [ -n "${TASK_E_NATIVE_TASK:-}" ]; then
      grep -E 'native task [^ ]+ from enrolled [^ ]+ to controller [^ ]+: receipt delivery=task' "$dir/proof.log"
    fi
    grep -Fx '   the driver exited 0' "$dir/transcript.log"
    grep -Eq '^ok teardown \(' "$dir/transcript.log"
    say "SUBJECT PASSED: eight addressed inputs, inbox delta clean, Search after claim"
    ;;
  inbox-only)
    dir=$evidence/inbox-only
    status=0
    CONTROLLER_INBOUND_EVIDENCE_DIR="$dir" bash scripts/e2e/controller-inbound-rig.sh --control inbox-only || status=$?
    printf 'inbox-only\t%s\n' "$status" | tee -a "$evidence/arm-exits.tsv"
    settings "$dir/proof.log"
    test "$status" -eq 0
    grep -F 'inbox-only control stored for ' "$dir/proof.log"
    grep -F 'inbox-delta: controller inbox ' "$dir/proof.log"
    say "CONTROL FAILED AS INTENDED: inbox-only replay rejected with eight turns unchanged"
    ;;
  refusal)
    route=${2:?route}
    dir=$evidence/$route
    mkdir -p "$dir"
    git show HEAD --stat --format='mutation commit %H' | tee "$dir/mutation-stat.txt"
    git show HEAD > "$dir/mutation.diff"
    # shellcheck source-path=SCRIPTDIR source=../lib/subreaper.sh
    source scripts/e2e/lib/subreaper.sh
    # shellcheck source-path=SCRIPTDIR source=../lib/controller-rig.sh
    source scripts/e2e/lib/controller-rig.sh
    # shellcheck source-path=SCRIPTDIR source=../lib/live-rig.sh
    source scripts/e2e/lib/live-rig.sh
    controller_rig_omp_binary
    controller_rig_unset_session
    export LEGION_E2E_CHECKOUT_ROOT="$root" LEGION_E2E_REPO_ROOT="$root"
    status=0
    ( CONTROLLER_INBOUND_REFUSAL_MODE="$route" LIVE_RIG_LISTENER=checkout LIVE_RIG_DISPATCH=checkout \
        live_rig_proof "controller addressed refusal $route" "controller-addressed-$route" \
        '^TestControllerInboundLive$/^keep-addressed-contact$' "$dir" pass standin ) || status=$?
    printf '%s\t%s\n' "$route" "$status" | tee -a "$evidence/arm-exits.tsv"
    settings "$dir/proof.log"
    test "$status" -eq 1
    python3 -I "$kit/verify-addressed-refusal.py" "$route" "$dir"
    say "CONTROL FAILED AS INTENDED: $route"
    ;;
  *)
    say "unknown arm $arm" >&2
    exit 2
    ;;
esac
