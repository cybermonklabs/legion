#!/usr/bin/env bash
# Submits the oracle Job for task hs (INFRA-6812, verification v21 c-r36): one managed Job that builds
# a fresh full stock CodeGraph index of one commit, chooses the commit's fixture from its first-parent
# diff and that index, and runs the fixture's commands against it (oracle-run.sh). Two routes:
#
#   public (the repository's GitHub `private` is false): a build Job on the MultiKueue manager
#     (context theorem-multikueue, namespace builds) that clones anonymously. The answers, in bytes,
#     go to the build I/O bucket, gs://theorem-build-io/out/infra/<run>/<pod>/results.tgz.
#   private (any other repository, or --route private): a session job pod (`theorem-session launch
#     --type job --work-disk`, cluster theorem-us-central1, namespace engineering, account
#     agent-session, a GKE Sandbox microVM), which clones with the pod's own GitHub credential from
#     `git credential fill`. Its output holds only SHA-256 digests, byte counts, exit statuses and
#     counts; it leaves the pod only as its log. Nothing goes to a bucket.
#
# A private repository never takes the public route: its paths, symbols and source may not go to a
# shared bucket (rulings 102 and 145), so --route public with a private repository is refused.
#
# Usage: oracle-job.sh --repo <owner/name> --commit <40 hex> --receipts <new dir>
#                      [--ref <ref that holds the commit>] [--route public|private]
#                      [--image <image@sha256:...>] [--fixture <extra fixed commands.json>]
#                      [--size <session size>] [--dry-run]
# Prints the Job's name, UID and run, and writes the Job's receipts and receipt.env into --receipts
# for oracle-collect.sh.
set -euo pipefail

here=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
# legion-v59.3.0, the worker image that the codegraph-query Job runs (stock CodeGraph 1.6.4).
image=us-central1-docker.pkg.dev/theorem-agent-infra/ghcr/cybermonklabs/legion-worker@sha256:bbba827051c81e566848fcc99f67b172f8429f5c8936492cbef9f552177be8c2
context=${ORACLE_KUBE_CONTEXT:-theorem-multikueue}
namespace=builds
bucket=theorem-build-io
session=${ORACLE_OMP_SESSION:-01a295ab-538d-715a-b4b0-1aa259d4aec6}
# The private route: legion's full build peaked at 9.2 GB (dispatch://INFRA-6812/artifact/t0-legion-build-log)
# and agent-infra is about half legion's size on GitHub, so 8 CPUs and 32 GiB as on the public route.
session_size=xlarge-32gi
session_context=${ORACLE_SESSION_CONTEXT:-theorem-us-central1}
session_namespace=engineering
launcher=${ORACLE_THEOREM_SESSION:-}
repo='' commit='' ref='' receipts='' dry_run=false fixture='' route=''

while (($#)); do
  case $1 in
    --repo) repo=${2:?}; shift 2 ;;
    --commit) commit=${2:?}; shift 2 ;;
    --ref) ref=${2:?}; shift 2 ;;
    --image) image=${2:?}; shift 2 ;;
    --receipts) receipts=${2:?}; shift 2 ;;
    --fixture) fixture=${2:?}; shift 2 ;;
    --route) route=${2:?}; shift 2 ;;
    --size) session_size=${2:?}; shift 2 ;;
    --dry-run) dry_run=true; shift ;;
    *) printf 'unknown argument: %s\n' "$1" >&2; exit 2 ;;
  esac
done
[[ $repo =~ ^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$ ]] || { echo '--repo owner/name is required' >&2; exit 2; }
[[ $commit =~ ^[0-9a-f]{40}$ ]] || { echo '--commit must be 40 lowercase hex' >&2; exit 2; }
[[ -z $ref || $ref =~ ^refs/(heads|pull|tags)/[A-Za-z0-9_./-]+$ ]] || { echo '--ref must be a full ref name' >&2; exit 2; }
[[ $image == *@sha256:* ]] || { echo '--image must name a digest' >&2; exit 2; }
[[ -z $route || $route == public || $route == private ]] || { echo '--route must be public or private' >&2; exit 2; }
[[ -n $receipts ]] || { echo '--receipts <new dir> is required' >&2; exit 2; }

