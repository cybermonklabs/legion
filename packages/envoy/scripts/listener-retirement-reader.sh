#!/usr/bin/env bash
# packages/envoy/scripts/listener-retirement-reader.sh --context <kube-context> --deployment <owner/repo>
#   --measurement-release <commit> [--caller-release <commit>]...
#   --role-issue <KEY> --role-document <name> --session-issue <KEY> --session-document <name>
#   --hub-statefulset <name> [--hub-server <name>]...
#   [--logging-project <project> --logging-cluster <cluster>]
#   [--vm-listener <instance>=<url>]... [--insecure] [--bus-alias <nats-urls>]... [--since <RFC 3339>]
#
# Reads whether any role or any session still uses the Envoy listener, the evidence the listener's
# deletion waits on (R8 of dispatch://INFRA-8590/spec): two series, judged apart, each appended at
# every run to a document on its issue (production: listener-retirement-series.md on INFRA-8593 for
# the role series and on INFRA-8597 for the session series; a test run: test-role-series.md and
# test-session-series.md on INFRA-8590). Each run judges the time from the end of its series'
# previous record to now, less the time a log line takes to arrive (lag_bound), and a series reads
# CLEAN once seven days have passed in which every listener process was seen at every minute,
# none was used, and every source was read. It is not legacy-subjects-gate.sh, whose readings say
# whether the old form of a name is still used: this reader says whether the listener is.
#
# What it reads, all of it read-only, the inventory first and the metrics after:
#
#   - The independent inventory of serving listeners, built before any metric is read: the
#     cluster's listener pods and the Deployments and StatefulSets that run them, by what they run
#     and on the bus the listener Deployment envoy/envoy-listener dials (or a --bus-alias), by the
#     rules legacy-subjects-gate.sh reads them by (lib/legacy-subjects-gate-discovery.sh); the
#     listeners the deployment repository declares, the image each stack pins
#     (lib/daemon-release-gate-read-stacks.sh, stack_pin: envoy-cluster's envoyImage, dispatch's
#     listenerImage) and the VM hub, whose listener its program declares or not
#     (lib/daemon-release-gate-read-vm-hub.sh), with no image read and no docker; and every
#     connection of every hub server (the census of legacy-subjects-gate.sh's second reading,
#     lib/legacy-subjects-gate-census.sh, in a Job as the legacy-cutover user), whose listener
#     connections (`envoy-listener <instance> <build>`) each name an inventoried process and its
#     build. A controller that runs fewer listeners than it wants, a declared listener no
#     controller runs, a controller that runs an undeclared listener image, a declared VM listener
#     with no --vm-listener read, a listener connection no inventory names, a serving process no
#     connection names, and a census that failed or moved between its pages make both series
#     UNKNOWN for the window.
#   - Each serving process's build, from its connection's name (buildversion.ConnectionBuild,
#     legion@<commit>), held to --measurement-release (the release that logs INFRA-8588's
#     physical counts) and to each --caller-release with GitHub's compare, as the gate holds a
#     build to --new-form-commit: ahead or identical with behind_by 0. A process behind one counts
#     for nothing, and the series' clean interval starts only after it is gone; a process whose
#     build is not known gives the series no clean start while it serves.
#   - Each process's lines: the collector's "listener legacy subjects" (the route counter
#     envoy_listener_requests_total, the relay-socket gauge envoy_listener_relay_sockets, the
#     old-form counter and the start-time gauge; cmd/listener legacy_subjects_log.go) and
#     INFRA-8588's "listener role retirement counts" (its physical role-lane, publish, exception
#     and take-over counts, counted before any decode), from Cloud Logging as the operator
#     (--logging-project, --logging-cluster), the cluster's containers' and each VM listener's
#     (a gce_instance line whose instance is the --vm-listener's), or, without it, from each
#     running listener pod's log with kubectl, which sees no process that came or went since the
#     last run: such a window is UNKNOWN. Each VM listener is also read at its /metrics
#     (--vm-listener), over https unless --insecure: the read confirms it serves, and it is one
#     observation of its counts, of the minute it was read in. Between two runs a VM listener is
#     seen only at its lines in Cloud Logging, so a daily run needs --logging-project to cover it;
#     without those lines, its /metrics reads cover it only when the run is made every minute
#     (two reads at most a minute and a half apart), and the time between sparser reads is UNKNOWN.
#   - As the legacy-cutover user, in a Job of its own (lib/listener-retirement-scan.sh): every
#     consumer of ENVOY_NOTIFICATIONS, whose s-<session> and session~<random> consumers are session
#     use, and every retained take-over and hand-over record (notifications.envoy.takeover.>),
#     each by the server's time it was stored at, and the scan's own time from the server's answer,
#     never the reader's clock.
#
# Each process is judged from its start to its end: its first line must come within a minute and
# a half of its start, each line counts from the one before it, a line more than a minute and a half
# after the one before it leaves the minutes between unseen, and a process ends covered by the line
# its stop writes, which says so (final: true, on the collector's line and on INFRA-8588's); one
# that ends without it leaves the time after its last line unseen, as does a running process that
# stopped logging. A counter reset starts a new process, judged from its own start. Use is any rise
# of a surface the manifest lib/listener-retirement-surfaces.json names for the series (or the relay
# gauge above zero, a session consumer, a take-over record); unseen time, an unread source and a
# missing input (no role counts line: INFRA-8588's measurement not deployed) are UNKNOWN. Either
# restarts the series' interval at its end. /v1/legion/ requests are reported for INFRA-8597 and
# judge nothing.
#
# Every run keeps the run whole on each series' issue: its complete input (every source's answers,
# the census's and the scan's pages with their exit status and standard error, the inventory, the
# route manifest, the VM reads and every log line), its complete output and every connection the
# census read, as JSON Lines files named listener-retirement-run-<until>-<k>-of-<n>.jsonl that no run
# writes over. Each series' record is small: its window, verdict and clean start, each source with
# the interval it covered, its findings, those files with their sha256, and the state its next run
# reads. A series whose issue could not take the files gets no record of the run and is UNKNOWN.
#
# It prints `SKIP` (a listener on another bus), `SOURCE` (each source with the interval it
# covered), `REPORT`, `USE`, `RELEASE` (a process behind a release), `UNKNOWN` per finding, the
# Jobs' creation and deletion, then each series' verdict, `ROLE: <verdict>` and
# `SESSION: <verdict>`: CLEAN (seven clean days), NOT YET (clean so far), USE or UNKNOWN; and it
# exits 1 for any USE, 3 for any UNKNOWN, 0 when both read CLEAN and 4 otherwise. A record that
# could not be written makes its series UNKNOWN, naming the document. A usage error exits 2 and
# reads nothing.
#
# It needs bash, kubectl (as the gate's operator needs it: list pods, Deployments and StatefulSets
# in every namespace, read the listener Deployment, and create, read, read the logs of and delete
# Jobs in envoy, which runs them as the legacy-cutover ServiceAccount), gh (read access to the
# deployment repository and cybermonklabs/legion), python3 with PyYAML, jq, curl, base64, date,
# sha256sum, split, dispatch (read and write of the two documents, and upload of new files on
# their issues) and, for Cloud Logging, gcloud signed in as an account that may read the cluster's
# container logs and the VM listeners' (gce_instance) logs.
set -euo pipefail

