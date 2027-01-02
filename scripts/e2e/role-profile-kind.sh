#!/usr/bin/env bash
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
evidence=${ROLE_PROFILE_KIND_EVIDENCE_DIR:-$(mktemp -d /tmp/legion-e2e-role-profile-kind-evidence.XXXXXXXX)}
mkdir -p "$evidence"
# shellcheck source-path=SCRIPTDIR source=lib/transcript.sh
. "$root/scripts/e2e/lib/transcript.sh"
transcript_to "$evidence/transcript.log"
# shellcheck source-path=SCRIPTDIR source=lib/kind-sandbox.sh
. "$root/scripts/e2e/lib/kind-sandbox.sh"
# shellcheck source-path=SCRIPTDIR source=lib/kind-broker.sh
. "$root/scripts/e2e/lib/kind-broker.sh"
# shellcheck source-path=SCRIPTDIR source=lib/run-verdict.sh
. "$root/scripts/e2e/lib/run-verdict.sh"
# shellcheck source-path=SCRIPTDIR source=lib/go-tests-passed.sh
. "$root/scripts/e2e/lib/go-tests-passed.sh"
# shellcheck source-path=SCRIPTDIR source=lib/repository-head.sh
. "$root/scripts/e2e/lib/repository-head.sh"
# shellcheck source-path=SCRIPTDIR source=lib/nats-server.sh
. "$root/scripts/e2e/lib/nats-server.sh"

# shellcheck source-path=SCRIPTDIR source=lib/postgres-image.sh
. "$root/scripts/e2e/lib/postgres-image.sh"
nats_version=v2.15.4
test_name=TestEveryRoleSendsTheFirstRequestItsRoleProfileSelectsLive

cluster=legion-role-profile-$$
work=$(mktemp -d "/tmp/legion-e2e-role-profile.$$.XXXXXXXX")
pg=$cluster-pg
driver=$cluster-driver
check=setup
started=$SECONDS
check_started=$SECONDS

begin() { check=$1; check_started=$SECONDS; echo "== $check"; }
note() { echo "   $*"; }
pass() { echo "ok $check ($((SECONDS - check_started))s)"; }
fail() { echo "FAIL $check: $*" >&2; exit 1; }

cleanup() {
  local status=$? ended name
  trap '' INT TERM
  ended=$(run_status "$status")
  for name in "$driver" "$pg"; do
    if ! kind_sandbox_remove_container "$name" && run_passed "$status"; then
      check="the removal of container $name"
      status=1
    fi
  done
  kind_broker_logs "$evidence/fake-broker.log"
  if ! kind_sandbox_teardown "$ended" "$evidence" && run_passed "$status"; then
    check="the teardown of kind cluster $kind_cluster"
    status=1
  fi
  if ! rm -rf -- "$work" && run_passed "$status"; then
    check="the removal of the work directory $work"
    status=1
  fi
  run_verdict "$status" \
    "role profile kind e2e: PASS in $((SECONDS - started))s (evidence: $evidence)" \
    "role profile kind e2e: FAIL at $check after $((SECONDS - started))s (evidence: $evidence)"
}
trap cleanup EXIT

begin prerequisites
[ "$(uname -m)" = x86_64 ] || fail "the proof runs on amd64 (x86_64) only, since the gVisor release it installs and the binaries it builds are amd64; this host is $(uname -m)"
for tool in docker go git bun openssl jq kubectl curl zstd tar sha256sum sha512sum; do
  command -v "$tool" >/dev/null || fail "$tool is not on PATH"
done
if [ -n "${LEGION_E2E_KIND:-}" ]; then
  command -v "$kind_bin" >/dev/null || fail "LEGION_E2E_KIND names $kind_bin, which is not on PATH"
else
  kind_sandbox_install_kind "$work"
fi
note "kind $("$kind_bin" version)${kind_node_image:+, node image $kind_node_image}"
[[ $(tar --help 2>/dev/null) == *--zstd* ]] || fail "this tar has no --zstd; install GNU tar 1.31 or later"
head=$(git -C "$root" rev-parse HEAD) || fail "git rev-parse HEAD failed in $root"
image=${LEGION_E2E_IMAGE:-}
if [ -z "$image" ]; then
  kind_sandbox_worker_image "$head" >/dev/null ||
    fail "No worker image for $head. Run gh workflow run release.yaml --ref main -f source_commit=$head and wait for its test image publisher, or set LEGION_E2E_IMAGE to its image by digest."
  image=$kind_sandbox_image
fi
[[ $image == *@sha256:* ]] || fail "LEGION_E2E_IMAGE must name the worker image by digest (<image>@sha256:<64 hex>), got $image"
note "checkout $head; worker image $image"
pass

begin repository
repository=${LEGION_E2E_REPOSITORY:-octocat/Hello-World}
[[ $repository =~ ^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$ ]] || fail "LEGION_E2E_REPOSITORY is '$repository'; it names <owner>/<repo>"
repository_head "$repository"
note "the issues' repository $repository, default branch $default_branch at $review_head"
pass

