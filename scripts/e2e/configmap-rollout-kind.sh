#!/usr/bin/env bash
# The ConfigMap rollout live proof on a throwaway kind cluster. The real daemon runs as a process of
# its own, `legion start --config <stage>/legion.yaml` in a container of the daemon image, beside the
# real Postgres (the daemon's store and the session database), NATS, the Envoy listener built from
# this checkout, and the driver's stand-ins for Dispatch, GitHub's REST root and the model. The run
# seeds the store as a daemon that stopped mid-launch leaves it, so the daemon's own boot launches
# the issue pod and its controller keeper (`controller: daemon`) launches the controller's pod;
# nothing of the run launches either, and nothing of the run replaces either. Both pods run the
# worker image unchanged, with its own launcher, Oh My Pi and plugins, on the operator route the
# stage's ConfigMaps carry to the scripted model. Each role records what it read at its start
# through the production setup hook (runtime.kubernetes.setup), whose command is the proof's own
# reader and is the same in every stage. A deployment of a stage applies its ConfigMaps, then stops
# the daemon's container and starts a new one on the stage's legion.yaml, as a Recreate deployment
# does. The stages differ from before in their ConfigMap data and their config_digest line alone:
# after changes every family of startup data a pod consumes, and hold changes the operator route's
# models.yml, the file sub_path input, alone. The driver is
# packages/daemon/internal/daemon/configmap_rollout_live_test.go, one test whose LEGION_E2E_PHASE
# selects its act: stage, seed, stand-ins or observe. configmap_rollout_kind_test.go, untagged, writes
# every stage's files and builds every invalid bundle, and holds them to the loader and configdigest
# on every `go test`.
#
# Each check prints `== <name>`, what it observed and `ok <name> (<s>s)`; the first that fails ends
# the run, naming it, exit 2 for an input of the caller's and 1 otherwise. The last line is
# lib/run-verdict.sh's PASS or FAIL line. A driver act holds only when it exits 0 and prints its
# test's own `--- PASS` line (lib/go-tests-passed.sh), since a test that skipped exits 0 too. Each
# act's one JSON object is kept at results/<case>/<check>.json: the case is baseline for the
# project CMROLL, mutant for the fresh project CMMUT under the mutant daemon, and restored for
# CMMUT under the daemon image again.
#
#   prerequisites   amd64, the tools, the flags, and both images by digest
#   drivers         the driver's static test binary (-tags e2e), the listener of this checkout, and
#                   the mutant daemon: the checkout's two Go modules copied, configDigestMoved
#                   (internal/runtime/sandbox/drift.go) given `return false` as its first statement
#                   and nothing else, the diff kept, built as the daemon image's legion is, and held
#                   to that legion's `version` and `version --contracts`
#   cluster, agent-sandbox, gvisor, image   lib/kind-sandbox.sh's; the worker image in the node's
#                   containerd and the daemon image in the host's docker
#   services        one network namespace on the kind network, at one address, holding Postgres
#                   (databases legion, legion_cmmut and sessions), NATS with JetStream, the listener
#                   and the stand-ins, each answering there
#   stage-files     the before stage's ConfigMaps, legion.yaml and the project's own bundle, written
#                   and held to configdigest by the stage act, applied to the cluster and kept
#   bundle-refusals each invalid bundle built from that genuine bundle is refused by
#                   configdigest.ReadBundle with its cause's sentinel error, before any deployment of
#                   it, and both canonical vectors come out of configdigest.Digest; no cluster
#   seed            the seed act's issue, draws, slot, lifecycle, launching claim with its pending
#                   task, and providers Secret
#   daemon-boot     the daemon container passes its real boot, its image probe included, and /readyz
#                   answers ready; every daemon's whole log is kept, followed as it is written
#   pods-ready      the daemon's supervision holds the issue pod and the controller's pod Ready under
#                   gVisor, as its claim listing, its state route and the API server show them
#   startup-receipts  each role's setup receipt names its pod and role and the stage's bytes of every
#                   consumed input, its PI_CONFIG_FILES names every overlay wired to it, and Oh My Pi
#                   reached the scripted model under the model the operator route selects
#   steady          two or more of the daemon's own update passes, counted by its store's reads of
#                   pod_replacements, replace neither pod
#   bystanders      an unrelated bare Pod and a once-only Job, neither with the project's labels,
#                   each mounting the operator route's ConfigMap by sub_path; their snapshot is kept
#   after           the after stage deployed: a new issue pod and a new controller pod Ready under
#                   gVisor, the claims' locators naming them, the issue pod's update round over
#                   config_digest alone and the controller's relaunch naming the digest key in the
#                   daemon's log, each new pod's receipts of the after bytes, and Oh My Pi on the
#                   model the after route selects
#   repeat          a new daemon on the unchanged after stage: two update passes and two probe
#                   intervals with no uid changed, no generation moved and no round, relaunch or
#                   repoint in its log
#   hold            both claims suspended through the daemon's operator routes and the hold stage
#                   deployed: both pods unchanged past pod_update_grace_minutes and two passes; then
#                   both resumed, and both replaced by pods whose receipts show the hold bytes
#   exec            the final issue pod's implementer (lib/role-namespaces.sh's role_enter_sh) and the
#                   final controller pod (plain cat) read the sub_path file through kubectl exec as
#                   the hold stage holds it
#   bystanders-unchanged  the bystanders' snapshot is exactly the one kept
#   mutant          the first project's daemon stopped and its Sandboxes deleted; the fresh project
#                   CMMUT, its baseline and its after stage under the mutant daemon: the after
#                   check's UID and new-value assertions fail while the daemon's evidence shows it
#                   ready, registered and reconciling, which is the caught mutant; then the daemon
#                   image again on the same project and stage, which passes the after check
#   cleanup         the stand-ins stop with their --- PASS line (every Dispatch request answered by
#                   a board), the daemon stops, and the run removes the containers it started by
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
# flags belong to the published-image slice, and a run that names them is refused rather than run
# without them: --config-bundle <manifest> and --control stale-digest (--control none is this run).
# The cluster and every container are the run's own, named after it, and every kubectl call names
# the cluster's kubeconfig and context, so the caller's kubeconfig is never read. All of them are
# removed on any exit; CONFIGMAP_ROLLOUT_EVIDENCE_DIR (default a fresh /tmp directory, kept and
# printed) keeps the transcript, every stage file, each act's result, the invalid bundles, the
# mutant's diff, the stand-ins' request records, every container's log, the pods' YAML after each
# deployment, and on a failure what the cluster held.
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
# shellcheck source-path=SCRIPTDIR source=lib/role-namespaces.sh
. "$root/scripts/e2e/lib/role-namespaces.sh"

