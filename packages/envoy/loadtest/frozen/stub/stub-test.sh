#!/usr/bin/env bash
# stub-test.sh: poller.sh and submitter.sh end to end against the stub manager, worker, GCS and
# Cloud Logging (stub/bin, stub/cloudlog.sh), with both killed (SIGKILL) mid-run and started again.
# Six parts and one analyzer's re-run, CAP=2 timed and UNTIMED_CAP=1; two parts that name a machine
# type and CPU platform (p2, checked from outside; p6, whose run script's guard stops it), on stub
# nodes of which one is of another type and one of another platform; a Job created by a submitter that
# stopped before writing its line (adopted); a Job whose end file a stopped poller wrote before its
# delete; a Job the manager forgets at its end; a Cloud Logging log with no end line (whole once it
# holds still). Prints PASS or each FAIL line; exits non-zero on any.
set -uo pipefail
here=$(cd "$(dirname "$0")" && pwd)
frozen=$(dirname "$here")
T=$(mktemp -d)
RUN=$T/run STATE=$T/state
mkdir -p "$RUN/ends" "$STATE"
export STUB_STATE=$STATE STUB_RUN=$RUN STUB_CAP=2 PATH=$here/bin:$PATH MANAGER_KUBECONFIG=/dev/null CLOUDLOG=$here/cloudlog.sh
export POLL_SECONDS=2 LOG_SETTLE_SECONDS=4 PLACE_BACKOFF_SECONDS=0
export COPY_BUCKET=example-frozen-bucket
printf '%s' "$COPY_BUCKET" | sha256sum | cut -c1-64 > "$RUN/copy-bucket.sha256"
cat > "$RUN/run.conf" << 'EOF'
LABEL=stubtest
CAP=2
UNTIMED_CAP=1
HEAD=0000000000000000000000000000000000000001
BASE=0000000000000000000000000000000000000002
EOF
r="bash $here/render.sh"
place='{"type": "c4d-highmem-96", "cpu": "AMD EPYC 9B45"}'
{
  jq -nc --arg r "$r 12 Complete gcs" '{id: "p1", check: "c-stub", part: "one", chain_secs: 100, timed: true, render: $r, log: "gcs"}'
  jq -nc --arg r "$r 14 Complete cloudlog" --arg a "bash $here/analyze-once.sh" --argjson place "$place" '{id: "p2", check: "c-stub", part: "two", chain_secs: 500, timed: true, render: $r, log: "cloudlog", end_re: "^EVIDENCE ", evidence_re: "^EVIDENCE ", analyze: $a, place: $place}'
  jq -nc --arg r "$r 6 Failed gcs vanish" '{id: "p3", check: "c-stub", part: "three", chain_secs: 300, timed: true, render: $r, log: "gcs"}'
  jq -nc --arg r "$r 4 Complete gcs" '{id: "p4", check: "c-stub", part: "four", chain_secs: 50, timed: false, render: $r, log: "gcs"}'
  jq -nc --arg r "$r 14 Complete cloudlog" '{id: "p5", check: "c-stub", part: "five", chain_secs: 200, timed: true, render: $r, log: "cloudlog"}'
  jq -nc --arg r "$r 14 Complete gcs guard" --argjson place "$place" '{id: "p6", check: "c-stub", part: "six", chain_secs: 400, timed: true, render: $r, log: "gcs", place: $place}'
} > "$RUN/manifest.jsonl"

# A create whose line the submitter never wrote: p1's Job, made before the submitter starts.
OUT=$T/p1.json bash "$here/render.sh" 12 Complete gcs
jq '.metadata.generateName = "infra-7290-stubtest-p1-" | .metadata.labels += {"infra-7290-frozen-run": "stubtest", "infra-7290-frozen-id": "p1"}
  | .spec.template.metadata.labels += {"infra-7290-frozen-run": "stubtest", "infra-7290-frozen-id": "p1", "infra-7290-freeze": "timed"}' "$T/p1.json" > "$T/p1l.json"
