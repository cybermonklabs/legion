#!/usr/bin/env bash
# The ConfigMap rollout live proof on a throwaway kind cluster, first slice: the boot and the
# baseline. The real daemon runs as a process of its own, `legion start --config <stage>/legion.yaml`
# in a container of the daemon image, beside the real Postgres (the daemon's store and the session
# database), NATS, the Envoy listener built from this checkout, and the driver's stand-ins for
# Dispatch, GitHub's REST root and the model. The run seeds the store as a daemon that stopped
# mid-launch leaves it, so the daemon's own boot launches the issue pod and its controller keeper
# (`controller: daemon`) launches the controller's pod; nothing of the run launches either. Both
# pods run the worker image unchanged, with its own launcher, Oh My Pi and plugins, on the operator
# route the stage's ConfigMaps carry to the scripted model. Each role records what it read at its
# start through the production setup hook (runtime.kubernetes.setup), whose command is the proof's
# own reader and is the same in every stage. The driver is
# packages/daemon/internal/daemon/configmap_rollout_live_test.go, one test whose LEGION_E2E_PHASE
# selects its act: stage, seed, stand-ins or observe. configmap_rollout_kind_test.go, untagged, writes
# every stage's files and holds them to the loader and configdigest on every `go test`.
#
# Each check prints `== <name>`, what it observed and `ok <name> (<s>s)`; the first that fails ends
# the run, naming it, exit 2 for an input of the caller's and 1 otherwise. The last line is
# lib/run-verdict.sh's PASS or FAIL line. A driver act holds only when it exits 0 and prints its
# test's own `--- PASS` line (lib/go-tests-passed.sh), since a test that skipped exits 0 too.
#
#   prerequisites   amd64, the tools, the flags, and both images by digest
#   drivers         the driver's static test binary (-tags e2e) and the listener of this checkout
#   cluster, agent-sandbox, gvisor, image   lib/kind-sandbox.sh's; the worker image in the node's
#                   containerd and the daemon image in the host's docker
#   services        one network namespace on the kind network, at one address, holding Postgres
#                   (databases legion and sessions), NATS with JetStream, the listener and the
#                   stand-ins, each answering there
#   stage-files     the stage's ConfigMaps, legion.yaml and the run's own bundle, written and held to
#                   configdigest by the stage act, applied to the cluster and kept in the evidence
#   seed            the seed act's issue, draws, slot, lifecycle, launching claim with its pending
#                   task, and providers Secret
#   daemon-boot     the daemon container passes its real boot, its image probe included, and /readyz
#                   answers ready; the daemon's whole log is kept
#   pods-ready      the daemon's supervision holds the issue pod and the controller's pod Ready under
#                   gVisor, as its claim listing, its state route and the API server show them
#   startup-receipts  each role's setup receipt names its pod and role and the stage's bytes of every
#                   consumed input, its PI_CONFIG_FILES names every overlay wired to it, and Oh My Pi
#                   reached the scripted model under the model the operator route selects
#   steady          two or more of the daemon's own update passes, counted by its store's reads of
#                   pod_replacements, replace neither pod
#   cleanup         the stand-ins stop with their --- PASS line (every Dispatch request answered by
#                   the board), the daemon stops, and the run removes the containers it started by
#                   name; the EXIT trap then deletes the kind cluster and the work directory
#
# Run it from a checkout on an amd64 (x86_64) Linux host, with docker, go, git, kubectl, curl, jq,
# zstd and a tar that supports --zstd installed, as
#   bash scripts/e2e/configmap-rollout-kind.sh [--daemon-image <ref@sha256>] [--worker-image <ref@sha256>]
# It installs kind v0.33.0 by sha256 (lib/kind-sandbox.sh's kind_sandbox_install_kind) unless
# LEGION_E2E_KIND names a kind binary. The worker image is --worker-image, else LEGION_E2E_IMAGE,
# else the worker image of the checkout's own commit, ghcr.io/cybermonklabs/legion-worker:sha-<12
# hex of HEAD> read by digest, which e2e.yaml's head-worker-image job builds before the proof
# starts; the daemon image is --daemon-image, else the worker image, whose entrypoint is `legion`.
# That is why .github/e2e-scripts.json marks the row dispatch_only and head_worker_image: e2e.yaml
# runs it on `gh workflow run e2e.yaml --ref <branch> -f script=configmap-rollout-kind`. Two more
# flags are the later slice's, and a run that names them is refused rather than run without them:
# --config-bundle <manifest> and --control stale-digest (--control none is this slice's own run).
# The cluster and every container are the run's own, named after it, and every kubectl call names
# the cluster's kubeconfig and context, so the caller's kubeconfig is never read. All of them are
# removed on any exit; CONFIGMAP_ROLLOUT_EVIDENCE_DIR (default a fresh /tmp directory, kept and
# printed) keeps the transcript, every stage file, each act's result, the stand-ins' request
# records, every container's log, and on a failure what the cluster held.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)

