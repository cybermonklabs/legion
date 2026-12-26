#!/usr/bin/env bash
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
# shellcheck source-path=SCRIPTDIR source=lib/kind-broker.sh
. "$root/scripts/e2e/lib/kind-broker.sh"

pg_image=ghcr.io/cybermonklabs/legion/ci@sha256:2358fcba361ed2233a5ed81b5fe4ca779ccb304120ce531a3bf51c0ed7e2bc11
test_name=TestTheGatewayClassMarkLive

cluster=legion-gateway-class-$$
work=$(mktemp -d "/tmp/legion-e2e-gateway-class.$$.XXXXXXXX")
pg=$cluster-pg
build_pid=
check=setup
started=$SECONDS
check_started=$SECONDS

begin() { check=$1; check_started=$SECONDS; echo "== $check"; }
note() { echo "   $*"; }
pass() { echo "ok $check ($((SECONDS - check_started))s)"; }
fail() { echo "FAIL $check: $*" >&2; exit 1; }

cleanup() {
  local status=$? ended
  ended=$(run_status "$status")
  [ -z "$build_pid" ] || kill "$build_pid" 2>/dev/null || true
  docker rm -f -v "$cluster-head" "$cluster-nats-head" "$pg" >/dev/null 2>&1 || true
  kind_broker_logs "$evidence/fake-broker.log"
  kind_sandbox_teardown "$ended" "$evidence"
  rm -rf "$work"
  run_verdict "$status" \
    "gateway class kind e2e: PASS in $((SECONDS - started))s (evidence: $evidence)" \
    "gateway class kind e2e: FAIL at $check after $((SECONDS - started))s (evidence: $evidence)"
}
trap cleanup EXIT

worker_image() {
  if [ -n "${LEGION_E2E_IMAGE:-}" ]; then
    echo "$LEGION_E2E_IMAGE"
    return
  fi
  local head
  head=$(git -C "$root" rev-parse HEAD)
  kind_sandbox_worker_image "$head" ||
    fail "No worker image for $head. Run release.yaml on a non-main ref at that commit, then wait for its test image publisher, or set LEGION_E2E_IMAGE to its image by digest."
}

build_driver() {
  CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go -C "$root/packages/daemon" test -c -trimpath -tags e2e -o "$work/driver-head.test" ./internal/daemon
  note "built $work/driver-head.test from $root"
}

drive() {
  local name=$1 namespace=$2 nats=$cluster-nats-$1 logs="" _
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
    -e LEGION_E2E_NATS_URL="nats://$nats:4222" -- \
    sh -c 'LEGION_E2E_STREAM_HOST=$(ip -4 -o addr show eth0 | awk "{print \$4}" | cut -d/ -f1) exec "$0" -test.count=1 -test.timeout=40m -test.v -test.run "^$1\$"' \
    "$work/driver-$name.test" "$test_name"
}

cluster_state() {
  {
    kind_k -n "$2" get pods,sandboxes,persistentvolumeclaims -o wide
    kind_k -n "$2" get sandboxes -o yaml
    kind_k -n "$2" get events --sort-by=.lastTimestamp
    kind_k -n "$2" logs --all-containers --prefix --tail=100 -l legion.dev/project
  } >"$evidence/cluster-$1.txt" 2>&1 || true
}

begin prerequisites
[ "$(uname -m)" = x86_64 ] || fail "the proof runs on amd64 (x86_64) only, since the gVisor release it installs and the driver it builds are amd64; this host is $(uname -m)"
for tool in docker go kubectl curl jq zstd tar sha256sum sha512sum; do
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
build_driver >"$evidence/build.log" 2>&1 &
build_pid=$!
note "building the checkout's driver in the background, while the cluster comes up: $evidence/build.log"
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

begin broker
kind_broker_start "$root" "$work" "$image"
pass

begin store
docker run -d --name "$pg" --cpus 2 --memory 2g --shm-size 1g --network kind --tmpfs /var/lib/postgresql -e POSTGRES_PASSWORD=p "$pg_image" -c max_connections=300 >/dev/null
for _ in $(seq 1 60); do
  docker exec "$pg" pg_isready -h 127.0.0.1 -p 5432 -U postgres >/dev/null 2>&1 && break
  sleep 1
done
docker exec "$pg" pg_isready -h 127.0.0.1 -p 5432 -U postgres >/dev/null || fail "Postgres $pg did not accept TCP connections within 60s"
docker exec "$pg" psql -q -U postgres -c "create database head" >/dev/null
note "Postgres $pg on the kind network: $(docker exec "$pg" postgres --version), a database for the driver"
pass

begin drivers-built
if ! wait "$build_pid"; then
  build_pid=
  cat "$evidence/build.log"
  fail "the driver did not build; the build's log is above and in $evidence/build.log"
fi
build_pid=
cat "$evidence/build.log"
pass

begin head
drive head legion 2>&1 | tee "$evidence/driver-head.log" ||
  fail "the checkout's driver failed: its output is above and in $evidence/driver-head.log"
missing=$(go_tests_passed "$evidence/driver-head.log" "$test_name") ||
  fail "the checkout's driver printed no --- PASS line for $missing: it skipped, or -test.run matched no test"
grep -F '   observe ' "$evidence/driver-head.log" >"$evidence/observed.txt" || true
cluster_state head legion
note "$(wc -l <"$evidence/observed.txt") observations in $evidence/observed.txt"
pass

begin broker-registrations
registrations=$(kind_broker_registrations)
[ "${registrations:-0}" -gt 0 ] || fail "the broker wrote no registration of a pod's session; its log is $evidence/fake-broker.log"
note "the broker wrote $registrations registrations of pods' sessions"
pass
run_end
