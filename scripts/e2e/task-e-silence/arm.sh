#!/usr/bin/env bash
# Task E (INFRA-9487) c-silence deliberate arms. Test-only fixture; run from the checkout root on the remote runner.
# usage: bash scripts/e2e/task-e-silence/arm.sh subject|inbox-only|inbox-only-takeover|refusal <route>|reread-refusal|reread-subject
#   subject              the eight addressed inputs, the inbox comparison before and after a takeover, and the
#                        Search-after-claim case; the driver must exit 0
#   inbox-only           stores a replay of the listener send in the controller's inbox before the comparison;
#                        the comparison must reject it with the eight turns unchanged
#   inbox-only-takeover  stores the same replay in the first controller session's inbox after a new controller
#                        took the role; the after-takeover comparison must reject it with the eight turns unchanged
#   refusal R            the checked-out control commit restores refusal R (listener-send, listener-publish,
#                        dispatch-agent-mention, dispatch-agent-reply, agent-task); only that input may be missing
#   reread-refusal       the checked-out control commit restores the plugin's refusal of a deliberate message whose
#                        Dispatch reread returned 403; the message must enter the inbox once and start no turn
#   reread-subject       the same message, with the 403 from Dispatch, must start exactly one turn in the same holder
# Evidence goes to $TASK_E_EVIDENCE (default /work/evidence). Exit 0 means the arm did what it must.
set -euo pipefail
# The live rig runs below a subreaper. lib/subreaper.sh re-executes "$0" with the positional arguments in scope, so
# it is sourced here, with this script's own arguments, and never inside a function.
# shellcheck source-path=SCRIPTDIR source=../lib/subreaper.sh
. "$(dirname "$0")/../lib/subreaper.sh"
kit=$(cd "$(dirname "$0")" && pwd)
root=$(cd "$kit/../../.." && pwd)
cd "$root"
arm=${1:?arm}
evidence=${TASK_E_EVIDENCE:-/work/evidence}
mkdir -p "$evidence"
git show -s --format='checkout %H tree %T parents %P' HEAD | tee -a "$evidence/fixture.txt"
say() { printf '%s\n' "$*"; }
settings() {
  local proof=$1
  say "production settings and setup census in $proof:"
  grep -F 'production-intended settings:' "$proof" | sort | uniq -c || say 'UNKNOWN: no production-intended settings line'
  grep -F 'transcript inputs before the addressed sends' "$proof" || say 'UNKNOWN: no setup census line'
  grep -c 'successor census ' "$proof" || true
}
one() {
  local pattern=$1 file=$2 what=$3 count
  count=$(grep -cE -- "$pattern" "$file" || true)
  if [ "$count" != 1 ]; then
    say "UNKNOWN: $what: $count lines match /$pattern/ in $file"
    return 1
  fi
  grep -E -- "$pattern" "$file"
}
driver() {
  local name=$1 dir=$2 pattern=${3:-'^TestControllerInboundLive$/^keep-addressed-contact$'}
  # shellcheck source-path=SCRIPTDIR source=../lib/controller-rig.sh
  source scripts/e2e/lib/controller-rig.sh
  # shellcheck source-path=SCRIPTDIR source=../lib/live-rig.sh
  source scripts/e2e/lib/live-rig.sh
  controller_rig_omp_binary
  controller_rig_unset_session
  export LEGION_E2E_CHECKOUT_ROOT="$root" LEGION_E2E_REPO_ROOT="$root"
  LIVE_RIG_LISTENER=checkout LIVE_RIG_DISPATCH=checkout \
    live_rig_proof "controller c-silence $name" "controller-silence-$name" \
    "$pattern" "$dir" pass standin
}
case $arm in
  subject)
    dir=$evidence/messages
    status=0
    CONTROLLER_INBOUND_EVIDENCE_DIR="$dir" bash scripts/e2e/controller-inbound-rig.sh --case messages || status=$?
    printf 'subject\t%s\n' "$status" | tee -a "$evidence/arm-exits.tsv"
    proof=$dir/proof.log
    settings "$proof"
    test "$status" -eq 0
    one 'received exactly 8 addressed inputs and started one turn for each' "$proof" 'eight inputs'
    one 'controller inbox [^ ]+: matched Dispatch message [^ ]+ to its native turn at sequence [1-9]' "$proof" 'inbox match'
    one 'controller inbox [^ ]+: addressed receipt [^ ]+ and no unexpected receipt after sequence [0-9]+' "$proof" 'inbox delta'
    one 'takeover: controller session [^ ]+ took the role from ' "$proof" 'takeover'
    one 'takeover: the eight addressed inputs and turns of [^ ]+ are unchanged after the takeover' "$proof" 'eight unchanged after takeover'
    one 'controller inbox [^ ]+ after takeover: no receipt after sequence [0-9]+; successor [^ ]+: witness [^ ]+ at sequence [1-9][0-9]* and one turn, no replay of the eight' "$proof" 'after-takeover inbox'
    one 'deliberate Search message [^ ]+ reached the same live controller holder [^ ]+ as one model input and one turn' "$proof" 'Search after claim'
    one 'automatic search [^ ]+ settled refused after the target acquired the controller role' "$proof" 'automatic Search refused'
    if [ -n "${TASK_E_NATIVE_TASK:-}" ]; then
      one 'native task [^ ]+ from enrolled [^ ]+ to controller [^ ]+: receipt delivery=task' "$proof" 'native task start'
    fi
    grep -Fx '   the driver exited 0' "$dir/transcript.log"
    grep -Eq '^ok teardown \(' "$dir/transcript.log"
    say "SUBJECT PASSED: eight addressed inputs, inbox clean before and after takeover, Search after claim"
    ;;
  inbox-only)
    dir=$evidence/inbox-only
    status=0
    CONTROLLER_INBOUND_EVIDENCE_DIR="$dir" bash scripts/e2e/controller-inbound-rig.sh --control inbox-only || status=$?
    printf 'inbox-only\t%s\n' "$status" | tee -a "$evidence/arm-exits.tsv"
    settings "$dir/proof.log"
    test "$status" -eq 0
    one 'inbox-only control stored for ' "$dir/proof.log" 'stored replay'
    one 'inbox-delta: controller inbox [^ ]+: unexpected duplicate receipt' "$dir/proof.log" 'inbox rejection'
    say "CONTROL FAILED AS INTENDED: inbox-only replay rejected with eight turns unchanged"
    ;;
  inbox-only-takeover)
    dir=$evidence/inbox-only-takeover
    mkdir -p "$dir"
    status=0
    ( CONTROLLER_INBOUND_CONTROL=inbox-only-takeover driver inbox-only-takeover "$dir" ) || status=$?
    printf 'inbox-only-takeover\t%s\n' "$status" | tee -a "$evidence/arm-exits.tsv"
    proof=$dir/proof.log
    settings "$proof"
    test "$status" -eq 1
    one 'received exactly 8 addressed inputs and started one turn for each' "$proof" 'eight inputs'
    one 'controller inbox [^ ]+: addressed receipt [^ ]+ and no unexpected receipt after sequence [0-9]+' "$proof" 'first comparison clean'
    one 'takeover: controller session [^ ]+ took the role from ' "$proof" 'takeover'
    one 'takeover: the eight addressed inputs and turns of [^ ]+ are unchanged after the takeover' "$proof" 'eight unchanged after takeover'
    stored=$(one 'inbox-only control stored for ' "$proof" 'stored replay')
    printf '%s\n' "$stored"
    event=$(printf '%s\n' "$stored" | sed -E 's/.*event=([^ ]+) seq=.*/\1/')
    one "inbox-after-takeover: controller inbox [^ ]+ after takeover: replayed receipt event=\"$event\" seq=[0-9]+" "$proof" 'after-takeover rejection'
    one '--- FAIL: TestControllerInboundLive/keep-addressed-contact/keep-inbox-after-takeover \(' "$proof" 'failed step'
    grep -Fx '   the driver exited 1' "$dir/transcript.log"
    grep -Eq '^ok teardown \(' "$dir/transcript.log"
    say "CONTROL FAILED AS INTENDED: replay stored after the takeover rejected with eight turns unchanged"
    ;;
  refusal)
    route=${2:?route}
    dir=$evidence/$route
    mkdir -p "$dir"
    git show HEAD --stat --format='mutation commit %H' | tee "$dir/mutation-stat.txt"
    git show HEAD >"$dir/mutation.diff"
    status=0
    ( CONTROLLER_INBOUND_REFUSAL_MODE="$route" driver "addressed-$route" "$dir" ) || status=$?
    printf '%s\t%s\n' "$route" "$status" | tee -a "$evidence/arm-exits.tsv"
    settings "$dir/proof.log"
    test "$status" -eq 1
    python3 -I "$kit/verify-addressed-refusal.py" "$route" "$dir"
    say "CONTROL FAILED AS INTENDED: $route"
    ;;
  reread-refusal | reread-subject)
    dir=$evidence/$arm
    mkdir -p "$dir"
    git show HEAD --stat --format='checked-out commit %H' | tee "$dir/mutation-stat.txt"
    status=0
    ( driver "$arm" "$dir" '^TestControllerDeliberateMessageStartsATurnAfterForbiddenRereadLive$' ) || status=$?
    printf '%s\t%s\n' "$arm" "$status" | tee -a "$evidence/arm-exits.tsv"
    proof=$dir/proof.log
    settings "$proof"
    one 'ordinary direct message reached the model in controller [^ ]+ before the scoped 403' "$proof" 'baseline turn'
    one 'message [^ ]+ entered controller inbox [^ ]+ once at sequence [1-9][0-9]* and its reread returned HTTP 403' "$proof" 'one inbox copy and the 403'
    if [ "$arm" = reread-refusal ]; then
      test "$status" -eq 1
      one 'message [^ ]+ after HTTP 403 produced zero transcript inputs and zero model requests in ' "$proof" 'zero inputs and zero model requests'
      grep -Fx '   the driver exited 1' "$dir/transcript.log"
      grep -Eq '^ok teardown \(' "$dir/transcript.log"
      say "CONTROL FAILED AS INTENDED: the restored 403 refusal dropped the deliberate message"
    else
      test "$status" -eq 0
      one 'message [^ ]+ started exactly one model turn in the same controller [^ ]+ after HTTP 403' "$proof" 'one turn after 403'
      grep -Fx '   the driver exited 0' "$dir/transcript.log"
      grep -Eq '^ok teardown \(' "$dir/transcript.log"
      say "SUBJECT PASSED: the deliberate message started one turn after the Dispatch reread returned 403"
    fi
    ;;
  *)
    say "unknown arm $arm" >&2
    exit 2
    ;;
esac
