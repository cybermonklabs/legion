#!/usr/bin/env bash
set -euo pipefail
root=$(cd "$(dirname "$0")/../.." && pwd)

note() { printf '  %s\n' "$*"; }
fail() { printf '%s\n' "$*" >&2; exit 1; }
deadline() {
  local label=$1 limit=$2 started=$SECONDS status=0
  shift 2
  timeout -k 10 --verbose "$limit" "$@" || status=$?
  if [ "$status" -eq 124 ] || { [ "$status" -eq 137 ] && [ $((SECONDS - started)) -ge "$limit" ]; }; then
    printf '%s did not finish within %ss\n' "$label" "$limit" >&2
  fi
  return "$status"
}
bounded() { deadline "${*:2}" "$@"; }
bounded_call() {
  deadline "${*:2}" "$1" bash -c "$(declare -p kind_bin kind_cluster kind_context kind_kubeconfig kind_broker_url kind_broker_deployment kind_broker_namespace kind_broker_registered)
$(declare -f kind_k "$2")
\"\$@\"" "$2" "${@:2}"
}
remove_container() {
  local name=$1 said left
  said=$(bounded 60 docker rm -f -v "$name" 2>&1 >/dev/null) || said="docker rm -f -v $name exited $?: $said"
  if ! left=$(bounded 60 docker ps -aq --no-trunc --filter "name=^/$name\$"); then
    printf 'could not list containers, so container %s may remain; %s\n' "$name" "${said:-docker rm -f -v $name exited 0}" >&2
    return 1
  fi
  if [ -n "$left" ]; then
    printf 'container %s is still present; %s\n' "$name" "${said:-docker rm -f -v $name exited 0}" >&2
    return 1
  fi
}
cluster_gone() {
  local clusters
  [ -n "$kind_cluster" ] || return 0
  if ! clusters=$(bounded 60 "$kind_bin" get clusters 2>&1); then
    printf 'could not list kind clusters (%s), so kind cluster %s may remain; delete it with: %s delete cluster --name %s\n' "$clusters" "$kind_cluster" "$kind_bin" "$kind_cluster" >&2
    return 1
  fi
  if grep -qx -- "$kind_cluster" <<<"$clusters"; then
    printf 'kind cluster %s is still present; delete it with: %s delete cluster --name %s\n' "$kind_cluster" "$kind_bin" "$kind_cluster" >&2
    return 1
  fi
}
# shellcheck source-path=SCRIPTDIR source=lib/kind-sandbox.sh
. "$root/scripts/e2e/lib/kind-sandbox.sh"
# shellcheck source-path=SCRIPTDIR source=lib/kind-broker.sh
. "$root/scripts/e2e/lib/kind-broker.sh"
if [ "$#" -ne 0 ]; then
  echo 'usage: first-message-pod-kind.sh' >&2
  exit 2
fi
image=${LEGION_E2E_IMAGE:-$(kind_sandbox_worker_image "$(git -C "$root" rev-parse HEAD)")}
[[ $image == *@sha256:* ]] || { echo 'the head worker image must be named by digest' >&2; exit 2; }
base=${RUNNER_TEMP:-${XDG_RUNTIME_DIR:-$HOME/.cache}}
mkdir -p "$base"
evidence=
pg="first-message-pod-pg-$$"
cleanup() {
  local status=$?
  trap ':' INT TERM
  rm -f -- "$work/driver.env" "$work/postgres.env" || { echo "could not remove the run's credential files from $work" >&2; status=1; }
  if [ "$status" -ne 0 ] && [ -n "$kind_cluster" ]; then
    bounded_call 300 kind_k -n legion logs --all-containers --prefix --tail=-1 -l legion.dev/project \
      >"$evidence/pod-logs.txt" 2>&1 || echo "could not read all pod logs" >&2
  fi
  if [ -n "$evidence" ]; then
    bounded_call 120 kind_broker_logs "$evidence/fake-broker.log" || echo "could not read the fake broker's log" >&2
  fi
  bounded_call 600 kind_sandbox_teardown "$status" "$evidence" || status=1
  cluster_gone || status=1
  if [ -n "$kind_cluster" ]; then remove_container "$kind_cluster-driver" || status=1; fi
  remove_container "$pg" || status=1
  if bounded 600 docker run --rm --name "$pg-cleanup" --cpus 1 --memory 512m --network none --user 0:0 -v "$work:$work" "$kind_busybox" \
      chown -R "$(id -u):$(id -g)" "$work" &&
      chmod -R u+rwX "$work" && rm -rf "$work"; then
    :
  else
    remove_container "$pg-cleanup" || true
    echo "could not remove the run's work directory $work" >&2
    status=1
  fi
  exit "$status"
}
work=$(mktemp -d "$base/first-message-pod.XXXXXXXX")
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
evidence=${FIRST_MESSAGE_POD_EVIDENCE_DIR:-$(mktemp -d "$base/first-message-pod-evidence.XXXXXXXX")}
mkdir -p "$evidence" "$work/tmp" "$work/storage"
kind_sandbox_install_kind "$work"
kind_sandbox_create "first-message-pod-$$" "$work" "$work/storage"
kind_sandbox_install_agent_sandbox "$work"
kind_sandbox_install_gvisor "$work"
kind_sandbox_load_image "$image"
kind_sandbox_internal_kubeconfig "$work/kubeconfig-internal"
kind_broker_start "$root" "$work" "$image"
pg_password=$(od -An -N16 -tx1 /dev/urandom | tr -d ' \n')
(umask 077 && printf 'POSTGRES_PASSWORD=%s\n' "$pg_password" >"$work/postgres.env" &&
  printf 'LEGION_TEST_PG_DSN=postgres://postgres:%s@127.0.0.1:5432/postgres?sslmode=disable\n' "$pg_password" >"$work/driver.env")
