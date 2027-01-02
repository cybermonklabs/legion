#!/usr/bin/env bash
set -euo pipefail
root=$(cd "$(dirname "$0")/../.." && pwd)

note() { printf '  %s\n' "$*"; }
fail() { printf '%s\n' "$*" >&2; exit 1; }
load_image_archive() {
  local repo=${image%@*} digest=${image##*@} loaded
  loaded=$(docker load -i "$1" | awk '$1 == "Loaded" && $3 == "ID:" {print $4}')
  [ "$loaded" = "$digest" ] || fail "the archive $1 holds image ${loaded:-with no ID}, not $image"
  docker tag "$digest" "$repo:local-${digest#sha256:}"
  docker image inspect "$image" >/dev/null || fail "Docker does not resolve $image after the load"
  docker exec -i "$kind_node" ctr -n k8s.io images import --digests --base-name "$repo" - <"$1" >/dev/null
  docker exec "$kind_node" crictl inspecti "$image" >/dev/null || fail "the node does not resolve $image after the import"
  note "Docker and the node's containerd hold $image from $1"
}
# shellcheck source-path=SCRIPTDIR source=lib/kind-sandbox.sh
. "$root/scripts/e2e/lib/kind-sandbox.sh"
# shellcheck source-path=SCRIPTDIR source=lib/kind-broker.sh
. "$root/scripts/e2e/lib/kind-broker.sh"
test_name=TestInstalledProjectReleaseAuthority
placement_test=TestInstalledProjectReleaseDistinguishesTaskPods
selection='^TestInstalledProjectReleaseAuthority$/^(waiting|between-turn|eligible|r36)$'
control='' step='' assertion=''
usage() { echo "usage: $0 [--test <GoTestName> | --control <name>]" >&2; exit 2; }
case "${1:-}" in
  "") [ "$#" -eq 0 ] || usage ;;
  --test)
    [ "$#" -eq 2 ] && [[ $2 =~ ^Test[[:upper:]_][[:alnum:]_]*$ ]] && [ "$2" != "$test_name" ] || usage
    test_name=$2
    selection="^$test_name\$"
    ;;
  --control)
    [ "$#" -eq 2 ] || usage
    control=$2
    case "$control" in
      old-reads|direct-reader|fallback-reader) step=eligible; assertion=restored-workspace-read ;;
      drop-waiting-hold) step=waiting; assertion=unfinished-task-pod-removed ;;
      drop-between-turn-hold) step=between-turn; assertion=unfinished-task-pod-removed ;;
      suppress-deletion) step=eligible; assertion=eligible-pod-survived ;;
      ignore-explicit-placement)
        test_name=$placement_test
        step=placement
        assertion='a shared Pod UID for explicit placement'
        ;;
      issue-wide-release)
        test_name=$placement_test
        step=task
        assertion='an eligible pod blocked by a live sibling scope'
        ;;
      *) usage ;;
    esac
    selection="^$test_name\$/^$step\$"
    ;;
  *) usage ;;
esac
image=${LEGION_E2E_IMAGE:-$(kind_sandbox_worker_image "$(git -C "$root" rev-parse HEAD)")}
[[ $image == *@sha256:* ]] || { echo 'the head worker image must be named by digest' >&2; exit 2; }
archive=${LEGION_E2E_IMAGE_ARCHIVE:-}
[ -z "$archive" ] || [ -f "$archive" ] || { echo "LEGION_E2E_IMAGE_ARCHIVE names no file: $archive" >&2; exit 2; }
base=${RUNNER_TEMP:-${XDG_RUNTIME_DIR:-$HOME/.cache}}
mkdir -p "$base"
work=$(mktemp -d "$base/project-release.XXXXXXXX")
evidence=${PROJECT_RELEASE_EVIDENCE_DIR:-$(mktemp -d "$base/project-release-evidence.XXXXXXXX")}
mkdir -p "$evidence" "$work/tmp" "$work/storage"
pg="project-release-pg-$$"
cleanup() {
  local status=$?
  if [ -n "$kind_cluster" ]; then
    kind_k_within 60 -n legion get pods -l legion.dev/project \
      -o 'custom-columns=NAME:.metadata.name,PHASE:.status.phase,NODE:.spec.nodeName,CPU:.spec.containers[*].resources.requests.cpu,MEMORY:.spec.containers[*].resources.requests.memory,INIT_WAITING:.status.initContainerStatuses[*].state.waiting.reason,WAITING:.status.containerStatuses[*].state.waiting.reason,EXIT:.status.containerStatuses[*].state.terminated.reason' \
      >"$evidence/pod-states.txt" 2>&1 || echo "could not read pod states" >&2
    kind_k_within 60 -n legion get events --sort-by=.lastTimestamp \
      >"$evidence/scheduler-events.txt" 2>&1 || echo "could not read scheduler events" >&2
  fi
  if [ "$status" -ne 0 ] && [ -n "$kind_cluster" ]; then
    kind_k -n legion logs --all-containers --prefix --tail=-1 -l legion.dev/project \
      >"$evidence/pod-logs.txt" 2>&1 || echo "could not read all pod logs" >&2
  fi
  kind_broker_logs "$evidence/fake-broker.log"
  kind_sandbox_teardown "$status" "$evidence" || status=1
  if docker inspect "$pg" >/dev/null 2>&1; then
    docker rm -f "$pg" >/dev/null || status=1
  fi
  if docker run --rm --network none --user 0:0 -v "$work:$work" "$kind_busybox" \
      chown -R "$(id -u):$(id -g)" "$work" &&
      chmod -R u+rwX "$work" && rm -rf "$work"; then
    :
  else
    echo "could not remove the run's work directory $work" >&2
    status=1
  fi
  exit "$status"
}
trap cleanup EXIT
kind_sandbox_install_kind "$work"
kind_sandbox_create "project-release-$$" "$work" "$work/storage"
kind_sandbox_install_agent_sandbox "$work"
kind_sandbox_install_gvisor "$work"
if [ -n "$archive" ]; then
  load_image_archive "$archive"
