#!/usr/bin/env bash
set -euo pipefail

usage() {
  [ -z "${1:-}" ] || echo "legacy-subjects-gate.sh: $1" >&2
  echo "usage: legacy-subjects-gate.sh --context <kube-context> --record <file> [--since <earlier record>] [--listener <machine>=<url>]... [--insecure] [--bus-alias <nats-urls>]... [--token-file <path>] [--inbox-prefix <prefix>] [--deployment <owner/repo> --new-form-commit <commit> --session-pin <file> [--dotfiles <dir>]] [--hub-statefulset <name>] [--hub-server <name>]... [--listener-pins <pins>] [--publisher <identity>=<pin name>]... [--broker <namespace>/<deployment>]" >&2
  echo "  <kube-context> is the kubectl context of the cluster that runs the listeners and the hub bridge" >&2
  echo "  <file> is where this reading is written; it must not exist" >&2
  echo "  <earlier record> is the first reading's --record, taken at least 180 s before" >&2
  echo "  <machine>=<url> names a listener outside the cluster: its ENVOY_MACHINE_ID and its https://host[:port]" >&2
  echo "  --insecure takes an http:// listener URL, whose answer anyone on the way could read or change" >&2
  echo "  <nats-urls> is a NATS_URLS that reaches the NATS servers the listener Deployment's NATS_URLS reaches, by another name: a listener container that dials it is read as one of the bus's" >&2
  echo "  <path> is where the listener Deployment mounts its projected NATS token, for a hub that is not static" >&2
  echo "  <prefix> is the inbox prefix the listener identity's grant subscribes, for a hub that is not static" >&2
  echo "  at a second reading, for the five facts:" >&2
  echo "  <owner/repo> is the deployment repository daemon-release-gate.sh reads the pins of: --clients for (a1), --listeners for (a3)" >&2
  echo "  <commit> is the full commit from which every client writes only new-form names (a1, a2, a3)" >&2
  echo "  --session-pin names the JSON file that daemon-release-gate.sh --clients reads for the session image (a1)" >&2
  echo "  --hub-statefulset names the hub's StatefulSet in LEGACY_SUBJECTS_NAMESPACE, and --hub-server a hub server outside it, each of which must answer the census (a2); the StatefulSet's auth.conf names the hub's users (a3)" >&2
  echo "  <pins> is the JSON list of the deployment's listener pins that daemon-release-gate.sh --listeners --listener-pins reads (a3)" >&2
  echo "  <identity>=<pin name> maps a hub user that may publish a notification subject, by its auth.conf name or, behind an auth callout, <kind>/<machine id>, to the name of the listener pin it runs in <pins> or, for the operator's entry, of the envoyInfra pin there (a3)" >&2
  echo "  <namespace>/<deployment> is the auth service's Deployment, whose BROKER_NATS_SERVICES names the services a hub behind an auth callout admits (a3)" >&2
  echo "  LEGACY_SUBJECTS_NAMESPACE (required) names the namespace of the listener Deployment, the hub's StatefulSet and the gate's Jobs; LEGACY_SUBJECTS_LISTENER_DEPLOYMENT (required) names the listener Deployment there, whose identity the NATS reads run as" >&2
  exit 2
}

context=""
record=""
since=""
insecure=0
token_file=""
inbox_prefix=""
deployment=""
new_form_commit=""
dotfiles=""
hub_statefulset=""
broker=""
listener_pins=""
session_pin=""
outside=()
aliases=()
hub_servers=()
publishers=()
while [ "$#" -gt 0 ]; do
  case "$1" in
    --context) [ "$#" -ge 2 ] || usage "--context takes a value"; context=$2; shift 2 ;;
    --record) [ "$#" -ge 2 ] || usage "--record takes a value"; record=$2; shift 2 ;;
    --since) [ "$#" -ge 2 ] || usage "--since takes a value"; since=$2; shift 2 ;;
    --listener) [ "$#" -ge 2 ] || usage "--listener takes a value"; outside+=("$2"); shift 2 ;;
    --bus-alias) [ "$#" -ge 2 ] || usage "--bus-alias takes a value"; aliases+=("$2"); shift 2 ;;
    --insecure) insecure=1; shift ;;
    --token-file) [ "$#" -ge 2 ] || usage "--token-file takes a value"; token_file=$2; shift 2 ;;
    --inbox-prefix) [ "$#" -ge 2 ] || usage "--inbox-prefix takes a value"; inbox_prefix=$2; shift 2 ;;
    --deployment) [ "$#" -ge 2 ] || usage "--deployment takes a value"; deployment=$2; shift 2 ;;
    --new-form-commit) [ "$#" -ge 2 ] || usage "--new-form-commit takes a value"; new_form_commit=$2; shift 2 ;;
    --dotfiles) [ "$#" -ge 2 ] || usage "--dotfiles takes a value"; dotfiles=$2; shift 2 ;;
    --hub-statefulset) [ "$#" -ge 2 ] || usage "--hub-statefulset takes a value"; hub_statefulset=$2; shift 2 ;;
    --hub-server) [ "$#" -ge 2 ] || usage "--hub-server takes a value"; hub_servers+=("$2"); shift 2 ;;
    --publisher) [ "$#" -ge 2 ] || usage "--publisher takes a value"; publishers+=("$2"); shift 2 ;;
    --listener-pins) [ "$#" -ge 2 ] || usage "--listener-pins takes a value"; listener_pins=$2; shift 2 ;;
    --session-pin) [ "$#" -ge 2 ] || usage "--session-pin takes a value"; session_pin=$2; shift 2 ;;
    --broker) [ "$#" -ge 2 ] || usage "--broker takes a value"; broker=$2; shift 2 ;;
    *) usage "unknown argument $1" ;;
  esac
done
[ -n "$context" ] || usage "--context <kube-context> is required: the gate reads no cluster it was not named"
[ -n "$record" ] || usage "--record <file> is required: a reading the gate does not keep cannot be compared"
[ ! -e "$record" ] || usage "--record $record exists; the gate writes a new file and overwrites none"
[ -d "$(dirname -- "$record")" ] && [ -w "$(dirname -- "$record")" ] ||
  usage "--record $record: its directory $(dirname -- "$record") is no directory the gate can write"
