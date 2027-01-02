#!/usr/bin/env bash
# Collects one oracle Job that oracle-job.sh created: waits for its terminal condition, saves each
# pod's log, gets each pod's results.tgz, checks it against the SHA-256 that the pod's log printed,
# unpacks it, and, with --delete, deletes the Job by name with its UID as a precondition.
# Public route: the Job is on the MultiKueue manager, its pods on a worker, and results.tgz is in the
# build I/O bucket; each answer must hash to the SHA-256 in the pod's result.json.
# Private route: the Job is a session job pod in engineering on theorem-us-central1; results.tgz is
# in the pod log as base64 chunks and must hold only digest files (result.json, sample-public.json,
# digests.json, commit, job.log).
#
# Usage: oracle-collect.sh --receipts <dir from oracle-job.sh> --dest <new dir> [--delete]
# The oracle answers end up in <dest>/oracle (result.json, commit, <name>.stdout ...).
set -euo pipefail

receipts='' dest='' delete=false worker=${ORACLE_WORKER_CONTEXT:-theorem-us-central1}
while (($#)); do
  case $1 in
    --receipts) receipts=${2:?}; shift 2 ;;
    --dest) dest=${2:?}; shift 2 ;;
    --delete) delete=true; shift ;;
    *) printf 'unknown argument: %s\n' "$1" >&2; exit 2 ;;
  esac
done
[[ -f $receipts/receipt.env && -n $dest ]] || { echo 'usage: oracle-collect.sh --receipts <dir> --dest <new dir> [--delete]' >&2; exit 2; }
JOB='' UID_='' RUN='' COMMIT='' BUCKET='' CONTEXT='' NAMESPACE='' ROUTE=public
while IFS='=' read -r key value; do
  case $key in
    JOB) JOB=$value ;; UID) UID_=$value ;; RUN) RUN=$value ;; COMMIT) COMMIT=$value ;;
    BUCKET) BUCKET=$value ;; CONTEXT) CONTEXT=$value ;; NAMESPACE) NAMESPACE=$value ;; ROUTE) ROUTE=$value ;;
  esac
done <"$receipts/receipt.env"
container=build
if [[ $ROUTE == private ]]; then worker=$CONTEXT container=session; fi
[[ -n $JOB && -n $UID_ && -n $RUN && $COMMIT =~ ^[0-9a-f]{40}$ ]] || { echo "receipt.env is incomplete" >&2; exit 2; }
mkdir -- "$dest"
manager() { kubectl --context "$CONTEXT" -n "$NAMESPACE" "$@"; }
worker_kube() { kubectl --context "$worker" -n "$NAMESPACE" "$@"; }

# MultiKueue removes the worker's pods as soon as the manager's Job finishes, so each pod's log is
# followed from the moment the pod starts; a read after the end finds no pod.
declare -A following=()
follow_pods() {
  local pods pod phase
  pods=$(worker_kube get pods -l "job-name=$JOB" -o json 2>/dev/null) || return 0
  [[ $(jq '.items | length' <<<"$pods") -gt 0 ]] && printf '%s\n' "$pods" >"$dest/pods.json"
  while read -r pod phase; do
    [[ -n $pod && $phase != Pending && -z ${following[$pod]:-} ]] || continue
    timeout 18000 kubectl --context "$worker" -n "$NAMESPACE" logs -f "$pod" -c "$container" >"$dest/$pod.log" 2>"$dest/$pod.log-error" &
    following[$pod]=$!
  done < <(jq -r '.items[] | "\(.metadata.name) \(.status.phase)"' <<<"$pods")
}

terminal=''
while [[ -z $terminal ]]; do
  manager get job "$JOB" -o json >"$dest/job.json" || { printf 'UNKNOWN: cannot read Job %s\n' "$JOB" >&2; exit 2; }
  [[ $(jq -r .metadata.uid "$dest/job.json") == "$UID_" ]] || { printf 'UNKNOWN: Job %s is not UID %s\n' "$JOB" "$UID_" >&2; exit 2; }
  terminal=$(jq -r '[.status.conditions[]? | select(.status == "True" and (.type == "Complete" or .type == "Failed")) | .type][0] // empty' "$dest/job.json")
  [[ -n $terminal ]] || { follow_pods; sleep 20; }