usage() {
  [ -z "${1:-}" ] || echo "listener-retirement-reader.sh: $1" >&2
  echo "usage: listener-retirement-reader.sh --context <kube-context> --deployment <owner/repo> --measurement-release <commit> [--caller-release <commit>]... --role-issue <KEY> --role-document <name> --session-issue <KEY> --session-document <name> --hub-statefulset <name> [--hub-server <name>]... [--logging-project <project> --logging-cluster <cluster>] [--vm-listener <instance>=<url>]... [--insecure] [--bus-alias <nats-urls>]... [--since <RFC 3339>]" >&2
  echo "  <commit> is a full commit id of cybermonklabs/legion: the release that logs INFRA-8588's counts (--measurement-release), and each release a caller of the series must run (--caller-release)" >&2
  echo "  <KEY> and <name> name each series' document: production, INFRA-8593 and INFRA-8597 with listener-retirement-series.md; a test, INFRA-8590 with test-role-series.md and test-session-series.md" >&2
  echo "  --hub-statefulset names the hub's StatefulSet in envoy, each of whose servers must answer the census; --hub-server a server outside it" >&2
  echo "  <project> and <cluster> are where Cloud Logging keeps the listeners' container logs, the VM listeners' among them; without them the reader reads the running pods' logs with kubectl" >&2
  echo "  <instance>=<url> names a VM listener: its ENVOY_INSTANCE_ID (its host name when unset) and its https://host[:port]; a daily run covers it only with --logging-project, and without it only a run every minute does" >&2
  echo "  <RFC 3339> is where a series with no record yet starts (default: an hour before now)" >&2
  exit 2
}

context=""
deployment=""
measurement=""
role_issue=""
role_document=""
session_issue=""
session_document=""
hub_statefulset=""
logging_project=""
logging_cluster=""
insecure=0
since=""
callers=()
hub_servers=()
vm_listeners=()
aliases=()
while [ "$#" -gt 0 ]; do
  case "$1" in
    --context) [ "$#" -ge 2 ] || usage "--context takes a value"; context=$2; shift 2 ;;
    --deployment) [ "$#" -ge 2 ] || usage "--deployment takes a value"; deployment=$2; shift 2 ;;
    --measurement-release) [ "$#" -ge 2 ] || usage "--measurement-release takes a value"; measurement=$2; shift 2 ;;
    --caller-release) [ "$#" -ge 2 ] || usage "--caller-release takes a value"; callers+=("$2"); shift 2 ;;
    --role-issue) [ "$#" -ge 2 ] || usage "--role-issue takes a value"; role_issue=$2; shift 2 ;;
    --role-document) [ "$#" -ge 2 ] || usage "--role-document takes a value"; role_document=$2; shift 2 ;;
    --session-issue) [ "$#" -ge 2 ] || usage "--session-issue takes a value"; session_issue=$2; shift 2 ;;
    --session-document) [ "$#" -ge 2 ] || usage "--session-document takes a value"; session_document=$2; shift 2 ;;
    --hub-statefulset) [ "$#" -ge 2 ] || usage "--hub-statefulset takes a value"; hub_statefulset=$2; shift 2 ;;
    --hub-server) [ "$#" -ge 2 ] || usage "--hub-server takes a value"; hub_servers+=("$2"); shift 2 ;;
    --logging-project) [ "$#" -ge 2 ] || usage "--logging-project takes a value"; logging_project=$2; shift 2 ;;
    --logging-cluster) [ "$#" -ge 2 ] || usage "--logging-cluster takes a value"; logging_cluster=$2; shift 2 ;;
    --vm-listener) [ "$#" -ge 2 ] || usage "--vm-listener takes a value"; vm_listeners+=("$2"); shift 2 ;;
    --bus-alias) [ "$#" -ge 2 ] || usage "--bus-alias takes a value"; aliases+=("$2"); shift 2 ;;
    --insecure) insecure=1; shift ;;
    --since) [ "$#" -ge 2 ] || usage "--since takes a value"; since=$2; shift 2 ;;
    *) usage "unknown argument $1" ;;
  esac
