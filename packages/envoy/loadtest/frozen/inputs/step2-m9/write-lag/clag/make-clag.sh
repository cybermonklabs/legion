#!/usr/bin/env bash
# make-clag.sh <head> <base> <seed tree> <controls file> <out prefix>: writes <out prefix>.sh, c-lag's
# Job script (kept-settle.sh, kept-stats.sh, then clag-body.sh, after EXPECT_HEAD, EXPECT_BASE,
# SEED_TREE, the full commit id of the tree whose seeder writes the corpus, CLAG_SAMPLES, samples.py in
# base64, and one CTL_<name>="<commit> <base64 patch>" per line "<name> <commit>" of the controls file,
# each patch the diff of the head to that commit), then
# renders its Job with the pinned external runner in FROZEN_REMOTE_TEST_DIR, using --dry-run.
# Writes <out prefix>.remote-test.receipt, <out prefix>.job.json and <out prefix>.timed.json.
# The timed Job requests its limits and runs on a build-timing-n4d machine that no other timed Job and
# no other pod of the namespace shares, with /work on a disk of its own, as c-limits does: on the
# machine's own disk PostgreSQL would wait behind whatever else the machine writes there.
set -euo pipefail
usage='usage: FROZEN_REMOTE_TEST_DIR=<external directory> make-clag.sh <head> <base> <seed tree> <controls file> <out prefix>'
head=${1:?$usage} base=${2:?$usage} seed=${3:?$usage} controls=${4:?$usage} out=${5:?$usage}
[[ $seed =~ ^[0-9a-f]{40}$ ]] || { echo "make-clag.sh: the seed tree '$seed' is no full commit id" >&2; exit 1; }
# CLAG_HEADER: more lines for the script's head (a diagnostic's CLAG_ONLY and CLAG_DIAG); CLAG_NAME:
# the Job's generateName.
job_name=${CLAG_NAME:-infra-7290-m9-clag-}
# The runner's --class does not list this class, so the rendered Job is moved to it.
compute_class=build-timing-n4d
here=$(cd "$(dirname "$0")" && pwd)
frozen=$(cd "$here/../../../.." && pwd)
. "$frozen/runtime/frozen-remote-test.sh"
frozen_remote_test_select
repo=${REPO_GIT:-/legion/repos/github.com/cybermonklabs/legion/.git}
{
  printf 'EXPECT_HEAD=%s\nEXPECT_BASE=%s\nSEED_TREE=%s\n' "$head" "$base" "$seed"
  printf 'CLAG_SAMPLES=%s\n' "$(base64 -w0 "$here/samples.py")"
  [ -z "${CLAG_HEADER:-}" ] || printf '%s\n' "$CLAG_HEADER"
  while read -r name commit; do
    [ -n "$name" ] || continue
    [ "$(git --git-dir="$repo" rev-parse "$commit^")" = "$head" ] || { echo "control $name: $commit is no child of $head" >&2; exit 1; }
    printf 'CTL_%s="%s %s"\n' "${name//-/_}" "$commit" "$(git --git-dir="$repo" diff "$head" "$commit" | base64 -w0)"
  done < "$controls"
  cat "$frozen/runtime/browser-provider.sh" "$here/kept-settle.sh" "$here/kept-stats.sh" "$here/clag-body.sh"
} > "$out.sh"
bash -n "$out.sh"
echo "wrote $out.sh ($(wc -c < "$out.sh") bytes, sha256 $(sha256sum "$out.sh" | cut -c1-64))"
frozen_remote_test "$out.remote-test.receipt" --ref "$head" --second-ref "$base" \
  --class build-nosandbox --cpus 8 --mem 24Gi --request-limits --work-disk 80Gi \
  --artifacts /work/out --deadline 14400 --expect-secs 9000 --title "infra-7290-m9 c-lag" \
  --dry-run --out "$out.log" --sh "$(cat "$out.sh")"
jq --arg name "$job_name" --arg class "$compute_class" '
  .metadata.generateName = $name
  | del(.metadata.name)
  | .spec.template.metadata.labels["infra-7290-freeze"] = "timed"
  | .spec.template.spec.nodeSelector["cloud.google.com/compute-class"] = $class
  | .spec.template.spec.affinity.podAntiAffinity.requiredDuringSchedulingIgnoredDuringExecution =
      ((.spec.template.spec.affinity.podAntiAffinity.requiredDuringSchedulingIgnoredDuringExecution // [])
        + [{labelSelector: {matchLabels: {"infra-7290-freeze": "timed"}}, topologyKey: "kubernetes.io/hostname"},
           {labelSelector: {}, topologyKey: "kubernetes.io/hostname"}])
  | .spec.template.spec.volumes |= map(if .name == "work" then {name, ephemeral: {volumeClaimTemplate: {spec:
      {accessModes: ["ReadWriteOnce"], storageClassName: "build-scratch", resources: {requests: {storage: "200Gi"}}}}}} else . end)
  | .spec.template.spec.containers |= map(if .name == "test" then
      (.resources.requests["ephemeral-storage"] = "20Gi" | .resources.limits["ephemeral-storage"] = "20Gi") |
      (.env += [{name: "PROOF_NODE_NAME", valueFrom: {fieldRef: {apiVersion: "v1", fieldPath: "spec.nodeName"}}}])
      | (.env |= map(if .name == "RT_CLASS" then .value = $class else . end))
      | (.command[-1] |= sub("\"PROOF_POD_NAME=\\$\\$PROOF_POD_NAME\""; "\"PROOF_NODE_NAME=$$PROOF_NODE_NAME\" \"PROOF_POD_NAME=$$PROOF_POD_NAME\""))
    else . end)
' "$out.job.json" > "$out.timed.json"
grep -c 'PROOF_NODE_NAME=\$\$PROOF_NODE_NAME' <(jq -r '.spec.template.spec.containers[] | select(.name == "test") | .command[-1]' "$out.timed.json") > /dev/null \
  || { echo "the command does not pass PROOF_NODE_NAME" >&2; exit 1; }
jq -e --arg class "$compute_class" '.spec.template.spec | .nodeSelector["cloud.google.com/compute-class"] == $class
  and any(.affinity.podAntiAffinity.requiredDuringSchedulingIgnoredDuringExecution[]; . == {labelSelector: {}, topologyKey: "kubernetes.io/hostname"})
  and any(.volumes[]; .name == "work" and .ephemeral.volumeClaimTemplate.spec.storageClassName == "build-scratch")' \
  "$out.timed.json" > /dev/null || { echo "the Job does not ask for a $compute_class machine and a disk of its own" >&2; exit 1; }
jq -c '{generateName: .metadata.generateName, labels: .spec.template.metadata.labels, affinity: .spec.template.spec.affinity,
  runtime: .spec.template.spec.runtimeClassName, nodeSelector: .spec.template.spec.nodeSelector, deadline: .spec.activeDeadlineSeconds,
  cpu: [.spec.template.spec.initContainers[]?, .spec.template.spec.containers[] | {name, cpu: .resources.requests.cpu, limit: .resources.limits.cpu}]}' "$out.timed.json"
echo "wrote $out.timed.json"
