#!/usr/bin/env bash
set -euo pipefail

module=${1:?Go module path}
package=${2:?relative Go package path}
selector=${3:?Go test selector}
test_timeout=${4:?Go test timeout}
tags=${5:-}
[[ $module == packages/daemon && $package == ./* && $package != *..* ]] || exit 64
[[ ${COPIES_WORKER_IMAGE:?} =~ ^[^@[:space:]]+@sha256:[0-9a-f]{64}$ ]] || exit 64
work=$(mktemp -d "${COPIES_KIND_WORK:?}/binary.XXXXXX")
namespace=legion
sandbox="copies-$(basename "$work" | tr '[:upper:]' '[:lower:]' | tr . -)"
claim="$sandbox-issue"
kube=(kubectl --kubeconfig "${LEGION_E2E_KUBECONFIG:?}" --context "${LEGION_E2E_KUBE_CONTEXT:?}" -n "$namespace")

build_flags=()
if [[ -n $tags ]]; then build_flags+=(-tags "$tags"); fi
mkdir -p "$work/input/.github" "$work/input/source"
cp .github/ci-tools.yaml "$work/input/.github/ci-tools.yaml"
if [[ -d $module/$package/testdata ]]; then
  cp -a "$module/$package/testdata" "$work/input/source/testdata"
fi
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go -C "$module" test -c "${build_flags[@]}" -o "$work/input/workspace.test" "$package" >&2
binary_hash=$(sha256sum "$work/input/workspace.test" | awk '{print $1}')

jq -n --arg sandbox "$sandbox" --arg claim "$claim" --arg image "$COPIES_WORKER_IMAGE" '
  {apiVersion:"v1",kind:"List",items:[
    {apiVersion:"v1",kind:"PersistentVolumeClaim",metadata:{name:$claim},
      spec:{accessModes:["ReadWriteOnce"],storageClassName:"standard",resources:{requests:{storage:"1Gi"}}}},
    {apiVersion:"agents.x-k8s.io/v1beta1",kind:"Sandbox",metadata:{name:$sandbox},
      spec:{operatingMode:"Running",podTemplate:{spec:{runtimeClassName:"gvisor",automountServiceAccountToken:false,
        securityContext:{runAsUser:1000,runAsGroup:1000,fsGroup:1000},
        containers:[{name:"roles",image:$image,imagePullPolicy:"IfNotPresent",command:["/bin/sh","-c","exec sleep infinity"],
          volumeMounts:[{name:"issue",mountPath:"/legion"}]}],
        volumes:[{name:"issue",persistentVolumeClaim:{claimName:$claim}}]}}}}
  ]}' | "${kube[@]}" apply -f - >&2
"${kube[@]}" wait --for=create "pod/$sandbox" --timeout=180s >&2
"${kube[@]}" wait --for=condition=Ready "pod/$sandbox" --timeout=240s >&2
before_claim=$("${kube[@]}" get pvc "$claim" -o json | jq -er 'select(.status.phase == "Bound") | .metadata.uid')
"${kube[@]}" exec "$sandbox" -c roles -- mkdir -p /legion/test /legion/checkouts /legion/tmp
(tar -C "$work/input" -cf - .) | "${kube[@]}" exec -i "$sandbox" -c roles -- tar -xf - -C /legion/test
pod_hash=$("${kube[@]}" exec "$sandbox" -c roles -- sha256sum /legion/test/workspace.test | awk '{print $1}')
[[ $pod_hash == "$binary_hash" ]] || { printf '%s\n' 'copied test binary differs from its build' >&2; exit 70; }
pod_jj=$("${kube[@]}" exec "$sandbox" -c roles -- jj --version)
[[ $pod_jj == "${COPIES_JJ_VERSION:?}" ]] || { printf 'unexpected worker jj version: %s\n' "$pod_jj" >&2; exit 70; }
status=0
# shellcheck disable=SC2016
go tool test2json -t -p "$module/$package" "${kube[@]}" exec "$sandbox" -c roles -- sh -c '
  cd /legion/test/source
  export TMPDIR=/legion/tmp COPIES_T1_CHECKOUT_ROOT=/legion/checkouts COPIES_OBSERVATIONS=/legion/test/observations.jsonl
  if [ -n "$3" ]; then export LEGION_TEST_PG_DSN="$3"; fi
  exec /legion/test/workspace.test -test.v=test2json -test.count=1 -test.timeout="$1" -test.run="$2"
' sh "$test_timeout" "$selector" "${COPIES_KIND_PG_DSN:-}" || status=$?

"${kube[@]}" exec "$sandbox" -c roles -- cat /legion/test/observations.jsonl >"$work/raw.jsonl"
: >"${COPIES_OBSERVATIONS:?}"
while IFS= read -r observation; do
  checkout=$(jq -er .checkout <<<"$observation")
  volume=$(bash "${COPIES_ISSUE_PVC_OBSERVER:?}" "$namespace" "$sandbox" "$checkout")
  jq -c --argjson volume "$volume" --arg claim "$before_claim" \
    --arg runsc "${COPIES_RUNSC_VERSION:?}" --arg binary "$binary_hash" --arg tree "${COPIES_SUBJECT_TREE:?}" '
      . + {issue_volume: ($volume | . + {resumed_claim_uid:.bound_claim_uid,bound_claim_uid:$claim,
          directfs:true,runsc_version:$runsc,binary_sha256:$binary,binary_tree:$tree})}
    ' <<<"$observation" >>"$COPIES_OBSERVATIONS"
done <"$work/raw.jsonl"
exit "$status"
