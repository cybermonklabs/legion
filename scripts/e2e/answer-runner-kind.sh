#!/usr/bin/env bash
# A27: four stopped Oh My Pi sessions answer in a native sidecar, survive its replacement with
# one fault reply each during an OOM, and answer again afterwards. This controlled fixture starts
# the real daemon in a Go test driver, with fixture GitHub credentials and a one-line overlay for
# the tmux broker answer gate. The worker image, including the sidecar's legion, is unmodified.
# The Anthropic Messages endpoint is a fixture; Dispatch, Envoy, NATS, PostgreSQL and Oh My Pi are real.
#
#   gh workflow run e2e.yaml --ref <branch> -f script=answer-runner-kind.sh
#   bash scripts/e2e/answer-runner-kind.sh
#   ANSWER_RUNNER_KIND_CASE=g1 bash scripts/e2e/answer-runner-kind.sh
#   ANSWER_RUNNER_KIND_CONTROL=1 bash scripts/e2e/answer-runner-kind.sh
#   ANSWER_RUNNER_KIND_CONTROL=2 bash scripts/e2e/answer-runner-kind.sh
#   ANSWER_RUNNER_KIND_CONTROL=3 bash scripts/e2e/answer-runner-kind.sh
#
# A default run proves isolation, then runs three controls in fresh clusters with the same image.
# Control 1 runs Oh My Pi in the daemon with a 4Gi limit and no sidecar: memory pressure must
# fail the daemon readiness or restart check. Control 2 disables the sidecar's watch: the same
# slow growth must restart the sidecar. Control 3 keeps the sidecar unready: the Service must
# not route to the healthy daemon. Each control can run alone and fail by design.
# Requires amd64 Linux, Docker, Go, kubectl, curl, git, jq, sha256sum and timeout. Uses the checkout's
# worker image (worker-image.yaml publishes sha-<12 hex of HEAD>). The parent sets
# ANSWER_RUNNER_KIND_EXPECT_IMAGE so the controls check that digest. Do not set it yourself.
# The script keeps ANSWER_RUNNER_EVIDENCE_DIR, or a fresh directory under TMPDIR. No external
# credentials or model endpoint are needed.
# The evidence includes timestamped EndpointSlice watch events and sampled Service GET statuses.
#
# The hosted timeout is 170 minutes: 40 for isolation, 5 for its watch leg, 33 for the no-sidecar
# arm, 33 for the watch-off arm, 34 for the unready-runner arm (same setup, OOM and Service only),
# and 25 for repeated image pulls, builds and teardown. These are budgets, not measured times.
set -Eeuo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
work=$(mktemp -d "${TMPDIR:-/tmp}/legion-answer-kind.XXXXXXXX")
evidence=${ANSWER_RUNNER_EVIDENCE_DIR:-$(mktemp -d "${TMPDIR:-/tmp}/legion-answer-kind-evidence.XXXXXXXX")}
mkdir -p "$evidence"
# shellcheck source-path=SCRIPTDIR source=lib/transcript.sh
. "$root/scripts/e2e/lib/transcript.sh"
transcript_to "$evidence/transcript.log"
# shellcheck source-path=SCRIPTDIR source=lib/kind-sandbox.sh
. "$root/scripts/e2e/lib/kind-sandbox.sh"
# shellcheck source-path=SCRIPTDIR source=lib/run-verdict.sh
. "$root/scripts/e2e/lib/run-verdict.sh"
# shellcheck source-path=SCRIPTDIR source=lib/go-tests-passed.sh
. "$root/scripts/e2e/lib/go-tests-passed.sh"
# shellcheck source-path=SCRIPTDIR source=lib/answer-runner-kind-reads.sh
. "$root/scripts/e2e/lib/answer-runner-kind-reads.sh"
# shellcheck source-path=SCRIPTDIR source=lib/answer-loop-broker.sh
. "$root/scripts/e2e/lib/answer-loop-broker.sh"

