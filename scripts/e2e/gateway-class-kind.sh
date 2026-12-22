#!/usr/bin/env bash
# On demand, never in CI: it needs a Kubernetes cluster of its own (kind, Agent Sandbox, gVisor) and
# this head's worker image. Run it by hand as scripts/e2e/README.md's "On-demand proofs" says.
# The gateway-class mark's live proof on a throwaway kind cluster: check c-kind-mark. Legion's
# daemon labels the pod template of its project controller's pod, and of each issue pod whose issue
# its record resolves to P0, `legion.dev/gateway-class: high`, keeps it in step with the record and
# writes it nowhere else. The driver
# (packages/daemon/internal/daemon/gateway_class_live_test.go, built with -tags e2e) boots the whole
# daemon as `legion start` does, from the `controller: daemon` legion.yaml its own loader reads,
# with `runtime: kubernetes` on this cluster, so the daemon's own Sandbox runtime makes every pod
# through Agent Sandbox v1.0.3's controller under gVisor, and Dispatch's issue.updated events reach
# its real intake over a JetStream of the run's own. Its eight cases each print what they read:
# (1) the controller's Sandbox and its pod's first watch event carry the label; (2) a P0 root
# whose record committed while the P0 bound held it, and whose own row then found no Sandbox, is
# launched with the label on its pod's first watch event, and a P1 root's pod carries none;
# (3) a running pod follows its issue's own priority, with and without resolved_priority, within
# 30 seconds of each commit; (4) an issue with no priority of its own, under a Dispatch parent
# never handed to Legion, follows the two events of
# internal/intake/testdata/dispatch-resolved/resolved-only.json, rewritten to the run's issues;
# (5) a launch held at either of its two holds while its record changes ends with the changed
# mark; (6) a Sandbox Suspended between its launch's template and its passes takes a promotion and
# starts no pod; (7) after the proof removes both label and counter from the P0 and controller
# templates and adds a stale high label to a P1 template, a same-store restart repairs all three
# within 2 minutes of its first /readyz 200; (8) a ValidatingAdmissionPolicy
# that refuses the write leaves the pod unlabelled until it goes. The driver then reads the end:
# no pod, Sandbox, container or volume claim replaced, no update round, the label on no other
# object, and one line of the daemon's for each write of the mark; and control (d): a P0 pod it
# deletes comes back with a new uid and the label.
#
# The same run builds three negative-control drivers from scratch copies of the checkout, each
# planted with sed and checked with grep, and runs them at once, each in a namespace, a database
# and a NATS server of its own; the run passes only where each fails the case or cases it must,
# printing its failing observation: (a) a launch that writes no mark, in its pod template, the
# create of its Sandbox, its passes or the write-back before its Running patch, fails cases 1 and
# 2 at each pod's first watch event; (b) a write of the mark on a started pod that returns before
# its patch fails case 3; (c) a decision that reads the issue's own priority alone fails case 4.
# Each check prints `== <name>`, what it observed and `ok <name> (<s>s)`; the first that fails
# ends the run non-zero, naming it. A driver's check holds only when its output carries the
# `--- PASS`, or, for a control, the `--- FAIL`, line of its own test or subtest, which
# lib/go-tests-passed.sh and the control's check read: a driver that skipped, or whose -test.run
# matched no test, exits 0 too.
#
# Run it from a checkout on an amd64 (x86_64) Linux host — the gVisor release, kind's binary and
# the static drivers it builds are amd64 only — as
#   bash scripts/e2e/gateway-class-kind.sh
# with docker, go, bun, openssl, kubectl, curl, jq, zstd, diff, sha256sum, sha512sum and a tar that
# supports --zstd installed. It installs kind v0.33.0 by sha256 and makes the cluster on that
# release's node image as .github/ci-images.yaml copies it by digest (lib/kind-sandbox.sh's
# kind_sandbox_install_kind), unless LEGION_E2E_KIND names a kind binary, which then makes it on
# that kind's own default. The pods run the worker image of the checkout's own commit:
# LEGION_E2E_IMAGE names it by digest, and where it is unset the run reads the digest of
# `ghcr.io/cybermonklabs/legion-worker:sha-<the first 12 hex of HEAD>`, which a dispatch of
# `.github/workflows/worker-image.yaml` on the branch publishes (e2e.yaml's head-worker-image job
# makes it before the proof starts), and fails naming the tag when the registry has none; so
# .github/e2e-scripts.json marks the proof dispatch_only, with head_worker_image. The cluster, the
# Postgres and the NATS servers are the run's own, every kubectl call names the cluster's
# kubeconfig and context, and all of them go on any exit.
# GATEWAY_CLASS_EVIDENCE_DIR (default a fresh /tmp directory, kept and printed) keeps the
# transcript, the drivers' build log and each driver's output, legion.yaml, daemon log, pod and
# Sandbox watch events, observations and gateway_class rows, the cluster's objects after each
# driver, and, on a failure, what the legion namespace held (cluster-at-failure.txt).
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

