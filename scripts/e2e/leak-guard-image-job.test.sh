#!/usr/bin/env bash
set -uo pipefail
here=$(cd "$(dirname "$0")" && pwd)
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
bad=0
unset LEAK_GUARD_NODE_SELECTOR LEAK_GUARD_LOG_PROJECT
export HOME=$work PATH="$work:$PATH"
cat >"$work/kubectl" <<'SH'
#!/bin/bash
echo "kubectl $*" >>"$HOME/calls"
case " $* " in
*" --context "*) exit 97 ;;
*" auth can-i "*) echo yes ;;
*" create -o jsonpath="*) echo "leak-abcde job-uid kueue.x-k8s.io/multikueue" ;;
*" workloads.kueue.x-k8s.io "*) [[ " $* " == *" -l kueue.x-k8s.io/job-uid=job-uid "* ]] || exit 93 ;;&
*" wait "*) ;;
*" get workloads.kueue.x-k8s.io "*clusterName*) echo far-worker ;;
*" get workloads.kueue.x-k8s.io "*) ;;
*" config get-contexts "*) echo manager ;;
*" config current-context "*) echo manager ;;
*" get job leak-abcde -o jsonpath="*)
  n=$(($(cat "$HOME/looks" 2>/dev/null || echo 0) + 1)); echo "$n" >"$HOME/looks"
  ((n > UNREAD)) || { echo 'net/http: TLS handshake timeout' >&2; exit 1; }
  ((n < 3)) || echo "SuccessCriteriaMet $END " ;;
*" get job leak-abcde "* | *" delete job leak-abcde "*) ;;
*) exit 96 ;;
esac
SH
cat >"$work/gcloud" <<'SH'
#!/bin/bash
echo "gcloud $*" >>"$HOME/calls"
[[ $* == "logging read "*'resource.labels.container_name="probe"'*"--project=logs-project"* ]] || exit 95
n=$(($(cat "$HOME/reads" 2>/dev/null || echo 0) + 1)); echo "$n" >"$HOME/reads"
((n != DOWN)) || { echo 'UNAVAILABLE: fixture' >&2; exit 1; }
case $3 in
*'labels."k8s-pod/job-name"="leak-abcde"'*)
  if ((n <= MOVED)); then echo leak-abcde-before; elif ((n >= NAMED)); then echo leak-abcde-pod; fi ;;
*'resource.labels.pod_name="leak-abcde-before" timestamp>="20'*) echo 'a case held' ;;
*'resource.labels.pod_name="leak-abcde-pod" timestamp>="20'*) echo 'a case held'; ((n < LATE)) || echo "$RESULT" ;;
*) exit 94 ;;
esac
SH
printf '#!/bin/sh\n' >"$work/sleep"
chmod +x "$work"/{kubectl,gcloud,sleep}
image=registry.invalid/worker@sha256:$(printf 'a%.0s' {1..64})
script=$here/leak-guard-image-job.sh
try() {
  local name=$1 want=$2 text=$3 rc=0
  local -a settings=()
  shift 3
  while [[ $1 != -- ]]; do
    settings+=("$1")
    shift
  done
  shift
  rm -f "$work"/{looks,reads,calls}
  env END=Complete RESULT='JOB-RESULT pass' LATE=0 NAMED=0 MOVED=0 UNREAD=0 DOWN=0 "${settings[@]}" bash "$script" --image "$image" \
    --namespace off --node-selector a=b "$@" >"$work/out" 2>&1 || rc=$?
  if [[ $rc == "$want" ]] && grep -qF -- "$text" "$work/out" && [[ $(grep -c 'delete job leak-abcde' "$work/calls") == 1 ]]; then
    echo "ok: $name (exit $rc)"
  else
    echo "FAIL: $name: exit $rc, want $want with '$text' and one delete"
    cat "$work/out"
    bad=1
  fi
}
try "a pass whose log is there" 0 "head ($image): pass" -- --log-project logs-project
try "a pass whose last line is late" 0 "head ($image): pass" LATE=4 -- --log-project logs-project
try "a pod name that is late" 0 "head ($image): pass" NAMED=2 -- --log-project logs-project
try "a Job that moved to another worker" 0 "head ($image): pass" MOVED=1 -- --log-project logs-project
try "one failed read of the Job" 0 "TLS handshake timeout" UNREAD=1 -- --log-project logs-project
try "one failed look for the pod" 0 "UNAVAILABLE: fixture" DOWN=1 -- --log-project logs-project
try "one failed read of the log" 0 "UNAVAILABLE: fixture" DOWN=2 -- --log-project logs-project
try "no pod name" 2 "carries no JOB-RESULT line, so it decided nothing" NAMED=99 -- --log-project logs-project
try "a check that did not hold" 1 "head ($image): fail" END=Failed RESULT='JOB-RESULT fail' -- --log-project logs-project
try "no last line" 2 "carries no JOB-RESULT line, so it decided nothing" LATE=99 -- --log-project logs-project
try "a pass in the log of a failed Job" 2 "so its log's pass decides nothing" END=Failed -- --log-project logs-project
try "no log project" 2 "or give --log-project" --
script=$work/short/leak-guard-image-job.sh
mkdir "$work/short"
cp "$here/leak-guard-image-probe.sh" "$work/short"
sed -E 's/^(pod_wait|verdict_wait)=[0-9]+$/\1=1/' "$here/leak-guard-image-job.sh" >"$script"
try "a Job that never ends" 3 "the Job did not end inside 2s" END=Suspended -- --log-project logs-project
exit "$bad"
