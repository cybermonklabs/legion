#!/usr/bin/env bash
set -euo pipefail
root=$(cd "$(dirname "$0")/../.." && pwd)

note() { printf '  %s\n' "$*"; }
fail() { printf '%s\n' "$*" >&2; exit 1; }
cluster_gone() {
  [ -n "$kind_cluster" ] || return 0
  if ! kind_sandbox_capture --both 60 "$kind_bin" get clusters; then
    printf 'could not list kind clusters (%s), so kind cluster %s may remain; delete it with: %s delete cluster --name %s\n' "$kind_sandbox_captured" "$kind_cluster" "$kind_bin" "$kind_cluster" >&2
    return 1
  fi
  if grep -qx -- "$kind_cluster" <<<"$kind_sandbox_captured"; then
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
[ -d "$root/node_modules" ] ||
  fail "$root/node_modules is missing; run \`bun install --frozen-lockfile\` at the checkout's root first: the proof's live rig packs the panes' plugins from this checkout, after the cluster and the image load"
kubectl_bin=$(readlink -f "$(command -v kubectl)") || fail "kubectl is not on PATH"
kind_sandbox_deadline 60 docker run --rm --network none --cpus 1 --memory 256m -v "$kubectl_bin:/kubectl:ro" "$kind_busybox" /kubectl version --client=true >/dev/null ||
  fail "the host's kubectl, $kubectl_bin, does not run in a container: the proof mounts it into its driver's container, so put a static kubectl binary first in PATH, not a version manager's shim"
image=${LEGION_E2E_IMAGE:-}
[ -n "$image" ] || { kind_sandbox_worker_image "$(git -C "$root" rev-parse HEAD)" >/dev/null && image=$kind_sandbox_image; }
[[ $image == *@sha256:* ]] || { echo 'the head worker image must be named by digest' >&2; exit 2; }
base=${RUNNER_TEMP:-${XDG_RUNTIME_DIR:-$HOME/.cache}}
mkdir -p "$base"
evidence=
pg="first-message-pod-pg-$$"
cleanup() {
  local status=$? kept=0
  trap '' INT TERM
  kind_sandbox_stop
  rm -f -- "$work/driver.env" "$work/postgres.env" "$work/broker-settings.env" || { echo "could not remove the run's credential files from $work" >&2; kept=1; }
  if [ "$status" -ne 0 ] && [ -n "$kind_cluster" ]; then
    kind_k_within 300 -n legion logs --all-containers --prefix --tail=-1 -l legion.dev/project \
      >"$evidence/pod-logs.txt" 2>&1 || echo "could not read all pod logs" >&2
  fi
  if [ -n "$evidence" ]; then
    kind_broker_logs "$evidence/fake-broker.log"
  fi
  kind_sandbox_teardown "$status" "$evidence" || kept=1
  cluster_gone || kept=1
  if [ -n "$kind_cluster" ]; then kind_sandbox_remove_container "$kind_cluster-driver" || kept=1; fi
  kind_sandbox_remove_container "$pg" || kept=1
  if kind_sandbox_deadline 600 docker run --rm --name "$pg-cleanup" --cpus 1 --memory 512m --network none --user 0:0 -v "$work:$work" "$kind_busybox" \
      chown -R "$(id -u):$(id -g)" "$work" &&
      chmod -R u+rwX "$work" && rm -rf "$work"; then
    :
  else
    kind_sandbox_remove_container "$pg-cleanup" || true
    echo "could not remove the run's work directory $work" >&2
    kept=1
  fi
  [ "$kept" -eq 0 ] || [ "$status" -ne 0 ] || status=1
  exit "$status"
}
work=$(mktemp -d "$base/first-message-pod.XXXXXXXX")
trap cleanup EXIT
trap "trap '' INT TERM; exit 130" INT
trap "trap '' INT TERM; exit 143" TERM
evidence=${FIRST_MESSAGE_POD_EVIDENCE_DIR:-$(mktemp -d "$base/first-message-pod-evidence.XXXXXXXX")}
mkdir -p "$evidence" "$work/tmp" "$work/storage"
kind_sandbox_install_kind "$work"
kind_sandbox_create "first-message-pod-$$" "$work" "$work/storage"
kind_sandbox_install_agent_sandbox "$work"
kind_sandbox_install_gvisor "$work"
kind_sandbox_load_image "$image"
earlier_image=${FIRST_MESSAGE_POD_EARLIER_INIT_IMAGE:-}
if [[ -n $earlier_image ]]; then
  [[ $earlier_image =~ @sha256:[a-f0-9]{64}$ && $earlier_image != "$image" ]] ||
    fail 'The earlier initializer must use its own pinned worker image'
  kind_sandbox_load_image "$earlier_image"
fi
kind_sandbox_internal_kubeconfig "$work/kubeconfig-internal"
if [ "${FIRST_MESSAGE_POD_OWN_TASK_POD:-}" != 1 ]; then
  kind_broker_start "$root" "$work" "$image"
fi
pg_password=$(od -An -N16 -tx1 /dev/urandom | tr -d ' \n')
(umask 077 && printf 'POSTGRES_PASSWORD=%s\n' "$pg_password" >"$work/postgres.env" &&
  printf 'LEGION_TEST_PG_DSN=postgres://postgres:%s@127.0.0.1:5432/postgres?sslmode=disable\n' "$pg_password" >"$work/driver.env")
kind_sandbox_deadline 600 docker run -d --init --name "$pg" --cpus 2 --memory 2g --shm-size 1g --tmpfs /var/lib/postgresql --network kind --env-file "$work/postgres.env" \
  ghcr.io/cybermonklabs/legion/ci@sha256:9521c4ab0b2ae31cd2bcd7463955935f0d0ed836af89895f74ecc708a3314442 \
  postgres -c max_connections=400 >/dev/null || fail "could not start PostgreSQL container $pg"
rm -f -- "$work/postgres.env"
ready_by=$((SECONDS + 90))
while :; do
  left=$((ready_by - SECONDS))
  [ "$left" -gt 0 ] || fail "Postgres $pg did not accept TCP connections within 90s"
  if kind_sandbox_deadline "$((left < 10 ? left : 10))" docker exec "$pg" pg_isready -h 127.0.0.1 -p 5432 -U postgres >/dev/null 2>&1; then break; fi
  sleep 1
done
kind_sandbox_capture 60 docker exec "$pg" psql -XAtq -v ON_ERROR_STOP=1 -U postgres -d postgres -c 'SHOW max_connections'
pg_max=$kind_sandbox_captured
[ "$pg_max" = 400 ] || { echo "PostgreSQL max_connections is $pg_max, want 400" >&2; exit 1; }
printf 'POSTGRES-MAX-CONNECTIONS %s\n' "$pg_max"
kind_sandbox_capture 60 docker inspect -f '{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}' "$pg"
host=$kind_sandbox_captured
[ -n "$host" ] || { echo 'the isolated PostgreSQL container has no kind-network address' >&2; exit 1; }
broker_driver_env=()
if [ "${FIRST_MESSAGE_POD_OWN_TASK_POD:-}" = 1 ]; then
  kind_sandbox_deadline 120 docker exec "$pg" createdb -U postgres broker ||
    fail "could not create the disposable broker database"
  kind_sandbox_deadline 900 env CGO_ENABLED=0 go -C "$root/packages/envoy" build -o "$work/cipherd" ./cmd/cipherd ||
    fail "the test broker did not build"
  (
    umask 077
    {
      printf 'BROKER_DATABASE_URL=postgres://postgres:%s@%s:5432/broker?sslmode=disable\n' "$pg_password" "$host"
      printf 'BROKER_EXCHANGE_ACCOUNTS=%s=KIND=kind-proof-operator@example.com=legion-daemon:KIND system:serviceaccount:legion:legion-worker=KIND=kind-proof-operator@example.com\n' "$kind_broker_registrar"
    } >"$work/broker-settings.env"
  )
  kind_broker_start_cipherd "$root" "$work" "$image" "$work/cipherd" "$work/broker-settings.env"
  broker_driver_env=(-e "LEGION_E2E_BROKER_EXCHANGE_TOKEN_FILE=$kind_broker_exchange_token_file" -e "LEGION_E2E_BROKER_DISPATCH_TOKEN_FILE=$kind_broker_dispatch_token_file")
fi
driver_status=0
kind_sandbox_deadline 7200 docker run --rm --name "$kind_cluster-driver" --network "container:$pg" --user "$(id -u):$(id -g)" \
  --cpus 4 --memory 12g -v "$root:$root" -v "$work:$work" -v "$evidence:$evidence" \
  -v "$kubectl_bin:/usr/local/bin/kubectl:ro" -w "$root" \
  -e HOME="$work" -e TMPDIR="$work/tmp" \
  -e FIRST_MESSAGE_POD_EVIDENCE_DIR="$evidence" -e LEGION_OMP_PATH=/opt/omp/bin/omp \
  -e FIRST_MESSAGE_POD_WORKSPACE_PROOF="${FIRST_MESSAGE_POD_WORKSPACE_PROOF:-}" \
  -e FIRST_MESSAGE_POD_WORKSPACE_FAULTS="${FIRST_MESSAGE_POD_WORKSPACE_FAULTS:-drop-workspace drop-place-key issue-directory swap-revisions fallback force-new-copy wait-turn wait-background reset-branch ignore-separate-worktree launcher-checkout sandbox-status share-worktree-directory trace-controls index-controls}" \
  -e FIRST_MESSAGE_POD_OWN_TASK_POD="${FIRST_MESSAGE_POD_OWN_TASK_POD:-}" \
  -e FIRST_MESSAGE_POD_EARLIER_INIT_IMAGE="$earlier_image" \
  --env-file "$work/driver.env" \
  -e LEGION_E2E_STREAM_HOST="$host" -e LEGION_E2E_IMAGE="$image" \
  -e LEGION_E2E_KUBECONFIG="$work/kubeconfig-internal" -e LEGION_E2E_KUBE_CONTEXT="kind-$kind_cluster" \
  -e LEGION_E2E_BROKER_URL="$kind_broker_url" -e LEGION_E2E_BROKER_TOKEN_FILE="$kind_broker_token_file" -e SSL_CERT_DIR="$kind_broker_ca_dir" \
  "${broker_driver_env[@]}" \
  -e LEGION_E2E_RACE="${LEGION_E2E_RACE:-}" \
  -e GOFLAGS="${GOFLAGS:-}" -e CGO_ENABLED=1 --entrypoint /bin/bash "$image" -c \
  'set -euo pipefail; root=$1; . "$root/scripts/e2e/lib/live-rig.sh"; live_rig_proof "first message issue pod" first-message-pod "^TestFirstMessageInIssuePod\$" "$FIRST_MESSAGE_POD_EVIDENCE_DIR" pass standin' \
  first-message-pod "$root" || driver_status=$?
rm -f -- "$work/driver.env"
[ "$driver_status" -eq 0 ] || exit "$driver_status"
kind_broker_registrations ||
  fail "the broker's log could not be read, so its registrations are not counted; its log is $evidence/fake-broker.log"
registrations=$kind_broker_registration_count
[ "${registrations:-0}" -gt 0 ] || fail "the broker wrote no registration of a pod's session; its log is $evidence/fake-broker.log"
note "the broker wrote $registrations registrations of pods' sessions"