started=$SECONDS
check=setup
# The failure the verdict names. Its name is this script's own: lib/start-settings.test.ts reads every
# script's variables as one namespace, and fail's message holds whatever its callers pass.
runner_failure=
resources_released=0
cluster=legion-answer-${work##*.}
cluster=${cluster,,}
pg=$cluster-pg
rig=$cluster-rig
pod=answer-daemon
daemon_port=13370
daemon_service=$pod
service_client=answer-service-client
control=${ANSWER_RUNNER_KIND_CONTROL:-0}
kind_case=${ANSWER_RUNNER_KIND_CASE:-full}
asker=answer-kind-asker
config=/etc/answer-kind/legion.yaml
state_dir=/tmp/answer-daemon
operator_file=/tmp/answer-operator-token
socket=/run/legion-answers/runner.sock
answer_volume=${socket%/*}
proxy_socket=$answer_volume/crash-proof.sock
runner_limit=$((4 * 1024 * 1024 * 1024))
hog_pid=
endpoint_watch_pid=
endpoint_events="$evidence/endpoint-watch.jsonl"
service_samples="$evidence/service-readiness.log"
disk_pid=
disk_samples="$evidence/disk-samples.tsv"
pod_ready_previous=
pod_unready_seconds=0
pod_ready_sample_at=0
service_available=
service_unavailable_us=0
service_sample_at=0
service_wait=30
service_check='service-recovery-after-oom'
unready_failure='runner never became ready; Service did not recover'
oom_check=daemon-readiness-through-oom
restart_failure='daemon restartCount changed from'
readiness_failure='daemon readiness became false during the overrun'
watch_check=watch-stops-one-answer
watch_restart_failure='runner restartCount changed from'
fault_reply='The Oh My Pi that resumes my conversation failed, so I could not answer. I passed your question to the Legion controller.'
verdict_failure_prefix='answer runner kind e2e: FAIL at'

begin() { check=$1; check_started=$SECONDS; printf '== %s\n' "$check"; }
note() { printf '   %s\n' "$*"; }
pass() { printf 'ok %s (%ss)\n' "$check" "$((SECONDS - check_started))"; }
fail() { runner_failure=$*; printf 'FAIL %s: %s\n' "$check" "$runner_failure" >&2; exit 1; }
k() { kind_k -n legion "$@"; }
exec_in() { local container=$1; shift; k exec "$pod" -c "$container" -- "$@"; }
legion() { local cmd=$1; shift; exec_in daemon legion "$cmd" --config "$config" "$@"; }
release_resources() (
  local status=$1 name
  # Missing containers and previous logs are routine, particularly in the control.
  trap - ERR
  set +e
  [ -z "$hog_pid" ] || kill "$hog_pid" 2>/dev/null
  if [ -n "$kind_kubeconfig" ]; then
    k get pod "$pod" -o yaml >"$evidence/pod-final.yaml" 2>/dev/null
    k get endpointslices -l "kubernetes.io/service-name=$daemon_service" -o yaml >"$evidence/endpointslices-final.yaml" 2>/dev/null
    for name in daemon runner; do
      k logs "$pod" -c "$name" >"$evidence/$name.log" 2>/dev/null
      k logs "$pod" -c "$name" --previous >"$evidence/$name-previous.log" 2>/dev/null
    done
  fi
  for name in nats fixturebuckets issuer broker listener dispatch model; do
    [ ! -f "$work/$name.log" ] || cp "$work/$name.log" "$evidence/$name.log"
  done
  kind_sandbox_teardown "$status" "$evidence"
  docker rm -fv "$rig" "$pg" >/dev/null 2>&1
  rm -rf -- "$work"
)
endpoint_watch_running() {
  local stat
  { IFS= read -r stat <"/proc/$1/stat"; } 2>/dev/null || return 1
  stat=${stat##*) }
  [[ ${stat%% *} != [ZX] ]]
}
stop_endpoint_watch() {
  [ -n "$endpoint_watch_pid" ] || return 0
  local watch_running=0 read_status=0
  endpoint_watch_running "$endpoint_watch_pid" && watch_running=1
  kill "$endpoint_watch_pid" 2>/dev/null || :
  # kubectl catches SIGTERM and exits 1, or 0 if its watch returns first.
  # It also exits 0 when the API server closes the watch.
  wait "$endpoint_watch_pid" 2>/dev/null || :
  # Drain events already sent by kubectl before judging the watch log.
  wait "$endpoint_reader_pid" || read_status=$?
  endpoint_watch_pid=
  [[ $watch_running == 1 && $read_status == 0 ]]
}
cleanup() {
  local rc=$?
  stop_endpoint_watch || :
  stop_disk_sampling || :
  report_pod_ready
  report_service_ready
  if [ "$resources_released" = 0 ]; then release_resources "$(run_status "$rc")" || :; fi
  note "evidence: $evidence"
  run_verdict "$rc" "answer runner kind e2e: PASS in $((SECONDS - started))s" \
    "$verdict_failure_prefix $check${runner_failure:+: $runner_failure}"
}
trap cleanup EXIT
trap 'fail "line $LINENO exited with status $?"' ERR

await() {
  local deadline=$((SECONDS + $1)) what=$2
  shift 2
  until "$@"; do
    ((SECONDS < deadline)) || fail "timed out waiting for $what"
    sleep 1
  done
}

# Prefer kubelet accounting for both filesystems. A missing or unavailable reading falls back
# independently per metric. For rootfs, du must read the overlay upperdir, not the merged image.
runner_upperdir_bytes() {
  local id=$1
  [[ $id =~ ^containerd://[[:xdigit:]]+$ ]] || return 1
  timeout 5 docker exec "$kind_node" sh -ec '
    pid=$(crictl inspect -o go-template --template "{{.info.pid}}" "$1")
    case $pid in ""|*[!0-9]*) exit 1;; esac
    upper=$(awk '"'"'$5 == "/" && / - overlay / {
      n = split($NF, options, ",")
      for (i = 1; i <= n; i++) if (options[i] ~ /^upperdir=/) print substr(options[i], 10)
    }'"'"' "/proc/$pid/mountinfo")
    [ -n "$upper" ] && du -s -B1 -- "$upper"
  ' sh "${id#containerd://}" | cut -f1
}
record_disk_sample() {
  local timestamp=$1 metric=$2 source=$3 bytes=$4
  if [[ $bytes =~ ^[0-9]+$ ]]; then
    printf '%s\t%s\t%s\t%s\n' "$timestamp" "$metric" "$source" "$bytes" >>"$disk_samples"
  fi
}
sample_disk() {
  local timestamp=$1 pod_uid=$2 snapshot summary rootfs volume id
  summary=$(k --request-timeout=2s get --raw "/api/v1/nodes/$kind_node/proxy/stats/summary" 2>/dev/null) || summary=
  rootfs=$(jq -r --arg uid "$pod_uid" '
    .pods[]? | select(.podRef.uid == $uid) | .containers[]? | select(.name == "runner") | .rootfs.usedBytes // empty
  ' <<<"$summary") || rootfs=
  volume=$(jq -r --arg uid "$pod_uid" '
    .pods[]? | select(.podRef.uid == $uid) | .volume[]? | select(.name == "answer-runner") | .usedBytes // empty
  ' <<<"$summary") || volume=
  if [[ $rootfs =~ ^[0-9]+$ ]]; then
    record_disk_sample "$timestamp" runner-rootfs kubelet-rootfs "$rootfs"
  elif snapshot=$(pod_status 2>/dev/null); then
    id=$(jq -r '.status.initContainerStatuses[]? | select(.name == "runner" and .state.running) | .containerID' <<<"$snapshot")
    rootfs=$(runner_upperdir_bytes "$id" 2>/dev/null) || rootfs=
    record_disk_sample "$timestamp" runner-rootfs du-upperdir "$rootfs"
  fi
  if [[ $volume =~ ^[0-9]+$ ]]; then
    record_disk_sample "$timestamp" engine kubelet-volume "$volume"
  else
    volume=$(k --request-timeout=2s exec "$pod" -c daemon -- du -s -B1 -- "$answer_volume/engine" 2>/dev/null | cut -f1) || volume=
    record_disk_sample "$timestamp" engine du-engine "$volume"
  fi
}
start_disk_sampling() {
  local pod_uid=$1
  : >"$disk_samples"
  (
    while [ ! -e "$work/stop-disk" ]; do
      sample_disk "$(date -u +%FT%T.%3NZ)" "$pod_uid"
      sleep 5
    done
  ) &
  disk_pid=$!
}
stop_disk_sampling() {
  [ -n "$disk_pid" ] || return 0
  : >"$work/stop-disk"
  wait "$disk_pid"
  disk_pid=
  awk -F '\t' '
    { key = $2 " (" $3 ")"; if (!(key in peak) || $4 > peak[key]) peak[key] = $4; seen[$2] = 1 }
    END {
      for (key in peak) printf "   peak disk %s: %s bytes\n", key, peak[key]
      if (!seen["runner-rootfs"]) print "   no disk sample for the runner writable layer"
      if (!seen["engine"]) print "   no disk sample for the engine directory or its volume"
      exit !(seen["runner-rootfs"] && seen["engine"])
    }
  ' "$disk_samples"
}

report_pod_ready() {
  [ -n "$pod_ready_previous" ] || return 0
  note "pod Ready=False for ${pod_unready_seconds}s in the sampled OOM window (last Ready=$pod_ready_previous)"
  pod_ready_previous=
}

report_service_ready() {
  [ -n "$service_available" ] || return 0
  local ms=$((service_unavailable_us / 1000))
  printf '   Service left the daemon out for %d.%03ds in the sampled OOM window (endpoint not ready or GET /healthz not 200)\n' \
    "$((ms / 1000))" "$((ms % 1000))"
  service_available=
}

begin prerequisites
[ "$(uname -m)" = x86_64 ] || fail 'the proof needs the amd64 kind node and worker image'
[[ $control == [0123] ]] || fail 'ANSWER_RUNNER_KIND_CONTROL must be 0, 1, 2 or 3'
[[ $kind_case == full || ( $kind_case == g1 && $control == 0 ) ]] ||
  fail 'ANSWER_RUNNER_KIND_CASE must be full, or g1 without a memory control'
for tool in docker go kubectl curl git jq awk cmp diff sha256sum timeout; do
  command -v "$tool" >/dev/null || fail "$tool is not on PATH"
done
docker info --format 'Docker cgroup v{{.CgroupVersion}}, {{.MemTotal}} bytes host memory'
if [ -z "${LEGION_E2E_KIND:-}" ]; then kind_sandbox_install_kind "$work"; fi
revision=$(git -C "$root" rev-parse HEAD)
image=$(kind_sandbox_worker_image "$revision") || fail "worker-image.yaml has not published sha-${revision:0:12}"
if [ -n "${ANSWER_RUNNER_KIND_EXPECT_IMAGE:-}" ] && [ "$image" != "$ANSWER_RUNNER_KIND_EXPECT_IMAGE" ]; then
  fail "worker image $image differs from the isolation arm's $ANSWER_RUNNER_KIND_EXPECT_IMAGE"
fi
note "worker image $image for $revision; negative control=$control"
pass

begin cluster
# The scratch directory is only used on the node to supply the driver binary read-only.
kind_sandbox_create "$cluster" "$work" "$work"
kind_sandbox_load_image "$image"
k run image-contract --restart=Never --image="$image" --image-pull-policy=Never --command -- legion version --contracts
k wait --for=jsonpath='{.status.phase}'=Succeeded pod/image-contract --timeout=90s
k logs image-contract >"$evidence/image-contract.txt"
grep -qx 'order stamped' "$evidence/image-contract.txt" || fail 'worker image has no stamped API contract'
stamp=$(awk 'BEGIN {printf "v1:"} $1 ~ /^[0-9]+$/ {printf "%s%s", sep, $1; sep=","}' "$evidence/image-contract.txt")
note "image API $(sed -n '1p' "$evidence/image-contract.txt")"
pass

build_answer_kind_driver() {
  local overlay=$work/answer-broker-overlay source=$root/packages/daemon/internal/config/answers.go
  local delta_status=0
  mkdir -m 755 "$work/driver"
  mkdir "$overlay"
  answer_broker_overlay "$source" "$overlay" || fail 'could not make the controlled kind daemon overlay'
  diff -u --label stock/config/answers.go --label controlled-fixture/config/answers.go \
    "$source" "$overlay/answers-fixture.go" >"$evidence/answer-broker-overlay.diff" || delta_status=$?
  [ "$delta_status" = 1 ] || fail "expected a stock/fixture source diff, got diff exit $delta_status"
  CGO_ENABLED=0 go -C "$root/packages/daemon" test -c -tags e2e -overlay "$overlay/overlay.json" \
    -ldflags "-X github.com/sjawhar/legion/daemon/internal/api.contractOrder=$stamp" \
    -o "$work/driver/answer-kind.test" ./internal/daemon/
}

begin binaries
build_answer_kind_driver
note 'controlled A27 fixture: only the mounted Go test driver enables brokered answers under tmux; the worker image stays stock'
# The driver leaves flag arguments to TestMain. These tests need no fixture services.
model_test_log="$evidence/model-fixture-tests.log"
test_status=0
env -u LEGION_TEST_PG_DSN "$work/driver/answer-kind.test" -test.run '^TestAnswerRunnerKindModel' \
  -test.v -test.count=1 -test.timeout=2m 2>&1 | tee "$model_test_log" || test_status=$?
missing=$(go_tests_passed "$model_test_log" \
  TestAnswerRunnerKindModelUsesNewestQuestion TestAnswerRunnerKindModelHoldsUntilReleaseOrDisconnect \
  TestAnswerRunnerKindModelWatchReleasesOnlyPeers) ||
  fail "no --- PASS line for $missing"
[ "$test_status" = 0 ] || fail "model fixture tests exited $test_status"
for service in listener dispatch dev-oidc-issuer cipherd; do
  CGO_ENABLED=0 go -C "$root/packages/envoy" build -o "$work/$service" "./cmd/$service"
done
CGO_ENABLED=0 go -C "$root/packages/envoy" build -o "$work/fixturebuckets" ./internal/testnats/cmd/fixturebuckets
CGO_ENABLED=0 GOBIN="$work" go -C "$root/packages/envoy" install github.com/nats-io/nats-server/v2@v2.15.1
note "built the daemon driver and Envoy services; $("$work/nats-server" --version)"
pass

begin services
# The run's tokens are minted here, so no token is written in this tree, and the push's leak check
# refuses a token written as a literal. The rig's container takes the two it serves by name (-e).
rig_token() { od -An -N16 -tx1 /dev/urandom | tr -d ' \n'; }
RIG_ENVOY_TOKEN=$(rig_token) RIG_DISPATCH_TOKEN=$(rig_token)
export RIG_ENVOY_TOKEN RIG_DISPATCH_TOKEN
# Use CI's pinned PostgreSQL image with pgvector and pg_textsearch, on the kind network.
# It trusts every connection: the server lives only on the run's own kind network and holds
# nothing but the run's throwaway databases, and a URL with no password is one the leak check
# passes.
pg_image=ghcr.io/cybermonklabs/legion/ci@sha256:62290c152baede4ad93807440b93898a358586f5bf1aec0a9e5f1927522c006a
docker run -d --rm --name "$pg" --network kind --cpus 2 --memory 2g \
  --tmpfs /var/lib/postgresql --shm-size=256m -e POSTGRES_HOST_AUTH_METHOD=trust "$pg_image" >/dev/null
pg_exec() { docker exec -i "$pg" psql -U postgres -v ON_ERROR_STOP=1 "$@"; }
pg_ready() { docker exec "$pg" pg_isready -h 127.0.0.1 -U postgres >/dev/null; }
await 60 'PostgreSQL TCP' pg_ready
[[ $(pg_exec -d postgres -Atc "SELECT count(*) FROM pg_available_extensions WHERE name IN ('vector', 'pg_textsearch')") == 2 ]] ||
  fail 'the proof database must provide vector and pg_textsearch'
[[ $(pg_exec -d postgres -Atc 'SHOW shared_preload_libraries') == *pg_textsearch* ]] ||
  fail 'the proof database must preload pg_textsearch'
for db in legion dispatch sessions broker; do pg_exec -c "CREATE DATABASE $db"; done
pg_exec -d dispatch -c 'CREATE EXTENSION IF NOT EXISTS vector'
container_ip() { docker inspect -f '{{(index .NetworkSettings.Networks "kind").IPAddress}}' "$1"; }
pg_base=postgres://postgres@$(container_ip "$pg"):5432

# Inside this isolated network namespace the services can share their local listener and issuer
# addresses, as in answer-loop.sh. Kind pods reach the container's bridge IP. Only the driver
# uses the loopback ports Docker publishes. No GitHub webhook is needed for a stopped-agent send.
rig_entry=$root/scripts/e2e/lib/answer-runner-kind-rig.sh
# Dispatch creates its signing key under HOME; the mounted directory is owned by the rig UID.
# DATABASE_URL goes to docker by name from its environment, as the two tokens do, since every
# process of the host can read an argument (docs/lib/source-scan.md).
mkdir -m 700 "$work/home"
DATABASE_URL="$pg_base/dispatch?sslmode=disable" BROKER_DATABASE_URL="$pg_base/broker?sslmode=disable" \
  docker run -d --rm --name "$rig" --network kind --cpus 2 --memory 2g --user "$(id -u):$(id -g)" \
  -v "$work:/rig" -v "$rig_entry:/start-rig:ro" -e HOME=/rig/home \
  -e DATABASE_URL -e BROKER_DATABASE_URL -e RIG_ENVOY_TOKEN -e RIG_DISPATCH_TOKEN \
  -p 127.0.0.1::8080 -p 127.0.0.1::8081 -p 127.0.0.1::9080 \
  "$kind_busybox" sh /start-rig >/dev/null
rig_ip=$(container_ip "$rig")
rig_url() { printf 'http://%s' "$(docker port "$rig" "$1/tcp")"; }
listener=$(rig_url 8080)
dispatch=$(rig_url 8081)
model=$(rig_url 9080)
request() { curl -fsS --max-time 5 "$@"; }
envoy() {
  printf 'Authorization: Bearer %s\n' "$RIG_ENVOY_TOKEN" | request -H @- -H 'Content-Type: application/json' "$@"
}
dispatch_human() {
  request -X "$1" -H 'X-Dispatch-User: kind-proof' -H 'Content-Type: application/json' \
    --data "$3" "$dispatch/api/v1/$2"
}
await 120 Dispatch request "$dispatch/api/v1"
await 30 'Envoy registry' envoy "$listener/v1/sessions"
await 30 'model and reply observer' request "$model/healthz"
register_asker() {
  local payload
  payload=$(jq -cn --arg s "$asker" '{session_id:$s,topics:[],dir:"/tmp",title:"A27 asker",capabilities:["steer"],driving:true,client_instance_id:"a27",delivery:{consumer:true,epoch:"a27"}}')
  envoy --data "$payload" "$listener/v1/interests/subscribe" | jq -e '.delivery.mode == "consumer"' >/dev/null
}
register_asker || fail 'Envoy did not give the asker a session consumer'
dispatch_human POST projects '{"key":"A27","name":"Answer runner kind"}' >/dev/null
dispatch_human PUT projects/A27/default-repository '{"repo":"acme/widgets"}' >/dev/null
note "real Dispatch/listener/broker/NATS on the kind network at $rig_ip; separate Dispatch, broker, daemon and session databases"
pass

begin daemon-pod
limit=8Gi
target=runner
socket_config="  runner_socket: $socket"
if [ "$control" = 0 ]; then socket_config="  runner_socket: $proxy_socket"; fi
daemon_entry=/proof/answer-kind.test
answer_seconds=300 # 90s to reach the barrier, up to 135s to grow, and room for the held peers.
watch_arg=
if [ "$control" = 2 ]; then watch_arg=', --memory-watch=false'; fi
if [ "$control" = 1 ]; then
  limit=4Gi
  target=daemon
  socket_config=
  answer_seconds=180
  # Simulate the host launch path only in the control. Production refuses to answer inside a
  # pod with no runner socket when it sees KUBERNETES_SERVICE_HOST.
  daemon_entry="env -u KUBERNETES_SERVICE_HOST $daemon_entry"
fi
cat >"$evidence/legion.yaml" <<EOF
project: A27
bind: 0.0.0.0
port: $daemon_port
state_dir: $state_dir
operator_token_file: $operator_file
postgres_dsn: $pg_base/legion?sslmode=disable
envoy_url: http://$rig_ip:8080
envoy_token_file: /etc/answer-kind/envoy-token
nats_urls: [nats://$rig_ip:4222]
dispatch_url: http://$rig_ip:8081
dispatch_token_broker: true
dispatch_token_file: /etc/answer-kind/dispatch-token
projects: {A27: {}}
gates: {design: off}
github_apps:
  implement: {app_id: "1", private_key: unused-fixture-key}
  review: {app_id: "2", private_key: unused-fixture-key}
worker_wakes_per_minute: 0
runtime:
  tmux:
    session_store: postgres
    session_dsn_file: /etc/answer-kind/sessions-dsn
answers:
$socket_config
  routes_file: /home/legion/.omp/profiles/legion/agent/models.yml
  providers:
    anthropic: {base_url: "http://$rig_ip:9080/answer", api_key_file: /etc/answer-kind/model-key}
  prices:
    anthropic/claude-sonnet-5-5: {input: 1, output: 1, cache_write: 1, cache_read: 1}
  bounds: {concurrent: 4, answer_seconds: $answer_seconds}
EOF
cat >"$work/models.yml" <<EOF
providers:
  anthropic:
    baseUrl: http://$rig_ip:9080/pane
    auth: apiKey
    api: anthropic-messages
    apiKey: '!cat /etc/answer-kind/model-key'
    models:
      - {id: claude-sonnet-5-5, name: claude-sonnet-5-5, reasoning: false, input: [text], contextWindow: 200000, maxTokens: 8192}
EOF
{
  printf 'startup:\n  setupWizard: false\n'
  printf 'defaultThinkingLevel: off\nenabledModels: [anthropic/claude-sonnet-5-5]\nmodelRoles:\n'
  for role in default smol slow vision plan commit tiny task advisor review oracle deep; do
    printf '  %s: anthropic/claude-sonnet-5-5\n' "$role"
  done
} >"$work/config.yml"
mkdir -m 700 "$work/credentials"
(
  umask 077
  rig_token >"$work/credentials/operator-token"
  printf '%s\n' "$RIG_ENVOY_TOKEN" >"$work/credentials/envoy-token"
  printf '%s\n' "$RIG_DISPATCH_TOKEN" >"$work/credentials/dispatch-token"
  install -m 600 "$work/kind-daemon-subject" "$work/credentials/broker-daemon-subject"
  rig_token >"$work/credentials/model-key"
  printf '%s/sessions?sslmode=disable\n' "$pg_base" >"$work/credentials/sessions-dsn"
)
k create configmap answer-settings --from-file="$evidence/legion.yaml" --from-file="$work/models.yml" --from-file="$work/config.yml"
k create secret generic daemon-tokens --from-file="$work/credentials/operator-token" \
  --from-file="$work/credentials/envoy-token" --from-file="$work/credentials/dispatch-token" \
  --from-file="$work/credentials/broker-daemon-subject"
k create secret generic answer-files --from-file="$work/credentials/sessions-dsn" --from-file="$work/credentials/model-key"
cat >"$evidence/service.yaml" <<EOF
apiVersion: v1
kind: Service
metadata:
  name: $daemon_service
spec:
  type: ClusterIP
  selector: {legion.dev/project: a27}
  ports:
  - {port: $daemon_port, targetPort: $daemon_port}
EOF
k create -f "$evidence/service.yaml"
if [[ $control == [03] ]]; then
  service_ip=$(k get service "$daemon_service" -o jsonpath='{.spec.clusterIP}')
  # Use curl from the already loaded worker image in a separate pod, not a hairpin from the
  # backend pod or a port-forward that would bypass the Service's ClusterIP.
  k create -f - <<EOF
apiVersion: v1
kind: Pod
metadata:
  name: $service_client
spec:
  automountServiceAccountToken: false
  containers:
  - name: client
    image: $image
    imagePullPolicy: Never
    command: [sleep, infinity]
    resources:
      limits: {cpu: 100m, memory: 64Mi}
EOF
  k wait --for=condition=Ready "pod/$service_client" --timeout=90s
fi
{
cat <<EOF
apiVersion: v1
kind: Pod
metadata:
  name: $pod
  labels: {legion.dev/project: a27}
spec:
  automountServiceAccountToken: false
  securityContext: {runAsUser: 1000, runAsGroup: 1000, fsGroup: 1000}
EOF
if [ "$control" != 1 ]; then
cat <<EOF
  initContainers:
  - name: runner
    restartPolicy: Always
    image: $image
    imagePullPolicy: Never
    command: [legion, answer-runner, --socket, $socket$watch_arg]
EOF
if [ "$control" = 3 ]; then
cat <<EOF
    readinessProbe:
      exec: {command: [/bin/false]}
      periodSeconds: 1
      failureThreshold: 1
EOF
fi
cat <<EOF
    resources:
      requests: {memory: 4Gi}
      limits: {memory: 4Gi}
    volumeMounts:
    - {name: answer-runner, mountPath: /run/legion-answers}
    - {name: answer-files, mountPath: /etc/answer-kind, readOnly: true}
    - {name: driver, mountPath: /proof, readOnly: true}
EOF
fi
if [ "$control" = 0 ]; then
cat <<EOF
  - name: proof-proxy
    restartPolicy: Always
    image: $image
    imagePullPolicy: Never
    command: [/proof/answer-kind.test, proof-proxy, $proxy_socket, $socket]
    startupProbe:
      exec: {command: [/usr/bin/test, -S, $proxy_socket]}
      periodSeconds: 1
      failureThreshold: 15
    resources:
      limits: {memory: 128Mi}
    volumeMounts:
    - {name: answer-runner, mountPath: /run/legion-answers}
    - {name: driver, mountPath: /proof, readOnly: true}
EOF
fi
cat <<EOF
  containers:
  - name: daemon
    image: $image
    imagePullPolicy: Never
    command: [bash, -ec]
    args:
    - |
      # The operator CLI refuses a token readable by the group or other users.
      install -m 600 /etc/answer-kind/operator-token "$operator_file"
      agent=\$HOME/.omp/profiles/legion/agent
      mkdir -p "\$agent"
      cp /etc/answer-kind/models.yml /etc/answer-kind/config.yml "\$agent/"
      omp plugin install /opt/legion/pi-envoy
      omp plugin install /opt/legion/pi-legion
      PATH="$state_dir/bin:\$PATH" exec $daemon_entry proof-daemon
    env:
    - {name: ANSWER_KIND_CONFIG, value: $config}
    - {name: AGENT_SECRETS_URL, value: "http://$rig_ip:13380"}
    - {name: AGENT_SECRETS_MACHINE_IDENTITY, value: kubernetes}
    - {name: AGENT_SECRETS_MACHINE_TOKEN_FILE, value: /etc/answer-kind/broker-daemon-subject}
    - {name: LEGION_GH_PATH, value: /usr/local/bin/gh}
    - {name: PUBLIC_LEAK_CHECK, value: /bin/false}
EOF
if [ "$control" != 1 ]; then
  printf '    - {name: LEGION_OMP_PATH, value: /proof/omp}\n'
fi
cat <<EOF
    readinessProbe:
      httpGet: {path: /healthz, port: $daemon_port}
      periodSeconds: 1
      timeoutSeconds: 1
      failureThreshold: 1
    resources:
      requests: {memory: 512Mi}
      limits: {memory: $limit}
    volumeMounts:
    # One projected volume holds every file under /etc/answer-kind: a subPath file mount inside a
    # projected volume's directory fails at container start ("not a directory").
    # The runner mounts answer-files at the same paths, so both containers name the same files.
    - {name: settings, mountPath: /etc/answer-kind, readOnly: true}
    - {name: driver, mountPath: /proof, readOnly: true}
    - {name: daemon-state, mountPath: $state_dir}
EOF
if [ "$control" != 1 ]; then
  printf '    - {name: answer-runner, mountPath: /run/legion-answers}\n'
fi
cat <<EOF
  volumes:
  - name: daemon-state
    emptyDir: {}
  - name: driver
    hostPath: {path: /var/local-path-provisioner/driver, type: Directory}
  - name: settings
    projected:
      sources:
      - configMap: {name: answer-settings}
      - secret: {name: daemon-tokens}
      - secret: {name: answer-files}
  - name: answer-files
    secret: {secretName: answer-files}
EOF
if [ "$control" != 1 ]; then
  printf '  - name: answer-runner\n    emptyDir: {sizeLimit: 2Gi}\n'
fi
} >"$evidence/pod.yaml"
k create -f "$evidence/pod.yaml"
if [ "$control" = 3 ]; then
  # A native sidecar starts the next container without waiting for its readiness probe.
  k wait --for=jsonpath='{.status.containerStatuses[?(@.name=="daemon")].ready}'=true "pod/$pod" --timeout=180s
else
  k wait --for=condition=Ready "pod/$pod" --timeout=180s
fi
k logs "$pod" -c daemon | jq -Rse 'split("\n") | any(.[] | fromjson?; .msg == "answers: Oh My Pi")' >/dev/null ||
  fail 'daemon is healthy but its boot log does not show an attached answer loop'

# Each exec's cgroup resolves at its container's private mount root on kind/containerd.
cgroup() {
  # shellcheck disable=SC2016 # expand inside the container
  exec_in "$1" sh -ec 'if [ -r /sys/fs/cgroup/"$1" ]; then p=/sys/fs/cgroup/$1; else p=/sys/fs/cgroup/memory/$2; fi; printf "%s " "${p##*/}"; cat "$p"' sh "$2" "$3"
}
daemon_memory=$(cgroup daemon memory.max memory.limit_in_bytes)
[ "${daemon_memory#* }" = "$(( ${limit%Gi} * 1024 * 1024 * 1024 ))" ] || fail "wrong daemon cgroup limit: $daemon_memory"
if [ "$control" != 1 ]; then
  runner_memory=$(cgroup runner memory.max memory.limit_in_bytes)
  [ "${runner_memory#* }" = "$runner_limit" ] || fail "wrong runner cgroup limit: $runner_memory"
