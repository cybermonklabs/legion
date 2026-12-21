#!/usr/bin/env bash
# Run first-message and released-architect goal-wake proofs in real kind issue pods.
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
# shellcheck source-path=SCRIPTDIR source=lib/run-verdict.sh
. "$root/scripts/e2e/lib/run-verdict.sh"
case "$#:${1:-}" in
  0: | 1:first-message | 1:released-goal-wake | 1:released-goal-wake-wrong-item) ;;
  *)
    echo 'usage: first-message-pod-kind.sh [first-message | released-goal-wake | released-goal-wake-wrong-item]' >&2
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
evidence=$(cd "$evidence" && pwd)
pg="first-message-pod-pg-$$"
cleanup() {
  local status=$?
  status=$(run_status "$status")
  if [ "$status" -ne 0 ] && [ -n "$kind_cluster" ]; then
    kind_k -n legion logs --all-containers --prefix --tail=-1 -l legion.dev/project \
      >"$evidence/pod-logs.txt" 2>&1 || echo "could not read all pod logs" >&2
  fi
  kind_broker_logs "$evidence/fake-broker.log"
  kind_sandbox_teardown "$status" "$evidence" || status=1
  if docker inspect "$pg" >/dev/null 2>&1; then
    if [ "$status" -ne 0 ]; then
      docker logs "$pg" >"$evidence/postgres.log" 2>&1 || echo "could not read PostgreSQL logs" >&2
    fi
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
# The entrypoint starts a socket-only server for initialization before the TCP server.
for _ in {1..90}; do
  if docker exec "$pg" pg_isready -h 127.0.0.1 -p 5432 -U postgres -d postgres >/dev/null 2>&1; then break; fi
  sleep 1
done
docker exec "$pg" pg_isready -h 127.0.0.1 -p 5432 -U postgres -d postgres ||
  fail "PostgreSQL did not accept TCP connections"
pg_max=$(docker exec -e PGPASSWORD=pw "$pg" psql -XAtq -v ON_ERROR_STOP=1 -h 127.0.0.1 -U postgres -d postgres -c 'SHOW max_connections')
[ "$pg_max" = 400 ] || { echo "PostgreSQL max_connections is $pg_max, want 400" >&2; exit 1; }
printf 'POSTGRES-MAX-CONNECTIONS %s\n' "$pg_max"
host=$(docker inspect -f '{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}' "$pg")
[ -n "$host" ] || { echo 'the isolated PostgreSQL container has no kind-network address' >&2; exit 1; }
registrations=0
run_case() {
  local name=$1 out=$2 prebuilt=${3:-} test_name control='' expect=pass count
  if [ "$name" = first-message ]; then
    test_name=TestFirstMessageInIssuePod
  else
    test_name=TestReleasedArchitectTakesItsGoalWakeInIssuePod
    if [ "$name" = released-goal-wake-wrong-item ]; then
      control=wrong-item
      expect=fail
    fi
  fi
  mkdir -p "$out"
  note "$name: evidence in $out"
  docker run --rm --name "$kind_cluster-driver" --network "container:$pg" --user "$(id -u):$(id -g)" \
    --cpus 4 --memory 8g -v "$root:$root" -v "$work:$work" -v "$evidence:$evidence" \
    "${git_mount[@]}" -v "$kubectl_bin:/usr/local/bin/kubectl:ro" -w "$root" \
    -e HOME="$work" -e TMPDIR="$work/tmp" \
    -e FIRST_MESSAGE_POD_EVIDENCE_DIR="$out" -e LEGION_OMP_PATH=/opt/omp/bin/omp \
    -e LEGION_TEST_PG_DSN='postgres://postgres:pw@127.0.0.1:5432/postgres?sslmode=disable' \
    -e LEGION_E2E_STREAM_HOST="$host" -e LEGION_E2E_IMAGE="$image" \
    -e LEGION_E2E_KUBECONFIG="$work/kubeconfig-internal" -e LEGION_E2E_KUBE_CONTEXT="$kind_context" \
    -e LEGION_E2E_BROKER_URL="$kind_broker_url" -e LEGION_E2E_BROKER_TOKEN_FILE="$kind_broker_token_file" -e SSL_CERT_DIR="$kind_broker_ca_dir" \
    -e LEGION_E2E_RACE="${LEGION_E2E_RACE:-}" \
    -e LEGION_E2E_RELEASED_GOAL_WAKE_CONTROL="$control" \
    -e GOFLAGS="${GOFLAGS:-}" -e CGO_ENABLED=1 --entrypoint /bin/bash "$image" -c '
      set -euo pipefail
      root=$1 name=$2 test_name=$3 expect=$4 prebuilt=$5
      . "$root/scripts/e2e/lib/live-rig.sh"
      if [ -n "$prebuilt" ] && [ "$name" != first-message ]; then
        export LIVE_RIG_PREBUILT="$prebuilt" LEGION_E2E_NATS_BIN="$prebuilt/nats-server"
      fi
      live_rig_proof "$name rig" "$name" "^$test_name\$" "$FIRST_MESSAGE_POD_EVIDENCE_DIR" "$expect" standin
      if [ -n "$prebuilt" ] && [ "$name" = first-message ]; then
        # Keep the builds before the rig removes its work directory at exit.
        ln "$driver" "$prebuilt/driver"
        ln "$work/envoy-listener" "$work/bin/nats-server" "$prebuilt/"
        cp "$evidence/grants.json" "$prebuilt/grants.json"
      fi
    ' first-message-pod "$root" "$name" "$test_name" "$expect" "$prebuilt"
  if [ "$expect" = fail ]; then
    grep -qxF FAIL "$out/proof.log" &&
      grep -qE -- "^--- FAIL: $test_name \(" "$out/proof.log" &&
      grep -qE '^[[:blank:]]+released_goal_wake_kind_live_test\.go:[[:digit:]]+: wrong goal wake reached the continued session: item ' "$out/proof.log" ||
      fail "$name did not fail at the wrong goal wake assertion; see $out/proof.log"
    note "$name: expected assertion failed (wrong goal wake reached the continued session)"
  fi
  count=$(kind_broker_registrations)
  [ "${count:-0}" -gt "$registrations" ] ||
    fail "$name: the broker wrote no new pod session registration; see $evidence/fake-broker.log"
  note "$name: the broker wrote $((count - registrations)) pod session registrations"
  registrations=$count
}

clear_case_pods() {
  # The next case gets the node's resources, not pods and volumes left by the previous daemon.
  kind_k -n legion delete sandboxes --all --cascade=foreground --timeout=300s
  kind_k -n legion delete pods,pvc --all --timeout=300s
}

if [ "$#" -eq 0 ]; then
  mkdir "$work/rig-build"
  run_case first-message "$evidence/first-message" "$work/rig-build"
  clear_case_pods
  run_case released-goal-wake-wrong-item "$evidence/released-goal-wake-wrong-item" "$work/rig-build"
  clear_case_pods
  run_case released-goal-wake "$evidence/released-goal-wake" "$work/rig-build"
else
  run_case "$1" "$evidence"
  # The standalone control itself is a failing witness.
  if [ "$1" = released-goal-wake-wrong-item ]; then
    exit 1
  fi
fi
run_end
