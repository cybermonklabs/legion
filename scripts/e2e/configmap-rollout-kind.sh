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
# selects its act: stage, seed, stand-ins or observe, and in published mode bundle and control.
# configmap_rollout_kind_test.go, untagged, writes every stage's files, builds every invalid
# bundle, the stale-digest control and the fixture derived from a producer's bundle, and holds them
# to the loader and configdigest on every `go test`.
#
# Each check prints `== <name>`, what it observed and `ok <name> (<s>s)`; the first that fails ends
# the run, naming it, exit 2 for an input of the caller's and 1 otherwise. The last line is
# lib/run-verdict.sh's PASS or FAIL line. A driver act holds only when it exits 0 and prints its
# test's own `--- PASS` line (lib/go-tests-passed.sh), since a test that skipped exits 0 too. Each
# act's one JSON object is kept at results/<case>/<check>.json: in checkout mode the case is
# baseline for the project CMROLL, mutant for the fresh project CMMUT under the mutant daemon, and
# restored for CMMUT under the daemon image again; published mode's cases are below.
#
# Checkout mode, the run with neither --release-commit nor both image flags:
#
#   prerequisites   amd64, the tools, the flags, and both images by digest
#   drivers         the driver's static test binary (-tags e2e), the listener and envoy's
#                   fixturebuckets of this checkout, and
#                   the mutant daemon: the checkout's two Go modules copied, configDigestMoved
#                   (internal/runtime/sandbox/drift.go) given `return false` as its first statement
#                   and nothing else, the diff kept, built as the daemon image's legion is, and held
#                   to that legion's `version` and `version --contracts`
#   cluster, agent-sandbox, gvisor, image   lib/kind-sandbox.sh's; the worker image in the node's
#                   containerd and the daemon image in the host's docker
#   services        one network namespace on the kind network, at one address, holding Postgres
#                   (databases legion, legion_cmmut and sessions), NATS with JetStream holding the
#                   buckets a listener copies (fixturebuckets), the listener and the stand-ins, each
#                   answering there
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
# Published mode, the run of --release-commit <commit>, or of both --daemon-image and
# --worker-image, runs published images and builds no daemon: the daemon container runs the daemon
# image's own `legion start` (its own entrypoint), and a run that would start any other legion
# fails. Its checks:
#
#   prerequisites   as checkout mode's; --config-bundle names a readable file
#   release         (--release-commit) the Legion release of the commit: its legion-v<version> tag
#                   at the commit (git ls-remote), its release's `## Worker image` section naming the
#                   digest of ghcr.io/cybermonklabs/legion-worker:sha-<12 hex>, the image's labels
#                   naming the commit and the version, and its attestation where gh can verify it;
#                   that one image is both the daemon image and the base worker image
#   compatibility   both images pulled; the daemon image's entrypoint is legion; each image's
#                   `legion version` and `legion version --contracts`; the worker's contracts equal
#                   the daemon's; a worker image that is not the daemon image carries the legion,
#                   byte for byte, of the Legion base worker published for the commit that legion
#                   names, whatever the image's own revision; each image's digest, labels, base and
#                   attestation are kept
#   drivers         the driver and the listener, as checkout mode's, and no daemon
#   bundle          (--config-bundle) configdigest.ReadBundle validates the producer's bundle
#                   whole, a refusal ending the run with its sentinel errors, and both canonical
#                   vectors are reproduced; no cluster exists yet
#   cluster, agent-sandbox, gvisor, image, services   as checkout mode's, with the bundle's
#                   namespace and the bundle project's Dispatch stand-in for a bundle
#   stage-files     the driver's own before and after stages of CMROLL, or the fixture derived from
#                   the bundle: each environment setting of the producer's legion.yaml set to the
#                   run's, each recorded by key, the sha256 of the producer's value and the
#                   fixture's value, with the producer binding (the pod's volumes, mounts and
#                   config_digest, and every ConfigMap) held byte for byte; with --control
#                   stale-digest, each after case's control: its legion.yaml with the before
#                   config_digest alone, never sent through bundle validation
#   bundle-refusals as checkout mode's, on the driver's own stages alone
#   published-<case>-before, published-<case>   for each after case (after, or each bundle
#                   family): a fresh, stable before deployment of the project (its seed, its daemon
#                   on before, pods-ready, startup-receipts and steady, its own baselines), then the
#                   case's data and digest deployed and the after check's assertions, which must hold
#   stale-digest-<case>-before, stale-digest-<case>   with --control stale-digest: another fresh
#                   before deployment, then the case's data deployed under the before config_digest;
#                   the same after check must fail on its UID and new-value assertions while the
#                   same published images reconcile (ready, controller registered, claims located,
#                   two update passes), as checkout mode's mutant does; a parse error, a refusal, a
#                   failed boot or no reconciliation fails the run instead
#   cleanup         as checkout mode's
#
# Each fresh deployment after the first stops the daemon, deletes the project's Sandboxes and waits
# for their pods and the claims they own to go, restarts NATS and the listener, gives the
# project's Dispatch stand-in a fresh board, makes the project's store and the session database
# anew and empties the daemon's state directory; the evidence names what it deleted.
#
# Run it from a checkout on an amd64 (x86_64) Linux host, with docker, go, git, kubectl, curl, jq,
# zstd and a tar that supports --zstd installed, as
#   bash scripts/e2e/configmap-rollout-kind.sh [--daemon-image <ref@sha256>] [--worker-image <ref@sha256>]
#   bash scripts/e2e/configmap-rollout-kind.sh --release-commit <40 hex> [--config-bundle <manifest>] [--control none|stale-digest]
#   bash scripts/e2e/configmap-rollout-kind.sh --daemon-image <ref@sha256> --worker-image <ref@sha256> [--config-bundle <manifest>] [--control none|stale-digest]
# It installs kind v0.33.0 by sha256 (lib/kind-sandbox.sh's kind_sandbox_install_kind) unless
# LEGION_E2E_KIND names a kind binary. In checkout mode the worker image is --worker-image, else
# LEGION_E2E_IMAGE, else the worker image of the checkout's own commit,
# ghcr.io/cybermonklabs/legion-worker:sha-<12 hex of HEAD> read by digest, which e2e.yaml's
# head-worker-image job builds before the proof starts; the daemon image is --daemon-image, else the
# worker image, whose entrypoint is `legion`. That is why .github/e2e-scripts.json marks the row
# dispatch_only and head_worker_image: e2e.yaml runs it on
# `gh workflow run e2e.yaml --ref <branch> -f script=configmap-rollout-kind`. Published mode's row
# is configmap-rollout-published-kind.sh, which builds no head image. Every image is named by
# digest; a tag is refused. --config-bundle and --control stale-digest belong to published mode,
# and a checkout run that names either is refused (--control none is the default). A producer's
# bundle is private: the run copies none of its files and none of its values into the evidence,
# its setup hook prints hashes alone, and its evidence is digests, names and the substitution
# record. The cluster and every container are the run's own, named after it, and every kubectl
# call names the cluster's kubeconfig and context, so the caller's kubeconfig is never read. All of
# them are removed on any exit; CONFIGMAP_ROLLOUT_EVIDENCE_DIR (default a fresh /tmp directory, kept
# and printed) keeps the transcript, every stage file of the driver's own stages, each act's
# result, the invalid bundles, the mutant's diff, the stand-ins' request records, every container's
# log, the pods' YAML after each deployment of the driver's own stages, and on a failure what the
# cluster held.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)