else
  runner_memory='absent (negative control)'
fi
note "daemon limit: $limit ($daemon_memory); runner limit: $runner_memory"
pass

begin stopped-sessions
# Like answer-loop.sh, use the operator routes on Dispatch issues without the legion label.
# The GitHub fixture supplies repository metadata. Seed one local, colocated Git/jj clone
# without a remote, then give each issue a checked-out workspace of that same clone.
exec_in daemon sh -ec 'printf "Reply in one line. Do not call any tools.\n" >/tmp/answer-prompt'
clone=$state_dir/repos/github.com/acme/widgets
# shellcheck disable=SC2016 # expand inside the daemon container
exec_in daemon sh -ec '
  mkdir -p "$1"
  cd "$1"
  git init -q --initial-branch=main
  git -c user.name=Fixture -c user.email=fixture@example.invalid commit --allow-empty -qm seed
  JJ_USER=Fixture JJ_EMAIL=fixture@example.invalid jj git init --colocate .
' sh "$clone"
prepare_workspace() {
  local name=${1,,}
  # shellcheck disable=SC2016 # expand inside the daemon container
  exec_in daemon sh -ec '
    export JJ_USER=Fixture JJ_EMAIL=fixture@example.invalid
    mkdir -p "${2%/*}"
    cd "$1"
    jj workspace add "$2" --name "$3" --revision main --sparse-patterns empty -R "$1"
    cd "$2"
    jj sparse reset -R "$2"
  ' sh "$clone" "$state_dir/workspaces/acme/widgets/$name" "$name"
}
claims() { legion claims "$@" --operator-token-file "$operator_file"; }
claim_rows() { claims list --json; }
four_idle() { claim_rows | jq -e '[.claims[] | select(.state == "idle" and .pending == null and (.session | length > 0))] | length == 4' >/dev/null; }
four_stopped() { claim_rows | jq -e '[.claims[] | select(.state == "suspended" and (.session | length > 0))] | length == 4' >/dev/null; }
for n in {1..4}; do
  issue=$(dispatch_human POST issues "{\"project\":\"A27\",\"title\":\"Answer session $n\",\"force\":true}" | jq -er .key)
  prepare_workspace "$issue"
  claims spawn --json --tree "$issue" --issue "$issue" --role architect --prompt-file /tmp/answer-prompt \
    --task "Complete seed turn $n without a tool call." >/dev/null
