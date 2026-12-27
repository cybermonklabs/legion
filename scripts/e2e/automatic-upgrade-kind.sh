#!/usr/bin/env bash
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

pg_image=ghcr.io/cybermonklabs/legion/ci@sha256:2358fcba361ed2233a5ed81b5fe4ca779ccb304120ce531a3bf51c0ed7e2bc11
nats_version=v2.15.4
test_name=TestAnAutomaticUpgradeKeepsAndResumesTheTaskLive
released_pause=

declare -A control_step=(
  [controller-minute]=part1-the-controller-agrees-the-upgrade-minute
  [replace-unsafe]=part2-the-first-round-keeps-the-pod-with-unpushed-work
  [discard-task]=part2-the-task-resumes-in-its-session-with-its-work
  [discard-work]=part2-the-task-resumes-in-its-session-with-its-work
)
usage() { echo "usage: $0 [--positive | --control <$(printf '%s|' "${!control_step[@]}" | sed 's/|$//')>]" >&2; }
runs=(positive controller-minute replace-unsafe discard-task discard-work)
case "${1:-}" in
  "") ;;
  --positive) runs=(positive) ;;
  --released-pause) released_pause=1; runs=(positive); test_name=TestReleasedDaemonPauseSurvivesKindReupgrade ;;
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
check=setup
started=$SECONDS
check_started=$SECONDS

begin() { check=$1; check_started=$SECONDS; echo "== $check"; }
note() { echo "   $*"; }
pass() { echo "ok $check ($((SECONDS - check_started))s)"; }
fail() { echo "FAIL $check: $*" >&2; exit 1; }

