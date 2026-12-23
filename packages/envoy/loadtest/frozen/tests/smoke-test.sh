#!/usr/bin/env bash
# tests/smoke-test.sh [tools dir]: the smoke's tests, run against the frozen tools in <tools dir>
# (default: this script's parent), on files and the stub cluster (stub/bin) alone:
#   selection     make-smoke.sh over today's full manifest (runs/dryrun-m9/manifest.jsonl) with four
#                 c-limits phase parts and a fifth that repeats one's render line added: every
#                 step 1, c-write and c-lag part, one part per distinct c-limits render line, for
#                 each c-shaped role the part with the smallest est_secs, c-page's two untimed lines
#                 and its shortest timed line that runs a pair (c5), and nothing else, each line as
#                 it was but for not_a_reading; a part of a check with no rule stops it;
#   names         a smoke part's Job is named ...-not-a-reading- and labelled
#                 infra-7290-reading=not-a-reading on the Job and its pod; a full part's is neither;
#                 a smoke Job's end runs no analyzer and the poller's end line says not a reading;
#                 new-run.sh --smoke gives the run the label <LABEL>-smoke;
#   full          the full run's Job files from today's dry run's rendered Jobs are byte for byte
#                 today's (runs/dryrun-m9/specs), and new-run.sh without --smoke keeps every part.
# Prints PASS or each FAIL; exits non-zero on any.
set -uo pipefail
here=$(cd "$(dirname "$0")" && pwd)
tools=$(cd "${1:-$(dirname "$here")}" && pwd)
today=/legion/scratch/tmp/i7290/frozen/runs/dryrun-m9
stub=/legion/scratch/tmp/i7290/frozen/stub
T=$(mktemp -d)
fails=()
f() { fails+=("$*"); }

# ---- selection
{
  jq -c . "$today/manifest.jsonl"
  for phase in lv lb lh lc; do
    jq -nc --arg p "$phase" '{id: ("climits-" + $p), check: "c-limits", part: $p, est_secs: 3000, jobs: 2, chain_secs: 6000, timed: true,
      render: ("bash $FROZEN/render/climits.sh " + $p), log: "cloudlog", end_re: "^IR-(DONE|FAILED) "}'
  done
  jq -nc '{id: "climits-lh-again", check: "c-limits", part: "lh", est_secs: 3000, jobs: 2, chain_secs: 6000, timed: true,
    render: "bash $FROZEN/render/climits.sh lh", log: "cloudlog", end_re: "^IR-(DONE|FAILED) "}'
} > "$T/full.jsonl"
if ! bash "$tools/make-smoke.sh" < "$T/full.jsonl" > "$T/smoke.jsonl" 2> "$T/smoke.err"; then
  f "make-smoke.sh failed: $(cat "$T/smoke.err")"
else
  kept=$(jq -r .id "$T/smoke.jsonl" | paste -sd' ')
  want=$(jq -r 'select(.check == "step1" or .check == "c-write" or .check == "c-lag"
      or .id == "climits" or (.id | IN("climits-lv", "climits-lb", "climits-lh", "climits-lc"))
      or (.id | IN("cshaped-record-c", "cshaped-control-c", "cshaped-calibration-c", "cpage-c5", "cpage-shard", "cpage-ctl7"))) | .id' "$T/full.jsonl" | paste -sd' ')
  [ "$kept" = "$want" ] || f "selection: kept [$kept], want [$want]"
  for role in record control calibration; do
    n=$(jq -s --arg r "$role" 'map(select(.check == "c-shaped" and .role == $r)) | length' "$T/smoke.jsonl")
    [ "$n" = 1 ] || f "selection: $n c-shaped parts of the $role, want 1"
  done
  [ "$(jq -s 'map(select(.check == "c-limits")) | length' "$T/smoke.jsonl")" = 5 ] || f "selection: not every distinct c-limits render line kept once"
  [ "$(jq -s 'map(select(.check == "c-page" and .timed)) | map(.id)' -c "$T/smoke.jsonl")" = '["cpage-c5"]' ] || f "selection: c-page's timed line is not c5"
  jq -e -s 'all(.[]; .not_a_reading == true)' "$T/smoke.jsonl" > /dev/null || f "selection: a kept part is not marked not_a_reading"
  changed=$(jq -c 'del(.not_a_reading)' "$T/smoke.jsonl" | while read -r line; do grep -qxF "$line" "$T/full.jsonl" || echo "$line" | jq -r .id; done | paste -sd' ')
  [ -z "$changed" ] || f "selection: parts changed beyond the mark: $changed"
