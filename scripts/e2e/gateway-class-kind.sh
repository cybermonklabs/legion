#!/usr/bin/env bash
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
evidence=${GATEWAY_CLASS_EVIDENCE_DIR:-$(mktemp -d /tmp/legion-e2e-gateway-class-evidence.XXXXXXXX)}
mkdir -p "$evidence"
evidence=$(cd "$evidence" && pwd)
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
# shellcheck source-path=SCRIPTDIR source=lib/controller-rig.sh
. "$root/scripts/e2e/lib/controller-rig.sh"
# shellcheck source-path=SCRIPTDIR source=lib/kind-broker.sh
. "$root/scripts/e2e/lib/kind-broker.sh"

# shellcheck source-path=SCRIPTDIR source=lib/postgres-image.sh
. "$root/scripts/e2e/lib/postgres-image.sh"
test_name=TestTheGatewayClassMarkLive

cluster=legion-gateway-class-$$
work=$(mktemp -d "/tmp/legion-e2e-gateway-class.$$.XXXXXXXX")
pg=$cluster-pg
drivers=(head control-a control-b control-c)
build_pid=
check=setup
started=$SECONDS
check_started=$SECONDS

begin() { check=$1; check_started=$SECONDS; echo "== $check"; }
note() { echo "   $*"; }
pass() { echo "ok $check ($((SECONDS - check_started))s)"; }
fail() { echo "FAIL $check: $*" >&2; exit 1; }

cleanup() {
  local status=$? ended name containers=()
  trap '' INT TERM
  ended=$(run_status "$status")
  [ -z "$build_pid" ] || kill "$build_pid" 2>/dev/null || true
  for name in "${drivers[@]}"; do containers+=("$cluster-$name" "$cluster-nats-$name"); done
  for name in "${containers[@]}" "$pg"; do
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
  if ! rm -rf -- "$work" && run_passed "$status"; then
    check="the removal of the work directory $work"
    status=1
  fi
  run_verdict "$status" \
    "gateway class kind e2e: PASS in $((SECONDS - started))s (evidence: $evidence)" \
    "gateway class kind e2e: FAIL at $check after $((SECONDS - started))s (evidence: $evidence)"
}
trap cleanup EXIT

worker_image() {
  if [ -n "${LEGION_E2E_IMAGE:-}" ]; then
    image=$LEGION_E2E_IMAGE
    return
  fi
  local head
  head=$(git -C "$root" rev-parse HEAD)
  kind_sandbox_worker_image "$head" >/dev/null ||
    fail "No worker image for $head. Run gh workflow run release.yaml --ref main -f source_commit=$head and wait for its test image publisher, or set LEGION_E2E_IMAGE to its image by digest."
  image=$kind_sandbox_image
}

copy_checkout() {
  local workspace_paths
  go -C "$root" work edit -json "$root/go.work" >"$work/$1-workspace.json" ||
    fail "go work edit -json, which reads $root/go.work for the scratch copy $1, failed"
  jq -j '.Use[].DiskPath + "\u0000"' "$work/$1-workspace.json" >"$work/$1-workspace-paths" ||
    fail "jq could not read the module paths of $root/go.work's use list for the scratch copy $1"
  mapfile -d '' -t workspace_paths <"$work/$1-workspace-paths"
  controller_rig_scratch_copy "$work/$1" go.work go.work.sum "${workspace_paths[@]}" ||
    fail "controller_rig_scratch_copy could not copy go.work, go.work.sum and the workspace's modules into the scratch copy $1"
}

planted() {
  local copy=$1 file=$2 added=$3 removed=$4 count
  count=$(grep -cxF -- "$added" "$work/$copy/$file" || true)
  [ "$count" = 1 ] || fail "$copy's $file holds the planted line $count times, want once: $added"
  if [ -n "$removed" ]; then
    count=$(grep -cxF -- "$removed" "$work/$copy/$file" || true)
    [ "$count" = 0 ] || fail "$copy's $file still holds the line the plant replaces: $removed"
  fi
  note "$copy planted: $(diff "$root/$file" "$work/$copy/$file" | tr '\n' ' ' || true)"
}

build_driver() {
  CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go -C "$1/packages/daemon" test -c $("$root/packages/envoy/scripts/nats-server-stamp.sh") -trimpath -tags e2e -o "$work/driver-$2.test" ./internal/daemon
  note "built $work/driver-$2.test from $1"
}

