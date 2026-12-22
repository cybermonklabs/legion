#!/usr/bin/env bash
# The automatic-upgrade live proof on a throwaway kind cluster: the whole daemon,
# booted as `legion start` boots it, runs
# one task of a scratch project in a pod Agent Sandbox v1.0.3's controller runs under gVisor. The
# task's implementer holds work it has not pushed, and a person's question on the task is open in
# the daemon's record. No controller runs. Part 1 upgrades the daemon and its worker image (the
# daemon stops and boots again on another image), which drains: the idle release refuses the pod
# while the work is unpushed, releases it once the role pushed, and the implementer comes back in
# its session in a pod of the new image whose workspace holds the work. Part 2 names a second
# implementer in the task's plan, a slot the pod was built without: the daemon opens an update
# round itself, whose read keeps the pod while new work is unpushed and ends with no replacement;
# once the role pushed in a later turn, a second round replaces the pod and the implementer resumes
# in its session with both works. The driver is
# packages/daemon/internal/daemon/automatic_upgrade_live_test.go (-tags e2e); scripts/e2e/docs/automatic-upgrade-kind.md
# lists its steps and its controls.
#
# The run's git server is the driver's own: git's http-backend over TLS under a CA of the run's, on
# the kind network, which the daemon's git_base_url and git_ca_file name, so every clone, fetch and
# push of the run reaches it. The model is the driver's stand-in, which scripts the implementer's
# commits and pushes with its own bash tool. The daemon is on dispatch_token_broker: it trades its
# own Dispatch token at the driver's broker, and its runtime.kubernetes.agent_secrets is
# lib/kind-broker.sh's fake broker, served over https in the cluster under a CA of the run's, where
# it registers each role's session for its pod and each role trades its pod's exchange identity.
# The image the run starts from is the one
# ghcr.io/cybermonklabs/legion-worker publishes for the checkout's commit (sha-<first 12 hex>), or
# LEGION_E2E_IMAGE (<image>@sha256:<64 hex>); the image it upgrades to is built from it here with
# one label more, loaded into the kind node and tagged there by the digest the node holds for it.
#
# Run it from a checkout on an amd64 (x86_64) Linux host, as
#   bash scripts/e2e/automatic-upgrade-kind.sh [--positive | --control <name>]
# with docker, go, git, bun, openssl, jq, kubectl, curl, zstd, a tar that supports --zstd, awk,
# sha256sum and sha512sum installed. With no argument it runs the proof, then each negative control, one after
# another on the one cluster; --positive runs the proof alone and --control <name> one control
# alone. A control's run passes only where the driver fails at the step its name says
# (control_step below, upgradeControls in the driver). Each run prints `== <step>`, what it read,
# and `ok <step>` or `FAIL <step>: <why>`. AUTOMATIC_UPGRADE_KIND_EVIDENCE_DIR (default a fresh
# /tmp directory, kept and printed) keeps the transcript and, for each run, the driver's output,
# report.json, each boot's daemon log, every model request, the broker's log, the logs of every pod
# the run starts (keep_pod_logs) and, on a failure, what the cluster held.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
evidence=${AUTOMATIC_UPGRADE_KIND_EVIDENCE_DIR:-$(mktemp -d /tmp/legion-e2e-automatic-upgrade-kind-evidence.XXXXXXXX)}
mkdir -p "$evidence"
# shellcheck source-path=SCRIPTDIR source=lib/transcript.sh
. "$root/scripts/e2e/lib/transcript.sh"
transcript_to "$evidence/transcript.log"
# shellcheck source-path=SCRIPTDIR source=lib/kind-sandbox.sh
. "$root/scripts/e2e/lib/kind-sandbox.sh"
# shellcheck source-path=SCRIPTDIR source=lib/kind-broker.sh
. "$root/scripts/e2e/lib/kind-broker.sh"
# shellcheck source-path=SCRIPTDIR source=lib/run-verdict.sh
. "$root/scripts/e2e/lib/run-verdict.sh"
# shellcheck source-path=SCRIPTDIR source=lib/go-tests-passed.sh
. "$root/scripts/e2e/lib/go-tests-passed.sh"
# shellcheck source-path=SCRIPTDIR source=lib/nats-server.sh
. "$root/scripts/e2e/lib/nats-server.sh"

