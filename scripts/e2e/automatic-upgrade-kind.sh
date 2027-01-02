#!/usr/bin/env bash
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
# shellcheck source-path=SCRIPTDIR source=lib/nats-server.sh
. "$root/scripts/e2e/lib/nats-server.sh"
pg_image=ghcr.io/cybermonklabs/legion/ci@sha256:2358fcba361ed2233a5ed81b5fe4ca779ccb304120ce531a3bf51c0ed7e2bc11
nats_version=v2.15.4

build_scratch_dispatch() {
  local binary=$1 build_info
  CGO_ENABLED=0 go -C "$root/packages/envoy" build -tags testhooks -o "$binary" ./cmd/dispatch || return
  build_info=$(go version -m "$binary") || return
  if ! grep -Eq $'^[[:space:]]*build[[:space:]]+-tags=testhooks$' <<<"$build_info"; then
    echo 'the scratch Dispatch executable lacks the testhooks build tag' >&2
    return 1
  fi
  echo 'scratch Dispatch executable has the testhooks build tag'
}

if [ "${1:-}" = --preflight ]; then
  [ "$#" -eq 1 ] || exit 2
  preflight=$(mktemp -d)
  pg=automatic-upgrade-preflight-$$
  trap 'docker rm -fv "$pg" >/dev/null 2>&1 || true; rm -rf -- "$preflight"' EXIT
  build_scratch_dispatch "$preflight/dispatch"
  nats_stamp=$(nats_server_stamp "$root/packages/envoy")
  mapfile -t nats_flags <<< "$nats_stamp"
  CGO_ENABLED=0 go -C "$root/packages/envoy" build "${nats_flags[@]}" -o "$preflight/fixturebuckets" ./internal/testnats/cmd/fixturebuckets
  CGO_ENABLED=0 build_nats_server "$root/packages/envoy" "$nats_version" "$preflight/nats-server"
  docker run -d --init --name "$pg" -e POSTGRES_PASSWORD=p -p 127.0.0.1::5432 \
    "$pg_image" postgres -c max_connections=400 >/dev/null
  for _ in {1..60}; do
    if docker exec "$pg" pg_isready -h 127.0.0.1 -U postgres >/dev/null; then break; fi
    sleep 1
  done
  docker exec "$pg" pg_isready -h 127.0.0.1 -U postgres
  address=$(docker port "$pg" 5432/tcp)
  LEGION_TEST_PG_DSN="postgres://postgres:p@$address/postgres?sslmode=disable" \
    LEGION_E2E_PREBUILT_ENVOY="$preflight" LEGION_E2E_NATS_BIN="$preflight/nats-server" LEGION_E2E_REPO_ROOT="$root" \
    CGO_ENABLED=1 go -C "$root/packages/daemon" test "${nats_flags[@]}" -tags e2e -count=1 -timeout=4m -v \
      -run '^TestAutomaticUpgradeDispatchFixtureLive$' ./internal/daemon | tee "$preflight/proof.log"
  grep -Fq -- '--- PASS: TestAutomaticUpgradeDispatchFixtureLive (' "$preflight/proof.log"
  exit
fi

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
upgrade_test=TestAnAutomaticUpgradeKeepsAndResumesTheTaskLive
test_name=$upgrade_test

declare -A control_step=(
  [controller-minute]=part1-the-controller-agrees-the-upgrade-minute
  [replace-unsafe]=the-task-stays-in-its-pod-on-the-first-image
  [discard-task]=the-task-resumes-in-its-session-with-its-unpushed-work
  [discard-work]=the-task-resumes-in-its-session-with-its-unpushed-work
  [discard-pushed]=the-successors-first-turn-keeps-the-task-and-pushed-work
  [old-workspace-hold]=the-due-upgrade-evicts-the-original-pod
)
declare -A control_reason=(
  [controller-minute]="a turn of the project's controller agreeing the upgrade's minute did not happen"
  [replace-unsafe]="the original issue pod is absent or changed:"
  [discard-task]="the daemon lists a different session after the upgrade:"
  [discard-work]="the resumed task's workspace does not hold unpushed work "
  [discard-pushed]="the successor's workspace does not hold pushed work "
  [old-workspace-hold]="the restored workspace hold kept the original pod "
)
usage() { echo "usage: $0 [--released] [--positive | --all-published | --test <GoTestName> | --control <$(printf '%s|' "${!control_step[@]}" | sed 's/|$//')>]" >&2; }
runs=(positive all-published controller-minute replace-unsafe discard-task discard-work discard-pushed old-workspace-hold)
released=0
if [ "${1:-}" = --released ]; then
  released=1
  shift
