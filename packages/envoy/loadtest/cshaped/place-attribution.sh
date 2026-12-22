#!/usr/bin/env bash
# place-attribution.sh <job.json> <out dir>: the attribution Job (prepare-attribution.sh) placed on
# the record's machine type, c4d-highmem-96, by up to six tries. Each try is created by the freeze's
# submit.sh (server dry run, create, CPU request = limit), and its pod's node is read as soon as the
# pod is scheduled. A try on another machine type is deleted, by its exact name, before its first
# read: the run script builds and restores for about 15 minutes before any. The sixth try runs
# where it lands. Each try's node, zone, machine type and pool go to <out dir>/place-attribution.log,
# with the nodes the zone rule excluded at its submission; the kept try's CPU model, from the run
# script's JOB line, follows once the pod writes it. The kept Job's follower (await.sh) starts
# detached and its name goes to <out dir>/submission-h14-attribution.txt.
set -uo pipefail
file=${1:?usage: place-attribution.sh <job.json> <out dir>} out=${2:?usage: place-attribution.sh <job.json> <out dir>}
[ -f "$file" ] && [ -d "$out" ] || { echo "place-attribution.sh: no file $file or no directory $out" >&2; exit 1; }
submit=/legion/scratch/tmp/i7290/freeze/shaped/jobs/submit.sh
follow=/legion/scratch/tmp/i7290/step2-h14/shaped/await.sh
manager=(env KUBECONFIG="$TMPDIR/multikueue-kubeconfig" kubectl -n builds)
worker=(env -u KUBECONFIG kubectl -n builds)
log=$out/place-attribution.log
for try in 1 2 3 4 5 6; do
  submitted=$(date -u +%FT%TZ)
  job=$(bash "$submit" "$file" | awk '{print $1}')
  [ -n "$job" ] || { echo "try $try $submitted: submit failed" >> "$log"; exit 1; }
  { date -u +%FT%TZ; "${worker[@]}" get nodes -l topology.kubernetes.io/zone=us-west1-b -o name 2> /dev/null; } > "$out/excluded-nodes-at-attribution-try-$try.txt"
  node=''
  for _ in $(seq 1 180); do
    node=$("${worker[@]}" get pods -l batch.kubernetes.io/job-name="$job" -o jsonpath='{.items[0].spec.nodeName}' 2> /dev/null)
    [ -z "$node" ] || break
    sleep 10
  done
  [ -n "$node" ] || { echo "try $try $submitted $job: no node after 30 min" >> "$log"; exit 1; }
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
  "${manager[@]}" delete job "$job" --wait=false > /dev/null 2>&1
  echo "try $try $submitted $job node=$node zone=$zone type=$type pool=$pool scheduled_seen=$scheduled deleted before any read" >> "$log"
done