# The store's image: the pinned Postgres the repository's CI tests against.
pg_image=ghcr.io/cybermonklabs/legion/ci@sha256:32a3bcd5aa2eb8c25d0fbe2cf9d65a5a1ed43f38da0e50c09a476d5ba2422037

cluster=legion-cmroll-$$
work=$(mktemp -d "/tmp/legion-e2e-configmap-rollout.$$.XXXXXXXX")
# The containers of the run, each named after it: the services' network namespace and what runs in
# it, the one driver act that runs at a time, and the daemon that runs, <cluster>-daemon-<n>, n
# counting every daemon the run has started.
net=$cluster-net
pg=$cluster-pg
nats=$cluster-nats
listener=$cluster-listener
standins=$cluster-standins
act_container=$cluster-act
driver=$work/configmap-rollout.test
test_name=TestTheConfigMapRolloutLive
# The mutant daemon's legion, and where its container mounts it, read-only, as its entrypoint.
mutant_bin=$work/mutant/legion
mutant_entry=/opt/legion-mutant/legion
# The daemon that runs: its container, its log in the evidence, which a follower writes as the
# daemon writes it, and that follower's pid.
daemon_n=0
daemon_container=''
daemon_log=''
follower=''
# The project the run deploys, its key, its store's URL (set once Postgres runs), the stage it
# deploys and the case its results are kept under.
project=CMROLL
project_key=cmroll
mutant_project=CMMUT
dsn=''
stage=before
case_name=baseline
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
  local status=$? ended daemons
  ended=$(run_status "$status")
  [ -z "$follower" ] || kill "$follower" 2>/dev/null || true
  [ -z "$daemon_container" ] || keep_log "$daemon_container" "$daemon_log"
  keep_log "$standins" standins.log
  keep_log "$listener" listener.log
  keep_log "$nats" nats.log
  keep_log "$pg" postgres.log
  daemons=$(docker ps -aq --filter "name=^$cluster-daemon-" 2>/dev/null || true)
  # shellcheck disable=SC2086  # one container id a word
  [ -z "$daemons" ] || docker rm -f -v $daemons >/dev/null 2>&1 || true
  docker rm -f -v "$act_container" "$standins" "$listener" "$nats" "$pg" "$net" >/dev/null 2>&1 || true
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