fi
case "${1:-}" in
  "") ;;
  --positive) runs=(positive) ;;
  --all-published) runs=(all-published) ;;
  --test)
    if [ "$#" -ne 2 ] || [[ ! $2 =~ ^Test[[:upper:]_][[:alnum:]_]*$ ]] || [ "$2" = "$upgrade_test" ]; then
      usage
      exit 2
    fi
    test_name=$2
    runs=("$test_name")
    ;;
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
if [ "$released" -eq 1 ] && [ "$test_name" != "$upgrade_test" ]; then usage; exit 2; fi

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
  local status=$? ended name
  trap '' INT TERM
  ended=$(run_status "$status")
  for name in "$pg" ${driver:+"$driver"}; do
    if ! kind_sandbox_remove_container "$name" && run_passed "$status"; then
      check="the removal of container $name"
      status=1
    fi
  done
  kind_broker_logs "$evidence/fake-broker.log"
  if ! kind_sandbox_teardown "$ended" "$evidence" && run_passed "$status"; then
    check="the teardown of kind cluster $kind_cluster"
    status=1
  fi
  kind_sandbox_deadline 120 docker rmi "$new_tag" >/dev/null 2>&1 || true
  if ! kind_sandbox_capture 60 docker image ls -q "$new_tag" || [ -n "$kind_sandbox_captured" ]; then
    echo "image $new_tag may remain; remove it with: docker rmi $new_tag" >&2
    if run_passed "$status"; then
      check="the removal of image $new_tag"
      status=1
    fi
  fi
  if ! rm -rf -- "$work" && run_passed "$status"; then
    check="the removal of the work directory $work"
    status=1
  fi
  run_verdict "$status" \
    "automatic upgrade kind e2e (${runs[*]}): PASS in $((SECONDS - started))s (evidence: $evidence)" \
    "automatic upgrade kind e2e: FAIL at $check after $((SECONDS - started))s (evidence: $evidence)"
}
trap cleanup EXIT

begin prerequisites
[ "$(uname -m)" = x86_64 ] || fail "the proof runs on amd64 (x86_64) only, since the gVisor release it installs and the binaries it builds are amd64; this host is $(uname -m)"
for tool in docker go git bun openssl jq kubectl curl zstd tar awk sha256sum sha512sum python3; do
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
if [ "$released" -eq 1 ]; then
  test "${LEGION_E2E_TESTED_SHA:-}" = "$head" ||
    fail "the checkout $head does not match the workflow's tested commit"
fi
image=${LEGION_E2E_IMAGE:-}
if [ -z "$image" ]; then
  kind_sandbox_worker_image "$head" >/dev/null ||
    fail "No worker image for $head. Run gh workflow run release.yaml --ref main -f source_commit=$head and wait for its test image publisher, or set LEGION_E2E_IMAGE to its image by digest."
  image=$kind_sandbox_image
fi
[[ $image == *@sha256:* ]] || fail "LEGION_E2E_IMAGE must name the worker image by digest (<image>@sha256:<64 hex>), got $image"
old_image=$image
old_commit=''
predecessor=''
if [ "$released" -eq 1 ]; then
  mkdir -p "$work/predecessor"
  bash "$root/scripts/e2e/lib/automatic-upgrade-predecessor.sh" "$head" "$work/predecessor"
  predecessor=$work/predecessor/predecessor.json
  old_commit=$(jq -er '.commit' "$predecessor")
  old_image=$(jq -er '.workerImage | select(test("@sha256:[0-9a-f]{64}$"))' "$predecessor") ||
    fail "the selected release has no verified worker image"
  [ "$old_image" != "$image" ] || fail "the predecessor and candidate worker images have the same digest"
  cp "$predecessor" "$evidence/predecessor.json"