usage() {
  echo "usage: bash scripts/e2e/configmap-rollout-kind.sh [--daemon-image <ref@sha256>] [--worker-image <ref@sha256>] [--config-bundle <manifest>] [--control none|stale-digest]"
}
for arg in "$@"; do
  case $arg in
    -h | --help)
      usage
      exit 0
      ;;
  esac
done

evidence=${CONFIGMAP_ROLLOUT_EVIDENCE_DIR:-$(mktemp -d /tmp/legion-e2e-configmap-rollout-evidence.XXXXXXXX)}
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
# shellcheck source-path=SCRIPTDIR source=lib/nats-image.sh
. "$root/scripts/e2e/lib/nats-image.sh"

# The store's image: the pinned Postgres the repository's CI tests against.
pg_image=ghcr.io/cybermonklabs/legion/ci@sha256:32a3bcd5aa2eb8c25d0fbe2cf9d65a5a1ed43f38da0e50c09a476d5ba2422037

cluster=legion-cmroll-$$
work=$(mktemp -d "/tmp/legion-e2e-configmap-rollout.$$.XXXXXXXX")
# The containers of the run, each named after it: the services' network namespace and what runs in
# it, and the one driver act that runs at a time.
net=$cluster-net
pg=$cluster-pg
nats=$cluster-nats
listener=$cluster-listener
standins=$cluster-standins
daemon_container=$cluster-daemon-1
act_container=$cluster-act
driver=$work/configmap-rollout.test
test_name=TestTheConfigMapRolloutLive
# The stage the run deploys and the case its results are kept under.
stage=before
addr=''
check=setup
started=$SECONDS
check_started=$SECONDS

begin() { check=$1; check_started=$SECONDS; echo "== $check"; }
note() { echo "   $*"; }
pass() { echo "ok $check ($((SECONDS - check_started))s)"; }
fail() { echo "FAIL $check: $*" >&2; exit 1; }
refuse() { echo "FAIL $check: $*" >&2; exit 2; }

# running CONTAINER is whether docker holds CONTAINER running.
running() { [ "$(docker inspect -f '{{.State.Running}}' "$1" 2>/dev/null)" = true ]; }

# keep_log CONTAINER FILE writes CONTAINER's whole log to FILE in the evidence while docker still
# holds the container, and leaves FILE as it is once the container is gone, so a log the cleanup
# check kept is never written over by the trap's read of a removed container.
keep_log() {
  docker container inspect "$1" >/dev/null 2>&1 || return 0
  docker logs "$1" >"$evidence/$2" 2>&1 || true
}

# cleanup keeps every container's log, removes the run's containers by name, tears the cluster
# down, keeping what it held on a failure, and prints the run's last line through
# lib/run-verdict.sh: PASS only for a run that reached run_end, the script's last statement.
cleanup() {
  local status=$? ended
  ended=$(run_status "$status")
  keep_log "$daemon_container" daemon-1.log
  keep_log "$standins" standins.log
  keep_log "$listener" listener.log
  keep_log "$nats" nats.log
  keep_log "$pg" postgres.log
  docker rm -f -v "$act_container" "$daemon_container" "$standins" "$listener" "$nats" "$pg" "$net" >/dev/null 2>&1 || true
  kind_sandbox_teardown "$ended" "$evidence"
  rm -rf "$work"
  run_verdict "$status" \
    "configmap rollout kind e2e: PASS in $((SECONDS - started))s (evidence: $evidence)" \
    "configmap rollout kind e2e: FAIL at $check after $((SECONDS - started))s (evidence: $evidence)"
}
trap cleanup EXIT