usage() {
  echo "usage: bash scripts/e2e/configmap-rollout-kind.sh [--daemon-image <ref@sha256>] [--worker-image <ref@sha256>] [--release-commit <40 hex>] [--config-bundle <manifest>] [--control none|stale-digest]"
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
# How many times a fresh deployment has restarted NATS and the listener (reset_deployment), which
# names the logs it keeps of the ones it replaced.
bus_n=0
# The project the run deploys, its key, its store's URL (set once Postgres runs), the stage it
# deploys and the case its results are kept under.
project=CMROLL
project_key=cmroll
mutant_project=CMMUT
dsn=''
session_dsn=''
stage=before
case_name=baseline
addr=''
# The run's mode (checkout or published), the release commit, the producer's bundle (its manifest,
# by absolute path) and the control a published run makes, the namespace the project's pods run in,
# and the names of the project's store and of the session database.
mode=checkout
release_commit=''
bundle=''
control=none
namespace=legion
store_db=legion
session_db=sessions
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
# paths, the caller's user, the project, stage and case the run is at, the producer's bundle's
# directory read-only and its manifest named where the run has one, and each NAME=VALUE in its
# environment. The project's store URL and the session database's URL, which hold Postgres's
# password, reach it as LEGION_E2E_STORE_DSN and LEGION_E2E_SESSION_DSN through an env file the
# caller's user alone reads, never through its arguments. Its output reaches the transcript and
# act-NAME.log in the work directory. It answers 0 for an act that exited 0 and printed its test's
# own `--- PASS` line, 1 for a driver that failed, and 2 for one that exited 0 with no such line.
run_act() {
  local name=$1 phase=$2 timeout=$3 log=$work/act-$1.log pair status=0 env_file=$work/secrets/act.env
  shift 3
  local options=()
  for pair in "$@"; do
    options+=(-e "$pair")
  done
  if [ -n "$bundle" ]; then
    options+=(-v "$(dirname "$bundle"):$(dirname "$bundle"):ro" -e "LEGION_E2E_BUNDLE=$bundle")
  fi
  [ -d "$work/secrets" ] || mkdir -m 700 "$work/secrets"
  (umask 077 && printf 'LEGION_E2E_STORE_DSN=%s\nLEGION_E2E_SESSION_DSN=%s\n' "$dsn" "$session_dsn" >"$env_file")
  docker run --rm --name "$act_container" --network "container:$net" --cpus 1 --memory 1g --user "$(id -u):$(id -g)" \
    -v "$work:$work" -v "$evidence:$evidence" -e HOME=/tmp -e LEGION_E2E_PHASE="$phase" -e LEGION_E2E_WORK="$work" \
    -e LEGION_E2E_EVIDENCE="$evidence" -e LEGION_E2E_SERVICES_HOST="$addr" -e LEGION_E2E_PROJECT="$project" \
    -e LEGION_E2E_STAGE="$stage" -e LEGION_E2E_CASE="$case_name" --env-file "$env_file" "${options[@]}" \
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

# observe NAME CHECK TIMEOUT [NAME=VALUE…] runs the observe act of CHECK for the project, with the
# log of the daemon that runs (run_act hands it the project's store URL).
observe() {
  local name=$1 check_name=$2 timeout=$3
  shift 3
  act "$name" observe "$timeout" LEGION_E2E_CHECK="$check_name" \
    LEGION_E2E_DAEMON_LOG="${daemon_log:+$evidence/$daemon_log}" "$@"
}

# stage_act NAME [PHASE] writes the project's stage through the stage act, which holds it to every
# rule the untagged test holds it to, or, with PHASE control, the stale-digest control of the after
# case the stage names, and keeps every stage file in the evidence, but a producer's bundle's.
stage_act() {
  act "$1" "${2:-stage}" 10m LEGION_E2E_IMAGE="$worker_image" LEGION_E2E_KUBECONFIG="$work/kubeconfig-internal" \
    LEGION_E2E_KUBE_CONTEXT="$kind_context" LEGION_E2E_KIND_NODE="$kind_node" LEGION_E2E_COMMIT="$head"
  [ -z "$bundle" ] || return 0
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
# does, from the daemon image, its own `legion start`, or, with mutant, which checkout mode alone
# runs, the same image with its entrypoint replaced by the mutant legion, mounted read-only. It
# follows the container's log into the evidence, which the observe acts read, waits up to 20
# minutes for /readyz, and requires the log's line of the worker image passing its probe: a failed
# boot fails the check, quoting the daemon's last lines.
start_daemon() {
  local file=$work/stages/$project_key/$1/legion.yaml waited=0 probe binary="the daemon image's legion"
  local entry=()
  if [ "${2:-}" = mutant ]; then
    [ "$mode" = checkout ] || fail "published mode starts no legion but the daemon image's own, and this start would run the mutant legion built from the checkout"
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
  if [ "$mode" = published ]; then
    note "its container runs $(docker inspect -f '{{.Config.Image}} with its entrypoint {{json .Config.Entrypoint}} and the arguments {{json .Args}}' "$daemon_container"): the daemon image's own legion"
  fi
  note "its image probe: ${probe:0:600}"
}

# dispatch_port is the port of the project's Dispatch stand-in, as configMapRolloutRun.dispatchPort
# gives it: the proof's own projects' each, and 8093 for a producer bundle's project.
dispatch_port() {
  case $project in
    CMROLL) echo 8090 ;;
    CMMUT) echo 8092 ;;
    *) echo 8093 ;;
  esac
}

