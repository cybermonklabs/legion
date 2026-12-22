#!/usr/bin/env bash
# Prove that a pod update round's read of an issue workspace of 451,940 files has a budget of its
# own beyond slow_command_timeout_seconds, through a whole daemon and its listener into a kind
# issue pod under gVisor. Needs Docker, kubectl, curl, jq, bun, openssl, df and this
# checkout's head worker image by digest (LEGION_E2E_IMAGE, else the image kind_sandbox_worker_image
# names for this head). The proof itself, live-rig.sh's live_rig_proof of
# TestThePodUpdateRoundReadsAFullCheckoutLive (round_read_full_checkout_live_test.go in
# packages/daemon/internal/daemon, whose header says what it holds and how), runs in a container of
# that image on the kind network, beside an isolated PostgreSQL, as first-message-pod-kind.sh's does:
# the daemon is on dispatch_token_broker, and its runtime.kubernetes.agent_secrets is
# lib/kind-broker.sh's fake broker. The kind node's local-path volumes, which hold the repository
# cache's clone and each issue pod's clone and checkout, go to a directory on disk: /mnt/legion-e2e,
# made with sudo, on a GitHub-hosted runner (RUNNER_ENVIRONMENT=github-hosted), and the run's work
# directory under RUNNER_TEMP or /tmp elsewhere. The run reads that directory's free space first and
# ends void, exit 2, naming the bytes it needs and has, below volume_bytes. The driver ends the run
# void, exit 2, too, where it measures this checkout's snapshot too short to set a budget below it:
# it writes its reason to the evidence's `void`.
set -euo pipefail
root=$(cd "$(dirname "$0")/../.." && pwd)

note() { printf '  %s\n' "$*"; }
fail() { printf '%s\n' "$*" >&2; exit 1; }
void() { printf 'VOID: %s\n' "$*" >&2; exit 2; }
# shellcheck source-path=SCRIPTDIR source=lib/kind-sandbox.sh
. "$root/scripts/e2e/lib/kind-sandbox.sh"
# shellcheck source-path=SCRIPTDIR source=lib/kind-broker.sh
. "$root/scripts/e2e/lib/kind-broker.sh"
if [ "$#" -ne 0 ]; then
  echo 'usage: round-read-full-checkout-kind.sh' >&2
  exit 2
fi
image=${LEGION_E2E_IMAGE:-$(kind_sandbox_worker_image "$(git -C "$root" rev-parse HEAD)")}
[[ $image == *@sha256:* ]] || { echo 'the head worker image must be named by digest' >&2; exit 2; }
# The free space the volumes need: the repository cache's clone, and each issue pod's clone and
# checkout, about 2.2 GB for 451,940 files of 4 KiB blocks, twice where the round replaces the pod,
# with room.
volume_bytes=10000000000
base=${RUNNER_TEMP:-/tmp}
mkdir -p "$base"
evidence=${ROUND_READ_FULL_CHECKOUT_EVIDENCE_DIR:-$(mktemp -d "$base/round-read-full-checkout-evidence.XXXXXXXX")}
# The run's verdict reads its evidence's void and report.json, so an earlier run's must not be
# there; another file may be, such as the output log a hosted job writes beside them.
for stale in void report.json transcript.log; do
  if [ -e "$evidence/$stale" ] || [ -L "$evidence/$stale" ]; then
    echo "the evidence directory $evidence already holds $stale; name a fresh one in ROUND_READ_FULL_CHECKOUT_EVIDENCE_DIR" >&2
    exit 2
  fi
done
work=$(mktemp -d "$base/round-read-full-checkout.XXXXXXXX")
mkdir -p "$evidence" "$work/tmp"
if [ "${RUNNER_ENVIRONMENT:-}" = github-hosted ]; then
  sudo mkdir -p /mnt/legion-e2e
  sudo chown "$(id -u):$(id -g)" /mnt/legion-e2e
  volumes=$(mktemp -d /mnt/legion-e2e/round-read-full-checkout.XXXXXXXX)
else
  volumes=$work/volumes
  mkdir -p "$volumes"
