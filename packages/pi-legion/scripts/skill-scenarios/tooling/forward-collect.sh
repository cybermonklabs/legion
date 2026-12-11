#!/usr/bin/env bash
# forward-collect.sh: the results of a batch of forward Jobs (job.sh), read back, with each Job's
# lines of scored-job.sh's cell decision (rig.sh forward-cell, score.ts forwardCell).
#
#   forward-collect.sh <batch tsv> [<rig checkout>]
#
# <batch tsv> is a header line, then cell, Job name and store key, tab-separated, where cell is
# <scenario>:<label>:<world>, one line per Job job.sh created (run-cell.sh writes it). A store key
# that is not one path segment of [A-Za-z0-9_.-] other than . and .. (lib.sh, need_segment) is
# refused with exit 2 before any call or write. In order:
#   1. It waits until each Job has ended: its condition Complete or Failed on the manager, or the
#      Job gone. It reads the Job's conditions on the MultiKueue manager and its pods on the worker
#      (SKILL_TOOL_WORKER_KUBECONFIG), every 60 s, never a pod's phase alone. Each attempt (pod)
#      whose container has terminated has its whole log saved as logs/<pod>.log from the worker as
#      soon as it is seen, since the worker deletes its copy of the Job soon after the Job ends.
#      Each attempt's log is read from Cloud Logging (SKILL_TOOL_LOG_PROJECT, forward-logs.ts) as
#      well, which also holds the attempts the worker deleted before they were read, and of two
#      copies of one attempt's log the one that holds its end line (else the longer) is kept. A Job
#      whose newest attempt's log has no end line is read again each minute until 10 minutes after
#      its end, then is a fault; a Job gone from the manager whose newest log has no end line is a
#      fault at once: its end is unknown.
#   2. It downloads every object under SKILL_TOOL_STORE_PREFIX<key>/ into store/<key>/, and checks
#      each object's sha256 against the last `stored` or `got` line of that name in the Job's logs,
#      each logged name against the download, and each row's `pack` against its pack's sha256. An
#      object whose sha256 differs is a fault naming the object. A `got` line is a run a Job
#      resumed with job.sh --store-key restored (rig.sh restore-stored).
#   3. It prints, from the newest attempt's log, each line of the cell's decision (UNKNOWN, PENDING,
#      WORLD, CONTROL, `head Job of`, `discarded`, `source`, each failed control run), each path
#      check's line (PATH), the Job's end lines and its last line.
# Steps 2 and 3 run once for each store key: two Jobs on one key (the claude and gpt halves of a
# cell, job.sh --family) are one download, checked against the logs of every Job on that key, and
# each Job's own decision lines are printed under it. A half's lines read UNKNOWN short of 2c runs:
# the cell's decision is score.ts forward-cell over the whole key (run-cell.sh runs it).
# With <rig checkout> (a checkout at the batch's commit with its node_modules), it then runs that
# checkout's `rig.sh check-stored` over one download of the whole batch (collect/<batch>/all, which
# leaves each checked run under collect/<batch>/all/checked) and every log of every Job, when no
# fault came before. Every file it writes is under $SKILL_TOOL_WORK (logs/, store/, collect/<batch>/).
# It exits 1 when a store's objects or a Job's logs are at fault, else 0. A cell's decision changes
# no status: it is a measurement.
#
# Inputs (README.md, "Inputs"): SKILL_TOOL_MANAGER_KUBECONFIG, SKILL_TOOL_WORKER_KUBECONFIG,
# SKILL_TOOL_NAMESPACE, SKILL_TOOL_STORE_PREFIX, SKILL_TOOL_LOG_PROJECT and SKILL_TOOL_WORK.
set -euo pipefail
# One group, read whole before it runs, so an edit of this file never reaches a running copy.
{
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)
tool=forward-collect.sh
# shellcheck source=lib.sh
. "$here/lib.sh"
[ $# -ge 1 ] && [ $# -le 2 ] || die "usage: forward-collect.sh <batch tsv> [<rig checkout>]"
tsv=$(realpath -e -- "$1") || die "no batch file $1"
rig=${2:-}
if [ -n "$rig" ]; then
  rig=$(realpath -e -- "$rig")/packages/pi-legion/scripts/skill-scenarios/rig.sh
  [ -f "$rig" ] || die "no rig.sh at $rig"
fi
need_collect_inputs
need_file SKILL_TOOL_WORKER_KUBECONFIG
need_work
command -v bun >/dev/null || die "no bun on PATH: forward-logs.ts reads Cloud Logging under it"
ns=$SKILL_TOOL_NAMESPACE
store_bucket=$(gs_bucket "$SKILL_TOOL_STORE_PREFIX") store_path=$(gs_path "$SKILL_TOOL_STORE_PREFIX")
api=$storage_api/storage/v1/b/$store_bucket/o
batch=$(basename -- "$tsv" .tsv)
logs=$work/logs store=$work/store col=$work/collect/$batch
mgr() { KUBECONFIG=$SKILL_TOOL_MANAGER_KUBECONFIG kubectl -n "$ns" "$@"; }
wk() { KUBECONFIG=$SKILL_TOOL_WORKER_KUBECONFIG kubectl -n "$ns" "$@"; }

cases=() jobs=() keys=()
while IFS=$'\t' read -r c j k; do
  [ "$c" != cell ] || continue
  [[ $c =~ ^forward-(only|owner):[a-z0-9-]+:[a-z-]+$ ]] && [[ $j =~ ^[a-z0-9-]+$ ]] ||
    die "the line '$c $j $k' of $tsv is no cell, job and key"
  # The key names store/<key>, which the download deletes with rm -rf and fills.
  need_segment "$tsv names the store key" "$k"
  cases+=("$c") jobs+=("$j") keys+=("$k")
done <"$tsv"
[ ${#jobs[@]} -gt 0 ] || die "$tsv names no Job"
mkdir -p "$logs" "$store" "$col"
# Each store key once, in batch order, with the Jobs on it (the two halves of a cell share one).
ukeys=() ucells=()
declare -A key_jobs=()
for i in "${!jobs[@]}"; do
  k=${keys[$i]}
  if [ -z "${key_jobs[$k]:-}" ]; then
    ukeys+=("$k") ucells+=("${cases[$i]}")
    key_jobs[$k]=${jobs[$i]}
  else
    key_jobs[$k]="${key_jobs[$k]} ${jobs[$i]}"
  fi
done
faults=0
fault() {
  echo "FAULT $*"
  faults=$((faults + 1))
}

# from_logging JOB DIR: the Job's container logs from Cloud Logging, each pod's lines oldest first
# into DIR/<pod>.log; prints `<pod>\t<its first line's time>\t<file>` for each, in that order
# (forward-logs.ts).
from_logging() {
  bun "$here/forward-logs.ts" "$1" "$2" "$ns" "$SKILL_TOOL_LOG_PROJECT"
}

# worker_attempts JOB: each pod of JOB on the worker; the whole log of each pod whose container has
# terminated and that no earlier read saved, as logs/<pod>.log, with its creation time in
# collect/<batch>/<job>.attempts.
worker_attempts() {
  local job=$1 pods pod state
  pods=$(wk get pods -l "batch.kubernetes.io/job-name=$job" -o json 2>"$col/$job.worker-err") || {
    echo "   $job: the worker answered: $(head -c 200 "$col/$job.worker-err")"
    return 0
  }
  while IFS=$'\t' read -r pod created; do
    [ -n "$pod" ] || continue
    ! grep -q -- "^$pod	worker	" "$col/$job.attempts" 2>/dev/null || continue
    state=$(jq -c --arg p "$pod" '.items[] | select(.metadata.name == $p) | (.status.containerStatuses // [])[0].state // {}' <<<"$pods")
    [[ $state == *'"terminated"'* ]] || continue
    if wk logs "pod/$pod" >"$logs/$pod.log" 2>"$col/$pod.kubectl-err"; then
      echo "   $pod: $(jq -r '.terminated | "exit \(.exitCode), \(.reason), \(.startedAt) to \(.finishedAt)"' <<<"$state"); its log saved from the worker"
      printf '%s\tworker\t%s\t%s\n' "$pod" "$created" "$logs/$pod.log" >>"$col/$job.attempts"
    else
      echo "   $pod: kubectl logs on the worker failed ($(head -c 200 "$col/$pod.kubectl-err"))"
    fi
  done < <(jq -r '.items | sort_by(.metadata.creationTimestamp)[] | [.metadata.name, .metadata.creationTimestamp] | @tsv' <<<"$pods")
}

ends() { grep -q '^job: end:' "$1" 2>/dev/null; }
lines() { wc -l <"$1" 2>/dev/null || echo 0; }

# collect_logs JOB: every attempt's log of JOB, oldest first, into collect/<batch>/<job>.logs.
# Returns 0 when the newest attempt's log holds its `job: end:` line, else 1.
collect_logs() {
  local job=$1 list=$col/$1.logs cloud=$col/cloud/$1 pod kind at file
  local -A file_of=() at_of=()
  worker_attempts "$job"
  while IFS=$'\t' read -r pod kind at file; do
    [ -n "$pod" ] || continue
    file_of[$pod]=$file at_of[$pod]=$at
  done < <(cat "$col/$job.attempts" 2>/dev/null)
  # Cloud Logging also holds the attempts the worker deleted before they were read, and the whole
  # of a log the worker cut.
  rm -rf -- "$cloud"
  mkdir -p "$cloud"
  if from_logging "$job" "$cloud" >"$cloud.order"; then
    while IFS=$'\t' read -r pod at file; do
      [ -n "$pod" ] || continue
      # A worker copy is kept where it holds the end line and the cloud copy does not, or where
      # neither does and it is the longer; else the cloud copy is the attempt's log.
      if [ -n "${file_of[$pod]:-}" ] && { { ends "${file_of[$pod]}" && ! ends "$file"; } ||
        { ! ends "${file_of[$pod]}" && ! ends "$file" && [ "$(lines "${file_of[$pod]}")" -ge "$(lines "$file")" ]; }; }; then
        continue
      fi
      cp -- "$file" "$logs/$pod.log"
      file_of[$pod]=$logs/$pod.log
      [ -n "${at_of[$pod]:-}" ] || at_of[$pod]=$at
    done <"$cloud.order"
  else
    echo "   $job: Cloud Logging answered no log (the line above says why)"
  fi
  : >"$list"
  for pod in "${!file_of[@]}"; do printf '%s\t%s\n' "${at_of[$pod]}" "${file_of[$pod]}"; done | LC_ALL=C sort | cut -f2 >"$list"
  [ -s "$list" ] && ends "$(tail -n 1 "$list")"
}

echo "== waiting for the ${#jobs[@]} Jobs to end"
declare -A ended=()
while [ ${#ended[@]} -lt ${#jobs[@]} ]; do
  for j in "${jobs[@]}"; do
    [ -z "${ended[$j]:-}" ] || continue
    if ! out=$(mgr get "job/$j" -o json 2>"$col/get.err"); then
      case $(<"$col/get.err") in *NotFound*) ;; *)
        echo "   $j: the manager answered: $(head -c 300 "$col/get.err")"
        continue
        ;;
      esac
      echo "$j: gone from the manager (deleted, or its ttlSecondsAfterFinished ran)"
      collect_logs "$j" || fault "$j: gone from the manager, and its newest attempt's log has no \`job: end:\` line: its end is unknown"
      ended[$j]=gone
      continue
    fi
    conds=$(jq -r '[.status.conditions[]? | select(.status == "True") | .type] | join(" ")' <<<"$out")
    case " $conds " in
    *" Complete "* | *" Failed "*)
      at=$(jq -r '[.status.conditions[]? | select(.status == "True" and (.type == "Complete" or .type == "Failed")) | .lastTransitionTime][0] // empty' <<<"$out")
      since=$(($(date +%s) - $(date -d "${at:-now}" +%s)))
      if collect_logs "$j"; then
        echo "$j: ended, conditions $conds; $(jq -r '"\(.status.succeeded // 0) pods succeeded, \(.status.failed // 0) failed"' <<<"$out")"
        ended[$j]=$conds
      elif [ "$since" -ge 600 ]; then
        fault "$j: ended ($conds) $since s ago, and its newest attempt's log has no \`job: end:\` line in any log read"
        ended[$j]=$conds
      else
        echo "   $j: ended $since s ago; its newest attempt's log has no \`job: end:\` line yet: read again"
      fi
      ;;
    *) worker_attempts "$j" ;;
    esac
  done
  [ ${#ended[@]} -ge ${#jobs[@]} ] || sleep 60
done

for i in "${!ukeys[@]}"; do
  c=${ucells[$i]} k=${ukeys[$i]} dir=$store/${ukeys[$i]}
  read -r -a kjobs <<<"${key_jobs[$k]}"
  echo "== $c: job ${kjobs[*]}, store $SKILL_TOOL_STORE_PREFIX$k/"
  jlogs=()
  for j in "${kjobs[@]}"; do
    echo "   $j: ${ended[$j]}"
    mapfile -t -O "${#jlogs[@]}" jlogs <"$col/$j.logs"
  done
  [ ${#jlogs[@]} = 0 ] || echo "   logs: ${jlogs[*]}"
  # The download, every page of the key's list.
  rm -rf -- "$dir"
  mkdir -p "$dir"
  prefix=$store_path$k/
  if ! items=$(gcs_items "$store_bucket" "$prefix"); then
    fault "$c: the list of $SKILL_TOOL_STORE_PREFIX$k/ failed"
    items=''
  fi
  n=0
  while IFS= read -r name; do
    [ -n "$name" ] || continue
    n=$((n + 1))
    rel=${name#"$prefix"}
    [[ $rel =~ ^runs/[A-Za-z0-9_-]+\.(tar\.gz|row\.json)$ ]] || {
      fault "$c: the store holds $name, which is no run's object; not downloaded"
      continue
    }
    mkdir -p "$dir/runs"
    code=$(gcs -o "$dir/$rel" -w '%{http_code}' "$api/$(uri "$name")?alt=media") || code=000
    [ "$code" = 200 ] || fault "$c: the get of $name answered HTTP $code"
  done < <(jq -r '.name' <<<"$items" 2>/dev/null)
  echo "   downloaded $n objects into $dir"
  # The checks: each object against the last `stored` or `got` line of its name, each logged name
  # against the download, each row's pack against its pack.
  declare -A logged=()
  if [ ${#jlogs[@]} -gt 0 ]; then
    while read -r _ name _ hex; do logged[$name]=$hex; done < <(grep -hE '^(stored|got) runs/[A-Za-z0-9_-]+\.(tar\.gz|row\.json) sha256 [0-9a-f]{64}$' "${jlogs[@]}" || true)
  fi
  for file in "$dir"/runs/*; do
    [ -f "$file" ] || continue
    rel=runs/${file##*/} hex=$(sha256sum <"$file") hex=${hex%% *}
    if [ -z "${logged[$rel]:-}" ]; then
      fault "$c: $rel is in the store and no stored line of the Job's logs names it"
    elif [ "${logged[$rel]}" != "$hex" ]; then
      fault "$c: $rel is $hex, and the Job's log stored ${logged[$rel]}: the object is not the one the Job stored"
    else
      echo "   match $rel sha256 $hex"
    fi
    if [[ $rel == *.row.json ]]; then
      pack=${file%.row.json}.tar.gz want=$(jq -r '.pack // empty' "$file" 2>/dev/null)
      if [ ! -f "$pack" ]; then
        fault "$c: $rel names a pack, and runs/${pack##*/} is not in the store"
      elif [ "$want" != "$(sha256sum <"$pack" | cut -d' ' -f1)" ]; then
        fault "$c: $rel names the pack $want, and runs/${pack##*/} is another"
      fi
    fi
  done
  for name in "${!logged[@]}"; do
    [ -f "$dir/$name" ] || fault "$c: the Job's log stored $name, and the store does not hold it"
  done
  unset logged
  # The cell's decision and the end, from the newest attempt's log of each Job on the key.
  for j in "${kjobs[@]}"; do
    mapfile -t own <"$col/$j.logs"
    [ ${#own[@]} -gt 0 ] || continue
    [ ${#kjobs[@]} = 1 ] || echo "   -- job $j"
    last=${own[-1]}
    grep -E '^(UNKNOWN|PENDING|WORLD (PASSED|FAILED)|CONTROL (PASSED|BIT|NOT BY ITS CAUSE)|head Job of |discarded |PATH |source )|^[^ ]+ \([^)]*\) failed: ' "$last" | sed 's/^/   /' || echo "   no cell line in $last"
    grep -E '^(job: scored-job.sh exited|job: memory:|job: test databases:|job: end:|job: refused:|scored-job: )' "$last" | grep -vE '^scored-job: (the model|bun install)' | sed 's/^/   /' || true
    echo "   last line: $(tail -n 1 "$last")"
  done
done

if [ -n "$rig" ]; then
  echo "== rig.sh check-stored over the whole batch ($rig)"
  all=$col/all
  rm -rf -- "$all"
  mkdir -p "$all/runs"
  for k in "${ukeys[@]}"; do
    for file in "$store/$k"/runs/*; do
      [ -f "$file" ] || continue
      if [ -e "$all/runs/${file##*/}" ]; then
        fault "runs/${file##*/} is in two keys' stores; check-stored is not run"
        continue 2
      fi
      cp -- "$file" "$all/runs/"
    done
  done
  all_logs=()
  for j in "${jobs[@]}"; do mapfile -t -O "${#all_logs[@]}" all_logs <"$col/$j.logs"; done
  if [ "$faults" = 0 ]; then
    set +e
    SKILL_SCENARIOS_WORK=$col/rig-work bash "$rig" check-stored "$all" "${all_logs[@]}"
    status=$?
    set -e
    echo "check-stored exited $status"
    [ "$status" = 0 ] || faults=$((faults + 1))
  else
    echo "check-stored is not run: the batch has $faults faults"
  fi
fi
echo "== forward-collect.sh: ${#jobs[@]} Jobs, $faults faults"
[ "$faults" = 0 ]
}