done
await 240 'four real Oh My Pi seed turns to finish' four_idle
mapfile -t tokens < <(claim_rows | jq -r '.claims[] | .token')
for token in "${tokens[@]}"; do claims suspend --claim "$token" >/dev/null; done
await 60 'the daemon to suspend all four claims' four_stopped
claim_rows | jq -c '[.claims[] | {token, session, state, sessionFile}]' >"$evidence/stopped.json"
mapfile -t sessions < <(jq -er '.[].session' "$evidence/stopped.json")
[ "${#sessions[@]}" = 4 ] || fail 'expected four stopped sessions'
while IFS=$'\t' read -r session file; do
  saved=$(pg_exec -d sessions -At -v "file=$file" <<'SQL'
SELECT position('A27 seed turn complete.' IN coalesce(string_agg(content, '' ORDER BY start_offset), '')) > 0
FROM (
  SELECT 0 AS start_offset, content FROM omp_session_files WHERE path = :'file'
  UNION ALL
  SELECT start_offset, content FROM omp_session_files_parts WHERE path = :'file'
) AS parts;
SQL
  )
  [ "$saved" = t ] || fail "stopped session $session did not persist its model turn in PostgreSQL"
done < <(jq -er '.[] | [.session, .sessionFile] | @tsv' "$evidence/stopped.json")
registry_gone() {
  local code
  code=$(envoy -o /dev/null -w '%{http_code}' "$listener/v1/registry/$1" 2>/dev/null) || :
  [ "$code" = 404 ]
}
for session in "${sessions[@]}"; do await 120 "Envoy to read stopped session $session as gone" registry_gone "$session"; done
note "stopped sessions: ${sessions[*]}"
pass

# The barrier reads four distinct active model requests, not just four accepted sends. A marker
# and Envoy event ID are kept for every question, including the single post-restart question.
declare -A events=()
ask_batch() {
  local batch=$1 count=$2 i id payload
  register_asker
  for ((i=0; i<count; i++)); do
    id=A27-$batch-$((i + 1))
    payload=$(jq -cn --arg s "${sessions[i]}" --arg from "$asker" --arg id "$id" \
      '{target_session:$s,source_session:$from,source:"agent",message:("Can you answer " + $id + "?"),idempotency_key:$id}')
    events[$id]=$(envoy --data "$payload" "$listener/v1/messages/send" | jq -er '.event_id | strings | select(length>0)')
    note "$id: Envoy event ${events[$id]}, stopped session ${sessions[i]}"
  done
}
four_in_flight() {
  request "$model/calls" | jq -e --arg prefix "A27-$1-" \
    '[to_entries[] | select(.key | startswith($prefix)) | .value] | length == 4 and all(.active == 1 and .total == 1)' >/dev/null
}
reply_rows() {
  request "$model/replies" | jq -c --arg event "${events[$1]}" '[.[] | select(.in_reply_to == $event)] | unique_by(.event_id)'
}
reply_arrived() { reply_rows "$1" | jq -e 'length > 0' >/dev/null; }
assert_reply() {
  local id=$1 expected=$2 replies
  await 60 "the reply to $id" reply_arrived "$id"
  replies=$(reply_rows "$id")
  jq -e --arg text "$expected" 'length == 1 and (.[0] | (.payload // .payload_summary) | contains($text))' <<<"$replies" >/dev/null ||
    fail "$id did not receive exactly one reply containing '$expected': $replies"
  note "$id: $(jq -r '.[0] | .payload // .payload_summary' <<<"$replies")"
}

