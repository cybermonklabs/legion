#!/usr/bin/env bash
# people-final-start.sh TREE BASE go | gazelle | query | bazel | outage | faults WAVE K N: one job of the final round on the commit that TREE has checked out
set -euo pipefail
I=/legion/scratch/tmp/impl; tree=$1 base=$2 job=$3; shift 3
head=$(git -C "$tree" rev-parse HEAD)
[ -z "$(git -C "$tree" status --porcelain)" ] || { echo "$tree is not clean" >&2; exit 2; }
# the build service fetches a commit from GitHub, and the job go is the one that pushes it
pushed() {
  local at
  until at=$(git -C "$tree" ls-remote origin 'refs/heads/legion/INFRA-9351.wip-work-peoplefinalgo' | cut -f1) && [ -n "$at" ] && git -C "$tree" merge-base --is-ancestor "$head" "$at" 2>/dev/null; do sleep 5; done
}
case $job in
go) exec "$I/worktest-sh.sh" peoplefinalgo "$tree" "bash wipcheck/people-final-go.sh $base $head" ;;
gazelle) exec "$I/worktest-sh.sh" peoplefinalgazelle "$tree" "bash wipcheck/people-final-gazelle.sh" ;;
query) exec "$I/worktest-sh.sh" peoplefinalquery "$tree" "bash wipcheck/people-final-query.sh $base" ;;
faults) exec "$I/worktest-sh.sh" "peoplefinalwave$1part$2of$3" "$tree" "bash wipcheck/people-final-faults.sh $1 $2 $3" ;;
bazel) mapfile -t L < <(python3 -I "$I/check/people-final-labels.py" "$tree" "$base" "${QUERY:-$I/work-peoplefinalquery-124126.log}" "${QUERY_COMMIT:-14d3baecfc5409b94c2b88c08b011e003bacee12}" | grep -E -- "${ONLY:-.}"); echo "${#L[@]} labels"
  [ "${#L[@]}" -gt 0 ] || exit 2; pushed; o=$I/work-peoplefinalbazel-$(date -u +%H%M%S); B=(); for l in "${L[@]}"; do B+=(--bazel "$l"); done
  # CI's runner has four processors, and the time of a part depends on them
  "$I/start1.sh" "$head" "$o" --mem 16Gi --cpus 4 --work-disk 64Gi "${B[@]}" || true
  grep -hE '^//.*(PASSED|FAILED|TIMEOUT|NO STATUS|FLAKY)|^Executed|TEST_EXIT|^ERROR|^ *--- FAIL|_test\.go:[0-9]+: ' "$o.log" | grep -vE ': > (POST|GET|CONNECT|PUT|DELETE) ' | cut -c1-400 | tail -90; echo "whole output: $o.log" ;;
outage) : "${RUN:?the number of this run}"; o=$I/run$RUN-outage; pushed
  "$I/start1.sh" "$head" "$o" --request-limits --cpus 8 --artifacts /work/follower-evidence --sh "$(cat "$I/check/people-final-outage.sh")" || true
  mkdir -p "$I/art-run$RUN"; u=$(grep -oE 'gs://[^,]*artifacts.tar.gz' "$o.console" | tail -1)
  gcloud storage cp "$u" "$I/art-run$RUN/" >/dev/null 2>&1 && tar -xzf "$I/art-run$RUN/artifacts.tar.gz" -C "$I/art-run$RUN"
  grep -aE '^FINAL_|^ *---|^\{|^ +"|^\}|LEGION_REMOTE_TEST_EXIT' "$o.log" | cut -c1-600 | tail -60 ;;
*) echo "unknown job $job" >&2; exit 2 ;;
esac
