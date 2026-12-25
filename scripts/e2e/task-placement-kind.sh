#!/usr/bin/env bash
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
lib=$root/scripts/e2e/lib
if [[ $# == 1 && $1 == --unit ]]; then
  exec python3 -B "$lib/task-placement-judge-test.py" -v
fi
if [[ $# != 0 ]]; then
  echo 'Usage: bash scripts/e2e/task-placement-kind.sh [--unit]' >&2
  exit 2
fi

evidence=${TASK_PLACEMENT_KIND_EVIDENCE_DIR:-$(mktemp -d "${TMPDIR:-/tmp}/legion-e2e-task-placement-evidence.XXXXXXXX")}
mkdir -p "$evidence"
evidence=$(cd "$evidence" && pwd)
# shellcheck source-path=SCRIPTDIR source=lib/transcript.sh
. "$lib/transcript.sh"
transcript_to "$evidence/transcript.log"
# shellcheck source-path=SCRIPTDIR source=lib/kind-sandbox.sh
. "$lib/kind-sandbox.sh"
# shellcheck source-path=SCRIPTDIR source=lib/go-tests-passed.sh
. "$lib/go-tests-passed.sh"
# shellcheck source-path=SCRIPTDIR source=lib/run-verdict.sh
. "$lib/run-verdict.sh"

work=$(mktemp -d "${TMPDIR:-/tmp}/legion-e2e-task-placement.XXXXXXXX")
work=$(cd "$work" && pwd)
check=setup
started=$SECONDS
arm_evidence=$evidence
driver_test=TestTaskPlacementInKindLive

begin() { check=$1; echo "== $check"; }
note() { echo "   $*"; }
fail() { echo "UNKNOWN $check: $*" >&2; exit 1; }

cleanup() {
  local status=$?
  if [[ -n $kind_cluster ]]; then
    docker rm -f "$kind_cluster-driver" >/dev/null 2>&1 || true
    kind_sandbox_teardown "$(run_status "$status")" "$arm_evidence"
  fi
  rm -rf -- "$work" || echo "could not remove $work" >&2
  run_verdict "$status" \
    "task placement kind e2e: PASS in $((SECONDS - started))s (evidence: $evidence)" \
    "task placement kind e2e: FAIL at $check after $((SECONDS - started))s (evidence: $evidence)"
}
trap cleanup EXIT

load_worker_image() {
  local ref=$1 target=$2 digest found
  if [[ $ref != *@sha256:* ]]; then
    "$kind_bin" load docker-image "$ref" --name "$kind_cluster" || fail "kind could not load $ref from Docker"
    digest=$(docker exec "$kind_node" ctr -n k8s.io images ls | awk -v ref="$ref" '$1 == ref { print $3 }') ||
      fail "could not list the images of $kind_node's containerd"
    [[ $digest =~ ^sha256:[0-9a-f]{64}$ ]] || fail "$kind_node did not name $ref by one digest"
    docker exec "$kind_node" ctr -n k8s.io images tag "$ref" "${ref%:*}@$digest" || fail "could not tag $ref by digest"
    ref=${ref%:*}@$digest
  else
    kind_sandbox_load_image "$ref"
  fi
  docker exec "$kind_node" crictl inspecti -o json "$ref" >"$target/worker-image.json" ||
    fail "the node cannot resolve $ref"
  found=$(jq -er '.info.imageSpec.config.Labels["org.opencontainers.image.revision"]' "$target/worker-image.json") ||
    fail "$ref has no source revision label"
  [[ $found == "$revision" ]] || fail "$ref is from $found, not checkout $revision"
  printf '%s\n' "$ref" >"$target/worker-image"
}

run_arm() {
  local arm=$1 arm_work=$work/$1 result=$work/$1/observations.json loaded_image clusters
  shift
  arm_evidence=$evidence/$arm
  mkdir -p "$arm_work" "$arm_evidence"

  begin "$arm-cluster"
  kind_sandbox_create "legion-task-placement-$$-$arm" "$arm_work"
  kind_sandbox_install_agent_sandbox "$arm_work"
  kind_sandbox_install_gvisor "$arm_work"
  begin "$arm-image"
  load_worker_image "$image" "$arm_evidence"
  loaded_image=$(<"$arm_evidence/worker-image")
  kind_sandbox_internal_kubeconfig "$arm_work/kubeconfig-internal"

  begin "$arm-driver"
  # shellcheck disable=SC2016 # expanded inside the driver container
  kind_sandbox_on_kind driver "$work" -v "$(realpath "${LEGION_E2E_KUBECTL:-$(command -v kubectl)}"):/usr/local/bin/kubectl:ro" \
    -e LEGION_E2E_KUBECONFIG="$arm_work/kubeconfig-internal" -e LEGION_E2E_KUBE_CONTEXT="$kind_context" \
    -e LEGION_E2E_IMAGE="$loaded_image" -e LEGION_E2E_WORK="$arm_work" -e LEGION_E2E_RESULT="$result" \
    -e LEGION_E2E_PLACEMENT_ARM="$arm" -- \
    sh -c 'LEGION_E2E_STREAM_HOST=$(ip -4 -o addr show eth0 | awk "{print \$4}" | cut -d/ -f1) exec "$0" -test.count=1 -test.timeout=45m -test.v -test.run "^$1\$"' \
    "$work/task-placement.test" "$driver_test" 2>&1 | tee "$arm_evidence/driver.log" || fail "driver or log writer failed"
  go_tests_passed "$arm_evidence/driver.log" "$driver_test" || fail "the driver did not finish $driver_test"
  [[ -s $result ]] || fail "the driver recorded no placement observations"
  cp "$result" "$arm_evidence/observations.json"

  begin "$arm-judge"
  python3 -B "$lib/task-placement-judge.py" "$arm_evidence/observations.json" --arm "$arm" "$@"
  begin "$arm-teardown"
  kind_sandbox_teardown 0 "$arm_evidence"
  clusters=$("$kind_bin" get clusters) || fail "could not verify deletion of cluster $kind_cluster"
  if grep -Fxq "$kind_cluster" <<<"$clusters"; then
    fail "kind still lists cluster $kind_cluster"
  fi
  kind_cluster=
}

begin prerequisites
[[ $(uname -s)-$(uname -m) == Linux-x86_64 ]] || fail "the proof needs amd64 Linux for kind, gVisor and the driver binary"
for tool in docker git kubectl curl jq python3 zstd tar sha256sum sha512sum; do
  command -v "$tool" >/dev/null || fail "$tool is not on PATH"
done
[[ $(tar --help) == *--zstd* ]] || fail "tar does not support --zstd"
revision=$(git -C "$root" rev-parse HEAD)
printf '%s\n' "$revision" >"$evidence/source-revision"
image=${LEGION_E2E_IMAGE:-}
if [[ -z $image ]]; then
  image=$(kind_sandbox_worker_image "$revision") || fail "no published worker image for $revision; set LEGION_E2E_IMAGE to its digest or a local tag"
fi
if [[ ! $image =~ @sha256:[0-9a-f]{64}$ ]]; then
  [[ $image != *@* && ${image##*/} == *:* ]] || fail "set LEGION_E2E_IMAGE to a worker image digest or a local tag"
  if [[ $image != */* ]]; then
    image=docker.io/library/$image
  fi
  docker image inspect "$image" >/dev/null || fail "Docker does not hold the local worker image $image"
fi
note "source $revision; worker image $image"
if [[ -z ${LEGION_E2E_KIND:-} ]]; then
  kind_sandbox_install_kind "$work"
fi

begin binaries
if [[ -n ${LEGION_E2E_DRIVER:-} ]]; then
  install -m 0755 -- "$LEGION_E2E_DRIVER" "$work/task-placement.test"
else
  command -v go >/dev/null || fail "go is not on PATH; set LEGION_E2E_DRIVER to a prebuilt driver"
  CGO_ENABLED=0 go -C "$root/packages/daemon" test -c -tags e2e -o "$work/task-placement.test" ./internal/daemon
fi

run_arm drop-worktree --reject b-placement
run_arm drop-pod --reject d-placement
run_arm placed
run_end