# The store's image: the pinned Postgres with pgvector the repository's CI tests against, by the
# digest of .github/ci-images.yaml's copy (Envoy's testpg.Image).
pg_image=ghcr.io/cybermonklabs/legion/ci@sha256:2358fcba361ed2233a5ed81b5fe4ca779ccb304120ce531a3bf51c0ed7e2bc11
# The nats-server the driver starts: the version packages/envoy/go.mod pins and the clustered hub runs.
nats_version=v2.15.4
test_name=TestAnAutomaticUpgradeKeepsAndResumesTheTaskLive

# Each negative control and the step its run must fail at; the driver's upgradeControls holds the
# same table.
declare -A control_step=(
  [controller-minute]=part1-the-controller-agrees-the-upgrade-minute
  [replace-unsafe]=part1-the-unsafe-release-is-refused-and-the-pod-kept
  [discard-task]=part1-the-task-resumes-in-its-session
  [discard-work]=part1-the-work-is-recovered-after-the-release
)
usage() { echo "usage: $0 [--positive | --control <$(printf '%s|' "${!control_step[@]}" | sed 's/|$//')>]" >&2; }
runs=(positive controller-minute replace-unsafe discard-task discard-work)
case "${1:-}" in
  "") ;;
  --positive) runs=(positive) ;;
  --control)
    if [ -z "${2:-}" ] || [ -z "${control_step[${2:-}]:-}" ]; then
      usage
      exit 2
    fi
    runs=("$2")
    ;;
  *)
    usage
    exit 2
    ;;
esac

cluster=legion-upgrade-$$
work=$(mktemp -d "/tmp/legion-e2e-automatic-upgrade.$$.XXXXXXXX")
pg=$cluster-pg
new_tag=legion-e2e-upgrade:$cluster
driver=
keeper=
check=setup
started=$SECONDS
check_started=$SECONDS

begin() { check=$1; check_started=$SECONDS; echo "== $check"; }
note() { echo "   $*"; }
pass() { echo "ok $check ($((SECONDS - check_started))s)"; }
fail() { echo "FAIL $check: $*" >&2; exit 1; }

# cleanup tears the run down and prints its last line through lib/run-verdict.sh: PASS only for a
# run that reached run_end, the script's last statement. A run a signal ended reads FAIL, and the
# teardown keeps the cluster's evidence for it as it does for a failure.
cleanup() {
  local status=$?
  [ -z "$keeper" ] || kill "$keeper" 2>/dev/null || true
  docker rm -f -v "$pg" ${driver:+"$driver"} >/dev/null 2>&1 || true
  kind_broker_logs "$evidence/fake-broker.log"
  kind_sandbox_teardown "$(run_status "$status")" "$evidence"
  docker rmi "$new_tag" >/dev/null 2>&1 || true
  rm -rf "$work"
  run_verdict "$status" \
    "automatic upgrade kind e2e (${runs[*]}): PASS in $((SECONDS - started))s (evidence: $evidence)" \
    "automatic upgrade kind e2e: FAIL at $check after $((SECONDS - started))s (evidence: $evidence)"
}
trap cleanup EXIT

begin prerequisites
[ "$(uname -m)" = x86_64 ] || fail "the proof runs on amd64 (x86_64) only, since the gVisor release it installs and the binaries it builds are amd64; this host is $(uname -m)"
for tool in docker go git bun openssl jq kubectl curl zstd tar awk sha256sum sha512sum; do
  command -v "$tool" >/dev/null || fail "$tool is not on PATH"
done
if [ -n "${LEGION_E2E_KIND:-}" ]; then
  command -v "$kind_bin" >/dev/null || fail "LEGION_E2E_KIND names $kind_bin, which is not on PATH"