# run_act NAME PHASE TIMEOUT [NAME=VALUE…] runs the driver's act PHASE in a busybox container that
# shares the services' network namespace, with the run's work and evidence directories at their own
# paths, the caller's user, the project, stage and case the run is at, and each NAME=VALUE in its
# environment. Its output reaches the transcript and act-NAME.log in the work directory. It answers
# 0 for an act that exited 0 and printed its test's own `--- PASS` line, 1 for a driver that failed,
# and 2 for one that exited 0 with no such line.
run_act() {
  local name=$1 phase=$2 timeout=$3 log=$work/act-$1.log pair status=0
  shift 3
  local options=()
  for pair in "$@"; do
    options+=(-e "$pair")
  done
  docker run --rm --name "$act_container" --network "container:$net" --cpus 1 --memory 1g --user "$(id -u):$(id -g)" \
    -v "$work:$work" -v "$evidence:$evidence" -e HOME=/tmp -e LEGION_E2E_PHASE="$phase" -e LEGION_E2E_WORK="$work" \
    -e LEGION_E2E_EVIDENCE="$evidence" -e LEGION_E2E_SERVICES_HOST="$addr" -e LEGION_E2E_PROJECT="$project" \
    -e LEGION_E2E_STAGE="$stage" -e LEGION_E2E_CASE="$case_name" "${options[@]}" \
    "$kind_busybox" "$driver" -test.count=1 -test.timeout="$timeout" -test.v -test.run "^$test_name\$" 2>&1 |
    tee "$log" || status=$?
  [ "$status" -eq 0 ] || return 1
  go_tests_passed "$log" "$test_name" >/dev/null || return 2
}

# act NAME PHASE TIMEOUT [NAME=VALUE…] is run_act, failing the check, naming NAME, when the driver
# fails and when it printed no `--- PASS` line of its test's own.
act() {
  local name=$1 status=0 missing
  run_act "$@" || status=$?
  case $status in
    0) ;;
    1) fail "the driver's $name act failed; its output is above" ;;
    *)
      missing=$(go_tests_passed "$work/act-$name.log" "$test_name" || true)
      fail "the driver's $name act printed no --- PASS line for $missing: it skipped, or -test.run matched no test; its output is above"
      ;;
  esac
}

# observe NAME CHECK TIMEOUT [NAME=VALUE…] runs the observe act of CHECK for the project, with its
# store's URL and the log of the daemon that runs.
observe() {
  local name=$1 check_name=$2 timeout=$3
  shift 3
  act "$name" observe "$timeout" LEGION_E2E_CHECK="$check_name" LEGION_E2E_STORE_DSN="$dsn" \
    LEGION_E2E_DAEMON_LOG="${daemon_log:+$evidence/$daemon_log}" "$@"
}

# stage_act NAME writes the project's stage through the stage act, which holds it to every rule the
# untagged test holds it to, and keeps every stage file in the evidence.
stage_act() {
  act "$1" stage 10m LEGION_E2E_IMAGE="$worker_image" LEGION_E2E_KUBECONFIG="$work/kubeconfig-internal" \
    LEGION_E2E_KUBE_CONTEXT="$kind_context" LEGION_E2E_KIND_NODE="$kind_node" LEGION_E2E_COMMIT="$head" \
    LEGION_E2E_STORE_DSN="$dsn"
  mkdir -p "$evidence/stages"
  cp -R "$work/stages/." "$evidence/stages/"
}

