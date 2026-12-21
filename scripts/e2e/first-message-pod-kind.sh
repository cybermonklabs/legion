#!/usr/bin/env bash
# Run the first-message or released-architect goal-wake proof in a real kind issue pod.
# Needs Docker, kubectl, curl, jq, bun, openssl and the head worker image by digest
# (LEGION_E2E_IMAGE, else the image kind_sandbox_worker_image names for this head).
# The live_rig_proof driver runs in that image on the kind network beside an isolated PostgreSQL.
# The daemon trades its Dispatch token at the driver's broker. The pods register and trade
# their own identities at lib/kind-broker.sh's broker, which serves HTTPS under the run's CA.
set -euo pipefail
root=$(cd "$(dirname "$0")/../.." && pwd)

note() { printf '  %s\n' "$*"; }
fail() { printf '%s\n' "$*" >&2; exit 1; }
# shellcheck source-path=SCRIPTDIR source=lib/kind-sandbox.sh
. "$root/scripts/e2e/lib/kind-sandbox.sh"
# shellcheck source-path=SCRIPTDIR source=lib/kind-broker.sh
. "$root/scripts/e2e/lib/kind-broker.sh"
control=
case "$#:${1:-}" in
  0:) test_name=TestFirstMessageInIssuePod ;;
  1:released-goal-wake) test_name=TestReleasedArchitectTakesItsGoalWakeInIssuePod ;;
  1:released-goal-wake-wrong-item)
    test_name=TestReleasedArchitectTakesItsGoalWakeInIssuePod
    control=wrong-item
    ;;
  *)
    echo 'usage: first-message-pod-kind.sh [released-goal-wake | released-goal-wake-wrong-item]' >&2
    exit 2
    ;;
esac
image=${LEGION_E2E_IMAGE:-$(kind_sandbox_worker_image "$(git -C "$root" rev-parse HEAD)")}
[[ $image == *@sha256:* ]] || { echo 'the head worker image must be named by digest' >&2; exit 2; }
kubectl_bin=$(command -v kubectl) || fail "kubectl is required on PATH"
git_mount=()
git_metadata=$(git -C "$root" rev-parse --path-format=absolute --git-common-dir)
if [[ $git_metadata != "$root/.git" ]]; then
  # The worktree's .git file points outside the checkout mount.
  git_mount=(-v "$git_metadata:$git_metadata:ro")
fi
base=${RUNNER_TEMP:-${XDG_RUNTIME_DIR:-$HOME/.cache}}
mkdir -p "$base"
work=$(mktemp -d "$base/first-message-pod.XXXXXXXX")
evidence=${FIRST_MESSAGE_POD_EVIDENCE_DIR:-$(mktemp -d "$base/first-message-pod-evidence.XXXXXXXX")}
mkdir -p "$evidence" "$work/tmp" "$work/storage"
pg="first-message-pod-pg-$$"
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
  # The kind volume and Go module cache contain root-owned or read-only entries.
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
kind_sandbox_create "first-message-pod-$$" "$work" "$work/storage"
kind_sandbox_install_agent_sandbox "$work"
kind_sandbox_install_gvisor "$work"
kind_sandbox_load_image "$image"
kind_sandbox_internal_kubeconfig "$work/kubeconfig-internal"
kind_broker_start "$root" "$work" "$image"
docker run -d --init --name "$pg" --network kind -e POSTGRES_PASSWORD=pw \
  ghcr.io/cybermonklabs/legion/ci@sha256:32a3bcd5aa2eb8c25d0fbe2cf9d65a5a1ed43f38da0e50c09a476d5ba2422037 \
  postgres -c max_connections=400 >/dev/null
for _ in {1..90}; do
  if docker exec "$pg" pg_isready -U postgres >/dev/null 2>&1; then break; fi
  sleep 1
done
docker exec "$pg" pg_isready -U postgres >/dev/null
pg_max=$(docker exec "$pg" psql -XAtq -v ON_ERROR_STOP=1 -U postgres -d postgres -c 'SHOW max_connections')
[ "$pg_max" = 400 ] || { echo "PostgreSQL max_connections is $pg_max, want 400" >&2; exit 1; }
printf 'POSTGRES-MAX-CONNECTIONS %s\n' "$pg_max"
host=$(docker inspect -f '{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}' "$pg")
[ -n "$host" ] || { echo 'the isolated PostgreSQL container has no kind-network address' >&2; exit 1; }
docker run --rm --name "$kind_cluster-driver" --network "container:$pg" --user "$(id -u):$(id -g)" \
  --cpus 4 --memory 8g -v "$root:$root" -v "$work:$work" -v "$evidence:$evidence" \
  "${git_mount[@]}" -v "$kubectl_bin:/usr/local/bin/kubectl:ro" -w "$root" \
  -e HOME="$work" -e TMPDIR="$work/tmp" \
  -e FIRST_MESSAGE_POD_EVIDENCE_DIR="$evidence" -e LEGION_OMP_PATH=/opt/omp/bin/omp \
  -e LEGION_TEST_PG_DSN='postgres://postgres:pw@127.0.0.1:5432/postgres?sslmode=disable' \
  -e LEGION_E2E_STREAM_HOST="$host" -e LEGION_E2E_IMAGE="$image" \
  -e LEGION_E2E_KUBECONFIG="$work/kubeconfig-internal" -e LEGION_E2E_KUBE_CONTEXT="kind-$kind_cluster" \
  -e LEGION_E2E_BROKER_URL="$kind_broker_url" -e LEGION_E2E_BROKER_TOKEN_FILE="$kind_broker_token_file" -e SSL_CERT_DIR="$kind_broker_ca_dir" \
  -e LEGION_E2E_RACE="${LEGION_E2E_RACE:-}" \
  -e LEGION_E2E_RELEASED_GOAL_WAKE_CONTROL="$control" \
  -e GOFLAGS="${GOFLAGS:-}" -e CGO_ENABLED=1 --entrypoint /bin/bash "$image" -c \
  'set -euo pipefail; root=$1; . "$root/scripts/e2e/lib/live-rig.sh"; live_rig_proof "first message issue pod" first-message-pod "^$2\$" "$FIRST_MESSAGE_POD_EVIDENCE_DIR" pass standin' \
  first-message-pod "$root" "$test_name"
# The proof went through the broker: the daemon registered at least one role's session there.
registrations=$(kind_broker_registrations)
[ "${registrations:-0}" -gt 0 ] || fail "the broker wrote no registration of a pod's session; its log is $evidence/fake-broker.log"
note "the broker wrote $registrations registrations of pods' sessions"