# on_net URL reads URL from the services' network namespace, quietly, failing on any answer but a
# 2xx: the busybox the namespace's anchor runs carries wget.
on_net() { docker exec "$net" wget -q -T 5 -O - "$1"; }

# await CONTAINER URL SECONDS waits for URL to answer from the services' namespace while CONTAINER
# runs, and fails, naming both and quoting the container's last lines, when the container exits or
# SECONDS pass first.
await() {
  local container=$1 url=$2 limit=$3 waited=0
  until on_net "$url" >/dev/null 2>&1; do
    running "$container" || fail "$container exited before $url answered: $(docker logs --tail 20 "$container" 2>&1)"
    [ "$waited" -lt "$limit" ] || fail "$url did not answer within ${limit}s: $(docker logs --tail 20 "$container" 2>&1)"
    sleep 2
    waited=$((waited + 2))
  done
}

# act NAME PHASE TIMEOUT [NAME=VALUE…] runs the driver's act PHASE in a busybox container that
# shares the services' network namespace, with the run's work and evidence directories at their own
# paths, the caller's user, and each NAME=VALUE in its environment. Its output reaches the
# transcript and act-NAME.log in the work directory, which the check reads: act fails, naming NAME,
# when the driver fails and when it printed no `--- PASS` line of its test's own.
act() {
  local name=$1 phase=$2 timeout=$3 log=$work/act-$1.log missing pair
  shift 3
  local options=()
  for pair in "$@"; do
    options+=(-e "$pair")
  done
  docker run --rm --name "$act_container" --network "container:$net" --cpus 1 --memory 1g --user "$(id -u):$(id -g)" \
    -v "$work:$work" -v "$evidence:$evidence" -e HOME=/tmp -e LEGION_E2E_PHASE="$phase" -e LEGION_E2E_WORK="$work" \
    -e LEGION_E2E_EVIDENCE="$evidence" -e LEGION_E2E_SERVICES_HOST="$addr" -e LEGION_E2E_STAGE="$stage" "${options[@]}" \
    "$kind_busybox" "$driver" -test.count=1 -test.timeout="$timeout" -test.v -test.run "^$test_name\$" 2>&1 |
    tee "$log" || fail "the driver's $name act failed; its output is above"
  missing=$(go_tests_passed "$log" "$test_name") ||
    fail "the driver's $name act printed no --- PASS line for $missing: it skipped, or -test.run matched no test; its output is above"
}

begin prerequisites
daemon_image='' worker_image='' control=none
while [ "$#" -gt 0 ]; do
  case $1 in
    --daemon-image=* | --worker-image=* | --config-bundle=* | --control=*)
      flag=${1%%=*} value=${1#*=}
      shift
      ;;
    --daemon-image | --worker-image | --config-bundle | --control)
      [ "$#" -ge 2 ] || refuse "$1 takes a value; $(usage)"
      flag=$1 value=$2
      shift 2
      ;;
    *) refuse "no argument $1; $(usage)" ;;
  esac
  case $flag in
    --daemon-image) daemon_image=$value ;;
    --worker-image) worker_image=$value ;;
    --config-bundle)
      refuse "--config-bundle is not in this slice: validating and deploying a producer's bundle is the later slice's, so a run naming one is refused rather than run on the proof's own bundle"
      ;;
    --control)
      case $value in
        none) control=none ;;
        stale-digest) refuse "--control stale-digest is not in this slice: the stale-digest control deploys after data, which the later slice adds, so a run naming it is refused rather than run as the baseline" ;;
        *) refuse "--control takes none or stale-digest, not $value" ;;
      esac
      ;;
  esac