done
[ -n "$context" ] || usage "--context <kube-context> is required: the reader reads no cluster it was not named"
[ -n "$deployment" ] || usage "--deployment <owner/repo> is required: the deployment repository declares the listeners the inventory holds"
[[ $deployment =~ ^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$ ]] || usage "--deployment $deployment is not <owner>/<repo>"
[ -n "$measurement" ] || usage "--measurement-release <commit> is required: no interval is clean before the release that measures it"
for commit in "$measurement" ${callers[@]+"${callers[@]}"}; do
  [[ $commit =~ ^[0-9a-f]{40}$ ]] || usage "$commit is not a full commit id (40 lowercase hex digits): GitHub's compare resolves any ref, so a branch would compare as wherever it points now"
done
for key in "$role_issue" "$session_issue"; do
  [[ $key =~ ^[A-Z][A-Z0-9]*-[0-9]+$ ]] || usage "--role-issue and --session-issue each take an issue key (KEY-<n>), not '$key'"
done
for name in "$role_document" "$session_document"; do
  [[ $name =~ ^[A-Za-z0-9][A-Za-z0-9._-]*\.md$ ]] || usage "--role-document and --session-document each take a document name ending .md, not '$name'"
done
[ "$role_issue/$role_document" != "$session_issue/$session_document" ] || usage "the role and the session series are two records: give each its own document"
[ -n "$hub_statefulset" ] || [ "${#hub_servers[@]}" -gt 0 ] || usage "--hub-statefulset <name> is required: a census no server answered cannot be told from a whole one"
[ -z "$hub_statefulset" ] || [[ $hub_statefulset =~ ^[a-z0-9]([-a-z0-9]*[a-z0-9])?$ ]] || usage "--hub-statefulset $hub_statefulset is not a Kubernetes object name"
for server in ${hub_servers[@]+"${hub_servers[@]}"}; do
  [[ $server =~ ^[A-Za-z0-9._-]+$ ]] || usage "--hub-server $server is not a NATS server name"
done
if [ -n "$logging_project$logging_cluster" ] && { [ -z "$logging_project" ] || [ -z "$logging_cluster" ]; }; then
  usage "--logging-project and --logging-cluster are given together: Cloud Logging keeps the logs of every cluster of a project"
