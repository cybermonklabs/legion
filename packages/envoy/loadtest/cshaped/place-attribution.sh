#!/usr/bin/env bash
# place-attribution.sh <job.json> <out dir>: the attribution Job (prepare-attribution.sh) placed on
# the record's machine type, c4d-highmem-96, by six tries in all. Each try is created by
# submit-attribution.sh (server dry run, create, CPU request = limit), and its pod's node is read as
# soon as the pod is scheduled. Each of the first five tries is deleted, by its exact name, where it
# lands on another machine type, before its first read (the run script builds and restores for about
# 15 minutes before any), or where it has no node after 30 minutes. Each delete is checked, the Job
# gone from the manager and its pod from the worker cluster, and made again where the check fails;
# the runner stops, exit 2, where three deletes leave it unconfirmed. The sixth try runs where it
# lands. Each try's node, zone, machine type and pool go to <out dir>/place-attribution.log, with the
# nodes the zone rule excluded at its submission; the kept try's CPU model, from the run script's JOB
# line, follows once the pod writes it. The kept Job's follower (follow-attribution.sh, its records
# under FOLLOW_OUT, <out dir> unless set) starts detached and its name goes to
# <out dir>/submission-h14-attribution.txt. PLACE_SUBMIT and PLACE_FOLLOW name another submit
# script and follower.
set -uo pipefail
file=${1:?usage: place-attribution.sh <job.json> <out dir>} out=${2:?usage: place-attribution.sh <job.json> <out dir>}
[ -f "$file" ] && [ -d "$out" ] || { echo "place-attribution.sh: no file $file or no directory $out" >&2; exit 1; }
here=$(cd "$(dirname "$0")" && pwd)
submit=${PLACE_SUBMIT:-$here/submit-attribution.sh}
follow=${PLACE_FOLLOW:-$here/follow-attribution.sh}
export FOLLOW_OUT=${FOLLOW_OUT:-$out}
manager=(env KUBECONFIG="$TMPDIR/multikueue-kubeconfig" kubectl -n builds)
worker=(env -u KUBECONFIG kubectl -n builds)
log=$out/place-attribution.log

# delete <job>: the Job deleted, by its name, until the manager holds no such Job and the worker
# cluster no pod of it: three deletes at most, each checked every 10 s for five minutes.
delete() {
  local attempt check job pods
  for attempt in 1 2 3; do
    "${manager[@]}" delete job "$1" --ignore-not-found --wait=false > /dev/null 2>&1
    for check in $(seq 1 30); do
      if job=$("${manager[@]}" get job "$1" --ignore-not-found -o name 2> /dev/null) && [ -z "$job" ] &&
        pods=$("${worker[@]}" get pods -l batch.kubernetes.io/job-name="$1" -o name 2> /dev/null) && [ -z "$pods" ]; then
        return 0
      fi
      sleep 10
    done
  done
  return 1
}

# deleted <try> <job> <line>: the try deleted and checked, and its line logged, or the runner stopped.
deleted() {
  if ! delete "$2"; then
    echo "$3; FAILED: three deletes, and the manager still holds the Job or the worker cluster its pod" >> "$log"
    echo "place-attribution.sh: try $1 $2: its delete is not confirmed; stopped" >&2
    exit 2
  fi
  echo "$3; deleted and checked" >> "$log"
}

for try in 1 2 3 4 5 6; do
  submitted=$(date -u +%FT%TZ)
  job=$(bash "$submit" "$file" | awk '{print $1}')
  [ -n "$job" ] || { echo "try $try $submitted: submit failed" >> "$log"; exit 1; }
  { date -u +%FT%TZ; "${worker[@]}" get nodes -l topology.kubernetes.io/zone=us-west1-b -o name 2> /dev/null; } > "$out/excluded-nodes-at-attribution-try-$try.txt"
  node='' polls=0
  while :; do
    node=$("${worker[@]}" get pods -l batch.kubernetes.io/job-name="$job" -o jsonpath='{.items[0].spec.nodeName}' 2> /dev/null)
    [ -z "$node" ] || break
    [ "$try" = 6 ] || [ "$polls" -lt 180 ] || break
    sleep 10
    polls=$((polls + 1))
  done
  if [ -z "$node" ]; then
    deleted "$try" "$job" "try $try $submitted $job: no node after 30 min"
    continue
  fi
  type=$("${worker[@]}" get node "$node" -o jsonpath='{.metadata.labels.node\.kubernetes\.io/instance-type}')
  zone=$("${worker[@]}" get node "$node" -o jsonpath='{.metadata.labels.topology\.kubernetes\.io/zone}')
  pool=$("${worker[@]}" get node "$node" -o jsonpath='{.metadata.labels.cloud\.google\.com/gke-nodepool}')
  scheduled=$(date -u +%FT%TZ)
  if [ "$type" = c4d-highmem-96 ] || [ "$try" = 6 ]; then
    echo "try $try $submitted $job node=$node zone=$zone type=$type pool=$pool scheduled_seen=$scheduled kept" >> "$log"
    echo "$job" > "$out/submission-h14-attribution.txt"
    setsid nohup bash "$follow" "$job" > "$out/await-$job.out" 2>&1 < /dev/null &
    pod=$("${worker[@]}" get pods -l batch.kubernetes.io/job-name="$job" -o jsonpath='{.items[0].metadata.name}')
    for _ in $(seq 1 90); do
      line=$("${worker[@]}" logs "pod/$pod" -c run 2> /dev/null | grep -m1 -- '-JOB pod=')
      [ -z "$line" ] || { echo "try $try $job ${line#*-JOB }" >> "$log"; exit 0; }
      sleep 20
    done
    echo "try $try $job: no JOB line in 30 min" >> "$log"
    exit 0
  fi
  deleted "$try" "$job" "try $try $submitted $job node=$node zone=$zone type=$type pool=$pool scheduled_seen=$scheduled: another machine type, before any read"
done
