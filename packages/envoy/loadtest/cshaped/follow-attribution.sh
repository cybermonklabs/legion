#!/usr/bin/env bash
# follow-attribution.sh <job>: one Job of prepare-attribution.sh followed to its end, its records
# kept in $FOLLOW_OUT/<job>/; place-attribution.sh starts it for the try it keeps. It deletes
# nothing. It keeps:
#   pods.watch.json   the worker cluster's watch of the Job's pods (kubectl get pods --watch -o json)
#   run.log           the run container's log from the worker, with kubectl's timestamps, re-attached
#                     after a dropped stream from the last line it holds
#   manager.json      the manager's record, read as soon as the Job holds a Complete or Failed
#                     condition (the manager deletes a finished Job 3,600 s after its end), and
#   conditions.txt    its conditions, one "<type> <status> <reason> <message>" a line
#   cloud.log         the pod's whole log from Cloud Logging, read until it holds the run script's
#                     last line (its EVIDENCE line) or CLOUDLOG_TRIES reads a minute apart
#   small/, evidence/ the archives the log's EVIDENCE-SMALL and EVIDENCE lines name, each fetched at
#                     its generation, checked against its line's sha256 and unpacked but for pg.log
#                     and pg-b.log
# It prints "kept (<condition> <reason>) <job>: ..." once every record is kept, a "FAILED <job>: ..."
# line where the Job failed or a record could not be kept, and last "done <job>".
set -uo pipefail
TMPDIR=${TMPDIR:-/tmp}
POLL_SECONDS=${POLL_SECONDS:-20}
CLOUDLOG_TRIES=${CLOUDLOG_TRIES:-20}

manager() { env KUBECONFIG="$TMPDIR/multikueue-kubeconfig" kubectl -n builds "$@"; }
worker() { env -u KUBECONFIG kubectl -n builds "$@"; }

