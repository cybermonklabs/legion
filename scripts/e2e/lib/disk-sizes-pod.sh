#!/usr/bin/env bash
# usage: disk-sizes-pod.sh run|told ISSUE
#   The DISK_SIZES_POD of disk-sizes.sh for a system that AGENT_STAGING reads. It reaches the pod of the issue with
#   kubectl in AGENT_STAGING_NAMESPACE of AGENT_STAGING_CONTEXT, and reads the notices from what the daemon published.
#     run ISSUE    runs the bash script on its standard input in the pod of ISSUE
#     told ISSUE   prints the `volume` of each volume-near-full notice of ISSUE, as one JSON list
set -euo pipefail

[[ $# == 2 && ($1 == run || $1 == told) ]] || {
  sed -n '/^# usage: /,/^set /{/^#/s/^# \{0,1\}//p}' "$0" >&2
  exit 2
}
if [ "$1" = told ]; then
  env "$AGENT_STAGING" read "$2" published |
    jq -c '[.[] | .payload | objects | select(.kind == "volume-near-full") | .volume | objects]'
  exit
fi
pod=$(env "$AGENT_STAGING" read "$2" pod | jq -r '.name // empty')
[ -n "$pod" ] || { echo "$2 has no pod" >&2; exit 1; }
kube=(--kubeconfig /dev/null)
[ -z "${AGENT_STAGING_CONTEXT:-}" ] || kube=(--context "$AGENT_STAGING_CONTEXT")
exec kubectl "${kube[@]}" --namespace "$AGENT_STAGING_NAMESPACE" exec -i "$pod" -c roles -- bash
