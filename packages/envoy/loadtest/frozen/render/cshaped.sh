#!/usr/bin/env bash
# render/cshaped.sh <record|control|calibration> <part> [rerun '<kinds>']: one part of c-shaped's
# split as a timed Job, written to $OUT; creates nothing. With rerun, the Job that runs those kinds
# of the part again (ROLE=rerun for the record, the same role for the control and the calibration,
# LIVE_KINDS, the same seed and plan), as the pass text's noise rule asks.
# The run script is the count Jobs' pieces (freeze/shaped/jobs) followed by cshaped-v26.sh at
# CSHAPED_HARNESS with the roster stub spliced in, as the record's make-run.sh builds it. The Job
# runs HEAD against BASE over the record's saved copy (CSHAPED_DUMP, CSHAPED_FILLER, made at
# DUMP_BASE, schema DUMP_SCHEMA), with the posted seed CSHAPED_SEED and the split CSHAPED_SPLIT
# (default: cshaped/split.json at the harness commit), 16 CPU (request = limit), 64 Gi, 300 Gi of
# scratch, the deadline CSHAPED_DEADLINE (seconds, on the Job and its pod), compute class
# CSHAPED_COMPUTE_CLASS and the zone rule (no node in us-west1-b). Every Job of the check
# runs on the machine type CSHAPED_MACHINE_TYPE and the CPU platform CSHAPED_CPU_PLATFORM that the run
# names before its Jobs start: the type (and CSHAPED_POOLS) are preferences, since the manager refuses
# a required machine type or pool, and the run script's PLACE_CPU guard stops a Job on another
# platform before any read; the submitter re-places a Job on another type.
set -euo pipefail
role=${1:?usage: cshaped.sh <record|control|calibration> <part> [rerun <kinds>]} part=${2:?usage: cshaped.sh <role> <part> [rerun <kinds>]}
rerun=${4:-}
if [ -n "${3:-}" ] && { [ "$3" != rerun ] || [ -z "$rerun" ]; }; then echo "cshaped.sh: the third word is rerun, with the kinds" >&2; exit 1; fi
: "${OUT:?OUT names the Job file}" "${HEAD:?}" "${BASE:?}" "${CSHAPED_HARNESS:?}" "${CSHAPED_SEED:?}"
: "${CSHAPED_MACHINE_TYPE:?the run names the machine type}" "${CSHAPED_CPU_PLATFORM:?the run names the CPU platform}"
: "${CSHAPED_DEADLINE:?the run names the deadline of each c-shaped Job}"
[[ $CSHAPED_DEADLINE =~ ^[1-9][0-9]*$ ]] || { echo "cshaped.sh: CSHAPED_DEADLINE '$CSHAPED_DEADLINE' is no number of seconds" >&2; exit 1; }
repo=${REPO_GIT:-/legion/repos/github.com/cybermonklabs/legion/.git}
frozen=$(cd "$(dirname "$0")/.." && pwd)
jobs=$frozen/inputs/freeze/shaped/jobs
: "${COPY_BUCKET:?COPY_BUCKET must name the private object bucket}"
shaped=$frozen/inputs/step2-h14/shaped
DUMP=${CSHAPED_DUMP:-out/infra/infra-7290/record-copy-h4/infra-7290-record-copy-h4-lnzqp-tcrjg/record-copy.dump 1797801823947221 05c23a270a8948edf49c90509d0a81a4a2ffc423d1383683837bb5f332d7d00d}
FILLER=${CSHAPED_FILLER:-out/infra/infra-7290/record-copy-h4/infra-7290-record-copy-h4-lnzqp-tcrjg/filler.json 1797801826493801 7d549f87ff9f579813db131e8b88967f8166c75ae97b8a87a88d226a1189755e}
DUMP_BASE=${DUMP_BASE:-c2d5629723e750109bab17842fb8af5263079aa8}
DUMP_SCHEMA=${DUMP_SCHEMA:-20261220103500}
POOLS=${CSHAPED_POOLS:-nap-pfz8v6bm nap-14yorxh4}
# A compute class of the one named machine type makes the type a fact rather than a preference; the
# default class takes the first family with room.
CLASS=${CSHAPED_COMPUTE_CLASS:-default}
# Every Job of one record goes to one worker, so a record never spans regions.
CLUSTER=${CSHAPED_CLUSTER:-dispatch}
for c in "$HEAD" "$BASE" "$CSHAPED_HARNESS"; do [[ $c =~ ^[0-9a-f]{40}$ ]] || { echo "cshaped.sh: '$c' is no full commit id" >&2; exit 1; }; done
show() { git --git-dir="$repo" show "$CSHAPED_HARNESS:packages/envoy/loadtest/cshaped/$1"; }
split=$(if [ -n "${CSHAPED_SPLIT:-}" ]; then cat "$CSHAPED_SPLIT"; else show split.json; fi | jq -ce .)
jq -e --arg p "$part" '[.parts[] | select(.name == $p)] | length == 1' <<< "$split" > /dev/null || { echo "cshaped.sh: the split has no part $part" >&2; exit 1; }
case $role in
  record | calibration) delays=() ;;
  control) delays=(--env "CONTROL_DELAYS=$(jq -c . "${CSHAPED_CONTROL_DELAYS:-$shaped/control-delays-v28.json}")") ;;
  *) echo "cshaped.sh: role $role does not split" >&2; exit 1 ;;
