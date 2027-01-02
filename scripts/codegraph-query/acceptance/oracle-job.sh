#!/usr/bin/env bash
# Submits the oracle Job for task hs (INFRA-6812): one managed build Job on the MultiKueue manager
# (context theorem-multikueue, namespace builds) that builds a fresh full stock CodeGraph index of one
# commit of a PUBLIC repository and runs the commands of fixture.json against it (oracle-run.sh).
# The results go to the build I/O bucket, gs://theorem-build-io/out/infra/<run>/<pod>/results.tgz,
# which is allowed only because the repository is public: the script refuses a private repository,
# whose paths and source lines may not go to a shared bucket (rulings 102 and 145).
#
# Usage: oracle-job.sh --repo <owner/name> --commit <40 hex> --receipts <new dir>
#                      [--ref <ref that holds the commit>] [--image <image@sha256:...>]
#                      [--fixture <fixture.json>] [--dry-run]
# Prints the Job's name, UID and run, and writes job.json, dry-run.json, created.json and
# receipt.env into --receipts for oracle-collect.sh.
set -euo pipefail

here=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
# legion-v59.3.0, the worker image that the codegraph-query Deployment runs (stock CodeGraph 1.6.4).
image=us-central1-docker.pkg.dev/theorem-agent-infra/ghcr/cybermonklabs/legion-worker@sha256:bbba827051c81e566848fcc99f67b172f8429f5c8936492cbef9f552177be8c2
context=${ORACLE_KUBE_CONTEXT:-theorem-multikueue}
namespace=builds
bucket=theorem-build-io
session=${ORACLE_OMP_SESSION:-01a295ab-538d-715a-b4b0-1aa259d4aec6}
repo='' commit='' ref='' receipts='' dry_run=false fixture=$here/fixture.json

while (($#)); do
  case $1 in
    --repo) repo=${2:?}; shift 2 ;;
    --commit) commit=${2:?}; shift 2 ;;
    --ref) ref=${2:?}; shift 2 ;;
    --image) image=${2:?}; shift 2 ;;
    --receipts) receipts=${2:?}; shift 2 ;;
    --fixture) fixture=${2:?}; shift 2 ;;
    --dry-run) dry_run=true; shift ;;
    *) printf 'unknown argument: %s\n' "$1" >&2; exit 2 ;;
  esac
done
[[ $repo =~ ^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$ ]] || { echo '--repo owner/name is required' >&2; exit 2; }
[[ $commit =~ ^[0-9a-f]{40}$ ]] || { echo '--commit must be 40 lowercase hex' >&2; exit 2; }
[[ -z $ref || $ref =~ ^refs/(heads|pull|tags)/[A-Za-z0-9_./-]+$ ]] || { echo '--ref must be a full ref name' >&2; exit 2; }
[[ $image == *@sha256:* ]] || { echo '--image must name a digest' >&2; exit 2; }
[[ -n $receipts ]] || { echo '--receipts <new dir> is required' >&2; exit 2; }
mkdir -- "$receipts"

visibility=$(gh api "repos/$repo" --jq '.private')
[[ $visibility == false ]] || {
  printf 'refused: %s is not public (private=%s); its oracle output may not go to the shared build bucket\n' "$repo" "$visibility" >&2
  exit 3
}
if [[ -n $ref ]]; then
  listed=$(env GIT_TERMINAL_PROMPT=0 GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 \
    git ls-remote "https://github.com/$repo.git" "$ref" | cut -f1)
  [[ $listed == "$commit" ]] || printf 'note: %s now names %s, not %s; the Job fetches the commit by its SHA\n' "$ref" "${listed:-nothing}" "$commit" >&2
fi

