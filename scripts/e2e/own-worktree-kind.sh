#!/usr/bin/env bash
set -euo pipefail
root=$(cd "$(dirname "$0")/../.." && pwd)
lib=$root/scripts/e2e/lib

if [[ $# == 1 && $1 == --unit ]]; then
  exec python3 -B "$lib/own-worktree-judge-test.py" -v
fi
if [[ $# != 0 ]]; then
  echo 'Usage: bash scripts/e2e/own-worktree-kind.sh [--unit]' >&2
  exit 2
fi

note() { printf '  %s\n' "$*"; }
fail() { printf 'UNKNOWN: %s\n' "$*" >&2; exit 1; }
# shellcheck source-path=SCRIPTDIR source=lib/kind-sandbox.sh
. "$lib/kind-sandbox.sh"
# shellcheck source-path=SCRIPTDIR source=lib/kind-broker.sh
. "$lib/kind-broker.sh"

# Each control fails exactly the judge checks named beside it; the positive arm fails none.
declare -A rejects=(
  [force-tester-copy]='shared-copy resources'
  [wait-for-implementer]='overlap'
  [reset-file]='preserved'
  [ignore-copy]='b-placement resources'
  [ignore-pod]='d-placement resources'
  [sandbox-status]='forbidden-trace'
  [joiner-builds]='codegraph-read'
  [placed]=''
)
read -r -a arms <<<"${OWN_WORKTREE_KIND_ARMS:-force-tester-copy wait-for-implementer reset-file ignore-copy ignore-pod sandbox-status joiner-builds placed}"
for arm in "${arms[@]}"; do
  [[ -v "rejects[$arm]" ]] || fail "OWN_WORKTREE_KIND_ARMS names $arm, which is no arm of this proof"
done
python3 -B "$lib/own-worktree-judge-test.py" || fail 'the judge failed its own tests'

[[ $(uname -s)-$(uname -m) == Linux-x86_64 ]] || fail 'kind, gVisor and the worker image need amd64 Linux'
image=${LEGION_E2E_IMAGE:-$(kind_sandbox_worker_image "$(git -C "$root" rev-parse HEAD)")}
[[ -n $image ]] || fail 'no published worker image for this checkout; set LEGION_E2E_IMAGE to its digest or a local Docker tag'
work=$(mktemp -d "${TMPDIR:-/tmp}/own-worktree.XXXXXXXX")
work=$(cd "$work" && pwd)
evidence=${OWN_WORKTREE_KIND_EVIDENCE_DIR:-$(mktemp -d "${TMPDIR:-/tmp}/own-worktree-evidence.XXXXXXXX")}
mkdir -p "$evidence" "$work/tmp" "$work/storage"
evidence=$(cd "$evidence" && pwd)
git -C "$root" rev-parse HEAD >"$evidence/source-revision"
printf '%s\n' "$image" >"$evidence/worker-image-requested"
pg="own-worktree-pg-$$"
# shellcheck disable=SC2329 # run by the EXIT trap
cleanup() {
  local status=$?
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
  echo "evidence: $evidence"
  exit "$status"
}
trap cleanup EXIT
kind_sandbox_install_kind "$work"
kind_sandbox_create "own-worktree-$$" "$work" "$work/storage"
kind_sandbox_install_agent_sandbox "$work"
kind_sandbox_install_gvisor "$work"
if [[ $image == *@sha256:* ]]; then
  kind_sandbox_load_image "$image"
  pod_image=$image
else
  pod_image=$(kind_sandbox_load_local_image "$image")
fi
docker exec "$kind_node" crictl inspecti -o json "$pod_image" >"$evidence/worker-image.json" || fail "the node cannot resolve $pod_image"
note "worker image $pod_image, built from $(jq -r '.info.imageSpec.config.Labels["org.opencontainers.image.revision"] // "an unlabelled tree"' "$evidence/worker-image.json")"
kind_sandbox_internal_kubeconfig "$work/kubeconfig-internal"
kind_broker_start "$root" "$work" "$pod_image"
docker run -d --init --name "$pg" --cpus 2 --memory 2g --shm-size 1g --network kind -e POSTGRES_PASSWORD=pw \
  ghcr.io/cybermonklabs/legion/ci@sha256:9521c4ab0b2ae31cd2bcd7463955935f0d0ed836af89895f74ecc708a3314442 \
  postgres -c max_connections=400 >/dev/null
for _ in {1..90}; do
  if docker exec "$pg" pg_isready -U postgres >/dev/null 2>&1; then break; fi
  sleep 1
done
docker exec "$pg" pg_isready -U postgres >/dev/null
host=$(docker inspect -f '{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}' "$pg")
[ -n "$host" ] || fail 'the isolated PostgreSQL container has no kind-network address'
kubectl_bin=$(kind_sandbox_kubectl)
# With a kit, the driver container builds no Go: the driver and each Go binary the rig would build come
# from it, mounted at a path of its own so that it meets no other mount.
kit=()
if [[ -n ${LIVE_RIG_PREBUILT:-} ]]; then
  kit=(-v "$(realpath -- "$LIVE_RIG_PREBUILT"):/legion-kit:ro" -e LIVE_RIG_PREBUILT=/legion-kit -e LEGION_E2E_PREBUILT_ENVOY=/legion-kit
    -e LEGION_E2E_LEGION_BINARY=/legion-kit/legion -e LEGION_E2E_NATS_BIN=/legion-kit/nats-server -e LEGION_E2E_CHECKOUT_ROOT="$root")
fi
status=0
docker run --rm --name "$kind_cluster-driver" --network "container:$pg" --user "$(id -u):$(id -g)" \
  --cpus 4 --memory 8g -v "$root:$root" -v "$work:$work" -v "$evidence:$evidence" "${kit[@]}" \
  -v "$kubectl_bin:/usr/local/bin/kubectl:ro" -w "$root" \
  -e HOME="$work" -e TMPDIR="$work/tmp" \
  -e OWN_WORKTREE_KIND_EVIDENCE_DIR="$evidence" -e OWN_WORKTREE_KIND_ARMS="${arms[*]}" -e LEGION_OMP_PATH=/opt/omp/bin/omp \
  -e LIVE_RIG_TEST_TIMEOUT="$((${#arms[@]} * 45))m" \
  -e LEGION_TEST_PG_DSN='postgres://postgres:pw@127.0.0.1:5432/postgres?sslmode=disable' \
  -e LEGION_E2E_STREAM_HOST="$host" -e LEGION_E2E_IMAGE="$pod_image" \
  -e LEGION_E2E_KUBECONFIG="$work/kubeconfig-internal" -e LEGION_E2E_KUBE_CONTEXT="kind-$kind_cluster" \
  -e LEGION_E2E_BROKER_URL="$kind_broker_url" -e LEGION_E2E_BROKER_TOKEN_FILE="$kind_broker_token_file" -e SSL_CERT_DIR="$kind_broker_ca_dir" \
  -e LEGION_E2E_RACE="${LEGION_E2E_RACE:-}" \
  -e GOFLAGS="${GOFLAGS:-}" -e CGO_ENABLED=1 --entrypoint /bin/bash "$image" -c \
  'set -euo pipefail; root=$1; . "$root/scripts/e2e/lib/live-rig.sh"; live_rig_proof "own working copy" own-worktree "^TestOwnWorktreeInKindLive\$" "$OWN_WORKTREE_KIND_EVIDENCE_DIR" pass standin' \
  own-worktree "$root" || status=$?
for arm in "${arms[@]}"; do
  read -r -a checks <<<"${rejects[$arm]}"
  reject=()
  for check in "${checks[@]}"; do reject+=(--reject "$check"); done
  if [ -f "$evidence/$arm.json" ]; then
    python3 -B "$lib/own-worktree-judge.py" placed "$evidence/$arm.json" "${reject[@]}" || status=1
  else
    echo "UNKNOWN $arm: the driver wrote no observations" >&2
    status=1
  fi
done
registrations=$(kind_broker_registrations)
[ "${registrations:-0}" -gt 0 ] || fail "the broker wrote no registration of a pod's session; its log is $evidence/fake-broker.log"
note "the broker wrote $registrations registrations of pods' sessions"
exit "$status"
