#!/usr/bin/env bash
# people-final-start.sh TREE BASE go | gazelle | bazel | outage | faults K N: one job of the final round on the commit that TREE has checked out
set -euo pipefail
I=/legion/scratch/tmp/impl; tree=$1 base=$2 job=$3; shift 3
head=$(git -C "$tree" rev-parse HEAD)
[ -z "$(git -C "$tree" status --porcelain)" ] || { echo "$tree is not clean" >&2; exit 2; }
case $job in
go) exec "$I/worktest-sh.sh" peoplefinalgo "$tree" "bash wipcheck/people-final-go.sh $base $head" ;;
gazelle) exec "$I/worktest-sh.sh" peoplefinalgazelle "$tree" "bash wipcheck/people-final-gazelle.sh" ;;
faults) exec "$I/worktest-sh.sh" "peoplefinalfaults$1of$2" "$tree" "bash wipcheck/people-final-faults.sh $1 $2" ;;
bazel) mapfile -t L < <(python3 -I "$I/check/people-final-labels.py" "$tree" "$base"); echo "${#L[@]} labels"
  [ "${#L[@]}" -gt 20 ] || exit 2; exec "$I/worktest-bazel.sh" peoplefinalbazel "$tree" "${L[@]}" ;;
outage) o=$I/run357-outage
  until git -C "$tree" ls-remote origin 'refs/heads/legion/INFRA-9351.wip-work-peoplefinalgo' | cut -f1 | xargs -r -I{} git -C "$tree" merge-base --is-ancestor "$head" {} 2>/dev/null; do sleep 5; done
  "$I/start1.sh" "$head" "$o" --request-limits --cpus 8 --artifacts /work/follower-evidence --sh "$(cat "$I/check/people-final-outage.sh")" || true
  mkdir -p "$I/art-run357"; u=$(grep -oE 'gs://[^,]*artifacts.tar.gz' "$o.console" | tail -1)
  gcloud storage cp "$u" "$I/art-run357/" >/dev/null 2>&1 && tar -xzf "$I/art-run357/artifacts.tar.gz" -C "$I/art-run357"
  grep -aE '^FINAL_|^ *---|^\{|^ +"|^\}|LEGION_REMOTE_TEST_EXIT' "$o.log" | cut -c1-600 | tail -60 ;;
*) echo "unknown job $job" >&2; exit 2 ;;
esac