fi
note "checkout $head; the image the run starts from is $old_image; runs: ${runs[*]}"
pass

begin build
mkdir -p "$work/bin" "$work/tmp"
nats_stamp=$("$root/packages/envoy/scripts/nats-server-stamp.sh") || fail "could not read the NATS build stamp"
mapfile -t nats_flags <<< "$nats_stamp"
# The driver needs cgo: the test binary's sqlcheck classes SQL with PostgreSQL's parser through pg_query_go.
# It runs in the worker image, whose C library must be as new as this host's.
CGO_ENABLED=1 go -C "$root/packages/daemon" test -c "${nats_flags[@]}" -tags e2e -o "$work/automatic-upgrade.test" ./internal/daemon ||
  fail "the driver did not build"
case " ${runs[*]} " in
  *" old-workspace-hold "*)
    python3 "$root/scripts/e2e/lib/automatic-upgrade-old-hold.py" "$root/packages/daemon/internal/daemon/podupdate.go" "$work" ||
      fail "could not apply the old workspace hold control"
    if [ "$released" -eq 0 ]; then
      CGO_ENABLED=1 go -C "$root/packages/daemon" test -c "${nats_flags[@]}" -tags e2e \
        -overlay "$work/old-workspace-hold.json" -o "$work/old-workspace-hold.test" ./internal/daemon ||
        fail "the old workspace hold control did not build"
    fi
    ;;
esac
CGO_ENABLED=0 go -C "$root/packages/envoy" build -o "$work/bin/envoy-listener" ./cmd/listener ||
  fail "the Envoy listener did not build"
build_scratch_dispatch "$work/bin/dispatch" || fail "the scratch Dispatch service did not build with testhooks"
CGO_ENABLED=0 go -C "$root/packages/envoy" build "${nats_flags[@]}" -o "$work/bin/fixturebuckets" ./internal/testnats/cmd/fixturebuckets ||
  fail "fixturebuckets did not build"
if [ "$test_name" = "$upgrade_test" ]; then
  CGO_ENABLED=0 go -C "$root/packages/envoy" build -o "$work/bin/cipherd" ./cmd/cipherd ||
    fail "the Kind Dispatch credential broker did not build"
fi
CGO_ENABLED=0 build_nats_server "$root/packages/envoy" "$nats_version" "$work/bin/nats-server" ||
  fail "could not build nats-server $nats_version"
note "the driver, built with cgo, and the static listener, fixturebuckets and nats-server $nats_version in $work"
pass

begin cluster
kind_sandbox_create "$cluster" "$work"
pod_range=$(kind_k get node "$kind_node" -o jsonpath='{.spec.podCIDR}')
[ -n "$pod_range" ] || fail "the node $kind_node names no range of pod addresses"
pass

begin agent-sandbox
kind_sandbox_install_agent_sandbox "$work"
pass

begin gvisor
kind_sandbox_install_gvisor "$work"
pass

begin image
kind_sandbox_load_image "$image"
if [ "$released" -eq 1 ]; then
  kind_sandbox_load_image "$old_image"
  old_worker=$(docker run --rm --network none --entrypoint /opt/legion/bin/legion "$old_image" version)
  [[ ${old_worker%%$'\n'*} == "legion "*" commit $old_commit" ]] ||
    fail "the signed worker image does not report $old_commit"
  candidate_worker=$(docker run --rm --network none --entrypoint /opt/legion/bin/legion "$image" version)
  [[ ${candidate_worker%%$'\n'*} == "legion "*" commit $head" ]] ||
    fail "the candidate worker image does not report $head"
  note "signed worker $old_commit $old_image"
  note "candidate worker $head $image"
  docker run --rm --network none --entrypoint /bin/cat "$image" /opt/legion/bin/legiond >"$work/bin/legiond"
  chmod 0755 "$work/bin/legiond"
  revision=$("$work/bin/legiond" version)
  [[ ${revision%%$'\n'*} == "legiond "*" commit $head" ]] ||
    fail "the candidate worker image includes a daemon that does not report $head"
  if [[ " ${runs[*]} " == *" old-workspace-hold "* ]]; then
    stamp=$(bash "$root/scripts/daemon-contract-order.sh" --stamp "$head")
    CGO_ENABLED=0 go -C "$root/packages/daemon" build -overlay "$work/old-workspace-hold.json" \
      -ldflags "-X github.com/sjawhar/legion/daemon/internal/app.revision=$head -X github.com/sjawhar/legion/daemon/internal/api.contractOrder=$stamp" \
      -o "$work/bin/legiond-old-workspace-hold" ./cmd/legiond
  fi
