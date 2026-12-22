#!/usr/bin/env bash
# On demand, never in CI: a recorded series of the prepush strace recorder on a native host's ptrace,
# not a merge test. Run it by hand as scripts/e2e/README.md's "On-demand proofs" says.
# Stage 2 of the prepush strace control: the counted series, recorded and not classified
# (scripts/e2e/docs/prepush-strace-control.md). It runs only after Stage 1
# (prepush-strace-experiment.sh) distinguished the arms. On the pull request's frozen final head
# it builds the corrected recorder from the checkout's recipe and the base recorder from that
# recipe with the correction taken out (ps_setup in lib/prepush-strace/common.sh), and the native
# helpers, and freezes them, the overlay and the environment before its first run; then it runs
# three base fault arms and three corrected fault arms, one at a time, each
#   go test -json -count=1 -timeout 20m -overlay <overlay> -run <the served-destination case> ./internal/leakguard
# from packages/daemon with that arm's launcher in LEGION_PREPUSH_STRACE. Each run keeps its
# command, native stream and exit (FORCED_GO_EVENTS and FORCED_GO_EXIT for forced-go.sh v3, which
# classifies the downloaded evidence later), its launches and the helper's wait status. It passes
# once all six are recorded and the frozen inputs are unchanged; whether each observation counts is
# the classifier's and the reader's to say.
#
# Run it on a native Linux host with go, git, jj, gcc and the recipe's tools, from a checkout of
# the final head:
#   bash scripts/e2e/prepush-strace-control.sh
# or on a GitHub-hosted runner, where only a dispatch at the branch runs it:
#   gh workflow run e2e.yaml --ref <branch> -f script=prepush-strace-control
# PREPUSH_STRACE_EVIDENCE_DIR (default a fresh directory under TMPDIR, kept and printed) keeps
# everything prepush-strace-experiment.sh's header lists, by run under runs/.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd -P)
ps_lib=$root/scripts/e2e/lib/prepush-strace
evidence=${PREPUSH_STRACE_EVIDENCE_DIR:-$(mktemp -d "${TMPDIR:-/tmp}/prepush-strace-control-evidence.XXXXXXXX")}
mkdir -p "$evidence"
evidence=$(cd "$evidence" && pwd -P)
# shellcheck source-path=SCRIPTDIR source=lib/transcript.sh
. "$root/scripts/e2e/lib/transcript.sh"
transcript_to "$evidence/transcript.log"
# shellcheck source-path=SCRIPTDIR source=lib/run-verdict.sh
. "$root/scripts/e2e/lib/run-verdict.sh"
# shellcheck source-path=SCRIPTDIR source=lib/print-log.sh
. "$root/scripts/e2e/lib/print-log.sh"
# shellcheck source-path=SCRIPTDIR source=lib/prepush-strace/common.sh
. "$ps_lib/common.sh"
ps_kind=control
# One bound for every run of both arms, fixed before the first: the rig's own five-minute push
# bound for each of the case's two pushes, and the two kits' legion builds and the package's
# compile, with room. It changes no bound of the rig or of the push.
ps_timeout=20m
ps_outcome=''
trap 'ps_cleanup "$?"' EXIT
echo "Evidence: $evidence"
ps_setup
ps_arm base "$ps_base_recorder" fault
ps_arm corrected "$ps_corrected" fault
ps_freeze

ps_begin series
printf '%s\n' base-1 base-2 base-3 corrected-1 corrected-2 corrected-3 >"$evidence/run-order.txt"
for arm in base corrected; do
  for observation in 1 2 3; do
    ps_go "$arm-$observation" "$evidence/arms/$arm/launcher" "$ps_pattern" "$ps_overlay"
    ps_collect "$arm-$observation" "$arm"
    printf 'FORCED_GO_EVENTS=%q FORCED_GO_EXIT=%q\n' "runs/$arm-$observation/events.jsonl" \
      "$(cat "$evidence/runs/$arm-$observation/exit")" >"$evidence/runs/$arm-$observation/replay.env"
  done
done
ps_end

ps_begin frozen-inputs
sha256sum --check "$evidence/frozen.sha256" >"$evidence/frozen-check.log" 2>&1 ||
  ps_fail 'an input changed between the first run and the last (frozen-check.log)'
ps_end
ps_outcome='six runs recorded, three base then three corrected, none classified: replay each through forced-go.sh v3'
run_end
