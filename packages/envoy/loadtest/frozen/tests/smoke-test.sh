#!/usr/bin/env bash
# Usage: tests/smoke-test.sh [tools dir]
# Stored deployment output would make these checks depend on another run's files.
set -uo pipefail
here=$(cd "$(dirname "$0")" && pwd)
tools=$(cd "${1:-$(dirname "$here")}" && pwd)
stub=$tools/stub
T=$(mktemp -d)
fails=()
f() { fails+=("$*"); }
report() { printf 'FAIL %s\n' "${fails[@]}"; echo "work dir $T"; exit 1; }
stop() { f "fixture: $*"; report; }
export FROZEN=$tools LOADGEN=/bin/true
export COPY_BUCKET=example-frozen-bucket
# Each of these, left in the caller's environment, would change what the tools select or render.
unset CPAGE_DIR CSHAPED_SPLIT CSHAPED_CONTROL_DELAYS CSHAPED_DEADLINE

R=$T/repo
g() { /usr/bin/git -C "$R" -c user.name=t -c user.email=t "$@"; }
sources=$R/packages/envoy/loadtest/cshaped
migrations=$R/packages/envoy/internal/dispatch/store/migrations
mkdir -p "$sources" "$migrations"
cp "$here"/../../cshaped/{split.json,kept-settle.sh,copy-templates-h6.sh,cshaped-v26.sh} "$sources"/ || stop "the checkout lacks a c-shaped source"
touch "$migrations/20260101000000_fixture.up.sql"
g init -q && g add -A && g commit -qm harness || stop "the harness commit was not made"
harness=$(g rev-parse HEAD)
g commit -q --allow-empty -m base || stop "the base commit was not made"
base=$(g rev-parse HEAD)
export REPO_GIT=$R/.git

params=$T/params.conf
zeros=$(printf '0%.0s' {1..64})
{
  cat "$tools/params-m9-dryrun.conf"
  printf '%s\n' LIMITS_SCRIPTS=0e6dc71787042d74cf6ec774083e5f2adc372062 "LIMITS_COPY='t/copy.tar.zst 1 $zeros'" \
    'LIMITS_INPUTS=${FROZEN:?}/inputs/copy/b1.inputs' CSHAPED_DEADLINE=43200 "V1SAME6916_COPY='t/copy6916.tar.zst 1 $zeros'" \
    V1SAME6916_MEASURE=e4054db2fbaaac867fff77292e6e7edd874a7039 'V1SAME6916_INPUTS=${FROZEN:?}/inputs/copy/c6916/inputs' \
    SEED_TREE=f98ad18bfd4b4450651e43e4d316429197eb8cc0 "BASE=$base" "CSHAPED_HARNESS=$harness" \
    "CSHAPED_DUMP='t/record-copy.dump 1 $zeros'" "CSHAPED_FILLER='t/filler.json 2 $zeros'" \
    DUMP_BASE=ccd91893fa34555c182f7d76a900ce083359971d DUMP_SCHEMA=20251231000000 "CSHAPED_POOLS='pool-a pool-b'" CSHAPED_CLUSTER=cluster-a
} > "$params"
(set -a && . "$params" && bash "$tools/make-manifest.sh") > "$T/direct.jsonl" 2> "$T/manifest.err" ||
  stop "make-manifest.sh failed: $(tail -1 "$T/manifest.err")"
n=$(jq -s length "$T/direct.jsonl")
[ "$n" = 69 ] || stop "make-manifest.sh writes $n parts, want 69"

{
  cat "$T/direct.jsonl"
  jq -c 'select(.id == "climits-lh") | .id = "climits-lh-again"' "$T/direct.jsonl"
} > "$T/full.jsonl"
if ! bash "$tools/make-smoke.sh" < "$T/full.jsonl" > "$T/smoke.jsonl" 2> "$T/smoke.err"; then
  f "make-smoke.sh failed: $(cat "$T/smoke.err")"