else
  kind_sandbox_install_kind "$work"
fi
note "kind $("$kind_bin" version)${kind_node_image:+, node image $kind_node_image}"
[[ $(tar --help 2>/dev/null) == *--zstd* ]] || fail "this tar has no --zstd; install GNU tar 1.31 or later"
head=$(git -C "$root" rev-parse HEAD) || fail "git rev-parse HEAD failed in $root"
image=${LEGION_E2E_IMAGE:-}
if [ -z "$image" ]; then
  image=$(kind_sandbox_worker_image "$head") ||
    fail "ghcr.io/cybermonklabs/legion-worker has no sha-${head:0:12}, the worker image of $head; run worker-image.yaml at that commit first (gh workflow run worker-image.yaml --repo cybermonklabs/legion --ref <branch>), or name an image in LEGION_E2E_IMAGE"
fi
[[ $image == *@sha256:* ]] || fail "LEGION_E2E_IMAGE must name the worker image by digest (<image>@sha256:<64 hex>), got $image"
note "checkout $head; the image the run starts from is $image; runs: ${runs[*]}"
pass

begin build
mkdir -p "$work/bin" "$work/tmp"
CGO_ENABLED=0 go -C "$root/packages/daemon" test -c -tags e2e -o "$work/automatic-upgrade.test" ./internal/daemon ||
  fail "the driver did not build"
CGO_ENABLED=0 go -C "$root/packages/envoy" build -o "$work/bin/envoy-listener" ./cmd/listener ||
  fail "the Envoy listener did not build"
CGO_ENABLED=0 go -C "$root/packages/envoy" build -o "$work/bin/fixturebuckets" ./internal/testnats/cmd/fixturebuckets ||
  fail "fixturebuckets did not build"
CGO_ENABLED=0 build_nats_server "$root/packages/envoy" "$nats_version" "$work/bin/nats-server" ||
  fail "could not build nats-server $nats_version"
note "static driver, listener, fixturebuckets and nats-server $nats_version in $work"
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
kind_sandbox_load_image "$image"
kind_sandbox_internal_kubeconfig "$work/kubeconfig-internal"
pass

begin broker
kind_broker_start "$root" "$work" "$image"
pass

begin upgrade-image
# The image the run upgrades to: the first image with one label more, so it holds the same release
# under another digest, as a deployment's next worker image does. kind's load runs `ctr images
# import --all-platforms --digests` on the node, which names the image by its tag and by
# import-<date>@<digest>, the digest of the manifest it imported, and by no name of its own
# repository at that digest. So the run reads the digest the node's tag names and tags it there as
# docker.io/library/legion-e2e-upgrade@<digest>, the reference the driver pins, which a pod's start
# then resolves on the node with no registry pull.
docker pull --quiet "$image" >/dev/null || fail "docker could not pull $image"
printf 'FROM %s\nLABEL dev.legion.e2e.automatic-upgrade=%s\n' "$image" "$cluster" |
  docker build --quiet --tag "$new_tag" - >/dev/null || fail "docker could not build $new_tag from $image"
"$kind_bin" load docker-image "$new_tag" --name "$kind_cluster" >/dev/null || fail "kind could not load $new_tag into $kind_node"
digest=$(docker exec "$kind_node" ctr -n k8s.io images ls | awk -v ref="docker.io/library/$new_tag" '$1 == ref { print $3 }') ||
  fail "could not list the images of $kind_node's containerd"
[[ $digest =~ ^sha256:[0-9a-f]{64}$ ]] || fail "the node's containerd names docker.io/library/$new_tag by \"$digest\", where one sha256 digest is wanted"
[ "$digest" != "${image##*@}" ] || fail "the image the run upgrades to has the digest of the one it starts from, $digest"
new_image=docker.io/library/legion-e2e-upgrade@$digest
docker exec "$kind_node" ctr -n k8s.io images tag "docker.io/library/$new_tag" "$new_image" >/dev/null ||
  fail "could not tag $new_image in $kind_node's containerd"