done
[ "$(uname -m)" = x86_64 ] || fail "the proof runs on amd64 (x86_64) only, since the gVisor release it installs and the binaries it builds are amd64; this host is $(uname -m)"
for tool in docker go git kubectl curl jq zstd tar sha256sum sha512sum od timeout; do
  command -v "$tool" >/dev/null || fail "$tool is not on PATH"
done
if [ -n "${LEGION_E2E_KIND:-}" ]; then
  command -v "$kind_bin" >/dev/null || fail "LEGION_E2E_KIND names $kind_bin, which is not on PATH"
else
  kind_sandbox_install_kind "$work"
fi
note "kind $("$kind_bin" version)${kind_node_image:+, node image $kind_node_image}"
[[ $(tar --help 2>/dev/null) == *--zstd* ]] || fail "this tar has no --zstd; install GNU tar 1.31 or later"
head=$(git -C "$root" rev-parse HEAD)
if [ -z "$worker_image" ] && [ -n "${LEGION_E2E_IMAGE:-}" ]; then
  worker_image=$LEGION_E2E_IMAGE
fi
if [ -z "$worker_image" ]; then
  worker_image=$(kind_sandbox_worker_image "$head") ||
    fail "ghcr.io/cybermonklabs/legion-worker has no sha-${head:0:12}; set LEGION_E2E_IMAGE or --worker-image to the worker image of $head, by digest, or run worker-image.yaml on it"
fi
daemon_image=${daemon_image:-$worker_image}
by_digest='^[^@[:space:]]+@sha256:[0-9a-f]{64}$'
[[ $worker_image =~ $by_digest ]] || refuse "the worker image must be named by digest (<image>@sha256:<64 hex>), got $worker_image"
[[ $daemon_image =~ $by_digest ]] || refuse "the daemon image must be named by digest (<image>@sha256:<64 hex>), got $daemon_image"
note "daemon image $daemon_image, worker image $worker_image, control $control, checkout $head"
pass

begin drivers
CGO_ENABLED=0 go -C "$root/packages/daemon" test -c -tags e2e -o "$driver" ./internal/daemon
CGO_ENABLED=0 go -C "$root/packages/envoy" build -o "$work/listener" ./cmd/listener
note "the driver $driver and the listener of $head, $work/listener"
pass

begin cluster
kind_sandbox_create "$cluster" "$work"
pass

begin agent-sandbox
kind_sandbox_install_agent_sandbox "$work"
pass

begin gvisor
kind_sandbox_install_gvisor "$work"
pass

begin image
kind_sandbox_load_image "$worker_image"
docker pull -q "$daemon_image" >/dev/null
note "the host's docker holds the daemon image $daemon_image"
kind_sandbox_internal_kubeconfig "$work/kubeconfig-internal"
pass

begin services
mkdir -m 700 "$work/secrets"
for token in envoy-token operator-token dispatch-token; do
  od -An -tx1 -N24 /dev/urandom | tr -d ' \n' >"$work/secrets/$token"
done
POSTGRES_PASSWORD=$(od -An -tx1 -N12 /dev/urandom | tr -d ' \n')
export POSTGRES_PASSWORD
# The anchor holds the namespace every service and every daemon container joins, so the address
# each is reached at outlives any one of them.
docker run -d --name "$net" --network kind --cpus 0.1 --memory 64m "$kind_busybox" sleep 999999999 >/dev/null
addr=$(docker inspect -f '{{with index .NetworkSettings.Networks "kind"}}{{.IPAddress}}{{end}}' "$net")
[[ $addr =~ ^[0-9]+\.[0-9]+\.[0-9]+\.[0-9]+$ ]] || fail "the services' namespace has no IPv4 address on the kind network: '$addr'"
docker run -d --name "$pg" --network "container:$net" --cpus 1 --memory 1g --tmpfs /var/lib/postgresql -e POSTGRES_PASSWORD "$pg_image" postgres -c max_connections=300 >/dev/null
for _ in $(seq 1 60); do
  docker exec "$pg" pg_isready -h "$addr" -p 5432 -U postgres >/dev/null 2>&1 && break
  sleep 1