adopted=$(KUBECONFIG=x kubectl create -f "$T/p1l.json" -o name)
adopted=${adopted#job.batch/}
# A Job with an end file and no delete: an earlier poller stopped between the two.
OUT=$T/p0.json bash "$here/render.sh" 600 Complete cloudlog
jq '.metadata.generateName = "infra-7290-stubtest-p0-" | .metadata.labels += {"infra-7290-frozen-run": "stubtest", "infra-7290-frozen-id": "p0"}' "$T/p0.json" > "$T/p0l.json"
stale=$(KUBECONFIG=x kubectl create -f "$T/p0l.json" -o name)
stale=${stale#job.batch/}
jq -nc --arg j "$stale" '{id: "p0", job: $j, check: "c-stub", timed: false, log: "cloudlog", submitted_at: "2026-12-23T00:00:00Z"}' > "$RUN/submitted.jsonl"
jq -n --arg j "$stale" '{job: $j, conditions: "Complete"}' > "$RUN/ends/$stale.json"
echo none > "$RUN/ends/$stale.analyzed"

start() {
  setsid nohup bash "$frozen/poller.sh" "$RUN" > "$T/poller.out" 2>&1 < /dev/null &
  setsid nohup bash "$frozen/submitter.sh" "$RUN" > "$T/submitter.out" 2>&1 < /dev/null &
}
start
sleep 7
pkill -KILL -f "poller.sh $RUN"
pkill -KILL -f "submitter.sh $RUN"
echo "killed both at $(date -u +%T)" >> "$STATE/calls.log"
sleep 3
start
for _ in $(seq 1 150); do
  [ -f "$RUN/submitter.done" ] && ! pgrep -f "poller.sh $RUN" > /dev/null && break
  sleep 2
done

fails=()
f() { fails+=("$*"); }
[ -f "$RUN/submitter.done" ] || f "the submitter did not finish"
pgrep -f "poller.sh $RUN" > /dev/null && { f "the poller did not finish"; pkill -f "poller.sh $RUN"; }
pgrep -f "submitter.sh $RUN" > /dev/null && pkill -f "submitter.sh $RUN"
[ ! -s "$STATE/violations" ] || f "violations: $(paste -sd';' "$STATE/violations")"
[ "$(grep -c 'poller start' "$RUN/poller.log")" -ge 2 ] || f "the poller did not start twice"
[ "$(grep -c 'submitter start' "$RUN/submitter.log")" -ge 2 ] || f "the submitter did not start twice"
grep -q "adopted $adopted (p1)" "$RUN/submitter.log" || f "p1's Job $adopted was not adopted"
[ "$(grep -c 'infra-7290-stubtest-p1-' "$STATE/creates.log")" = 1 ] || f "p1 was created again"
grep -q "deleted $stale" "$STATE/deletes.log" || f "the Job $stale with an end file and no delete was not deleted"
order=$(grep ' timed ' "$STATE/creates.log" | grep -oE 'stubtest-p[0-9]+-[a-z0-9]{5}' | sed -E 's/stubtest-(p[0-9]+)-.*/\1/' | awk '!seen[$1]++' | paste -sd' ')
[ "$order" = "p1 p2 p6 p3 p5" ] || f "each part's first timed create in the order $order, want p1 (made before the start), then p2, p6, p3, p5 by chain"
[ "$(grep -c 'stubtest-p2r-' "$STATE/creates.log")" = 1 ] || f "the re-run p2r was created $(grep -c 'stubtest-p2r-' "$STATE/creates.log") times, want once"
for part in p1 p2 p3 p4 p5 p6 p2r; do
  final=0 misplaced=0
  while read -r job; do
    end=$RUN/ends/$job.json
    [ -f "$end" ] || { f "$part: $job has no end file"; continue; }
    grep -q "deleted $job" "$STATE/deletes.log" || [ "$part" = p3 ] || f "$part: $job was not deleted"
    if [ "$(jq -r .conditions "$end")" = misplaced ] || grep -q -- '-PLACEMENT wrong' "$RUN/keep/$job/pod.log" 2> /dev/null; then
      misplaced=$((misplaced + 1))
      [ "$(cat "$RUN/ends/$job.analyzed")" = misplaced ] || f "$part: misplaced $job was analyzed: $(cat "$RUN/ends/$job.analyzed")"
      continue
    fi
    final=$((final + 1))
    if [ "$part" = p2 ] || [ "$part" = p6 ]; then
      node=$(jq -r .node "$RUN/nodes/$job.jsonl" 2> /dev/null | tail -1)
      [ "$node" = stub-node-0 ] || f "$part: its kept Job $job ran on $node, not the named type and platform"
    fi
    if [ "$part" = p3 ]; then
      [ "$(jq -r .conditions "$end")" = gone ] && [ "$(jq -r .manager_record "$end")" = null ] && [ "$(jq -r .log.whole "$end")" = true ] ||
        f "p3 (forgotten by the manager): $(jq -c '{conditions, manager_record, log}' "$end")"
      continue
    fi
    [ "$(jq -r .log.whole "$end")" = true ] && [ "$(jq -r .manager_record "$end")" = manager.json ] && [ -s "$RUN/keep/$job/manager.json" ] && [ -s "$RUN/keep/$job/pod.log" ] ||
      f "$part $job: $(jq -c '{conditions, manager_record, log}' "$end")"
    if [ "$(jq -r .timed "$end")" = true ]; then
      jq -e 'select(.timed_beside | map(startswith("other-")) | any)' "$RUN/nodes/$job.jsonl" > /dev/null 2>&1 ||
        f "$part $job: no node sample naming the other timed Job beside it"
    fi
  done < <(jq -r --arg p "$part" 'select((.part_id // .id) == $p) | .job' "$RUN/submitted.jsonl" | sort -u)
  [ "$final" = 1 ] || f "$part: $final Jobs kept as its part's, want 1"
  echo "part $part: $misplaced re-placed, $final kept" >> "$T/placements.txt"
done
[ "$(jq -r .log.source "$RUN/ends/$(jq -r 'select(.id == "p5") | .job' "$RUN/submitted.jsonl").json")" = cloud-logging-settled ] || f "p5's log was not taken once it held still"
p2=$(jq -r 'select((.part_id // .id) == "p2") | .job' "$RUN/submitted.jsonl" | while read -r j; do [ "$(jq -r .conditions "$RUN/ends/$j.json")" != misplaced ] && echo "$j"; done)
[ -f "$RUN/keep/$p2/evidence/evidence.tar.gz" ] || f "p2's evidence named in its log was not kept"
if [ "${#fails[@]}" = 0 ]; then
  echo "PASS stub-test: order $order; $(paste -sd';' "$T/placements.txt"); both processes killed and started again; run dir $T"
  exit 0
fi
printf 'FAIL %s\n' "${fails[@]}"
echo "run dir $T"
exit 1