# apply_stage applies the project's stage's ConfigMaps, the first half of its deployment.
apply_stage() {
  jq '{apiVersion: "v1", kind: "List", items: .}' "$work/stages/$project_key/$stage/configmaps.json" >"$work/configmaps-list.json"
  kind_k apply -f "$work/configmaps-list.json"
}

# stop_daemon stops the daemon that runs, if one does, waits for its log's follower, keeps its
# whole log, and removes its container.
stop_daemon() {
  [ -n "$daemon_container" ] || return 0
  docker stop -t 60 "$daemon_container" >/dev/null
  wait "$follower" 2>/dev/null || true
  follower=''
  keep_log "$daemon_container" "$daemon_log"
  note "the daemon $daemon_container stopped, exit $(docker inspect -f '{{.State.ExitCode}}' "$daemon_container"); its whole log is $daemon_log"
  docker rm -f -v "$daemon_container" >/dev/null
  daemon_container=''
}

# start_daemon STAGE [mutant] is the second half of a deployment: it stops the daemon that runs
# (stop_daemon) and starts the next on the project's STAGE legion.yaml, as a Recreate deployment
# does, from the daemon image, its own `legion start`, or, with mutant, the same image with its
# entrypoint replaced by the mutant legion, mounted read-only. It follows the container's log into
# the evidence, which the observe acts read, waits up to 20 minutes for /readyz, and requires the
# log's line of the worker image passing its probe: a failed boot fails the check, quoting the
# daemon's last lines.
start_daemon() {
  local file=$work/stages/$project_key/$1/legion.yaml waited=0 probe binary="the daemon image's legion"
  local entry=()
  if [ "${2:-}" = mutant ]; then
    entry=(-v "$mutant_bin:$mutant_entry:ro" --entrypoint "$mutant_entry")
    binary="the mutant legion at $mutant_entry"
  fi
  stop_daemon
  daemon_n=$((daemon_n + 1))
  daemon_container=$cluster-daemon-$daemon_n
  daemon_log=daemon-$daemon_n.log
  docker run -d --name "$daemon_container" --network "container:$net" --cpus 2 --memory 3g --user "$(id -u):$(id -g)" \
    -v "$work:$work" --env-file "$work/secrets/daemon-$project_key.env" "${entry[@]}" "$daemon_image" start --config "$file" >/dev/null
  docker logs -f "$daemon_container" >"$evidence/$daemon_log" 2>&1 &
  follower=$!
  until on_net "http://$addr:13370/readyz" >/dev/null 2>&1; do
    running "$daemon_container" || fail "the daemon $daemon_container exited before /readyz answered ready; its last lines: $(docker logs --tail 30 "$daemon_container" 2>&1)"
    [ "$waited" -lt 1200 ] || fail "/readyz did not answer ready within 20 minutes; the daemon's last lines: $(docker logs --tail 30 "$daemon_container" 2>&1)"
    sleep 5
    waited=$((waited + 5))
  done
  probe=$(docker logs "$daemon_container" 2>&1 | grep -F 'the worker image passed its probe' || true)
  [ -n "$probe" ] || fail "/readyz answered ready, and the daemon's log holds no line of its image probe passing: $(docker logs --tail 30 "$daemon_container" 2>&1)"
  note "the daemon $daemon_container, $binary in $daemon_image, on $project's $1 legion.yaml, serves at $addr:13370, /readyz $(on_net "http://$addr:13370/readyz") after ${waited}s; its log is $daemon_log"
  note "its image probe: ${probe:0:600}"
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
      refuse "--config-bundle is not in this slice: validating and deploying a producer's bundle is the published-image slice's, so a run naming one is refused rather than run on the proof's own bundle"
      ;;
    --control)
      case $value in
        none) control=none ;;
        stale-digest) refuse "--control stale-digest is not in this slice: the stale-digest control belongs to the published-image slice, so a run naming it is refused rather than run as the head's proof" ;;
        *) refuse "--control takes none or stale-digest, not $value" ;;
      esac
      ;;
  esac
