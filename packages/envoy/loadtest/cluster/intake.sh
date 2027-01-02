#!/usr/bin/env bash
# intake.sh: a load run for the webhook intake (receiver, Pub/Sub, listener) beside other runs in one namespace.
#
# usage: intake.sh COMMAND --namespace NS --prefix PREFIX [options]
#
# It makes a hub of three NATS servers, the listener, the receivers and one pod that sends, reads and
# judges. There is no Dispatch and no Postgres: loadgen intake-verifier answers the listener's
# questions, and the events, the pull requests and the CI records are made up.
#
# Every object is named PREFIX-<name> and carries the run's id in the label dispatch-loadtest/run. up
# refuses to start where one of those names is taken, and each later command acts only on objects
# that carry both. up also refuses a PREFIX that starts with dispatch-scratch-: a cluster policy
# refuses exec into such pods. up and each command that sends a load refuse to start while a pod
# outside the run uses the listener's service account, because it could take the run's events.
# Results lie in ${LOADTEST_INTAKE_ROOT:-$TMPDIR/dispatch-loadtest-intake}/NS.PREFIX.
#
# operator    makes the Job PREFIX-operator, a pod that waits and from which the other commands can run, and
#             prints the line that starts a step there apart from the connection. Make it before up.
#     --image IMAGE       the loadtest image, by digest; it holds this script
#     --hours N           the pod and the files in it end after that time
#     --google-address IP   --region REGION       as for up
#
# up          makes the run, fills the CI store and says how many records the hub counts.
#   required:
#     --listener-image, --receiver-image, --loadgen-image IMAGE   each by digest
#     --queue-ci, --queue-other, --queue-failed ADDRESS           topics, pubsub://example-project/example-topic
#     --read-ci, --read-other ADDRESS                             the subscriptions of the two work topics
#     --region REGION                                             ENVOY_INTAKE_PUBSUB_REGION
#     --receiver-account, --listener-account NAME                 Kubernetes service accounts
#     --google-address IP                                         where the pods reach pubsub.googleapis.com
#   optional:
#     --storage-class premium-rwo   --hub-claim 200Gi   --hub-cpu 5         --hub-memory 32Gi
#     --listener-cpu 4              --listener-memory 4Gi
#     --receiver-cpu 1              --receiver-memory 1Gi                   --receiver-replicas 2
#     --loadgen-cpu 8               --loadgen-memory 16Gi
#     --in-hand-ci 128              --in-hand-other 4   --ci-records 73000  --heads 3000
#     --set-aside 12h               how long the listener tries an event that always fails. Another time sets
#                                   ENVOY_INTAKE_FAILURE_LIMIT; an image that does not read it keeps to 12h.
#
# rounds      the load of the check intake-v-rounds. After three minutes it restarts the hub's servers one after
#             the other, each only when the one before is Ready and every stream has its replicas
#             again, then the listener, then each receiver. It waits until both queues are empty.
#     --ci-rate 1048  --other-rate 32  --slack-rate 1  --duration 30m  --twice-share 0.01
#     --target receiver   or listener: the control, the same load at the listener's own webhook route
#                         with the reader off. No receiver restarts, since none is in the path.
#
# stop LANE DURATION   LANE is ci or other: this machine's Google login takes the listener's account its
#             roles/pubsub.subscriber on that lane's subscription, and puts it back at every end of the
#             command. DURATION starts when the listener's log shows the first denied read after which
#             it took no event of the lane for a minute while the other lane went on. The start is the
#             first event of the lane that it takes after that. It refuses where the account does not
#             hold that role on the subscription itself, without a condition and beside no other role
#             than roles/pubsub.viewer. A right from the project or the topic is not seen: then no read
#             is denied, and the run ends at its limit.
#             write: the receivers run under the listener's service account, which must have no right
#             to publish to the work topics. The load goes on before, during and after.
#     --ci-rate 108  --other-rate 1  --slack-rate 1
#
# give-right  puts such a right back. stop prints the whole command where it could not do so itself.
#     --subscription ADDRESS  --member MEMBER  --google-address IP
#
# end-listener COUNT   ends the listener's process COUNT times with SIGQUIT, each time after its pod is
#             Ready again. The container's restart count rises, as after a crash.
#
# bad-events  sends one event that the handler refuses for good and one that fails at each try, while a
#             load goes on for --duration (default: the set-aside time and 30 minutes).
#     --ci-rate 108  --other-rate 1  --slack-rate 1  --duration DURATION
#
# old-events  after bad-events: puts a copy of each bad event into the failed topic, the refused one as if it
#             had arrived 73 hours ago and the other one 71 hours ago, and says both ids and times. The
#             operator's command must warn for the first and not for the second. It also mends the
#             state by which the second one failed, so the handler takes it after the resend.
#     --failed-subscription ADDRESS   required, as for read
#
#             The order for the check delay: bad-events; old-events; wait for the acknowledgement
#             deadline of the failed subscription; note the time and run the operator's command, as
#             old-events prints it, until it has sent all four again. A call takes at most 10 failed
#             deliveries, so it can need several. Do it within 50 minutes of old-events, or the copy
#             of 71 hours grows too old. Then read delay with --resent and --resend-output.
#
# read CHECK  CHECK is rounds, control or delay. It reads the backlog of both queues and the failed
#             events with this machine's Google login, judges the run with loadgen intake-judge in the
#             sender's pod, prints the verdict and brings the files here. It exits 0 only if the check
#             passed; for control, only if the control failed as it must.
#     --failed-subscription ADDRESS   required: a subscription of the failed topic. Its messages are read and
#                                     not acknowledged, and no body is written. They stay leased for
#                                     its acknowledgement deadline: wait that long before a resend.
#     --page-notices ADDRESS          the subscription with the notices that page somebody
#     --quiet-notices ADDRESS         the subscription with the notices that do not. A notice counts at the time
#                                     it was published. A line whose source is not given is not measured.
#     --policy NAME=POLICY            repeated: the alarm policy for ci, other, write, crash, warning, failed
#     --resent INSTANT                when the operator's command was first started, after old-events (RFC 3339)
#     --resend-output FILE            all that the command wrote
#
# down        deletes the run's objects, each by its exact name, and says what is left. In the operator's pod
#             it leaves that Job and says so.
#     --run ID                        for a run whose files here are lost
#
# The Google login is gcloud's where gcloud is installed, else the metadata server's. It needs, on each
# work subscription, pubsub.subscriptions.getIamPolicy and setIamPolicy; roles/pubsub.subscriber on the
# subscription of the failed topic and on both of the notices; roles/pubsub.publisher on the failed
# topic and, for the operator's command, on both work topics; and roles/monitoring.viewer.
#
# An event counts as handled only by its key in the bucket envoy_webhook_handled. The listener writes
# no key for a commit status of another App than its own ENVOY_MERGE_WINDOW_APP_ID; the sender names
# that App, and with another one the verdict says "not provable". The verdict compares this machine's
# clock with the cluster's, so both must keep time.
#
# A pass of rounds means: each accepted event was handled or lies in the failed place, no session got
# one twice, at most 1 in 10,000 got no 2xx, and the receiver and an agent's send kept their times. A
# pass of delay means: each stop paged and was worked off in time, and both bad events ended as the
# check says. A line that is not measured fails the verdict.
#
# Environment: LOADTEST_INTAKE_READY_SECONDS (900) bounds each wait for a pod or for the replicas,
# LOADTEST_INTAKE_RIGHT_SECONDS (900) each wait until a changed right shows in the listener's log,
# LOADTEST_INTAKE_DRAIN_SECONDS (5400) the wait for empty queues.
set -euo pipefail

# shellcheck source=packages/envoy/loadtest/cluster/cluster.sh disable=SC1091 # followed under shellcheck -x
source "$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)/cluster.sh"

