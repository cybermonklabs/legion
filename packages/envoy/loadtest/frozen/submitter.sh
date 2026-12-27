#!/usr/bin/env bash
# submitter.sh <run dir> [--dry-run]: submits the frozen set's parts, longest chain first, under
# the cap, started detached (setsid nohup) beside poller.sh and safe to start again at any time.
# run.conf (sourced) gives:
#   LABEL         the run's name; every Job carries infra-7290-frozen-run=$LABEL and
#                 infra-7290-frozen-id=<part id>, and is named infra-7290-$LABEL-<id>-
#   CAP           timed Jobs alive at once (created, no end file yet); UNTIMED_CAP the others
#   HEAD, BASE    the frozen head and its base, and any other parameter a render line reads
# Each manifest.jsonl line is a part: id, check, part, chain_secs (its chain's length if every
# Job of it runs, the order of submission), est_secs, timed, render (a shell line that writes the
# Job to $OUT and creates nothing), log ("gcs": the pod's copy under its run's prefix, or
# "cloudlog"), end_re, evidence_re, and analyze (a shell line run once a Job of the part has its
# end file, with RUN, JOB, KEEP, END and REQUESTS set; it may write requests/<id>.json, a part line
# with "of" and "reason", which the submitter submits before any part not yet started, once).
# Every POLL_SECONDS it:
#   1. adopts any Job of the run the manager holds and submitted.jsonl lacks (a create whose line
#      a stopped submitter did not write);
#   2. reads, in one call each, the run's pods and every pod of builds on the worker, and appends
#      to nodes/<job>.jsonl the Job's node, its machine type, zone and pool, and the other pods on
#      that node, each time that set changes. A part with place {type, cpu, container} must run on
#      that machine type (the node's label, read at once) and CPU platform (the pod's JOB line): a
#      Job elsewhere is kept, given an end file "misplaced", deleted and asked for again as a request
#      of the same part after PLACE_BACKOFF_SECONDS, which is no end of the part's Job; nodes/<job>.placed
#      records a Job found where its part names;
#   3. re-places a placed part's Job that the run script's CPU guard stopped (a PLACEMENT line), and
#      runs each analyzer owed;
#   4. while fewer than CAP timed Jobs live, renders the next part, gives it the run's labels (a
#      timed one also infra-7290-freeze=timed with the required anti-affinity by node, beside any
#      other that its render gave it), has the manager dry-run it (it must print
#      kueue.x-k8s.io/multikueue), creates it, and checks that a timed Job's every container kept
#      CPU request = limit (deleting it where not).
# A part whose render, dry run or create fails goes to failed/<id> and is not tried again.
# With --dry-run it renders, labels and dry-runs every part in the order it would submit them,
# and creates nothing. It ends once every part and request is submitted or failed and every Job
# has its end file and analysis, writing submitter.done.
here=$(cd "$(dirname "$0")" && pwd)
# shellcheck source=lib.sh
. "$here/lib.sh"
load_run "${1:-}"
DRY=0
[ "${2:-}" != --dry-run ] || DRY=1
LOG=$RUN/submitter.log
[ "$DRY" = 0 ] || LOG=$RUN/dryrun.log
mkdir -p "$RUN/failed" "$RUN/dryrun"
exec 9> "$RUN/submitter.lock"
flock -n 9 || { echo "a submitter already runs for $RUN" >&2; exit 0; }
POLL_SECONDS=${POLL_SECONDS:-60}
: "${CAP:?run.conf names no CAP}"
UNTIMED_CAP=${UNTIMED_CAP:-$CAP}
export FROZEN RUN LABEL
set -a
# shellcheck disable=SC1091
. "$RUN/run.conf"
set +a