for entry in ${outside[@]+"${outside[@]}"}; do
  [[ $entry =~ ^[A-Za-z0-9._-]+=https?://[A-Za-z0-9.-]+(:[0-9]+)?/?$ ]] || usage "--listener $entry is not <machine>=https://host[:port]"
  [[ $entry =~ =https:// ]] || [ "$insecure" = 1 ] ||
    usage "--listener $entry is plain http: anyone on the way could read or change the count the gate opens on; give its https URL, or --insecure to take it as it is"
done
for alias in ${aliases[@]+"${aliases[@]}"}; do
  [[ $alias =~ ^[a-z][a-z0-9+.-]*://[A-Za-z0-9.-]+(:[0-9]+)?(,[a-z][a-z0-9+.-]*://[A-Za-z0-9.-]+(:[0-9]+)?)*$ ]] ||
    usage "--bus-alias $alias is not a NATS_URLS: one or more scheme://host[:port], comma-separated"
done
[ -z "$token_file" ] || [[ $token_file =~ ^/[A-Za-z0-9._/-]+$ ]] || usage "--token-file $token_file is not an absolute path"
case "$token_file/" in
  */../* | */./*) usage "--token-file $token_file holds a . or .. segment; name the token's own path" ;;
esac
[ -z "$inbox_prefix" ] || [[ $inbox_prefix =~ ^[A-Za-z0-9_-]+(\.[A-Za-z0-9_-]+)*$ ]] || usage "--inbox-prefix $inbox_prefix is not a NATS subject of literal tokens"
[ -z "$deployment" ] || [[ $deployment =~ ^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$ ]] || usage "--deployment $deployment is not <owner>/<repo>"
[ -z "$new_form_commit" ] || [[ $new_form_commit =~ ^[0-9a-f]{40}$ ]] || usage "--new-form-commit $new_form_commit is not a full commit id (40 lowercase hex digits): GitHub's compare resolves any ref, so a branch would compare as wherever it points now"
[ -z "$hub_statefulset" ] || [[ $hub_statefulset =~ ^[a-z0-9]([-a-z0-9]*[a-z0-9])?$ ]] || usage "--hub-statefulset $hub_statefulset is not a Kubernetes object name"
for server in ${hub_servers[@]+"${hub_servers[@]}"}; do
  [[ $server =~ ^[A-Za-z0-9._-]+$ ]] || usage "--hub-server $server is not a NATS server name"
done
for entry in ${publishers[@]+"${publishers[@]}"}; do
  [[ $entry =~ ^[^=[:space:][:cntrl:]]+=[a-z0-9]([-a-z0-9]*[a-z0-9])?$ ]] ||
    usage "--publisher $entry is not <identity>=<pin name>: a hub user's name or <kind>/<machine id>, then the name of a pin in --listener-pins"
done
[ -z "$broker" ] || [[ $broker =~ ^[a-z0-9]([-a-z0-9]*[a-z0-9])?/[a-z0-9]([-a-z0-9.]*[a-z0-9])?$ ]] ||
  usage "--broker $broker is not <namespace>/<deployment>"
job_namespace=${LEGACY_SUBJECTS_NAMESPACE-}
listener_deployment=${LEGACY_SUBJECTS_LISTENER_DEPLOYMENT-}
[ -n "$job_namespace" ] ||
  usage "LEGACY_SUBJECTS_NAMESPACE is required: the namespace of the listener Deployment, the hub's StatefulSet and the gate's Jobs"
[[ $job_namespace =~ ^[a-z0-9]([-a-z0-9]*[a-z0-9])?$ ]] && [ "${#job_namespace}" -le 63 ] ||
  usage "LEGACY_SUBJECTS_NAMESPACE $job_namespace is not a Kubernetes namespace name"
[ -n "$listener_deployment" ] ||
  usage "LEGACY_SUBJECTS_LISTENER_DEPLOYMENT is required: the listener Deployment in LEGACY_SUBJECTS_NAMESPACE whose identity the NATS reads run as"
[[ $listener_deployment =~ ^[a-z0-9]([-a-z0-9.]*[a-z0-9])?$ ]] && [ "${#listener_deployment}" -le 253 ] ||
  usage "LEGACY_SUBJECTS_LISTENER_DEPLOYMENT $listener_deployment is not a Kubernetes object name"
for tool in kubectl jq curl base64 date; do
  command -v "$tool" >/dev/null 2>&1 || usage "$tool is required and is not on PATH"
done

here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
readonly here context record since insecure token_file inbox_prefix deployment new_form_commit dotfiles
readonly hub_statefulset broker listener_pins
readonly judge="$here/lib/legacy-subjects-gate-judge.jq"
readonly job_script="$here/lib/legacy-subjects-gate-nats.sh"
readonly census_script="$here/lib/legacy-subjects-gate-census.sh"
readonly cutover_account=legacy-cutover
readonly cutover_seed_class=legacy-cutover-nats-seed
readonly cutover_seed_file=nats-seed
readonly cutover_inbox=_INBOX_legacy_cutover
readonly release_gate="$here/daemon-release-gate.sh"
readonly callout_publishers="$here/lib/legacy-subjects-gate-callout-publishers.json"
readonly nats_box="mirror.gcr.io/natsio/nats-box:0.19.0@sha256:00f10dd4156f28ece84bb3a52cf356ef220ebaa0494310caa90dec184d9e2b89"
readonly job_namespace listener_deployment
readonly job_deadline=300
readonly log_window=5m

readonly listener_container='def listener_container: select(.image | test("(^|/)legion/envoy([@:]|$)"))
  | select(.command // [] | length == 0 or (.[0] | split("/") | last) == "envoy-listener");'

earlier=null
if [ -n "$since" ]; then
  [ -r "$since" ] || usage "--since $since cannot be read"
  earlier=$(jq -c . "$since" 2>/dev/null) || usage "--since $since is no JSON"
  jq -e '.gate == "legacy-subjects-gate" and .version == 3 and (.finished_at | type) == "number"' <<<"$earlier" >/dev/null ||
    usage "--since $since is no legacy-subjects-gate reading of this version (3)"
  [ "$(jq -r .context <<<"$earlier")" = "$context" ] ||
    usage "--since $since read the cluster $(jq -r .context <<<"$earlier"), not $context"
  [ "$(jq -s length <<<"$earlier")" = 1 ] || usage "--since $since holds more than one JSON document"
  for field in namespace listener_deployment; do
    jq -e --arg field "$field" '(.[$field] | type) == "string"' <<<"$earlier" >/dev/null ||
      usage "--since $since records no $field: it was read before the gate took its target from LEGACY_SUBJECTS_NAMESPACE and LEGACY_SUBJECTS_LISTENER_DEPLOYMENT; take a fresh first reading"
  done
  earlier_target="$(jq -r .namespace <<<"$earlier")/$(jq -r .listener_deployment <<<"$earlier")"
  [ "$earlier_target" = "$job_namespace/$listener_deployment" ] ||
    usage "--since $since read $earlier_target, not $job_namespace/$listener_deployment"
fi

work=$(mktemp -d)
readonly work
jobs_made=()
declare -A job_state=()

kc() {
  kubectl --context "$context" --request-timeout=60s "$@"
}

first_line() {
  awk 'NF {print; exit}' "$1"
}

delete_job() {
  local name=$1 left_job="" left_pods=""
  [ "${job_state[$name]:-}" = made ] || return 0
  job_state[$name]=tried
  kc -n "$job_namespace" delete job "$name" --cascade=foreground --wait=true --timeout=120s >/dev/null 2>"$work/delete.err" || true
  if left_job=$(kc -n "$job_namespace" get job "$name" --ignore-not-found -o name 2>"$work/get.err") &&
    left_pods=$(kc -n "$job_namespace" get pods -l "job-name=$name" -o name 2>>"$work/get.err") &&
    [ -z "$left_job$left_pods" ]; then
    job_state[$name]=deleted
    echo "JOB: deleted $job_namespace/$name, and $job_namespace holds no Job or pod of that name"
  else
    job_state[$name]=kept
    echo "JOB: $job_namespace/$name was not shown deleted${left_job:+ (still listed: $left_job)}$(first_line "$work/delete.err" | sed 's/^/ (/; s/$/)/')"
  fi
}

run_job() {
  local name=$1 spec=$2 log=$3 lines=$4 deadline outcome=""
  run_error=""
  : >"$lines"
  if ! kc -n "$job_namespace" create -f "$spec" -o name >"$work/create.out" 2>"$work/create.err"; then
    run_error="the Job could not be created: $(first_line "$work/create.err")"
    return 0
  fi
  jobs_made+=("$name")
  job_state[$name]=made
  echo "JOB: created $job_namespace/$name at $(date -u +%Y-%m-%dT%H:%M:%SZ), owner $owner"
  deadline=$((SECONDS + job_deadline + 60))
  while :; do
    if kc -n "$job_namespace" get job "$name" -o json >"$work/job-status.json" 2>"$work/job-status.err"; then
      outcome=$(jq -r 'if (.status.succeeded // 0) >= 1 then "succeeded" elif (.status.failed // 0) >= 1 then "failed" else "" end' "$work/job-status.json")
    fi
    [ -z "$outcome" ] || break
    if [ "$SECONDS" -ge "$deadline" ]; then
      outcome="not finished after $((job_deadline + 60)) s"
      break
    fi
    sleep 2
  done
  if ! kc -n "$job_namespace" logs "job/$name" >"$log" 2>"$work/logs.err"; then
    run_error="the Job ($outcome) left no log that could be read: $(first_line "$work/logs.err")"
  elif ! jq -R -c 'split("\t") | select(length == 5)
      | {leg: .[0], arg: .[1], rc: (.[2] | tonumber? // -1), out: (.[3] | @base64d), err: (.[4] | @base64d)}' \
    "$log" >"$lines" 2>"$work/parse.err"; then
    run_error="the Job's log could not be read: $(first_line "$work/parse.err")"
  elif [ "$outcome" != succeeded ]; then
    run_error="the Job $outcome; its log ends: $(tail -n 1 "$log" | cut -c1-200)"
  fi
  delete_job "$name"
}

# shellcheck disable=SC2329 # cleanup runs through the EXIT trap below
cleanup() {
  local name
  for name in ${jobs_made[@]+"${jobs_made[@]}"}; do
    delete_job "$name" >&2 || true
  done
  rm -rf "$work"
}
trap cleanup EXIT

owner=$(id -un 2>/dev/null || echo unknown)
owner=$(printf '%s' "$owner" | tr -c 'A-Za-z0-9._-' '-' | cut -c1-63)
owner=${owner%-}
owner=${owner:-unknown}
readonly owner

started_at=$(date -u +%s)

deployment_error=""
if ! kc -n "$job_namespace" get deployment "$listener_deployment" -o json >"$work/deployment.json" 2>"$work/deployment.err"; then
  deployment_error="the listener Deployment $job_namespace/$listener_deployment could not be read: $(first_line "$work/deployment.err")"
  echo '{}' >"$work/identity.json"
else
  jq -c --arg token "$token_file" "$listener_container"'
    .spec.template.spec as $s
    | [$s.containers[] | listener_container] as $listeners
    | ($listeners | first // {}) as $c
    | ([$c.env[]? | select(.name == "NATS_URLS") | .value // empty] | first // null) as $urls
    | (if $token != "" then $token else ([$c.env[]? | select(.name == "NATS_NKEY_SEED_FILE") | .value // empty] | first // null) end) as $file
    | (if $file == null then null else ([$c.volumeMounts[]? | . as $m | select($file | startswith(($m.mountPath | rtrimstr("/")) + "/"))] | first) end) as $mount
    | (if $mount == null then null else ([$s.volumes[]? | select(.name == $mount.name)] | first) end) as $volume
    | {listeners: ($listeners | length), sa: ($s.serviceAccountName // null), urls: $urls,
       credential: (if $token != "" then "token" else "seed" end), file: $file, mount: $mount, volume: $volume}' \
    "$work/deployment.json" >"$work/identity.json"
fi
bus_aliases='[]'
bus_urls=$(jq -r '.urls // ""' "$work/identity.json")
[ -z "${aliases[0]+set}" ] || bus_aliases=$(jq -cn '$ARGS.positional' --args ${aliases[@]+"${aliases[@]}"})

pods_error=""
if ! { kc get pods --all-namespaces -o json >"$work/pods.json" 2>"$work/pods.err" &&
  jq -c --arg urls "$bus_urls" --argjson aliases "$bus_aliases" "$listener_container"'
    def on_bus: .urls as $u | $urls == "" or $u == $urls or any($aliases[]; . == $u);
    # The machine a container runs as: its ENVOY_MACHINE_ID written as a literal value, trimmed as
    # the listener trims it (internal/config Load), or null when the gate cannot read it from the
    # pod spec: set through valueFrom, holding a $(VAR) reference, which Kubernetes expands from
    # the variables before it, empty once trimmed, or not set. machine_from says which of the
    # first two, or envFrom when the container sets none of its own and takes envFrom.
    def machine_entry: [.env[]? | select(.name == "ENVOY_MACHINE_ID")] | first;
    def reference: test("\\$\\(");
    def machine: machine_entry as $e
      | if $e == null or $e.valueFrom != null or ($e.value | type) != "string" then null
        else ($e.value | gsub("^\\s+|\\s+$"; "")) | if . == "" or reference then null else . end end;
    def machine_from: machine_entry as $e | (($e.value | strings) // "") as $v
      | if $e.valueFrom != null then "valueFrom"
        elif ($v | reference) then "reference"
        elif ($v | gsub("^\\s+|\\s+$"; "")) == "" and ((.envFrom // []) | length > 0) then "envFrom"
        else null end;
    # The names this gate reads that the container lists more than once, with every value in the
    # order listed: the kubelet takes the last entry of a name, and this reading the first.
    def duplicates: [.env[]? | select(.name == "ENVOY_MACHINE_ID" or .name == "NATS_URLS")]
      | group_by(.name) | map(select(length > 1)
        | {name: .[0].name, values: map(if .valueFrom != null then "(valueFrom)" else (.value // "") end)});
    [.items[] | . as $p | ($p.status.containerStatuses // []) as $statuses
      | $p.spec.containers[]
      | listener_container
      | . as $c
      | (($statuses | map(select(.name == $c.name)) | first) // {}) as $s
      | {ns: $p.metadata.namespace, pod: $p.metadata.name, uid: $p.metadata.uid, container: $c.name,
         running: ($s.state.running != null), state: ((($s.state // {}) | keys | first) // "not started"),
         restarts: ($s.restartCount // null),
         machine: ($c | machine), machine_from: ($c | machine_from), duplicates: ($c | duplicates),
         urls: ([$c.env[]? | select(.name == "NATS_URLS") | .value // empty] | first // null)}]
    | {bus: map(select(on_bus)), other: map(select(on_bus | not))}' \
    "$work/pods.json" >"$work/listener-sets.json" 2>"$work/pods.err"; }; then
  pods_error="the cluster's pods could not be listed: $(first_line "$work/pods.err")"
  echo '{"bus":[],"other":[]}' >"$work/listener-sets.json"
fi

: >"$work/reads.jsonl"
while IFS=$'\x1f' read -r ns pod container running; do
  read_json='{"ok": false, "error": "not running"}'
  if [ "$running" = true ]; then
    if kc -n "$ns" logs "$pod" -c "$container" --since="$log_window" >"$work/log" 2>"$work/log.err" </dev/null; then
      read_json=$(jq -R -n -c --arg window "$log_window" '[inputs | fromjson? | select(type == "object" and .msg == "listener legacy subjects")]
        | if length == 0
          then {ok: false, error: "its log holds no \"listener legacy subjects\" line from the last \($window): its build predates that line, or it is not logging it"}
          else last | {ok: true, text: (.metrics | strings // ""), at: (.at | numbers // null)} end' "$work/log")
    else
      read_json=$(jq -cn --arg error "$(first_line "$work/log.err")" '{ok: false, error: "its log could not be read: \($error)"}')
    fi
  fi
  printf '%s\n' "$read_json" >>"$work/reads.jsonl"
done < <(jq -r '.bus[] | [.ns, .pod, .container, (.running | tostring)] | join("\u001f")' "$work/listener-sets.json")
jq -c --slurpfile reads "$work/reads.jsonl" '.bus | to_entries[] | .value + {read: $reads[.key]}' "$work/listener-sets.json" >"$work/pod-reads.jsonl"

: >"$work/outside-reads.jsonl"
for entry in ${outside[@]+"${outside[@]}"}; do
  name=${entry%%=*}
  url=${entry#*=}
  url=${url%/}
  if status=$(curl -sS --max-time 15 -o "$work/metrics" -w '%{http_code}' "$url/metrics" 2>"$work/metrics.err") && [ "$status" = 200 ]; then
    jq -cn --arg name "$name" --arg url "$url" --rawfile text "$work/metrics" '{name: $name, url: $url, read: {ok: true, text: $text}}' >>"$work/outside-reads.jsonl"
  else
    jq -cn --arg name "$name" --arg url "$url" --arg error "${status:+HTTP $status }$(first_line "$work/metrics.err")" '{name: $name, url: $url, read: {ok: false, error: "its /metrics could not be read: \($error)"}}' >>"$work/outside-reads.jsonl"
  fi
done

echo '{}' >"$work/facts.json"
census_name=""
if [ -n "$since" ]; then
  a1_missing=()
  [ -n "$deployment" ] || a1_missing+=("--deployment <owner/repo>")
  [ -n "$new_form_commit" ] || a1_missing+=("--new-form-commit <commit>")
  [ -n "$session_pin" ] || a1_missing+=("--session-pin <file>")
  a1_error=""
  a1_rc=null
  : >"$work/a1.out"
  if [ "${#a1_missing[@]}" = 0 ]; then
    set +e
    "$release_gate" --deployment "$deployment" --clients --session-pin "$session_pin" ${dotfiles:+--dotfiles "$dotfiles"} "$new_form_commit" >"$work/a1.out" 2>"$work/a1.err"
    a1_rc=$?
    set -e
    if [ "$a1_rc" = 2 ]; then
      a1_error="it refused its arguments (exit 2): $(first_line "$work/a1.err")"
    fi
  fi
  census_missing=()
  [ -n "$new_form_commit" ] || census_missing+=("--new-form-commit <commit>")
  [ "${#census_missing[@]}" != 0 ] || census_name="legacy-subjects-gate-census-$(od -An -N8 -tx1 /dev/urandom | tr -d ' \n')"
  hub_error=""
  : >"$work/hub-servers"
  if [ -n "$hub_statefulset" ]; then
    if kc -n "$job_namespace" get statefulset "$hub_statefulset" -o json >"$work/hub.json" 2>"$work/hub.err"; then
      if ! jq -r -e '(.spec.replicas // 1) as $want | (.metadata.name // "") as $name
          | if (.status.replicas // -1) != $want or (.status.currentRevision // "") != (.status.updateRevision // "") or $name == "" then error("changing")
            else range(0; $want) | "\($name)-\(.)" end' "$work/hub.json" >"$work/hub-servers" 2>/dev/null; then
        hub_error="the StatefulSet $job_namespace/$hub_statefulset is no settled set of servers (its replicas or revisions differ between its spec and its status, or it cannot be read)"
        : >"$work/hub-servers"
      fi
    else
      hub_error="the StatefulSet $job_namespace/$hub_statefulset could not be read: $(first_line "$work/hub.err")"
    fi
  fi
  for server in ${hub_servers[@]+"${hub_servers[@]}"}; do
    echo "$server" >>"$work/hub-servers"
  done
  a3_missing=()
  [ -n "$deployment" ] || a3_missing+=("--deployment <owner/repo>")
  [ -n "$new_form_commit" ] || a3_missing+=("--new-form-commit <commit>")
  [ -n "$hub_statefulset" ] || a3_missing+=("--hub-statefulset <name>")
  [ -n "$listener_pins" ] || a3_missing+=("--listener-pins <pins>")
  a3_error=""
  a3_rc=null
  : >"$work/a3.out"
  if [ -n "$deployment" ] && [ -n "$new_form_commit" ] && [ -n "$listener_pins" ]; then
    set +e
    "$release_gate" --deployment "$deployment" --listeners --listener-pins "$listener_pins" "$new_form_commit" >"$work/a3.out" 2>"$work/a3.err"
    a3_rc=$?
    set -e
    if [ "$a3_rc" = 2 ]; then
      a3_error="it refused its arguments (exit 2): $(first_line "$work/a3.err")"
    fi
  fi
  auth_error=""
  auth_configmap=""
  : >"$work/auth.conf"
  if [ -n "$hub_statefulset" ]; then
    if [ -n "$hub_error" ]; then
      auth_error=$hub_error
    else
      : >"$work/auth-holders"
      while IFS= read -r configmap; do
        if kc -n "$job_namespace" get configmap "$configmap" -o json >"$work/configmap.json" 2>"$work/configmap.err"; then
          if jq -js 'if length != 1 then halt_error(11)
            elif (.[0].data | type == "object" and has("auth.conf")) then .[0].data["auth.conf"]
            else halt_error(10) end' "$work/configmap.json" >"$work/auth.tmp" 2>/dev/null; then
            echo "$configmap" >>"$work/auth-holders"
            mv "$work/auth.tmp" "$work/auth.conf"
          elif [ "$?" != 10 ] && jq -e '.data | type == "object" and has("auth.conf")' "$work/configmap.json" >/dev/null 2>&1; then
            echo "$configmap" >>"$work/auth-holders"
            jq -j '.data["auth.conf"]' "$work/configmap.json" >"$work/auth.conf"
          fi
        else
          auth_error="the ConfigMap $job_namespace/$configmap the StatefulSet mounts could not be read: $(first_line "$work/configmap.err")"
          break
        fi
      done < <(jq -r '[.spec.template.spec.volumes[]? | (.configMap.name // empty), (.projected.sources[]? | .configMap.name // empty)] | unique[]' "$work/hub.json" 2>/dev/null)
      if [ -z "$auth_error" ]; then
        holders=$(wc -l <"$work/auth-holders")
        case "$((holders))" in
          1) auth_configmap=$(cat "$work/auth-holders") ;;
          0) auth_error="no ConfigMap the StatefulSet $job_namespace/$hub_statefulset mounts holds auth.conf" ;;
          *) auth_error="$((holders)) ConfigMaps the StatefulSet $job_namespace/$hub_statefulset mounts hold auth.conf: $(paste -sd' ' "$work/auth-holders")" ;;
        esac
      fi
    fi
  fi
  broker_read='{"given": false}'
  if [ -n "$broker" ]; then
    if kc -n "${broker%%/*}" get deployment "${broker#*/}" -o json >"$work/broker.json" 2>"$work/broker.err"; then
      broker_read=$(jq -c -s --arg broker "$broker" 'if length == 1 then .[0] else error("not one document") end
        | (.spec.replicas // 1) as $want | (.status // {}) as $s
        | {given: true}
        + if (.metadata.generation | type) != "number" or $s.observedGeneration != .metadata.generation
            or ($s.replicas // 0) != $want or ($s.updatedReplicas // 0) != $want
            or ($s.unavailableReplicas // 0) != 0 or ($s.terminatingReplicas // 0) != 0 then
            {error: "it is rolling out, so an older pod may still admit an entry its spec no longer lists: generation \(.metadata.generation // "none"), observed \($s.observedGeneration // "none"); \($want) replica(s) wanted, \($s.replicas // 0) running, \($s.updatedReplicas // 0) updated, \($s.unavailableReplicas // 0) unavailable, \($s.terminatingReplicas // 0) terminating"}
          else
            [.spec.template.spec.containers[]? | .env[]? | select(.name == "BROKER_NATS_SERVICES")] as $e
            | if ($e | length) == 0 then {error: "its containers set no BROKER_NATS_SERVICES in their env (one set through envFrom cannot be read)"}
              elif ($e | length) > 1 then {error: "its containers set BROKER_NATS_SERVICES \($e | length) times"}
              elif ($e[0].value | type) != "string" or $e[0].valueFrom != null then {error: "its BROKER_NATS_SERVICES is no literal value (set through valueFrom)"}
              else {value: $e[0].value} end
          end | if .error then .error = "the Deployment \($broker): \(.error)" else . end' "$work/broker.json" 2>/dev/null) ||
        broker_read='{"given":true,"error":"the Deployment '"$broker"': its Deployment is no JSON object"}'
    else
      broker_read=$(jq -cn --arg error "the Deployment $broker could not be read: $(first_line "$work/broker.err")" '{given: true, error: $error}')
    fi
  fi
  jq -n --arg commit "$new_form_commit" --argjson a1_rc "$a1_rc" --arg a1_error "$a1_error" \
    --rawfile a1_out "$work/a1.out" --arg census_name "$census_name" --arg hub_error "$hub_error" \
    --rawfile hub "$work/hub-servers" \
    --arg a1_missing "$(printf '%s\n' ${a1_missing[@]+"${a1_missing[@]}"})" \
    --arg census_missing "$(printf '%s\n' ${census_missing[@]+"${census_missing[@]}"})" \
    --arg a3_missing "$(printf '%s\n' ${a3_missing[@]+"${a3_missing[@]}"})" \
    --argjson a3_rc "$a3_rc" --arg a3_error "$a3_error" --rawfile a3_out "$work/a3.out" \
    --arg auth_error "$auth_error" --arg auth_configmap "$auth_configmap" --rawfile auth "$work/auth.conf" \
    --argjson broker "$broker_read" --slurpfile kinds "$callout_publishers" \
    --arg outside "$(printf '%s\n' ${hub_servers[@]+"${hub_servers[@]}"})" \
    --arg map "$(printf '%s\n' ${publishers[@]+"${publishers[@]}"})" '
    def lines: split("\n") | map(select(length > 0));
    def nullable: if . == "" then null else . end;
    {new_form_commit: ($commit | nullable),
     a1: {missing: ($a1_missing | lines), rc: $a1_rc, error: ($a1_error | nullable),
       lines: ($a1_out | lines)},
     census: {missing: ($census_missing | lines), name: ($census_name | nullable)},
     hub: {error: ($hub_error | nullable),
       servers: ($hub | split("\n") | map(select(length > 0)) | unique)},
     builds: {},
     a3: {missing: ($a3_missing | lines), rc: $a3_rc, error: ($a3_error | nullable), lines: ($a3_out | lines),
       auth: {error: ($auth_error | nullable), configmap: ($auth_configmap | nullable), text: $auth},
       broker: $broker, callout_kinds: $kinds[0].kinds, callout_session: $kinds[0].session, outside: ($outside | lines),
       map: [$map | lines | .[] | capture("^(?<identity>.+)=(?<key>[^=]+)$")]}}' >"$work/facts.json"
fi

job_ok=0
job_error=""
: >"$work/job-lines.jsonl"
if [ -n "$deployment_error" ]; then
  job_error=$deployment_error
else
  missing=$(jq -r '[if .listeners != 1 then "one listener container (it has \(.listeners))" else empty end,
      if .sa == null then "a ServiceAccount" else empty end,
      if .urls == null then "NATS_URLS" else empty end,
      if .file == null then "a NATS seed file (NATS_NKEY_SEED_FILE): name the listener'"'"'s projected NATS token with --token-file once the hub is not static" else empty end,
      if .file != null and .mount == null then "a volume mount holding \(if .credential == "token" then "the token file" else "the seed file" end) \(.file)" else empty end,
      if .mount != null and .volume == null then "the volume \(.mount.name)" else empty end] | join("; ")' "$work/identity.json")
  if [ -n "$missing" ]; then
    job_error="the listener Deployment $job_namespace/$listener_deployment lacks $missing"
  else
    name="legacy-subjects-gate-$(od -An -N4 -tx1 /dev/urandom | tr -d ' \n')"
    jq -n --arg name "$name" --arg namespace "$job_namespace" --arg owner "$owner" \
      --arg image "$nats_box" --rawfile script "$job_script" --argjson deadline "$job_deadline" \
      --rawfile forms "$here/lib/legacy-subjects-gate-forms.jq" \
      --arg inbox "$inbox_prefix" --slurpfile identity "$work/identity.json" '
      $identity[0] as $id
      | {"app.kubernetes.io/name": "legacy-subjects-gate", "created-by": "legacy-subjects-gate", owner: $owner} as $labels
      | "legacy-subjects-gate-work" as $scratch
      | {apiVersion: "batch/v1", kind: "Job",
         metadata: {name: $name, namespace: $namespace, labels: $labels},
         spec: {backoffLimit: 0, activeDeadlineSeconds: $deadline, ttlSecondsAfterFinished: 600,
           template: {metadata: {labels: $labels}, spec: {
             serviceAccountName: $id.sa, automountServiceAccountToken: false, restartPolicy: "Never",
             securityContext: {runAsNonRoot: true, runAsUser: 65534, runAsGroup: 65534, fsGroup: 65534,
               seccompProfile: {type: "RuntimeDefault"}},
             containers: [{name: "read", image: $image, command: ["sh", "-c", $script],
               env: ([{name: "NATS_URL", value: $id.urls},
                      (if $id.credential == "token" then {name: "NATS_TOKEN_FILE", value: $id.file} else {name: "NATS_NKEY", value: $id.file} end),
                      {name: "WORK_DIR", value: "/work"}, {name: "FORMS_JQ", value: $forms}]
                     + (if $inbox == "" then [] else [{name: "NATS_INBOX_PREFIX", value: $inbox}] end)),
               volumeMounts: [$id.mount + {readOnly: true}, {name: $scratch, mountPath: "/work"}],
               resources: {requests: {cpu: "250m", memory: "512Mi"}, limits: {cpu: "250m", memory: "512Mi"}},
               securityContext: {allowPrivilegeEscalation: false, capabilities: {drop: ["ALL"]}}}],
             volumes: [$id.volume, {name: $scratch, emptyDir: {medium: "Memory", sizeLimit: "16Mi"}}]}}}}' >"$work/job.json"
    run_job "$name" "$work/job.json" "$work/job.log" "$work/job-lines.jsonl"
    if [ -n "$run_error" ]; then
      job_error=$run_error
    else
      job_ok=1
    fi
  fi
fi

if [ -n "$census_name" ]; then
  census_urls=$(jq -r '.urls // ""' "$work/identity.json")
  census_error=""
  : >"$work/census-lines.jsonl"
  if [ -z "$census_urls" ]; then
    census_error="the listener Deployment $job_namespace/$listener_deployment names no NATS_URLS for the census to dial${deployment_error:+: $deployment_error}"
  else
    name="legacy-subjects-census-$(od -An -N4 -tx1 /dev/urandom | tr -d ' \n')"
    jq -n --arg name "$name" --arg namespace "$job_namespace" --arg owner "$owner" \
      --arg image "$nats_box" --rawfile script "$census_script" --argjson deadline "$job_deadline" \
      --arg url "$census_urls" --arg census_name "$census_name" --arg account "$cutover_account" \
      --arg class "$cutover_seed_class" --arg file "$cutover_seed_file" --arg inbox "$cutover_inbox" '
      {"app.kubernetes.io/name": "legacy-subjects-gate", "created-by": "legacy-subjects-gate-census", owner: $owner} as $labels
      | {apiVersion: "batch/v1", kind: "Job",
         metadata: {name: $name, namespace: $namespace, labels: $labels},
         spec: {backoffLimit: 0, activeDeadlineSeconds: $deadline, ttlSecondsAfterFinished: 600,
           template: {metadata: {labels: $labels}, spec: {
             serviceAccountName: $account, automountServiceAccountToken: false, restartPolicy: "Never",
             securityContext: {runAsNonRoot: true, runAsUser: 65534, runAsGroup: 65534, fsGroup: 65534,
               seccompProfile: {type: "RuntimeDefault"}},
             containers: [{name: "census", image: $image, command: ["sh", "-c", $script],
               env: [{name: "NATS_URL", value: $url}, {name: "CENSUS_NKEY", value: "/var/run/secrets/legacy-cutover/\($file)"},
                     {name: "CENSUS_NAME", value: $census_name}, {name: "CENSUS_INBOX_PREFIX", value: $inbox},
                     {name: "WORK_DIR", value: "/work"}],
               volumeMounts: [{name: "legacy-cutover-seed", mountPath: "/var/run/secrets/legacy-cutover", readOnly: true},
                 {name: "legacy-subjects-census-work", mountPath: "/work"}],
               resources: {requests: {cpu: "250m", memory: "256Mi"}, limits: {cpu: "250m", memory: "256Mi"}},
               securityContext: {allowPrivilegeEscalation: false, capabilities: {drop: ["ALL"]}}}],
             volumes: [{name: "legacy-cutover-seed", csi: {driver: "secrets-store-gke.csi.k8s.io", readOnly: true, volumeAttributes: {secretProviderClass: $class}}},
               {name: "legacy-subjects-census-work", emptyDir: {medium: "Memory", sizeLimit: "16Mi"}}]}}}}' >"$work/census-job.json"
    run_job "$name" "$work/census-job.json" "$work/census.log" "$work/census-lines.jsonl"
    census_error=$run_error
    [ -n "$census_error" ] || [ "$(tail -n 1 "$work/census-lines.jsonl" | jq -r .leg 2>/dev/null)" = end ] ||
      census_error="the census Job's log ends before its last read, so what it read is not whole"
  fi
  jq --arg error "$census_error" --slurpfile lines "$work/census-lines.jsonl" \
    '.census.error = (if $error == "" then null else $error end) | .census.lines = $lines' "$work/facts.json" >"$work/facts.tmp" &&
    mv "$work/facts.tmp" "$work/facts.json"
fi

readonly max_builds=40
if [ -n "$census_name" ] && [ -s "$work/census-lines.jsonl" ]; then
  jq -r -L "$here/lib" -s 'include "legacy-subjects-gate-forms";
    [.[] | select(.leg == "census") | .out | split("\n")[] | select(length > 0) | try fromjson catch empty | objects
      | .data.connections[]? | .name | build_token | strings] | unique[]' "$work/census-lines.jsonl" >"$work/builds" 2>/dev/null || : >"$work/builds"
  : >"$work/build-verdicts.jsonl"
  builds=$(wc -l <"$work/builds")
  if [ "$((builds))" -gt "$max_builds" ]; then
    jq -cn --argjson n "$((builds))" --argjson max "$max_builds" '{verdict: "unknown", detail: "the census names \($n) builds, more than the \($max) this gate asks GitHub about in one reading"}' >"$work/too-many"
  fi
  while IFS= read -r build; do
    case "$build" in
      legion@*) head=${build#legion@} ;;
      @sjawhar/pi-envoy@*) head="pi-envoy-v${build##*@}" ;;
      @sjawhar/claude-envoy@* | @sjawhar/codex-envoy@*) head="claude-envoy-v${build##*@}" ;;
      *) continue ;;
    esac
    if [ -s "$work/too-many" ]; then
      verdict=$(cat "$work/too-many")
    elif ! command -v gh >/dev/null 2>&1; then
      verdict='{"verdict": "unknown", "detail": "gh is not on PATH, so GitHub was not asked"}'
    elif gh api "repos/cybermonklabs/legion/compare/$new_form_commit...$head" --jq '{status, behind_by}' >"$work/compare" 2>"$work/compare.err"; then
      verdict=$(jq -c -s --arg head "$head" --arg commit "$new_form_commit" '
        if length == 1 then .[0] else error("not one document") end
        | if (.status == "ahead" or .status == "identical") and .behind_by == 0 then {verdict: "pass", detail: "\($head) is \(.status) of \($commit)"}
        elif .status == "behind" or .status == "diverged" then {verdict: "shut", detail: "\($head) is \(.status) \(if .status == "behind" then "" else "from " end)\($commit) (behind by \(.behind_by))"}
        else {verdict: "unknown", detail: "GitHub compared \($head) with \($commit) as \(.status // "nothing")"} end' "$work/compare" 2>/dev/null) ||
        verdict='{"verdict": "unknown", "detail": "GitHub'"'"'s compare answered no status"}'
    else
      verdict=$(jq -cn --arg head "$head" --arg error "$(first_line "$work/compare.err")" '{verdict: "unknown", detail: "GitHub could not compare \($head): \($error)"}')
    fi
    if [[ $build != *[!@/._0123456789abcdefghijklmnopqrstuvwxyz-]* && -n $verdict && $verdict != *$'\n'* ]] &&
      (( ${#build} + ${#verdict} <= 4096 )); then
      printf '{"key":"%s","value":%s}\n' "$build" "$verdict" >>"$work/build-verdicts.jsonl"
    else
      jq -cn --arg build "$build" --argjson verdict "$verdict" '{key: $build, value: $verdict}' >>"$work/build-verdicts.jsonl"
    fi
  done <"$work/builds"
  jq --slurpfile verdicts "$work/build-verdicts.jsonl" '.builds = ($verdicts | from_entries)' "$work/facts.json" >"$work/facts.tmp" &&
    mv "$work/facts.tmp" "$work/facts.json"
fi

finished_at=$(date -u +%s)

printf '%s\n' "$earlier" >"$work/earlier.json"

jq -n \
  --arg context "$context" \
  --argjson started "$started_at" \
  --argjson finished "$finished_at" \
  --slurpfile earlier "$work/earlier.json" \
  --arg pods_error "$pods_error" \
  --slurpfile pods "$work/pod-reads.jsonl" \
  --slurpfile listener_sets "$work/listener-sets.json" \
  --arg bus "$bus_urls" \
  --argjson bus_aliases "$bus_aliases" \
  --slurpfile outside "$work/outside-reads.jsonl" \
  --slurpfile lines "$work/job-lines.jsonl" \
  --argjson job_ok "$job_ok" \
  --arg job_error "$job_error" \
  --slurpfile facts "$work/facts.json" \
  '$earlier[0] as $earlier | {context: $context, started_at: $started, finished_at: $finished, earlier: $earlier,
    pods_error: (if $pods_error == "" then null else $pods_error end),
    pods: $pods, other_bus: ($listener_sets[0].other // []), bus: $bus, bus_aliases: $bus_aliases, outside: $outside,
    job: {ok: ($job_ok == 1), error: (if $job_error == "" then null else $job_error end), lines: $lines},
    facts: $facts[0]}' >"$work/input.json"
if ! jq -L "$here/lib" -f "$judge" "$work/input.json" >"$work/judgement.json" 2>"$work/judge.err"; then
  jq -n --arg context "$context" --argjson started "$started_at" --argjson finished "$finished_at" \
    --slurpfile earlier "$work/earlier.json" --arg error "$(first_line "$work/judge.err")" '
    $earlier[0] as $earlier |
    "the judgement could not read what the gate read: \($error | gsub("[[:cntrl:]]"; "?"))" as $why
    | {verdict: "unknown", lines: ["UNKNOWN: " + $why],
       record: {gate: "legacy-subjects-gate", version: 3, context: $context, started_at: $started,
         finished_at: $finished, read_at: ($started | todate), verdict: "unknown",
         compared_with: (if $earlier == null then null else $earlier.read_at end),
         identity: null, stream: null, listeners: [], consumers_old: [], subjects_old: [], interests_old: [],
         shut: [], unknown: [$why]}}' >"$work/judgement.json"
fi

jq -r '.lines[]' "$work/judgement.json"
for name in ${jobs_made[@]+"${jobs_made[@]}"}; do
  [ "${job_state[$name]}" != deleted ] || continue
  echo "UNKNOWN: the Job $job_namespace/$name was not shown deleted; delete it: kubectl --context $context -n $job_namespace delete job $name"
  jq --arg name "$name" '.record.unknown += ["the Job \($name) was not shown deleted"] | (.record.verdict, .verdict) |= (if . == "shut" then . else "unknown" end)' \
    "$work/judgement.json" >"$work/judgement.tmp" && mv "$work/judgement.tmp" "$work/judgement.json"
done
if ! (set -o noclobber && jq --arg namespace "$job_namespace" --arg listener_deployment "$listener_deployment" \
  '.record + {namespace: $namespace, listener_deployment: $listener_deployment}' "$work/judgement.json" >"$record") 2>"$work/record.err"; then
  echo "UNKNOWN: the record $record could not be written, so this reading cannot be compared: $(first_line "$work/record.err")"
  echo "UNKNOWN"
  exit 3
fi

if verdict_fields=$(jq -ers 'select(length == 1) | .[0]
    | if .verdict == "clean" and (.found | type == "number") and (.last_seq | type == "number" or . == null) then
        @sh "verdict=clean again=\(.again | todate) found=\(.found) last_seq=\(.last_seq)"
      elif .verdict == "open" or .verdict == "shut" or .verdict == "unknown" then @sh "verdict=\(.verdict)"
      else empty end' "$work/judgement.json" 2>/dev/null); then
  eval "$verdict_fields"
else
  verdict=$(jq -r .verdict "$work/judgement.json")
fi
case "$verdict" in
  open) echo "GATE OPEN"; exit 0 ;;
  shut) echo "GATE SHUT"; exit 1 ;;
  unknown) echo "UNKNOWN"; exit 3 ;;
  clean)
    if [ -z "$verdict_fields" ]; then
      again=$(jq -r '.again | todate' "$work/judgement.json")
      found=$(jq -r .found "$work/judgement.json")
      last_seq=$(jq -r .last_seq "$work/judgement.json")
    fi
    echo "FIRST READING: $record holds a first reading of every surface, with $found FOUND line(s) naming old-form names still in use; read again at or after $again with --since $record and the five facts' flags: that reading opens only if the stream then holds no old-form message (none after stream sequence $last_seq), no listener's count moved, no interest record or consumer filter holds an old form, and the pins, the running clients, the publishers and the consumers are all past the old form"
    exit 4
    ;;
esac
echo "UNKNOWN"
exit 3