READY_SECONDS=${LOADTEST_INTAKE_READY_SECONDS:-900}
RIGHT_SECONDS=${LOADTEST_INTAKE_RIGHT_SECONDS:-900}
DRAIN_SECONDS=${LOADTEST_INTAKE_DRAIN_SECONDS:-5400}
POLL_SECONDS=3
LEAD_SECONDS=180
EMPTY_SECONDS=240
QUIET_SECONDS=60
READ_ROLE=roles/pubsub.subscriber
BUILT_IN_SET_ASIDE=12h
SECRETS=/run/secrets/intake
FAILED_FIELDS='.receivedMessages[]?.message | {id: .attributes.id, route: .attributes.route, event: .attributes.event, failure: .attributes.failure,
  received: .attributes.received, published: .publishTime}'
JOBS=()
INTAKE_SH=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)/intake.sh
TOKEN_URL=http://metadata.google.internal/computeMetadata/v1/instance/service-accounts/default/token
NOTICE_FIELDS='.receivedMessages[]?.message | {published: .publishTime, incident: (.data | @base64d | fromjson | .incident | {policy_name, state, started_at})}'
GOOGLE_ADDRESS="" RIGHT_ADDRESS="" RIGHT_MEMBER="" RIGHT_OFF="" RIGHT_SAID="" NAP=""

declare -A OPT=()
POLICIES=()
WORDS=()

queue_address() { [[ $1 =~ ^pubsub://[a-z][-a-z0-9]{4,28}[a-z0-9]/[A-Za-z][-A-Za-z0-9._~+%]{2,254}$ ]]; }

checked() {
  local flag=$1 kind=$2 value=${OPT[$1]:-}
  [ -n "$value" ] || die "--$flag is required"
  case $kind in
    queue) queue_address "$value" || die "--$flag must be pubsub://<project>/<name>, not '$value'" ;;
    rate) [[ $value =~ ^[0-9]+(\.[0-9]+)?$ ]] || die "--$flag must be a number of events a second, not '$value'" ;;
    *) valid "$kind" "$value" || die "--$flag '$value' is not a valid $kind" ;;
  esac
}