fi
[ -z "$logging_project" ] || [[ $logging_project =~ ^[a-z][a-z0-9-]{4,28}[a-z0-9]$ ]] || usage "--logging-project $logging_project is not a Google Cloud project id"
[ -z "$logging_cluster" ] || [[ $logging_cluster =~ ^[a-z]([-a-z0-9]*[a-z0-9])?$ ]] || usage "--logging-cluster $logging_cluster is not a cluster name"
for entry in ${vm_listeners[@]+"${vm_listeners[@]}"}; do
  [[ $entry =~ ^[A-Za-z0-9._-]+=https?://[A-Za-z0-9.-]+(:[0-9]+)?/?$ ]] || usage "--vm-listener $entry is not <instance>=https://host[:port]"
  [[ $entry =~ =https:// ]] || [ "$insecure" = 1 ] ||
    usage "--vm-listener $entry is plain http: anyone on the way could read or change the counts; give its https URL, or --insecure to take it as it is"
done
for alias in ${aliases[@]+"${aliases[@]}"}; do
  [[ $alias =~ ^[a-z][a-z0-9+.-]*://[A-Za-z0-9.-]+(:[0-9]+)?(,[a-z][a-z0-9+.-]*://[A-Za-z0-9.-]+(:[0-9]+)?)*$ ]] ||
    usage "--bus-alias $alias is not a NATS_URLS: one or more scheme://host[:port], comma-separated"
done
since_at=""
if [ -n "$since" ]; then
  since_at=$(date -u -d "$since" +%s 2>/dev/null) && [[ $since =~ ^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9:.]+(Z|[+-][0-9]{2}:[0-9]{2})$ ]] ||
    usage "--since $since is not an RFC 3339 time"
fi
for tool in kubectl gh jq curl base64 date sha256sum split dispatch python3; do
  command -v "$tool" >/dev/null 2>&1 || usage "$tool is required and is not on PATH"
done
[ -z "$logging_project" ] || command -v gcloud >/dev/null 2>&1 || usage "gcloud is required with --logging-project and is not on PATH"

here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
readonly here context deployment measurement role_issue role_document session_issue session_document
readonly hub_statefulset logging_project logging_cluster insecure since_at
readonly judge="$here/lib/listener-retirement-judge.jq"
readonly manifest="$here/lib/listener-retirement-surfaces.json"
readonly census_script="$here/lib/legacy-subjects-gate-census.sh"
readonly scan_script="$here/lib/listener-retirement-scan.sh"
# How long a log line may take to reach the reader: the window ends this long before now, so a
# process's newest line is read before its absence counts (legacy-subjects-gate-judge.jq's
# log_line_bound).
readonly lag_bound=180
# How far before a window the lines are read, so each process's line before the window is the one
# its first line in it counts from.
readonly lookback=600
# Cloud Logging's lines read at most in one run; a read that fills it is cut short.
readonly log_limit=200000

work=$(mktemp -d)
readonly work
# stack_pin's count of what it could not read, which the judge reads from its lines.
unknown=0

# shellcheck source=lib/daemon-release-gate-read-stacks.sh
source "$here/lib/daemon-release-gate-read-stacks.sh"
# shellcheck source=lib/daemon-release-gate-read-vm-hub.sh
source "$here/lib/daemon-release-gate-read-vm-hub.sh"
# shellcheck source=lib/legacy-subjects-gate-discovery.sh
source "$here/lib/legacy-subjects-gate-discovery.sh"

# cleanup deletes each Job the reader made when it stops before their deletion ran, and ends the
# python3 reader.
# shellcheck disable=SC2329 # cleanup runs through the EXIT trap below
cleanup() {
  local name
  for name in ${jobs_made[@]+"${jobs_made[@]}"}; do
    delete_job "$name" >&2 || true
  done
  gate_reader_stop
  rm -rf "$work"
}
trap cleanup EXIT

owner=$(id -un 2>/dev/null || echo unknown)
owner=$(printf '%s' "$owner" | tr -c 'A-Za-z0-9._-' '-' | cut -c1-63)
owner=${owner%-}
owner=${owner:-unknown}
readonly owner

now=$(date -u +%s)
until_at=$((now - lag_bound))

# --- each series' previous record, read back from its document ----------------------------------
# read_series <series> <issue> <document> writes $work/<series>.json: whether the document was
# found, its text and the token an upload over it names, and the last record in it.
read_series() {
  local series=$1 issue=$2 document=$3
  if dispatch doc-read --issue "$issue" --artifact "$document" >"$work/$series.doc" 2>"$work/$series.doc.err"; then
    jq -Rs '
      (try ([match("\n\nDocument token: (sha256:[0-9a-f]{64})\n"; "g")] | last) catch null) as $m
      | if $m == null then {read: "failed", error: "its read named no document token"}
        else .[:$m.offset] as $text
          | ([$text | splits("\n```json\n")][1:] | map(split("\n```")[0] | try fromjson catch null)
             | map(select(type == "object" and .record == "listener-retirement-series"))) as $records
          | {read: "found", token: $m.captures[0].string, text: $text, previous: ($records | last)}
          | if .previous == null then .read = "failed" | .error = "it holds no record this reader wrote" else . end
        end' "$work/$series.doc" >"$work/$series.json"
  elif grep -q '^document ".*" not found' "$work/$series.doc" "$work/$series.doc.err"; then
    jq -n '{read: "absent", text: null, token: null, previous: null}' >"$work/$series.json"
  else
    jq -n --arg error "$(first_line "$work/$series.doc.err")" '{read: "failed", error: "dispatch doc-read: \($error)", text: null, token: null, previous: null}' >"$work/$series.json"
  fi
}
read_series role "$role_issue" "$role_document"
read_series session "$session_issue" "$session_document"
# A series' window starts where its previous record ended, or at --since (an hour before now when
# not given) for a series with none.
default_from=${since_at:-$((now - 3600))}
role_from=$(jq -r --argjson d "$default_from" '.previous.run.until // $d' "$work/role.json")
session_from=$(jq -r --argjson d "$default_from" '.previous.run.until // $d' "$work/session.json")
read_from=$(( (role_from < session_from ? role_from : session_from) - lookback ))

# --- the inventory: the cluster ------------------------------------------------------------------
deployment_error=""
if ! kc -n "$job_namespace" get deployment "$listener_deployment" -o json >"$work/deployment.json" 2>"$work/deployment.err"; then
  deployment_error="the listener Deployment $job_namespace/$listener_deployment could not be read, so the bus is not known: $(first_line "$work/deployment.err")"
  echo '{}' >"$work/identity.json"
else
  listener_identity "$work/deployment.json" "" >"$work/identity.json"
fi
bus_urls=$(jq -r '.urls // ""' "$work/identity.json")
bus_aliases='[]'
[ -z "${aliases[0]+set}" ] || bus_aliases=$(jq -cn '$ARGS.positional' --args ${aliases[@]+"${aliases[@]}"})

list_error=""
echo '{"bus":[],"other":[]}' >"$work/listener-sets.json"
echo '[]' >"$work/controllers.json"
echo '[]' >"$work/running.json"
: >"$work/hub-servers"
if kc get pods,deployments,statefulsets --all-namespaces -o json >"$work/list.json" 2>"$work/list.err"; then
  jq '{items: [.items[] | select(.kind == "Pod")]}' "$work/list.json" >"$work/pods.json"
  listener_sets "$work/pods.json" "$bus_urls" "$bus_aliases" >"$work/listener-sets.json"
  # Each running listener container on the bus, by the instance its process names itself by (the
  # pod's name, as the host name is, unless ENVOY_INSTANCE_ID sets another) and when its
  # container started; and each Deployment and StatefulSet whose pods run one, with how many it
  # wants and how many of its pods run one.
  jq -c --slurpfile sets "$work/listener-sets.json" --arg urls "$bus_urls" --argjson aliases "$bus_aliases" "$listener_container"'
    [$sets[0].bus[] | select(.running)] as $bus
    | [.items[] | select(.kind == "Pod") | . as $p | $p.spec.containers[] | . as $c
        | select(any($bus[]; .ns == $p.metadata.namespace and .pod == $p.metadata.name and .container == $c.name))
        | {ns: $p.metadata.namespace, pod: $p.metadata.name, container: $c.name, labels: ($p.metadata.labels // {}),
           instance: ([$c.env[]? | select(.name == "ENVOY_INSTANCE_ID") | .value | strings] | first // $p.metadata.name),
           started: ([$p.status.containerStatuses[]? | select(.name == $c.name) | .state.running.startedAt | strings] | first // null
             | if . == null then null else fromdateiso8601 end)}] as $running
    | {running: ($running | map(del(.labels))),
       controllers: [.items[] | select(.kind == "Deployment" or .kind == "StatefulSet") | . as $o
         | [$o.spec.template.spec.containers[] | listener_container
             | select(([.env[]? | select(.name == "NATS_URLS") | .value] | first) as $u | $urls == "" or $u == $urls or ($aliases | index($u)) != null)] as $listeners
         | select(($listeners | length) > 0)
         | ($o.spec.selector.matchLabels // {}) as $selector
         | {ns: $o.metadata.namespace, kind: $o.kind, name: $o.metadata.name, replicas: ($o.spec.replicas // 1), image: $listeners[0].image,
            running: ([$running[] | select(.ns == $o.metadata.namespace and (.labels | contains($selector)))] | length)}]}' \
    "$work/list.json" >"$work/inventory.json"
  jq '.running' "$work/inventory.json" >"$work/running.json"
  jq '.controllers' "$work/inventory.json" >"$work/controllers.json"
  if [ -n "$hub_statefulset" ]; then
    jq -r --arg name "$hub_statefulset" --arg ns "$job_namespace" '
      [.items[] | select(.kind == "StatefulSet" and .metadata.name == $name and .metadata.namespace == $ns)] | first
      | if . == null then error("absent") else . end
      | (.spec.replicas // 1) as $want
      | if (.status.replicas // -1) != $want or (.status.currentRevision // "") != (.status.updateRevision // "") then error("changing")
        else range(0; $want) as $i | "\($name)-\($i)" end' "$work/list.json" >"$work/hub-servers" 2>/dev/null || {
      : >"$work/hub-servers"
      list_error="the StatefulSet $job_namespace/$hub_statefulset is no settled set of hub servers (it is absent, or its replicas or revisions differ between its spec and its status)"
    }
  fi
else
  list_error="the cluster's pods, Deployments and StatefulSets could not be listed: $(first_line "$work/list.err")"
fi
for server in ${hub_servers[@]+"${hub_servers[@]}"}; do
  echo "$server" >>"$work/hub-servers"
done

# --- the inventory: the deployment repository ---------------------------------------------------
# The stacks that pin a listener, by the same reads daemon-release-gate.sh --listeners makes, with
# no image read: each pin is held to the cluster's controllers by the image they run.
gate_reader_start || :
: >"$work/pins.jsonl"
declared_pin() {
  local key=$1 stack=$2 setting=$3 kind=$4
  if stack_pin "$key" "$stack" "$setting"; then
    jq -cn --arg key "$key" --arg stack "$stack" --arg setting "$setting" --arg pin "$pin" --arg kind "$kind" \
      '{key: $key, stack: $stack, setting: $setting, pin: $pin, kind: $kind}' >>"$work/pins.jsonl"
    printf 'DECLARED: %s: %s/Pulumi.prod.yaml %s pins %s\n' "$key" "$stack" "$setting" "$pin"
  fi
}
vm_declared=null
{
  if vm_hub; then
    if [ "$hub" = yes ]; then
      vm_declared='"yes"'
      printf 'VM HUB: %s at %s %s\n' "$hub_use" "$hub_head" "$hub_how"
      declared_pin envoy envoy listenerImage vm
    else
      vm_declared='"no"'
      printf 'NO VM HUB: envoy/ at %s declares no gcp:NatsHub\n' "$hub_head"
    fi
  fi
  declared_pin envoy-cluster envoy-cluster envoyImage cluster
  declared_pin dispatch dispatch listenerImage cluster
} >"$work/declared.out" 2>"$work/declared.err"

# --- the inventory: the VM listeners ------------------------------------------------------------
: >"$work/vms.jsonl"
for entry in ${vm_listeners[@]+"${vm_listeners[@]}"}; do
  instance=${entry%%=*}
  url=${entry#*=}
  url=${url%/}
  read_at=$(date -u +%s)
  if status=$(curl -sS --max-time 15 -o "$work/metrics" -w '%{http_code}' "$url/metrics" 2>"$work/metrics.err") && [ "$status" = 200 ]; then
    jq -cn --arg instance "$instance" --arg url "$url" --argjson at "$read_at" --rawfile text "$work/metrics" \
      '{instance: $instance, url: $url, read: {ok: true, at: $at, text: $text}}' >>"$work/vms.jsonl"
  else
    jq -cn --arg instance "$instance" --arg url "$url" --argjson at "$read_at" --arg error "${status:+HTTP $status }$(first_line "$work/metrics.err")" \
      '{instance: $instance, url: $url, read: {ok: false, at: $at, error: "its /metrics could not be read: \($error)"}}' >>"$work/vms.jsonl"
  fi
done

# --- the NATS reads, in Jobs as the legacy-cutover user -----------------------------------------
# run_cutover <what> <script> <lines> runs <script> in a Job of its own and keeps its lines; it sets
# cutover_error to why its reads are not whole, or "".
census_name="listener-retirement-census-$(od -An -N8 -tx1 /dev/urandom | tr -d ' \n')"
run_cutover() {
  local what=$1 script=$2 lines=$3 name
  cutover_error=""
  : >"$lines"
  if [ -z "$bus_urls" ]; then
    cutover_error="the listener Deployment $job_namespace/$listener_deployment names no NATS_URLS to dial${deployment_error:+: $deployment_error}"
    return 0
  fi
  name="listener-retirement-$what-$(od -An -N4 -tx1 /dev/urandom | tr -d ' \n')"
  cutover_job_spec "$name" listener-retirement-reader "listener-retirement-reader-$what" "$what" "$script" \
    "$bus_urls" "$census_name" "listener-retirement-$what-work" >"$work/$what-job.json"
  run_job "$name" "$work/$what-job.json" "$work/$what.log" "$lines"
  cutover_error=$run_error
  [ -n "$cutover_error" ] || [ "$(tail -n 1 "$lines" | jq -r .leg 2>/dev/null)" = end ] ||
    cutover_error="the $what Job's log ends before its last read, so what it read is not whole"
}
run_cutover census "$census_script" "$work/census-lines.jsonl"
census_error=$cutover_error
run_cutover scan "$scan_script" "$work/scan-lines.jsonl"
scan_error=$cutover_error

# --- the metrics: each process's lines ----------------------------------------------------------
# Each line as {instance, kind, at, metrics, i}, kind collector or role_counts, i its place in the
# order read, so two lines of one second keep the order they were written in.
collector_line=$(jq -r .lines.collector "$manifest")
role_line=$(jq -r .lines.role_counts "$manifest")
logs_error=""
logs_source=kubectl
: >"$work/entries.jsonl"
namespaces=$(jq -r '[.[].ns] | unique | join(" ")' "$work/running.json")
if [ -n "$logging_project" ]; then
  logs_source=cloud-logging
  filter="resource.type=\"k8s_container\" AND resource.labels.cluster_name=\"$logging_cluster\""
  if [ -n "$namespaces" ]; then
    filter+=" AND resource.labels.namespace_name=($(printf '"%s" OR ' $namespaces | sed 's/ OR $//'))"
  fi
  # A VM listener's container logs to Cloud Logging as a gce_instance line, named by its instance.
  if [ -n "${vm_listeners[0]+set}" ]; then
    filter="($filter) OR (resource.type=\"gce_instance\" AND jsonPayload.instance=($(printf '"%s" OR ' "${vm_listeners[@]%%=*}" | sed 's/ OR $//')))"
  fi
  filter="($filter) AND (jsonPayload.msg=\"$collector_line\" OR jsonPayload.msg=\"$role_line\")"
  filter+=" AND timestamp>=\"$(date -u -d "@$read_from" +%Y-%m-%dT%H:%M:%SZ)\" AND timestamp<=\"$(date -u -d "@$now" +%Y-%m-%dT%H:%M:%SZ)\""
  if gcloud logging read "$filter" --project="$logging_project" --order=asc --limit="$log_limit" --format=json >"$work/logging.json" 2>"$work/logging.err"; then
    if [ "$(jq length "$work/logging.json")" -ge "$log_limit" ]; then
      logs_error="Cloud Logging answered $log_limit lines, the most one read takes, so the window's lines are cut short"
    fi
    jq -c --arg collector "$collector_line" '
      to_entries[] | .key as $i | .value
      | {instance: (.jsonPayload.instance // .resource.labels.pod_name), kind: (if .jsonPayload.msg == $collector then "collector" else "role_counts" end),
         at: (.jsonPayload.at | numbers), metrics: (.jsonPayload.metrics | strings), final: (.jsonPayload.final == true), i: $i}
      | select(.at != null and .metrics != null)' "$work/logging.json" >"$work/entries.jsonl" || logs_error="Cloud Logging's answer is no list of log entries"
  else
    logs_error="gcloud logging read failed: $(first_line "$work/logging.err")"
  fi
else
  # Without Cloud Logging, each running listener pod's container log, and its previous container's
  # when it restarted, which kubectl keeps.
  index=0
  while IFS=$'\t' read -r ns pod container restarts instance; do
    for previous in "" --previous; do
      [ -z "$previous" ] || [ "${restarts:-0}" -gt 0 ] || continue
      if kc -n "$ns" logs "$pod" -c "$container" $previous --since-time="$(date -u -d "@$read_from" +%Y-%m-%dT%H:%M:%SZ)" >"$work/log" 2>"$work/log.err" </dev/null; then
        jq -R -c --arg instance "$instance" --arg collector "$collector_line" --arg role "$role_line" --argjson base "$index" '
          fromjson? | select(type == "object" and (.msg == $collector or .msg == $role))
          | {instance: (.instance // $instance), kind: (if .msg == $collector then "collector" else "role_counts" end),
             at: (.at | numbers), metrics: (.metrics | strings), final: (.final == true), i: $base}
          | select(.at != null and .metrics != null)' "$work/log" >>"$work/entries.jsonl"
      else
        logs_error="the log of $ns/$pod${previous:+ (its previous container)} could not be read: $(first_line "$work/log.err")"
      fi
      index=$((index + 1))
    done
  done < <(jq -r --slurpfile sets "$work/listener-sets.json" '.[] | . as $r
      | [$r.ns, $r.pod, $r.container, ([$sets[0].bus[] | select(.ns == $r.ns and .pod == $r.pod and .container == $r.container) | .restarts // 0] | first // 0 | tostring), $r.instance]
      | @tsv' "$work/running.json")
fi

# --- each build, held to the releases ----------------------------------------------------------
# The build each listener connection of the census names, and each earlier run's for a process now
# gone, compared with the measurement release and each caller release.
jq -r -L "$here/lib" -s 'include "legacy-subjects-gate-forms";
  [.[] | select(.leg == "census") | .out | split("\n")[] | select(length > 0) | try fromjson catch empty
    | .data.connections[]? | .name | build_token | strings] | unique[]' "$work/census-lines.jsonl" >"$work/builds" 2>/dev/null || : >"$work/builds"
jq -r '.previous.state.builds // {} | .[] | strings' "$work/role.json" "$work/session.json" >>"$work/builds"
: >"$work/build-verdicts.jsonl"
while IFS= read -r build; do
  [ -n "$build" ] || continue
  case "$build" in legion@*) ;; *) continue ;; esac
  commit=${build#legion@}
  : >"$work/releases.jsonl"
  for release in "measurement:$measurement" ${callers[@]+"${callers[@]/#/caller:}"}; do
    kind=${release%%:*}
    base=${release#*:}
    if gh api "repos/cybermonklabs/legion/compare/$base...$commit" --jq '{status, behind_by}' >"$work/compare" 2>"$work/compare.err"; then
      jq -c -s --arg kind "$kind" --arg base "$base" --arg commit "$commit" '
        (if length == 1 then .[0] else {} end) as $c
        | {release: $base, kind: $kind}
        + if ($c.status == "ahead" or $c.status == "identical") and $c.behind_by == 0 then {verdict: "at", detail: "\($c.status) of the \($kind) release \($base)"}
          elif $c.status == "behind" or $c.status == "diverged" then {verdict: "behind", detail: "\($c.status) \(if $c.status == "behind" then "" else "from " end)the \($kind) release \($base) (behind by \($c.behind_by))"}
          else {verdict: "unknown", detail: "which GitHub compared with the \($kind) release \($base) as \($c.status // "nothing")"} end' \
        "$work/compare" >>"$work/releases.jsonl" 2>/dev/null ||
        jq -cn --arg kind "$kind" --arg base "$base" '{release: $base, kind: $kind, verdict: "unknown", detail: "whose comparison with the \($kind) release \($base) GitHub answered with no status"}' >>"$work/releases.jsonl"
    else
      jq -cn --arg kind "$kind" --arg base "$base" --arg error "$(first_line "$work/compare.err")" \
        '{release: $base, kind: $kind, verdict: "unknown", detail: "which GitHub could not compare with the \($kind) release \($base): \($error)"}' >>"$work/releases.jsonl"
    fi
  done
  jq -cn --arg build "$build" --slurpfile releases "$work/releases.jsonl" '{key: $build, value: {releases: $releases}}' >>"$work/build-verdicts.jsonl"
done < <(sort -u "$work/builds")

# --- the judgement ------------------------------------------------------------------------------
jq -n \
  --argjson now "$now" --argjson until "$until_at" \
  --argjson role_from "$role_from" --argjson session_from "$session_from" \
  --slurpfile role "$work/role.json" --slurpfile session "$work/session.json" \
  --slurpfile manifest "$manifest" \
  --arg deployment_error "$deployment_error" --arg list_error "$list_error" \
  --slurpfile sets "$work/listener-sets.json" --slurpfile running "$work/running.json" \
  --slurpfile controllers "$work/controllers.json" --rawfile hub "$work/hub-servers" \
  --rawfile declared "$work/declared.out" --slurpfile pins "$work/pins.jsonl" --argjson vm_hub "$vm_declared" \
  --slurpfile vms "$work/vms.jsonl" \
  --arg census_error "$census_error" --slurpfile census "$work/census-lines.jsonl" --arg census_name "$census_name" \
  --arg scan_error "$scan_error" --slurpfile scan "$work/scan-lines.jsonl" \
  --arg logs_source "$logs_source" --arg logs_error "$logs_error" --slurpfile entries "$work/entries.jsonl" --argjson read_from "$read_from" \
  --slurpfile builds "$work/build-verdicts.jsonl" \
  --arg measurement "$measurement" --arg callers "$(printf '%s\n' ${callers[@]+"${callers[@]}"})" '
  def nullable: if . == "" then null else . end;
  def lines: split("\n") | map(select(length > 0));
  def window($w; $from): {from: $from, read: $w.read, error: ($w.error // null), previous: $w.previous};
  {now: $now, until: $until,
   windows: {role: window($role[0]; $role_from), session: window($session[0]; $session_from)},
   releases: {measurement: $measurement, callers: ($callers | lines)},
   manifest: $manifest[0],
   kube: {deployment_error: ($deployment_error | nullable), list_error: ($list_error | nullable),
     running: $running[0], controllers: $controllers[0], other: $sets[0].other, hub: {servers: ($hub | lines | unique)}},
   declared: {lines: ($declared | lines), pins: $pins, vm_hub: $vm_hub},
   vms: $vms,
   census: {error: ($census_error | nullable), lines: $census, name: $census_name},
   scan: {error: ($scan_error | nullable), lines: $scan},
   logs: {source: $logs_source, error: ($logs_error | nullable), read: {from: $read_from, to: $now}, entries: $entries},
   builds: ($builds | from_entries)}' >"$work/input.json"

if ! jq -L "$here/lib" -f "$judge" "$work/input.json" >"$work/judgement.json" 2>"$work/judge.err"; then
  echo "UNKNOWN: the judgement could not read what the reader read: $(first_line "$work/judge.err")"
  echo "ROLE: UNKNOWN"
  echo "SESSION: UNKNOWN"
  exit 3
fi
cat "$work/declared.out"
jq -r '.lines[]' "$work/judgement.json"

# --- the evidence: the run, whole, on each series' issue ---------------------------------------
# As JSON Lines in ASCII: the first line the run's complete output, every connection the census
# read and the input the judgement read (the route manifest among it) without its log lines, then
# each log line in the order read. It is uploaded as new files, in parts of at most part_bound bytes
# cut between lines (Dispatch keeps a file of at most 25 MiB), under names no earlier run used and
# never over a file (no --force), once on each issue that holds a series' document.
readonly part_bound=$((24 * 1024 * 1024))
jq -a -c --rawfile declared "$work/declared.out" --slurpfile judgement "$work/judgement.json" '
  {evidence: "listener-retirement-run", version: 1, entries: (.logs.entries | length),
   output: (($declared | split("\n") | map(select(length > 0))) + $judgement[0].lines + [$judgement[0].verdicts.role, $judgement[0].verdicts.session]),
   census: $judgement[0].series.session.census,
   input: (.logs.entries = [])}, .logs.entries[]' "$work/input.json" >"$work/evidence.jsonl"
mkdir "$work/parts"
split -C "$part_bound" -d -a 3 "$work/evidence.jsonl" "$work/parts/part-"
parts=("$work"/parts/part-*)
evidence_sha=$(sha256sum "$work/evidence.jsonl" | cut -d' ' -f1)
evidence_bytes=$(wc -c <"$work/evidence.jsonl")
evidence_stamp=$(date -u -d "@$until_at" +%Y%m%dT%H%M%SZ)
# upload_evidence <issue> writes $work/evidence-<issue>.json: the evidence's sha256 and size, each
# part uploaded to <issue> with its name, URI, sha256 and size, and the error that stopped them.
upload_evidence() {
  local issue=$1 part name k=0 error=""
  : >"$work/evidence-$issue.jsonl"
  for part in "${parts[@]}"; do
    k=$((k + 1))
    name="listener-retirement-run-$evidence_stamp-$k-of-${#parts[@]}.jsonl"
    if dispatch artifact --issue "$issue" --name "$name" --path "$part" \
        --summary "listener-retirement-reader.sh: the complete input and output of the run ending $(date -u -d "@$until_at" +%Y-%m-%dT%H:%M:%SZ), part $k of ${#parts[@]}" \
        >"$work/evidence.out" 2>&1; then
      jq -cn --arg name "$name" --arg uri "$(grep -o -m 1 'dispatch://[^ ;)]*' "$work/evidence.out" || true)" \
        --arg sha256 "$(sha256sum "$part" | cut -d' ' -f1)" --argjson bytes "$(wc -c <"$part")" \
        '{name: $name, uri: $uri, sha256: $sha256, bytes: $bytes}' >>"$work/evidence-$issue.jsonl"
    else
      cat "$work/evidence.out" >&2
      error="dispatch artifact --name $name: $(first_line "$work/evidence.out")"
      break
    fi
  done
  jq -n --arg sha256 "$evidence_sha" --argjson bytes "$evidence_bytes" --arg error "$error" \
    --slurpfile parts "$work/evidence-$issue.jsonl" \
    '{sha256: $sha256, bytes: $bytes, parts: $parts, error: (if $error == "" then null else $error end)}' >"$work/evidence-$issue.json"
}
upload_evidence "$role_issue"
[ "$session_issue" = "$role_issue" ] || upload_evidence "$session_issue"

# --- the records ---------------------------------------------------------------------------------
# write_series <series> <issue> <document> appends this run's record of the series to its document,
# small, since the document holds every run of the series and Dispatch keeps at most 1 MiB of it:
# the window, the verdict and clean start, each source and the interval it covered, the series'
# findings, the files on <issue> that hold the run whole with their sha256, and the state its next
# run reads. A write that fails makes the series UNKNOWN.
write_failed=()
write_series() {
  local series=$1 issue=$2 document=$3 read token rc=0
  read=$(jq -r .read "$work/$series.json")
  token=$(jq -r '.token // ""' "$work/$series.json")
  jq -r -L "$here/lib" --arg series "$series" --slurpfile doc "$work/$series.json" --slurpfile evidence "$work/evidence-$issue.json" '
    include "legacy-subjects-gate-forms";
    .series[$series] as $s
    | $evidence[0] as $e
    | {record: "listener-retirement-series", version: 1, series: $series, run: {from: $s.from, until: $s.until},
       verdict: $s.verdict, clean_since: $s.clean_since,
       evidence: {sha256: $e.sha256, bytes: $e.bytes, parts: [$e.parts[] | {name, uri, sha256}]},
       state: $s.state} as $record
    | [$s.output[] | select(test("^(USE|UNKNOWN|RELEASE|REPORT): \($series): "))] as $findings
    | (if $doc[0].text == null then
        "# Listener retirement series: \($series)\n\nEach run of packages/envoy/scripts/listener-retirement-reader.sh appends its record of the \($series) series here: the window it judged, its verdict, each source with the interval it covered, its findings and the files on this issue that hold the run whole (its complete input, its complete output and the route manifest), each with its sha256. The JSON block of each run is what the next run reads back.\n"
       else $doc[0].text end)
      + "\n## Run ending \($s.until | todate): \($s.verdict)\n\n"
      + "- Window: \($s.from | todate) to \($s.until | todate)\n"
      + "- Verdict: \($s.verdict); clean since \($s.clean_since | todate)\n"
      + ([$s.sources[] | "- Source: \(.source): \(.covered[0] | todate) to \(.covered[1] // .covered[0] | if . == null then "never" else todate end): \(.detail | printable)\n"] | join(""))
      + "- Evidence: the run whole, sha256:\($e.sha256), \($e.bytes) bytes, in " + ([$e.parts[] | "\(.name) (sha256:\(.sha256))"] | join(", ")) + "\n"
      + (if ($findings | length) == 0 then "- Findings: none\n" else "- Findings:\n\n```text\n" + ($findings | join("\n")) + "\n```\n" end)
      + "\n```json\n\($record | tojson)\n```"
    | gsub(" +\n"; "\n")' "$work/judgement.json" >"$work/$series.md"
  if [ "$read" = absent ]; then
    dispatch artifact --issue "$issue" --name "$document" --summary "listener-retirement-reader.sh: the $series series' first record" \
      --content-file "$work/$series.md" >"$work/$series.write" 2>&1 || rc=$?
  elif [ -n "$token" ]; then
    dispatch artifact --issue "$issue" --name "$document" --force --precondition-json "{\"document\":\"$token\"}" \
      --summary "listener-retirement-reader.sh: a run of the $series series" --content-file "$work/$series.md" >"$work/$series.write" 2>&1 || rc=$?
  else
    printf 'the document could not be read back, so no upload can name the version it replaces\n' >"$work/$series.write"
    rc=1
  fi
  if [ "$rc" != 0 ]; then
    cat "$work/$series.write" >&2
  fi
  return "$rc"
}
# A series whose issue could not take the run whole gets no record of it: its next run judges the
# window again, from the record before.
for series in role session; do
  issue=${series}_issue
  document=${series}_document
  evidence_error=$(jq -r '.error // ""' "$work/evidence-${!issue}.json")
  if [ -n "$evidence_error" ]; then
    echo "UNKNOWN: $series: the run could not be stored whole on ${!issue}, so no record of it was written: $evidence_error"
    write_failed+=("$series")
  elif write_series "$series" "${!issue}" "${!document}"; then
    echo "RECORD: $series: appended to ${!issue}'s ${!document}"
  else
    echo "UNKNOWN: $series: the record could not be written to ${!issue}'s ${!document}: $(first_line "$work/$series.write")"
    write_failed+=("$series")
  fi
done

for series in role session; do
  verdict=$(jq -r --arg s "$series" '.series[$s].verdict' "$work/judgement.json")
  if [[ " ${write_failed[*]-} " == *" $series "* ]] && [ "$verdict" != USE ]; then
    echo "${series^^}: UNKNOWN: its record could not be written"
    verdict=UNKNOWN
  else
    jq -r --arg s "$series" '.verdicts[$s]' "$work/judgement.json"
  fi
  printf -v "${series}_verdict" '%s' "$verdict"
done
case "$role_verdict $session_verdict" in
  *USE*) exit 1 ;;
  *UNKNOWN*) exit 3 ;;
  "CLEAN CLEAN") exit 0 ;;
esac
exit 4