# start_nats starts NATS with JetStream in the services' namespace, waits for its health, and
# creates the buckets a listener copies and no listener creates (fixturebuckets, run on loopback
# there, since it refuses any other server).
start_nats() {
  docker run -d --name "$nats" --network "container:$net" --cpus 1 --memory 512m "$nats_image" -js -m 8222 >/dev/null
  await "$nats" "http://$addr:8222/healthz?js-enabled-only=true" 60
  docker run --rm --network "container:$net" --user "$(id -u):$(id -g)" -v "$work:$work" "$kind_busybox" \
    "$work/fixturebuckets" -url nats://127.0.0.1:4222 >>"$evidence/fixturebuckets.log" 2>&1 ||
    fail "fixturebuckets could not create the listener's buckets on NATS: $(cat "$evidence/fixturebuckets.log")"
}

# start_listener starts the listener of the checkout in the services' namespace, which reaches NATS
# on loopback there, and waits for its health.
start_listener() {
  docker run -d --name "$listener" --network "container:$net" --cpus 1 --memory 512m --user "$(id -u):$(id -g)" \
    -v "$work:$work" --env-file "$work/secrets/listener.env" "$kind_busybox" "$work/listener" >/dev/null
  await "$listener" "http://$addr:9020/healthz" 60
}

# attestation IMAGE COMMIT prints one line: whether gh verifies, from the attestations GitHub's API
# serves for IMAGE's digest, that cybermonklabs/legion's worker-image.yaml on main built it from
# COMMIT on a GitHub-hosted runner (docs/kubernetes.md, "Pin by digest, never by tag"), or why it
# verified nothing. It records; the caller decides what an unverified image means.
attestation() {
  local image=$1 commit=$2 digest=${1##*@} answers status out
  answers=$work/attestations-${digest#sha256:}.json
  command -v gh >/dev/null || {
    echo "not verified: gh is not on PATH"
    return 0
  }
  status=$(curl -sS -o "$answers" -w '%{http_code}' -H 'Accept: application/vnd.github+json' \
    "https://api.github.com/repos/cybermonklabs/legion/attestations/$digest") || status=000
  case $status in
    200) ;;
    404)
      echo "not verified: cybermonklabs/legion holds no attestation of $digest"
      return 0
      ;;
    *)
      echo "not verified: GitHub's attestations API answered $status for $digest"
      return 0
      ;;
  esac
  jq -c '.attestations[].bundle' "$answers" >"$answers.jsonl" 2>/dev/null || true
  if out=$(gh attestation verify "oci://$image" --bundle "$answers.jsonl" --repo cybermonklabs/legion \
    --cert-identity https://github.com/cybermonklabs/legion/.github/workflows/worker-image.yaml@refs/heads/main \
    --source-ref refs/heads/main --source-digest "$commit" --deny-self-hosted-runners 2>&1); then
    echo "verified: cybermonklabs/legion's worker-image.yaml on main attested $digest, built from $commit"
  else
    echo "not verified: gh attestation verify answered: $(tail -n 1 <<<"$out")"
  fi
}

# legion_sha256 IMAGE prints the sha256 of the legion executable IMAGE's PATH finds.
legion_sha256() {
  # shellcheck disable=SC2016  # the image's shell expands it
  docker run --rm --entrypoint sh "$1" -c 'sha256sum "$(command -v legion)"' | cut -c1-64
}