build_drivers() {
  local sandbox=packages/daemon/internal/runtime/sandbox
  local old new
  build_driver "$root" head

  copy_checkout copy-a
  old=$'\tif l.gatewayMark.high {'
  new=$'\tif false && l.gatewayMark.high { // the negative control (a): no pod template a launch writes carries the label'
  sed -i 's|^\tif l\.gatewayMark\.high {$|\tif false \&\& l.gatewayMark.high { // the negative control (a): no pod template a launch writes carries the label|' "$work/copy-a/$sandbox/manifest.go"
  planted copy-a "$sandbox/manifest.go" "$new" "$old"
  old=$'\t\tattempt, err := r.writeMark(ctx, read, want)'
  new=$'\t\tattempt, err := markAttempt{outcome: markUnneeded, sandbox: read, want: want}, error(nil) // the negative control (a): step 2 writes no mark'
  sed -i 's|^\t\tattempt, err := r\.writeMark(ctx, read, want)$|\t\tattempt, err := markAttempt{outcome: markUnneeded, sandbox: read, want: want}, error(nil) // the negative control (a): step 2 writes no mark|' "$work/copy-a/$sandbox/relaunch.go"
  planted copy-a "$sandbox/relaunch.go" "$new" "$old"
  old=$'\t\tback := markWrite{op: markSet, high: settled.high(), seq: settled.seq}'
  new=$'\t\tback := markWrite{op: markSet, seq: settled.seq} // the negative control (a): the write-back before Running puts back no label'
  sed -i 's|^\t\tback := markWrite{op: markSet, high: settled\.high(), seq: settled\.seq}$|\t\tback := markWrite{op: markSet, seq: settled.seq} // the negative control (a): the write-back before Running puts back no label|' "$work/copy-a/$sandbox/relaunch.go"
  planted copy-a "$sandbox/relaunch.go" "$new" "$old"
  build_driver "$work/copy-a" control-a

  copy_checkout copy-b
  new=$'\t\tif s.mode() == modeRunning { return runtime.GatewayClassWrite{Outcome: runtime.GatewayClassWritten, SandboxUID: string(s.UID)}, nil } // the negative control (b): a write on a started pod returns before its patch'
  sed -i 's|^\t\tattempt, err := r\.writeMark(bounded, s, want)$|\t\tif s.mode() == modeRunning { return runtime.GatewayClassWrite{Outcome: runtime.GatewayClassWritten, SandboxUID: string(s.UID)}, nil } // the negative control (b): a write on a started pod returns before its patch\n&|' "$work/copy-b/$sandbox/gateway_class.go"
  planted copy-b "$sandbox/gateway_class.go" "$new" ""
  [ "$(grep -A1 -xF -- "$new" "$work/copy-b/$sandbox/gateway_class.go" | tail -1)" = $'\t\tattempt, err := r.writeMark(bounded, s, want)' ] ||
    fail "copy-b's planted line is not the one before WriteGatewayClass's write of the mark"
  build_driver "$work/copy-b" control-b

  copy_checkout copy-c
  old=$'\t\thigh = resolved == "P0"'
  new=$'\t\thigh = own == "P0" // the negative control (c): the decision reads the own priority alone'
  sed -i 's|^\t\thigh = resolved == "P0"$|\t\thigh = own == "P0" // the negative control (c): the decision reads the own priority alone|' "$work/copy-c/packages/daemon/internal/store/gateway_class.go"
  planted copy-c packages/daemon/internal/store/gateway_class.go "$new" "$old"
  build_driver "$work/copy-c" control-c
}