fi
kind_sandbox_internal_kubeconfig "$work/kubeconfig-internal"
pass

begin upgrade-image
if [ "$released" -eq 1 ]; then
  new_image=$image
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
kind_sandbox_await_image "$kind_node" "$new_image" ||
  fail "the node's CRI does not resolve $new_image after 30 tries, so a pod pinned to it would pull it from a registry"
size=$(docker exec "$kind_node" crictl inspecti -o go-template --template '{{.status.size}}' "$new_image") ||
  fail "could not read the size of $new_image on $kind_node"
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

begin broker
broker_driver_env=()
if [ "$test_name" = "$upgrade_test" ]; then
  upgrade_project=KIND
  docker exec "$pg" createdb -U postgres broker || fail "could not create the broker's database"
  (
    umask 077
    {
      printf 'BROKER_DATABASE_URL=postgres://postgres:p@%s:5432/broker?sslmode=disable\n' "$pg_ip"
      printf 'BROKER_EXCHANGE_ACCOUNTS=%s=%s=kind-proof-operator@example.com=legion-daemon:%s system:serviceaccount:legion:legion-worker=%s=kind-proof-operator@example.com\n' \
        "$kind_broker_registrar" "$upgrade_project" "$upgrade_project" "$upgrade_project"
    } >"$work/broker-settings.env"
  )
  kind_broker_start_cipherd "$root" "$work" "$image" "$work/bin/cipherd" "$work/broker-settings.env"
  broker_driver_env=(
    -e "LEGION_E2E_UPGRADE_PROJECT=$upgrade_project"
    -e "LEGION_E2E_BROKER_EXCHANGE_TOKEN_FILE=$kind_broker_exchange_token_file"
    -e "LEGION_E2E_BROKER_DISPATCH_TOKEN_FILE=$kind_broker_dispatch_token_file"
  )
else
  kind_broker_start "$root" "$work" "$image"
fi
pass