# image_facts NAME IMAGE keeps IMAGE's facts at results/published/image-NAME.json: its digest and
# labels, its own legion's `version`, the commit that names and `version --contracts`, the sha256
# of that legion executable, the Legion base worker published for that commit
# (kind_sandbox_worker_image) and its legion's sha256, and IMAGE's attestation (attestation). It
# refuses an image whose legion does not run or names no commit.
image_facts() {
  local name=$1 image=$2 version contracts commit legion base base_legion='' attested
  version=$(docker run --rm --entrypoint legion "$image" version) || refuse "the $name image $image runs no \`legion version\`"
  contracts=$(docker run --rm --entrypoint legion "$image" version --contracts) || refuse "the $name image $image runs no \`legion version --contracts\`"
  commit=$(sed -n 's/^legion .* commit \([0-9a-f]\{40\}\)$/\1/p' <<<"$version")
  [ -n "$commit" ] || refuse "the $name image $image's legion names no commit: '$version'"
  legion=$(legion_sha256 "$image" 2>/dev/null) || legion=''
  [[ $legion =~ ^[0-9a-f]{64}$ ]] || refuse "the $name image $image holds no legion on its PATH to read"
  if base=$(kind_sandbox_worker_image "$commit"); then
    if [ "${base##*@}" = "${image##*@}" ]; then
      base_legion=$legion
    else
      docker pull -q "$base" >/dev/null || refuse "the Legion base worker $base of commit $commit cannot be pulled"
      base_legion=$(legion_sha256 "$base" 2>/dev/null) || base_legion=''
    fi
  else
    base=''
  fi
  attested=$(attestation "$image" "$commit")
  jq -n --arg image "$image" --arg version "$version" --arg contracts "$contracts" --arg commit "$commit" --arg legion "$legion" \
    --arg base "$base" --arg baseLegion "$base_legion" --arg attestation "$attested" \
    --argjson labels "$(docker image inspect -f '{{json .Config.Labels}}' "$image")" \
    '{image: $image, digest: ($image | sub("^[^@]*@"; "")), labels: ($labels // {}), version: $version, commit: $commit,
      contracts: $contracts, legionSha256: $legion, base: $base, baseLegionSha256: $baseLegion, attestation: $attestation}' \
    >"$evidence/results/published/image-$name.json"
  note "the $name image $image: $version, its legion sha256 $legion; the Legion base worker of $commit: ${base:-none published}; attestation: $attested"
}

# dump_pods NAME keeps the namespace's pods and Sandboxes as YAML in the evidence as NAME.yaml, but
# on a producer's bundle, whose pods' specification is no evidence a public run keeps.
dump_pods() {
  [ -z "$bundle" ] || return 0
  kind_k -n "$namespace" get pods,sandboxes -o yaml >"$evidence/$1.yaml"
}

# reset_deployment makes the project's next deployment a fresh one once a daemon has run on it: it
# stops the daemon, deletes the project's Sandboxes and waits for their pods and the volume claims
# they own to go, restarts NATS and the listener, keeping each one's log, gives the project's
# Dispatch stand-in a fresh board, makes the project's store and the session database anew, and
# empties the daemon's state directory. results/<case>/reset.json names what it deleted.
reset_deployment() {
  local sandboxes claims waited database
  stop_daemon
  sandboxes=$(kind_k -n "$namespace" get sandboxes -l "legion.dev/project=$project_key" -o jsonpath='{.items[*].metadata.name}')
  claims=$(kind_k -n "$namespace" get pvc -o json | jq -r --arg names " $sandboxes " \
    '.items[] | select(any(.metadata.ownerReferences[]?; .kind == "Sandbox" and (.name as $owner | $names | contains(" " + $owner + " ")))) | .metadata.name' | tr '\n' ' ')
  kind_k -n "$namespace" delete sandboxes -l "legion.dev/project=$project_key" --wait=true --timeout=5m >/dev/null
  for waited in $(seq 0 60); do
    [ -z "$(kind_k -n "$namespace" get pods -l "legion.dev/project=$project_key" -o name)" ] && break
    [ "$waited" -lt 60 ] || fail "the project's pods were not gone within 5 minutes of their Sandboxes' delete"
    sleep 5
  done
  if [ -n "${claims// /}" ]; then
    # shellcheck disable=SC2086  # one claim a word
    kind_k -n "$namespace" wait --for=delete pvc $claims --timeout=5m >/dev/null
  fi
  note "deleted $project's Sandboxes for a fresh deployment of it, its pods and the claims they owned gone: Sandboxes ${sandboxes:-none}, claims ${claims:-none}"
  bus_n=$((bus_n + 1))
  keep_log "$nats" "nats-$bus_n.log"
  keep_log "$listener" "listener-$bus_n.log"
  docker rm -f -v "$listener" "$nats" >/dev/null
  start_nats
  start_listener
  note "NATS and the listener started afresh, their earlier logs kept as nats-$bus_n.log and listener-$bus_n.log"
  rm -f "$work/standins/reset-$project.done"
  touch "$work/standins/reset-$project"
  for waited in $(seq 0 30); do
    [ -e "$work/standins/reset-$project.done" ] && break
    running "$standins" || fail "the stand-ins exited: $(docker logs --tail 40 "$standins" 2>&1)"
    [ "$waited" -lt 30 ] || fail "the stand-ins gave $project's Dispatch no fresh board within 30s of its reset file"
    sleep 1
  done
  for database in "$store_db" "$session_db"; do
    docker exec "$pg" dropdb -U postgres --force "$database"
    docker exec "$pg" createdb -U postgres "$database"
  done
  rm -rf "$work/state/$project_key"
  note "$project's Dispatch stand-in holds a fresh board, the databases $store_db and $session_db are made anew, and the daemon's state directory is empty"
  mkdir -p "$evidence/results/$case_name"
  jq -n --arg case "$case_name" --arg project "$project" --arg sandboxes "$sandboxes" --arg claims "$claims" \
    --arg store "$store_db" --arg sessions "$session_db" --argjson bus "$bus_n" \
    '{check: "reset", case: $case, stage: "before", observed: {project: $project,
      deletedSandboxes: ($sandboxes | split(" ") | map(select(. != ""))), deletedClaims: ($claims | split(" ") | map(select(. != ""))),
      restartedNatsAndListener: true, earlierLogs: ["nats-\($bus).log", "listener-\($bus).log"], freshDispatchBoard: true,
      databasesMadeAnew: [$store, $sessions], stateDirectoryEmptied: true}}' >"$evidence/results/$case_name/reset.json"
}