else
  kind_sandbox_load_image "$image"
fi
kind_sandbox_internal_kubeconfig "$work/kubeconfig-internal"
kind_broker_start "$root" "$work" "$image"
docker run -d --init --name "$pg" --cpus 2 --memory 2g --shm-size 1g --network kind -e POSTGRES_PASSWORD=pw \
  ghcr.io/cybermonklabs/legion/ci@sha256:9521c4ab0b2ae31cd2bcd7463955935f0d0ed836af89895f74ecc708a3314442 \
  postgres -c max_connections=400 >/dev/null
for _ in {1..90}; do
  if docker exec "$pg" pg_isready -h 127.0.0.1 -p 5432 -U postgres >/dev/null 2>&1; then break; fi
  sleep 1
done
docker exec "$pg" pg_isready -h 127.0.0.1 -p 5432 -U postgres >/dev/null || fail "Postgres $pg did not accept TCP connections within 90s"
host=$(docker inspect -f '{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}' "$pg")
[ -n "$host" ] || { echo 'the isolated PostgreSQL container has no kind-network address' >&2; exit 1; }
kubectl_bin=$(command -v kubectl)
note "the worker image $image; the proof's evidence goes to $evidence"
# The driver container renders the rig's grants at the pinned revision, then runs the check's exact go test
# command. The proof builds the listener from this checkout, so LEGION_E2E_ENVOY_LISTENER only marks the
# rig's inputs as present.
docker run --rm --name "$kind_cluster-driver" --network "container:$pg" --user "$(id -u):$(id -g)" \
  --cpus 4 --memory 12g -v "$root:$root" -v "$work:$work" -v "$evidence:$evidence" \
  -v "$kubectl_bin:/usr/local/bin/kubectl:ro" -w "$root" \
  -e HOME="$work" -e TMPDIR="$work/tmp" -e LEGION_OMP_PATH=/opt/omp/bin/omp \
  -e LEGION_TEST_PG_DSN='postgres://postgres:pw@127.0.0.1:5432/postgres?sslmode=disable' \
  -e LEGION_E2E_STREAM_HOST="$host" -e LEGION_E2E_IMAGE="$image" \
  -e LEGION_E2E_TESTED_SHA="${LEGION_E2E_TESTED_SHA:-}" \
  -e LEGION_E2E_KUBECONFIG="$work/kubeconfig-internal" -e LEGION_E2E_KUBE_CONTEXT="kind-$kind_cluster" \
  -e LEGION_E2E_BROKER_URL="$kind_broker_url" -e LEGION_E2E_BROKER_TOKEN_FILE="$kind_broker_token_file" -e SSL_CERT_DIR="$kind_broker_ca_dir" \
  -e LEGION_E2E_DAEMON_LOG="$evidence/daemon.log" -e LEGION_E2E_RIG_MODEL=standin \
  -e GOFLAGS="${GOFLAGS:-}" -e CGO_ENABLED=1 --entrypoint /bin/bash "$image" -c '
