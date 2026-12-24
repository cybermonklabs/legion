#!/usr/bin/env bash
# prepare-attribution.sh <harness commit> <out dir> [smoke|rowbench|rowbench-parts|rowbench-combine|rowbench-pair]:
# c-shaped's attribution Job, written as <out dir>/job-cshaped-h14-attribution.json, and the run
# script it carries, written as <out dir>/run-cshaped-h14-attribution.sh. It submits nothing;
# place-attribution.sh does. With smoke, the short run before it instead
# (job-cshaped-h14-attribution-smoke.json and its run script): the same Job with one block, three
# pairs, named not-a-reading, which shows that the real logs parse, that each read's matched steps
# meet the db_calls test and that the judging runs end to end. With rowbench, the issue row
# statement's variants under pgbench on the same copy and node shape (job-rowbench.json and
# run-rowbench.sh): the pieces followed by rowbench.sh, a diagnostic named not-a-reading, which
# runs rowbench.py's variants study. With rowbench-parts and rowbench-combine, the same Job runs its
# parts or combine study (job-rowbench-parts.json and run-rowbench-parts.sh, or the combine ones).
# With rowbench-pair, the pieces followed by rowbench-pair.sh (job-rowbench-pair.json and
# run-rowbench-pair.sh): the pair study of the fixed head SOURCE and, where PREV is given, the head
# before the fix (40-hex commits, given in the environment) against the base main 661f4488, for two
# readers, on the same copy and node shape.
#
# The run script is the count Jobs' pieces followed by cshaped-v26.sh at the harness commit, with
# the stub's source spliced in, as the record's make-run.sh builds it. The pieces, make-job.py and
# the copy's shapes and read are the frozen set's copies of freeze/shaped/jobs at FROZEN, read from
# the git repository this script is in, as is the harness commit. The Job is the record's (pr95z)
# timed Job: the head f92bfee3 against the base 16c11456 over the record's saved copy
# (lnzqp), 16 CPU (request = limit), 64 Gi, 300 Gi of scratch, the timed label with its
# anti-affinity, the compute class default and the zone rule (no node in us-west1-b). It runs the
# minute kind alone (ROLE=rerun, LIVE_KINDS=minute) as 18 attribution blocks with the posted seed.
# The cluster's admission refuses a required machine type, family, pool or host, so the record's
# machine type (c4d-highmem-96) and pool (nap-pfz8v6bm) are preferences.
set -euo pipefail
usage='usage: prepare-attribution.sh <harness commit> <out dir> [smoke|rowbench|rowbench-parts|rowbench-combine|rowbench-pair]'
commit=${1:?$usage} out=${2:?$usage}
[[ $commit =~ ^[0-9a-f]{40}$ ]] || { echo "prepare-attribution.sh: '$commit' is no full commit id" >&2; exit 1; }
[ -d "$out" ] || { echo "prepare-attribution.sh: no directory $out" >&2; exit 1; }
H14=f92bfee3e6f798ee412ce83ff5279e60cfc417ab
BASE=16c114567a3ccfe59a8850ad2d3a5793959e2a5b
source=$H14 base=$BASE study='' extra=()
case ${3:-} in
  '') name=cshaped-h14-attribution file=cshaped-h14-attribution BLOCKS=18 deadline=86400 tail=cshaped-v26.sh ;;
  smoke) name=cshaped-h14-attribution-smoke-not-a-reading file=cshaped-h14-attribution-smoke BLOCKS=1 deadline=14400 tail=cshaped-v26.sh ;;
  rowbench) name=rowbench-not-a-reading file=rowbench deadline=14400 tail=rowbench.sh study=variants ;;
  rowbench-parts) name=rowbench-parts-not-a-reading file=rowbench-parts deadline=7200 tail=rowbench.sh study=parts ;;
  rowbench-combine) name=rowbench-combine-not-a-reading file=rowbench-combine deadline=7200 tail=rowbench.sh study=combine ;;
  rowbench-pair)
    name=rowbench-pair-not-a-reading file=rowbench-pair deadline=7200 tail=rowbench-pair.sh study=pair
    [[ ${SOURCE:-} =~ ^[0-9a-f]{40}$ ]] || { echo "prepare-attribution.sh: rowbench-pair needs SOURCE, the full commit id of the fixed head, not '${SOURCE:-}'" >&2; exit 1; }
    [[ ${PREV:-} =~ ^([0-9a-f]{40})?$ ]] || { echo "prepare-attribution.sh: PREV, the head before the fix, is optional but must be a full commit id, not '$PREV'" >&2; exit 1; }
    source=$SOURCE base=661f4488c11ead22747c944c60f69a0f1e25e5e8
    [ -z "${PREV:-}" ] || extra=(--env "PREV=$PREV") ;;
  *) echo "prepare-attribution.sh: '$3' is none of smoke, rowbench, rowbench-parts, rowbench-combine and rowbench-pair" >&2; exit 1 ;;
esac
: "${DISPATCH_SESSION_ID:?the Job names the session its failures report to}"
here=$(cd "$(dirname "$0")" && pwd)
FROZEN=2845130491e13d83a41ff376e613a553bae94c48
jobs=packages/envoy/loadtest/frozen/inputs/freeze/shaped/jobs
SEED=15993632327669348462
DUMP='out/infra/infra-7290/record-copy-h4/infra-7290-record-copy-h4-lnzqp-tcrjg/record-copy.dump 1797801823947221 05c23a270a8948edf49c90509d0a81a4a2ffc423d1383683837bb5f332d7d00d'
FILLER='out/infra/infra-7290/record-copy-h4/infra-7290-record-copy-h4-lnzqp-tcrjg/filler.json 1797801826493801 7d549f87ff9f579813db131e8b88967f8166c75ae97b8a87a88d226a1189755e'
pg_copy='PG_EXTRA_OPTS=-c shared_buffers=8GB -c effective_cache_size=24GB -c maintenance_work_mem=2GB -c max_wal_size=16GB -c checkpoint_timeout=30min'

