#!/usr/bin/env bash
# probe-type.sh <machine type> <out dir>: one small probe Job, named not-a-reading, on the manager with
# a preference for <machine type> (the manager refuses a required one) and the zone rule; once its
# pod runs, the node's instance type, zone, allocatable CPU and memory and the pod's /proc/cpuinfo
# model name are read, the Job is deleted by its exact name and the delete is checked. Writes each
# command's output to <out dir>/probe.txt.
set -uo pipefail
type=${1:?usage: probe-type.sh <machine type> <out dir>} out=${2:?usage: probe-type.sh <machine type> <out dir>}
mkdir -p "$out"
manager=(env KUBECONFIG="$TMPDIR/multikueue-kubeconfig" kubectl -n builds)
worker=(env -u KUBECONFIG kubectl -n builds)
log=$out/probe.txt
run() { echo "\$ $*" >> "$log"; "$@" >> "$log" 2>&1; }
# PROBE_CPU and PROBE_MEM set its request (1 CPU and 1 Gi by default; the c-shaped Job's request
# makes the cluster place it as it would place that Job). PROBE_CLASS names its compute class.
jq -n --arg type "$type" --arg cpu "${PROBE_CPU:-1}" --arg mem "${PROBE_MEM:-1Gi}" --arg class "${PROBE_CLASS:-default}" '{apiVersion: "batch/v1", kind: "Job",
  metadata: {generateName: "infra-7290-probe-type-not-a-reading-", namespace: "builds",
    labels: {owner: "sjawhar", project: "infra", "theorem.dev/omp-session": "01a28e10-4f26-7726-ba42-995ba6615cc5"},
    annotations: {"theorem.dev/omp-session-title": "INFRA-7290 machine type probe (not a reading)"}},
  spec: {backoffLimit: 0, ttlSecondsAfterFinished: 600, activeDeadlineSeconds: 3600,
    template: {metadata: {labels: {owner: "sjawhar", project: "infra", "theorem.dev/kind": "infra-7290-probe-not-a-reading"},
        annotations: {"theorem.dev/cluster": "dispatch"}},
      spec: {restartPolicy: "Never", automountServiceAccountToken: false, activeDeadlineSeconds: 3600,
        securityContext: {runAsNonRoot: true, runAsUser: 65534, runAsGroup: 65534, seccompProfile: {type: "RuntimeDefault"}},
        nodeSelector: {"cloud.google.com/compute-class": $class},
        affinity: {nodeAffinity: {
          requiredDuringSchedulingIgnoredDuringExecution: {nodeSelectorTerms: [{matchExpressions: [{key: "topology.kubernetes.io/zone", operator: "NotIn", values: ["us-west1-b"]}]}]},
          preferredDuringSchedulingIgnoredDuringExecution: [{weight: 100, preference: {matchExpressions: [{key: "node.kubernetes.io/instance-type", operator: "In", values: [$type]}]}}]}},
        containers: [{name: "probe", image: "mirror.gcr.io/library/busybox:1.36",
          command: ["sh", "-c", "echo PROBE node=$NODE_NAME nproc=$(nproc) model=\"$(grep -m1 \"model name\" /proc/cpuinfo | cut -d: -f2- | sed \"s/^ *//\")\"; sleep 600"],
          env: [{name: "NODE_NAME", valueFrom: {fieldRef: {fieldPath: "spec.nodeName"}}}],
          securityContext: {allowPrivilegeEscalation: false, capabilities: {drop: ["ALL"]}},
          resources: {requests: {cpu: $cpu, memory: $mem}, limits: {cpu: $cpu, memory: $mem}}}]}}}}' > "$out/probe-job.json"
run "${manager[@]}" create --dry-run=server -f "$out/probe-job.json" -o jsonpath='{.metadata.labels.kueue\.x-k8s\.io/queue-name} {.spec.managedBy}{"\n"}' || { echo "server dry run refused" >> "$log"; exit 1; }
job=$("${manager[@]}" create -f "$out/probe-job.json" -o jsonpath='{.metadata.name}') || { echo "create failed" >> "$log"; exit 1; }
echo "created $job at $(date -u +%FT%TZ)" >> "$log"
node='' line=''
for _ in $(seq 1 90); do
  pod=$("${worker[@]}" get pods -l "batch.kubernetes.io/job-name=$job" -o jsonpath='{.items[0].metadata.name}' 2> /dev/null)
  node=$("${worker[@]}" get pods -l "batch.kubernetes.io/job-name=$job" -o jsonpath='{.items[0].spec.nodeName}' 2> /dev/null)
  [ -n "$pod" ] && line=$("${worker[@]}" logs "$pod" 2> /dev/null | grep -m1 '^PROBE ')
  [ -n "$line" ] && break
  sleep 10
done
echo "pod $pod on node ${node:-none} at $(date -u +%FT%TZ)" >> "$log"
echo "$line" >> "$log"
[ -n "$node" ] && run env -u KUBECONFIG kubectl get node "$node" -o jsonpath='{.metadata.labels.node\.kubernetes\.io/instance-type} {.metadata.labels.topology\.kubernetes\.io/zone} {.metadata.labels.cloud\.google\.com/gke-nodepool} allocatable_cpu={.status.allocatable.cpu} allocatable_memory={.status.allocatable.memory} capacity_cpu={.status.capacity.cpu} capacity_memory={.status.capacity.memory}{"\n"}'
run "${manager[@]}" delete job "$job" --wait=false
for _ in $(seq 1 30); do
  [ -z "$("${manager[@]}" get job "$job" --ignore-not-found -o name 2> /dev/null)" ] &&
    [ -z "$("${worker[@]}" get pods -l "batch.kubernetes.io/job-name=$job" -o name 2> /dev/null)" ] && { echo "deleted $job: the manager holds no Job and the worker no pod ($(date -u +%FT%TZ))" >> "$log"; exit 0; }
  sleep 10
done
echo "the delete of $job is not confirmed" >> "$log"
exit 2
