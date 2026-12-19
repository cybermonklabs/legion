#!/usr/bin/env bash
# Real daemon launches, kind-issued identities, cipherd, Dispatch and real role clients.
# The default run includes all five configurations, the base comparison and all four controls.
# Run only on an amd64 Linux Docker host, never in a Legion issue pod.
set +x
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
scratch=${TMPDIR:-${RUNNER_TEMP:-}}
[[ $scratch == /* && $scratch != /tmp && $scratch != /tmp/* ]] || {
  echo 'TMPDIR or RUNNER_TEMP must name an absolute scratch directory outside /tmp' >&2
  exit 2
}
export TMPDIR=$scratch
work=$(mktemp -d "$TMPDIR/controller-exchange.XXXXXXXX")
evidence=${CONTROLLER_EXCHANGE_EVIDENCE_DIR:-$(mktemp -d "$TMPDIR/controller-exchange-evidence.XXXXXXXX")}
mkdir -p "$evidence" "$work/bin" "$work/tmp" "$work/home" "$work/cache" "$work/source"
# shellcheck source-path=SCRIPTDIR source=lib/host-tools.sh
. "$root/scripts/e2e/lib/host-tools.sh"
# The run's comparison and control readers run python3 under the HOME below, so it goes first on
# PATH by its own path, read while HOME is still the caller's (lib/host-tools.sh).
host_bin=$(host_tools "$work/host-bin" python3) || exit 2
PATH=$host_bin:$PATH
export HOME="$work/home" XDG_CACHE_HOME="$work/cache" GOCACHE="$work/cache/go-build" GOMODCACHE="$work/cache/go-mod" GOPATH="$work/go"
# -modcacherw leaves the module cache deletable, so the cleanup's rm -rf of $work succeeds.
export GOGC=20 GOMAXPROCS=2 GOFLAGS='-p=1 -modcacherw'
# shellcheck source-path=SCRIPTDIR source=lib/transcript.sh
. "$root/scripts/e2e/lib/transcript.sh"
transcript_to "$evidence/transcript.log"
# shellcheck source-path=SCRIPTDIR source=lib/kind-sandbox.sh
. "$root/scripts/e2e/lib/kind-sandbox.sh"
# shellcheck source-path=SCRIPTDIR source=lib/run-verdict.sh
. "$root/scripts/e2e/lib/run-verdict.sh"
# shellcheck source-path=SCRIPTDIR source=lib/go-tests-passed.sh
. "$root/scripts/e2e/lib/go-tests-passed.sh"
# shellcheck source-path=SCRIPTDIR source=lib/nats-server.sh
. "$root/scripts/e2e/lib/nats-server.sh"
# shellcheck source-path=SCRIPTDIR source=lib/merge-base.sh
. "$root/scripts/e2e/lib/merge-base.sh"

check=prerequisites
started=$SECONDS
cluster=legion-controller-exchange-$$
pg=$cluster-postgres
driver=$cluster-driver
test_name=TestControllerOnlyExchangeLive
base=${CONTROLLER_EXCHANGE_BASE:-9e78cb990a2efe948a5a6f99921e11fcb0d1f243}
# The store's image: the pinned Postgres the repository's CI tests against, with pg_textsearch
# preloaded, since Dispatch's migrations create that extension.
pg_image=ghcr.io/cybermonklabs/legion/ci@sha256:6f31c588b6e2967c443496f3f42d1dbdf62404963e0749e0bf52a12afc88b8c6
source=$work/source
begin() { check=$1; echo "== $check"; }
note() { echo "   $*"; }
fail() { echo "FAIL $check: $*" >&2; exit 1; }
cleanup() {
  local status=$?
  docker rm -f -v "$driver" "$pg" >/dev/null 2>&1 || true
  # Generic failure teardown retains full pod specs and logs. This proof saves only selected
  # identity/projection fields below, since a launch spec can contain credentials.
  kind_sandbox_teardown 0 "$evidence"
  rm -rf "$work"
  run_verdict "$status" \
    "controller exchange: PASS in $((SECONDS - started))s (evidence: $evidence)" \
    "controller exchange: FAIL at $check after $((SECONDS - started))s (evidence: $evidence)"
}
trap cleanup EXIT

[ "$(uname -m)" = x86_64 ] || fail 'the proof requires amd64 Linux'
[ "$(uname -s)" = Linux ] || fail 'the proof requires Linux'
for tool in docker go git jq kubectl curl zstd tar sha256sum sha512sum patch python3; do
  command -v "$tool" >/dev/null || fail "$tool is not on PATH"
done
[[ $(tar --help) == *--zstd* ]] || fail 'GNU tar with --zstd is required'
if [ -n "${LEGION_E2E_KIND:-}" ]; then
  command -v "$kind_bin" >/dev/null || fail 'LEGION_E2E_KIND is not executable'
else
  kind_sandbox_install_kind "$work"
fi
head=$(git -C "$root" rev-parse HEAD)
image=${LEGION_E2E_IMAGE:-}
if [ -z "$image" ]; then
  image=$(kind_sandbox_worker_image "$head") || fail "no worker image exists for $head; the head-worker-image CI dependency must publish it"
fi
[[ $image == *@sha256:* ]] || fail 'LEGION_E2E_IMAGE must name an image by digest'
note "head $head; base $base; worker image $image"

begin source
# A private build input holds all generated/install/cache state; the caller's checkout stays put.
tar -C "$root" --exclude=.git --exclude=node_modules --exclude=.codegraph -cf - . | tar -C "$source" -xf -
# A fetch with a depth only into a shallow checkout: one into a developer's whole clone would make
# it, and every worktree that shares it, shallow.
fetch_base_commit "$root" "$base" || fail "could not fetch $base from origin"
mkdir "$work/base"
git -C "$root" archive "$base" | tar -C "$work/base" -xf -
# The base binary runs this checkout's driver and its GitHub stand-in, which answers the
# controller's role-file and skill reads from the run's origin.
for proof in controller_exchange_live_test.go automatic_upgrade_world_live_test.go; do
  cp "$source/packages/daemon/internal/daemon/$proof" "$work/base/packages/daemon/internal/daemon/$proof"
done

begin build-services
CGO_ENABLED=0 go -C "$source/packages/envoy" build -o "$work/bin/cipherd" ./cmd/cipherd
CGO_ENABLED=0 go -C "$source/packages/envoy" build -o "$work/bin/dispatch" ./cmd/dispatch
CGO_ENABLED=0 go -C "$source/packages/envoy" build -o "$work/bin/listener" ./cmd/listener
CGO_ENABLED=0 go -C "$source/packages/envoy" build -o "$work/bin/fixturebuckets" ./internal/testnats/cmd/fixturebuckets
CGO_ENABLED=0 build_nats_server "$source/packages/envoy" v2.15.4 "$work/bin/nats-server"

build_driver() {
  CGO_ENABLED=0 go -C "$1/packages/daemon" test -c -tags e2e -o "$2" ./internal/daemon
}
begin build-drivers
build_driver "$source" "$work/head.test"
build_driver "$work/base" "$work/base.test"

begin cluster
kind_sandbox_create "$cluster" "$work"
kind_sandbox_install_agent_sandbox "$work"
kind_sandbox_install_gvisor "$work"
kind_sandbox_load_image "$image"
kind_sandbox_load_image "$kind_busybox"
kind_sandbox_internal_kubeconfig "$work/kubeconfig-internal"
# The broker reads the issuer's discovery document and key set with no credential, and Kubernetes
# serves both only to ServiceAccounts until this binding publishes them, as it documents for an
# issuer whose tokens another party verifies.
kind_k create clusterrolebinding controller-exchange-issuer-discovery \
  --clusterrole=system:service-account-issuer-discovery --group=system:unauthenticated >/dev/null
docker cp "$work/bin/cipherd" "$kind_node:/controller-exchange-cipherd"
node_ip=$(docker inspect -f '{{(index .NetworkSettings.Networks "kind").IPAddress}}' "$kind_node")
[ -n "$node_ip" ] || fail 'kind has no node address'

begin postgres
docker run -d --name "$pg" --cpus 2 --memory 2g --network kind --tmpfs /var/lib/postgresql -e POSTGRES_PASSWORD=p "$pg_image" -c pg_textsearch.compress_segments=off >/dev/null
for _ in $(seq 1 60); do
  if docker exec "$pg" pg_isready -h 127.0.0.1 -U postgres >/dev/null 2>&1; then break; fi
  sleep 1
done
docker exec "$pg" pg_isready -h 127.0.0.1 -U postgres >/dev/null || fail 'the private PostgreSQL did not become ready'
docker exec "$pg" psql -q -U postgres -c 'create database sessions'
pg_ip=$(docker inspect -f '{{(index .NetworkSettings.Networks "kind").IPAddress}}' "$pg")
[ -n "$pg_ip" ] || fail 'PostgreSQL has no kind-network address'

snapshot() {
  kind_k -n legion get pods -o json | jq '{pods: [.items[] | {name: .metadata.name, uid: .metadata.uid,
    service_account: .spec.serviceAccountName, projected_tokens: [.spec.volumes[]? | .name as $volume |
    .projected.sources[]?.serviceAccountToken? | select(. != null) | {volume: $volume, audience, path, expirationSeconds}]}]}' >"$1/pods.json" || true
}

# The broker pod's spec names its database through a Secret reference alone, so its description
# holds no credential.
broker_evidence() {
  kind_k -n legion logs controller-exchange-broker >"$1/broker.log" 2>&1 || true
  kind_k -n legion describe pod controller-exchange-broker >"$1/broker-describe.txt" 2>&1 || true
}

# Every arm gets a new namespace and broker database. Only configuration 4 -> 5 keeps the
# daemon's store, sessions and pods, inside one unchanged driver invocation.
drive() {
  local arm=$1 binary=$2 tree=$3 status=0 missing
  mkdir -p "$evidence/$arm" "$work/driver-$arm-home"
  docker exec "$pg" psql -q -U postgres -c "create database broker_$arm"
  (umask 077 && printf 'LEGION_TEST_PG_DSN=postgres://postgres:p@%s:5432/postgres?sslmode=disable\nLEGION_E2E_SESSION_DSN=postgres://postgres:p@%s:5432/sessions?sslmode=disable\nCONTROLLER_EXCHANGE_BROKER_DSN=postgres://postgres:p@%s:5432/broker_%s?sslmode=disable\n' "$pg_ip" "$pg_ip" "$pg_ip" "$arm" >"$work/driver.env")
  # The worker image has no ip(8); Docker writes the container's kind-network address under its
  # hostname in /etc/hosts, so the driver reads its own address from there.
  docker run --rm --name "$driver" --cpus 2 --memory 6g --network kind --user "$(id -u):$(id -g)" \
    -v "$work:$work" -v "$evidence:$evidence" -v "$tree:$tree:ro" -w "$tree/packages/daemon/internal/daemon" \
    --env-file "$work/driver.env" -e HOME="$work/driver-$arm-home" -e TMPDIR="$work/tmp" \
    -e LEGION_E2E_KUBECONFIG="$work/kubeconfig-internal" -e LEGION_E2E_KUBE_CONTEXT="$kind_context" \
    -e LEGION_E2E_IMAGE="$image" -e LEGION_E2E_REPO_ROOT="$tree" -e LEGION_E2E_CHECKOUT_ROOT="$tree" \
    -e LEGION_E2E_NATS_BIN="$work/bin/nats-server" -e LEGION_E2E_LISTENER_BIN="$work/bin/listener" \
    -e LEGION_E2E_FIXTURE_BUCKETS_BIN="$work/bin/fixturebuckets" \
    -e CONTROLLER_EXCHANGE_DISPATCH_BIN="$work/bin/dispatch" -e CONTROLLER_EXCHANGE_FIXTURE_IMAGE="$kind_busybox" \
    -e CONTROLLER_EXCHANGE_NODE_IP="$node_ip" -e CONTROLLER_EXCHANGE_EVIDENCE_DIR="$evidence/$arm" \
    -e CONTROLLER_EXCHANGE_ARM="$arm" --entrypoint /bin/sh "$image" \
    -c 'export LEGION_E2E_HOST=$(awk -v h="$(cat /etc/hostname)" "\$2 == h {print \$1; exit}" /etc/hosts); exec "$0" -test.v -test.count=1 -test.timeout=90m -test.run "^TestControllerOnlyExchangeLive$"' \
    "$binary" 2>&1 | tee "$evidence/$arm/proof.log" || status=$?
  snapshot "$evidence/$arm"
  broker_evidence "$evidence/$arm"
  if [ "$status" -eq 0 ]; then
    missing=$(go_tests_passed "$evidence/$arm/proof.log" "$test_name") || fail "$arm omitted its real PASS line ($missing)"
  fi
  kind_k delete namespace legion --wait=true --timeout=180s >/dev/null
  kind_k create namespace legion >/dev/null
  return "$status"
}

begin base-configuration-2
drive base "$work/base.test" "$work/base" || fail 'base configuration 2 failed'
begin five-configurations
drive head "$work/head.test" "$source" || fail 'the five-configuration proof failed'
begin base-comparison
python3 "$source/scripts/e2e/testdata/controller-exchange/compare.py" "$evidence/base/observations.json" "$evidence/head/observations.json"

for control in all-pods controller-shared no-account-accepted daemon-broker; do
  begin "control-$control"
  fixture="$source/scripts/e2e/testdata/controller-exchange-$control.patch"
  patch --batch --fuzz=0 -p1 -d "$source" <"$fixture" || fail 'the control patch did not apply exactly'
  build_driver "$source" "$work/control.test" || fail 'a compile failure is not a behavior control'
  patch --batch --fuzz=0 -R -p1 -d "$source" <"$fixture" || fail 'the private source did not restore exactly'
  case "$control" in
    all-pods) expected=projection-selection ;;
    controller-shared) expected=controller-own-session ;;
    no-account-accepted) expected=load-refusal-controller_service_account ;;
    daemon-broker) expected=daemon-identity-preserved ;;
  esac
  arm=${control//-/_}
  if drive "$arm" "$work/control.test" "$source"; then
    fail 'the behavior mutation passed the unchanged proof'
  fi
  python3 "$source/scripts/e2e/testdata/controller-exchange/control.py" "$evidence/$arm/proof.log" "$expected"
  note "$control failed at its required behavior assertion: $expected"
done
run_end
