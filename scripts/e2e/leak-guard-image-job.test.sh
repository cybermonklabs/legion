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
*" wait "*) ;;
*" get workloads.kueue.x-k8s.io "*clusterName*) echo far-worker ;;
*" get workloads.kueue.x-k8s.io "*) ;;
*" config get-contexts "*) echo manager ;;
*" config current-context "*) echo manager ;;
*" get job leak-abcde -o jsonpath="*)
  n=$(($(cat "$HOME/looks" 2>/dev/null || echo 0) + 1)); echo "$n" >"$HOME/looks"
  ((n < 3)) || echo "SuccessCriteriaMet $END " ;;
*" get job leak-abcde "* | *" delete job leak-abcde "*) ;;
*) exit 96 ;;
esac
SH
cat >"$work/gcloud" <<'SH'
#!/bin/bash
echo "gcloud $*" >>"$HOME/calls"
[[ $* == "logging read "*"--project=logs-project"* ]] || exit 95
n=$(($(cat "$HOME/reads" 2>/dev/null || echo 0) + 1)); echo "$n" >"$HOME/reads"
case $3 in
*'labels."k8s-pod/job-name"="leak-abcde"'*) echo leak-abcde-pod ;;
*'resource.labels.pod_name="leak-abcde-pod"'*) echo 'a case held'; ((n < LATE)) || echo "$RESULT" ;;
*) exit 94 ;;
esac
SH
printf '#!/bin/sh\n' >"$work/sleep"
chmod +x "$work"/{kubectl,gcloud,sleep}
image=registry.invalid/worker@sha256:$(printf 'a%.0s' {1..64})
try() { # NAME WANT-EXIT WANT-TEXT ENV... -- ARGS...
  local name=$1 want=$2 text=$3 rc=0
  local -a settings=()
  shift 3
  while [[ $1 != -- ]]; do
    settings+=("$1")
    shift
  done
  shift
  rm -f "$work"/{looks,reads,calls}
  env END=Complete RESULT='JOB-RESULT pass' LATE=0 "${settings[@]}" bash "$here/leak-guard-image-job.sh" --image "$image" \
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
try "a check that did not hold" 1 "head ($image): fail" END=Failed RESULT='JOB-RESULT fail' -- --log-project logs-project
try "no last line" 2 "carries no JOB-RESULT line, so it decided nothing" LATE=99 -- --log-project logs-project
try "a pass in the log of a failed Job" 2 "so its log's pass decides nothing" END=Failed -- --log-project logs-project
try "no log project" 2 "or give --log-project" --
exit "$bad"