# The store's image: the pinned Postgres the repository's CI tests against, as
# .github/ci-images.yaml copies it.
pg_image=ghcr.io/cybermonklabs/legion/ci@sha256:2358fcba361ed2233a5ed81b5fe4ca779ccb304120ce531a3bf51c0ed7e2bc11
test_name=TestTheGatewayClassMarkLive

cluster=legion-gateway-class-$$
work=$(mktemp -d "/tmp/legion-e2e-gateway-class.$$.XXXXXXXX")
pg=$cluster-pg
# The four drivers: the checkout's, then the three negative controls, each a container
# (<cluster>-<name>), a NATS server (<cluster>-nats-<name>) and a database (<name> with _ for -).
drivers=(head control-a control-b control-c)
build_pid=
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
  local status=$? ended name
  ended=$(run_status "$status")
  [ -z "$build_pid" ] || kill "$build_pid" 2>/dev/null || true
  for name in "${drivers[@]}"; do
    docker rm -f -v "$cluster-$name" "$cluster-nats-$name" >/dev/null 2>&1 || true
  done
  docker rm -f -v "$pg" >/dev/null 2>&1 || true
  kind_broker_logs "$evidence/fake-broker.log"
  kind_sandbox_teardown "$ended" "$evidence"
  rm -rf "$work"
  run_verdict "$status" \
    "gateway class kind e2e: PASS in $((SECONDS - started))s (evidence: $evidence)" \
    "gateway class kind e2e: FAIL at $check after $((SECONDS - started))s (evidence: $evidence)"
}
trap cleanup EXIT

# worker_image is the image the run's pods run: LEGION_E2E_IMAGE, or the worker image of the
# checkout's own commit (lib/kind-sandbox.sh's kind_sandbox_worker_image).
worker_image() {
  if [ -n "${LEGION_E2E_IMAGE:-}" ]; then
    echo "$LEGION_E2E_IMAGE"
    return
  fi
  local head
  head=$(git -C "$root" rev-parse HEAD)
  kind_sandbox_worker_image "$head" ||
    fail "ghcr.io/cybermonklabs/legion-worker has no sha-${head:0:12}; set LEGION_E2E_IMAGE to the worker image of $head, by digest, or run worker-image.yaml on it"
}

# copy_checkout NAME copies go.work, go.work.sum and each module go.work's use list names into
# $work/NAME, a scratch copy a control plants its fault in: the daemon module builds in the
# workspace, and go loads no package of a copy that lacks a module go.work lists. The list is read
# from go.work at run time, so a module the workspace adds is copied too, and the copy is
# lib/controller-rig.sh's controller_rig_scratch_copy, with no .git, no .jj and no node_modules.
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

# planted COPY FILE ADDED REMOVED fails unless FILE of the scratch copy COPY holds the line ADDED
# exactly once and the line REMOVED nowhere (REMOVED empty checks nothing gone), each read as
# fixed text, and prints the plant's diff against the checkout's FILE.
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

# build_driver DIR NAME builds the driver from the checkout or scratch copy DIR into
# $work/driver-NAME.test: static, so it runs in the busybox container, and with -trimpath, so the
# copies' packages their plant does not reach are the checkout's in Go's build cache.
build_driver() {
  CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go -C "$1/packages/daemon" test -c -trimpath -tags e2e -o "$work/driver-$2.test" ./internal/daemon
  note "built $work/driver-$2.test from $1"
}

