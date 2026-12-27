#!/usr/bin/env bash
# poller.sh <run dir>: the one process that reads the frozen run's ended Jobs, started detached
# (setsid nohup) and safe to start again at any time. Every POLL_SECONDS it lists the run's Jobs on
# the manager in one call (label infra-7290-frozen-run=$LABEL) and, for each Job of submitted.jsonl
# without an end file:
#   1. once the manager reports it Complete or Failed, keeps its manager record (keep/<job>/manager.json)
#      at once, since the manager deletes an ended Job 3,600 s after its end;
#   2. keeps its whole log: the pod's own copy at <prefix>/pod.log for a Job whose manifest line
#      names a GCS prefix (the pod writes it at its end, so it is whole), with the prefix's other
#      objects (keep/<job>/gcs/); else Cloud Logging's (cloudlog.sh), whole once a line matches the
#      line's end_re, or once two reads LOG_SETTLE_SECONDS or more after the end hold as many lines,
#      at least one; a read that fails, or that holds fewer lines than the log kept, replaces nothing;
#      and each object a log line matching evidence_re names (keep/<job>/evidence/);
#   3. writes ends/<job>.json, and only then deletes the Job on the manager.
# A Job the manager no longer holds gets an end file with no record and whatever log GCS or Cloud
# Logging holds. A start reads submitted.jsonl and every end file, so it re-attaches to each Job
# still running or ended, and deletes a Job whose end file a stopped poller wrote but did not
# delete. It ends once the submitter has written submitter.done and every Job has its end file.
# CLOUDLOG names another Cloud Logging reader (a stub's, in the tests).
if [ -z "${CLOUDLOG:-}" ]; then
  : "${GKE_PROJECT:?poller.sh: GKE_PROJECT must name the private cloud project}"
  export GKE_PROJECT
fi
here=$(cd "$(dirname "$0")" && pwd)
# shellcheck source=lib.sh
. "$here/lib.sh"
load_run "${1:-}"
LOG=$RUN/poller.log
exec 9> "$RUN/poller.lock"
flock -n 9 || { echo "a poller already runs for $RUN" >&2; exit 0; }
POLL_SECONDS=${POLL_SECONDS:-60}
LOG_SETTLE_SECONDS=${LOG_SETTLE_SECONDS:-300}
CLOUDLOG=${CLOUDLOG:-$FROZEN/inputs/fill-jobs/cloudlog.sh}
echo $$ > "$RUN/poller.pid"
say "poller start pid=$$ label=$LABEL: $(submitted_jobs | wc -l) Jobs submitted, $(find "$RUN/ends" -name '*.json' | wc -l) with end files"

