#!/usr/bin/env bash
# Prove that a reviewer's `legion launcher role-init` in a real Sandbox issue pod prepares the
# recorded review commits on a repository of a production history's size, through a whole daemon,
# this checkout's listener, scratch Dispatch, NATS and PostgreSQL. scripts/e2e/docs/review-prepare-kind.md
# says what it checks, its bounds and its evidence.
# Needs Docker, kind, kubectl, curl, jq, bun, openssl and this checkout's head worker image by
# digest (LEGION_E2E_IMAGE, else the image kind_sandbox_worker_image names for this head). The
# proof itself, live-rig.sh's live_rig_proof of TestReviewPreparationInIssuePod, runs in a container
# of that image on the kind network, beside an isolated PostgreSQL; it generates the repository,
# serves it from a git server of its own over TLS under a CA of the run's, and makes two issue pods
# of it. The daemon is on dispatch_token_broker, its runtime.kubernetes.agent_secrets
# lib/kind-broker.sh's fake broker, as first-message-pod-kind.sh's is. The node's local-path
# volumes, the repository cache's clone and each pod's, go to /mnt/legion-e2e, made with sudo, on a
# GitHub-hosted runner (RUNNER_ENVIRONMENT=github-hosted), and to the run's work directory
# elsewhere; below 20 GB free there the run ends void, exit 2, naming the bytes, as it does when the
# driver finds the trace or the control unable to show a whole-history listing (void.txt).
set -euo pipefail
root=$(cd "$(dirname "$0")/../.." && pwd)

note() { printf '  %s\n' "$*"; }
fail() { printf '%s\n' "$*" >&2; exit 1; }
void() { printf 'review preparation kind e2e: VOID: %s\n' "$*" >&2; exit 2; }
# shellcheck source-path=SCRIPTDIR source=lib/kind-sandbox.sh
. "$root/scripts/e2e/lib/kind-sandbox.sh"
# shellcheck source-path=SCRIPTDIR source=lib/kind-broker.sh
. "$root/scripts/e2e/lib/kind-broker.sh"
if [ "$#" -ne 0 ]; then
  echo 'usage: review-prepare-kind.sh' >&2
  exit 2
fi
image=${LEGION_E2E_IMAGE:-$(kind_sandbox_worker_image "$(git -C "$root" rev-parse HEAD)")}
[[ $image == *@sha256:* ]] || { echo 'the head worker image must be named by digest' >&2; exit 2; }
base=${RUNNER_TEMP:-${XDG_RUNTIME_DIR:-$HOME/.cache}}
mkdir -p "$base"
work=$(mktemp -d "$base/review-prepare.XXXXXXXX")
evidence=${REVIEW_PREPARE_EVIDENCE_DIR:-$(mktemp -d "$base/review-prepare-evidence.XXXXXXXX")}
mkdir -p "$evidence" "$work/tmp"
rm -f -- "$evidence/void.txt"
# The cache's clone and each issue pod's clone of the history, and each pod's jj store beside it,
# with room.
volume_bytes=20000000000
volumes=
pg="review-prepare-pg-$$"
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
  # The kind volumes and the Go module cache hold root-owned or read-only entries. The container
  # mounts the volumes' parent, not the volumes themselves: a directory mounted at its own path is
  # that container's mount point, and removing it there fails with "Device or resource busy".
  if [ -n "$volumes" ] && [ "$volumes" != "$work/storage" ]; then
    docker run --rm --network none --cpus 1 --memory 256m -v "${volumes%/*}:${volumes%/*}" "$kind_busybox" rm -rf -- "$volumes" ||
      { echo "could not remove the run's volumes $volumes" >&2; status=1; }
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
if [ "${RUNNER_ENVIRONMENT:-}" = github-hosted ]; then
  sudo mkdir -p /mnt/legion-e2e
  sudo chown "$(id -u):$(id -g)" /mnt/legion-e2e
  volumes=$(mktemp -d /mnt/legion-e2e/review-prepare.XXXXXXXX)
else
  volumes=$work/storage
  mkdir -p "$volumes"
