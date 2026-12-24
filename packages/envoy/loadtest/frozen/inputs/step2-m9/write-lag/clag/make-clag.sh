#!/usr/bin/env bash
# make-clag.sh <head> <base> <seed tree> <controls file> <out prefix>: writes <out prefix>.sh, c-lag's
# Job script (kept-settle.sh, kept-stats.sh, then clag-body.sh, after EXPECT_HEAD, EXPECT_BASE,
# SEED_TREE, the full commit id of the tree whose seeder writes the corpus, and one
# CTL_<name>="<commit> <base64 patch>" per line "<name> <commit>" of the controls file, each patch
# the diff of the head to that commit), then
# renders its Job with legion-remote-test.sh --dry-run and writes <out prefix>.job.json: the timed
# Job of the freeze (request = limit with the cpu-qos label, the label infra-7290-freeze: timed with
# a required pod anti-affinity on it by hostname) whose command also receives its node's name.
set -euo pipefail
usage='usage: make-clag.sh <head> <base> <seed tree> <controls file> <out prefix>'
head=${1:?$usage} base=${2:?$usage} seed=${3:?$usage} controls=${4:?$usage} out=${5:?$usage}
[[ $seed =~ ^[0-9a-f]{40}$ ]] || { echo "make-clag.sh: the seed tree '$seed' is no full commit id" >&2; exit 1; }
# CLAG_HEADER: more lines for the script's head (a diagnostic's CLAG_ONLY and CLAG_DIAG); CLAG_NAME:
# the Job's generateName.
job_name=${CLAG_NAME:-infra-7290-m9-clag-}
here=$(cd "$(dirname "$0")" && pwd)
repo=/legion/repos/github.com/cybermonklabs/legion/.git
{
  printf 'EXPECT_HEAD=%s\nEXPECT_BASE=%s\nSEED_TREE=%s\n' "$head" "$base" "$seed"
  [ -z "${CLAG_HEADER:-}" ] || printf '%s\n' "$CLAG_HEADER"
  while read -r name commit; do
    [ -n "$name" ] || continue
    [ "$(git --git-dir="$repo" rev-parse "$commit^")" = "$head" ] || { echo "control $name: $commit is no child of $head" >&2; exit 1; }
    printf 'CTL_%s="%s %s"\n' "${name//-/_}" "$commit" "$(git --git-dir="$repo" diff "$head" "$commit" | base64 -w0)"
  done < "$controls"
  cat "$here/kept-settle.sh" "$here/kept-stats.sh" "$here/clag-body.sh"
} > "$out.sh"
bash -n "$out.sh"
echo "wrote $out.sh ($(wc -c < "$out.sh") bytes, sha256 $(sha256sum "$out.sh" | cut -c1-64))"
# --artifacts /work/out: the pod stores, at its end, every case's dispatch-a.log, dispatch-b.log and
# Playwright output that the script copies there, as gs://theorem-build-io/out/legion/<run>/artifacts.tar.gz.
"$here/../../../legion-remote-test.sh" --ref "$head" --second-ref "$base" --browser \
  --class build-nosandbox --cpus 8 --mem 24Gi --request-limits --postgres-cpus 1 --postgres-mem 2Gi --work-disk 80Gi \
  --artifacts /work/out --deadline 14400 --expect-secs 9000 --title "infra-7290-m9 c-lag" \
  --dry-run --out "$out.log" --sh "$(cat "$out.sh")"
jq --arg name "$job_name" '
  .metadata.generateName = $name
  | del(.metadata.name)
  | .spec.template.metadata.labels["infra-7290-freeze"] = "timed"
  | .spec.template.spec.affinity.podAntiAffinity.requiredDuringSchedulingIgnoredDuringExecution =
      ((.spec.template.spec.affinity.podAntiAffinity.requiredDuringSchedulingIgnoredDuringExecution // [])
        + [{labelSelector: {matchLabels: {"infra-7290-freeze": "timed"}}, topologyKey: "kubernetes.io/hostname"}])
  | .spec.template.spec.containers |= map(if .name == "test" then
      (.env += [{name: "PROOF_NODE_NAME", valueFrom: {fieldRef: {apiVersion: "v1", fieldPath: "spec.nodeName"}}}])
      | (.command[-1] |= sub("\"PROOF_POD_NAME=\\$\\$PROOF_POD_NAME\""; "\"PROOF_NODE_NAME=$$PROOF_NODE_NAME\" \"PROOF_POD_NAME=$$PROOF_POD_NAME\""))
    else . end)
' "$out.job.json" > "$out.timed.json"
grep -c 'PROOF_NODE_NAME=\$\$PROOF_NODE_NAME' <(jq -r '.spec.template.spec.containers[] | select(.name == "test") | .command[-1]' "$out.timed.json") > /dev/null \
  || { echo "the command does not pass PROOF_NODE_NAME" >&2; exit 1; }
jq -c '{generateName: .metadata.generateName, labels: .spec.template.metadata.labels, affinity: .spec.template.spec.affinity,
  runtime: .spec.template.spec.runtimeClassName, nodeSelector: .spec.template.spec.nodeSelector, deadline: .spec.activeDeadlineSeconds,
  cpu: [.spec.template.spec.initContainers[]?, .spec.template.spec.containers[] | {name, cpu: .resources.requests.cpu, limit: .resources.limits.cpu}]}' "$out.timed.json"
echo "wrote $out.timed.json"
