# shellcheck shell=bash
# packages/envoy/scripts/lib/legacy-subjects-gate-discovery.sh
#
# What legacy-subjects-gate.sh and listener-retirement-reader.sh both read of a cluster, which each
# sources; it is not run on its own: the rule that finds the listener containers, the listener
# Deployment's identity and bus, the listeners on that bus, and the one-off Jobs that read NATS from
# inside the cluster, the legacy-cutover user's among them. It reads the sourcing script's context,
# work, owner and first_line, keeps the Jobs it made in jobs_made and job_state, and sets
# run_error.
# shellcheck disable=SC2154 # context, work and owner are the sourcing script's

# The legacy-cutover user's Jobs run as this ServiceAccount, mount its seed through this
# SecretProviderClass as this file, and take this inbox prefix, the only one its grant subscribes.
# The deployment declares all four for that user alone.
readonly cutover_account=legacy-cutover
readonly cutover_seed_class=legacy-cutover-nats-seed
readonly cutover_seed_file=nats-seed
readonly cutover_inbox=_INBOX_legacy_cutover
# The nats-box image the deployment pins for its own NATS Jobs (envoy-cluster/Pulumi.prod.yaml
# moveImage), by digest, so the Job runs the nats CLI the reads were measured with.
readonly nats_box="mirror.gcr.io/natsio/nats-box:0.19.0@sha256:00f10dd4156f28ece84bb3a52cf356ef220ebaa0494310caa90dec184d9e2b89"
readonly job_namespace=envoy
readonly listener_deployment=envoy-listener
readonly job_deadline=300