cleanup() {
  local status=$?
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
    fail "No worker image for $head. Run release.yaml on a non-main ref at that commit, then wait for its test image publisher, or set LEGION_E2E_IMAGE to its image by digest."
fi
[[ $image == *@sha256:* ]] || fail "LEGION_E2E_IMAGE must name the worker image by digest (<image>@sha256:<64 hex>), got $image"
note "checkout $head; the image the run starts from is $image; runs: ${runs[*]}"
pass

begin build
mkdir -p "$work/bin" "$work/tmp"
if [ -n "$released_pause" ]; then
  : "${LEGION_E2E_RELEASED_SOURCE:?}" "${LEGION_E2E_IMAGE_NEW:?}"
  writer=a1e28d8b4f2ccc2dbd8b499c16e89eaff108e5e7
  candidate=e8dedbad69c97bcdd0535bd35985847dcd956ea0
  test "$head" = "$candidate" || fail "the driver is not at the exact candidate"
  test "$(git -C "$root" rev-parse "$head^{tree}")" = 27fe546060a3058f5127f30c1577a0c6582485f0 ||
    fail "the candidate tree does not match"
  test "$(git -C "$LEGION_E2E_RELEASED_SOURCE" rev-parse HEAD)" = "$writer" ||
    fail "the seed checkout is not v35.2.2"
  test "$(git -C "$LEGION_E2E_RELEASED_SOURCE" rev-parse HEAD^{tree})" = e63783ddd43d83223ac2a7487d637cf1d54175dd ||
    fail "the v35.2.2 tree does not match"
  source "$root/scripts/e2e/lib/two-tree-completion.sh"
  two_tree_seed_prepare "$root" "$writer" "$LEGION_E2E_RELEASED_SOURCE" "$evidence" ||
    fail "the released native seed source was not prepared"
  CGO_ENABLED=0 go -C "$LEGION_E2E_RELEASED_SOURCE/packages/daemon" build -buildvcs=false \
    -o "$work/bin/released-seed" ./cmd/two-tree-seed ||
    fail "the released native seed did not build"
  sha256sum "$work/bin/released-seed"
  CGO_ENABLED=0 go -C "$root/packages/envoy" build -tags testhooks \
    -ldflags "-X main.buildCommit=$candidate" -o "$work/bin/released-pause-dispatch" ./cmd/dispatch ||
    fail "the pinned candidate's scratch Dispatch did not build"
  sha256sum "$work/bin/released-pause-dispatch"
fi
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
if [ -n "$released_pause" ]; then
  new_image=$LEGION_E2E_IMAGE_NEW
  [[ $new_image == *@sha256:* && $new_image != "$image" ]] ||
    fail "the candidate image must be a different immutable digest"
  kind_sandbox_load_image "$new_image"
  for arm in released candidate; do
    if [ "$arm" = released ]; then pinned=$image; expected=$writer; else pinned=$new_image; expected=$candidate; fi
    docker pull --quiet --platform linux/amd64 "$pinned" >/dev/null ||
      fail "Docker on the hosted runner could not pull the digest for the $arm executable"
    revision=$(docker image inspect --format '{{ index .Config.Labels "org.opencontainers.image.revision" }}' "$pinned")
    test "$revision" = "$expected" || fail "$pinned carries revision $revision, want $expected"
    fixture=$(docker create --network none --entrypoint /opt/legion/bin/legiond "$pinned" version)
    status=0
    docker cp "$fixture:/opt/legion/bin/legiond" "$work/bin/$arm-daemon" || status=$?
    docker rm "$fixture" >/dev/null
    [ "$status" = 0 ] || fail "could not copy the verified $arm daemon executable"
    "$work/bin/$arm-daemon" version | tee "$evidence/$arm-daemon-version.txt"
    sha256sum "$work/bin/$arm-daemon"
  done
else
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
for _ in $(seq 1 30); do
  docker exec "$kind_node" crictl inspecti "$new_image" >/dev/null 2>&1 && break
  sleep 1
done
size=$(docker exec "$kind_node" crictl inspecti -o go-template --template '{{.status.size}}' "$new_image") ||
  fail "the node's CRI does not resolve $new_image within 30s, so a pod pinned to it would pull it from a registry"
note "the image the run upgrades to is $new_image: the node's containerd holds it, $size bytes"
fi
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
  set +e
  docker exec -e LEGION_E2E_HOST="$host" -e LEGION_E2E_UPGRADE_CONTROL="$control" \
    -e LEGION_E2E_DAEMON_LOG="$out/daemon.log" \
    -e LEGION_E2E_KUBECONFIG="$work/kubeconfig-internal" -e LEGION_E2E_KUBE_CONTEXT="$kind_context" \
    -e LEGION_E2E_IMAGE="$image" -e LEGION_E2E_IMAGE_NEW="$new_image" \
    -e LEGION_E2E_RELEASED_PAUSE="$released_pause" -e LEGION_E2E_RELEASED_SEED="$work/bin/released-seed" \
    -e LEGION_E2E_RELEASED_DAEMON="$work/bin/released-daemon" -e LEGION_E2E_CANDIDATE_DAEMON="$work/bin/candidate-daemon" \
    -e LEGION_E2E_RELEASED_PAUSE_DISPATCH="$work/bin/released-pause-dispatch" \
    --env-file "$work/driver.env" \
    -e LEGION_E2E_BROKER_URL="$kind_broker_url" -e LEGION_E2E_BROKER_TOKEN_FILE="$kind_broker_token_file" -e SSL_CERT_DIR="$kind_broker_ca_dir" \
    -e LEGION_E2E_NATS_BIN="$work/bin/nats-server" -e LEGION_E2E_LISTENER_BIN="$work/bin/envoy-listener" \
    -e LEGION_E2E_PREBUILT_ENVOY="$work/bin" \
    "$driver" "$work/automatic-upgrade.test" -test.count=1 -test.timeout=150m -test.v -test.run "^$test_name\$" 2>&1 |
    tee "$out/proof.log"
  status=${PIPESTATUS[0]}
  set -e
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

begin broker-registrations
registrations=$(kind_broker_registrations)
[ "${registrations:-0}" -gt 0 ] || fail "the broker wrote no registration of a pod's session; its log is $evidence/fake-broker.log"
note "the broker wrote $registrations registrations of pods' sessions"
pass
run_end