# queue [all]: every part and request not yet submitted or failed and, without all, not held back by
# its not_before; requests first, then the longest chain.
queue() {
  local done
  done=$( { jq -r .id "$RUN/submitted.jsonl"; ls "$RUN/failed"; } | sort -u | jq -R . | jq -s .)
  {
    find "$RUN/requests" -name '*.json' -printf '%T@ %p\n' | sort -n | cut -d' ' -f2- | xargs -r cat | jq -c '. + {request: true}'
    jq -c . "$RUN/manifest.jsonl"
  } | jq -c -s --argjson done "$done" --argjson now "$(if [ "${1:-}" = all ]; then echo 1e18; else date -u +%s; fi)" 'to_entries
      | map(select((.value.id as $i | $done | index($i) | not) and (.value.not_before // 0) <= $now))
      | sort_by((if .value.request then 0 else 1 end), -(.value.chain_secs // 0), .key) | .[].value'
}

# entry_of <id>: the part's or request's own line, as the manifest or the request gives it.
entry_of() {
  { jq -c . "$RUN/manifest.jsonl"; find "$RUN/requests" -name '*.json' -exec cat {} + | jq -c .; } | jq -c --arg id "$1" 'select(.id == $id)' | tail -1
}

# replace <job> <id> <pod> <why>: a Job off the machine type or CPU platform its part names, kept
# (its manager record and its log so far) where the poller has not kept it, given its end file,
# deleted, and asked for again, PLACE_BACKOFF_SECONDS later, as a request of the same part. A
# re-placement is no end of the part's Job, so no analyzer reads it.
replace() {
  local job=$1 id=$2 pod=$3 why=$4 dir=$RUN/keep/$1 part n entry
  mkdir -p "$dir"
  entry=$(entry_of "$id")
  if [ ! -f "$RUN/ends/$job.json" ]; then
    manager get job "$job" -o json > "$dir/manager.json" 2>> "$LOG"
    [ -z "$pod" ] || worker logs "$pod" -c "$(jq -r '.place.container // "run"' <<< "$entry")" > "$dir/pod.log" 2>> "$LOG"
    jq -n --argjson e "$entry" --arg job "$job" --arg why "$why" --arg at "$(now)" \
      '$e + {job: $job, conditions: "misplaced", reason: $why, manager_record: "manager.json", log: {file: "pod.log", whole: false, source: "worker"}, kept_at: $at}' |
      write_atomic "$RUN/ends/$job.json"
    manager delete job "$job" --ignore-not-found --wait=false >> "$LOG" 2>&1
  fi
  echo misplaced > "$RUN/ends/$job.analyzed"
  part=$(jq -r '.part_id // .id' <<< "$entry")
  n=$(jq -r --arg p "$part" 'select((.part_id // .id) == $p) | .job' "$RUN/submitted.jsonl" | sort -u | wc -l)
  jq --arg id "$part-p$n" --arg part "$part" --arg why "$why" --argjson nb $(($(date -u +%s) + ${PLACE_BACKOFF_SECONDS:-300})) \
    '.id = $id | .part_id = $part | .of = $part | .reason = ("re-placement: " + $why) | .not_before = $nb | del(.request)' <<< "$entry" |
    write_atomic "$RUN/requests/$part-p$n.json"
  say "misplaced $job ($why): kept, deleted, asked again as $part-p$n"
}

# prepare <entry>: specs/<id>.json rendered and labelled; prints its path. A part marked
# not_a_reading (the smoke's) is named ...-not-a-reading- and its Job and pod carry the label
# infra-7290-reading=not-a-reading, as the copy runs' Jobs do.
prepare() {
  local entry=$1 id render spec rendered gen timed nar
  id=$(jq -r .id <<< "$entry")
  render=$(jq -r .render <<< "$entry")
  timed=$(jq -r '.timed // false' <<< "$entry")
  nar=$(jq -r '.not_a_reading // false' <<< "$entry")
  spec=$RUN/specs/$id.json
  rendered=$RUN/specs/$id.rendered.json
  gen=infra-7290-$LABEL-$id
  if [ "$nar" = true ]; then gen=${gen:0:42}-not-a-reading-; else gen=${gen:0:56}-; fi
  if ! OUT=$rendered bash -c "$render" > "$RUN/specs/$id.render.log" 2>&1 || [ ! -s "$rendered" ]; then
    say "render of $id failed: $(tail -3 "$RUN/specs/$id.render.log" | tr '\n' ' ' | cut -c1-400)"
    return 1
  fi
  jq --arg gen "$gen" --arg label "$LABEL" --arg id "$id" --argjson timed "$timed" --argjson nar "$nar" '
    .metadata.generateName = $gen | del(.metadata.name)
    | .metadata.labels["infra-7290-frozen-run"] = $label | .metadata.labels["infra-7290-frozen-id"] = $id
    | .spec.template.metadata.labels["infra-7290-frozen-run"] = $label | .spec.template.metadata.labels["infra-7290-frozen-id"] = $id
    | if $timed then
        .spec.template.metadata.labels["infra-7290-freeze"] = "timed"
        | {labelSelector: {matchLabels: {"infra-7290-freeze": "timed"}}, topologyKey: "kubernetes.io/hostname"} as $freeze
        | .spec.template.spec.affinity.podAntiAffinity.requiredDuringSchedulingIgnoredDuringExecution |= [$freeze] + ((. // []) - [$freeze])
      else . end
    | if $nar then
        .metadata.labels["infra-7290-reading"] = "not-a-reading" | .spec.template.metadata.labels["infra-7290-reading"] = "not-a-reading"
      else . end' "$rendered" > "$spec" || { say "labels of $id failed"; return 1; }
  echo "$spec"
}

# dry_run <id> <spec>: the manager's server dry run of the spec.
dry_run() {
  local managed
  managed=$(manager create --dry-run=server -f "$2" -o jsonpath='{.spec.managedBy}' 2> "$RUN/dryrun/$1.err") || {
    say "server dry run of $1 refused: $(grep -v '^Warning' "$RUN/dryrun/$1.err" | tr '\n' ' ' | cut -c1-400)"
    return 1
  }
  [ "$managed" = kueue.x-k8s.io/multikueue ] || { say "server dry run of $1 printed '$managed'"; return 1; }
}

# submit <entry>: the part created; appends its line to submitted.jsonl.
submit() {
  local entry=$1 id spec job run log cpu timed
  id=$(jq -r .id <<< "$entry")
  timed=$(jq -r '.timed // false' <<< "$entry")
  spec=$(prepare "$entry") && dry_run "$id" "$spec" || { echo "render or dry run" > "$RUN/failed/$id"; return 1; }
  if ! job=$(manager create -f "$spec" -o name 2>> "$LOG"); then
    say "create of $id failed"
    echo create > "$RUN/failed/$id"
    return 1
  fi
  job=${job#job.batch/}
  if [ "$timed" = true ]; then
    cpu=$(manager get job "$job" -o jsonpath='{range .spec.template.spec.initContainers[*]}{.name} {.resources.requests.cpu} {.resources.limits.cpu}{"\n"}{end}{range .spec.template.spec.containers[*]}{.name} {.resources.requests.cpu} {.resources.limits.cpu}{"\n"}{end}')
    if [ -z "$cpu" ] || ! printf '%s\n' "$cpu" | awk 'function cores(q) { if (q ~ /^[+]?[0-9.]+m$/) return substr(q, 1, length(q) - 1) / 1000; if (q ~ /^[+]?[0-9.]+([eE][-+]?[0-9]+)?$/) return q + 0; return -1 }
        NF < 3 || cores($2) < 0 || cores($2) != cores($3) { bad = 1 } END { exit bad }'; then
      say "$job ($id) did not keep CPU request = limit ($(printf '%s' "$cpu" | tr '\n' ';')); deleted"
      manager delete job "$job" --wait=false >> "$LOG" 2>&1
      echo "cpu not guaranteed: $job" > "$RUN/failed/$id"
      return 1
    fi
  fi
  run=$(jq -r '.metadata.labels["legion-remote-test/run"] // empty' "$spec")
  log=cloudlog
  [ "$(jq -r '.log // "cloudlog"' <<< "$entry")" != gcs ] || [ -z "$run" ] || log=gs://$COPY_BUCKET/out/legion/$run
  jq -c --arg job "$job" --arg run "$run" --arg log "$log" --arg at "$(now)" --arg spec "$spec" \
    '. + {job: $job, run: $run, log: $log, submitted_at: $at, spec: $spec}' <<< "$entry" >> "$RUN/submitted.jsonl"
  [ "$(jq -r '.request // false' <<< "$entry")" != true ] || touch "$RUN/requests/$id.submitted"
  say "submitted $id as $job (chain $(jq -r '.chain_secs // 0' <<< "$entry") s, timed $timed${run:+, run $run})"
}

if [ "$DRY" = 1 ]; then
  n=0 bad=0
  while read -r entry; do
    n=$((n + 1))
    id=$(jq -r .id <<< "$entry")
    if spec=$(prepare "$entry") && dry_run "$id" "$spec"; then
      echo "DRYRUN $n $id ok chain=$(jq -r '.chain_secs // 0' <<< "$entry") timed=$(jq -r '.timed // false' <<< "$entry") generateName=$(jq -r .metadata.generateName "$spec") cpu=$(jq -r '[.spec.template.spec.containers[].resources.requests.cpu] | join("+")' "$spec") node_affinity=$(jq -c '.spec.template.spec.affinity.nodeAffinity // {} | [.requiredDuringSchedulingIgnoredDuringExecution.nodeSelectorTerms[]?.matchExpressions[]? | "\(.key) \(.operator) \(.values | join(","))"]' "$spec")" | tee -a "$LOG"
    else
      bad=$((bad + 1))
      echo "DRYRUN $n $id FAIL $(tail -1 "$LOG" | cut -c1-400)" | tee -a "$LOG"
    fi
  done < <(queue)
  echo "DRYRUN done: $n parts, $bad failed; nothing created" | tee -a "$LOG"
  [ "$bad" = 0 ]
  exit
fi

echo $$ > "$RUN/submitter.pid"
say "submitter start pid=$$ label=$LABEL cap=$CAP untimed_cap=$UNTIMED_CAP head=${HEAD:-?} base=${BASE:-?}"
declare -A node_info=()
while :; do
  # 1. adopt
  if listed=$(manager get jobs -l "infra-7290-frozen-run=$LABEL" -o json 2>> "$LOG"); then
    while IFS=$'\t' read -r job id; do
      jq -e --arg j "$job" 'select(.job == $j)' "$RUN/submitted.jsonl" > /dev/null && continue
      entry=$( { jq -c . "$RUN/manifest.jsonl"; find "$RUN/requests" -name '*.json' -exec cat {} +; } | jq -c --arg id "$id" 'select(.id == $id)' | tail -1)
      [ -n "$entry" ] || entry=$(jq -nc --arg id "$id" '{id: $id}')
      run=$(jq -r --arg j "$job" '.items[] | select(.metadata.name == $j) | .metadata.labels["legion-remote-test/run"] // empty' <<< "$listed")
      log=cloudlog
      [ "$(jq -r '.log // "cloudlog"' <<< "$entry")" != gcs ] || [ -z "$run" ] || log=gs://$COPY_BUCKET/out/legion/$run
      jq -c --arg job "$job" --arg run "$run" --arg log "$log" --arg at "$(now)" '. + {job: $job, run: $run, log: $log, submitted_at: $at, adopted: true}' <<< "$entry" >> "$RUN/submitted.jsonl"
      [ ! -f "$RUN/requests/$id.json" ] || touch "$RUN/requests/$id.submitted"
      say "adopted $job ($id): on the manager, not in submitted.jsonl"
    done < <(jq -r '.items[] | [.metadata.name, .metadata.labels["infra-7290-frozen-id"] // ""] | @tsv' <<< "$listed")
  fi

  # 2. nodes and the pods beside them
  if ours=$(worker get pods -l "infra-7290-frozen-run=$LABEL" -o json 2>> "$LOG") && [ "$(jq '[.items[] | select(.spec.nodeName)] | length' <<< "$ours")" -gt 0 ] &&
    all=$(worker get pods -o json 2>> "$LOG"); then
    while IFS=$'\t' read -r job pod node phase; do
      if [ -z "${node_info[$node]:-}" ]; then
        node_info[$node]=$(worker get node "$node" -o json 2> /dev/null | jq -c '{type: .metadata.labels["node.kubernetes.io/instance-type"], zone: .metadata.labels["topology.kubernetes.io/zone"], pool: .metadata.labels["cloud.google.com/gke-nodepool"]}')
        [ -n "${node_info[$node]}" ] || node_info[$node]='{"type":"unread"}'
      fi
      # A part that names a machine type and CPU platform: the node's type at once, the pod's CPU
      # from its JOB line, which the run script prints before it builds anything.
      sub=$(jq -c --arg j "$job" 'select(.job == $j)' "$RUN/submitted.jsonl" | tail -1)
      want=$(jq -c '.place // empty' <<< "$sub")
      if [ -n "$want" ] && [ ! -f "$RUN/nodes/$job.placed" ] && [ ! -f "$RUN/ends/$job.json" ]; then
        type=$(jq -r .type <<< "${node_info[$node]}")
        if [ "$type" != "$(jq -r .type <<< "$want")" ]; then
          replace "$job" "$(jq -r .id <<< "$sub")" "$pod" "machine type $type on $node, and the part names $(jq -r .type <<< "$want")"
          continue
        fi
        line=$(worker logs "$pod" -c "$(jq -r '.container // "run"' <<< "$want")" 2> /dev/null | grep -m1 -- '-JOB pod=')
        cpu=$(sed -n "s/.* cpu='\([^']*\)'.*/\1/p" <<< "$line")
        if [ -n "$cpu" ]; then
          if [ "$cpu" != "$(jq -r .cpu <<< "$want")" ]; then
            replace "$job" "$(jq -r .id <<< "$sub")" "$pod" "CPU platform $cpu on $node, and the part names $(jq -r .cpu <<< "$want")"
            continue
          fi
          printf '%s %s\n' "$(now)" "$line" > "$RUN/nodes/$job.placed"
          say "placed $job on $node: $type, $cpu, as its part names"
        fi
      fi
      beside=$(jq -c --arg node "$node" --arg pod "$pod" '[.items[] | select(.spec.nodeName == $node and .metadata.name != $pod and (.status.phase == "Running" or .status.phase == "Pending"))
        | {pod: .metadata.name, job: (.metadata.labels["batch.kubernetes.io/job-name"] // null), kind: (.metadata.labels["theorem.dev/kind"] // null),
           timed: ((.metadata.labels["infra-7290-freeze"] == "timed") or (.metadata.labels["theorem.dev/cpu-qos"] == "guaranteed") or ((.metadata.labels["theorem.dev/kind"] // "") | endswith("-timed"))),
           cpu: ([.spec.containers[].resources.requests.cpu // empty] | join("+"))}] | sort_by(.pod)' <<< "$all")
      file=$RUN/nodes/$job.jsonl
      last=$(tail -1 "$file" 2> /dev/null | jq -c '[.node, .pod, (.beside | map(.pod))]' 2> /dev/null)
      [ "$last" = "$(jq -nc --arg n "$node" --arg p "$pod" --argjson b "$beside" '[$n, $p, ($b | map(.pod))]')" ] && continue
      jq -nc --arg at "$(now)" --arg job "$job" --arg pod "$pod" --arg node "$node" --arg phase "$phase" --argjson info "${node_info[$node]}" --argjson b "$beside" \
        '{at: $at, job: $job, pod: $pod, phase: $phase, node: $node} + $info + {beside: $b, timed_beside: ($b | map(select(.timed)) | map(.job // .pod))}' >> "$file"
      say "node $job $node $(jq -r '"\(.type) \(.zone) \(.pool)"' <<< "${node_info[$node]}"); beside: $(jq -r 'map(select(.timed)) | map(.job // .pod) | join(",")' <<< "$beside") timed of $(jq length <<< "$beside") pods"
    done < <(jq -r '.items[] | select(.spec.nodeName) | [.metadata.labels["batch.kubernetes.io/job-name"], .metadata.name, .spec.nodeName, .status.phase] | @tsv' <<< "$ours")
  fi

  # 3. analyzers
  for end in "$RUN"/ends/*.json; do
    [ -e "$end" ] || break
    job=$(basename "$end" .json)
    [ -f "$RUN/ends/$job.analyzed" ] && continue
    # The run script's own guard stopped a Job off the named CPU platform before any read.
    if [ -n "$(jq -c '.place // empty' "$end")" ] && grep -q -- '-PLACEMENT wrong ' "$RUN/keep/$job/pod.log" 2> /dev/null; then
      replace "$job" "$(jq -r .id "$end")" "" "$(grep -m1 -- '-PLACEMENT wrong ' "$RUN/keep/$job/pod.log" | sed 's/.*-PLACEMENT //' | cut -c1-200)"
      continue
    fi
    # A placed part's Job that ended before this submitter saw its node and CPU: the record says so.
    if [ -n "$(jq -c '.place // empty' "$end")" ] && [ ! -f "$RUN/nodes/$job.placed" ] && [ "$(jq -r .conditions "$end")" != misplaced ]; then
      echo "$(now) unverified: the Job ended before its machine type was read; its node: $(tail -1 "$RUN/nodes/$job.jsonl" 2> /dev/null | jq -r '"\(.node) \(.type)"' 2> /dev/null)" > "$RUN/nodes/$job.placement-unverified"
      say "$job ended before its placement was read; the record names it unverified"
    fi
    # A smoke Job is not a reading: its end state and log are kept, and no analyzer judges it or asks for a re-run.
    if [ "$(jq -r '.not_a_reading // false' "$end")" = true ]; then
      echo "not-a-reading: kept, not analyzed" > "$RUN/ends/$job.analyzed"
      continue
    fi
    analyze=$(jq -r '.analyze // empty' "$end")
    if [ -z "$analyze" ]; then
      echo "none" > "$RUN/ends/$job.analyzed"
      continue
    fi
    RUN=$RUN JOB=$job KEEP=$RUN/keep/$job END=$end REQUESTS=$RUN/requests bash -c "$analyze" > "$RUN/keep/$job/analyze.out" 2>&1
    status=$?
    echo "exit $status" > "$RUN/ends/$job.analyzed"
    say "analyzed $job exit=$status: $(tail -1 "$RUN/keep/$job/analyze.out" | cut -c1-300)"
  done

  # 4. submissions under the caps
  live=0 live_untimed=0
  while IFS=$'\t' read -r job timed; do
    [ -f "$RUN/ends/$job.json" ] && continue
    if [ "$timed" = true ]; then live=$((live + 1)); else live_untimed=$((live_untimed + 1)); fi
  done < <(submitted_jobs | jq -r '[.job, (.timed // false)] | @tsv')
  left=0
  while read -r entry; do
    left=$((left + 1))
    if [ "$(jq -r '.timed // false' <<< "$entry")" = true ]; then
      [ "$live" -lt "$CAP" ] || continue
      submit "$entry" && live=$((live + 1))
    else
      [ "$live_untimed" -lt "$UNTIMED_CAP" ] || continue
      submit "$entry" && live_untimed=$((live_untimed + 1))
    fi
  done < <(queue)

  open=0
  while read -r entry; do
    job=$(jq -r .job <<< "$entry")
    { [ -f "$RUN/ends/$job.json" ] && [ -f "$RUN/ends/$job.analyzed" ]; } || open=$((open + 1))
  done < <(submitted_jobs)
  if [ "$left" = 0 ] && [ "$open" = 0 ] && [ -z "$(queue all)" ]; then
    touch "$RUN/submitter.done"
    say "submitter done: every part submitted or failed ($(ls "$RUN/failed" | wc -l) failed), every Job ended and analyzed"
    exit 0
  fi
  [ ! -f "$RUN/stop" ] || { say "submitter stopped by $RUN/stop"; exit 0; }
  sleep "$POLL_SECONDS"
done