done
[ "$(uname -m)" = x86_64 ] || fail "the proof runs on amd64 (x86_64) only, since the gVisor release it installs and the binaries it builds are amd64; this host is $(uname -m)"
for tool in docker go git kubectl curl jq zstd tar sha256sum sha512sum od timeout awk diff cmp; do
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
docker pull -q "$daemon_image" >/dev/null
image_version=$(docker run --rm "$daemon_image" version)
image_contracts=$(docker run --rm "$daemon_image" version --contracts)
note "the daemon image's legion: $image_version; $(sed -n 1,2p <<<"$image_contracts" | tr '\n' ' ')"
# The mutant: a disposable copy of the checkout's two Go modules and their go.work, as the worker
# image's go stage copies them (packages/daemon/docker/worker.Dockerfile), with one line added to
# internal/runtime/sandbox/drift.go: configDigestMoved returns false as its first statement, so
# no pod's config_digest reads as moved, while every parse and every mount stays.
mutant_src=$work/mutant-src
drift=packages/daemon/internal/runtime/sandbox/drift.go
mkdir -p "$mutant_src" "$(dirname "$mutant_bin")"
git -C "$root" ls-files -z -- go.work go.work.sum packages/daemon packages/envoy | tar -C "$root" --null -T - -cf - | tar -C "$mutant_src" -xf -
cp "$mutant_src/$drift" "$work/drift.go.orig"
awk '{ print } /^func configDigestMoved\(held, want string\) bool \{$/ { print "\treturn false"; n++ } END { exit n != 1 }' \
  "$work/drift.go.orig" >"$mutant_src/$drift" ||
  fail "$drift holds no one line opening configDigestMoved(held, want string) bool to put the mutant's statement under"
diff -u --label "a/$drift" --label "b/$drift" "$work/drift.go.orig" "$mutant_src/$drift" >"$evidence/mutant.diff" || true
added=$(grep -E '^\+' "$evidence/mutant.diff" | grep -vE '^\+\+\+ ' || true)
removed=$(grep -E '^-' "$evidence/mutant.diff" | grep -vE '^--- ' || true)
[ "$added" = "$(printf '+\treturn false')" ] && [ -z "$removed" ] ||
  fail "the mutant's diff is not the one line added to configDigestMoved: $(cat "$evidence/mutant.diff")"
# The image's legion is linked with its commit (main.revision) and its contract order stamp
# (api.contractOrder), which `legion version` and `legion version --contracts` print back; the
# mutant is linked with the same, so its daemon API numbers each contract entry as the image's does.
revision=$(sed -n 's/^legion .* commit \([0-9a-f]\{40\}\)$/\1/p' <<<"$image_version")
ldflags=''
[ -z "$revision" ] || ldflags="-X main.revision=$revision"
if [ "$(sed -n 2p <<<"$image_contracts")" = "order stamped" ]; then
  stamp=v1:$(sed -n '3,$p' <<<"$image_contracts" | awk '{ print $1 }' | paste -sd, -)
  ldflags="$ldflags -X github.com/sjawhar/legion/daemon/internal/api.contractOrder=$stamp"
fi
(cd "$mutant_src" && go work edit -dropuse=./packages/envoy/infra -dropuse=./tools)
CGO_ENABLED=0 go -C "$mutant_src/packages/daemon" build -ldflags "$ldflags" -o "$mutant_bin" ./cmd/legion
[ "$("$mutant_bin" version)" = "$image_version" ] ||
  fail "the mutant's legion version is '$("$mutant_bin" version)', the image's '$image_version'"
[ "$("$mutant_bin" version --contracts)" = "$image_contracts" ] ||
  fail "the mutant's legion version --contracts differs from the image's: $(diff <(echo "$image_contracts") <("$mutant_bin" version --contracts) || true)"
note "the mutant legion $mutant_bin, sha256 $(sha256sum <"$mutant_bin" | cut -c1-64), $(go version "$mutant_bin" | sed 's/^[^:]*: //'); the image's legion: $(docker run --rm --entrypoint sh "$daemon_image" -c 'go version "$(command -v legion)"' 2>/dev/null | sed 's/^[^:]*: //' || echo 'its Go version unread')"
note "its version and contracts are the image's; its diff from the checkout (mutant.diff):"
while IFS= read -r line; do note "  $line"; done <"$evidence/mutant.diff"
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
for database in legion legion_cmmut sessions; do
  docker exec "$pg" createdb -U postgres "$database"