# build_drivers builds the checkout's driver and the three controls', each from a scratch copy
# with its fault planted (planted shows each), in the background while the cluster comes up.
build_drivers() {
  local sandbox=packages/daemon/internal/runtime/sandbox
  local old new
  build_driver "$root" head

  # (a) The launch writes no mark: no pod template carries the label (podTemplate, which the
  # create of the Sandbox and step 1's template both render), step 2's passes write none, and step
  # 3's write-back of its last pass's mark puts back no label.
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

  # (b) A row's write of the mark on a started pod answers written and sends no patch.
  copy_checkout copy-b
  new=$'\t\tif s.mode() == modeRunning { return runtime.GatewayClassWrite{Outcome: runtime.GatewayClassWritten, SandboxUID: string(s.UID)}, nil } // the negative control (b): a write on a started pod returns before its patch'
  sed -i 's|^\t\tattempt, err := r\.writeMark(bounded, s, want)$|\t\tif s.mode() == modeRunning { return runtime.GatewayClassWrite{Outcome: runtime.GatewayClassWritten, SandboxUID: string(s.UID)}, nil } // the negative control (b): a write on a started pod returns before its patch\n&|' "$work/copy-b/$sandbox/gateway_class.go"
  planted copy-b "$sandbox/gateway_class.go" "$new" ""
  [ "$(grep -A1 -xF -- "$new" "$work/copy-b/$sandbox/gateway_class.go" | tail -1)" = $'\t\tattempt, err := r.writeMark(bounded, s, want)' ] ||
    fail "copy-b's planted line is not the one before WriteGatewayClass's write of the mark"
  build_driver "$work/copy-b" control-b

  # (c) The record's class is its own priority alone, whatever Dispatch resolves it to.
  copy_checkout copy-c
  old=$'\t\thigh = resolved == "P0"'
  new=$'\t\thigh = own == "P0" // the negative control (c): the decision reads the own priority alone'
  sed -i 's|^\t\thigh = resolved == "P0"$|\t\thigh = own == "P0" // the negative control (c): the decision reads the own priority alone|' "$work/copy-c/packages/daemon/internal/store/gateway_class.go"
  planted copy-c packages/daemon/internal/store/gateway_class.go "$new" "$old"
  build_driver "$work/copy-c" control-c
}

# drive NAME CONTROL NAMESPACE runs the driver NAME, built as the negative control CONTROL ("" for
# the checkout's), against the namespace NAMESPACE, a database of its own on the run's Postgres and
# a NATS server of its own, in a container on the kind network beside the node: the pods dial the
# worker stream and the driver's Dispatch and Envoy stand-ins at that container's own address, and
# it reads the cluster through kind's internal kubeconfig. The store's URL, for its own database,
# reaches the container through a file of the run's own for each driver, $work/driver-NAME.env,
# that only its user reads (--env-file), not through docker's arguments, which every user of the
# machine can read while the container runs. The driver writes its evidence under
# $evidence/NAME. The test's name reaches the container's script as its first argument, after the
# binary, so the pattern and the check read one name.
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

# cluster_state NAME NAMESPACE writes what NAMESPACE holds once the driver NAME has run — its pods,
# Sandboxes and volume claims, the Sandboxes whole, its events and its containers' last logs — to
# $evidence/cluster-NAME.txt.
cluster_state() {
  {
    kind_k -n "$2" get pods,sandboxes,persistentvolumeclaims -o wide
    kind_k -n "$2" get sandboxes -o yaml
    kind_k -n "$2" get events --sort-by=.lastTimestamp
    kind_k -n "$2" logs --all-containers --prefix --tail=100 -l legion.dev/project
  } >"$evidence/cluster-$1.txt" 2>&1 || true
}

# expect_control NAME STATUS SUBTEST=TAG… holds the control driver NAME, which exited STATUS, to
# what its plant must do: exit non-zero, boot its daemon, and fail each SUBTEST of the test at its
# failing observation TAG (`FAILING OBSERVATION TAG: …`). It prints those observations and keeps
# them in controls.txt.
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
image=$(worker_image)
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

# The daemon is on dispatch_token_broker: it trades its own Dispatch token at the driver's
# in-process scratch broker (the Dispatch stand-in answers its whoami), and its
# runtime.kubernetes.agent_secrets is lib/kind-broker.sh's fake broker, where
# every pod it launches, in the head's namespace and in each control's, trades its exchange
# identity. The controls' namespaces are listed so the broker serves their legion-worker account too.
begin broker
kind_broker_pod_namespaces="legion legion-control-a legion-control-b legion-control-c"
kind_broker_start "$root" "$work" "$image"
pass

begin store
docker run -d --name "$pg" --cpus 2 --memory 2g --network kind --tmpfs /var/lib/postgresql -e POSTGRES_PASSWORD=p "$pg_image" -c max_connections=300 >/dev/null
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
# The checkout's pods go first, so the controls' pods have the node to themselves.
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

# The proof went through the broker: the daemon registered at least one pod's session there, so the
# pods trade their identity at it rather than carrying a shared token.
begin broker-registrations
registrations=$(kind_broker_registrations)
[ "${registrations:-0}" -gt 0 ] || fail "the broker wrote no registration of a pod's session; its log is $evidence/fake-broker.log"
note "the broker wrote $registrations registrations of pods' sessions"
pass
run_end