drive() {
  local name=$1 control=$2 namespace=$3 nats=$cluster-nats-$1 logs="" _
  mkdir -p "$evidence/$name" "$work/run-$name"
  (umask 077 && printf 'LEGION_E2E_STORE_DSN=postgres://postgres:p@%s:5432/%s?sslmode=disable\n' "$pg" "${name//-/_}" >"$work/driver-$name.env")
  docker run -d --name "$nats" --cpus 1 --memory 512m --network kind "$nats_image" -js >/dev/null
  for _ in $(seq 1 30); do
    logs=$(docker logs "$nats" 2>&1) || true
    [[ $logs != *"Server is ready"* ]] || break
    sleep 1
  done
  [[ $logs == *"Server is ready"* ]] || fail "the NATS server $nats did not say it is ready within 30s: $logs"
  # shellcheck disable=SC2016 # expanded by the driver container's shell
  kind_sandbox_on_kind "$name" "$work" -v "$evidence:$evidence" \
    -e LEGION_E2E_KUBECONFIG="$work/kubeconfig-internal" -e LEGION_E2E_KUBE_CONTEXT="$kind_context" \
    -e LEGION_E2E_IMAGE="$image" -e LEGION_E2E_WORK="$work/run-$name" -e LEGION_E2E_EVIDENCE="$evidence/$name" \
    -e LEGION_E2E_NAMESPACE="$namespace" -e LEGION_E2E_RESOLVED_ONLY="$work/resolved-only.json" \
    -e LEGION_E2E_BROKER_URL="$kind_broker_url" -e LEGION_E2E_BROKER_TOKEN_FILE="$kind_broker_token_file" -e SSL_CERT_DIR="$kind_broker_ca_dir" \
    --env-file "$work/driver-$name.env" \
    -e LEGION_E2E_NATS_URL="nats://$nats:4222" -e GATEWAY_CLASS_CONTROL="$control" -- \
    sh -c 'LEGION_E2E_STREAM_HOST=$(ip -4 -o addr show eth0 | awk "{print \$4}" | cut -d/ -f1) exec "$0" -test.count=1 -test.timeout=40m -test.v -test.run "^$1\$"' \
    "$work/driver-$name.test" "$test_name"
}

cluster_state() {
  {
    kind_k -n "$2" get pods,sandboxes,persistentvolumeclaims -o wide
    kind_k -n "$2" get sandboxes -o yaml
    kind_k -n "$2" get events --sort-by=.lastTimestamp
    kind_k -n "$2" logs --all-containers --prefix --tail=100 -l legion.dev/project
  } >"$evidence/cluster-$1.txt" 2>&1 || true
}