done
dsn="postgres://postgres:$POSTGRES_PASSWORD@$addr:5432/legion?sslmode=disable"
mutant_dsn="postgres://postgres:$POSTGRES_PASSWORD@$addr:5432/legion_cmmut?sslmode=disable"
session_dsn="postgres://postgres:$POSTGRES_PASSWORD@$addr:5432/sessions?sslmode=disable"
note "Postgres at $addr:5432, databases legion and legion_cmmut (each project's daemon store) and sessions (every pod's Oh My Pi sessions): $(docker exec "$pg" postgres --version)"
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
  "$kind_busybox" "$driver" -test.count=1 -test.timeout=240m -test.v -test.run "^$test_name\$" >/dev/null
for waited in $(seq 0 60); do
  [ -e "$work/standins/ready" ] && break
  running "$standins" || fail "the stand-ins exited before they served: $(docker logs --tail 40 "$standins" 2>&1)"
  [ "$waited" -lt 60 ] || fail "the stand-ins were not ready within 60s: $(docker logs --tail 40 "$standins" 2>&1)"
  sleep 1
done
await "$standins" "http://$addr:8090/healthz" 10
await "$standins" "http://$addr:8092/healthz" 10
await "$standins" "http://$addr:8091/v1/models" 10
await "$standins" "http://$addr:3128/healthz" 10
note "the stand-ins: Dispatch of $project at $addr:8090 and of $mutant_project at $addr:8092, the model at $addr:8091, GitHub's CONNECT proxy at $addr:3128"
pass

begin stage-files
stage_act stage
apply_stage
note "config_digest $(jq -r .observed.configDigest "$evidence/results/$case_name/stage-files.json"); the stage's files and the bundle are in $evidence/stages/$project_key"
pass

begin bundle-refusals
observe bundle-refusals bundle-refusals 10m
pass

begin seed
act seed seed 10m LEGION_E2E_STORE_DSN="$dsn" LEGION_E2E_SESSION_DSN="$session_dsn"
pass

begin daemon-boot
start_daemon before
pass

begin pods-ready
observe pods-ready pods-ready 30m
kind_k -n legion get pods,sandboxes -o yaml >"$evidence/pods-ready.yaml"
pass

begin startup-receipts
running "$daemon_container" || fail "the daemon exited: $(docker logs --tail 30 "$daemon_container" 2>&1)"
observe startup-receipts startup-receipts 20m
pass

begin steady
running "$daemon_container" || fail "the daemon exited: $(docker logs --tail 30 "$daemon_container" 2>&1)"
observe steady steady 10m
kind_k -n legion get pods,sandboxes -o yaml >"$evidence/steady.yaml"
pass

begin bystanders
observe bystanders bystanders 10m
pass

begin after
stage=after
stage_act after-stage
apply_stage
start_daemon after
observe after after 20m LEGION_E2E_FROM="$case_name/pods-ready" LEGION_E2E_FROM_STAGE=before
kind_k -n legion get pods,sandboxes -o yaml >"$evidence/after.yaml"
pass

begin repeat
start_daemon after
observe repeat repeat 15m LEGION_E2E_FROM="$case_name/after"
pass

begin hold
observe hold-suspend hold-suspend 10m LEGION_E2E_FROM="$case_name/after"
stage=hold
stage_act hold-stage
apply_stage
start_daemon hold
observe hold hold 30m LEGION_E2E_FROM="$case_name/hold-suspend" LEGION_E2E_FROM_STAGE=after
kind_k -n legion get pods,sandboxes -o yaml >"$evidence/hold.yaml"
pass