show() { git -C "$here" show "$commit:packages/envoy/loadtest/cshaped/$1"; }
frozen() { git -C "$here" show "$FROZEN:$jobs/$1"; }
git -C "$here" cat-file -e "$FROZEN^{commit}" 2> /dev/null ||
  { echo "prepare-attribution.sh: the repository of $here holds no $FROZEN (origin's legion/INFRA-7290.cshaped-split)" >&2; exit 1; }
needs=attribution-statements.txt
[ "$tail" = cshaped-v26.sh ] || needs=rowbench.py
show "$needs" > /dev/null || { echo "prepare-attribution.sh: $commit holds no cshaped/$needs" >&2; exit 1; }
[ "$tail" != rowbench-pair.sh ] || show "$tail" > /dev/null || { echo "prepare-attribution.sh: $commit holds no cshaped/$tail" >&2; exit 1; }
inputs=$(mktemp -d)
trap 'rm -rf "$inputs"' EXIT
for f in make-job.py copy-r7-shapes.json copy-r7-read.jsonl stub-envoy.py; do frozen "$f" > "$inputs/$f"; done
pieces=(lib.sh corpus.sh copy.sh gcs.sh copy-restore.sh copy-tools-h6.sh copy-restore-serial.sh kept-settle.sh copy-templates-h6.sh evidence.sh)
declare -A from_commit=([kept-settle.sh]=1 [copy-templates-h6.sh]=1)
piece() { if [ -n "${from_commit[$1]:-}" ]; then show "$1"; else frozen "$1"; fi; }
run=$out/run-$file.sh
{
  for p in "${pieces[@]}"; do piece "$p"; done
  printf 'CSHAPED_SCRIPT_COMMIT=%s\n' "$commit"
  if [ "$tail" = cshaped-v26.sh ]; then
    show cshaped-v26.sh | python3 -c 'import sys; s = sys.stdin.read(); assert s.count("\nSTUB_ENVOY_SOURCE\n") == 1; sys.stdout.write(s.replace("\nSTUB_ENVOY_SOURCE\n", "\n" + open(sys.argv[1]).read().rstrip("\n") + "\n"))' \
      "$inputs/stub-envoy.py"
  else
    show "$tail"
  fi
} > "$run"
bash -n "$run"
for p in "${pieces[@]}"; do echo "piece $p $(piece "$p" | sha256sum | cut -d' ' -f1)${from_commit[$p]:+ (at $commit)}"; done
[ "$tail" != cshaped-v26.sh ] || echo "piece stub-envoy.py $(sha256sum "$inputs/stub-envoy.py" | cut -d' ' -f1)"
echo "wrote $run $(sha256sum "$run" | cut -d' ' -f1) from $tail at $commit"

job=$out/job-$file.json
if [ -n "$study" ]; then
  lead=(--env ROWBENCH_SEED=$SEED --env ROWBENCH_STUDY=$study "${extra[@]}") role=(--env P=ROWBENCH)
else
  lead=(--env ROLE=rerun --env LIVE_KINDS=minute --env ATTRIBUTION_BLOCKS=$BLOCKS --env SEED=$SEED)
  role=(--env COMMENT_PER_START=one --env DRY_RUN=0 --env P=CSHAPED-V26)
fi
(cd "$inputs" && python3 make-job.py "$name" "$run" "$source" --session "$DISPATCH_SESSION_ID" "${lead[@]}" --env BASE=$base \
  --env HARNESS="$commit" --exclusive-label infra-7290-freeze=timed "${role[@]}" \
  --env "$pg_copy" --env BASE_NEWEST=20261222051742 --env DUMP_BASE=c2d5629723e750109bab17842fb8af5263079aa8 --env DUMP_SCHEMA=20261220103500 \
  --env READ=census-r7-jsonl@v2 --env "COPY_SHAPES=$(cat copy-r7-shapes.json)" --env "COPY_READ=$(cat copy-r7-read.jsonl)" \
  --env "COPY_DUMP=$DUMP" --env "COPY_FILLER=$FILLER" --deadline "$deadline" --cpu 16 --memory 64 --storage 300) > "$job.raw"
filter='.spec.template.metadata.annotations["theorem.dev/cluster"] = "dispatch"
  | .spec.template.spec.affinity.nodeAffinity = {
      requiredDuringSchedulingIgnoredDuringExecution: {nodeSelectorTerms: [{matchExpressions: [
        {key: "topology.kubernetes.io/zone", operator: "NotIn", values: ["us-west1-b"]}]}]},
      preferredDuringSchedulingIgnoredDuringExecution: [
        {weight: 100, preference: {matchExpressions: [{key: "node.kubernetes.io/instance-type", operator: "In", values: ["c4d-highmem-96"]}]}},
        {weight: 50, preference: {matchExpressions: [{key: "cloud.google.com/gke-nodepool", operator: "In", values: ["nap-pfz8v6bm"]}]}}]}'
jq "$filter" "$job.raw" > "$job"
rm "$job.raw"
echo "wrote $job $(sha256sum "$job" | cut -d' ' -f1)"