done
docker exec "$pg" pg_isready -h "$addr" -p 5432 -U postgres >/dev/null || fail "Postgres did not accept TCP connections at $addr:5432 within 60s"
docker exec "$pg" createdb -U postgres legion
docker exec "$pg" createdb -U postgres sessions
store_dsn="postgres://postgres:$POSTGRES_PASSWORD@$addr:5432/legion?sslmode=disable"
session_dsn="postgres://postgres:$POSTGRES_PASSWORD@$addr:5432/sessions?sslmode=disable"
note "Postgres at $addr:5432, databases legion (the daemon's store) and sessions (every pod's Oh My Pi sessions): $(docker exec "$pg" postgres --version)"
docker run -d --name "$nats" --network "container:$net" --cpus 1 --memory 512m "$nats_image" -js -m 8222 >/dev/null
await "$nats" "http://$addr:8222/healthz?js-enabled-only=true" 60
note "NATS with JetStream at $addr:4222 ($nats_image)"
# The listener shares NATS's network namespace, so it reaches NATS on loopback: the listener
# refuses any other address unless ENVOY_ALLOW_REMOTE_NATS=1 (packages/envoy/internal/bus/reach.go),
# and this is the shape of packages/envoy/deploy/compose/single-node.compose.yml, which needs none.
printf '%s\n' PORT=9020 ENVOY_LISTEN_HOST=0.0.0.0 ENVOY_MACHINE_ID=cmroll "NATS_URLS=nats://127.0.0.1:4222" \
  "ENVOY_API_TOKEN=$(cat "$work/secrets/envoy-token")" >"$work/secrets/listener.env"
docker run -d --name "$listener" --network "container:$net" --cpus 1 --memory 512m --user "$(id -u):$(id -g)" \
  -v "$work:$work" --env-file "$work/secrets/listener.env" "$kind_busybox" "$work/listener" >/dev/null
await "$listener" "http://$addr:9020/healthz" 60
note "the listener of $head at $addr:9020: $(on_net "http://$addr:9020/healthz")"
docker run -d --name "$standins" --network "container:$net" --cpus 1 --memory 1g --user "$(id -u):$(id -g)" \
  -v "$work:$work" -v "$evidence:$evidence" -e HOME=/tmp -e LEGION_E2E_PHASE=stand-ins -e LEGION_E2E_WORK="$work" \
  -e LEGION_E2E_EVIDENCE="$evidence" -e LEGION_E2E_SERVICES_HOST="$addr" \
  "$kind_busybox" "$driver" -test.count=1 -test.timeout=150m -test.v -test.run "^$test_name\$" >/dev/null
for waited in $(seq 0 60); do
  [ -e "$work/standins/ready" ] && break
  running "$standins" || fail "the stand-ins exited before they served: $(docker logs --tail 40 "$standins" 2>&1)"
  [ "$waited" -lt 60 ] || fail "the stand-ins were not ready within 60s: $(docker logs --tail 40 "$standins" 2>&1)"
  sleep 1
done
await "$standins" "http://$addr:8090/healthz" 10
await "$standins" "http://$addr:8091/v1/models" 10
await "$standins" "http://$addr:3128/healthz" 10
note "the stand-ins: Dispatch at $addr:8090, the model at $addr:8091, GitHub's CONNECT proxy at $addr:3128"
pass

begin stage-files
act stage stage 10m LEGION_E2E_IMAGE="$worker_image" LEGION_E2E_KUBECONFIG="$work/kubeconfig-internal" \
  LEGION_E2E_KUBE_CONTEXT="$kind_context" LEGION_E2E_KIND_NODE="$kind_node" LEGION_E2E_COMMIT="$head" \
  LEGION_E2E_STORE_DSN="$store_dsn"
jq '{apiVersion: "v1", kind: "List", items: .}' "$work/stages/$stage/configmaps.json" >"$work/configmaps-list.json"
kind_k apply -f "$work/configmaps-list.json"
cp -R "$work/stages" "$evidence/stages"
note "config_digest $(jq -r .observed.configDigest "$evidence/results/baseline/stage-files.json"); the stage's files and the bundle are in $evidence/stages"
pass