visibility=$(gh api "repos/$repo" --jq '.private')
if [[ $visibility != false ]]; then
  if [[ $route == public ]]; then
    printf 'refused: %s is not public (private=%s); its oracle output may not go to the shared build bucket\n' "$repo" "$visibility" >&2
    exit 3
  fi
  route=private
fi
route=${route:-public}
mkdir -- "$receipts"
if [[ -n $ref ]]; then
  listed=$(env GIT_TERMINAL_PROMPT=0 GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 \
    git ls-remote "https://github.com/$repo.git" "$ref" 2>/dev/null | cut -f1 || true)
  [[ $listed == "$commit" ]] || printf 'note: %s now names %s, not %s; the Job fetches the commit by its SHA\n' "$ref" "${listed:-nothing it could read}" "$commit" >&2
fi

run=6812-hs-oracle-${commit:0:12}-$(od -An -N3 -tx1 /dev/urandom | tr -d ' \n')
title='INFRA-6812 hs oracle'
extra_fixture=''
[[ -z $fixture ]] || extra_fixture=$(<"$fixture")

if [[ $route == private ]]; then
  if [[ -z $launcher ]]; then
    if [[ -x $HOME/.local/bin/theorem-session ]]; then launcher=$HOME/.local/bin/theorem-session; else launcher=theorem-session; fi
  fi
  # The pod runs `bash -c <wrapper>`: the wrapper unpacks the scripts and their settings, which hold
  # no repository content, and runs oracle-run.sh in the private mode on the pod's work disk.
  stage=$(mktemp -d)
  cp "$here/oracle-run.sh" "$here/run-commands.mjs" "$here/make-sample.mjs" "$stage/"
  printf '%s' "$extra_fixture" >"$stage/extra-fixture.json"
  {
    printf 'ORACLE_REPO=%q\nORACLE_COMMIT=%q\nORACLE_REF=%q\nORACLE_RUN=%q\n' "$repo" "$commit" "$ref" "$run"
    printf 'ORACLE_IMAGE=%q\nORACLE_BUCKET=\nORACLE_PRIVATE=1\nORACLE_ROOT=/work/oracle\n' "session job pod, size $session_size"
  } >"$stage/env"
  payload=$(tar -czf - -C "$stage" . | base64 -w0)
  rm -rf -- "$stage"
  wrapper="set -eu
