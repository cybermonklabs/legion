#!/usr/bin/env bash
set -euo pipefail

ns=${1:?namespace}
pod=${2:?pod name}
checkout=${3:?absolute task checkout}
[[ $checkout == /legion/* && $checkout != *'/../'* && $checkout != */.. ]] || exit 64
kube=(kubectl --kubeconfig "${LEGION_E2E_KUBECONFIG:?}" --context "${LEGION_E2E_KUBE_CONTEXT:?}" -n "$ns")
metadata=$("${kube[@]}" get pod "$pod" -o json | jq -ec '
  . as $p
  | select(.spec.runtimeClassName == "gvisor" and any(.metadata.ownerReferences[]?; .kind == "Sandbox"))
  | [.spec.containers[] | select(.name == "roles") | .volumeMounts[] | select(.mountPath == "/legion")] as $mounts
  | select($mounts | length == 1)
  | [.spec.volumes[] | select(.name == $mounts[0].name)] as $volumes
  | select($volumes | length == 1)
  | {pod_uid: .metadata.uid, runtime_class: .spec.runtimeClassName, scope: "Agent Sandbox",
     claim: ($volumes[0].persistentVolumeClaim.claimName //
             (if $volumes[0].ephemeral then ($p.metadata.name + "-" + $volumes[0].name) else empty end)),
     worker_image_id: ([.status.containerStatuses[] | select(.name == "roles") | .imageID][0])}
  | select(.claim != null and .worker_image_id != null)')
claim=$(jq -er .claim <<< "$metadata")
uid=$("${kube[@]}" get pvc "$claim" -o json | jq -er 'select(.status.phase == "Bound") | .metadata.uid')
# shellcheck disable=SC2016
mount=$("${kube[@]}" exec "$pod" -c roles -- sh -c '
  set -eu
  test "$(readlink -f -- "$1")" = "$1"
  test "$(readlink -f -- "$1/.jj")" = "$1/.jj"
  test -d "$1/.jj"
  issue_device=$(stat -c %d /legion)
  test "$(stat -c %d "$1")" = "$issue_device"
  test "$(stat -c %d "$1/.jj")" = "$issue_device"
  awk '\''$5 == "/legion" { print }'\'' /proc/self/mountinfo
' sh "$checkout")
filesystem=$(awk -F ' - ' 'NF==2 {split($2, fields, " "); print fields[1]}' <<< "$mount")
[[ $filesystem == 9p || $filesystem == v9fs ]] || { printf 'issue mount filesystem was %s\n' "$filesystem" >&2; exit 1; }
jq -c --arg uid "$uid" --arg mount "$mount" --arg fs "$filesystem" --arg checkout "$checkout" '
  . + {bound_claim_uid: $uid, mountinfo: $mount, filesystem: $fs, checkout: $checkout, jj: ($checkout + "/.jj")}
' <<< "$metadata"