# The node's CRI learns the new name from containerd's image event, so its first read can miss it.
for _ in $(seq 1 30); do
  docker exec "$kind_node" crictl inspecti "$new_image" >/dev/null 2>&1 && break
  sleep 1
done
size=$(docker exec "$kind_node" crictl inspecti -o go-template --template '{{.status.size}}' "$new_image") ||
  fail "the node's CRI does not resolve $new_image within 30s, so a pod pinned to it would pull it from a registry"
note "the image the run upgrades to is $new_image: the node's containerd holds it, $size bytes"
pass

begin store
docker run -d --name "$pg" --cpus 2 --memory 2g --shm-size 1g --network kind --tmpfs /var/lib/postgresql -e POSTGRES_PASSWORD=p "$pg_image" >/dev/null
for _ in $(seq 1 60); do
  docker exec "$pg" pg_isready -h 127.0.0.1 -p 5432 -U postgres >/dev/null 2>&1 && break
  sleep 1
done
docker exec "$pg" pg_isready -h 127.0.0.1 -p 5432 -U postgres >/dev/null || fail "Postgres $pg did not accept TCP connections within 60s"
docker exec "$pg" psql -q -U postgres -c 'create database sessions' || fail "could not create the pods' session database in $pg"
pg_ip=$(docker inspect -f '{{(index .NetworkSettings.Networks "kind").IPAddress}}' "$pg")
[ -n "$pg_ip" ] || fail "docker names no address of $pg on the kind network"
note "Postgres $pg at $pg_ip on the kind network: the daemon's store by its name, the pods' session database by its address"
pass

# copy_pod_logs OUT copies into OUT/pods what the kind node holds of the legion namespace's pods:
# each container's log, which the kubelet keeps under /var/log/pods and deletes with its pod, into
# OUT/pods/containers; and each log file under the role state homes of each pod's issue volume
# (scratch/state/<slot>, every role's XDG_STATE_HOME, where Oh My Pi writes its own log and with it
# the lines of each plugin), which kind's local-path provisioner keeps under
# /var/local-path-provisioner/<claim>_legion_<pod>-issue and deletes with its pod, into
# OUT/pods/volumes. Each copy replaces the one before it, so a pod that went keeps the copy taken
# last before it went.
copy_pod_logs() {
  local out=$1/pods
  mkdir -p "$out/containers" "$out/volumes"
  docker exec "$kind_node" sh -c 'cd /var/log/pods && find . -path "./legion_*" -type f -name "*.log" -print0 | tar --null -T - -cf -' 2>/dev/null |
    tar -xf - -C "$out/containers" 2>/dev/null || true
  docker exec "$kind_node" sh -c 'cd /var/local-path-provisioner && find . -path "./*_legion_*/scratch/state/*" -type f -name "*.log" -print0 | tar --null -T - -cf -' 2>/dev/null |
    tar -xf - -C "$out/volumes" 2>/dev/null || true
}

# keep_pod_logs OUT runs copy_pod_logs OUT every 5 s until it is killed, so the evidence holds the
# logs of every pod a run starts, the role pods a release or an update round deletes among them.
keep_pod_logs() {
  while :; do
    copy_pod_logs "$1"
    sleep 5
  done
}