options() {
  local allowed=" namespace prefix $1 " flag
  shift
  while (($# > 0)); do
    case $1 in
      --*)
        flag=${1#--}
        [[ $allowed == *" $flag "* ]] || die "$COMMAND takes no --$flag; see intake.sh --help"
        [ $# -ge 2 ] || die "--$flag needs a value"
        if [ "$flag" = policy ]; then POLICIES+=("$2"); else OPT[$flag]=$2; fi
        shift 2
        ;;
      *)
        WORDS+=("$1")
        shift
        ;;
    esac
  done
}

defaults() {
  local pair
  for pair in "$@"; do [ -n "${OPT[${pair%%=*}]:-}" ] || OPT[${pair%%=*}]=${pair#*=}; done
}

place() {
  checked namespace namespace
  checked prefix namespace
  NS=${OPT[namespace]} PREFIX=${OPT[prefix]}
  [[ $PREFIX- != dispatch-scratch-* ]] ||
    die "--prefix $PREFIX is refused: a cluster policy lets nobody exec into a pod whose name starts with dispatch-scratch-, and this run works by exec"
  ((${#PREFIX} <= 30)) || die "--prefix must have at most 30 characters, so that each object's name fits"
  RUN_DIR=${LOADTEST_INTAKE_ROOT:-${TMPDIR:-/tmp}/dispatch-loadtest-intake}/$NS.$PREFIX
  INTAKE=$RUN_DIR/intake.json
  HUB=nats://$PREFIX-nats:4222
}

intake() { jq -er "$1" "$INTAKE"; }

open_run() {
  [ -f "$INTAKE" ] || die "no run of prefix $PREFIX in $NS is known here ($INTAKE); start one with up, or give down its id with --run"
  RUN=$(intake .run) || die "$INTAKE names no run"
  GOOGLE_ADDRESS=$(jq -r '.options.google_address // ""' "$INTAKE")
  ours job "$PREFIX-loadgen" || die "job/$PREFIX-loadgen in $NS is not of run $RUN, so nothing is done"
  RUNNER_POD=$(find_pod runner)
  [ -n "$RUNNER_POD" ] || die "run $RUN has no running sender's pod"
}

ours() {
  local label
  [[ $2 == "$PREFIX"-* || $2 == nats-js-"$PREFIX"-* ]] || return 1
  label=$(kube get "$1" "$2" --ignore-not-found -o json | jq -r --arg label "$RUN_LABEL" '.metadata.labels[$label] // ""') && [ "$label" = "$RUN" ]
}

copy_is_ours() { ours job "$PREFIX-loadgen"; }

objects() {
  printf '%s\n' "job $PREFIX-loadgen" "deployment $PREFIX-receiver" "service $PREFIX-receiver" "deployment $PREFIX-listener" "service $PREFIX-listener" \
    "statefulset $PREFIX-nats" "service $PREFIX-nats" "service $PREFIX-nats-headless" "configmap $PREFIX-nats-config" "secret $PREFIX-secrets" \
    "persistentvolumeclaim nats-js-$PREFIX-nats-0" "persistentvolumeclaim nats-js-$PREFIX-nats-1" "persistentvolumeclaim nats-js-$PREFIX-nats-2" \
    "job $PREFIX-operator"
}

in_operator() { [ "${LOADTEST_INTAKE_RUN:-}" = "$RUN" ] && [ "$1" = "$PREFIX-operator" ]; }

present() { [ -n "$(kube get "$1" "$2" --ignore-not-found -o name)" ]; }

names_free() {
  local kind name found
  while read -r kind name; do
    found=$(kube get "$kind" "$name" --ignore-not-found -o name </dev/null) || die "whether $kind/$name exists in $NS could not be read"
    [ -z "$found" ] || { in_operator "$name" && ours "$kind" "$name" </dev/null; } || die "$kind/$name exists in $NS already, so this prefix is taken; nothing was made or deleted"
  done < <(objects)
}

account_free() {
  local account=$1 pods
  pods=$(kube_read get pods -o json) || die "the pods of $NS could not be read"
  pods=$(jq -r --arg account "$account" --arg label "$RUN_LABEL" --arg run "$RUN" '[.items[]
    | select(.spec.serviceAccountName == $account and .metadata.labels[$label] != $run and (.status.phase | IN("Succeeded", "Failed") | not))
    | .metadata.name] | join(", ")' <<<"$pods") || die "the pods of $NS could not be read"
  [ -z "$pods" ] || die "outside this run these pods use the listener's service account $account: $pods. They could take the run's events, which would look like lost events"
}

labelled() {
  jq -n --arg name "$PREFIX-$1" --arg ns "$NS" --arg run "$RUN" --arg run_label "$RUN_LABEL" --arg role_label "$ROLE_LABEL" "${@:3}" '
    def labels: {"app.kubernetes.io/part-of": "dispatch-loadtest", ($run_label): $run};
    def meta: {name: $name, namespace: $ns, labels: labels};
    def pod($role): {labels: (labels + {($role_label): $role}), annotations: {"cluster-autoscaler.kubernetes.io/safe-to-evict": "false"}};
    def selects($role): {($run_label): $run, ($role_label): $role};
    def size($cpu; $memory; $disk): {cpu: $cpu, memory: $memory, "ephemeral-storage": $disk} | {requests: ., limits: .};
    def aliases($ip; $region): [{ip: $ip, hostnames: ["pubsub.googleapis.com", "\($region)-pubsub.googleapis.com"]}];
    def secret($key): {name: $key, valueFrom: {secretKeyRef: {name: $secrets, key: $key}}};
    '"$2"
}

secret_manifest() {
  API_TOKEN=$(random_hex 32) GITHUB_SECRET=$(random_hex 32) SLACK_SECRET=$(random_hex 32) labelled secrets '
    {apiVersion: "v1", kind: "Secret", metadata: meta, stringData: {ENVOY_API_TOKEN: env.API_TOKEN,
      ENVOY_GITHUB_WEBHOOK_SECRET: env.GITHUB_SECRET, ENVOY_SLACK_SIGNING_SECRET: env.SLACK_SECRET}}' --arg secrets "$PREFIX-secrets"
}

receiver_manifest() {
  # shellcheck disable=SC2016 # expanded by jq
  labelled receiver '
    {apiVersion: "v1", kind: "Service", metadata: meta, spec: {selector: selects("receiver"), ports: [{name: "http", port: 8080, targetPort: 8080}]}},
    {apiVersion: "apps/v1", kind: "Deployment", metadata: meta, spec: {
      replicas: ($o.receiver_replicas | tonumber), selector: {matchLabels: selects("receiver")}, strategy: {rollingUpdate: {maxUnavailable: 0, maxSurge: 1}},
      template: {metadata: pod("receiver"), spec: {
        serviceAccountName: $o.receiver_account, automountServiceAccountToken: false, enableServiceLinks: false, terminationGracePeriodSeconds: 30,
        hostAliases: aliases($o.google_address; $o.region),
        containers: [{name: "receiver", image: $o.receiver_image,
          env: [secret("ENVOY_GITHUB_WEBHOOK_SECRET"), secret("ENVOY_SLACK_SIGNING_SECRET"),
            {name: "ENVOY_INTAKE_QUEUE_CI", value: $o.queue_ci}, {name: "ENVOY_INTAKE_QUEUE_OTHER", value: $o.queue_other}],
          ports: [{name: "http", containerPort: 8080}, {name: "metrics", containerPort: 9090}],
          readinessProbe: {httpGet: {path: "/readyz", port: 8080}, periodSeconds: 2},
          lifecycle: {preStop: {sleep: {seconds: 5}}},
          resources: size($o.receiver_cpu; $o.receiver_memory; "1Gi")}]}}}}' --arg secrets "$PREFIX-secrets" --argjson o "$(intake .options)"
}

loadgen_manifest() {
  # shellcheck disable=SC2016 # expanded by jq
  labelled loadgen '
    {apiVersion: "batch/v1", kind: "Job", metadata: meta, spec: {backoffLimit: 0, template: {metadata: pod("runner"), spec: {
      automountServiceAccountToken: false, enableServiceLinks: false, restartPolicy: "Never", terminationGracePeriodSeconds: 5,
      securityContext: {fsGroup: 10001, sysctls: [{name: "net.ipv4.ip_local_port_range", value: "10240 65535"}]},
      containers: [{name: "runner", image: $o.loadgen_image, command: ["sleep", "infinity"], workingDir: "/work",
        resources: size($o.loadgen_cpu; $o.loadgen_memory; "20Gi"),
        volumeMounts: [{name: "work", mountPath: "/work"}, {name: "secrets", mountPath: $mount, readOnly: true}]}],
      volumes: [{name: "work", emptyDir: {sizeLimit: "18Gi"}}, {name: "secrets", secret: {secretName: $secrets, defaultMode: 288}}]}}}}' \
    --arg secrets "$PREFIX-secrets" --arg mount "$SECRETS" --argjson o "$(intake .options)"
}

operator_manifest() {
  # shellcheck disable=SC2016
  labelled operator '
    {apiVersion: "batch/v1", kind: "Job", metadata: meta, spec: {backoffLimit: 0, activeDeadlineSeconds: ($hours | tonumber * 3600), template: {metadata: pod("operator"), spec: {
      serviceAccountName: $account, automountServiceAccountToken: true, enableServiceLinks: false, restartPolicy: "Never", terminationGracePeriodSeconds: 5,
      securityContext: {fsGroup: 10001}, hostAliases: (aliases($address; $region) | .[0].hostnames += ["monitoring.googleapis.com"]),
      containers: [{name: "operator", image: $image, command: ["sleep", "infinity"], workingDir: "/work",
        env: [{name: "LOADTEST_INTAKE_RUN", value: $run}, {name: "LOADTEST_INTAKE_ROOT", value: "/work/results"}],
        resources: size("500m"; "1Gi"; "20Gi"), volumeMounts: [{name: "work", mountPath: "/work"}]}],
      volumes: [{name: "work", emptyDir: {sizeLimit: "18Gi"}}]}}}}' \
    --arg account "$RUNJOB_SERVICE_ACCOUNT" --arg image "${OPT[image]}" --arg hours "${OPT[hours]}" --arg address "${OPT[google-address]}" --arg region "${OPT[region]}"
}

checked_names() {
  local manifest others
  manifest=$(cat)
  others=$(grep -E '^  name: ' <<<"$manifest" | grep -vE "^  name: $PREFIX-" || true)
  { [ -n "$manifest" ] && [ -z "$others" ]; } || die "a manifest holds an object without the prefix $PREFIX, so it is not used: ${others:-it is empty}"
  printf '%s\n' "$manifest"
}

hub_manifest() {
  local memory
  memory=$(intake .options.hub_memory) || return 1
  render_manifest "$MANIFESTS/nats.yaml" NAMESPACE="$NS" RUN_ID="$RUN" STORAGE_CLASS="$(intake .options.storage_class)" \
    NATS_CLAIM="$(intake .options.hub_claim)" BILLING_LABEL_KEY= OMP_SESSION= |
    awk 'BEGIN { RS = "---\n"; ORS = "" } /\nkind: / && !/component: nats-box/ { print "---\n" $0 }' |
    sed -E "s/^(  name: |  serviceName: )(nats(-headless|-config)?)\$/\\1$PREFIX-\\2/
      s/^(          name: )(nats-config)\$/\\1$PREFIX-\\2/
      s/(app\\.kubernetes\\.io\\/instance: )nats\$/\\1$PREFIX-nats/
      s/(nats-[0-9]\\.)(nats-headless)/$PREFIX-\\1$PREFIX-\\2/
      s/cpu: \"5\"/cpu: \"$(intake .options.hub_cpu)\"/
      s/memory: 32Gi/memory: $memory/
      s/26214MiB/$((${memory%Gi} * 1024 * 8 / 10))MiB/" | checked_names
}

listener_manifest() {
  render_manifest "$MANIFESTS/listener.yaml" NAMESPACE="$NS" RUN_ID="$RUN" LISTENER_IMAGE="$(intake .options.listener_image)" \
    LISTENER_CPU="$(intake .options.listener_cpu)" LISTENER_MEMORY="$(intake .options.listener_memory)" BILLING_LABEL_KEY= OMP_SESSION= |
    sed -E "s/^  name: listener\$/  name: $PREFIX-listener/; s/name: listener-credentials/name: $PREFIX-secrets/; s/nats:\\/\\/nats\\./nats:\\/\\/$PREFIX-nats./" | checked_names
}

listener_patch() {
  jq -cn --arg secrets "$PREFIX-secrets" --arg built_in "$BUILT_IN_SET_ASIDE" --argjson o "$(intake .options)" '
    {spec: {template: {spec: {serviceAccountName: $o.listener_account,
      hostAliases: [{ip: $o.google_address, hostnames: ["pubsub.googleapis.com", "\($o.region)-pubsub.googleapis.com"]}],
      containers: [{name: "envoy-listener", env: ([{name: "ENVOY_WEBHOOKS", value: "github,slack"},
        {name: "ENVOY_SLACK_SIGNING_SECRET", valueFrom: {secretKeyRef: {name: $secrets, key: "ENVOY_SLACK_SIGNING_SECRET"}}}]
        + if $o.set_aside != $built_in then [{name: "ENVOY_INTAKE_FAILURE_LIMIT", value: $o.set_aside}] else [] end)}]}}}}'
}

create() {
  local what=$1 manifest
  shift
  manifest=$("$@") || die "the manifest of $what could not be made"
  kube create -f - <<<"$manifest" >/dev/null || die "$what could not be made in $NS"
}

in_pod() { runner_exec "$@"; }

job() {
  JOBS+=("$1")
  runner_start "$@"
}

job_runs() {
  # shellcheck disable=SC2016 # expanded by the pod's sh
  in_pod sh -c '[ ! -e "/work/logs/$1.rc" ] && kill -0 "$(cat "/work/logs/$1.pid")"' sh "$1" 2>/dev/null
}

job_done() {
  local rc
  rc=$(runner_wait "$1" "$2") || abandon "the job $1 in $RUNNER_POD gave no exit status"
  [ "$rc" = 0 ] || abandon "the job $1 in $RUNNER_POD ended with $rc: $(tail -n 3 "$RUN_DIR/logs/$1.log" 2>/dev/null | tr '\n' ' ')"
}

abandon() {
  local name
  give_right_back || true
  for name in ${JOBS[@]+"${JOBS[@]}"}; do
    [ "$name" = verifier ] || runner_stop "$name" TERM || true
  done
  die "$*"
}

await() {
  local who=$1 seconds=$2 what=$3 until
  shift 3
  until=$((EPOCHSECONDS + seconds))
  until "$@"; do
    ((EPOCHSECONDS < until)) || abandon "$who: $what did not come within $seconds s, so the run ends"
    sleep "$POLL_SECONDS"
  done
}

instant() {
  local at=${3:-$(date -u +%Y-%m-%dT%H:%M:%S.%3NZ)}
  jq -cn --arg at "$at" --arg what "$1" --arg event "$2" '{at: $at, what: $what, event: $event}' >>"$DIR/instants.jsonl"
  note "$1 $2 at $at"
}

ready_pods() {
  kube_read get pods -l "$RUN_LABEL=$RUN,$ROLE_LABEL=$1" -o json | jq -c '.items[] | select(.metadata.deletionTimestamp == null
    and any(.status.conditions[]?; .type == "Ready" and .status == "True"))
    | {name: .metadata.name, uid: .metadata.uid, restarts: ([.status.containerStatuses[]?.restartCount] | add // 0)}'
}

ready_without() {
  local pods
  pods=$(ready_pods "$1") || return 1
  jq -es --arg uid "$2" --argjson want "$3" 'map(select(.uid != $uid)) | length >= $want' <<<"$pods" >/dev/null
}

restarted() {
  local pods
  pods=$(ready_pods listener) || return 1
  jq -es --argjson before "$1" 'any(.[]; .restarts > $before)' <<<"$pods" >/dev/null
}

restart() {
  local what=$1 role=$2 pod=$3 want=$4 uid
  ours pod "$pod" || abandon "pod/$pod is not of run $RUN, so it is not restarted"
  uid=$(kube_read get pod "$pod" -o 'jsonpath={.metadata.uid}') || uid=""
  [ -n "$uid" ] || abandon "pod/$pod could not be read"
  instant "$what" deleted
  kube delete pod "$pod" --wait=false >/dev/null || abandon "pod/$pod could not be deleted"
  await "$pod" "$READY_SECONDS" "a Ready pod in its place" ready_without "$role" "$uid" "$want"
  instant "$what" ready
}

hub_current() { in_pod loadgen intake-current -nats "$HUB" >/dev/null 2>&1; }

listener_pod() {
  local pods
  pods=$(ready_pods listener) || pods=""
  [ -n "$pods" ] || abandon "deployment/$PREFIX-listener has no Ready pod"
  jq -rs '.[0].name' <<<"$pods"
}

restarts() {
  local n pods pod total
  for n in 0 1 2; do
    restart "hub-$n" nats "$PREFIX-nats-$n" 3
    await "$PREFIX-nats-$n" "$READY_SECONDS" "a hub whose streams all have their replicas" hub_current
    instant "hub-$n" current
  done
  pod=$(listener_pod)
  restart listener listener "$pod" 1
  [ "$TARGET" = receiver ] || return 0
  pods=$(ready_pods receiver | jq -r .name) || abandon "the receivers could not be read"
  total=$(wc -l <<<"$pods") n=0
  for pod in $pods; do
    n=$((n + 1))
    restart "receiver-$n" receiver "$pod" "$total"
  done
}

rolled_out() {
  kube_for "$((READY_SECONDS + 10))" rollout status "deployment/$PREFIX-$1" --timeout="${READY_SECONDS}s" >/dev/null ||
    abandon "deployment/$PREFIX-$1 was not Ready within $READY_SECONDS s"
}

listener_env() {
  ours deployment "$PREFIX-listener" || abandon "deployment/$PREFIX-listener is not of run $RUN, so it is not changed"
  kube set env "deployment/$PREFIX-listener" -c envoy-listener "$@" >/dev/null || abandon "the listener's settings could not be changed"
}

reader_on() {
  listener_env ENVOY_INTAKE_READ_CI="$(intake .options.read_ci)" ENVOY_INTAKE_READ_OTHER="$(intake .options.read_other)" \
    ENVOY_INTAKE_FAILED="$(intake .options.queue_failed)" ENVOY_INTAKE_PUBSUB_REGION="$(intake .options.region)" \
    ENVOY_INTAKE_IN_HAND_CI="$(intake .options.in_hand_ci)" ENVOY_INTAKE_IN_HAND_OTHER="$(intake .options.in_hand_other)"
}

reader_off() {
  listener_env ENVOY_INTAKE_READ_CI- ENVOY_INTAKE_READ_OTHER- ENVOY_INTAKE_FAILED- ENVOY_INTAKE_PUBSUB_REGION- ENVOY_INTAKE_IN_HAND_CI- ENVOY_INTAKE_IN_HAND_OTHER-
}

as_made() {
  reader_on
  receivers_as "$(intake .options.receiver_account)"
  rolled_out listener
  rolled_out receiver
}

receivers_as() {
  ours deployment "$PREFIX-receiver" || abandon "deployment/$PREFIX-receiver is not of run $RUN, so it is not changed"
  kube patch deployment "$PREFIX-receiver" --type strategic -p "$(jq -cn --arg account "$1" '{spec: {template: {spec: {serviceAccountName: $account}}}}')" >/dev/null ||
    abandon "the receivers' service account could not be changed"
}

google() {
  local token arg host resolve=()
  if command -v gcloud >/dev/null; then
    token=$(gcloud auth print-access-token </dev/null) || die "gcloud gave no access token on this machine"
  else
    token=$(curl -sS --fail --max-time 10 -H 'Metadata-Flavor: Google' "$TOKEN_URL" </dev/null | jq -er .access_token) ||
      die "this machine has no gcloud, and the metadata server gave no access token"
  fi
  for arg; do
    [[ -n $GOOGLE_ADDRESS && $arg == https://* ]] || continue
    host=${arg#https://}
    resolve=(--resolve "${host%%/*}:443:$GOOGLE_ADDRESS")
  done
  curl -sS --fail --max-time 120 "${resolve[@]}" -H @<(printf 'Authorization: Bearer %s\n' "$token") "$@"
}

resource() {
  local path=${1#pubsub://}
  PROJECT=${path%%/*} NAME=${path#*/}
}

iam_policy() {
  local PROJECT NAME
  resource "$1"
  google "https://pubsub.googleapis.com/v1/projects/$PROJECT/subscriptions/$NAME:getIamPolicy?options.requestedPolicyVersion=3" | jq -ec 'select(.etag != null)'
}

find_right() {
  local account=$1 address=$2 policy held
  policy=$(iam_policy "$address") || die "the policy of $address could not be read with this machine's Google login"
  held=$(kube_read get serviceaccount "$account" -o json | jq -c --argjson policy "$policy" --arg ns "$NS" --arg name "$account" '
    (.metadata.annotations["iam.gke.io/gcp-service-account"] // "") as $google
    | [$policy.bindings[]? | .role as $role | (.condition != null) as $condition | .members[]
      | select(if $google != "" then . == "serviceAccount:\($google)"
        else (startswith("principal://iam.googleapis.com/") and endswith(".svc.id.goog/subject/ns/\($ns)/sa/\($name)"))
          or (startswith("serviceAccount:") and endswith(".svc.id.goog[\($ns)/\($name)]")) end)
      | {role: $role, member: ., condition: $condition} | select(.role != "roles/pubsub.viewer")]') || die "the rights of the service account $account in $NS could not be read"
  jq -e --arg role "$READ_ROLE" 'map([.role, .condition]) == [[$role, false]]' <<<"$held" >/dev/null ||
    die "the listener's account $account must hold $READ_ROLE on $address itself, without a condition and beside no other role, or taking it off would stop nothing or put back another right. It holds there: $(jq -r 'map(.role + if .condition then " with a condition" else "" end) | join(", ") | if . == "" then "nothing" else . end' <<<"$held")"
  RIGHT_ADDRESS=$address RIGHT_MEMBER=$(jq -r '.[0].member' <<<"$held")
}

change_right() {
  local policy PROJECT NAME
  policy=$(iam_policy "$RIGHT_ADDRESS") || return 1
  resource "$RIGHT_ADDRESS"
  jq -c --arg change "$1" --arg member "$RIGHT_MEMBER" --arg role "$READ_ROLE" '
    def plain: .role == $role and .condition == null;
    .bindings = ([.bindings[]? | if plain then .members -= [$member] else . end | select(.members != [])]
      | if $change == "take" then . elif any(.[]; plain) then map(if plain then .members += [$member] else . end) else . + [{role: $role, members: [$member]}] end)
    | {policy: .}' <<<"$policy" |
    google -X POST -H 'Content-Type: application/json' --data-binary @- "https://pubsub.googleapis.com/v1/projects/$PROJECT/subscriptions/$NAME:setIamPolicy" >/dev/null
}

put_back_command() {
  local words=("$INTAKE_SH" give-right --subscription "$RIGHT_ADDRESS" --member "$RIGHT_MEMBER")
  [ -z "$GOOGLE_ADDRESS" ] || words+=(--google-address "$GOOGLE_ADDRESS")
  echo "bash ${words[*]@Q}"
}

take_right_off() {
  trap right_at_exit EXIT
  trap 'interrupted 129' HUP
  trap 'interrupted 130' INT
  trap 'interrupted 143' TERM
  RIGHT_OFF=1
  note "taking the listener's right to read $RIGHT_ADDRESS. Only if this process is ended by KILL or with its pod, put it back with: $(put_back_command)"
  RIGHT_SAID=$(change_right take 2>&1) || die "the right to read $RIGHT_ADDRESS could not be taken: $RIGHT_SAID"
}

give_right_back() {
  local try
  [ -n "$RIGHT_OFF" ] || return 0
  trap '' HUP INT TERM
  for try in 1 2 3 4 5; do
    if RIGHT_SAID=$(change_right give 2>&1); then
      RIGHT_OFF=""
      trap - HUP INT TERM
      note "$RIGHT_MEMBER has its right to read $RIGHT_ADDRESS again"
      return 0
    fi
    note "the right to read $RIGHT_ADDRESS was not put back (try $try of 5): $RIGHT_SAID"
    sleep 5
  done
  return 1
}

right_at_exit() {
  give_right_back || printf 'intake.sh: the listener still has no right to read %s. Put it back with:\n%s\n' "$RIGHT_ADDRESS" "$(put_back_command)" >&2
}

give_right() {
  options "subscription member google-address" "$@"
  checked subscription queue
  [[ ${OPT[member]:-} =~ ^(serviceAccount|principal):[^[:space:]]+$ ]] || die "--member must be serviceAccount:<account> or principal://<identity>, not '${OPT[member]:-}'"
  [ -z "${OPT[google-address]:-}" ] || checked google-address ip
  GOOGLE_ADDRESS=${OPT[google-address]:-} RIGHT_ADDRESS=${OPT[subscription]} RIGHT_MEMBER=${OPT[member]} RIGHT_OFF=1
  give_right_back || die "the right to read $RIGHT_ADDRESS is still off"
}

interrupted() {
  [ -z "$NAP" ] || kill -- "$NAP" 2>/dev/null || true
  exit "$1"
}

# bash runs a trap only once a foreground child has ended, but at once in wait.
nap() {
  sleep "$1" &
  NAP=$!
  wait "$NAP"
  NAP=""
}

listener_log() { kube_read logs "$LISTENER" -c envoy-listener --since-time="$SINCE"; }

lane_denied() {
  local seen last
  seen=$(listener_log | jq -Rnc --arg lane "$1" --argjson quiet "$QUIET_SECONDS" '
    def at: capture("^(?<s>[^.Z]+)([.](?<f>[0-9]+))?Z$") | (.s + "Z" | fromdateiso8601) + ("0." + (.f // "0") | tonumber);
    reduce (inputs | fromjson? | objects | select(.msg == "intake take failed" or .msg == "intake handling started")) as $l ({};
      if $l.lane != $lane then (if $l.msg == "intake handling started" then .other = $l.time else . end)
      elif $l.msg == "intake take failed" then .denied //= $l.time
      else {last: $l.time, other} end)
    | .quiet = (.denied != null and .other != null and (.other | at) - (.denied | at) >= $quiet)') || return 1
  last=$(jq -r '.last // "" | rtrimstr("Z")' <<<"$seen")
  [ -z "$last" ] || SINCE=${last%%.*}Z
  SEEN=$(jq -er 'select(.quiet).denied' <<<"$seen")
}

lane_read() {
  SEEN=$(listener_log | jq -Rnr --arg lane "$1" '[inputs | fromjson? | objects | select(.lane == $lane and .msg == "intake handling started") | .time][0] // ""') && [ -n "$SEEN" ]
}

backlog() {
  local PROJECT NAME
  resource "$1"
  google -G "https://monitoring.googleapis.com/v3/projects/$PROJECT/timeSeries" \
    --data-urlencode "filter=metric.type=\"pubsub.googleapis.com/subscription/num_undelivered_messages\" AND resource.labels.subscription_id=\"$NAME\"" \
    --data-urlencode "interval.startTime=$2" --data-urlencode "interval.endTime=$(utc_now)" --data-urlencode "pageSize=100000"
}

empty_since() {
  local lane page
  for lane in read_ci read_other; do
    page=$(backlog "$(intake ".options.$lane")" "$1") || return 1
    jq -e --argjson seconds "$EMPTY_SECONDS" '[.timeSeries[]?.points[]? | {at: (.interval.endTime | sub("\\.[0-9]+"; "") | fromdateiso8601), n: (.value.int64Value | tonumber)}]
      | sort_by(.at) | (map(select(.n > 0) | .at) | max // 0) as $waited | map(select(.at > $waited) | .at) | length > 0 and max - min >= $seconds' <<<"$page" >/dev/null || return 1
  done
}

pulled() {
  local PROJECT NAME
  resource "$1"
  google -X POST -H 'Content-Type: application/json' -d '{"maxMessages": 1000}' "https://pubsub.googleapis.com/v1/projects/$PROJECT/subscriptions/$NAME:pull"
}

merged() { cat -- "$1" - | jq -c . | sort -u >"$1.new" && mv -f -- "$1.new" "$1"; }

pull() {
  local address=$1 project=$2 out=$3 page before after idle=0
  touch "$out"
  while ((idle < 5)); do
    page=$(pulled "$address" | jq -c "$project") || die "the subscription $address could not be read"
    before=$(wc -l <"$out")
    printf '%s\n' "$page" | merged "$out"
    after=$(wc -l <"$out")
    if ((after > before)); then idle=0; else idle=$((idle + 1)); fi
  done
}

begin() {
  local check=$2 lane=$3 app
  NAME=$1 DIR=$RUN_DIR/$1 POD_DIR=/work/$1
  [ ! -e "$DIR" ] || mv -- "$DIR" "$DIR.$EPOCHSECONDS"
  mkdir -p -- "$DIR" "$RUN_DIR/logs" "$RUN_DIR/tmp"
  # shellcheck disable=SC2016 # expanded by the pod's sh
  in_pod sh -c '[ ! -e "$1" ] || mv "$1" "$1.$2"; mkdir -p "$1"' sh "$POD_DIR" "$EPOCHSECONDS" || die "$POD_DIR could not be made in $RUNNER_POD"
  : >"$DIR/instants.jsonl"
  app=$(kube_read get deployment "$PREFIX-listener" -o json | jq -r '[.spec.template.spec.containers[]?.env[]? | select(.name == "ENVOY_MERGE_WINDOW_APP_ID") | .value][0] // ""') ||
    die "the listener's settings could not be read"
  jq -n --arg check "$check" --arg target "$TARGET" --arg lane "$lane" --arg app "$app" --arg started "$(utc_now)" --argjson records "$(intake .ci_records_held)" \
    '{check: $check, target: $target, lane: $lane, status_app: $app, ci_records: $records, started: $started}' >"$DIR/load.json"
}

load_start() {
  local seconds=$1 port=8080 route
  [ "$TARGET" = receiver ] || port=9020
  route=http://$PREFIX-$TARGET:$port/webhook
  job_runs verifier || die "the job verifier in $RUNNER_POD has ended, so no CI settlement would be answered"
  backlog "$(intake .options.read_ci)" "$(date -u -d "@$((EPOCHSECONDS - 600))" +%Y-%m-%dT%H:%M:%SZ)" >/dev/null || die "Cloud Monitoring could not be read from this machine, so nobody would know when the queues are empty"
  job "$NAME-agents" loadgen intake-agents -listener "http://$PREFIX-listener:9020" -listener-token-file "$SECRETS/ENVOY_API_TOKEN" -nats "$HUB" \
    -heads "$(intake .options.heads)" -out "$POD_DIR/agents.json"
  await "$RUNNER_POD" "$READY_SECONDS" "the registration of the agents' sessions" in_pod test -s "$POD_DIR/agents.json"
  LOAD_SECONDS=$seconds
  job "$NAME-load" loadgen webhooks -listener "$route/github" -secret-file "$SECRETS/ENVOY_GITHUB_WEBHOOK_SECRET" -made-heads "$(intake .options.heads)" \
    -ci-rate "${OPT[ci-rate]}" -other-rate "${OPT[other-rate]}" -hour day -duration "${seconds}s" -twice-share "${OPT[twice-share]}" -max-in-flight 16384 \
    -slack-listener "$route/slack" -slack-secret-file "$SECRETS/ENVOY_SLACK_SIGNING_SECRET" -slack-rate "${OPT[slack-rate]}" \
    -accepted "$POD_DIR/accepted.jsonl" -unaccepted "$POD_DIR/unaccepted.jsonl" -out "$POD_DIR/webhooks.json"
  note "$NAME: ${OPT[ci-rate]} CI events, ${OPT[other-rate]} other events and ${OPT[slack-rate]} Slack events a second for $seconds s at $route"
}

handled() {
  # shellcheck disable=SC2016 # expanded by the pod's sh
  in_pod sh -c 'cat "$1/accepted.jsonl" >"$1/owed.jsonl"; [ ! -e "$1/bad.json" ] || jq -c "{id: .refused.id}, {id: .failing.id}" "$1/bad.json" >>"$1/owed.jsonl"' sh "/work/$1" ||
    abandon "the accepted events of $1 could not be listed"
  job "$1-handled" loadgen intake-handled -nats "$HUB" -accepted "/work/$1/owed.jsonl" -out "/work/$1/handled.jsonl"
  job_done "$1-handled" 1800
}

load_end() {
  local ended
  job_done "$NAME-load" "$((LOAD_SECONDS + 600))"
  if [ "$TARGET" = receiver ]; then
    ended=$(utc_now)
    note "$NAME: the load has ended; waiting until both queues are empty"
    POLL_SECONDS=30 await "$PREFIX-listener" "$DRAIN_SECONDS" "$EMPTY_SECONDS s with nothing waiting in either queue" empty_since "$ended"
    handled "$NAME"
  fi
  runner_stop "$NAME-agents" TERM || note "the agents' sessions could not be ended"
  job_done "$NAME-agents" 300
}

rates() {
  checked ci-rate rate
  checked other-rate rate
  checked slack-rate rate
}

new_run() { echo "lt-$(date -u +%Y%m%dt%H%M%S)-$(random_hex 2)"; }

operator() {
  local pod
  options "image hours google-address region" "$@"
  place
  checked image image
  checked hours count
  checked google-address ip
  checked region gcpname
  RUN=$(new_run)
  names_free
  create "job/$PREFIX-operator" operator_manifest
  await "$PREFIX-operator" "$READY_SECONDS" "a Ready pod" ready_without operator none 1
  pod=$(find_pod operator)
  note "run $RUN: job/$PREFIX-operator waits for ${OPT[hours]} h. Start a step there with this line, up first; what it says goes to /work/STEP.log:"
  printf 'kubectl -n %s exec %s -- sh -c %s sh intake.sh STEP --namespace %s --prefix %s\n' "$NS" "$pod" "'setsid \"\$@\" >>\"/work/\$2.log\" 2>&1 </dev/null &'" "$NS" "$PREFIX"
}

up() {
  local flag kind pair address
  options "listener-image receiver-image loadgen-image queue-ci queue-other queue-failed read-ci read-other region receiver-account listener-account google-address \
storage-class hub-claim hub-cpu hub-memory listener-cpu listener-memory receiver-cpu receiver-memory receiver-replicas loadgen-cpu loadgen-memory in-hand-ci in-hand-other \
ci-records heads set-aside" "$@"
  place
  defaults storage-class=premium-rwo hub-claim=200Gi hub-cpu=5 hub-memory=32Gi listener-cpu=4 listener-memory=4Gi receiver-cpu=1 receiver-memory=1Gi receiver-replicas=2 \
    loadgen-cpu=8 loadgen-memory=16Gi in-hand-ci=128 in-hand-other=4 ci-records=73000 heads=3000 set-aside="$BUILT_IN_SET_ASIDE"
  for pair in listener-image:image receiver-image:image loadgen-image:image queue-ci:queue queue-other:queue queue-failed:queue read-ci:queue read-other:queue \
    region:gcpname receiver-account:pod listener-account:pod google-address:ip storage-class:storage_class hub-claim:volume hub-cpu:cpu hub-memory:memory \
    listener-cpu:cpu listener-memory:dispatch_memory receiver-cpu:cpu receiver-memory:memory receiver-replicas:count loadgen-cpu:cpu loadgen-memory:memory \
    in-hand-ci:count in-hand-other:count ci-records:count heads:count set-aside:duration; do
    checked "${pair%%:*}" "${pair#*:}"
  done
  [ "${OPT[receiver-account]}" != "${OPT[listener-account]}" ] || die "the receiver and the listener need two service accounts: stop write runs the receivers under the listener's"
  [ ! -e "$INTAKE" ] || die "$INTAKE holds a run already; end it with down"
  RUN=${LOADTEST_INTAKE_RUN:-$(new_run)}
  names_free
  account_free "${OPT[listener-account]}"

  mkdir -p -- "$RUN_DIR/logs" "$RUN_DIR/tmp"
  for flag in "${!OPT[@]}"; do printf '%s\n' "${flag//-/_}" "${OPT[$flag]}"; done |
    jq -Rn --arg run "$RUN" '[inputs] as $in | {run: $run, options: ([range(0; $in | length; 2) | {($in[.]): $in[. + 1]}] | add)}' >"$INTAKE"
  STATE=$RUN_DIR/render.json
  printf '{"github_fake": {"latency": "0"}}\n' >"$STATE"
  note "run $RUN: making the hub, the listener, the receivers and the sender's pod as $PREFIX-* in $NS"
  create "secret/$PREFIX-secrets" secret_manifest
  create "the hub" hub_manifest
  create "job/$PREFIX-loadgen" loadgen_manifest
  await "$PREFIX-nats" "$READY_SECONDS" "three Ready servers" ready_without nats none 3
  await "$PREFIX-loadgen" "$READY_SECONDS" "a Ready pod" ready_without runner none 1
  RUNNER_POD=$(find_pod runner)

  address=127.0.0.1:14222
  job hub-proxy loadgen proxy -listen "$address" -target "$PREFIX-nats:4222" -rtt 0s
  await "$RUNNER_POD" 60 "the way to the hub" in_pod bash -c "exec 3<>/dev/tcp/${address/://}"
  job buckets fixturebuckets -url "nats://$address" -replicas 3
  job_done buckets 300
  runner_stop hub-proxy TERM || true
  job fill loadgen intake-fill -nats "$HUB" -records "${OPT[ci-records]}" -out /work/fill.json
  job_done fill 1800
  { in_pod cat /work/fill.json >"$RUN_DIR/fill.json" && jq --slurpfile fill "$RUN_DIR/fill.json" '.ci_records_held = $fill[0].held' "$INTAKE" >"$INTAKE.new" &&
    mv -f -- "$INTAKE.new" "$INTAKE"; } || die "the count of the CI records could not be read"
  job verifier loadgen intake-verifier -nats "$HUB"

  create "the listener" listener_manifest
  kube patch deployment "$PREFIX-listener" --type strategic -p "$(listener_patch)" >/dev/null || die "the listener's settings could not be made"
  reader_on
  kube scale deployment "$PREFIX-listener" --replicas=1 >/dev/null || die "the listener could not be started"
  create "the receivers" receiver_manifest
  rolled_out listener
  rolled_out receiver
  note "run $RUN is up: the hub counts $(intake .ci_records_held) CI records. Results go to $RUN_DIR"
}

rounds() {
  options "ci-rate other-rate slack-rate duration twice-share target" "$@"
  place
  defaults ci-rate=1048 other-rate=32 slack-rate=1 duration=30m twice-share=0.01 target=receiver
  rates
  checked duration duration
  checked twice-share factor
  TARGET=${OPT[target]}
  [ "$TARGET" = receiver ] || [ "$TARGET" = listener ] || die "--target must be receiver or listener"
  open_run
  account_free "$(intake .options.listener_account)"
  if [ "$TARGET" = listener ]; then
    as_made
    reader_off
    rolled_out listener
    begin control rounds ""
  else
    as_made
    begin rounds rounds ""
  fi
  load_start "$(duration_seconds "${OPT[duration]}")"
  sleep "$LEAD_SECONDS"
  restarts
  load_end
  if [ "$TARGET" = listener ]; then
    reader_on
    rolled_out listener
  fi
  note "$NAME is done; judge it with: intake.sh read $NAME"
}

stop() {
  local lane seconds
  options "ci-rate other-rate slack-rate" "$@"
  place
  ((${#WORDS[@]} == 2)) || die "usage: intake.sh stop <ci|other|write> <duration> --namespace NS --prefix PREFIX"
  lane=${WORDS[0]}
  valid duration "${WORDS[1]}" || die "stop: '${WORDS[1]}' is no duration such as 15m"
  seconds=$(duration_seconds "${WORDS[1]}")
  defaults ci-rate=108 other-rate=1 slack-rate=1 twice-share=0
  rates
  case $lane in ci | other | write) ;; *) die "stop: the lane is ci, other or write, not '$lane'" ;; esac
  open_run
  account_free "$(intake .options.listener_account)"
  [ "$lane" = write ] || find_right "$(intake .options.listener_account)" "$(intake ".options.read_$lane")"
  as_made
  begin "stop-$lane" stop "$lane"
  if [ "$lane" = write ]; then load_start "$((seconds + 900))"; else load_start "$((seconds + 900 + 2 * RIGHT_SECONDS))"; fi
  sleep "$LEAD_SECONDS"
  instant "$lane" stopping
  if [ "$lane" = write ]; then
    receivers_as "$(intake .options.listener_account)"
    rolled_out receiver
    instant "$lane" stopped
  else
    LISTENER=$(listener_pod)
    SINCE=$(utc_now)
    take_right_off
    await "$lane" "$RIGHT_SECONDS" "a denied read with $QUIET_SECONDS s after it in which the listener took events of the other lane only" lane_denied "$lane"
    instant "$lane" stopped "$SEEN"
  fi
  nap "$seconds"
  if [ "$lane" = write ]; then
    instant "$lane" started
    receivers_as "$(intake .options.receiver_account)"
    rolled_out receiver
  else
    SINCE=$(utc_now)
    instant "$lane" starting
    give_right_back || abandon "the right to read $RIGHT_ADDRESS could not be put back"
    await "$lane" "$RIGHT_SECONDS" "an event of the lane that the listener took after it had its right again" lane_read "$lane"
    instant "$lane" started "$SEEN"
  fi
  load_end
  note "$NAME is done"
}

bad_events() {
  options "ci-rate other-rate slack-rate duration" "$@"
  place
  defaults ci-rate=108 other-rate=1 slack-rate=1 twice-share=0
  rates
  open_run
  defaults duration="$(($(duration_seconds "$(intake .options.set_aside)") + 1800))s"
  checked duration duration
  account_free "$(intake .options.listener_account)"
  as_made
  begin bad-events bad-events ""
  load_start "$(duration_seconds "${OPT[duration]}")"
  sleep "$LEAD_SECONDS"
  job bad loadgen intake-bad -listener "http://$PREFIX-receiver:8080/webhook/github" -secret-file "$SECRETS/ENVOY_GITHUB_WEBHOOK_SECRET" -nats "$HUB" -out "$POD_DIR/bad.json"
  job_done bad 120
  note "the bad events: $(in_pod cat "$POD_DIR/bad.json" | jq -r '"refused for good \(.refused.id), always failing \(.failing.id)"')"
  load_end
  note "$NAME is done"
}

old_events() {
  local bad refused failing kept="" page n older younger PROJECT NAME
  options "failed-subscription" "$@"
  place
  checked failed-subscription queue
  open_run
  DIR=$RUN_DIR/bad-events
  [ -f "$DIR/load.json" ] || die "bad-events was not run, so there is no event to copy"
  [ ! -e "$DIR/old.json" ] || die "$DIR/old.json says that the old copies were made already"
  mkdir -p -- "$RUN_DIR/logs"
  bad=$(in_pod cat /work/bad-events/bad.json | jq -ce '[.refused.id, .failing.id] | select(all(.[]; type == "string" and . != ""))') || die "the ids of the bad events could not be read"
  refused=$(jq -r '.[0]' <<<"$bad") failing=$(jq -r '.[1]' <<<"$bad")

  # The bodies stay in variables and pipes: a here-string can become a file, and jq quotes its input in an error.
  touch "$RUN_DIR/failed.jsonl"
  for ((n = 1; n <= 20; n++)); do
    page=$(pulled "${OPT[failed-subscription]}") || die "the subscription ${OPT[failed-subscription]} could not be read"
    printf '%s\n' "$page" | jq -c "$FAILED_FIELDS" 2>/dev/null | merged "$RUN_DIR/failed.jsonl" || die "the failed events could not be listed"
    kept=$(printf '%s\n%s\n' "$kept" "$page" | jq -cn --argjson bad "$bad" '{receivedMessages: ([inputs | .receivedMessages[]? | select(.message.attributes.id | IN($bad[]))]
      | sort_by(.message.publishTime) | unique_by(.message.attributes.id))}' 2>/dev/null) || die "the bad events could not be picked out of the failed ones"
    [ "$(printf '%s\n' "$kept" | jq '.receivedMessages | length')" != 2 ] || break
    sleep "$POLL_SECONDS"
  done
  ((n <= 20)) || die "${OPT[failed-subscription]} did not give both $refused and $failing; an earlier read may hold them until its acknowledgement deadline"

  job repair loadgen intake-bad -nats "$HUB" -repair /work/bad-events/bad.json
  job_done repair 120
  n=$EPOCHSECONDS
  older=$(date -u -d "@$((n - 73 * 3600))" +%Y-%m-%dT%H:%M:%SZ) younger=$(date -u -d "@$((n - 71 * 3600))" +%Y-%m-%dT%H:%M:%SZ)
  resource "$(intake .options.queue_failed)"
  printf '%s\n' "$kept" | jq -c --argjson bad "$bad" --arg older "$older" --arg younger "$younger" '[.receivedMessages[].message] as $kept
    | {messages: [[$bad[0], $older], [$bad[1], $younger] | . as [$id, $received] | $kept[] | select(.attributes.id == $id) | {data, attributes: (.attributes + {received: $received})}]}' 2>/dev/null |
    google -X POST -H 'Content-Type: application/json' --data-binary @- "https://pubsub.googleapis.com/v1/projects/$PROJECT/topics/$NAME:publish" |
    jq -e '.messageIds | length == 2' >/dev/null || die "the old copies could not be published to $(intake .options.queue_failed)"
  jq -n --arg at "$(utc_now)" --argjson bad "$bad" --arg older "$older" --arg younger "$younger" \
    '{at: $at, older: {id: $bad[0], received: $older}, younger: {id: $bad[1], received: $younger}}' >"$DIR/old.json"
  note "the failed place holds a copy of $refused that arrived at $older, and one of $failing that arrived at $younger"
  note "after the acknowledgement deadline of ${OPT[failed-subscription]} note the time, and run this until it has sent all four again:"
  printf 'ENVOY_INTAKE_FAILED=%q ENVOY_INTAKE_QUEUE_CI=%q ENVOY_INTAKE_QUEUE_OTHER=%q envoy-infra intake resend >>%q 2>&1\n' \
    "${OPT[failed-subscription]}" "$(intake .options.queue_ci)" "$(intake .options.queue_other)" "$RUN_DIR/resend.txt"
}

end_listener() {
  local count n pod before
  options "" "$@"
  place
  { ((${#WORDS[@]} == 1)) && valid count "${WORDS[0]}"; } || die "usage: intake.sh end-listener COUNT --namespace NS --prefix PREFIX"
  count=${WORDS[0]}
  open_run
  begin end-listener end-listener ""
  for ((n = 1; n <= count; n++)); do
    pod=$(listener_pod)
    ours pod "$pod" || die "pod/$pod is not of run $RUN, so its process is not ended"
    before=$(ready_pods listener | jq -rs '.[0].restarts') || die "pod/$pod could not be read"
    instant listener ended
    kube exec "$pod" -c envoy-listener -- sh -c 'kill -QUIT 1' >/dev/null 2>&1 || true
    await "$pod" "$READY_SECONDS" "a higher restart count and a Ready container" restarted "$before"
    instant listener ready
  done
  note "the listener's process ended $count times"
}

read_run() {
  local source sources=() check names=() name dirs=() flags=() rc=0 started out local_name
  options "failed-subscription page-notices quiet-notices policy resent resend-output" "$@"
  place
  ((${#WORDS[@]} == 1)) || die "usage: intake.sh read <rounds|control|delay> --namespace NS --prefix PREFIX --failed-subscription ADDRESS"
  case ${WORDS[0]} in
    rounds | control) check=rounds names=("${WORDS[0]}") ;;
    delay) check=delay names=(stop-ci stop-other stop-write bad-events end-listener) ;;
    *) die "read: the check is rounds, control or delay, not '${WORDS[0]}'" ;;
  esac
  checked failed-subscription queue
  [ -z "${OPT[resent]:-}" ] || checked resent rfc3339
  [ -z "${OPT[resend-output]:-}" ] || [ -r "${OPT[resend-output]}" ] || die "--resend-output ${OPT[resend-output]} cannot be read"
  open_run
  mkdir -p -- "$RUN_DIR/logs"
  pull "${OPT[failed-subscription]}" "$FAILED_FIELDS" "$RUN_DIR/failed.jsonl"
  [ -z "${OPT[page-notices]:-}" ] || [ "${OPT[page-notices]}" != "${OPT[quiet-notices]:-}" ] || die "--page-notices and --quiet-notices are the same subscription, so a page could not be told from another notice"
  for source in page quiet; do
    [ -n "${OPT[$source-notices]:-}" ] || continue
    checked "$source-notices" queue
    pull "${OPT[$source-notices]}" "$NOTICE_FIELDS | .subscription = \"${OPT[$source-notices]}\"" "$RUN_DIR/notices.jsonl"
    sources+=(-notice-source "$source=${OPT[$source-notices]}")
  done
  if ((${#sources[@]} > 0)); then
    runner_put_whole "$RUN_DIR/notices.jsonl" /work/notices.jsonl
    flags+=(-notices /work/notices.jsonl "${sources[@]}")
  fi
  for name in ${POLICIES[@]+"${POLICIES[@]}"}; do flags+=(-policy "$name"); done
  [ -z "${OPT[resent]:-}" ] || flags+=(-resent "${OPT[resent]}")
  if [ -n "${OPT[resend-output]:-}" ]; then
    runner_put_whole "${OPT[resend-output]}" /work/resend.txt
    flags+=(-resend-output /work/resend.txt)
  fi
  for name in "${names[@]}"; do
    local_name=$RUN_DIR/$name
    [ -f "$local_name/load.json" ] || {
      note "$name was not run"
      continue
    }
    if [ "$name" != end-listener ]; then
      started=$(jq -r .started "$local_name/load.json")
      { backlog "$(intake .options.read_ci)" "$started" >"$local_name/backlog-ci.json" && backlog "$(intake .options.read_other)" "$started" >"$local_name/backlog-other.json"; } ||
        die "the backlog of $name could not be read"
      cp -- "$RUN_DIR/failed.jsonl" "$local_name/failed.jsonl"
    fi
    for out in "$local_name"/{load.json,old.json,instants.jsonl,backlog-ci.json,backlog-other.json,failed.jsonl}; do
      [ ! -f "$out" ] || runner_put_whole "$out" "/work/$name/${out##*/}"
    done
    [ "$name" != bad-events ] || handled "$name"
    dirs+=(-dir "/work/$name")
  done
  ((${#dirs[@]} > 0)) || die "nothing of ${WORDS[0]} was run"
  job judge loadgen intake-judge -check "$check" "${dirs[@]}" ${flags[@]+"${flags[@]}"} -out "/work/verdict-${WORDS[0]}.json"
  rc=$(runner_wait judge 1800) || rc=""
  [[ $rc =~ ^[0-9]+$ ]] || die "the judge gave no exit status"
  cat -- "$RUN_DIR/logs/judge.log"
  for name in "${names[@]}"; do
    [ ! -f "$RUN_DIR/$name/load.json" ] || kube_for 1800 exec "$RUNNER_POD" -c runner -- tar -C /work -czf - "$name" | tar -xzf - -C "$RUN_DIR" || die "the files of $name could not be brought here"
  done
  in_pod cat "/work/verdict-${WORDS[0]}.json" >"$RUN_DIR/verdict-${WORDS[0]}.json" || die "the verdict could not be brought here"
  note "the files are in $RUN_DIR"
  return "$rc"
}

down() {
  local kind name left=()
  options "run" "$@"
  place
  if [ -n "${OPT[run]:-}" ]; then
    checked run run
    RUN=${OPT[run]}
  else
    [ -f "$INTAKE" ] || die "no run of prefix $PREFIX in $NS is known here ($INTAKE); give its id with --run"
    RUN=$(intake .run)
  fi
  while read -r kind name; do
    if in_operator "$name"; then
      continue
    elif ours "$kind" "$name" </dev/null; then
      kube delete "$kind" "$name" --ignore-not-found --timeout=240s </dev/null >/dev/null || note "$kind/$name could not be deleted"
    elif present "$kind" "$name" </dev/null; then
      note "$kind/$name is not of run $RUN, so it stays"
    fi
  done < <(objects)
  while read -r kind name; do
    in_operator "$name" || ! ours "$kind" "$name" </dev/null || left+=("$kind/$name")
  done < <(objects)
  if ((${#left[@]} > 0)); then die "of run $RUN these are left in $NS: ${left[*]}"; fi
  [ ! -f "$INTAKE" ] || mv -f -- "$INTAKE" "$RUN_DIR/ended-$RUN.json"
  if in_operator "$PREFIX-operator"; then
    note "job/$PREFIX-operator is left in $NS, because this command runs in it. The results are in its pod only, in $RUN_DIR: copy them, then run elsewhere: intake.sh down --namespace $NS --prefix $PREFIX --run $RUN"
    return 0
  fi
  note "nothing of run $RUN is left in $NS; its results stay in $RUN_DIR"
}

intake_main() {
  COMMAND=${1:-}
  TARGET=receiver
  [ $# -gt 0 ] || usage
  shift
  local word
  for word in "$COMMAND" "$@"; do
    case $word in -h | --help | help) help_text ;; esac
  done
  case $COMMAND in
    operator | up | rounds | stop | down) "$COMMAND" "$@" ;;
    give-right) give_right "$@" ;;
    end-listener) end_listener "$@" ;;
    bad-events) bad_events "$@" ;;
    old-events) old_events "$@" ;;
    read) read_run "$@" ;;
    *) die "no command '$COMMAND'; see intake.sh --help" ;;
  esac
}

if [[ ${BASH_SOURCE[0]} == "$0" ]]; then intake_main "$@"; fi