run_driver() {
  local name=$1 control='' published=0 out status host missing binary="$work/automatic-upgrade.test"
  local candidate="$work/bin/legiond"
  local -a proof_status
  case "$name" in
    positive) ;;
    "$test_name") ;;
    all-published) published=1 ;;
    old-workspace-hold)
      control=$name
      if [ "$released" -eq 1 ]; then
        candidate="$work/bin/legiond-old-workspace-hold"
      else
        binary="$work/old-workspace-hold.test"
      fi
      ;;
    *) control=$name ;;
  esac
  out=$evidence/$name
  mkdir -p "$out"
  kind_k delete sandboxes --all -n legion --wait=true --timeout=300s >/dev/null ||
    fail "could not remove the previous run's Sandboxes"
  kind_k delete pods -l legion.dev/project -n legion --wait=true --timeout=300s >/dev/null ||
    fail "could not remove the previous run's workload Pods"
  kind_k delete pvc --all -n legion --wait=true --timeout=300s >/dev/null ||
    fail "could not remove the previous run's local volume claims"
  driver=$cluster-$name
  docker run -d --name "$driver" --cpus 4 --memory 6g --network kind --user "$(id -u):$(id -g)" \
    -v "$work:$work" -v "$evidence:$evidence" -v "$root:$root:ro" -w "$work" -e HOME=/tmp -e TMPDIR="$work/tmp" \
    --entrypoint sleep "$image" infinity >/dev/null || fail "could not start the driver's container"
  host=$(docker inspect -f '{{(index .NetworkSettings.Networks "kind").IPAddress}}' "$driver")
  [ -n "$host" ] || fail "docker names no address of $driver on the kind network"
  python3 "$root/scripts/e2e/lib/docker-call.py" 30 - "setting $driver's pod route did not finish within 30 s" \
    docker run --rm --cpus 0.1 --memory 64m --user 0:0 --network "container:$driver" --cap-add NET_ADMIN "$kind_busybox" \
    ip route add "$pod_range" via "$kind_broker_node_ip" ||
    fail "could not give $driver a route to the pods' addresses, $pod_range, through $kind_node"
  (umask 077 && printf 'LEGION_E2E_SESSION_DSN=postgres://postgres:p@%s:5432/sessions?sslmode=disable\nLEGION_TEST_PG_DSN=postgres://postgres:p@%s:5432/postgres?sslmode=disable\n' "$pg_ip" "$pg" >"$work/driver.env")
  set +e
  docker exec -e LEGION_E2E_HOST="$host" -e LEGION_E2E_UPGRADE_CONTROL="$control" \
    -e LEGION_E2E_UPGRADE_ALL_PUBLISHED="$published" \
    -e LEGION_E2E_DAEMON_LOG="$out/daemon.log" \
    -e LEGION_E2E_KUBECONFIG="$work/kubeconfig-internal" -e LEGION_E2E_KUBE_CONTEXT="$kind_context" \
    -e LEGION_E2E_IMAGE="$old_image" -e LEGION_E2E_IMAGE_NEW="$new_image" \
    -e LEGION_E2E_UPGRADE_PREDECESSOR="$predecessor" -e LEGION_E2E_UPGRADE_CANDIDATE_DAEMON="$candidate" \
    -e LEGION_E2E_TESTED_SHA="$head" \
    --env-file "$work/driver.env" \
    -e LEGION_E2E_BROKER_URL="$kind_broker_url" -e LEGION_E2E_BROKER_TOKEN_FILE="$kind_broker_token_file" -e SSL_CERT_DIR="$kind_broker_ca_dir" \
    "${broker_driver_env[@]}" \
    -e LEGION_E2E_NATS_BIN="$work/bin/nats-server" -e LEGION_E2E_LISTENER_BIN="$work/bin/envoy-listener" \
    -e LEGION_E2E_PREBUILT_ENVOY="$work/bin" -e LEGION_E2E_REPO_ROOT="$root" \
    "$driver" "$binary" -test.count=1 -test.timeout=150m -test.v -test.run "^$test_name\$" 2>&1 |
    tee "$out/proof.log"
  proof_status=("${PIPESTATUS[@]}")
  set -e
  docker rm -f -v "$driver" >/dev/null 2>&1 || true
  driver=
  [ "${proof_status[1]}" -eq 0 ] || fail "could not write this run's driver output to $out/proof.log"
  status=${proof_status[0]}
  if [ -z "$control" ]; then
    [ "$status" -eq 0 ] || fail "the driver failed (exit $status); see $out/proof.log"
    missing=$(go_tests_passed "$out/proof.log" "$test_name") ||
      fail "the driver printed no --- PASS line for $missing: it skipped, or -test.run matched no test; its output is in $out/proof.log"
    if [ "$test_name" != "$upgrade_test" ]; then
      note "the named test $test_name passed: $out/proof.log"
      return
    fi
    jq -e --argjson published "$published" '
      [.steps[] | select(.ok) | .name] as $steps |
      $steps == [
        "boot-on-the-image-the-run-starts-from",
        "the-task-holds-work-and-an-open-person-request",
        "the-daemon-and-worker-image-upgrade-drains-the-pod",
        "the-task-resumes-in-its-session-with-its-unpushed-work",
        "the-task-stays-in-its-pod-on-the-first-image",
        "a-start-in-a-missing-slot-makes-the-upgrade-due",
        "the-worker-exits-while-its-pod-and-task-stay",
        "the-due-upgrade-evicts-the-original-pod",
        "the-successors-first-turn-keeps-the-task-and-pushed-work",
        "no-controller-took-a-turn"
      ] and
      .allPublished == ($published == 1) and
      .originalProcess.pid > 0 and
      (.originalExited | type == "string") and
      (.evictedUID | length > 0) and
      (.originalVolume | length > 0) and
      (.evictedAt | type == "string") and
      (.originalGoneAt | type == "string") and
      .volumeOwnerUID == .evictedUID and
      (.successor.uid | length > 0) and
      .successor.uid != .evictedUID and
      .successorTurn > 0
    ' "$out/report.json" >/dev/null || fail "the driver's report lacks a required upgrade observation: $out/report.json"
    if [ "$released" -eq 1 ]; then
      jq -e --arg old "$old_commit" --arg head "$head" --arg old_image "$old_image" --arg new_image "$new_image" '
        .daemonBoots | length == 2 and
        .[0].commit == $old and .[1].commit == $head and
        .[0].image == $old_image and .[1].image == $new_image and
        .[0].pid > 0 and .[1].pid > 0 and .[0].pid != .[1].pid and .[0].version != .[1].version
      ' "$out/report.json" >/dev/null || fail "the driver did not prove a change from the signed daemon and worker to the tested head"
    fi
    jq '{allPublished, images, daemonBoots, originalProcess, originalExited, originalVolume, volumeOwnerUID,
         evictedAt, evictedUID, originalGoneAt, successor, successorTurn,
         steps: [.steps[] | {name, ok, seconds}]}' "$out/report.json" >"$out/observations.json"
    note "the proof passed: $out/report.json"
    return
  fi
  local want=${control_step[$control]} reason=${control_reason[$control]} got
  got=$(awk '/^FAIL / { print; exit }' "$out/proof.log")
  [ "$status" -ne 0 ] || fail "the control $control ran to a pass, where it must fail at $want"
  if [ "$status" -ne 1 ] || ! grep -Fq -- "--- FAIL: $test_name (" "$out/proof.log"; then
    fail "the control $control did not finish with a failed Go test (exit $status); see $out/proof.log"
  fi
  [[ "$got" == "FAIL $want: $reason"* ]] ||
    fail "the control $control failed with ${got:-no driver failure line}, where it must fail at $want with \"$reason\"; see $out/proof.log"
  case "$control" in
    replace-unsafe)
      grep -q '^   the control deleted the draining pod ' "$out/proof.log" ||
        fail "the replace-unsafe control did not delete the original pod; see $out/proof.log"
      ;;
    discard-task)
      grep -q '^   the operator asked for a fresh session, leaving session ' "$out/proof.log" ||
        fail "the discard-task control did not observe a fresh session; see $out/proof.log"
      ;;
    discard-work)
      grep -q '^   the control abandoned the local commit ' "$out/proof.log" ||
        fail "the discard-work control did not abandon the commit; see $out/proof.log"
      ;;
    discard-pushed)
      grep -q '^   the control abandoned pushed commit .* in the successor$' "$out/proof.log" ||
        fail "the discard-pushed control did not abandon the pushed commit in the successor; see $out/proof.log"
      ;;
    old-workspace-hold)
      grep -Eq '^   the old workspace reader found unpublished commit [0-9a-f]{40} in pod [0-9a-f-]+ after the original process exited$' "$out/proof.log" ||
        fail "the old workspace hold control did not read unpublished work after process exit; see $out/proof.log"
      ;;
  esac
  note "the control $control failed as expected: $got"
}

for name in "${runs[@]}"; do
  begin "run-$name"
  run_driver "$name"
  pass
done

begin broker-registrations
kind_broker_registrations ||
  fail "the broker's log could not be read, so its registrations are not counted; its log is $evidence/fake-broker.log"
registrations=$kind_broker_registration_count
[ "${registrations:-0}" -gt 0 ] || fail "the broker wrote no registration of a pod's session; its log is $evidence/fake-broker.log"
note "the broker wrote $registrations registrations of pods' sessions"
pass
run_end