d=\$(mktemp -d)
printf '%s' '$payload' | base64 -d | tar -xzf - -C \"\$d\"
set -a; . \"\$d/env\"; set +a
ORACLE_RUNNER_MJS=\$(cat \"\$d/run-commands.mjs\") ORACLE_SAMPLER_MJS=\$(cat \"\$d/make-sample.mjs\") ORACLE_FIXTURE_JSON=\$(cat \"\$d/extra-fixture.json\")
export ORACLE_RUNNER_MJS ORACLE_SAMPLER_MJS ORACLE_FIXTURE_JSON
exec bash \"\$d/oracle-run.sh\""
  printf '%s\n' "$wrapper" >"$receipts/wrapper.sh"
  launch=("$launcher" launch --type job --size "$session_size" --work-disk --active-deadline 14400s
    --ttl-after-finished 24h --no-pod-alerts -- bash -c "$wrapper")
  if $dry_run; then
    bash -n "$receipts/wrapper.sh"
    printf 'dry run: would launch a %s session job pod for %s %s (wrapper %s bytes, checked with bash -n)\n' \
      "$session_size" "$repo" "$commit" "${#wrapper}"
    exit 0
  fi
  "${launch[@]}" >"$receipts/launch.out" 2>&1 || { cat "$receipts/launch.out" >&2; exit 4; }
  id=$(sed -n 's/^launched the job \([0-9a-f-]*\) as .*/\1/p' "$receipts/launch.out" | head -n 1)
  [[ -n $id ]] || { cat "$receipts/launch.out" >&2; echo 'refused: the launcher named no job' >&2; exit 4; }
  name=agent-session-$id
  kubectl --context "$session_context" -n "$session_namespace" get job "$name" -o json >"$receipts/created.json"
  uid=$(jq -r .metadata.uid "$receipts/created.json")
  created=$(jq -r .metadata.creationTimestamp "$receipts/created.json")
  printf 'ROUTE=private\nJOB=%s\nUID=%s\nRUN=%s\nREPO=%s\nCOMMIT=%s\nREF=%s\nIMAGE=%s\nBUCKET=\nCONTEXT=%s\nNAMESPACE=%s\nCREATED=%s\nSESSION_JOB=%s\n' \
    "$name" "$uid" "$run" "$repo" "$commit" "$ref" "$(jq -r '.spec.template.spec.containers[] | select(.name == "session") | .image' "$receipts/created.json")" \
    "$session_context" "$session_namespace" "$created" "$id" >"$receipts/receipt.env"
  printf 'job=%s uid=%s run=%s created=%s route=private (output: the pod log, digests only)\nreceipts=%s\n' \
    "$name" "$uid" "$run" "$created" "$receipts"
  exit 0
fi

jq -n \
  --arg image "$image" --arg repo "$repo" --arg commit "$commit" --arg ref "$ref" --arg run "$run" \
  --arg bucket "$bucket" --arg session "$session" --arg title "$title" --arg fixture "$extra_fixture" \
  --rawfile script "$here/oracle-run.sh" --rawfile runner "$here/run-commands.mjs" --rawfile sampler "$here/make-sample.mjs" '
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
             {name: "ORACLE_FIXTURE_JSON", value: $fixture}, {name: "ORACLE_RUNNER_MJS", value: $runner},
             {name: "ORACLE_SAMPLER_MJS", value: $sampler}]),
           resources: {requests: {cpu: "8", memory: "32Gi", "ephemeral-storage": "4Gi"}, limits: {cpu: "8", memory: "32Gi", "ephemeral-storage": "4Gi"}},
           securityContext: {allowPrivilegeEscalation: false, capabilities: {drop: ["ALL"]}},
           volumeMounts: [{name: "scratch", mountPath: "/scratch"}]}]}}}}' >"$receipts/job.json"

kube() { kubectl --context "$context" -n "$namespace" "$@"; }
kube create --dry-run=server -f "$receipts/job.json" -o json >"$receipts/dry-run.json"
managed=$(jq -r '.spec.managedBy // empty' "$receipts/dry-run.json")
[[ $managed == kueue.x-k8s.io/multikueue ]] || { printf 'refused: the dry run is not managed by MultiKueue (%s)\n' "${managed:-none}" >&2; exit 4; }
printf 'dry-run: managedBy=%s queue=%s\n' "$managed" "$(jq -r '.metadata.labels["kueue.x-k8s.io/queue-name"] // "none"' "$receipts/dry-run.json")"
if $dry_run; then
  echo 'dry run only: no Job created'
  exit 0
fi
kube create -f "$receipts/job.json" -o json >"$receipts/created.json"
name=$(jq -r .metadata.name "$receipts/created.json")
uid=$(jq -r .metadata.uid "$receipts/created.json")
created=$(date -u +%FT%TZ)
printf 'ROUTE=public\nJOB=%s\nUID=%s\nRUN=%s\nREPO=%s\nCOMMIT=%s\nREF=%s\nIMAGE=%s\nBUCKET=%s\nCONTEXT=%s\nNAMESPACE=%s\nCREATED=%s\n' \
  "$name" "$uid" "$run" "$repo" "$commit" "$ref" "$image" "$bucket" "$context" "$namespace" "$created" >"$receipts/receipt.env"
printf 'job=%s uid=%s run=%s created=%s route=public\nresult-prefix=gs://%s/out/infra/%s/\nreceipts=%s\n' \
  "$name" "$uid" "$run" "$created" "$bucket" "$run" "$receipts"