done
printf '%s Job %s: %s\n' "$(date -u +%FT%TZ)" "$JOB" "$terminal"
for pod in "${!following[@]}"; do
  wait "${following[$pod]}" || true
  [[ -s $dest/$pod.log ]] || printf 'note: no log read for %s (%s)\n' "$pod" "$(head -c 200 "$dest/$pod.log-error")"
done
((${#following[@]} > 0)) || printf 'note: no pod of %s was seen running, so no pod log was saved\n' "$JOB"

if [[ $ROUTE == private ]]; then
  # The pod stays until the Job's TTL: read its whole log again, then rebuild results.tgz from it.
  good=''
  while read -r pod; do
    [[ -n $pod ]] || continue
    worker_kube logs "$pod" -c "$container" >"$dest/$pod.log-final" 2>>"$dest/$pod.log-error" || true
    if [[ ! -f $dest/$pod.log ]] || (($(wc -c <"$dest/$pod.log-final") >= $(wc -c <"$dest/$pod.log"))); then
      mv "$dest/$pod.log-final" "$dest/$pod.log"
    fi
    rm -f -- "$dest/$pod.log-final"
    line=$(grep '^oracle-result=log ' "$dest/$pod.log" | tail -n 1 || true)
    [[ -n $line ]] || { printf 'note: %s printed no result\n' "$pod"; continue; }
    logged=$(sed -n 's/^oracle-result=log sha256 \([0-9a-f]*\) bytes \([0-9]*\) chunks \([0-9]*\)$/\1/p' <<<"$line")
    chunks=$(sed -n 's/^oracle-result=log sha256 [0-9a-f]* bytes [0-9]* chunks \([0-9]*\)$/\1/p' <<<"$line")
    mkdir -p "$dest/pods/$pod"
    grep "^oracle-chunk [0-9]*/$chunks " "$dest/$pod.log" | awk '{ print $3 }' | base64 -d >"$dest/pods/$pod/results.tgz" || true
    got=$(grep -c "^oracle-chunk [0-9]*/$chunks " "$dest/$pod.log" || true)
    digest=$(sha256sum "$dest/pods/$pod/results.tgz" | cut -d' ' -f1)
    if [[ $got != "$chunks" || $digest != "$logged" ]]; then
      printf 'refused: %s: %s of %s chunks, SHA-256 %s, logged %s\n' "$pod" "$got" "$chunks" "$digest" "$logged" >&2
      continue
    fi
    printf '%s: results.tgz from the pod log, %s chunks, sha256 %s (pod log: %s)\n' "$pod" "$chunks" "$digest" "$logged"
    tar -xzf "$dest/pods/$pod/results.tgz" -C "$dest/pods/$pod"
    others=$(cd "$dest/pods/$pod" && find . -type f ! -name results.tgz ! -name job.log ! -name result.json ! -name sample-public.json ! -name digests.json ! -name commit)
    [[ -z $others ]] || { printf 'refused: %s output holds files that are not digests (%s)\n' "$pod" "$(wc -l <<<"$others")" >&2; continue; }
    if grep -qx 'oracle-exit=0' "$dest/pods/$pod/job.log" && [[ -f $dest/pods/$pod/oracle/result.json ]] &&
      [[ $(cat "$dest/pods/$pod/oracle/commit") == "$COMMIT" ]]; then
      good=$pod
    fi
  done < <(worker_kube get pods -l "job-name=$JOB" -o jsonpath='{range .items[*]}{.metadata.name}{"\n"}{end}')
  [[ -n $good ]] || { printf 'FAILED: no pod of %s finished with oracle-exit=0 and a result for %s\n' "$JOB" "$COMMIT" >&2; exit 1; }
  cp -a "$dest/pods/$good/oracle" "$dest/oracle"
  jq -c '{commit, route, engine: .engine.version, node: .engine.node, libSha256: .engine.libSha256, timings, sample, stability,
    commands: [.commands[] | {name, exitCode, stdoutBytes, stderrBytes, repeatEqual, ms}]}' "$dest/oracle/result.json"
  if $delete; then
    body=$(mktemp)
    printf '{"kind":"DeleteOptions","apiVersion":"v1","propagationPolicy":"Background","preconditions":{"uid":"%s"}}' "$UID_" >"$body"
    kubectl --context "$CONTEXT" delete --raw "/apis/batch/v1/namespaces/$NAMESPACE/jobs/$JOB" -f "$body" ||
      printf 'note: could not delete Job %s; its TTL removes it\n' "$JOB"
    rm -f -- "$body"
  fi
  exit 0
fi

mapfile -t objects < <(gcloud storage ls "gs://$BUCKET/out/infra/$RUN/**" 2>/dev/null | grep '/results\.tgz$' || true)
if ((${#objects[@]} == 0)); then
  mapfile -t objects < <(cat "$dest"/*.log 2>/dev/null | sed -n 's/^oracle-result=\(gs:[^ ]*\) .*/\1/p')
fi
((${#objects[@]} > 0)) || { printf 'UNKNOWN: no results.tgz under gs://%s/out/infra/%s/ and none named in a pod log\n' "$BUCKET" "$RUN" >&2; exit 2; }

good=''
for object in "${objects[@]}"; do
  pod=$(basename "$(dirname "$object")")
  mkdir -p "$dest/pods/$pod"
  gcloud storage cp --quiet "$object" "$dest/pods/$pod/results.tgz"
  gcloud storage objects describe "$object" --format='value(generation)' >"$dest/pods/$pod/generation" || true
  digest=$(sha256sum "$dest/pods/$pod/results.tgz" | cut -d' ' -f1)
  logged=$(sed -n "s|^oracle-result=$object sha256 \([0-9a-f]*\) .*|\1|p" "$dest/$pod.log" 2>/dev/null || true)
  if [[ -n $logged && $logged != "$digest" ]]; then
    printf 'refused: %s has SHA-256 %s; its pod logged %s\n' "$object" "$digest" "$logged" >&2
    continue
  fi
  printf '%s generation %s sha256 %s (pod log: %s)\n' "$object" "$(cat "$dest/pods/$pod/generation")" "$digest" "${logged:-not read}"
  tar -xzf "$dest/pods/$pod/results.tgz" -C "$dest/pods/$pod"
  if grep -qx 'oracle-exit=0' "$dest/pods/$pod/job.log" && [[ -f $dest/pods/$pod/oracle/result.json ]] &&
    [[ $(cat "$dest/pods/$pod/oracle/commit") == "$COMMIT" ]]; then
    # Each stdout must hash to what the pod wrote into result.json when it ran the command.
    if jq -r '.commands[] | "\(.stdoutSha256)  \(.name).stdout"' "$dest/pods/$pod/oracle/result.json" |
      (cd "$dest/pods/$pod/oracle" && sha256sum --quiet -c -); then
      good=$pod
    else
      printf 'refused: an answer of %s does not match the SHA-256 in its result.json\n' "$pod" >&2
    fi
  fi
done
[[ -n $good ]] || { printf 'FAILED: no pod of %s finished with oracle-exit=0 and a result for %s\n' "$JOB" "$COMMIT" >&2; exit 1; }
cp -a "$dest/pods/$good/oracle" "$dest/oracle"
jq -c '{commit, engine: .engine.version, node: .engine.node, libSha256: .engine.libSha256, timings, sample, stability,
  commands: [.commands[] | {name, exitCode, stdoutBytes, stdoutSha256, stderrBytes, stdoutNamesTreePath, repeatEqual, ms}]}' "$dest/oracle/result.json"

if $delete; then
  body=$(mktemp)
  printf '{"kind":"DeleteOptions","apiVersion":"v1","propagationPolicy":"Background","preconditions":{"uid":"%s"}}' "$UID_" >"$body"
  kubectl --context "$CONTEXT" delete --raw "/apis/batch/v1/namespaces/$NAMESPACE/jobs/$JOB" -f "$body"
  rm -f -- "$body"
  printf '\ndeleted Job %s (UID %s)\n' "$JOB" "$UID_"
fi