expect_control() {
  local name=$1 status=$2 log=$evidence/driver-$1.log pair subtest tag line
  shift 2
  if [ "$status" -eq 0 ]; then
    tail -40 "$log" || true
    fail "$name passed: the proof did not see its planted fault; its output is in $log"
  fi
  if ! grep -qF -- "    --- PASS: $test_name/boot (" "$log"; then
    tail -80 "$log" || true
    fail "$name's daemon did not boot, so no case of it failed for its fault; its output is in $log"
  fi
  for pair in "$@"; do
    subtest=${pair%%=*} tag=${pair#*=}
    if ! grep -qF -- "    --- FAIL: $test_name/$subtest (" "$log"; then
      tail -80 "$log" || true
      fail "$name did not fail $subtest; its output is in $log"
    fi
    line=$(grep -m1 -F -- "FAILING OBSERVATION $tag: " "$log") || {
      tail -80 "$log" || true
      fail "$name failed $subtest, and not at its failing observation $tag; its output is in $log"
    }
    note "$name, $subtest:${line#*FAILING OBSERVATION}"
    echo "$name $subtest:${line#*FAILING OBSERVATION}" >>"$evidence/controls.txt"
  done
}

begin prerequisites
[ "$(uname -m)" = x86_64 ] || fail "the proof runs on amd64 (x86_64) only, since the gVisor release it installs and the drivers it builds are amd64; this host is $(uname -m)"
for tool in docker go kubectl curl jq zstd tar diff sha256sum sha512sum; do
  command -v "$tool" >/dev/null || fail "$tool is not on PATH"
done
if [ -n "${LEGION_E2E_KIND:-}" ]; then
  command -v "$kind_bin" >/dev/null || fail "LEGION_E2E_KIND names $kind_bin, which is not on PATH"
else
  kind_sandbox_install_kind "$work"
fi
note "kind $("$kind_bin" version)${kind_node_image:+, node image $kind_node_image}"
[[ $(tar --help 2>/dev/null) == *--zstd* ]] || fail "this tar has no --zstd; install GNU tar 1.31 or later"
worker_image
[[ $image == *@sha256:* ]] || fail "LEGION_E2E_IMAGE must name the worker image by digest (<image>@sha256:<64 hex>)"
note "worker image $image, for $(git -C "$root" rev-parse HEAD)"
note "NATS image $nats_image"
cp "$root/packages/daemon/internal/intake/testdata/dispatch-resolved/resolved-only.json" "$work/resolved-only.json"
[ -z "${GITHUB_RUN_ID:-}" ] || echo "${GITHUB_SERVER_URL:-https://github.com}/${GITHUB_REPOSITORY:-cybermonklabs/legion}/actions/runs/$GITHUB_RUN_ID" >"$evidence/run.txt"
pass

begin drivers
build_drivers >"$evidence/build.log" 2>&1 &
build_pid=$!
note "building the checkout's driver and the three controls' in the background, while the cluster comes up: $evidence/build.log"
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
kind_broker_pod_namespaces="legion legion-control-a legion-control-b legion-control-c"
kind_broker_start "$root" "$work" "$image"
pass

begin store
docker run -d --name "$pg" --cpus 2 --memory 2g --shm-size 1g --network kind --tmpfs /var/lib/postgresql -e POSTGRES_PASSWORD=p "$postgres_image" -c max_connections=300 >/dev/null
for _ in $(seq 1 60); do
  docker exec "$pg" pg_isready -h 127.0.0.1 -p 5432 -U postgres >/dev/null 2>&1 && break
  sleep 1
done
docker exec "$pg" pg_isready -h 127.0.0.1 -p 5432 -U postgres >/dev/null || fail "Postgres $pg did not accept TCP connections within 60s"
for name in "${drivers[@]}"; do
  docker exec "$pg" psql -q -U postgres -c "create database ${name//-/_}" >/dev/null
done
note "Postgres $pg on the kind network: $(docker exec "$pg" postgres --version), a database for each of ${drivers[*]}"
pass

begin drivers-built
if ! wait "$build_pid"; then
  build_pid=
  cat "$evidence/build.log"
  fail "a driver did not build or a control's plant did not take; the build's log is above and in $evidence/build.log"
fi
build_pid=
cat "$evidence/build.log"
pass

begin head
drive head "" legion 2>&1 | tee "$evidence/driver-head.log" ||
  fail "the checkout's driver failed: its output is above and in $evidence/driver-head.log"
missing=$(go_tests_passed "$evidence/driver-head.log" "$test_name") ||
  fail "the checkout's driver printed no --- PASS line for $missing: it skipped, or -test.run matched no test"
if grep -qF "FAILING OBSERVATION" "$evidence/driver-head.log"; then
  fail "the checkout's driver passed and printed a failing observation: $(grep -m1 -F "FAILING OBSERVATION" "$evidence/driver-head.log")"
fi
grep -F '   observe ' "$evidence/driver-head.log" >"$evidence/observed.txt" || true
cluster_state head legion
note "$(wc -l <"$evidence/observed.txt") observations in $evidence/observed.txt"
pass

begin controls
kind_k -n legion delete sandboxes --all --wait=false >/dev/null
pids=()
for control in a b c; do
  kind_k create namespace "legion-control-$control" >/dev/null 2>&1 || true
  drive "control-$control" "$control" "legion-control-$control" >"$evidence/driver-control-$control.log" 2>&1 &
  pids+=("$!")
done
statuses=()
for pid in "${pids[@]}"; do
  if wait "$pid"; then statuses+=(0); else statuses+=("$?"); fi
done
for control in a b c; do
  cluster_state "control-$control" "legion-control-$control"
done
note "the controls' drivers exited ${statuses[*]}, their output in $evidence/driver-control-{a,b,c}.log"
pass

begin control-a
expect_control control-a "${statuses[0]}" "case-1-controller=case-1 first-watch-event" "case-2-launch=case-2 first-watch-event"
pass

begin control-b
expect_control control-b "${statuses[1]}" "case-3-own-priority=case-3 within-30s"
pass

begin control-c
expect_control control-c "${statuses[2]}" "case-4-inherited-priority=case-4 within-30s"
pass

begin broker-registrations
kind_broker_registrations ||
  fail "the broker's log could not be read, so its registrations are not counted; its log is $evidence/fake-broker.log"
registrations=$kind_broker_registration_count
[ "${registrations:-0}" -gt 0 ] || fail "the broker wrote no registration of a pod's session; its log is $evidence/fake-broker.log"
note "the broker wrote $registrations registrations of pods' sessions"
pass
run_end