# run_driver runs the driver once, for the proof (positive) or one control, in a container of the
# image the run starts from (which holds the git its git server runs) on the kind network beside the
# node, after deleting what an earlier run left in the legion namespace. It reads the cluster
# through kind's internal kubeconfig, and every service of its own is bound on that container's
# address, which the pods reach (LEGION_E2E_HOST).
run_driver() {
  local name=$1 control='' out status host
  [ "$name" = positive ] || control=$name
  out=$evidence/$name
  mkdir -p "$out"
  kind_k delete sandboxes --all -n legion --wait=true --timeout=300s >/dev/null 2>&1 || true
  kind_k delete pods,pvc --all -n legion --wait=true --timeout=300s >/dev/null 2>&1 || true
  driver=$cluster-$name
  docker run -d --name "$driver" --cpus 4 --memory 6g --network kind --user "$(id -u):$(id -g)" \
    -v "$work:$work" -v "$evidence:$evidence" -w "$work" -e HOME=/tmp -e TMPDIR="$work/tmp" \
    --entrypoint sleep "$image" infinity >/dev/null || fail "could not start the driver's container"
  host=$(docker inspect -f '{{(index .NetworkSettings.Networks "kind").IPAddress}}' "$driver")
  [ -n "$host" ] || fail "docker names no address of $driver on the kind network"
  (umask 077 && printf 'LEGION_E2E_SESSION_DSN=postgres://postgres:p@%s:5432/sessions?sslmode=disable\nLEGION_TEST_PG_DSN=postgres://postgres:p@%s:5432/postgres?sslmode=disable\n' "$pg_ip" "$pg" >"$work/driver.env")
  keep_pod_logs "$out" &
  keeper=$!
  # SSL_CERT_DIR adds the run's CA to the roots the daemon's broker client trusts.
  set +e
  docker exec -e LEGION_E2E_HOST="$host" -e LEGION_E2E_UPGRADE_CONTROL="$control" \
    -e LEGION_E2E_DAEMON_LOG="$out/daemon.log" \
    -e LEGION_E2E_KUBECONFIG="$work/kubeconfig-internal" -e LEGION_E2E_KUBE_CONTEXT="$kind_context" \
    -e LEGION_E2E_IMAGE="$image" -e LEGION_E2E_IMAGE_NEW="$new_image" \
    --env-file "$work/driver.env" \
    -e LEGION_E2E_BROKER_URL="$kind_broker_url" -e LEGION_E2E_BROKER_TOKEN_FILE="$kind_broker_token_file" -e SSL_CERT_DIR="$kind_broker_ca_dir" \
    -e LEGION_E2E_NATS_BIN="$work/bin/nats-server" -e LEGION_E2E_LISTENER_BIN="$work/bin/envoy-listener" \
    -e LEGION_E2E_PREBUILT_ENVOY="$work/bin" \
    "$driver" "$work/automatic-upgrade.test" -test.count=1 -test.timeout=150m -test.v -test.run "^$test_name\$" 2>&1 |
    tee "$out/proof.log"
  status=${PIPESTATUS[0]}
  set -e
  kill "$keeper" 2>/dev/null || true
  wait "$keeper" 2>/dev/null || true
  keeper=
  copy_pod_logs "$out"
  docker rm -f -v "$driver" >/dev/null 2>&1 || true
  driver=
  if [ -z "$control" ]; then
    [ "$status" -eq 0 ] || fail "the driver failed (exit $status); its FAIL line is in $out/proof.log, its report in $out/report.json"
    missing=$(go_tests_passed "$out/proof.log" "$test_name") ||
      fail "the driver printed no --- PASS line for $missing: it skipped, or -test.run matched no test; its output is in $out/proof.log"
    note "the proof passed: $out/report.json"
    return
  fi
  local want=${control_step[$control]} got
  got=$(sed -n 's/^FAIL \([a-z0-9-]*\): .*/\1/p' "$out/proof.log" | head -n 1)
  [ "$status" -ne 0 ] || fail "the control $control ran to a pass, where it must fail at $want"
  [ "$got" = "$want" ] || fail "the control $control failed at ${got:-none of the driver steps}, where it must fail at $want; see $out/proof.log"
  note "the control $control failed at $want, where it must"
}

for name in "${runs[@]}"; do
  begin "run-$name"
  run_driver "$name"
  pass
done

# The proof went through the broker: the daemon registered at least one role's session there.
begin broker-registrations
registrations=$(kind_broker_registrations)
[ "${registrations:-0}" -gt 0 ] || fail "the broker wrote no registration of a pod's session; its log is $evidence/fake-broker.log"
note "the broker wrote $registrations registrations of pods' sessions"
pass
run_end