else
  kept=$(jq -r .id "$T/smoke.jsonl" | paste -sd' ')
  want=$(jq -r 'select(.check == "step1" or .check == "c-write" or .check == "c-lag" or .check == "c-v1-same"
      or (.id | IN("climits-lv", "climits-lb", "climits-lh", "climits-lc"))
      or (.id | IN("cshaped-record-c", "cshaped-control-c", "cshaped-calibration-c", "cpage-c5", "cpage-shard", "cpage-ctl7"))) | .id' "$T/full.jsonl" | paste -sd' ')
  for role in record control calibration; do
    n=$(jq -s --arg r "$role" 'map(select(.check == "c-shaped" and .role == $r)) | length' "$T/smoke.jsonl")
    [ "$n" = 1 ] || f "selection: $n c-shaped parts of the $role, want 1"
  done
  [ "$(jq -s 'map(select(.check == "c-limits")) | length' "$T/smoke.jsonl")" = 4 ] || f "selection: not every distinct c-limits render line kept once"
  [ "$(jq -s 'map(select(.check == "c-page" and .timed)) | map(.id)' -c "$T/smoke.jsonl")" = '["cpage-c5"]' ] || f "selection: c-page's timed line is not c5"
  [ "$kept" = "$want" ] || f "selection: kept [$kept], want [$want]"
  n=$(jq -s length "$T/smoke.jsonl")
  [ "$n" = 33 ] || f "selection: $n parts kept, want 33"
  jq -e -s 'all(.[]; .not_a_reading == true)' "$T/smoke.jsonl" > /dev/null || f "selection: a kept part is not marked not_a_reading"
  changed=$(jq -c 'del(.not_a_reading)' "$T/smoke.jsonl" | while read -r line; do grep -qxF "$line" "$T/full.jsonl" || echo "$line" | jq -r .id; done | paste -sd' ')
  [ -z "$changed" ] || f "selection: parts changed beyond the mark: $changed"
fi
jq -nc '{id: "c-new-1", check: "c-new", est_secs: 1, timed: true, render: "true"}' | cat "$T/full.jsonl" - > "$T/other.jsonl"
bash "$tools/make-smoke.sh" < "$T/other.jsonl" > /dev/null 2>&1 && f "selection: a check with no smoke rule was dropped silently"

run=$T/names
mkdir -p "$run/ends"
printf '%s' "$COPY_BUCKET" | sha256sum | cut -c1-64 > "$run/copy-bucket.sha256"
printf 'LABEL=t-smoke\nCAP=4\nUNTIMED_CAP=4\nHEAD=h\nBASE=b\n' > "$run/run.conf"
{
  jq -nc --arg r "bash $stub/render.sh 2 Complete gcs" --arg a "touch $T/analyzed-marker" \
    '{id: "cshaped-calibration-c", check: "c-shaped", timed: true, chain_secs: 2, render: $r, log: "gcs", analyze: $a, not_a_reading: true}'
  jq -nc --arg r "bash $stub/render.sh 2 Complete gcs" '{id: "full-part", check: "c-stub", timed: true, chain_secs: 1, render: $r, log: "gcs"}'
} > "$run/manifest.jsonl"
export STUB_STATE=$T/state STUB_RUN=$run PATH=$stub/bin:$PATH MANAGER_KUBECONFIG=/dev/null CLOUDLOG=$stub/cloudlog.sh POLL_SECONDS=1 LOG_SETTLE_SECONDS=1
mkdir -p "$STUB_STATE"
bash "$tools/submitter.sh" "$run" --dry-run > "$T/names.out" 2>&1 || f "names: the dry run failed: $(tail -3 "$T/names.out")"
s=$run/specs/cshaped-calibration-c.json
[[ $(jq -r .metadata.generateName "$s" 2> /dev/null) == infra-7290-t-smoke-cshaped-calibration-c*-not-a-reading- ]] || f "names: the smoke Job is named $(jq -r .metadata.generateName "$s" 2> /dev/null)"
[ "$(jq -r '[.metadata.labels["infra-7290-reading"], .spec.template.metadata.labels["infra-7290-reading"]] | join(" ")' "$s" 2> /dev/null)" = "not-a-reading not-a-reading" ] ||
  f "names: the smoke Job's and pod's labels are $(jq -c '[.metadata.labels, .spec.template.metadata.labels]' "$s" 2> /dev/null)"
