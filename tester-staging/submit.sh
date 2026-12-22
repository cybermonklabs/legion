#!/usr/bin/env bash
# Tester's throwaway: submit.sh MODE RUN SIDE COMMIT BASE ISOLATE GATE QUIET [VAR=VALUE ...]
# Renders one issue-list Job from COMMIT's own job files, optionally adds the pod anti-affinity
# against this issue's load/heap-only/v2-tenfold pods and the quiet-box gate env, dry-runs it on the
# MultiKueue manager and creates it.
set -Eeuo pipefail
mode=$1 run=$2 side=$3 commit=$4 base=$5 isolate=$6 gate=$7 quiet=$8
shift 8
ws=/legion/workspaces/cybermonklabs/legion/infra-7548
T=$(cat "$TMPDIR/.tester7548-dir")
out=$T/jobs
mkdir -p "$out"
export KUBECONFIG=$TMPDIR/multikueue-kubeconfig
export ISSUE_LIST_IMAGE=us-west1-docker.pkg.dev/theorem-agent-infra/legion/worker-infra@sha256:369ec3c4da58b0948ce423b7242ecfb1bb916acfb0d0b7fa0c417478f02571ff
export ISSUE_LIST_BUCKET=gs://theorem-build-io/out/infra-7548
export ISSUE_LIST_COMMIT=$commit ISSUE_LIST_BASE_COMMIT=$base ISSUE_LIST_RUN=$run
export OMP_SESSION_ID=$DISPATCH_SESSION_ID OMP_SESSION_TITLE="INFRA-7548 tester $mode $run"
[ "$side" = - ] || export ISSUE_LIST_SIDE=$side
for kv in "$@"; do export "${kv?}"; done
job=$(mktemp -d "$out/job.XXXXXX")
git -C "$ws" show "$commit:packages/envoy/loadtest/job/issue-list-job.yaml" >"$job/issue-list-job.yaml"
git -C "$ws" show "$commit:packages/envoy/loadtest/job/issue-list-run.sh" >"$job/issue-list-run.sh"
(cd "$job" && bash issue-list-run.sh render "$mode") >"$job/rendered.yaml"
ISOLATE=$isolate GATE=$gate QUIET=$quiet python3 - "$job/rendered.yaml" "$out/$run.yaml" <<'PY'
import os, sys
src, dst = sys.argv[1], sys.argv[2]
lines = open(src).read().split("\n")
if os.environ["ISOLATE"] == "1":
    at = [i for i, l in enumerate(lines) if l == "      nodeSelector:"]
    assert len(at) == 1, at
    block = ["      affinity:", "        podAntiAffinity:", "          requiredDuringSchedulingIgnoredDuringExecution:",
             "            - topologyKey: kubernetes.io/hostname", "              labelSelector:", "                matchExpressions:",
             "                  - key: theorem.dev/kind", "                    operator: In",
             "                    values: [infra-7548-issue-list-load, infra-7548-issue-list-heap-only, infra-7548-issue-list-v2-tenfold]"]
    lines = lines[:at[0]] + block + lines[at[0]:]
for name, val in (("LOADTEST_MAX_BUSY_BEFORE", os.environ["GATE"]), ("LOADTEST_QUIET_WAIT", os.environ["QUIET"])):
    if val and val != "-":
        env = [i for i, l in enumerate(lines) if l == "          env:"]
        assert len(env) == 1, env
        lines = lines[:env[0] + 1] + ["            - name: %s" % name, '              value: "%s"' % val] + lines[env[0] + 1:]
open(dst, "w").write("\n".join(lines))
PY
managed=$(kubectl create --dry-run=server -f "$out/$run.yaml" -o jsonpath='{.spec.managedBy}')
[ "$managed" = kueue.x-k8s.io/multikueue ] || { echo "dry run of $run: managedBy '$managed'" >&2; exit 1; }
name=$(kubectl -n builds create -f "$out/$run.yaml" -o name)
echo "$name $run $mode side=$side commit=${commit:0:8} base=${base:0:8} isolate=$isolate gate=$gate quiet=$quiet $*" | tee -a "$T/jobs.txt"
rm -rf -- "$job"