begin exec
# The sub_path file: the record of the operator route's provider file, whose key is not its
# projected path, and the hold stage's bytes of it, as its ConfigMap holds them.
models_key=operator-models
held=$evidence/results/$case_name/hold.json
path=$(jq -r --arg key "$models_key" '.[] | select(.key == $key) | .destination' "$work/stages/$project_key/hold/inputs.json")
jq -j --arg key "$models_key" '.[] | .data[$key] // empty' "$work/stages/$project_key/hold/configmaps.json" >"$work/exec-want"
[ -n "$path" ] && [ -s "$work/exec-want" ] || fail "the hold stage names no consumed input of the key $models_key"
want_sum=$(sha256sum <"$work/exec-want" | cut -c1-64)
reads='[]'
for role in implementer controller; do
  pod=$(jq -r --arg role "$role" '.observed.pods[] | select(.role == $role) | .pod' "$held")
  uid=$(jq -r --arg role "$role" '.observed.pods[] | select(.role == $role) | .uid' "$held")
  container=$(jq -r --arg role "$role" '.observed.pods[] | select(.role == $role) | .container' "$held")
  [ -n "$pod" ] && [ -n "$uid" ] && [ -n "$container" ] || fail "hold's result keeps no final $role pod"
  [ "$(kind_k -n legion get pod "$pod" -o jsonpath='{.metadata.uid}')" = "$uid" ] || fail "the $role pod $pod is not the final pod $uid hold kept"
  if [ "$role" = controller ]; then
    route='plain cat'
    kind_k -n legion exec "$pod" -c "$container" -- cat "$path" >"$work/exec-$role"
  else
    route='role_enter_sh'
    kind_k -n legion exec "$pod" -c "$container" -- sh -c "$role_enter_sh" role-enter "$role" cat "$path" >"$work/exec-$role"
  fi
  [ "$(kind_k -n legion get pod "$pod" -o jsonpath='{.metadata.uid}')" = "$uid" ] || fail "the $role pod $pod was replaced while it was read"
  cp "$work/exec-$role" "$evidence/exec-$role-models.yml"
  sum=$(sha256sum <"$work/exec-$role" | cut -c1-64)
  bytes=$(wc -c <"$work/exec-$role")
  cmp -s "$work/exec-want" "$work/exec-$role" ||
    fail "$role in pod $pod (uid $uid) reads $path through $route as sha256 $sum ($bytes bytes); the hold stage holds sha256 $want_sum"
  note "$role in pod $pod (uid $uid), through $route in container $container: $path is sha256 $sum, $bytes bytes, the hold stage's"
  reads=$(jq -c --arg role "$role" --arg pod "$pod" --arg uid "$uid" --arg container "$container" --arg route "$route" \
    --arg sum "$sum" --argjson bytes "$bytes" '. + [{role: $role, pod: $pod, uid: $uid, container: $container, route: $route, sha256: $sum, bytes: $bytes}]' <<<"$reads")
done
jq -n --arg case "$case_name" --arg path "$path" --arg key "$models_key" --arg sum "$want_sum" --argjson bytes "$(wc -c <"$work/exec-want")" \
  --argjson reads "$reads" '{check: "exec", case: $case, stage: "hold",
    observed: {path: $path, key: $key, want: {sha256: $sum, bytes: $bytes}, reads: $reads}}' >"$evidence/results/$case_name/exec.json"
note "result $(jq -c . "$evidence/results/$case_name/exec.json")"
pass

begin bystanders-unchanged
observe bystanders-unchanged bystanders-unchanged 10m
pass

begin mutant
# The first project's daemon stops and its Sandboxes go before the mutant's project starts: the
# runner holds two projects' pods with neither to spare, and a launcher of the first project would
# otherwise dial the mutant's daemon at the stream address every daemon of the run is reached at.
stop_daemon
first=$(kind_k -n legion get sandboxes -l "legion.dev/project=$project_key" -o name | tr '\n' ' ')
kind_k -n legion delete sandboxes -l "legion.dev/project=$project_key" --wait=true --timeout=5m >/dev/null
for waited in $(seq 0 60); do
  [ -z "$(kind_k -n legion get pods -l "legion.dev/project=$project_key" -o name)" ] && break
  [ "$waited" -lt 60 ] || fail "the first project's pods were not gone within 5 minutes of their Sandboxes' delete"
  sleep 5
