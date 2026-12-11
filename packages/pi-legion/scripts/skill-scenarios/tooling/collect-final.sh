#!/usr/bin/env bash
# collect-final.sh <batch tsv>: one pass of the collection of a smoke batch (launch-final.sh), with
# no log follower and no loop. Call it again when woken; it never waits.
#   1. One `kubectl get` on the MultiKueue manager reads every Job of the batch (a Job not found
#      is gone: deleted, or its ttlSecondsAfterFinished ran).
#   2. collect-final.ts, for each Job that has ended and that no earlier call collected, one at a
#      time: every attempt's log from Cloud Logging, its store with each object's sha256 checked
#      against its `stored` line, and each run read from its pack, the seven smoke stages among it.
#      A Job still running, or one whose log has not reached Cloud Logging, is left for the next
#      call. It writes collect/<batch>/report.md from every Job collected so far.
#   3. Each Job collected in this call is deleted on the manager, one kubectl call each
#      (collect/<batch>/deleted.log).
# When no Job has ended, steps 2 and 3 do nothing and it exits at once. It exits 0 only when every
# Job of the batch is collected and none is at fault; 1 when the manager cannot be read or a Job
# collected by this call or an earlier one is at fault; 3 when none is at fault and a Job is not
# collected yet (still running, or its log not yet in Cloud Logging). Every file it
# writes is under $SKILL_TOOL_WORK. The run packs in store/<key>/ hold data from real sessions:
# delete them after the report.
#
# Inputs (README.md, "Inputs"): SKILL_TOOL_MANAGER_KUBECONFIG, SKILL_TOOL_NAMESPACE,
# SKILL_TOOL_STORE_PREFIX, SKILL_TOOL_LOG_PROJECT and SKILL_TOOL_WORK, each checked before the first call.
set -uo pipefail
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)
tool=collect-final.sh
# shellcheck source=lib.sh
. "$here/lib.sh"
[ $# = 1 ] && [ -f "$1" ] || die "usage: collect-final.sh <batch tsv>"
need_collect_inputs
need_work
command -v bun >/dev/null || die "no bun on PATH: collect-final.ts runs under it"
tsv=$(realpath -e -- "$1")
col=$work/collect/$(basename "$tsv" .tsv)
mapfile -t jobs < <(tail -n +2 "$tsv" | cut -f2)
[ ${#jobs[@]} -gt 0 ] || die "$tsv names no Job"
for j in "${jobs[@]}"; do [[ $j =~ ^[a-z0-9-]+$ ]] || die "$tsv names '$j', which is no Job name"; done
mkdir -p "$col"
mgr() { KUBECONFIG=$SKILL_TOOL_MANAGER_KUBECONFIG kubectl -n "$SKILL_TOOL_NAMESPACE" "$@"; }
mgr get "${jobs[@]/#/job/}" --ignore-not-found -o json >"$col/jobs.json" 2>"$col/jobs.err" || {
  echo "collect-final.sh: the manager answered: $(head -c 300 "$col/jobs.err"); call again later"
  exit 1
}
bun "$here/collect-final.ts" "$tsv" "$col/jobs.json"
rc=$?
if [ -s "$col/to-delete" ]; then
  while IFS= read -r j; do
    mgr delete "job/$j" --ignore-not-found 2>&1 | tee -a "$col/deleted.log"
  done <"$col/to-delete"
fi
rm -f -- "$col/to-delete"
exit "$rc"