fi
have=$(df -B1 --output=avail "$volumes" | tail -n 1 | tr -d ' ')
[[ $have =~ ^[0-9]+$ ]] || fail "df gives no free space of $volumes: $have"
[ "$have" -ge "$volume_bytes" ] || void "the volumes need $volume_bytes bytes free in $volumes, and it has $have"
note "the kind volumes go to $volumes, which has $have bytes free"
kind_sandbox_install_kind "$work"
kind_sandbox_create "review-prepare-$$" "$work" "$volumes"
kind_sandbox_install_agent_sandbox "$work"
kind_sandbox_install_gvisor "$work"
kind_sandbox_load_image "$image"
kind_sandbox_internal_kubeconfig "$work/kubeconfig-internal"
kind_broker_start "$root" "$work" "$image"
docker run -d --init --name "$pg" --network kind -e POSTGRES_PASSWORD=pw --cpus 2 --memory 2g \
  ghcr.io/cybermonklabs/legion/ci@sha256:32a3bcd5aa2eb8c25d0fbe2cf9d65a5a1ed43f38da0e50c09a476d5ba2422037 \
  postgres -c max_connections=400 >/dev/null
# The image's entrypoint first starts a server on its Unix socket alone to initialize the database,
# stops it, and then starts the server the driver uses; a check over the socket can pass on the
# first and fail in the gap. Only the final server listens on TCP, so the checks ask over TCP.
for _ in {1..90}; do
  if docker exec "$pg" pg_isready -h 127.0.0.1 -U postgres >/dev/null 2>&1; then break; fi
  sleep 1
done
docker exec "$pg" pg_isready -h 127.0.0.1 -U postgres >/dev/null ||
  { echo "the isolated PostgreSQL container $pg did not accept TCP connections within 90 s" >&2; exit 1; }
host=$(docker inspect -f '{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}' "$pg")
[ -n "$host" ] || { echo 'the isolated PostgreSQL container has no kind-network address' >&2; exit 1; }
kubectl_bin=$(command -v kubectl)
# The driver's own -test.timeout: the pods' provisioning room and both cases' bounds
# (review_prepare_kind_live_test.go), and the driver's build and the generation before them.
status=0
docker run --rm --name "$kind_cluster-driver" --network "container:$pg" --user "$(id -u):$(id -g)" \
  --cpus 4 --memory 8g -v "$root:$root" -v "$work:$work" -v "$evidence:$evidence" \
  -v "$kubectl_bin:/usr/local/bin/kubectl:ro" -w "$root" \
  -e HOME="$work" -e TMPDIR="$work/tmp" -e LEGION_E2E_REPO_ROOT="$root" \
  -e REVIEW_PREPARE_EVIDENCE_DIR="$evidence" -e LEGION_OMP_PATH=/opt/omp/bin/omp -e LIVE_RIG_TEST_TIMEOUT=200m \
  -e LEGION_TEST_PG_DSN='postgres://postgres:pw@127.0.0.1:5432/postgres?sslmode=disable' \
  -e LEGION_E2E_STREAM_HOST="$host" -e LEGION_E2E_IMAGE="$image" \
  -e LEGION_E2E_KUBECONFIG="$work/kubeconfig-internal" -e LEGION_E2E_KUBE_CONTEXT="kind-$kind_cluster" \
  -e LEGION_E2E_BROKER_URL="$kind_broker_url" -e LEGION_E2E_BROKER_TOKEN_FILE="$kind_broker_token_file" -e SSL_CERT_DIR="$kind_broker_ca_dir" \
  -e LEGION_E2E_RACE="${LEGION_E2E_RACE:-}" \
  -e GOFLAGS="${GOFLAGS:-}" -e CGO_ENABLED=1 --entrypoint /bin/bash "$image" -c \
  'set -euo pipefail; root=$1; . "$root/scripts/e2e/lib/live-rig.sh"; live_rig_proof "review preparation issue pod" review-prepare "^TestReviewPreparationInIssuePod\$" "$REVIEW_PREPARE_EVIDENCE_DIR" pass standin' \
  review-prepare "$root" || status=$?
if [ -s "$evidence/void.txt" ]; then
  void "$(cat "$evidence/void.txt") (evidence: $evidence)"
fi
[ "$status" -eq 0 ] || exit "$status"
# The proof went through the broker: the daemon registered at least one role's session there.
registrations=$(kind_broker_registrations)
[ "${registrations:-0}" -gt 0 ] || fail "the broker wrote no registration of a pod's session; its log is $evidence/fake-broker.log"
note "the broker wrote $registrations registrations of pods' sessions"
