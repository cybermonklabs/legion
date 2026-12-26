# shellcheck shell=bash
# Keep the watch's list and subsequent events on one resource-version stream. The initial ADDED
# events let the caller wait for a ready endpoint before it starts the overrun.
watch_service_endpoints() {
  exec kubectl --kubeconfig "$1" --context "$2" -n legion get endpointslices \
    -l "kubernetes.io/service-name=$3" --watch --output-watch-events -o json
}

# Read the watch stream on stdin, timestamp each event, and track readiness across the Service's
# slices. An update to a slice that does not contain the daemon cannot hide a ready daemon endpoint
# in another slice. A deletion removes that slice's endpoints, even if the event still lists them.
record_service_endpoint_events() {
  jq -nc --unbuffered --arg uid "$1" '
    foreach inputs as $event ({};
      if $event.type == "BOOKMARK" then .
      elif $event.object.kind != "EndpointSlice" then error("unexpected EndpointSlice watch event")
      elif $event.type == "DELETED" then del(.[$event.object.metadata.name])
      elif $event.type == "ADDED" or $event.type == "MODIFIED" then
        .[$event.object.metadata.name] = any($event.object.endpoints[]?;
          .targetRef.uid == $uid and .conditions.ready == true)
      else error("unexpected EndpointSlice watch event type") end;
      {at_us: (now * 1000000 | floor), endpoint_ready: any(.[]; .), event: $event})'
}

# The start cutoff excludes the list and any events received before memory pressure began.
require_endpoint_slice_drop() {
  jq -ne --argjson start "$2" 'any(inputs; .at_us >= $start and .endpoint_ready == false)' "$1" >/dev/null || {
    printf '%s\n' 'no EndpointSlice watch event showed the Service leaving the daemon out during the overrun'
    return 1
  }
}

# curl prints 000 if it received no HTTP response. An empty code is a failed probe, not evidence
# that the Service is down (for example, kubectl could not exec into the client).
service_http_status() {
  [[ $1 =~ ^[0-9]{3}$ ]] || return 1
  printf '%s\n' "$1"
}

require_service_get_drop() {
  local line status
  while IFS= read -r line; do
    [[ $line == *' GET /healthz HTTP '* ]] || continue
    status=${line##* }
    if [[ $status =~ ^[0-9]{3}$ && $status != 200 ]]; then return 0; fi
  done <"$1"
  printf '%s\n' 'no Service GET /healthz sample showed a non-200 response during the overrun'
  return 1
}

# The runner has no readiness or startup probe. Its ready transition is represented by the
# replacement init container's running.startedAt, not by the time a client first samples it.
runner_ready_at_us() {
  local started_at
  started_at=$(jq -er --argjson before "$2" '
    .status.initContainerStatuses[]? | select(.name == "runner" and .restartCount > $before
      and .started == true and .ready == true)
    | .state.running.startedAt | strings | select(length > 0)
  ' <<<"$1") || return 1
  date -u -d "$started_at" +%s%6N
}

service_recovery_elapsed_us() {
  local now_us=$3 ready_at
  ready_at=$(runner_ready_at_us "$1" "$2") || return
  printf '%s\n' "$((now_us - ready_at))"
}

service_recovered_on_time() {
  local elapsed_us=$1 limit_seconds=$2
  (( elapsed_us >= 0 && elapsed_us <= limit_seconds * 1000000 ))
}

service_sample_recovered() {
  [[ $3 == true && $4 == true && $5 == 200 ]] && service_recovered_on_time "$1" "$2"
}
