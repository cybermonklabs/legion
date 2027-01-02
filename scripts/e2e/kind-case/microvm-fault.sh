#!/usr/bin/env bash
set -euo pipefail

usage() {
  cat <<'EOF'
microvm-fault.sh: freezes the microVM of an issue's pod in a kind cluster, from outside the pod

  microvm-fault.sh microvm-hypervisor|microvm-sandbox on|off POD

"on" prints one line of JSON with the time once the fault is seen to act, and fails where it does not.

KIND_CASE_NODE is the container of the kind node that runs the pod. AGENT_STAGING_NAMESPACE is the
namespace of the pod (legion). The guide is scripts/e2e/docs/kind-case/microvm-fault.md.
EOF
}

fail() {
  printf 'microvm-fault.sh: %s\n' "$*" >&2
  exit 1
}
note() { printf '%s\n' "$*" >&2; }

case ${1:-} in -h | --help) usage; exit 0 ;; esac
[ "$#" -eq 3 ] || { usage >&2; exit 2; }
fault=$1 order=$2 pod=$3
: "${KIND_CASE_NODE:?is the container of the kind node}"
for tool in docker jq; do command -v "$tool" >/dev/null || fail "$tool is not on PATH"; done

root=$(cd "$(dirname "$0")/../../.." && pwd)
# shellcheck source-path=SCRIPTDIR source=../lib/kind-sandbox.sh
. "$root/scripts/e2e/lib/kind-sandbox.sh"
# shellcheck source-path=SCRIPTDIR source=../lib/kind-microvm.sh
. "$root/scripts/e2e/lib/kind-microvm.sh"
# shellcheck disable=SC2034 # lib/kind-microvm.sh reads it.
kind_node=$KIND_CASE_NODE
namespace=${AGENT_STAGING_NAMESPACE:-legion}

at=$(date +%s)
case $fault:$order in
  microvm-hypervisor:on) kind_microvm_freeze "$pod" "$namespace" ;;
  microvm-hypervisor:off) kind_microvm_thaw "$pod" "$namespace" ;;
  microvm-sandbox:on) kind_microvm_freeze_sandbox "$pod" "$namespace" ;;
  microvm-sandbox:off) kind_microvm_thaw_sandbox "$pod" "$namespace" ;;
  *) usage >&2; exit 2 ;;
esac
if [ "$order" = on ]; then
  jq -cn --arg fault "$fault" --argjson at "$at" --arg node "$KIND_CASE_NODE" --arg pod "$pod" --argjson pid "$kind_microvm_pid" \
    '{$fault, $at, $node, $pod, $pid}'
fi
