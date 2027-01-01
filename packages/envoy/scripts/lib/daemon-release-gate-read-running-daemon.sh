# shellcheck shell=bash
# shellcheck disable=SC2154 # image_reference, kube_context, running_daemon and work are the gate's

running_images() {
  local namespace=${running_daemon%%/*} name=${running_daemon#*/} selector
  running_error=""
  if ! kubectl --context "$kube_context" --request-timeout=60s -n "$namespace" get deployment "$name" -o json >"$work/deployment.json" 2>"$work/err"; then
    running_error="cannot read the Deployment: $(first_line "$work/err")"
    return 1
  fi
  if [ ! -s "$work/deployment.json" ]; then
    running_error="cannot read the Deployment: kubectl printed nothing"
    return 1
  fi
  if ! selector=$(jq -r '.spec.selector | select((.matchExpressions // []) == []) | .matchLabels | to_entries
      | select(length > 0) | map("\(.key)=\(.value)") | join(",")' "$work/deployment.json" 2>"$work/err") || [ -z "$selector" ]; then
    running_error="its Deployment selects its pods by no plain list of labels"
    return 1
  fi
  if ! kubectl --context "$kube_context" --request-timeout=60s -n "$namespace" get pods -l "$selector" -o json >"$work/pods.json" 2>"$work/err"; then
    running_error="cannot list its pods: $(first_line "$work/err")"
    return 1
  fi
  if ! jq -r --arg reference "$image_reference" '
      [.items[] | select(.status.phase != "Succeeded" and .status.phase != "Failed")]
      | if length == 0 then "UNREAD\tno pod of it runs" else .[]
        | .metadata.name as $pod | (.status.containerStatuses // []) as $containers
        | if (.spec.containers | length) != 1 then "UNREAD\tits pod \($pod) runs more than one container, so which is the daemon is unknown"
          elif ($containers | length) != 1 or $containers[0].ready != true or $containers[0].state.running == null then "UNREAD\tits pod \($pod) is not ready"
          elif $containers[0].imageID | test($reference) and test("@sha256:[0-9a-f]{64}$") then "IMAGE\t\($containers[0].imageID)"
          else "UNREAD\tits pod \($pod) names no image digest" end
        end' "$work/pods.json" >"$work/running" 2>"$work/err" || [ ! -s "$work/running" ]; then
    running_error="cannot read its pods: $([ -s "$work/err" ] && first_line "$work/err" || printf 'kubectl listed nothing')"
    return 1
  fi
  sort -u -o "$work/running" "$work/running"
}

project_daemon() {
  local key=$1 pinned=$2 running what detail
  judged_verb=pins
  judge "$key" "$pinned"
  judged_verb=runs
  running="$key ($running_daemon in $(printable "$kube_context"))"
  if ! running_images; then
    printf 'UNKNOWN: %s: %s\n' "$running" "$running_error"
    unknown=$((unknown + 1))
    return
  fi
  while IFS=$'\t' read -r what detail; do
    if [ "$what" = IMAGE ]; then
      judge "$running" "$detail"
    else
      printf 'UNKNOWN: %s: %s\n' "$running" "$(printable "$detail")"
      unknown=$((unknown + 1))
    fi
  done <"$work/running"
}