# listener_container selects the containers that run the listener: an image whose path ends
# legion/envoy, running the image's own entrypoint or a command of envoy-listener. The pods and the
# listener Deployment are read by the one rule.
readonly listener_container='def listener_container: select(.image | test("(^|/)legion/envoy([@:]|$)"))
  | select(.command // [] | length == 0 or (.[0] | split("/") | last) == "envoy-listener");'

# Each Job the script made, and what became of it: tried while its deletion runs, deleted once
# envoy is read back holding neither it nor a pod of it, or kept when it is not shown deleted.
jobs_made=()
declare -A job_state=()

kc() {
  kubectl --context "$context" --request-timeout=60s "$@"
}

# delete_job NAME deletes the Job NAME and its pod, once, and reads back that envoy holds neither,
# and prints the line saying which.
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

# run_job NAME SPEC LOG LINES creates the Job the file SPEC describes, named NAME, waits for it to
# end, keeps its log in LOG and its lines, read as the Job scripts print them, in LINES, and
# deletes it; it sets run_error to why the Job's reads are not whole, or "". A Job it could not
# create is never reported deleted.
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

# listener_identity DEPLOYMENT TOKEN_FILE prints what a Job that connects as the listener
# Deployment DEPLOYMENT (its JSON) takes of it: its listener containers' count, its
# ServiceAccount, its NATS_URLS (the bus a reading is about), and its NATS credential, the seed file
# NATS_NKEY_SEED_FILE names or, given TOKEN_FILE, that projected token, with the mount and the
# volume that hold it.
listener_identity() {
  jq -c --arg token "$2" "$listener_container"'
    .spec.template.spec as $s
    | [$s.containers[] | listener_container] as $listeners
    | ($listeners | first // {}) as $c
    | ([$c.env[]? | select(.name == "NATS_URLS") | .value // empty] | first // null) as $urls
    | (if $token != "" then $token else ([$c.env[]? | select(.name == "NATS_NKEY_SEED_FILE") | .value // empty] | first // null) end) as $file
    | (if $file == null then null else ([$c.volumeMounts[]? | . as $m | select($file | startswith(($m.mountPath | rtrimstr("/")) + "/"))] | first) end) as $mount
    | (if $mount == null then null else ([$s.volumes[]? | select(.name == $mount.name)] | first) end) as $volume
    | {listeners: ($listeners | length), sa: ($s.serviceAccountName // null), urls: $urls,
       credential: (if $token != "" then "token" else "seed" end), file: $file, mount: $mount, volume: $volume}' \
    "$1"
}

# listener_sets PODS BUS ALIASES prints every listener container of the pods PODS lists (kubectl's
# JSON of them), split by the bus it dials: bus, those whose NATS_URLS is BUS (every one when BUS
# is "") or one of the NATS_URLS the JSON array ALIASES names, and other, the rest. Each names its
# namespace, pod, uid, container, whether it runs, its state and restarts, the machine it runs as
# when the pod spec says so as a literal, where it takes the machine from otherwise, the names it
# lists more than once, and its NATS_URLS.
listener_sets() {
  jq -c --arg urls "$2" --argjson aliases "$3" "$listener_container"'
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
    "$1"
}

# cutover_job_spec NAME APP CREATED_BY CONTAINER SCRIPT URL CONNECTION WORK prints the Job, named
# NAME and labelled app.kubernetes.io/name APP and created-by CREATED_BY, that runs the file SCRIPT
# in the nats-box image as the legacy-cutover user alone: its ServiceAccount, its seed mounted and
# nothing of the listener's, dialling URL under the connection name CONNECTION, a scratch volume
# WORK in memory, as nobody with every capability dropped and no Kubernetes API token mounted.
# SCRIPT reads the seed from CENSUS_NKEY, the connection name from CENSUS_NAME and the inbox prefix
# from CENSUS_INBOX_PREFIX.
cutover_job_spec() {
  jq -n --arg name "$1" --arg app "$2" --arg created_by "$3" --arg container "$4" --rawfile script "$5" \
    --arg url "$6" --arg census_name "$7" --arg work_volume "$8" --arg namespace "$job_namespace" --arg owner "$owner" \
    --arg image "$nats_box" --argjson deadline "$job_deadline" --arg account "$cutover_account" \
    --arg class "$cutover_seed_class" --arg file "$cutover_seed_file" --arg inbox "$cutover_inbox" '
    {"app.kubernetes.io/name": $app, "created-by": $created_by, owner: $owner} as $labels
    | {apiVersion: "batch/v1", kind: "Job",
       metadata: {name: $name, namespace: $namespace, labels: $labels},
       spec: {backoffLimit: 0, activeDeadlineSeconds: $deadline, ttlSecondsAfterFinished: 600,
         template: {metadata: {labels: $labels}, spec: {
           serviceAccountName: $account, automountServiceAccountToken: false, restartPolicy: "Never",
           securityContext: {runAsNonRoot: true, runAsUser: 65534, runAsGroup: 65534, fsGroup: 65534,
             seccompProfile: {type: "RuntimeDefault"}},
           containers: [{name: $container, image: $image, command: ["sh", "-c", $script],
             env: [{name: "NATS_URL", value: $url}, {name: "CENSUS_NKEY", value: "/var/run/secrets/legacy-cutover/\($file)"},
                   {name: "CENSUS_NAME", value: $census_name}, {name: "CENSUS_INBOX_PREFIX", value: $inbox},
                   {name: "WORK_DIR", value: "/work"}],
             volumeMounts: [{name: "legacy-cutover-seed", mountPath: "/var/run/secrets/legacy-cutover", readOnly: true},
               {name: $work_volume, mountPath: "/work"}],
             resources: {requests: {cpu: "250m", memory: "256Mi"}, limits: {cpu: "250m", memory: "256Mi"}},
             securityContext: {allowPrivilegeEscalation: false, capabilities: {drop: ["ALL"]}}}],
           volumes: [{name: "legacy-cutover-seed", csi: {driver: "secrets-store-gke.csi.k8s.io", readOnly: true, volumeAttributes: {secretProviderClass: $class}}},
             {name: $work_volume, emptyDir: {medium: "Memory", sizeLimit: "16Mi"}}]}}}}'
}