begin build
(cd "$root" && bun install --frozen-lockfile) >"$evidence/bun-install.log" 2>&1 ||
  fail "bun install failed; see $evidence/bun-install.log"
mkdir -p "$work/bin" "$work/tmp"
CGO_ENABLED=0 go -C "$root/packages/daemon" test -c $("$root/packages/envoy/scripts/nats-server-stamp.sh") -tags e2e -o "$work/role-profile.test" ./internal/daemon ||
  fail "the driver did not build"
CGO_ENABLED=0 go -C "$root/packages/envoy" build -o "$work/bin/envoy-listener" ./cmd/listener ||
  fail "the Envoy listener did not build"
CGO_ENABLED=0 go -C "$root/packages/envoy" build $("$root/packages/envoy/scripts/nats-server-stamp.sh") -o "$work/bin/fixturebuckets" ./internal/testnats/cmd/fixturebuckets ||
  fail "fixturebuckets did not build"
CGO_ENABLED=0 build_nats_server "$root/packages/envoy" "$nats_version" "$work/bin/nats-server" ||
  fail "could not build nats-server $nats_version"
note "static driver, listener, fixturebuckets and nats-server $nats_version in $work"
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
docker run -d --name "$pg" --cpus 2 --memory 2g --shm-size 1g --network kind --tmpfs /var/lib/postgresql -e POSTGRES_PASSWORD=p "$postgres_image" >/dev/null
for _ in $(seq 1 60); do
  docker exec "$pg" pg_isready -h 127.0.0.1 -p 5432 -U postgres >/dev/null 2>&1 && break
  sleep 1
done
docker exec "$pg" pg_isready -h 127.0.0.1 -p 5432 -U postgres >/dev/null || fail "Postgres $pg did not accept TCP connections within 60s"
docker exec "$pg" psql -q -U postgres -c 'create database sessions' || fail "could not create the pods' session database in $pg"
pg_ip=$(docker inspect -f '{{(index .NetworkSettings.Networks "kind").IPAddress}}' "$pg")
[ -n "$pg_ip" ] || fail "docker names no address of $pg on the kind network"
note "Postgres $pg at $pg_ip on the kind network: the daemon's store by its name, the pods' session database by its address"
pass

begin proof
(umask 077 && printf 'LEGION_E2E_SESSION_DSN=postgres://postgres:p@%s:5432/sessions?sslmode=disable\nLEGION_TEST_PG_DSN=postgres://postgres:p@%s:5432/postgres?sslmode=disable\n' "$pg_ip" "$pg" >"$work/driver.env")
docker run --rm --name "$driver" --cpus 4 --memory 6g --network kind --user "$(id -u):$(id -g)" \
  -v "$work:$work" -v "$evidence:$evidence" -v "$root:$root:ro" -w "$work" -e HOME=/tmp -e TMPDIR="$work/tmp" \
  -e LEGION_E2E_ROLE_RUNTIME=kubernetes -e LEGION_E2E_REPO_ROOT="$root" -e LEGION_E2E_DAEMON_LOG="$evidence/daemon.log" \
  -e LEGION_E2E_KUBECONFIG="$work/kubeconfig-internal" -e LEGION_E2E_KUBE_CONTEXT="$kind_context" \
  -e LEGION_E2E_IMAGE="$image" --env-file "$work/driver.env" \
  -e LEGION_E2E_BROKER_URL="$kind_broker_url" -e LEGION_E2E_BROKER_TOKEN_FILE="$kind_broker_token_file" -e SSL_CERT_DIR="$kind_broker_ca_dir" \
  -e LEGION_E2E_NATS_BIN="$work/bin/nats-server" -e LEGION_E2E_LISTENER_BIN="$work/bin/envoy-listener" \
  -e LEGION_E2E_PREBUILT_ENVOY="$work/bin" \
  -e LEGION_E2E_REPOSITORY="$repository" -e LEGION_E2E_DEFAULT_BRANCH="$default_branch" -e LEGION_E2E_REVIEW_HEAD="$review_head" \
  "$kind_busybox" sh -c 'LEGION_E2E_HOST=$(ip -4 -o addr show eth0 | awk "{print \$4}" | cut -d/ -f1) exec "$0" -test.count=1 -test.timeout=300m -test.v -test.run "^$1\$"' \
  "$work/role-profile.test" "$test_name" 2>&1 | tee "$evidence/proof.log" ||
  fail "the driver failed; every FAIL line is in $evidence/proof.log, each request in $evidence/requests and each leg's daemon log in $evidence/legs"
missing=$(go_tests_passed "$evidence/proof.log" "$test_name") ||
  fail "the driver printed no --- PASS line for $missing: it skipped, or -test.run matched no test; its output is above"
pass

begin broker-registrations
kind_broker_registrations ||
  fail "the broker's log could not be read, so its registrations are not counted; its log is $evidence/fake-broker.log"
registrations=$kind_broker_registration_count
[ "${registrations:-0}" -gt 0 ] || fail "the broker wrote no registration of a pod's session; its log is $evidence/fake-broker.log"
note "the broker wrote $registrations registrations of pods' sessions"
pass
run_end