fi
pg="round-read-full-checkout-pg-$$"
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
  # kind delete cluster leaves the volumes' files, which kind's node and the pods wrote as root and
  # as their own users. The directory above is mounted, since a mount's own root cannot be removed.
  if [ "$volumes" != "$work/volumes" ]; then
    docker run --rm --cpus 1 --memory 256m --network none -v /mnt/legion-e2e:/mnt/legion-e2e "$kind_busybox" rm -rf -- "$volumes" ||
      { echo "could not remove the run's volumes $volumes" >&2; status=1; }
  fi
  # The kind volume and Go module cache contain root-owned or read-only entries.
  if docker run --rm --cpus 1 --memory 256m --network none --user 0:0 -v "$work:$work" "$kind_busybox" \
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
have=$(df -B1 --output=avail "$volumes" | tail -n 1 | tr -d ' ')
[[ $have =~ ^[0-9]+$ ]] || fail "df gives no free space of $volumes: $have"
[ "$have" -ge "$volume_bytes" ] || void "the run's volumes need $volume_bytes bytes free in $volumes, and it has $have"
note "the kind node's local-path volumes go to $volumes, which has $have bytes free"
kind_sandbox_install_kind "$work"
kind_sandbox_create "round-read-$$" "$work" "$volumes"
kind_sandbox_install_agent_sandbox "$work"
kind_sandbox_install_gvisor "$work"
kind_sandbox_load_image "$image"
kind_sandbox_internal_kubeconfig "$work/kubeconfig-internal"
kind_broker_start "$root" "$work" "$image"
docker run -d --init --name "$pg" --network kind --cpus 2 --memory 2g --shm-size 1g -e POSTGRES_PASSWORD=pw \
  ghcr.io/cybermonklabs/legion/ci@sha256:32a3bcd5aa2eb8c25d0fbe2cf9d65a5a1ed43f38da0e50c09a476d5ba2422037 \
  postgres -c max_connections=400 >/dev/null
for _ in {1..90}; do
  if docker exec "$pg" pg_isready -U postgres >/dev/null 2>&1; then break; fi
  sleep 1
done
docker exec "$pg" pg_isready -U postgres >/dev/null
host=$(docker inspect -f '{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}' "$pg")
[ -n "$host" ] || { echo 'the isolated PostgreSQL container has no kind-network address' >&2; exit 1; }
kubectl_bin=$(command -v kubectl)
# The driver waits up to 30 minutes for the pod's start, up to 35 for the implementer's CodeGraph
# warm-up to end and up to 30, past the round's bound, for the round's read, so the test's timeout
# is above the rig's default of 90 minutes.
proof=0
docker run --rm --name "$kind_cluster-driver" --network "container:$pg" --user "$(id -u):$(id -g)" \
  --cpus 4 --memory 8g -v "$root:$root" -v "$work:$work" -v "$evidence:$evidence" \
  -v "$kubectl_bin:/usr/local/bin/kubectl:ro" -w "$root" \
  -e HOME="$work" -e TMPDIR="$work/tmp" \
  -e ROUND_READ_FULL_CHECKOUT_EVIDENCE_DIR="$evidence" -e LEGION_OMP_PATH=/opt/omp/bin/omp \
  -e LEGION_TEST_PG_DSN='postgres://postgres:pw@127.0.0.1:5432/postgres?sslmode=disable' \
  -e LEGION_E2E_STREAM_HOST="$host" -e LEGION_E2E_IMAGE="$image" \
  -e LEGION_E2E_KUBECONFIG="$work/kubeconfig-internal" -e LEGION_E2E_KUBE_CONTEXT="kind-$kind_cluster" \
  -e LEGION_E2E_BROKER_URL="$kind_broker_url" -e LEGION_E2E_BROKER_TOKEN_FILE="$kind_broker_token_file" -e SSL_CERT_DIR="$kind_broker_ca_dir" \
  -e LEGION_E2E_RACE="${LEGION_E2E_RACE:-}" -e LIVE_RIG_TEST_TIMEOUT=190m \
  -e GOFLAGS="${GOFLAGS:-}" -e CGO_ENABLED=1 --entrypoint /bin/bash "$image" -c \
  'set -euo pipefail; root=$1; . "$root/scripts/e2e/lib/live-rig.sh"; live_rig_proof "full-checkout round read" round-read-full-checkout "^TestThePodUpdateRoundReadsAFullCheckoutLive\$" "$ROUND_READ_FULL_CHECKOUT_EVIDENCE_DIR" pass standin' \
  round-read-full-checkout "$root" || proof=$?
if [ -s "$evidence/void" ]; then
  void "$(cat "$evidence/void")"
fi
[ "$proof" -eq 0 ] || fail "the proof failed (exit $proof); its transcript is $evidence/transcript.log and its report $evidence/report.json"
# The proof went through the broker: the daemon registered at least one role's session there.
registrations=$(kind_broker_registrations)
[ "${registrations:-0}" -gt 0 ] || fail "the broker wrote no registration of a pod's session; its log is $evidence/fake-broker.log"
note "the broker wrote $registrations registrations of pods' sessions"