# fresh_before is a published case's fresh, stable before deployment of the project, with its own
# baselines: a fresh deployment (reset_deployment) where a daemon ran before, the before stage's
# ConfigMaps applied, the seed, a daemon on the before stage, and pods-ready, startup-receipts and
# steady.
fresh_before() {
  [ "$daemon_n" -eq 0 ] || reset_deployment
  stage=before
  apply_stage
  act "$case_name-seed" seed 10m
  start_daemon before
  observe "$case_name-pods-ready" pods-ready 30m
  running "$daemon_container" || fail "the daemon exited: $(docker logs --tail 30 "$daemon_container" 2>&1)"
  observe "$case_name-receipts" startup-receipts 20m
  observe "$case_name-steady" steady 10m
  dump_pods "$case_name-before"
}

# published_positive FAMILY is the published case of the after case FAMILY: from its own fresh
# before deployment (fresh_before), FAMILY's data and digest deployed, and the after check's
# assertions, which must hold.
published_positive() {
  case_name=published-$1
  begin "$case_name-before"
  fresh_before
  pass
  begin "$case_name"
  stage=$1
  apply_stage
  start_daemon "$1"
  observe "$case_name-after" after 90m LEGION_E2E_FROM="$case_name/pods-ready" LEGION_E2E_FROM_STAGE=before
  dump_pods "$case_name"
  pass
}

# published_control FAMILY is the stale-digest control of the after case FAMILY: from another fresh
# before deployment, FAMILY's data deployed under the before config_digest (its stale-digest
# legion.yaml), and the same after check, whose UID and new-value assertions must each fail while
# the same published images reconcile; the result, results/<case>/control.json, names each failed
# assertion and its observed value. An act with no result, an infrastructure failure, a failed boot
# or a daemon that never reconciled fails the run instead: none of them is this control.
published_control() {
  local result files
  case_name=stale-digest-$1
  begin "$case_name-before"
  fresh_before
  pass
  begin "$case_name"
  stage=$1
  apply_stage
  start_daemon "stale-digest-$1"
  result=$evidence/results/$case_name/after.json
  files=$evidence/results/$case_name/control-files.json
  rm -f "$result"
  if run_act "$case_name-after" observe 90m LEGION_E2E_CHECK=after \
    LEGION_E2E_DAEMON_LOG="$evidence/$daemon_log" LEGION_E2E_FROM="$case_name/pods-ready" LEGION_E2E_FROM_STAGE=before; then
    fail "the stale-digest control passed the after check's assertions: the daemon replaced the pods although the deployment kept the before config_digest $(jq -r .observed.beforeDigest "$files")"
  fi
  [ -s "$result" ] ||
    fail "the control's after act ended with no result: a setup error, a failed read or a check that never ran is no negative control; its output is above"
  jq -e '.observed.verdict == "assertions-failed"' "$result" >/dev/null ||
    fail "the control's after act did not end on its assertions: $(jq -c '.observed | {verdict, failed}' "$result")"
  jq -e '.observed.reconciling.healthy' "$result" >/dev/null ||
    fail "the control's daemon showed no healthy reconciling daemon over the check's window, so its failed assertions catch nothing: $(jq -c .observed.reconciling "$result")"
  jq -e '.observed.valueAssertions - .observed.failed | length == 0' "$result" >/dev/null ||
    fail "the control held a UID or new-value assertion: it failed $(jq -c .observed.failed "$result"), and must fail every one of $(jq -c .observed.valueAssertions "$result")"
  running "$daemon_container" || fail "the control's daemon exited: $(docker logs --tail 30 "$daemon_container" 2>&1)"
  while IFS= read -r line; do
    note "failed as it must: $line"
  done < <(jq -r '.observed.assertions[] | select(.held | not) | "\(.name) did not hold: \(.observed | tojson | .[0:600])"' "$result")
  note "the daemon image $daemon_image reconciled through it: $(jq -c .observed.reconciling "$result")"
  jq -n --slurpfile after "$result" --slurpfile files "$files" --arg image "$daemon_image" --arg worker "$worker_image" \
    --arg case "$case_name" --arg family "$1" '{check: "stale-digest", case: $case, stage: $family,
      observed: {caught: true, control: $files[0].observed, daemonImage: $image, workerImage: $worker,
        failed: [$after[0].observed.assertions[] | select(.held | not) | {name, observed}],
        valueAssertions: $after[0].observed.valueAssertions, reconciling: $after[0].observed.reconciling}}' \
    >"$evidence/results/$case_name/control.json"
  dump_pods "$case_name"
  pass
}

# finish_run is the cleanup check: the stand-ins stop with their own --- PASS line, the daemon
# stops, and the run removes the containers it started by name.
finish_run() {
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
}

begin prerequisites
daemon_image='' worker_image=''
while [ "$#" -gt 0 ]; do
  case $1 in
    --daemon-image=* | --worker-image=* | --release-commit=* | --config-bundle=* | --control=*)
      flag=${1%%=*} value=${1#*=}
      shift
      ;;
    --daemon-image | --worker-image | --release-commit | --config-bundle | --control)
      [ "$#" -ge 2 ] || refuse "$1 takes a value; $(usage)"
      flag=$1 value=$2
      shift 2
      ;;
    *) refuse "no argument $1; $(usage)" ;;
  esac
  case $flag in
    --daemon-image) daemon_image=$value ;;
    --worker-image) worker_image=$value ;;
    --release-commit) release_commit=$value ;;
    --config-bundle) bundle=$value ;;
    --control)
      case $value in
        none | stale-digest) control=$value ;;
        *) refuse "--control takes none or stale-digest, not $value" ;;
      esac
      ;;
  esac
done
if [ -n "$release_commit" ] || { [ -n "$daemon_image" ] && [ -n "$worker_image" ]; }; then
  mode=published