# keep_log <job> <entry>: keep/<job>/pod.log, then prints "<whole|partial|none> <source> <lines>".
keep_log() {
  local job=$1 entry=$2 dir=$RUN/keep/$1 src end_re lines ended kept=0
  src=$(jq -r '.log // "cloudlog"' <<< "$entry")
  end_re=$(jq -r '.end_re // empty' <<< "$entry")
  if [[ $src == gs://* ]] && gcloud storage cp "$src/pod.log" "$dir/pod.log.tmp" > /dev/null 2>&1; then
    mv "$dir/pod.log.tmp" "$dir/pod.log"
    gcloud storage rsync -r "$src" "$dir/gcs" > /dev/null 2>&1 || say "$job: the objects under $src were not all copied"
    echo "whole $src/pod.log $(wc -l < "$dir/pod.log")"
    return
  fi
  rm -f "$dir/pod.log.tmp"
  [ ! -f "$dir/pod.log" ] || kept=$(wc -l < "$dir/pod.log")
  if ! "$CLOUDLOG" "$job" "$dir/cloud.log.tmp" > /dev/null 2> "$dir/cloud.log.err"; then
    rm -f "$dir/cloud.log.tmp"
    if [ "$kept" -gt 0 ]; then echo "partial cloud-logging-unread $kept"; else echo "none cloud-logging 0"; fi
    return
  fi
  lines=$(wc -l < "$dir/cloud.log.tmp")
  if [ "$lines" -lt "$kept" ]; then
    rm -f "$dir/cloud.log.tmp"
    say "$job: a read of $lines lines does not replace the $kept kept"
    echo "partial cloud-logging $kept"
    return
  fi
  mv "$dir/cloud.log.tmp" "$dir/pod.log"
  if [ -n "$end_re" ] && grep -qE -- "$end_re" "$dir/pod.log"; then
    echo "whole cloud-logging $lines"
    return
  fi
  ended=$(jq -r '.ended_epoch' "$dir/ended.json")
  if [ "$lines" -gt 0 ] && [ $(($(date -u +%s) - ended)) -ge "$LOG_SETTLE_SECONDS" ] && [ "$(cat "$dir/cloud.log.lines" 2> /dev/null)" = "$lines" ]; then
    echo "whole cloud-logging-settled $lines"
    return
  fi
  echo "$lines" > "$dir/cloud.log.lines"
  echo "partial cloud-logging $lines"
}

# keep_evidence <job> <entry>: each object a line of the log matching evidence_re names.
keep_evidence() {
  local job=$1 entry=$2 dir=$RUN/keep/$1 re url
  re=$(jq -r '.evidence_re // empty' <<< "$entry")
  [ -n "$re" ] && [ -f "$dir/pod.log" ] || return 0
  mkdir -p "$dir/evidence"
  grep -E -- "$re" "$dir/pod.log" | grep -oE 'gs://[^ ]+' | sort -u | while read -r url; do
    [ -s "$dir/evidence/$(basename "$url")" ] && continue
    gcloud storage cp "$url" "$dir/evidence/" > /dev/null 2>&1 || say "$job: evidence $url not copied"
  done
}

# finish <job> <entry> <conditions> <log line>: the end file, then the delete.
finish() {
  local job=$1 entry=$2 conditions=$3 log=$4 dir=$RUN/keep/$1 record=null
  [ -s "$dir/manager.json" ] && record='"manager.json"'
  read -r whole source lines <<< "$log"
  jq -n --argjson e "$entry" --arg c "$conditions" --argjson rec "$record" --arg whole "$whole" --arg source "$source" \
    --argjson lines "$lines" --arg kept "$(now)" --slurpfile ended "$dir/ended.json" \
    --arg evidence "$(find "$dir/evidence" "$dir/gcs" -type f 2> /dev/null | sed "s|^$dir/||" | sort | paste -sd' ')" '
    $e + {conditions: $c, ended_at: ($ended[0].ended_at // null), started_at: ($ended[0].started_at // null),
      manager_record: $rec, log: {file: "pod.log", whole: ($whole == "whole"), source: $source, lines: $lines},
      evidence: ($evidence | split(" ") | map(select(. != ""))), kept_at: $kept}' | write_atomic "$RUN/ends/$job.json"
  say "end $job $conditions log=$whole/$source lines=$lines record=$record$([ "$(jq -r '.not_a_reading // false' <<< "$entry")" != true ] || echo ' (not a reading)')"
  delete_job "$job"
}

# delete_job <job>: the delete, or with KEEP_ONLY=1 (a pass over Jobs this run did not make) none.
delete_job() {
  if [ "${KEEP_ONLY:-0}" = 1 ]; then
    say "kept $1 on the manager: KEEP_ONLY=1 deletes nothing"
  elif manager delete job "$1" --ignore-not-found --wait=false > /dev/null 2>> "$LOG"; then
    say "deleted $1"
  else
    say "the delete of $1 failed; the next pass tries again"
  fi
}

while :; do
  # What the submitter wrote is read once, before the list, and its end first. A Job submitted after
  # the list is not on it: a pass that judged it by that list would take it for one the manager no
  # longer holds, and delete it while it runs.
  submitted_all=false
  [ ! -f "$RUN/submitter.done" ] || submitted_all=true
  mapfile -t entries < <(submitted_jobs)
  if ! listed=$(manager get jobs -l "${SELECTOR:-infra-7290-frozen-run=$LABEL}" -o json 2>> "$LOG"); then
    say "cannot list the manager's Jobs; trying again"
    sleep "$POLL_SECONDS"
    continue
  fi
  declare -A item=()
  # One jq for the whole list: each submitted Job's name, then its object, on lines of their own.
  while read -r name && read -r json; do item[$name]=$json; done < <(jq -rc --argjson names "$(printf '%s\n' "${entries[@]}" | jq -s 'map(.job)')" \
    '.items[] | select(.metadata.name as $n | $names | index($n)) | (.metadata.name, .)' <<< "$listed")
  pending=0
  # The manager records first, for every ended Job, before any log is read.
  for entry in "${entries[@]}"; do
    job=$(jq -r .job <<< "$entry")
    dir=$RUN/keep/$job
    if [ -f "$RUN/ends/$job.json" ]; then
      [ -z "${item[$job]:-}" ] || delete_job "$job"
      continue
    fi
    pending=$((pending + 1))
    mkdir -p "$dir"
    [ -n "${item[$job]:-}" ] || continue
    ended=$(jq -r '[.status.conditions[]? | select(.status == "True" and (.type == "Complete" or .type == "Failed"))][0] // empty | "\(.type) \(.lastTransitionTime)"' <<< "${item[$job]}")
    [ -n "$ended" ] || continue
    printf '%s\n' "${item[$job]}" | write_atomic "$dir/manager.json"
    if [ ! -f "$dir/ended.json" ]; then
      read -r type at <<< "$ended"
      jq -n --arg t "$type" --arg at "$at" --argjson e "$(epoch "$at")" --arg s "$(jq -r '.status.startTime // empty' <<< "${item[$job]}")" \
        '{conditions: $t, ended_at: $at, ended_epoch: $e, started_at: $s}' | write_atomic "$dir/ended.json"
      say "ended $job $type at $at; record kept"
    fi
  done
  # Then each ended Job's log, its evidence, its end file and its delete.
  for entry in "${entries[@]}"; do
    job=$(jq -r .job <<< "$entry")
    dir=$RUN/keep/$job
    [ -f "$RUN/ends/$job.json" ] && continue
    if [ -n "${item[$job]:-}" ]; then
      [ -f "$dir/ended.json" ] || continue
      log=$(keep_log "$job" "$entry")
      keep_evidence "$job" "$entry"
      if [[ $log == whole* ]]; then
        finish "$job" "$entry" "$(jq -r .conditions "$dir/ended.json")" "$log"
      else
        say "$job: its log is $log so far; kept, Job kept"
      fi
      continue
    fi
    # The manager holds no such Job: it ended over an hour ago and was deleted, or someone deleted it.
    submitted=$(jq -r '.submitted_at // empty' <<< "$entry")
    [ -n "$submitted" ] && [ $(($(date -u +%s) - $(epoch "$submitted"))) -lt 120 ] && continue
    [ -f "$dir/ended.json" ] || jq -n --arg now "$(now)" --argjson e "$(date -u +%s)" '{conditions: "gone", ended_at: null, ended_epoch: $e, noticed_gone_at: $now}' | write_atomic "$dir/ended.json"
    log=$(keep_log "$job" "$entry")
    keep_evidence "$job" "$entry"
    finish "$job" "$entry" "$(jq -r .conditions "$dir/ended.json")" "$log"
  done
  unset item
  if [ "$pending" = 0 ] && [ "$submitted_all" = true ]; then
    say "poller done: every Job has its end file"
    exit 0
  fi
  [ ! -f "$RUN/stop" ] || { say "poller stopped by $RUN/stop"; exit 0; }
  sleep "$POLL_SECONDS"
done