run=6812-hs-oracle-${commit:0:12}-$(od -An -N3 -tx1 /dev/urandom | tr -d ' \n')
title='INFRA-6812 hs oracle'
jq -n \
  --arg image "$image" --arg repo "$repo" --arg commit "$commit" --arg ref "$ref" --arg run "$run" \
  --arg bucket "$bucket" --arg session "$session" --arg title "$title" \
  --rawfile script "$here/oracle-run.sh" --rawfile fixture "$fixture" --rawfile runner "$here/run-commands.mjs" '
  {project: "infra", owner: "sami", "theorem.dev/kind": "codegraph-hs-oracle", "theorem.dev/omp-session": $session} as $labels |
  {"theorem.dev/omp-session-title": $title, "theorem.dev/head": $commit, "theorem.dev/hs-oracle-run": $run,
   "size.theorem.dev/source": "legion full build measured 25 min 18 s and 9.2 GB peak (dispatch://INFRA-6812/artifact/t0-legion-build-log); two builds per run"} as $annotations |
  {apiVersion: "batch/v1", kind: "Job",
   metadata: {generateName: "infra-6812-hs-oracle-", namespace: "builds", labels: $labels, annotations: $annotations},
   spec: {
     activeDeadlineSeconds: 14400, backoffLimit: 1, ttlSecondsAfterFinished: 86400, podReplacementPolicy: "Failed",
     podFailurePolicy: {rules: [
       {action: "Count", onPodConditions: [{type: "DisruptionTarget", status: "True"}]},
       {action: "FailJob", onExitCodes: {containerName: "build", operator: "NotIn", values: [0]}}]},
     template: {
       metadata: {labels: $labels, annotations: $annotations},
       spec: {
         activeDeadlineSeconds: 14400, restartPolicy: "Never", terminationGracePeriodSeconds: 60,
         automountServiceAccountToken: false,
         securityContext: {runAsNonRoot: true, runAsUser: 1000, runAsGroup: 1000, fsGroup: 1000, seccompProfile: {type: "RuntimeDefault"}},
         nodeSelector: {"cloud.google.com/compute-class": "build-long"}, runtimeClassName: "gvisor",
         volumes: [{name: "scratch", ephemeral: {volumeClaimTemplate: {spec: {
           accessModes: ["ReadWriteOnce"], storageClassName: "build-scratch", resources: {requests: {storage: "80Gi"}}}}}}],
         containers: [{
           name: "build", image: $image, command: ["/bin/bash", "-c"], args: [$script],
           env: ([
             {name: "ORACLE_REPO", value: $repo}, {name: "ORACLE_COMMIT", value: $commit}, {name: "ORACLE_REF", value: $ref},
             {name: "ORACLE_RUN", value: $run}, {name: "ORACLE_IMAGE", value: $image}, {name: "ORACLE_BUCKET", value: $bucket},
             {name: "ORACLE_FIXTURE_JSON", value: $fixture}, {name: "ORACLE_RUNNER_MJS", value: $runner}]),
           resources: {requests: {cpu: "8", memory: "32Gi", "ephemeral-storage": "4Gi"}, limits: {cpu: "8", memory: "32Gi", "ephemeral-storage": "4Gi"}},
           securityContext: {allowPrivilegeEscalation: false, capabilities: {drop: ["ALL"]}},
           volumeMounts: [{name: "scratch", mountPath: "/scratch"}]}]}}}}' >"$receipts/job.json"

kube() { kubectl --context "$context" -n "$namespace" "$@"; }
kube create --dry-run=server -f "$receipts/job.json" -o json >"$receipts/dry-run.json"
managed=$(jq -r '.spec.managedBy // empty' "$receipts/dry-run.json")
[[ $managed == kueue.x-k8s.io/multikueue ]] || { printf 'refused: the dry run is not managed by MultiKueue (%s)\n' "${managed:-none}" >&2; exit 4; }
printf 'dry-run: managedBy=%s queue=%s\n' "$managed" "$(jq -r '.metadata.labels["kueue.x-k8s.io/queue-name"] // "none"' "$receipts/dry-run.json")"
if $dry_run; then
  printf 'dry run only; nothing created. receipts=%s\n' "$receipts"
  exit 0
fi
kube create -f "$receipts/job.json" -o json >"$receipts/created.json"
name=$(jq -r .metadata.name "$receipts/created.json")
uid=$(jq -r .metadata.uid "$receipts/created.json")
created=$(date -u +%FT%TZ)
printf 'JOB=%s\nUID=%s\nRUN=%s\nREPO=%s\nCOMMIT=%s\nREF=%s\nIMAGE=%s\nBUCKET=%s\nCONTEXT=%s\nNAMESPACE=%s\nCREATED=%s\n' \
  "$name" "$uid" "$run" "$repo" "$commit" "$ref" "$image" "$bucket" "$context" "$namespace" "$created" >"$receipts/receipt.env"
printf 'job=%s uid=%s run=%s created=%s\nresult-prefix=gs://%s/out/infra/%s/\nreceipts=%s\n' \
  "$name" "$uid" "$run" "$created" "$bucket" "$run" "$receipts"