fi
if [ -n "$release_commit" ]; then
  [ -z "$daemon_image$worker_image" ] ||
    refuse "--release-commit resolves both images from the Legion release of the commit; name it, or both --daemon-image and --worker-image, not both"
  [[ $release_commit =~ ^[0-9a-f]{40}$ ]] || refuse "--release-commit takes a commit's 40 lowercase hex digits, got $release_commit"
fi
if [ "$mode" = checkout ]; then
  [ -z "$bundle" ] ||
    refuse "--config-bundle belongs to published mode, which runs published images and no daemon built from the checkout: name --release-commit, or both --daemon-image and --worker-image"
  [ "$control" = none ] ||
    refuse "--control stale-digest belongs to published mode, which runs published images and no daemon built from the checkout: name --release-commit, or both --daemon-image and --worker-image"
fi
if [ -n "$bundle" ]; then
  [ -f "$bundle" ] && [ -r "$bundle" ] || refuse "--config-bundle names $bundle, which is no readable file"
  bundle=$(cd "$(dirname "$bundle")" && pwd)/$(basename "$bundle")
fi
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
if [ "$mode" = checkout ]; then
  if [ -z "$worker_image" ] && [ -n "${LEGION_E2E_IMAGE:-}" ]; then
    worker_image=$LEGION_E2E_IMAGE
  fi
  if [ -z "$worker_image" ]; then
    worker_image=$(kind_sandbox_worker_image "$head") ||
      fail "ghcr.io/cybermonklabs/legion-worker has no sha-${head:0:12}; set LEGION_E2E_IMAGE or --worker-image to the worker image of $head, by digest, or run worker-image.yaml on it"
  fi
  daemon_image=${daemon_image:-$worker_image}
fi
by_digest='^[^@[:space:]]+@sha256:[0-9a-f]{64}$'
if [ -z "$release_commit" ]; then
  [[ $worker_image =~ $by_digest ]] || refuse "the worker image must be named by digest (<image>@sha256:<64 hex>), got $worker_image"
  [[ $daemon_image =~ $by_digest ]] || refuse "the daemon image must be named by digest (<image>@sha256:<64 hex>), got $daemon_image"
fi
if [ "$mode" = checkout ]; then
  note "daemon image $daemon_image, worker image $worker_image, control $control, checkout $head"
else
  note "published mode: ${release_commit:+the Legion release of $release_commit, }daemon image ${daemon_image:-from the release}, worker image ${worker_image:-from the release}, ${bundle:+the producer bundle $bundle, }control $control, checkout $head (its driver and listener alone)"
  mkdir -p "$evidence/results/published"
fi
pass

if [ -n "$release_commit" ]; then
  begin release
  tags=$(git ls-remote --tags https://github.com/cybermonklabs/legion 'refs/tags/legion-v*') ||
    fail "git ls-remote of cybermonklabs/legion's legion-v tags failed"
  # A tag that names the commit itself, or, for an annotated tag, whose peeled line (^{}) does.
  release_tag=$(awk -v commit="$release_commit" '$1 == commit { tag = $2; sub(/^refs\/tags\//, "", tag); sub(/\^\{\}$/, "", tag); print tag }' <<<"$tags" | sort -u)
  [ -n "$release_tag" ] ||
    refuse "no Legion release is of $release_commit: cybermonklabs/legion holds no legion-v<version> tag at it, the tag release.yaml's publish job pushes at the commit it releases; name a released commit, or both images by digest"
  [ "$(wc -l <<<"$release_tag")" -eq 1 ] || refuse "more than one Legion release is of $release_commit: $(tr '\n' ' ' <<<"$release_tag")"
  worker_image=$(kind_sandbox_worker_image "$release_commit") ||
    refuse "ghcr.io/cybermonklabs/legion-worker has no sha-${release_commit:0:12}, the tag release.yaml's worker_image job pushes for the commit it builds: $release_commit has no published pair"
  curl -fsS -H 'Accept: application/vnd.github+json' "https://api.github.com/repos/cybermonklabs/legion/releases/tags/$release_tag" >"$work/release.json" ||
    fail "GitHub's API answered no release $release_tag"
  named=$(jq -r '.body // ""' "$work/release.json" | tr -d '\r' |
    awk '/^## Worker image/ { on = 1; next } /^## / { on = 0 } on && match($0, /`[^`]+@sha256:[0-9a-f]+`/) { print substr($0, RSTART + 1, RLENGTH - 2); exit }')
  [ -n "$named" ] ||
    refuse "the release $release_tag names no worker image under its ## Worker image section, which release.yaml's worker_image_release writes only once the image's attestation verifies: $release_commit has no published pair"
  [ "$named" = "$worker_image" ] ||
    refuse "the release $release_tag names the worker image $named, and sha-${release_commit:0:12} names $worker_image: another run has pushed that tag since, so it is no evidence of the release; name both images by digest instead"
  docker pull -q "$worker_image" >/dev/null || refuse "the release's worker image $worker_image cannot be pulled"
  labels=$(docker image inspect -f '{{json .Config.Labels}}' "$worker_image")
  revision=$(jq -r '.["org.opencontainers.image.revision"] // ""' <<<"$labels")
  version=$(jq -r '.["org.opencontainers.image.version"] // ""' <<<"$labels")
  label_source=$(jq -r '.["org.opencontainers.image.source"] // ""' <<<"$labels")
  [ "$revision" = "$release_commit" ] || refuse "the release's worker image $worker_image is labelled revision ${revision:-none}, not $release_commit"
  [ "$version" = "${release_tag#legion-v}" ] || refuse "the release's worker image $worker_image is labelled version ${version:-none}, not ${release_tag#legion-v}, its release's"
  [ "$label_source" = https://github.com/cybermonklabs/legion ] || refuse "the release's worker image $worker_image is labelled source ${label_source:-none}, not https://github.com/cybermonklabs/legion"
  attested=$(attestation "$worker_image" "$release_commit")
  daemon_image=$worker_image
  note "the Legion release $release_tag is of $release_commit (git ls-remote); its ## Worker image section names $named, which sha-${release_commit:0:12} names too"
  note "its labels: revision $revision, version $version, source $label_source; attestation: $attested"
  note "the default pair: $worker_image as the daemon image and as the base worker image"
  jq -n --arg commit "$release_commit" --arg tag "$release_tag" --arg url "$(jq -r '.html_url // ""' "$work/release.json")" \
    --arg image "$worker_image" --arg named "$named" --argjson labels "$labels" --arg attestation "$attested" \
    '{check: "release", case: "published", stage: "before", observed: {commit: $commit, tag: $tag, release: $url,
      workerImageSection: $named, shaTag: ("sha-" + $commit[0:12]), image: $image, labels: $labels, attestation: $attestation,
      daemonImage: $image, workerImage: $image}}' >"$evidence/results/published/release.json"
  pass