bounded 600 docker run -d --init --name "$pg" --cpus 2 --memory 2g --shm-size 1g --tmpfs /var/lib/postgresql --network kind --env-file "$work/postgres.env" \
  ghcr.io/cybermonklabs/legion/ci@sha256:9521c4ab0b2ae31cd2bcd7463955935f0d0ed836af89895f74ecc708a3314442 \
  postgres -c max_connections=400 >/dev/null || fail "could not start PostgreSQL container $pg"
rm -f -- "$work/postgres.env"
ready_by=$((SECONDS + 90))
while :; do
  left=$((ready_by - SECONDS))
  [ "$left" -gt 0 ] || fail "Postgres $pg did not accept TCP connections within 90s"
  if bounded "$((left < 10 ? left : 10))" docker exec "$pg" pg_isready -h 127.0.0.1 -p 5432 -U postgres >/dev/null 2>&1; then break; fi
  sleep 1
done
pg_max=$(bounded 60 docker exec "$pg" psql -XAtq -v ON_ERROR_STOP=1 -U postgres -d postgres -c 'SHOW max_connections')
[ "$pg_max" = 400 ] || { echo "PostgreSQL max_connections is $pg_max, want 400" >&2; exit 1; }
printf 'POSTGRES-MAX-CONNECTIONS %s\n' "$pg_max"
host=$(bounded 60 docker inspect -f '{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}' "$pg")
[ -n "$host" ] || { echo 'the isolated PostgreSQL container has no kind-network address' >&2; exit 1; }
kubectl_bin=$(command -v kubectl)
driver_status=0
docker run --rm --name "$kind_cluster-driver" --network "container:$pg" --user "$(id -u):$(id -g)" \
  --cpus 4 --memory 8g -v "$root:$root" -v "$work:$work" -v "$evidence:$evidence" \
  -v "$kubectl_bin:/usr/local/bin/kubectl:ro" -w "$root" \
  -e HOME="$work" -e TMPDIR="$work/tmp" \
  -e FIRST_MESSAGE_POD_EVIDENCE_DIR="$evidence" -e LEGION_OMP_PATH=/opt/omp/bin/omp \
  --env-file "$work/driver.env" \
  -e LEGION_E2E_STREAM_HOST="$host" -e LEGION_E2E_IMAGE="$image" \
  -e LEGION_E2E_KUBECONFIG="$work/kubeconfig-internal" -e LEGION_E2E_KUBE_CONTEXT="kind-$kind_cluster" \
  -e LEGION_E2E_BROKER_URL="$kind_broker_url" -e LEGION_E2E_BROKER_TOKEN_FILE="$kind_broker_token_file" -e SSL_CERT_DIR="$kind_broker_ca_dir" \
  -e LEGION_E2E_RACE="${LEGION_E2E_RACE:-}" \
  -e GOFLAGS="${GOFLAGS:-}" -e CGO_ENABLED=1 --entrypoint /bin/bash "$image" -c \
  'set -euo pipefail; root=$1; . "$root/scripts/e2e/lib/live-rig.sh"; live_rig_proof "first message issue pod" first-message-pod "^TestFirstMessageInIssuePod\$" "$FIRST_MESSAGE_POD_EVIDENCE_DIR" pass standin' \
  first-message-pod "$root" || driver_status=$?
rm -f -- "$work/driver.env"
[ "$driver_status" -eq 0 ] || exit "$driver_status"
registrations=$(bounded_call 120 kind_broker_registrations)
[ "${registrations:-0}" -gt 0 ] || fail "the broker wrote no registration of a pod's session; its log is $evidence/fake-broker.log"
note "the broker wrote $registrations registrations of pods' sessions"
