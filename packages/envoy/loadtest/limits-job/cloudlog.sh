#!/usr/bin/env bash
# cloudlog.sh <job> <out file>: the whole log of the newest pod of a builds Job, from Cloud Logging,
# oldest line first, as INFRA-6776's (theorem-labs/agent-infra legion/references/heavy-work.md, "Read
# the log from Cloud Logging"; its logs function, whole, so no shell of ours expands the token). Run
# it once the Job has ended: Kueue deletes the worker's copy and its pods seconds after the end, and
# Cloud Logging keeps the log 30 days. On 429 RESOURCE_EXHAUSTED, wait a minute and run it again.
job=${1:?usage: cloudlog.sh <job> <out file>} out=${2:?usage: cloudlog.sh <job> <out file>}
q='resource.type="k8s_container" resource.labels.namespace_name="builds" labels."k8s-pod/job-name"="'"$job"'" timestamp>="'"$(date -u -d '30 days ago' +%FT%TZ)"'"'
logs() {
  bash -s -- "$@" <<'LOGS_PAGE_READ'
set -o pipefail
tok=$(curl -s -H 'Metadata-Flavor: Google' http://metadata.google.internal/computeMetadata/v1/instance/service-accounts/default/token | jq -r .access_token)
jq -n --arg f "$1" --arg o "$2" --argjson n "$3" --arg p "$4" '{resourceNames: ["projects/theorem-agent-infra"], filter: $f, orderBy: $o, pageSize: $n} + if $p == "" then {} else {pageToken: $p} end' | curl -sS -H @/dev/fd/3 -H 'Content-Type: application/json' -d @- https://logging.googleapis.com/v2/entries:list 3<<EOF
Authorization: Bearer $tok
EOF
LOGS_PAGE_READ
}
pod=''
p=''; while r=$(logs "$q" 'timestamp desc' 1 "$p"); do n=$(jq -r '.entries[0].resource.labels.pod_name // .error // empty' <<<"$r") || break; p=$(jq -r '.nextPageToken // empty' <<<"$r"); [ -z "$n" ] && [ -n "$p" ] || { pod=${n:-null}; break; }; done
echo "pod: ${pod:-null}"
[ -n "$pod" ] && [ "$pod" != null ] || exit 1
p=''; while r=$(logs "$q resource.labels.pod_name=\"$pod\"" 'timestamp asc' 1000 "$p") && jq -e 'has("error") | not' >/dev/null <<<"$r" || { echo "$r" >&2; false; }; do jq -r '.entries[]? | .textPayload // (.jsonPayload | tojson)' <<<"$r"; p=$(jq -r '.nextPageToken // empty' <<<"$r"); [ -n "$p" ] || break; done > "$out"
wc -l < "$out"