runner_child_stat() {
  # An exec failure is not evidence that the child is absent. Read the runner's PID namespace.
  exec_in runner sh -ec '
    if [ ! -e "/proc/$1/stat" ]; then printf "%s\n" absent; exit 0; fi
    if ! IFS= read -r line <"/proc/$1/stat"; then exit 1; fi
    fields=${line##*) }
    set -- $fields
    [ "$#" -ge 20 ]
    printf "%s %s\n" "$1" "${20}"
  ' sh "$1"
}
runner_match_exit() {
  local pid=$1 ticks=$2 stat actual_state actual_ticks
  stat=$(runner_child_stat "$pid") || return 2
  [ "$stat" = absent ] && return 0
  read -r actual_state actual_ticks <<<"$stat"
  [[ $actual_state =~ ^[A-Za-z]$ && $actual_ticks =~ ^[1-9][0-9]*$ ]] || return 2
  [[ $actual_ticks != "$ticks" ]]
}

post_kind_rule() {
  local body
  body=$(jq -cn --arg id "$1" --arg action "$2" --arg token "$3" '{id:$id,action:$action,claim:$token}')
  exec_in daemon sh -ec '
    printf "%s\n" "$2" >"$1/answer-kind-rule-request.tmp"
    mv "$1/answer-kind-rule-request.tmp" "$1/answer-kind-rule-request"
  ' sh "$state_dir" "$body"
}
read_kind_rule() {
  local id=$1 file=$2
  exec_in daemon cat "$state_dir/answer-kind-rule-response" >"$file" 2>/dev/null &&
    jq -e --arg id "$id" '.id == $id and (.error | type) == "string"' "$file" >/dev/null
}

if [[ $control == 0 && $kind_case == full ]]; then
  begin runner-child-before-resume
  cancel_session=${sessions[0]}
  cancel_token=$(jq -er --arg s "$cancel_session" '.[] | select(.session == $s) | .token' "$evidence/stopped.json")
  ask_batch cancel 1
  cancel_call_held() {
    request "$model/calls" | jq -e '.["A27-cancel-1"] == {active:1,total:1}' >/dev/null
  }
  await 90 'the real RPC child to make the held model call' cancel_call_held
  cancel_child=$(exec_in runner cat "$answer_volume/cancel-child")
  [[ $cancel_child =~ ^[1-9][0-9]*$ ]] || fail 'the fixture did not identify the real child'
  cancel_stat=$(runner_child_stat "$cancel_child")
  read -r cancel_state cancel_ticks <<<"$cancel_stat"
  [[ $cancel_state =~ ^[A-Za-z]$ && $cancel_ticks =~ ^[1-9][0-9]*$ ]] || fail 'the held child has no kernel start identity'
  printf '%s %s\n' "$cancel_child" "$cancel_ticks" >"$evidence/cancel-child.txt"
  # Deliberately emit a premature frame, then ask the same kernel reader used after resume.
  jq -cn --argjson pid "$cancel_child" --arg ticks "$cancel_ticks" \
    '{msg:"answers: RPC child exited",child_kind:"omp",pid:$pid,process_start_ticks:$ticks,exit_status:0}' \
    >"$evidence/cancel-premature-frame.json"
  premature_status=0
  runner_match_exit "$(jq -er .pid "$evidence/cancel-premature-frame.json")" \
    "$(jq -er .process_start_ticks "$evidence/cancel-premature-frame.json")" || premature_status=$?
  [ "$premature_status" = 1 ] || fail "the kernel reader accepted the premature frame or failed to read: $premature_status"

  exec_in runner sh -ec 'kill -STOP "$1"' sh "$cancel_child"
  k logs "$pod" -c daemon >"$evidence/cancel-before.log"
  cancel_offset=$(wc -l <"$evidence/cancel-before.log")
  claims resume --claim "$cancel_token" >"$evidence/cancel-resume.out" 2>"$evidence/cancel-resume.err" &
  cancel_resume_job=$!
  cancel_log() {
    k logs "$pod" -c daemon | tail -n "+$((cancel_offset + 1))" >"$evidence/cancel-daemon.log"
  }
  cancel_requested() {
    cancel_log && jq -e -s --arg s "$cancel_session" \
      'any(.[]; .msg == "answers: stopping runner child" and .session == $s)' \
      "$evidence/cancel-daemon.log" >/dev/null
  }
  await 15 'the daemon to request cancellation during resume' cancel_requested
  cancel_held_stat=$(runner_child_stat "$cancel_child")
  [ "$cancel_held_stat" = "T $cancel_ticks" ] || fail "child was not held through attempted launch: $cancel_held_stat"
  jq -e -s --arg c "$cancel_token" 'all(.[]; .msg != "supervise: launched" or .claim != $c)' \
    "$evidence/cancel-daemon.log" >/dev/null || fail 'the worker launched while the exact old child was still held'
  exec_in runner sh -ec 'kill -CONT "$1"' sh "$cancel_child"
  wait "$cancel_resume_job" || fail 'normal worker resume did not pass after the child exited'
  cancel_finished() {
    cancel_log && jq -e -s --arg c "$cancel_token" \
      'any(.[]; .msg == "supervise: launched" and .claim == $c and .resumed == true)' \
      "$evidence/cancel-daemon.log" >/dev/null
  }
  await 60 'worker launch on the same claim' cancel_finished
  jq -e -s --arg s "$cancel_session" --arg c "$cancel_token" --argjson pid "$cancel_child" --arg ticks "$cancel_ticks" '
    [to_entries[] | select(.value.msg == "answers: RPC child exited" and .value.session == $s and
      .value.child_kind == "omp" and .value.pid == $pid and .value.process_start_ticks == $ticks and
      (.value.exit_status | type) == "number") | .key] as $exit |
    [to_entries[] | select(.value.msg == "supervise: launched" and .value.claim == $c) | .key] as $launch |
    ($exit | length) == 1 and ($launch | length) == 1 and $exit[0] < $launch[0]
  ' "$evidence/cancel-daemon.log" >/dev/null || fail 'the exact runner frame was missing or did not precede the matching worker launch'
  runner_match_exit "$cancel_child" "$cancel_ticks" || fail 'the kernel still reports the same child after resume'
  post_kind_rule suspend-for-oom suspend "$cancel_token"
  await 60 'the rule to stop the resumed claim' read_kind_rule suspend-for-oom "$evidence/suspend-for-oom.json"
  jq -e '.error == ""' "$evidence/suspend-for-oom.json" >/dev/null || fail 'the fixture suspension failed'
  await 60 'the resumed claim to stop again' four_stopped
  await 120 'the resumed session to leave the listener' registry_gone "$cancel_session"
  pass
fi

pod_status() { k --request-timeout=2s get pod "$pod" -o json; }
restart_count() {
  jq -er --arg container "$1" '[.status.containerStatuses[]?, .status.initContainerStatuses[]?] | .[] | select(.name == $container) | .restartCount'
}
daemon_restarted() {
  local status
  status=$(pod_status) || return 1
  [[ $(restart_count daemon <<<"$status") == "$((old_daemon_restarts + 1))" &&
    $(restart_count runner <<<"$status") == "$old_runner_restarts" ]] || return 1
  jq -e 'any(.status.containerStatuses[]; .name == "daemon" and .ready == true)' <<<"$status" >/dev/null
}
oom_reason() {
  jq -r --arg name "$target" '.status.initContainerStatuses[]? | select(.name == $name)
    | .lastState.terminated.reason // .state.terminated.reason // "unknown"'
}
check_oom_group() {
  local group
  if [[ $daemon_memory == memory.max\ * ]]; then
    group=$(exec_in "$target" cat /sys/fs/cgroup/memory.oom.group)
    [ "$group" = 1 ] || fail "$target memory.oom.group=$group; kind must group-kill the container on a cgroup OOM"
  fi
}
read_restart_baselines() {
  snapshot=$(pod_status)
  daemon_before=$(restart_count daemon <<<"$snapshot")
  target_before=$(restart_count "$target" <<<"$snapshot")
  [[ $daemon_before == 0 && $target_before == 0 ]] || fail "containers restarted before the injection: daemon=$daemon_before target=$target_before"
}
sample_daemon() {
  local current=$1 pod_ready=${2:-} ready restarts target_restarts
  restarts=$(restart_count daemon <<<"$current") || fail 'could not read daemon restartCount'
  target_restarts=$(restart_count "$target" <<<"$current") || fail "could not read $target restartCount"
  ready=$(jq -er '.status.containerStatuses[] | select(.name == "daemon") | .ready | booleans | tostring' <<<"$current") ||
    fail 'could not read daemon readiness'
  printf '%s %sdaemon.ready=%s daemon.restartCount=%s target.restartCount=%s\n' "$(date -u +%FT%T.%3NZ)" \
    "${pod_ready:+pod.Ready=$pod_ready }" "$ready" "$restarts" "$target_restarts" | tee -a "$evidence/readiness.log"
  [ "$restarts" = "$daemon_before" ] || fail "$restart_failure $daemon_before to $restarts"
  [ "$ready" = true ] || fail "$readiness_failure"
}
start_endpoint_watch() {
  local fd
  exec {fd}< <(watch_service_endpoints "$kind_kubeconfig" "$kind_context" "$daemon_service" \
    2>"$evidence/endpoint-watch-errors.log")
  endpoint_watch_pid=$!
  record_service_endpoint_events "$pod_uid" <&"$fd" >"$endpoint_events" \
    2>>"$evidence/endpoint-watch-errors.log" &
  endpoint_reader_pid=$!
  exec {fd}<&-
}
health_status() {
  local code
  code=$(timeout 2s kubectl --kubeconfig "$kind_kubeconfig" --context "$kind_context" -n legion exec "$service_client" -c client -- \
    curl -q --noproxy '*' -sS --max-time 0.6 -o /dev/null -w '%{http_code}' "http://$1:$daemon_port/healthz" \
    2>>"$evidence/service-probe-errors.log") || :
  service_http_status "$code"
}
sample_service() {
  local current=$1 uid slices runner_status now
  uid=$(jq -er '.metadata.uid | strings | select(length > 0)' <<<"$current") || fail 'could not read the daemon pod UID'
  runner_status=$(jq -er '
    .status.initContainerStatuses[] | select(.name == "runner" and (.ready | type == "boolean"))
    | [(.started == true and .state.running != null), .ready, .restartCount] | @tsv
  ' <<<"$current") || fail 'could not read the runner container status'
  read -r runner_started runner_ready runner_restarts <<<"$runner_status"
  slices=$(k --request-timeout=2s get endpointslices -l "kubernetes.io/service-name=$daemon_service" -o json) ||
    fail 'could not read the daemon Service EndpointSlices'
  endpoint_ready=$(jq -er --arg uid "$uid" '
    any(.items[].endpoints[]?; .targetRef.uid == $uid and .conditions.ready == true) | tostring
  ' <<<"$slices") || fail 'could not read the daemon endpoint readiness'
  service_http=$(health_status "$service_ip") || fail 'no HTTP status from the Service probe; see service-probe-errors.log'
  now=${EPOCHREALTIME/./}
  if [ "$service_available" = false ]; then
    service_unavailable_us=$((service_unavailable_us + now - service_sample_at))
  fi
  service_available=false
  if [[ $endpoint_ready == true && $service_http == 200 ]]; then
    service_available=true
  fi
  service_sample_at=$now
  printf '%s runner.ready=%s runner.started=%s runner.restartCount=%s endpoint.ready=%s GET /healthz HTTP %s\n' \
    "$(date -u +%FT%T.%3NZ)" "$runner_ready" "$runner_started" "$runner_restarts" "$endpoint_ready" "$service_http" |
    tee -a "$service_samples"
  if [[ $control == 3 && ( $runner_ready != false || $endpoint_ready != false || $service_http == 200 ) ]]; then
    fail 'expected the runner and endpoint to stay unready and the Service GET /healthz not to answer 200'
  fi
}
sample_oom() {
  local ready now=$SECONDS
  pod_sample_at=${EPOCHREALTIME/./}
  ready=$(jq -er '
    [.status.conditions[]? | select(.type == "Ready") | .status]
    | select(length == 1) | .[0] | select(. == "True" or . == "False" or . == "Unknown")
  ' <<<"$1") || fail 'could not read the pod Ready condition'
  if [ "$pod_ready_previous" = False ]; then
    pod_unready_seconds=$((pod_unready_seconds + now - pod_ready_sample_at))
  fi
  pod_ready_previous=$ready pod_ready_sample_at=$now
  sample_daemon "$1" "$ready"
  if [[ $control == [03] ]]; then sample_service "$1"; fi
}
sample_next_oom() {
  # Read on a one-second cadence; time spent on the probes counts toward the interval.
  sleep 1 &
  local tick=$!
  snapshot=$(pod_status) || fail 'could not sample pod status during the overrun'
  sample_oom "$snapshot"
  wait "$tick"
}
inspect_controller() {
  local batch=$1 count=$2 file=$3 reason=${4:-omp_failed} i id
  legion state --json >"$file" || return 1
  for ((i=0; i<count; i++)); do
    id=A27-$batch-$((i + 1))
    jq -e --arg s "${sessions[i]}" --arg ref "envoy:${events[$id]}" --arg reason "$reason" \
      '[.questionsForController[] | select(.session == $s and .ref == $ref and .reason == $reason)] | length == 1' \
      "$file" >/dev/null || return 1
  done
}

if [ "$kind_case" = full ]; then
if [[ $control == [02] ]]; then
  snapshot=$(pod_status)
  pod_uid=$(jq -er '.metadata.uid | strings | select(length > 0)' <<<"$snapshot")
  start_disk_sampling "$pod_uid"
elif [ "$control" = 1 ]; then
  note 'no engine volume or runner writable layer in the no-sidecar control'
fi

if [[ $control == [01] ]]; then
begin four-concurrent-answers
ask_batch four 4
await 90 'four concurrent model requests' four_in_flight four
request "$model/calls" | tee "$evidence/concurrent.json"
# shellcheck disable=SC2016 # expand inside the container
exec_in daemon bash -c '
  for p in /proc/[0-9]*; do
    exe=$(readlink "$p/exe" 2>/dev/null) || continue
    printf "%s %s " "$exe" "${p##*/}"
    tr "\000" " " <"$p/cmdline" 2>/dev/null || :
    printf "\n"
  done
' | tee "$evidence/daemon-processes.txt"
if [ "$control" = 0 ]; then
  if grep -Eq '^/opt/omp/bin/omp[[:space:]]' "$evidence/daemon-processes.txt"; then fail 'Oh My Pi runs in the daemon'; fi
else
  grep -Eq '^/opt/omp/bin/omp[[:space:]]' "$evidence/daemon-processes.txt" || fail 'the control did not move Oh My Pi into the daemon'
fi
register_asker
request -X POST "$model/release"
for n in {1..4}; do assert_reply "A27-four-$n" "Answered A27-four-$n"; done
peak=$(cgroup "$target" memory.peak memory.max_usage_in_bytes)
bytes=${peak#* }
if [[ ! $bytes =~ ^[1-9][0-9]*$ ]] || ((bytes >= runner_limit)); then
  fail "$target peak is not below 4Gi: $peak"
fi
note "$target cgroup peak for the four answers (bytes): $peak"
pass
fi

watch_sample() {
  local current=$1 count exit_reason
  sample_daemon "$current"
  count=$(restart_count runner <<<"$current")
  if [ "$count" != "$target_before" ]; then
    exit_reason=$(oom_reason <<<"$current")
    fail "$watch_restart_failure $target_before to $count ($exit_reason)"
  fi
}
growth_started() {
  local pgid
  pgid=$(k --request-timeout=2s exec "$pod" -c daemon -- cat "$answer_volume/watch-growth" 2>/dev/null) || return 1
  [[ $pgid =~ ^[1-9][0-9]*$ ]] || return 1
  printf '%s\n' "$pgid" >"$evidence/watch-growth-pgid.txt"
}
watch_peers_held() {
  request "$model/calls" | jq -e '[.["A27-watch-2"], .["A27-watch-3"], .["A27-watch-4"]]
    | all(.active == 1 and .total == 1)' >/dev/null
}
watch_target_stopped() {
  local log
  # A kernel OOM can close the model call before Kubernetes reports the new restartCount.
  # Keep sampling unless the runner itself logged the stop.
  reply_arrived A27-watch-1 || return 1
  log=$(k --request-timeout=2s logs "$pod" -c runner) || return 1
  grep -F 'memory watch: stopped group=' <<<"$log" >"$evidence/watch-stops.log"
}
watch_peer_replies_arrived() {
  reply_arrived A27-watch-2 && reply_arrived A27-watch-3 && reply_arrived A27-watch-4
}
await_with_watch_sample() {
  local deadline=$((SECONDS + $1)) what=$2 current
  shift 2
  while :; do
    current=$(pod_status) || fail 'could not sample pod status during watch leg'
    watch_sample "$current"
    if "$@"; then return; fi
    (( SECONDS < deadline )) || fail "timed out waiting for $what"
    sleep 1
  done
}

if [[ $control == [02] ]]; then
  begin "$watch_check"
  [[ $runner_memory == memory.max\ * ]] || fail 'the runner memory watch needs cgroup v2'
  check_oom_group
  read_restart_baselines
  watch_sample "$snapshot"
  if [ "$control" = 2 ]; then
    runner_log=$(k logs "$pod" -c runner)
    grep -Fq 'memory watch: off reason=--memory-watch=false' <<<"$runner_log" ||
      fail 'runner did not log that the flag disabled the watch'
  fi
  ask_batch watch 4
  await_with_watch_sample 90 'four watch model requests' four_in_flight watch
  request "$model/calls" >"$evidence/watch-concurrent.json"
  register_asker
  exec_in daemon touch "$answer_volume/watch-start"
  await_with_watch_sample 15 'the first resident chunk in the marked answer' growth_started
  pgid=$(cat "$evidence/watch-growth-pgid.txt")
  note "slow growth started in Oh My Pi group $pgid"
  await_with_watch_sample 135 'the watch stop and the stopped answer fault' watch_target_stopped
  [[ $(cat "$evidence/watch-stops.log") != *$'\n'* ]] &&
    grep -Fq "memory watch: stopped group=$pgid rss_bytes=" "$evidence/watch-stops.log" ||
    fail "expected exactly one watch stop, for group $pgid"
  cat "$evidence/watch-stops.log"
  watch_peers_held || fail 'the watch peers did not stay in flight through the stop'
  request -X POST "$model/release-watch"
  await_with_watch_sample 60 'the three watch peer replies' watch_peer_replies_arrived
  assert_reply A27-watch-1 "$fault_reply"
  for n in {2..4}; do assert_reply "A27-watch-$n" "Answered A27-watch-$n"; done
  await_with_watch_sample 60 'the watch fault in legion state --json' inspect_controller watch 1 "$evidence/watch-daemon-state.json"
  snapshot=$(pod_status)
  watch_sample "$snapshot"
  pass
fi

begin oom-preconditions
if [ "$control" = 0 ]; then
  # Read outbox inserts independently of the processed event the state endpoint lists.
  # Keep a copy even if the controller drains the row before the daemon restarts.
  pg_exec -d legion <<'SQL'
CREATE TABLE runner_exit_notice_witness (outbox_id bigint NOT NULL, payload jsonb NOT NULL);
CREATE FUNCTION record_runner_exit_notice() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
  IF NEW.payload->>'kind' = 'agent-question' AND NEW.payload->>'reason' = 'runner_exit_unknown' THEN
    INSERT INTO runner_exit_notice_witness VALUES (NEW.id, NEW.payload);
  END IF;
  RETURN NULL;
END;
$$;
CREATE TRIGGER witness_runner_exit_notice AFTER INSERT ON outbox
  FOR EACH ROW EXECUTE FUNCTION record_runner_exit_notice();
SQL
fi
ask_batch oom 4
await 90 'four model requests held for the memory overrun' four_in_flight oom
register_asker
check_oom_group
if [ "$control" = 3 ]; then
  # Prove this same client can reach the healthy daemon before expecting no response via the VIP.
  daemon_ip=$(k get pod "$pod" -o jsonpath='{.status.podIP}')
  direct_http=$(health_status "$daemon_ip") || fail 'no HTTP status from the direct pod probe; see service-probe-errors.log'
  [ "$direct_http" = 200 ] || fail "client got HTTP $direct_http directly from the daemon pod, not 200"
  note 'client got HTTP 200 directly from the daemon pod'
fi
read_restart_baselines
if [[ $control == [03] ]]; then : >"$service_samples"; fi
sample_oom "$snapshot"
if [[ $control == 0 && $service_available != true ]]; then
  fail "Service was not routing before the overrun: endpoint.ready=$endpoint_ready, GET /healthz HTTP $service_http"
fi
pass

begin "$oom_check"
if [ "$control" = 0 ]; then
  # The native sidecar can restart between polls. Start the watch before the kill and
  # require its initial ready endpoint so that it cannot miss the removal.
  start_endpoint_watch
  await 15 'a ready endpoint in the Service watch (see endpoint-watch-errors.log)' \
    jq -ne 'any(inputs; .endpoint_ready == true)' "$endpoint_events" >/dev/null

  oom_child=$(exec_in runner cat "$answer_volume/oom-child")
  [[ $oom_child =~ ^[1-9][0-9]*$ ]] || fail 'the OOM fixture did not identify its actual child'
  read -r oom_child_state oom_child_ticks <<<"$(runner_child_stat "$oom_child")"
  [[ $oom_child_state =~ ^[A-Za-z]$ && $oom_child_ticks =~ ^[1-9][0-9]*$ ]] ||
    fail 'the OOM child has no kernel start identity'
  exec_in runner sh -ec 'kill -STOP "$1"' sh "$oom_child"
  k logs "$pod" -c daemon >"$evidence/before-oom-cancel.log"
  oom_cancel_offset=$(wc -l <"$evidence/before-oom-cancel.log")
  post_kind_rule oom-resume resume "$cancel_token"
  oom_cancel_pending() {
    k logs "$pod" -c daemon | tail -n "+$((oom_cancel_offset + 1))" >"$evidence/oom-cancel.log" &&
      jq -es --arg s "$cancel_session" 'any(.[]; .msg == "answers: stopping runner child" and .session == $s)' \
        "$evidence/oom-cancel.log" >/dev/null
  }
  await 15 'the actual OOM claim to request cancellation by rule' oom_cancel_pending

  # Freeze the runner's own PID in the node namespace before triggering the kernel OOM.
  # Its stopped child cannot exit voluntarily, and the runner cannot Wait or send a frame.
  # This also prevents the userspace memory watch from preempting this separate kernel leg.
  oom_runner_id=$(pod_status | jq -er '.status.initContainerStatuses[] | select(.name == "runner") | .containerID')
  [[ $oom_runner_id =~ ^containerd://[[:xdigit:]]+$ ]] || fail 'the live runner has no containerd identity'
  docker exec "$kind_node" sh -ec '
    pid=$(crictl inspect -o go-template --template "{{.info.pid}}" "$1")
    case $pid in ""|*[!0-9]*|0|1) exit 1;; esac
    kill -STOP "$pid"
    n=0
    while :; do
      IFS= read -r line <"/proc/$pid/stat"
      state=${line##*) }
      [ "${state%% *}" != T ] || break
      n=$((n + 1))
      [ "$n" -lt 50 ] || exit 1
      sleep .02
    done
    printf "%s %s\n" "$1" "$pid"
  ' sh "${oom_runner_id#containerd://}" >"$evidence/oom-frozen-runner.txt"
  [ "$(runner_child_stat "$oom_child")" = "T $oom_child_ticks" ] ||
    fail 'the exact OOM child was not still held when the runner was frozen'
  printf '%s %s %s\n' "$cancel_token" "$oom_child" "$oom_child_ticks" >"$evidence/oom-held-child.txt"
fi
note "triggering cgroup OOM in $target: Python touches each page of anonymous mappings up to 5Gi"
# Keep the pressure bounded. Use the same command with and without the sidecar.
oom_started_at=${EPOCHREALTIME/./}
exec_in "$target" python3 -u -c '
import mmap
import os
page = os.sysconf("SC_PAGESIZE")
chunk = 32 * 1024 * 1024
maps = []
print("allocating anonymous pages")
for _ in range(160):
    block = mmap.mmap(-1, chunk, flags=mmap.MAP_PRIVATE | mmap.MAP_ANONYMOUS)
    for offset in range(0, chunk, page):
        block[offset] = 1
    maps.append(block)
print("touched 5 GiB without an OOM kill")
' >"$evidence/memory-pressure.log" 2>&1 &
hog_pid=$!
deadline=$((SECONDS + 75))
while :; do
  sample_next_oom
  if [[ $control == [03] ]] && (( runner_restarts > target_before )) &&
     [[ $runner_started == true && ( $runner_ready == true || $control == 3 ) ]]; then
    break
  fi
  (( SECONDS < deadline )) || fail "$target did not restart while the daemon stayed ready"
done
rc=0
wait "$hog_pid" || rc=$?
hog_pid=
[ "$rc" -ne 0 ] || fail 'pressure process exited normally rather than being killed'
exit_reason=$(oom_reason <<<"$snapshot")
[ "$exit_reason" = OOMKilled ] || fail "$target restarted for $exit_reason, not OOMKilled"
note "$target restartCount $(restart_count "$target" <<<"$snapshot") (was $target_before); last exit $exit_reason; pressure exec status $rc"
pass

begin "$service_check"
service_recovered=false
if [ "$control" = 0 ]; then
  # Keep the ready snapshot as the baseline while later samples replace snapshot.
  recovery_snapshot=$snapshot
else
  # Control 3 has no ready transition. Observe the replacement from the first running sample.
  recovery_from=$pod_sample_at
  note "replacement runner started but is unready; observing the Service for ${service_wait}s"
  replacement_restarts=$runner_restarts
fi
for ((sample = 0; ; sample++)); do
  if [ "$control" = 0 ]; then
    elapsed=$(service_recovery_elapsed_us "$recovery_snapshot" "$target_before" "$service_sample_at") ||
      fail 'could not read the replacement runner ready transition from pod status'
    if (( sample == 0 )); then
      note "waiting up to ${service_wait}s from the replacement runner ready transition in pod status"
    fi
  else
    elapsed=$((service_sample_at - recovery_from))
  fi
  if [[ $control == 3 && ( $runner_started != true || $runner_restarts != "$replacement_restarts" ) ]]; then
    fail 'replacement runner stopped while the Service was under observation'
  fi
  if [[ $runner_ready == true && $service_available == true ]] && service_recovered_on_time "$elapsed" "$service_wait"; then
    service_recovered=true
    break
  fi
  if (( elapsed >= service_wait * 1000000 )); then
    observed="endpoint.ready=$endpoint_ready, GET /healthz HTTP $service_http"
    if [ "$control" = 3 ]; then
      fail "$unready_failure after ${service_wait}s with the replacement running: $observed"
    fi
    break
  fi
  sample_next_oom
done
stop_endpoint_watch || fail 'EndpointSlice watch ended early or could not be read; see endpoint-watch-errors.log'
endpoint_failure=$(require_endpoint_slice_drop "$endpoint_events" "$oom_started_at") || fail "$endpoint_failure"
get_failure=$(require_service_get_drop "$service_samples") || fail "$get_failure"
[ "$service_recovered" = true ] ||
  fail "Service did not have a ready endpoint and GET /healthz HTTP 200 within ${service_wait}s of runner readiness (elapsed $((elapsed / 1000000))s; last sample: $observed)"
note "Service endpoint ready and GET /healthz HTTP 200 after $((elapsed / 1000000))s from runner readiness"
report_pod_ready
report_service_ready
pass

begin faults-and-controller
await 60 'the in-flight rule resume to fail for missing exit evidence' read_kind_rule oom-resume "$evidence/oom-resume.json"
jq -e '.error | contains("the answer runner did not prove its Oh My Pi child exited")' "$evidence/oom-resume.json" >/dev/null ||
  fail 'the control did not lose the runner frame during an actual cancellation'
await 60 'the four original questions passed to the controller' \
  inspect_controller oom 4 "$evidence/daemon-state.json" runner_exit_unknown
for token in "${tokens[@]}"; do
  if claims resume --claim "$token" >>"$evidence/oom-resumes.out" 2>>"$evidence/oom-resumes.err"; then
    fail "operator resume passed for $token without an exact runner exit frame"
  fi
done
four_stopped || fail 'an answer claim with an unconfirmed exit did not stay stopped'
jq -c '.questionsForController' "$evidence/daemon-state.json"
pass

begin answer-after-restart
# The sidecar's native status can be ready before its socket is bound after a restart.
await 30 'the replacement runner socket' exec_in runner legion answer-relay --socket "$socket" -- /bin/true
# Keep two unrelated, previously seeded conversations stopped across the daemon restart.
after_claim_state() {
  claim_rows | jq -e --arg issue "$1" --arg state "$2" \
    'any(.claims[]; .issue == $issue and .state == $state and .pending == null and (.session | length > 0))' >/dev/null
}
after_sessions=()
after_tokens=()
for n in 1 2; do
  after_issue=$(dispatch_human POST issues "{\"project\":\"A27\",\"title\":\"Unrelated recovery session $n\",\"force\":true}" | jq -er .key)
  prepare_workspace "$after_issue"
  claims spawn --json --tree "$after_issue" --issue "$after_issue" --role architect --prompt-file /tmp/answer-prompt \
    --task "Complete unrelated seed turn $n without a tool call." >/dev/null
  await 240 'the unrelated seed turn' after_claim_state "$after_issue" idle
  after_row=$(claim_rows | jq -cer --arg issue "$after_issue" '.claims[] | select(.issue == $issue)')
  after_token=$(jq -er .token <<<"$after_row")
  after_session=$(jq -er .session <<<"$after_row")
  after_sessions+=("$after_session")
  after_tokens+=("$after_token")
  printf '%s\t%s\n' "$after_token" "$after_session" >>"$evidence/unrelated-claims.tsv"
  claims suspend --claim "$after_token" >/dev/null
  await 60 'the unrelated claim to stop' after_claim_state "$after_issue" suspended
  await 120 'the unrelated session to leave the listener' registry_gone "$after_session"
done

before_daemon_restart=$(pod_status)
old_daemon_restarts=$(restart_count daemon <<<"$before_daemon_restart")
old_runner_restarts=$(restart_count runner <<<"$before_daemon_restart")
exec_in daemon sh -ec 'kill -TERM 1'
await 180 'the daemon alone to restart and become ready' daemon_restarted
daemon_before=$((old_daemon_restarts + 1))
pod_status >"$evidence/pod-after-daemon-restart.json"

uncertain_token=$cancel_token
uncertain_session=${sessions[0]}
note "uncertain claim $uncertain_token session $uncertain_session"
if claims resume --claim "$uncertain_token" >"$evidence/fenced-restart-resume.out" 2>"$evidence/fenced-restart-resume.err"; then
  fail "non-controller resume passed after daemon restart for $uncertain_token"
fi
grep -Fq 'the answer runner did not prove its Oh My Pi child exited' "$evidence/fenced-restart-resume.err" ||
  fail "resume failed for a reason other than the persisted fence on $uncertain_token"
post_kind_rule fenced-after-restart resume "$uncertain_token"
await 30 'the daemon rule to refuse the fenced claim after restart' \
  read_kind_rule fenced-after-restart "$evidence/fenced-rule-after-restart.json"
jq -e '.error | contains("the answer runner did not prove its Oh My Pi child exited")' "$evidence/fenced-rule-after-restart.json" >/dev/null ||
  fail 'the automatic decision did not reach the persisted fence'
claim_rows | jq -e --arg token "$uncertain_token" --arg session "$uncertain_session" \
  'any(.claims[]; .token == $token and .session == $session and .state == "suspended")' >/dev/null ||
  fail "the uncertain claim $uncertain_token did not stay stopped"
ask_batch blocked 1
await 60 'the fenced question to pass on without a model request' \
  inspect_controller blocked 1 "$evidence/fenced-new-question.json" runner_exit_unknown
inspect_controller oom 4 "$evidence/fenced-original-questions.json" runner_exit_unknown ||
  fail 'daemon restart or a new question duplicated or lost an original controller pass'
pg_exec -d legion -At -v "ref=envoy:${events[A27-oom-1]}" -v "token=$uncertain_token" <<'SQL' >"$evidence/fenced-original-outbox-count.txt"
SELECT count(*) FROM runner_exit_notice_witness
WHERE payload #>> '{question,ref}' = :'ref' AND payload #>> '{question,claim}' = :'token';
SQL
[[ $(<"$evidence/fenced-original-outbox-count.txt") == 1 ]] ||
  fail "the original question did not produce exactly one controller notice for $uncertain_token"
request "$model/calls" | jq -e 'has("A27-blocked-1") | not' >/dev/null ||
  fail "a new answer reached the uncertain conversation $uncertain_session"

sessions=("${after_sessions[@]}")
ask_batch after 2
assert_reply A27-after-1 'Answered A27-after-1'
assert_reply A27-after-2 'Answered A27-after-2'
snapshot=$(pod_status)
sample_daemon "$snapshot"
request "$model/calls" >"$evidence/model-calls.json"
request "$model/replies" >"$evidence/replies.json"
for n in {1..4}; do
  id=A27-oom-$n
  jq -e --arg id "$id" '.[$id] | .active == 0 and .total == 1' "$evidence/model-calls.json" >/dev/null ||
    fail "$id was attempted again, or the old model request is still open"
  jq -e --arg event "${events[$id]}" 'all(.[]; .in_reply_to != $event)' \
    "$evidence/replies.json" >/dev/null || fail "$id posted a reply before or after the controller received it"
done
note 'each killed answer went only to the controller; both unrelated claims answered after daemon restart'
pass

begin negative-control-blanket-fence
# Plant exactly one extra reservation of the same type in the disposable PostgreSQL store.
# The first unrelated claim must pass its new question on without a model call; the second
# supplies the live positive control in the same batch, against the real daemon and runner.
pg_exec -d legion -qAt -v "source=$uncertain_token" -v "target=${after_tokens[0]}" <<'SQL' >"$evidence/blanket-fence-injected.txt"
INSERT INTO answer_runner_writes (claim_token)
SELECT :'target' FROM answer_runner_writes WHERE claim_token = :'source'
RETURNING claim_token;
SQL
[[ $(<"$evidence/blanket-fence-injected.txt") == "${after_tokens[0]}" ]] || fail 'did not plant the extra fence'
ask_batch fenceprobe 2
await 60 'the unrelated but fenced question to pass on' \
  inspect_controller fenceprobe 1 "$evidence/blanket-fence-controller.json" runner_exit_unknown
assert_reply A27-fenceprobe-2 'Answered A27-fenceprobe-2'
request "$model/calls" >"$evidence/blanket-fence-calls.json"
jq -e 'has("A27-fenceprobe-1") | not' "$evidence/blanket-fence-calls.json" >/dev/null ||
  fail 'the extra fence did not block the unrelated model call'
pg_exec -d legion -qAt -v "target=${after_tokens[0]}" <<'SQL' >"$evidence/blanket-fence-removed.txt"
DELETE FROM answer_runner_writes WHERE claim_token = :'target' RETURNING claim_token;
SQL
[[ $(<"$evidence/blanket-fence-removed.txt") == "${after_tokens[0]}" ]] || fail 'did not remove the injected fence'
pass

begin negative-control-auto-resume
# Last, deliberately bypass only the real unresolved claim's reservation. Repeat the same
# automatic event that was refused above, and require an actual launch of its recorded session.
pg_exec -d legion -qAt -v "target=$uncertain_token" <<'SQL' >"$evidence/auto-resume-fence-removed.txt"
DELETE FROM answer_runner_writes WHERE claim_token = :'target' RETURNING claim_token;
SQL
[[ $(<"$evidence/auto-resume-fence-removed.txt") == "$uncertain_token" ]] || fail 'did not bypass the exact persisted fence'
k logs "$pod" -c daemon >"$evidence/auto-resume-before.log"
auto_resume_offset=$(wc -l <"$evidence/auto-resume-before.log")
post_kind_rule bypass-fence resume "$uncertain_token"
await 60 'the same automatic decision to pass with its reservation bypassed' \
  read_kind_rule bypass-fence "$evidence/auto-resume-result.json"
jq -e '.error == ""' "$evidence/auto-resume-result.json" >/dev/null ||
  fail 'the automatic event encountered a different refusal'
auto_resume_launched() {
  k logs "$pod" -c daemon | tail -n "+$((auto_resume_offset + 1))" >"$evidence/auto-resume-daemon.log" &&
    jq -es --arg c "$uncertain_token" \
      'any(.[]; .msg == "supervise: launched" and .claim == $c and .resumed == true)' \
      "$evidence/auto-resume-daemon.log" >/dev/null
}
await 60 'an actual resume of the exact claim after bypassing its reservation' auto_resume_launched
claim_rows | jq -e --arg token "$uncertain_token" --arg session "$uncertain_session" \
  'any(.claims[]; .token == $token and .session == $session and .state != "suspended")' >/dev/null ||
  fail 'the bypass control did not resume the exact recorded session'
pass

else
  after_sessions=("${sessions[@]:0:2}")
  after_tokens=()
  for session in "${after_sessions[@]}"; do
    after_tokens+=("$(jq -er --arg s "$session" '.[] | select(.session == $s) | .token' "$evidence/stopped.json")")
  done
  [[ ${#after_tokens[@]} = 2 && ${after_tokens[0]} != "${after_tokens[1]}" ]] ||
    fail 'the crash-only case needs two distinct stopped claims'
  sessions=("${after_sessions[@]}")
fi

begin daemon-crash-with-live-answer-children
ask_batch crash 2
crash_calls_held() {
  request "$model/calls" | jq -e '
    .["A27-crash-1"] == {active:1,total:1} and .["A27-crash-2"] == {active:1,total:1}' >/dev/null
}
await 90 'both crash-witness model calls to be held' crash_calls_held
crash_child=()
crash_ticks=()
for n in 1 2; do
  pid=$(exec_in runner cat "$answer_volume/crash-$n-child")
  [[ $pid =~ ^[1-9][0-9]*$ ]] || fail "no real child PID for crash arm $n"
  stat=$(runner_child_stat "$pid")
  read -r child_state ticks <<<"$stat"
  [[ $child_state =~ ^[A-Za-z]$ && $ticks =~ ^[1-9][0-9]*$ ]] || fail "no kernel start identity for crash arm $n"
  crash_child+=("$pid")
  crash_ticks+=("$ticks")
  exec_in runner sh -ec 'kill -STOP "$1"' sh "$pid"
done
[[ ${crash_child[0]} != "${crash_child[1]}" ]] || fail 'the two crash arms identified the same child'
read_held_crash_children() {
  local n stat
  for n in 0 1; do
    stat=$(runner_child_stat "${crash_child[n]}") || return 1
    [[ $stat == "T ${crash_ticks[n]}" ]] || return 1
    printf '%s %s %s %s\n' "${after_tokens[n]}" "${after_sessions[n]}" "${crash_child[n]}" "$stat"
  done
}
await 15 'both exact children to stop in the runner' read_held_crash_children >"$evidence/crash-children-before.txt"
crash_resume_jobs=()
for n in 0 1; do
  claims resume --claim "${after_tokens[n]}" >"$evidence/crash-initial-resume-$n.out" \
    2>"$evidence/crash-initial-resume-$n.err" &
  crash_resume_jobs+=("$!")
done
crash_proxy_proves() {
  local phase=$1 file="$evidence/crash-proxy-${1// /-}.log"
  k logs "$pod" -c proof-proxy >"$file" &&
    grep -Fxq "G1 $phase 1" "$file" && grep -Fxq "G1 $phase 2" "$file"
}
await 20 'both live relay stop frames to reach the retention proxy' crash_proxy_proves 'stop withheld'
read_held_crash_children >"$evidence/crash-children-at-crash.txt" || fail 'a real child was no longer held before crash'
pg_exec -d legion -qAt -v "protected=${after_tokens[0]}" -v "control=${after_tokens[1]}" <<'SQL' >"$evidence/crash-reservations-before.txt"
SELECT claim_token FROM answer_runner_writes WHERE claim_token IN (:'protected', :'control') ORDER BY claim_token;
SQL
grep -Fxq "${after_tokens[0]}" "$evidence/crash-reservations-before.txt" &&
  grep -Fxq "${after_tokens[1]}" "$evidence/crash-reservations-before.txt" ||
  fail 'both in-flight cancellations must have a durable reservation before the control mutation'
# The in-memory gates still have their writers. Remove only the control's persistent row.
pg_exec -d legion -qAt -v "control=${after_tokens[1]}" <<'SQL' >"$evidence/crash-control-removed.txt"
DELETE FROM answer_runner_writes WHERE claim_token = :'control' RETURNING claim_token;
SQL
[[ $(<"$evidence/crash-control-removed.txt") == "${after_tokens[1]}" ]] ||
  fail 'the memory-only crash control did not remove its one reservation'

before_daemon_restart=$(pod_status)
old_daemon_restarts=$(restart_count daemon <<<"$before_daemon_restart")
old_runner_restarts=$(restart_count runner <<<"$before_daemon_restart")
old_proxy_restarts=$(restart_count proof-proxy <<<"$before_daemon_restart")
crash_daemon_id=$(jq -er '.status.containerStatuses[] | select(.name == "daemon") | .containerID' <<<"$before_daemon_restart")
[[ $crash_daemon_id =~ ^containerd://[[:xdigit:]]+$ ]] || fail 'the live daemon has no containerd identity'
k logs "$pod" -c proof-proxy >"$evidence/crash-proxy-before-kill.log"
if grep -Eq '^G1 (exit seen|relay gone upstream retained) [12]$' "$evidence/crash-proxy-before-kill.log"; then
  fail 'one of the relay stops had already ended before the daemon crash'
fi
docker exec "$kind_node" sh -ec '
  pid=$(crictl inspect -o go-template --template "{{.info.pid}}" "$1")
  case $pid in ""|*[!0-9]*|0|1) exit 1;; esac
  kill -KILL "$pid"
  printf "%s %s\n" "$1" "$pid"
' sh "${crash_daemon_id#containerd://}" >"$evidence/crash-killed-daemon.txt"
for job in "${crash_resume_jobs[@]}"; do
  if wait "$job"; then fail 'a held launch returned success before the daemon crash'; fi
done
await 180 'the killed daemon to restart while the runner stays up' daemon_restarted
pod_status >"$evidence/crash-pod-after.json"
[[ $(restart_count proof-proxy <"$evidence/crash-pod-after.json") == "$old_proxy_restarts" ]] ||
  fail 'the retention proxy restarted with the daemon'
await 15 'the proxy to see both relays disappear without closing either upstream' \
  crash_proxy_proves 'relay gone upstream retained'
read_held_crash_children >"$evidence/crash-children-after.txt" || fail 'the exact children did not survive the daemon crash'
cmp -s "$evidence/crash-children-at-crash.txt" "$evidence/crash-children-after.txt" ||
  fail 'the runner child identities changed across daemon restart'
if grep -Eq '^G1 exit seen [12]$' "$evidence/crash-proxy-relay-gone-upstream-retained.log"; then
  fail 'the real runner emitted an exit for one of the held crash children'
fi

if claims resume --claim "${after_tokens[0]}" >"$evidence/crash-protected-resume.out" \
    2>"$evidence/crash-protected-resume.err"; then
  fail 'the persisted stop let the worker resume across the crash'
fi
grep -Fq 'the answer runner did not prove its Oh My Pi child exited' "$evidence/crash-protected-resume.err" ||
  fail 'the protected launch failed for something other than the persisted stop'
claims resume --claim "${after_tokens[1]}" >"$evidence/crash-control-resume.out" \
  2>"$evidence/crash-control-resume.err" || fail 'the memory-only control did not get through the launch gate'
crash_worker_order() {
  k logs "$pod" -c daemon >"$evidence/crash-daemon-after.log" &&
    jq -e -s --arg protected "${after_tokens[0]}" --arg control "${after_tokens[1]}" '
      all(.[]; .msg != "supervise: launched" or .claim != $protected) and
      any(.[]; .msg == "supervise: launched" and .claim == $control and .resumed == true)
    ' "$evidence/crash-daemon-after.log" >/dev/null
}
await 60 'only the memory-only control worker to launch' crash_worker_order
claim_rows | jq -e --arg tok "${after_tokens[0]}" --arg ses "${after_sessions[0]}" \
  'any(.claims[]; .token == $tok and .session == $ses and .state == "suspended")' >/dev/null ||
  fail 'the protected worker did not stay stopped on its recorded session'
read_held_crash_children >"$evidence/crash-children-after-launch-checks.txt" ||
  fail 'a held child was not still live at the final launch observation'
crash_proxy_proves 'relay gone upstream retained' || fail 'lost the proxy survival observation'
if grep -Eq '^G1 exit seen [12]$' "$evidence/crash-proxy-relay-gone-upstream-retained.log"; then
  fail 'a launch verdict was judged after a genuine runner exit frame'
fi
exec_in proof-proxy touch "$answer_volume/release-crash-connections"
pass

if [ "$kind_case" = g1 ]; then
  run_end
  exit 0
fi

begin disk-peaks
stop_disk_sampling || fail 'could not measure peak disk use for both runner paths'
pass

run_control() {
  local arm=$1
  local -a control_status=(0 0)
  mkdir -p "$control_evidence"
  ANSWER_RUNNER_KIND_CONTROL="$arm" ANSWER_RUNNER_KIND_EXPECT_IMAGE="$image" \
    ANSWER_RUNNER_EVIDENCE_DIR="$control_evidence" bash "$root/scripts/e2e/answer-runner-kind.sh" 2>&1 |
    tee "$control_evidence/arm-output.log" || control_status=("${PIPESTATUS[@]}")
  [ "${control_status[1]}" = 0 ] || fail 'could not record the control output'
  control_verdict=$(tail -n 1 "$control_evidence/arm-output.log")
  note "control verdict (exit ${control_status[0]}): ${control_verdict:-no verdict}"
  [ "${control_status[0]}" = 1 ] || fail "expected control $arm to exit 1"
}

if [ "$control" = 0 ]; then
  begin negative-control
  # Delete the isolation cluster first. The control creates fresh databases, sessions and
  # containers, so previous answers or cgroup charges cannot affect its verdict.
  release_resources 0
  resources_released=1
  control_evidence="$evidence/negative-control"
  run_control 1
  expected="$verdict_failure_prefix $oom_check:"
  if ! [[ $control_verdict == "$expected $readiness_failure" ||
         $control_verdict =~ ^"$expected $restart_failure 0 to "[1-9][0-9]*$ ]]; then
    fail "expected a daemon readiness or restart failure; observed ${control_verdict:-no verdict}"
  fi
  grep -Fxq 'allocating anonymous pages' "$control_evidence/memory-pressure.log" ||
    fail 'the daemon failed before the control memory load started'
  pass

  begin negative-control-watch-off
  control_evidence="$evidence/negative-control-watch-off"
  run_control 2
  expected="$verdict_failure_prefix $watch_check: $watch_restart_failure 0 to "
  [[ $control_verdict =~ ^"$expected"[1-9][0-9]*" (OOMKilled)"$ ]] ||
    fail "expected the watch leg to fail on a runner OOM restart; observed ${control_verdict:-no verdict}"
  grep -Exq '[1-9][0-9]*' "$control_evidence/watch-growth-pgid.txt" ||
    fail 'the runner restarted before the marked answer began to grow'
  pass

  begin negative-control-runner-unready
  control_evidence="$evidence/negative-control-runner-unready"
  run_control 3
  expected="$verdict_failure_prefix $service_check: $unready_failure after ${service_wait}s with the replacement running: endpoint.ready=false, GET /healthz HTTP "
  [[ $control_verdict =~ ^"$expected"([0-9]{3})$ && ${BASH_REMATCH[1]} != 200 ]] ||
    fail "expected the Service to stay unavailable with the replacement runner unready; observed ${control_verdict:-no verdict}"
  pass
fi
run_end