s=$run/specs/full-part.json
[ "$(jq -r .metadata.generateName "$s" 2> /dev/null)" = infra-7290-t-smoke-full-part- ] || f "names: the full Job is named $(jq -r .metadata.generateName "$s" 2> /dev/null)"
jq -e '.metadata.labels["infra-7290-reading"] == null and .spec.template.metadata.labels["infra-7290-reading"] == null' "$s" > /dev/null 2>&1 || f "names: the full Job carries a not-a-reading label"
rm -rf "$run/specs" "$run/dryrun" "$run/dryrun.log" "$run/submitter.lock"
bash "$tools/poller.sh" "$run" > /dev/null 2>&1 &
poller=$!
bash "$tools/submitter.sh" "$run" > /dev/null 2>&1 &
submitter=$!
for _ in $(seq 1 60); do [ -f "$run/submitter.done" ] && break; sleep 1; done
kill "$poller" "$submitter" 2> /dev/null
wait "$poller" "$submitter" 2> /dev/null
job=$(jq -r 'select(.id == "cshaped-calibration-c") | .job' "$run/submitted.jsonl" 2> /dev/null)
[ -f "$run/submitter.done" ] && [ -n "$job" ] || f "names: the smoke run did not end ($(tail -2 "$run/submitter.log" 2> /dev/null))"
[ ! -e "$T/analyzed-marker" ] || f "names: an analyzer ran on a smoke Job's end"
[ "$(cat "$run/ends/$job.analyzed" 2> /dev/null)" = "not-a-reading: kept, not analyzed" ] || f "names: the smoke end is marked $(cat "$run/ends/$job.analyzed" 2> /dev/null)"
grep -q "end $job .*(not a reading)" "$run/poller.log" 2> /dev/null || f "names: the poller's end line does not say not a reading"
jq -e '.not_a_reading == true and .log.whole == true' "$run/ends/$job.json" > /dev/null 2>&1 || f "names: the smoke end file lacks its mark or its whole log"
unset STUB_STATE STUB_RUN MANAGER_KUBECONFIG CLOUDLOG POLL_SECONDS LOG_SETTLE_SECONDS
PATH=${PATH#"$stub/bin:"}
bash "$tools/new-run.sh" "$T/newsmoke" "$params" --smoke > /dev/null 2>&1 || f "names: new-run.sh --smoke failed"
[ "$( (. "$T/newsmoke/run.conf" && echo "$LABEL"))" = dryrun-m9-smoke ] || f "names: new-run.sh --smoke gave the label $( (. "$T/newsmoke/run.conf" && echo "$LABEL"))"
jq -e -s 'length > 0 and all(.[]; .not_a_reading == true)' "$T/newsmoke/manifest.jsonl" > /dev/null 2>&1 || f "names: new-run.sh --smoke wrote parts not marked not_a_reading"
cmp -s "$T/smoke.jsonl" "$T/newsmoke/manifest.jsonl" || f "names: new-run.sh --smoke does not keep the parts as make-smoke.sh writes them"

jobs=$tools/inputs/freeze/shaped/jobs
mkdir -p "$T/cshaped"
python3 - "$T/cshaped/want.run.sh" "CSHAPED_SCRIPT_COMMIT=$harness" "$sources/cshaped-v26.sh" "$jobs/stub-envoy.py" \
  "$jobs"/{lib.sh,corpus.sh,copy.sh,gcs.sh,copy-restore.sh,copy-tools-h6.sh,copy-restore-serial.sh} \
  "$sources"/{kept-settle.sh,copy-templates-h6.sh} "$jobs/evidence.sh" << 'PY' || stop "the c-shaped run script was not assembled"
import pathlib
import sys

out, commit, script, stub, *pieces = sys.argv[1:]
read = lambda path: pathlib.Path(path).read_bytes()
before, after = read(script).split(b"\nSTUB_ENVOY_SOURCE\n")
whole = [read(piece) for piece in pieces] + [commit.encode(), b"\n", before, b"\n", read(stub).rstrip(b"\n"), b"\n", after]
pathlib.Path(out).write_bytes(b"".join(whole))
PY
deadlines() { jq -c '[.spec.activeDeadlineSeconds, .spec.template.spec.activeDeadlineSeconds]' "$1" 2> /dev/null; }
# Gzip timestamps can differ even when the uncompressed payload bytes are identical.
payload() { jq -r '.spec.template.spec.containers[0].env[] | select(.name == "RUN_SCRIPT_GZ") | .value' "$1" | base64 -d | gunzip; }
undated() { jq -S 'del(.spec.activeDeadlineSeconds, .spec.template.spec.activeDeadlineSeconds) | .spec.template.spec.containers[0].env |= map(select(.name != "RUN_SCRIPT_GZ"))' "$1"; }
carries() {
  (set -a && . "$params" && jq -e --arg role "$2" --arg part "$3" --slurpfile split "$sources/split.json" \
    --slurpfile delays "$tools/inputs/step2-h14/shaped/control-delays-v28.json" \
    --arg shapes "$(cat "$jobs/copy-r7-shapes.json")" --arg read "$(cat "$jobs/copy-r7-read.jsonl")" '
    .spec.template as $pod
    | ($pod.spec.containers[0].env | map({(.name): .value}) | add | del(.RUN_SCRIPT_GZ)
        | .SPLIT |= fromjson | if .CONTROL_DELAYS then .CONTROL_DELAYS |= fromjson else . end) as $args
    | ($args == ({SOURCE: env.HEAD, POD_NAME: null, NODE_NAME: null, LANG: "C.UTF-8", ROLE: $role, SPLIT: $split[0], SPLIT_PART: $part,
          SEED: env.CSHAPED_SEED, BASE: env.BASE, COPY_BUCKET: env.COPY_BUCKET, PLACE_CPU: env.CSHAPED_CPU_PLATFORM, HARNESS: env.CSHAPED_HARNESS, COMMENT_PER_START: "one",
          DRY_RUN: "0", P: "CSHAPED-V26", BASE_NEWEST: "20260101000000", DUMP_BASE: env.DUMP_BASE, DUMP_SCHEMA: env.DUMP_SCHEMA,
          PG_EXTRA_OPTS: "-c shared_buffers=8GB -c effective_cache_size=24GB -c maintenance_work_mem=2GB -c max_wal_size=16GB -c checkpoint_timeout=30min",
          READ: "census-r7-jsonl@v2", COPY_SHAPES: $shapes, COPY_READ: $read, COPY_DUMP: env.CSHAPED_DUMP, COPY_FILLER: env.CSHAPED_FILLER}
        + (if $role == "control" then {CONTROL_DELAYS: $delays[0]} else {} end)))
      and ($pod.metadata.annotations["theorem.dev/cluster"] == env.CSHAPED_CLUSTER)
      and ($pod.spec.nodeSelector == {"cloud.google.com/compute-class": env.CSHAPED_COMPUTE_CLASS})
      and ($pod.spec.affinity.nodeAffinity == {
        requiredDuringSchedulingIgnoredDuringExecution: {nodeSelectorTerms: [{matchExpressions: [
          {key: "topology.kubernetes.io/zone", operator: "NotIn", values: ["us-west1-b"]}]}]},
        preferredDuringSchedulingIgnoredDuringExecution: [
          {weight: 100, preference: {matchExpressions: [{key: "node.kubernetes.io/instance-type", operator: "In", values: [env.CSHAPED_MACHINE_TYPE]}]}},
          {weight: 50, preference: {matchExpressions: [{key: "cloud.google.com/gke-nodepool", operator: "In", values: ["pool-a", "pool-b"]}]}}]})
      and ($pod.spec.containers[0].resources | .requests == .limits and .requests.cpu == "16" and .requests.memory == "64Gi")
      and ($pod.spec.volumes[0].ephemeral.volumeClaimTemplate.spec.resources.requests.storage == "300Gi")' "$1") > /dev/null 2>&1
}
n=0
while IFS=$'\t' read -r id role part render; do
  now=$T/cshaped/$id.json
  if ! (set -a && . "$params" && OUT=$now bash -c "$render") > "$T/cshaped/$id.log" 2>&1; then
    f "full: $id does not render: $(tail -1 "$T/cshaped/$id.log")"
    continue
  fi
  n=$((n + 1))
  [ "$(deadlines "$now")" = "[43200,43200]" ] || f "full: $id's deadlines are $(deadlines "$now"), want 43200 on the Job and its pod"
  carries "$now" "$role" "$part" || f "full: $id's Job does not hold its part's arguments, placement and size"
  payload "$now" | cmp -s - "$T/cshaped/want.run.sh" || f "full: $id's run script is not the one its sources make"
done < <(jq -r 'select(.check == "c-shaped") | [.id, .role, .split_part, .render] | @tsv' "$T/direct.jsonl")
[ "$n" = 9 ] || f "full: $n of the nine c-shaped parts compared"
(set -a && . "$params" && CSHAPED_DEADLINE=21600 OUT=$T/cshaped/d21600.json bash "$tools/render/cshaped.sh" record b) > /dev/null 2>&1
[ "$(deadlines "$T/cshaped/d21600.json")" = "[21600,21600]" ] || f "full: with CSHAPED_DEADLINE=21600 the deadlines are $(deadlines "$T/cshaped/d21600.json")"
[ "$(undated "$T/cshaped/cshaped-record-b.json")" = "$(undated "$T/cshaped/d21600.json")" ] && payload "$T/cshaped/d21600.json" | cmp -s - "$T/cshaped/want.run.sh" ||
  f "full: CSHAPED_DEADLINE=21600 changes more than the two deadlines"
grep -v '^CSHAPED_DEADLINE=' "$params" > "$T/params-no-deadline.conf"
(set -a && . "$T/params-no-deadline.conf" && OUT=$T/cshaped/nodeadline.json bash "$tools/render/cshaped.sh" record b) > /dev/null 2>&1 &&
  f "full: the renderer took params that name no CSHAPED_DEADLINE"
bash "$tools/new-run.sh" "$T/nodeadline" "$T/params-no-deadline.conf" > /dev/null 2>&1 && f "full: new-run.sh took params that name no CSHAPED_DEADLINE"

run=$T/full
mkdir -p "$run" "$T/rendered" "$T/want"
printf 'LABEL=dryrun-m9\nCAP=41\nUNTIMED_CAP=17\nHEAD=h\nBASE=b\n' > "$run/run.conf"
printf '%s' "$COPY_BUCKET" | sha256sum | cut -c1-64 > "$run/copy-bucket.sha256"
while IFS=$'\t' read -r id timed; do
  case $id in
    cshaped-*) cp "$T/cshaped/$id.json" "$T/rendered/$id.json" ;;
    *) OUT=$T/rendered/$id.json bash "$stub/render.sh" 2 Complete cloudlog ;;
  esac || stop "$id has no rendered Job"
  # A part that keeps every other pod off its machine still does once the submitter labelled it.
  alone='[]'
  if [ "$id" = climits-lh ]; then
    alone='[{"labelSelector":{},"topologyKey":"kubernetes.io/hostname"}]'
    jq --argjson alone "$alone" '.spec.template.spec.affinity.podAntiAffinity.requiredDuringSchedulingIgnoredDuringExecution = $alone' \
      "$T/rendered/$id.json" > "$T/alone.json" && mv "$T/alone.json" "$T/rendered/$id.json" || stop "$id takes no machine rule"
  fi
  jq --arg id "$id" --argjson timed "$timed" --argjson alone "$alone" '
    .metadata.generateName = "infra-7290-dryrun-m9-\($id)-"
    | .metadata.labels["infra-7290-frozen-run"] = "dryrun-m9" | .metadata.labels["infra-7290-frozen-id"] = $id
    | .spec.template.metadata.labels["infra-7290-frozen-run"] = "dryrun-m9" | .spec.template.metadata.labels["infra-7290-frozen-id"] = $id
    | if $timed then
        .spec.template.metadata.labels["infra-7290-freeze"] = "timed"
        | .spec.template.spec.affinity.podAntiAffinity.requiredDuringSchedulingIgnoredDuringExecution = [
            {labelSelector: {matchLabels: {"infra-7290-freeze": "timed"}}, topologyKey: "kubernetes.io/hostname"}] + $alone
      else . end' "$T/rendered/$id.json" > "$T/want/$id.json" || stop "$id has no wanted Job file"