fi
jq -nc '{id: "c-new-1", check: "c-new", est_secs: 1, timed: true, render: "true"}' | cat "$T/full.jsonl" - > "$T/other.jsonl"
bash "$tools/make-smoke.sh" < "$T/other.jsonl" > /dev/null 2>&1 && f "selection: a check with no smoke rule was dropped silently"

# ---- names, labels, no analyzer
run=$T/names
mkdir -p "$run/ends"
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
bash "$tools/new-run.sh" "$T/newsmoke" /legion/scratch/tmp/i7290/frozen/params-m9-dryrun.conf --smoke > /dev/null 2>&1 || f "names: new-run.sh --smoke failed"
[ "$( (. "$T/newsmoke/run.conf" && echo "$LABEL"))" = dryrun-m9-smoke ] || f "names: new-run.sh --smoke gave the label $( (. "$T/newsmoke/run.conf" && echo "$LABEL"))"
jq -e -s 'length > 0 and all(.[]; .not_a_reading == true)' "$T/newsmoke/manifest.jsonl" > /dev/null 2>&1 || f "names: new-run.sh --smoke wrote parts not marked not_a_reading"

# ---- the full run unchanged
run=$T/full
mkdir -p "$run"
printf 'LABEL=dryrun-m9\nCAP=41\nUNTIMED_CAP=17\nHEAD=h\nBASE=b\n' > "$run/run.conf"
jq -c --arg d "$today/specs" '.render = "cp \($d)/\(.id).rendered.json \"$OUT\""' "$today/manifest.jsonl" > "$run/manifest.jsonl"
PATH=$stub/bin:$PATH STUB_STATE=$T/state2 MANAGER_KUBECONFIG=/dev/null bash -c 'mkdir -p "$STUB_STATE"; bash "$1/submitter.sh" "$2" --dry-run' _ "$tools" "$run" > "$T/full.out" 2>&1 ||
  f "full: the dry run failed: $(tail -2 "$T/full.out")"
n=0
for id in $(jq -r .id "$today/manifest.jsonl"); do
  n=$((n + 1))
  cmp -s "$today/specs/$id.json" "$run/specs/$id.json" || f "full: $id.json differs from today's dry run"
done
[ "$n" = 55 ] || f "full: $n of today's Job files compared, want 55"
bash "$tools/new-run.sh" "$T/newfull" /legion/scratch/tmp/i7290/frozen/params-m9-dryrun.conf > /dev/null 2>&1 || f "full: new-run.sh failed"
(set -a && . /legion/scratch/tmp/i7290/frozen/params-m9-dryrun.conf && bash "$tools/make-manifest.sh") > "$T/direct.jsonl" 2> /dev/null
cmp -s "$T/direct.jsonl" "$T/newfull/manifest.jsonl" || f "full: new-run.sh without --smoke does not keep the manifest as make-manifest.sh writes it"

if [ "${#fails[@]}" = 0 ]; then
  echo "PASS smoke-test: selection [$kept]; names, labels and no analyzer; 55 full Job files byte for byte today's"
  rm -rf "$T"
  exit 0
fi
printf 'FAIL %s\n' "${fails[@]}"
echo "work dir $T"
exit 1