# authorized CURL_ARGS...: curl with the token as its Authorization header, passed on fd 3, so no
# argument and no variable of this shell holds it (gcs.sh's gcs_curl).
authorized() {
  bash -s -- "$@" <<'AUTHORIZED'
set -o pipefail
tok=$(curl -fsS -H 'Metadata-Flavor: Google' http://metadata.google.internal/computeMetadata/v1/instance/service-accounts/default/token | jq -r .access_token) || exit 1
curl -fsS --retry 5 --retry-all-errors -H @/dev/fd/3 "$@" 3<<EOF
Authorization: Bearer $tok
EOF
AUTHORIZED
}

# ended <manager record>: "<type> <reason>" of the record's true Complete or Failed condition, or
# nothing while it has none.
ended() {
  jq -r '[.status.conditions[]? | select((.type == "Complete" or .type == "Failed") and .status == "True")][0] // empty | "\(.type) \(.reason // "-")"' <<< "$1"
}

# evidence_lines <log>: "<kind> <bucket> <object> <generation> <sha256>" for each EVIDENCE-SMALL
# (kind small) and EVIDENCE (kind evidence) line of the log, whatever comes before the line's
# "<P>-": a timestamp, a prefix, or nothing.
evidence_lines() {
  sed -nE 's#^(.*[ -])?[A-Z0-9-]*-EVIDENCE(-SMALL)? gs://([^/ ]+)/([^ ]+) generation=([0-9]+) sha256=([0-9a-f]{64})( .*)?$#\2 \3 \4 \5 \6#p' "$1" |
    sed -E 's/^-SMALL /small /; s/^ /evidence /'
}

# cloud_log <job> <out file>: the whole log of the Job's newest pod from Cloud Logging, oldest line
# first (the frozen set's fill-jobs/cloudlog.sh).
cloud_log() {
  local job=$1 out=$2 q pod='' p='' r n
  q='resource.type="k8s_container" resource.labels.namespace_name="builds" labels."k8s-pod/job-name"="'"$job"'" timestamp>="'"$(date -u -d '30 days ago' +%FT%TZ)"'"'
  page() {
    authorized -H 'Content-Type: application/json' https://logging.googleapis.com/v2/entries:list \
      -d "$(jq -n --arg f "$1" --arg o "$2" --argjson n "$3" --arg p "$4" '{resourceNames: ["projects/theorem-agent-infra"], filter: $f, orderBy: $o, pageSize: $n} + if $p == "" then {} else {pageToken: $p} end')"
  }
  while r=$(page "$q" 'timestamp desc' 1 "$p"); do
    n=$(jq -r '.entries[0].resource.labels.pod_name // empty' <<< "$r")
    p=$(jq -r '.nextPageToken // empty' <<< "$r")
    [ -z "$n" ] && [ -n "$p" ] || { pod=$n; break; }
  done
  [ -n "$pod" ] || return 1
  p=''
  while r=$(page "$q resource.labels.pod_name=\"$pod\"" 'timestamp asc' 1000 "$p"); do
    jq -r '.entries[]? | .textPayload // (.jsonPayload | tojson)' <<< "$r"
    p=$(jq -r '.nextPageToken // empty' <<< "$r")
    [ -n "$p" ] || return 0
  done > "$out"
  return 1
}

# fetch <bucket> <object> <generation> <sha256> <file>: the object at that generation, refused unless
# its sha256 is the one given.
fetch() {
  authorized -o "$5" "https://storage.googleapis.com/storage/v1/b/$1/o/$(jq -rn --arg s "$2" '$s | @uri')?alt=media&generation=$3" || return 1
  [ "$(sha256sum "$5" | cut -d' ' -f1)" = "$4" ]
}

# attach <job> <dir>: the run container's log streamed into run.log from the last line it holds, in
# the background; its pid in ATTACHED.
attach() {
  local pod since
  pod=$(worker get pods -l batch.kubernetes.io/job-name="$1" -o jsonpath='{.items[0].metadata.name}' 2> /dev/null)
  [ -n "$pod" ] || return 0
  since=$(tail -n 1 "$2/run.log" 2> /dev/null | cut -d' ' -f1)
  worker logs -f --timestamps "pod/$pod" -c run ${since:+--since-time="$since"} 2>> "$2/run.log.err" |
    awk -v since="$since" 'function key(t, a) { sub(/Z$/, "", t); split(t, a, "."); return a[1] "." substr(a[2] "000000000", 1, 9) }
      since == "" || key($1) > key(since)' >> "$2/run.log" &
  ATTACHED=$!
}

main() {
  local job=${1:-} dir record end='' gone=0 watch='' lost=() kept=() whole=0 try kind line bucket object generation sum log
  [ "$#" = 1 ] && [[ $job =~ ^[a-z0-9]([-a-z0-9]*[a-z0-9])?$ ]] || { echo "usage: follow-attribution.sh <job>: '$job' is no Job name" >&2; return 1; }
  [ -n "${FOLLOW_OUT:-}" ] && [ -d "$FOLLOW_OUT" ] || { echo "follow-attribution.sh: FOLLOW_OUT='${FOLLOW_OUT:-}' is no directory" >&2; return 1; }
  dir=$FOLLOW_OUT/$job
  mkdir -p "$dir"
  ATTACHED=''
  echo "follow $job into $dir at $(date -u +%FT%TZ)"
  while :; do
    if [ -z "$watch" ] || ! kill -0 "$watch" 2> /dev/null; then
      worker get pods -l batch.kubernetes.io/job-name="$job" --watch -o json >> "$dir/pods.watch.json" 2>> "$dir/pods.watch.err" &
      watch=$!
    fi
    if [ -z "$ATTACHED" ] || ! kill -0 "$ATTACHED" 2> /dev/null; then attach "$job" "$dir"; fi
    if record=$(manager get job "$job" -o json 2> "$dir/manager.err"); then
      end=$(ended "$record")
      if [ -n "$end" ]; then
        printf '%s\n' "$record" > "$dir/manager.json"
        jq -r '.status.conditions[]? | "\(.type) \(.status) \(.reason // "-") \(.message // "-")"' <<< "$record" > "$dir/conditions.txt"
        echo "ended $job: $end at $(date -u +%FT%TZ); manager record kept"
        break
      fi
    elif grep -q NotFound "$dir/manager.err"; then
      gone=1
      echo "gone $job: the manager holds no such Job at $(date -u +%FT%TZ)"
      break
    fi
    sleep "$POLL_SECONDS"
  done
  # The container has ended, so the stream ends on its own; a minute bounds it.
  for _ in $(seq 1 60); do [ -n "$ATTACHED" ] && kill -0 "$ATTACHED" 2> /dev/null || break; sleep 1; done
  [ -z "$ATTACHED" ] || kill "$ATTACHED" 2> /dev/null
  kill "$watch" 2> /dev/null
  [ "$gone" = 0 ] && kept+=("manager record") || lost+=("no manager record: the manager held no Job $job")

  for try in $(seq 1 "$CLOUDLOG_TRIES"); do
    if cloud_log "$job" "$dir/cloud.log.tmp" 2>> "$dir/cloud.log.err"; then
      mv "$dir/cloud.log.tmp" "$dir/cloud.log"
      grep -qE -- '-EVIDENCE (gs://|FAILED)' "$dir/cloud.log" && { whole=1; break; }
    fi
    [ "$try" = "$CLOUDLOG_TRIES" ] || sleep 60
  done
  if [ "$whole" = 1 ]; then
    kept+=("cloud log $(wc -l < "$dir/cloud.log") lines")
  else
    lost+=("the Cloud Logging log holds no EVIDENCE line after $CLOUDLOG_TRIES reads ($([ -f "$dir/cloud.log" ] && wc -l < "$dir/cloud.log" || echo 0) lines kept)")
  fi

  log=$dir/cloud.log
  [ -f "$log" ] || log=$dir/run.log
  for kind in small evidence; do
    line=$(evidence_lines "$log" | grep "^$kind " | tail -n 1)
    read -r _ bucket object generation sum <<< "$line"
    if [ -z "$line" ]; then
      lost+=("no $kind archive: the log names none")
    elif ! fetch "$bucket" "$object" "$generation" "$sum" "$dir/$kind.tar.gz"; then
      lost+=("$kind archive gs://$bucket/$object#$generation: not fetched, or its sha256 is not $sum")
    elif mkdir -p "$dir/$kind" && tar -xzf "$dir/$kind.tar.gz" -C "$dir/$kind" --exclude=pg.log --exclude=pg-b.log; then
      kept+=("$kind archive gs://$bucket/$object#$generation sha256 $sum")
    else
      lost+=("$kind archive gs://$bucket/$object#$generation: not unpacked")
    fi
  done

  [ "${#lost[@]}" != 0 ] || echo "kept ($end) $job: $(printf '%s; ' "${kept[@]}")in $dir"
  if [ "${#lost[@]}" != 0 ] || [ "${end%% *}" != Complete ]; then
    echo "FAILED $job: the Job ended ${end:-unseen}; $([ "${#lost[@]}" = 0 ] && echo 'every record kept' || printf 'not kept: %s; ' "${lost[@]}")"
  fi
  echo "done $job"
}

[ "${BASH_SOURCE[0]}" != "$0" ] || main "$@"