esac
if [ -n "$rerun" ]; then
  name=cshaped-$role-$part-rerun
  job_role=$role
  [ "$role" != record ] || job_role=rerun
  which=(--env ROLE="$job_role" --env "LIVE_KINDS=$rerun")
else
  name=cshaped-$role-$part
  which=(--env ROLE="$role" --env "SPLIT=$split" --env "SPLIT_PART=$part")
fi
base_newest=$(git --git-dir="$repo" ls-tree --name-only "$BASE" packages/envoy/internal/dispatch/store/migrations/ | sed -n 's|.*/\([0-9]\{14\}\)_.*\.up\.sql$|\1|p' | sort | tail -1)
[ -n "$base_newest" ] || { echo "cshaped.sh: no migration at $BASE" >&2; exit 1; }
pieces=(lib.sh corpus.sh copy.sh gcs.sh copy-restore.sh copy-tools-h6.sh copy-restore-serial.sh kept-settle.sh copy-templates-h6.sh evidence.sh)
declare -A from_commit=([kept-settle.sh]=1 [copy-templates-h6.sh]=1)
piece() { if [ -n "${from_commit[$1]:-}" ]; then show "$1"; else cat "$jobs/$1"; fi; }
run=${OUT%.json}.run.sh
{
  for p in "${pieces[@]}"; do piece "$p"; done
  printf 'CSHAPED_SCRIPT_COMMIT=%s\n' "$CSHAPED_HARNESS"
  show cshaped-v26.sh | python3 -c 'import sys; s = sys.stdin.read(); assert s.count("\nSTUB_ENVOY_SOURCE\n") == 1; sys.stdout.write(s.replace("\nSTUB_ENVOY_SOURCE\n", "\n" + open(sys.argv[1]).read().rstrip("\n") + "\n"))' \
    "$jobs/stub-envoy.py"
} > "$run"
bash -n "$run"
grep -q '^place_cpu() {$' "$run" || { echo "cshaped.sh: cshaped-v26.sh at $CSHAPED_HARNESS has no CPU guard (place_cpu)" >&2; exit 1; }
echo "run script $run sha256=$(sha256sum "$run" | cut -d' ' -f1) from cshaped-v26.sh at $CSHAPED_HARNESS; $name; split $split; base_newest $base_newest; type $CSHAPED_MACHINE_TYPE; cpu '$CSHAPED_CPU_PLATFORM'; deadline $CSHAPED_DEADLINE s"
pg_copy='PG_EXTRA_OPTS=-c shared_buffers=8GB -c effective_cache_size=24GB -c maintenance_work_mem=2GB -c max_wal_size=16GB -c checkpoint_timeout=30min'
(cd "$jobs" && python3 make-job.py "$name" "$run" "$HEAD" --session "${DISPATCH_SESSION_ID:-01a28e10-4f26-7726-ba42-995ba6615cc5}" \
  "${which[@]}" --env "COPY_BUCKET=$COPY_BUCKET" --env SEED="$CSHAPED_SEED" --env BASE="$BASE" --env "PLACE_CPU=$CSHAPED_CPU_PLATFORM" \
  --env HARNESS="$CSHAPED_HARNESS" --env COMMENT_PER_START=one --exclusive-label infra-7290-freeze=timed --env DRY_RUN=0 --env P=CSHAPED-V26 \
  --env "$pg_copy" --env "BASE_NEWEST=$base_newest" --env "DUMP_BASE=$DUMP_BASE" --env "DUMP_SCHEMA=$DUMP_SCHEMA" \
  --env READ=census-r7-jsonl@v2 --env "COPY_SHAPES=$(cat copy-r7-shapes.json)" --env "COPY_READ=$(cat copy-r7-read.jsonl)" \
  --env "COPY_DUMP=$DUMP" --env "COPY_FILLER=$FILLER" "${delays[@]}" --deadline "$CSHAPED_DEADLINE" --cpu 16 --memory 64 --storage 300) > "$OUT.raw"
jq --argjson pools "$(jq -Rc 'split(" ") | map(select(. != ""))' <<< "$POOLS")" --arg type "$CSHAPED_MACHINE_TYPE" --arg class "$CLASS" --arg cluster "$CLUSTER" '.spec.template.metadata.annotations["theorem.dev/cluster"] = $cluster
  | .spec.template.spec.nodeSelector["cloud.google.com/compute-class"] = $class
  | .spec.template.spec.affinity.nodeAffinity = {
      requiredDuringSchedulingIgnoredDuringExecution: {nodeSelectorTerms: [{matchExpressions: [
        {key: "topology.kubernetes.io/zone", operator: "NotIn", values: ["us-west1-b"]}]}]},
      preferredDuringSchedulingIgnoredDuringExecution: [
        {weight: 100, preference: {matchExpressions: [{key: "node.kubernetes.io/instance-type", operator: "In", values: [$type]}]}},
        {weight: 50, preference: {matchExpressions: [{key: "cloud.google.com/gke-nodepool", operator: "In", values: $pools}]}}]}' "$OUT.raw" > "$OUT"
rm "$OUT.raw"