done < <(jq -r '[.id, .timed] | @tsv' "$T/direct.jsonl")
jq -c --arg d "$T/rendered" '.render = "cp \($d)/\(.id).json \"$OUT\""' "$T/direct.jsonl" > "$run/manifest.jsonl"
PATH=$stub/bin:$PATH STUB_STATE=$T/state2 MANAGER_KUBECONFIG=/dev/null bash -c 'mkdir -p "$STUB_STATE"; bash "$1/submitter.sh" "$2" --dry-run' _ "$tools" "$run" > "$T/full.out" 2>&1 ||
  f "full: the dry run failed: $(tail -2 "$T/full.out")"
n=0
for id in $(jq -r .id "$T/direct.jsonl"); do
  n=$((n + 1))
  cmp -s "$T/want/$id.json" "$run/specs/$id.json" || f "full: $id.json is not its rendered Job with the run's name and labels"
done
[ "$n" = 69 ] || f "full: $n Job files compared, want 69"
bash "$tools/new-run.sh" "$T/newfull" "$params" > /dev/null 2>&1 || f "full: new-run.sh failed"
cmp -s "$T/direct.jsonl" "$T/newfull/manifest.jsonl" || f "full: new-run.sh without --smoke does not keep the manifest as make-manifest.sh writes it"

[ "${#fails[@]}" = 0 ] || report
echo "PASS smoke-test: selection [$kept]; names, labels and no analyzer; nine c-shaped Jobs and their deadline; $n full Job files byte for byte"
rm -rf "$T"