fi

if [ "$mode" = published ]; then
  begin compatibility
  for image in "$daemon_image" "$worker_image"; do
    docker pull -q "$image" >/dev/null 2>&1 || refuse "the image $image cannot be pulled: a missing image is refused before any cluster work"
  done
  entrypoint=$(docker image inspect -f '{{json .Config.Entrypoint}}' "$daemon_image")
  [ "$entrypoint" = '["legion"]' ] ||
    refuse "the daemon image $daemon_image's entrypoint is $entrypoint, not [\"legion\"], so \`docker run <image> start\` would not run its own legion start"
  image_facts daemon "$daemon_image"
  image_facts worker "$worker_image"
  daemon_facts=$evidence/results/published/image-daemon.json
  worker_facts=$evidence/results/published/image-worker.json
  [ "$(jq -r .contracts "$worker_facts")" = "$(jq -r .contracts "$daemon_facts")" ] ||
    refuse "the worker image's daemon-API contract (legion version --contracts) is not the daemon image's: $(diff <(jq -r .contracts "$daemon_facts") <(jq -r .contracts "$worker_facts") | tr '\n' ' ' | cut -c1-1500)"
  worker_base=$(jq -r .base "$worker_facts")
  worker_commit=$(jq -r .commit "$worker_facts")
  if [ "${worker_image##*@}" = "${daemon_image##*@}" ]; then
    ancestry="the worker image is the daemon image itself"
  elif [ -z "$worker_base" ]; then
    refuse "the worker image's legion names commit $worker_commit, for which ghcr.io/cybermonklabs/legion-worker has no sha-${worker_commit:0:12}: no Legion base worker to verify the worker image's ancestry against"
  elif [ "${worker_base##*@}" = "${worker_image##*@}" ]; then
    ancestry="the worker image is the Legion base worker of $worker_commit itself (sha-${worker_commit:0:12})"
  elif [ "$(jq -r .legionSha256 "$worker_facts")" = "$(jq -r .baseLegionSha256 "$worker_facts")" ]; then
    ancestry="the worker image is derived from the Legion base worker $worker_base of $worker_commit: its legion is that image's byte for byte (sha256 $(jq -r .legionSha256 "$worker_facts")), whatever its own revision label ($(jq -r '.labels["org.opencontainers.image.revision"] // "none"' "$worker_facts"))"
  else
    refuse "the worker image's legion (sha256 $(jq -r .legionSha256 "$worker_facts")) is not the legion of the Legion base worker $worker_base of its commit $worker_commit (sha256 $(jq -r .baseLegionSha256 "$worker_facts")): no verified Legion-base ancestry"
  fi
  note "the worker image's daemon-API contract is the daemon image's: $(jq -r .contracts "$daemon_facts" | sed -n 1,2p | tr '\n' ' ')"
  note "ancestry: $ancestry"
  jq -n --slurpfile daemon "$daemon_facts" --slurpfile worker "$worker_facts" --arg ancestry "$ancestry" \
    '{check: "compatibility", case: "published", stage: "before", observed: {daemon: $daemon[0], worker: $worker[0],
      contractsEqual: true, ancestry: $ancestry}}' >"$evidence/results/published/compatibility.json"
  pass
fi

begin drivers
CGO_ENABLED=0 go -C "$root/packages/daemon" test -c -tags e2e -o "$driver" ./internal/daemon
CGO_ENABLED=0 go -C "$root/packages/envoy" build -o "$work/listener" ./cmd/listener
CGO_ENABLED=0 go -C "$root/packages/envoy" build -o "$work/fixturebuckets" ./internal/testnats/cmd/fixturebuckets
note "the driver $driver, and the listener and fixturebuckets of $head, $work/listener and $work/fixturebuckets"
if [ "$mode" = checkout ]; then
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
else
  note "published mode builds no daemon: every daemon of the run is $daemon_image's own legion start, and no mutant is built"
fi
pass