set -euo pipefail
root=$1
. "$root/scripts/e2e/lib/live-rig.sh"
# live-rig.sh sets evidence to empty, so the driver takes its argument after it.
evidence=$2
test_name=$3
selection=$4
control=$5
step=$6
assertion=$7
. "$root/scripts/e2e/lib/go-tests-passed.sh"
work=$(mktemp -d "$TMPDIR/project-release-driver.XXXXXXXX")
export LEGION_E2E_RUN=$work
require_nats_server
grants_revision=$(live_rig_pin PinnedGrantsRevision)
git init -q "$work/pinned"
live_rig_fetch "$work/pinned" "$root" "$grants_revision" "$work/grants-src" >/dev/null
cp "$root/scripts/e2e/lib/live-rig-grants.go.txt" "$work/grants-src/packages/envoy/infra/live-rig-grants.go"
# shellcheck disable=SC2046 # nats_server_stamp prints separate go flags
(cd "$work/grants-src/packages/envoy/infra" && env -u GOWORK go run $(nats_server_stamp ..) ./live-rig-grants.go "$rig_machine") >"$work/grants.raw.json"
python3 -I -c "import json,sys; g=json.load(open(sys.argv[1])); g[\"revision\"]=sys.argv[2]; json.dump(g, open(sys.argv[3], \"w\"), indent=2)" \
  "$work/grants.raw.json" "$grants_revision" "$evidence/grants.json"
overlay=()
if [ -n "$control" ]; then
  overlay_script=project-release-controls.py
  if [ "$test_name" = TestInstalledProjectReleaseDistinguishesTaskPods ]; then
    overlay_script=project-release-placement-controls.py
  fi
  python3 -I "$root/scripts/e2e/lib/$overlay_script" "$root/packages/daemon/internal/daemon" "$work" "$control"
  overlay=(-overlay "$work/project-release-overlay.json")
fi
set +e
LEGION_E2E_NATS_BIN="$nats_bin" LEGION_E2E_RIG_GRANTS="$evidence/grants.json" LEGION_E2E_ENVOY_LISTENER=checkout-build \
  LEGION_E2E_RELEASE_CONTROL="$control" go test -C packages/daemon "${overlay[@]}" -buildvcs=true -tags=e2e -count=1 -parallel=1 -timeout=12m -v \
  -run "$selection" ./internal/daemon 2>&1 | tee "$evidence/proof.log"
statuses=("${PIPESTATUS[@]}")
status=${statuses[0]}
set -e
if [ "${statuses[1]}" -ne 0 ]; then exit 1; fi
if [ -n "$control" ]; then
  expected="FAIL $step at $assertion ("
  if [ "$test_name" = TestInstalledProjectReleaseDistinguishesTaskPods ]; then
    expected="RELEASE-CONTROL $control detected $assertion"
  fi
  if [ "$status" -eq 1 ] &&
     grep -qF -- "    --- FAIL: $test_name/$step (" "$evidence/proof.log" &&
     grep -qF -- "$expected" "$evidence/proof.log" &&
     grep -qF -- "RELEASE-CONTROL $control detected " "$evidence/proof.log"; then
    printf "The control %s reached %s and failed at %s.\n" "$control" "$step" "$assertion"
    exit 0
  fi
  printf "The control %s must fail at %s in %s. See %s/proof.log.\n" "$control" "$assertion" "$step" "$evidence" >&2
  exit 1
fi
if [ "$test_name" = TestInstalledProjectReleaseAuthority ]; then
  for name in waiting between-turn eligible r36; do
    grep -q -- "^    --- PASS: TestInstalledProjectReleaseAuthority/$name " "$evidence/proof.log" ||
      { echo "the proof printed no PASS line for $name; see $evidence/proof.log" >&2; status=1; }
  done
elif [ "$test_name" = TestInstalledProjectReleaseDistinguishesTaskPods ]; then
  for name in task default stale-and-foreign; do
    grep -Fq -- "    --- PASS: $test_name/$name (" "$evidence/proof.log" ||
      { echo "the proof printed no PASS line for $name; see $evidence/proof.log" >&2; status=1; }
  done
  grep -Fq -- "RELEASE-CONTROL stale-uid detected refusal from exact Sandbox release" "$evidence/proof.log" ||
    { echo "the proof did not record refusal for the stale Pod UID; see $evidence/proof.log" >&2; status=1; }
elif ! go_tests_passed "$evidence/proof.log" "$test_name"; then
  echo "the proof printed no PASS line for $test_name; see $evidence/proof.log" >&2
  status=1
fi
exit "$status"
' project-release "$root" "$evidence" "$test_name" "$selection" "$control" "$step" "$assertion"
