#!/usr/bin/env bash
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
