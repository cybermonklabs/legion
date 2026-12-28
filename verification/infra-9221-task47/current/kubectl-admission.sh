#!/usr/bin/env bash
set -euo pipefail
real_kubectl="${KUBECTL_BIN:?}"
args=("$@")
if [[ " $* " != *' create --dry-run=server '* ]]; then
  exec "$real_kubectl" "$@"
fi
if [[ " $* " != *" --context ${BUILD_CONTEXT:?} -n ${BUILD_NAMESPACE:?} "* || ${args[-2]} != -o || ${args[-1]} != name ]]; then
  printf 'Unexpected Build Service admission command\n' >&2
  exit 2
fi
args[-1]=json
result=$("$real_kubectl" "${args[@]}")
record=$(jq -ce --arg owner "${BUILD_OWNER:?}" --arg session "$OMP_SESSION_ID" '
  select(.spec.managedBy == "kueue.x-k8s.io/multikueue"
    and .metadata.labels.owner == $owner
    and .spec.template.metadata.labels.owner == $owner
    and .metadata.labels["theorem.dev/omp-session"] == $session
    and .spec.template.metadata.labels["theorem.dev/omp-session"] == $session)
  | {managedBy: .spec.managedBy, owner: .metadata.labels.owner, session: .metadata.labels["theorem.dev/omp-session"], dryRunName: .metadata.name}
' <<< "$result")
printf '%s\n' "$record" >> "$BOUNDED_ADMISSION_RECORD"
name=$(jq -er '.dryRunName' <<< "$record")
printf 'job.batch/%s\n' "$name"