begin seed
act seed seed 10m LEGION_E2E_STORE_DSN="$store_dsn" LEGION_E2E_SESSION_DSN="$session_dsn"
pass

begin daemon-boot
docker run -d --name "$daemon_container" --network "container:$net" --cpus 2 --memory 3g --user "$(id -u):$(id -g)" \
  -v "$work:$work" --env-file "$work/secrets/daemon.env" "$daemon_image" start --config "$work/stages/$stage/legion.yaml" >/dev/null
waited=0
until on_net "http://$addr:13370/readyz" >/dev/null 2>&1; do
  if ! running "$daemon_container"; then
    keep_log "$daemon_container" daemon-1.log
    fail "the daemon exited before /readyz answered ready; its last lines: $(tail -n 30 "$evidence/daemon-1.log")"
  fi
  if [ "$waited" -ge 1200 ]; then
    keep_log "$daemon_container" daemon-1.log
    fail "/readyz did not answer ready within 20 minutes; the daemon's last lines: $(tail -n 30 "$evidence/daemon-1.log")"
  fi
  sleep 5
  waited=$((waited + 5))
done
keep_log "$daemon_container" daemon-1.log
probe=$(grep -F 'the worker image passed its probe' "$evidence/daemon-1.log" || true)
[ -n "$probe" ] || fail "/readyz answered ready, and the daemon's log holds no line of its image probe passing: $(tail -n 30 "$evidence/daemon-1.log")"
note "the daemon of $daemon_image serves at $addr:13370, /readyz $(on_net "http://$addr:13370/readyz") after ${waited}s"
note "its image probe: ${probe:0:600}"
pass

begin pods-ready
running "$daemon_container" || fail "the daemon exited: $(docker logs --tail 30 "$daemon_container" 2>&1)"
act pods-ready observe 30m LEGION_E2E_CHECK=pods-ready LEGION_E2E_STORE_DSN="$store_dsn"
kind_k -n legion get pods,sandboxes -o yaml >"$evidence/pods-ready.yaml"
pass

begin startup-receipts
running "$daemon_container" || fail "the daemon exited: $(docker logs --tail 30 "$daemon_container" 2>&1)"
act startup-receipts observe 20m LEGION_E2E_CHECK=startup-receipts LEGION_E2E_STORE_DSN="$store_dsn"
pass

begin steady
running "$daemon_container" || fail "the daemon exited: $(docker logs --tail 30 "$daemon_container" 2>&1)"
act steady observe 10m LEGION_E2E_CHECK=steady LEGION_E2E_STORE_DSN="$store_dsn"
kind_k -n legion get pods,sandboxes -o yaml >"$evidence/steady.yaml"
pass

begin cleanup
touch "$work/standins/stop"
timeout 60 docker wait "$standins" >/dev/null || fail "the stand-ins did not stop within 60s of their stop file"
keep_log "$standins" standins.log
missing=$(go_tests_passed "$evidence/standins.log" "$test_name") ||
  fail "the stand-ins printed no --- PASS line for $missing: a request no stand-in models failed them (standins.log, standins/dispatch-requests.jsonl)"
docker stop -t 60 "$daemon_container" >/dev/null
keep_log "$daemon_container" daemon-1.log
note "the daemon stopped, exit $(docker inspect -f '{{.State.ExitCode}}' "$daemon_container"); its whole log is daemon-1.log"
keep_log "$listener" listener.log
keep_log "$nats" nats.log
keep_log "$pg" postgres.log
docker rm -f -v "$daemon_container" "$standins" "$listener" "$nats" "$pg" "$net" >/dev/null
left=$(docker ps -a --filter "name=^$cluster-" --format '{{.Names}}')
[ "$left" = "$kind_node" ] || fail "the run's containers are not all gone; docker holds: $(tr '\n' ' ' <<<"$left")"
note "removed the run's containers by name; docker holds only its kind node $kind_node, which the EXIT trap deletes with the cluster and the work directory"
pass
run_end