if [ -n "$bundle" ]; then
  begin bundle
  status=0
  LEGION_E2E_PHASE=bundle LEGION_E2E_WORK="$work" LEGION_E2E_EVIDENCE="$evidence" LEGION_E2E_BUNDLE="$bundle" LEGION_E2E_CASE=published \
    "$driver" -test.count=1 -test.timeout=10m -test.v -test.run "^$test_name\$" 2>&1 | tee "$work/act-bundle.log" || status=$?
  validated=$evidence/results/published/bundle.json
  if [ "$status" -ne 0 ]; then
    if [ -s "$validated" ] && jq -e .observed.refused "$validated" >/dev/null; then
      refuse "configdigest.ReadBundle refuses the bundle $bundle, before any cluster work, with $(jq -r '.observed.sentinels | join(", ")' "$validated"): $(jq -r .observed.error "$validated" | cut -c1-2000)"
    fi
    fail "the bundle act failed on the bundle $bundle; its output is above"
  fi
  missing=$(go_tests_passed "$work/act-bundle.log" "$test_name") || fail "the bundle act printed no --- PASS line for $missing"
  project=$(jq -r .observed.project "$validated")
  project_key=$(printf %s "$project" | tr '[:upper:]' '[:lower:]')
  namespace=$(jq -r .observed.namespace "$validated")
  [ "$(jq '.observed.after | length' "$validated")" -gt 0 ] ||
    refuse "the bundle $bundle holds no after case, so no rollout of it could be shown: a producer's bundle has one after case for each family of startup data its pods consume"
  note "the producer's bundle is valid whole: project $project, producer commit $(jq -r .observed.producerCommit "$validated"), namespace $namespace, after cases $(jq -r '[.observed.after[].family] | join(", ")' "$validated")"
  pass
fi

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
if ! kind_k get namespace "$namespace" >/dev/null 2>&1; then
  kind_k create namespace "$namespace" >/dev/null
  note "the namespace $namespace, the producer's bundle's, made beside legion"
fi
pass

begin services
[ -d "$work/secrets" ] || mkdir -m 700 "$work/secrets"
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
start_nats
note "NATS with JetStream at $addr:4222 ($nats_image)"
# The listener shares NATS's network namespace, so it reaches NATS on loopback: the listener
# refuses any other address unless ENVOY_ALLOW_REMOTE_NATS=1 (packages/envoy/internal/bus/reach.go),
# and this is the shape of packages/envoy/deploy/compose/single-node.compose.yml, which needs none.
printf '%s\n' PORT=9020 ENVOY_LISTEN_HOST=0.0.0.0 ENVOY_MACHINE_ID=cmroll "NATS_URLS=nats://127.0.0.1:4222" \
  "ENVOY_API_TOKEN=$(cat "$work/secrets/envoy-token")" >"$work/secrets/listener.env"
start_listener
note "the listener of $head at $addr:9020: $(on_net "http://$addr:9020/healthz")"
docker run -d --name "$standins" --network "container:$net" --cpus 1 --memory 1g --user "$(id -u):$(id -g)" \
  -v "$work:$work" -v "$evidence:$evidence" -e HOME=/tmp -e LEGION_E2E_PHASE=stand-ins -e LEGION_E2E_WORK="$work" \
  -e LEGION_E2E_EVIDENCE="$evidence" -e LEGION_E2E_SERVICES_HOST="$addr" -e LEGION_E2E_BUNDLE_PROJECT="${bundle:+$project}" \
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
if [ -n "$bundle" ]; then
  await "$standins" "http://$addr:$(dispatch_port)/healthz" 10
  note "the stand-ins: Dispatch of $project, the producer bundle's project, at $addr:$(dispatch_port), beside the proof's own projects' at $addr:8090 and $addr:8092, the model at $addr:8091, GitHub's CONNECT proxy at $addr:3128"
else
  note "the stand-ins: Dispatch of $project at $addr:8090 and of $mutant_project at $addr:8092, the model at $addr:8091, GitHub's CONNECT proxy at $addr:3128"
fi
pass

begin stage-files
families=()
if [ "$mode" = checkout ]; then
  stage_act stage
  apply_stage
  note "config_digest $(jq -r .observed.configDigest "$evidence/results/$case_name/stage-files.json"); the stage's files and the bundle are in $evidence/stages/$project_key"
elif [ -z "$bundle" ]; then
  # The driver's own stages of CMROLL, before and after, as checkout mode writes them; each
  # published case deploys them on a fresh deployment of its own.
  case_name=published stage=before
  stage_act stage
  stage=after
  stage_act after-stage
  families=(after)
  note "before config_digest $(jq -r .observed.configDigest "$evidence/results/published/stage-files.json"), after config_digest $(jq -r .observed.configDigest "$evidence/results/published/stage-files-after.json"); the stages' files and the bundle are in $evidence/stages/$project_key"
else
  case_name=published stage=before
  stage_act stage
  mapfile -t families < <(jq -r '.observed.derivation.payloads[1:][] | .case' "$evidence/results/published/stage-files.json")
  note "the fixture of $project's bundle in $work/stages/$project_key, which the evidence does not keep; its substitution record is results/published/stage-files.json"
fi
if [ "$control" = stale-digest ]; then
  for family in "${families[@]}"; do
    case_name=stale-digest-$family stage=$family
    stage_act "$case_name-files" control
    note "the stale-digest control of $family: config_digest $(jq -r .observed.beforeDigest "$evidence/results/$case_name/control-files.json") (before's) over $family's data, whose own is $(jq -r .observed.afterDigest "$evidence/results/$case_name/control-files.json")"
  done
fi
pass

if [ -z "$bundle" ]; then
  begin bundle-refusals
  [ "$mode" = checkout ] || case_name=published stage=before
  observe bundle-refusals bundle-refusals 10m
  pass
fi

if [ "$mode" = published ]; then
  for family in "${families[@]}"; do
    published_positive "$family"
    [ "$control" = none ] || published_control "$family"
  done
  finish_run
  run_end
  exit 0
fi

begin seed
act seed seed 10m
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
act mutant-seed seed 10m
start_daemon before mutant
observe mutant-pods-ready pods-ready 30m
observe mutant-receipts startup-receipts 20m
stage=after
stage_act mutant-after-stage
apply_stage
start_daemon after mutant
result=$evidence/results/$case_name/after.json
rm -f "$result"
if run_act mutant-after observe 20m LEGION_E2E_CHECK=after \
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

finish_run
run_end