done
note "deleted the first project's Sandboxes for the runner's capacity, its checks done: $first"
project=$mutant_project project_key=cmmut dsn=$mutant_dsn case_name=mutant stage=before
stage_act mutant-stage
apply_stage
act mutant-seed seed 10m LEGION_E2E_STORE_DSN="$dsn" LEGION_E2E_SESSION_DSN="$session_dsn"
start_daemon before mutant
observe mutant-pods-ready pods-ready 30m
observe mutant-receipts startup-receipts 20m
stage=after
stage_act mutant-after-stage
apply_stage
start_daemon after mutant
result=$evidence/results/$case_name/after.json
rm -f "$result"
if run_act mutant-after observe 20m LEGION_E2E_CHECK=after LEGION_E2E_STORE_DSN="$dsn" \
  LEGION_E2E_DAEMON_LOG="$evidence/$daemon_log" LEGION_E2E_FROM="$case_name/pods-ready" LEGION_E2E_FROM_STAGE=before; then
  fail "the mutant daemon passed case 2's assertions: its rollout replaced the pods although configDigestMoved returns false"
fi
[ -s "$result" ] ||
  fail "the mutant's after act ended with no result: a setup error, a failed read or a check that never ran is no caught mutant; its output is above"
jq -e '.observed.verdict == "assertions-failed"' "$result" >/dev/null ||
  fail "the mutant's after act did not end on its assertions: $(jq -c '.observed | {verdict, failed}' "$result")"
jq -e '.observed.reconciling.healthy' "$result" >/dev/null ||
  fail "the mutant daemon showed no healthy reconciling daemon over the check's window, so its failed assertions catch nothing: $(jq -c .observed.reconciling "$result")"
jq -e '.observed.valueAssertions - .observed.failed | length == 0' "$result" >/dev/null ||
  fail "the mutant held a UID or new-value assertion: it failed $(jq -c .observed.failed "$result"), and must fail every one of $(jq -c .observed.valueAssertions "$result")"
running "$daemon_container" || fail "the mutant daemon exited: $(docker logs --tail 30 "$daemon_container" 2>&1)"
while IFS= read -r line; do
  note "caught: $line"
done < <(jq -r '.observed.assertions[] | select(.held | not) | "\(.name) did not hold: \(.observed | tojson | .[0:600])"' "$result")
note "the mutant daemon reconciled through it: $(jq -c .observed.reconciling "$result")"
jq -n --slurpfile after "$result" --rawfile diff "$evidence/mutant.diff" --arg binary "$(sha256sum <"$mutant_bin" | cut -c1-64)" \
  --arg image "$daemon_image" --arg deleted "$first" '{check: "mutant", case: "mutant", stage: "after",
    observed: {caught: true, diff: $diff, mutantSha256: $binary, daemonImage: $image,
      deletedFirstProjectSandboxes: ($deleted | split(" ") | map(select(. != ""))),
      failed: [$after[0].observed.assertions[] | select(.held | not) | {name, observed}],
      valueAssertions: $after[0].observed.valueAssertions, reconciling: $after[0].observed.reconciling}}' \
  >"$evidence/results/$case_name/mutant.json"
kind_k -n legion get pods,sandboxes -o yaml >"$evidence/mutant.yaml"
case_name=restored
start_daemon after
observe restored-after after 20m LEGION_E2E_FROM="mutant/pods-ready" LEGION_E2E_FROM_STAGE=before
kind_k -n legion get pods,sandboxes -o yaml >"$evidence/restored.yaml"
pass

begin cleanup
touch "$work/standins/stop"
timeout 60 docker wait "$standins" >/dev/null || fail "the stand-ins did not stop within 60s of their stop file"
keep_log "$standins" standins.log
missing=$(go_tests_passed "$evidence/standins.log" "$test_name") ||
  fail "the stand-ins printed no --- PASS line for $missing: a request no stand-in models failed them (standins.log, standins/dispatch-requests.jsonl)"
stop_daemon
keep_log "$listener" listener.log
keep_log "$nats" nats.log
keep_log "$pg" postgres.log
docker rm -f -v "$standins" "$listener" "$nats" "$pg" "$net" >/dev/null
left=$(docker ps -a --filter "name=^$cluster-" --format '{{.Names}}')
[ "$left" = "$kind_node" ] || fail "the run's containers are not all gone; docker holds: $(tr '\n' ' ' <<<"$left")"
note "removed the run's containers by name; docker holds only its kind node $kind_node, which the EXIT trap deletes with the cluster and the work directory"
pass
run_end
