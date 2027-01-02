#!/usr/bin/env bash
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
evidence=${CONTROLLER_SWEEP_EVIDENCE_DIR:-$(mktemp -d /tmp/legion-e2e-controller-sweep-evidence.XXXXXXXX)}
mkdir -p "$evidence"
# shellcheck source-path=SCRIPTDIR source=lib/transcript.sh
. "$root/scripts/e2e/lib/transcript.sh"
transcript_to "$evidence/transcript.log"
# shellcheck source-path=SCRIPTDIR source=lib/kind-sandbox.sh
. "$root/scripts/e2e/lib/kind-sandbox.sh"
# shellcheck source-path=SCRIPTDIR source=lib/run-verdict.sh
. "$root/scripts/e2e/lib/run-verdict.sh"
# shellcheck source-path=SCRIPTDIR source=lib/go-tests-passed.sh
. "$root/scripts/e2e/lib/go-tests-passed.sh"

# shellcheck source-path=SCRIPTDIR source=lib/postgres-image.sh
. "$root/scripts/e2e/lib/postgres-image.sh"

cluster=legion-controller-sweep-$$
work=$(mktemp -d "/tmp/legion-e2e-controller-sweep.$$.XXXXXXXX")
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
  if ! kind_sandbox_teardown "$ended" "$evidence" && run_passed "$status"; then
    check="the teardown of kind cluster $kind_cluster"
    status=1
  fi
  if ! rm -rf -- "$work" && run_passed "$status"; then
    check="the removal of the work directory $work"
    status=1
  fi
  run_verdict "$status" \
    "controller sweep kind e2e: PASS in $((SECONDS - started))s (evidence: $evidence)" \
    "controller sweep kind e2e: FAIL at $check after $((SECONDS - started))s (evidence: $evidence)"
}
trap cleanup EXIT

drive() {
  local name=TestTheControllerOrphanSweepLive missing
  docker exec "$pg" createdb -U postgres "sweep_$1" || fail "could not create the store of $3 in $pg"
  (umask 077 && printf 'LEGION_E2E_STORE_DSN=postgres://postgres:p@%s:5432/%s?sslmode=disable\n' "$pg" "sweep_$1" >"$work/driver.env")
  docker run --rm --name "$driver" --cpus 2 --memory 2g --network kind --user "$(id -u):$(id -g)" \
    -v "$work:$work" -e HOME=/tmp \
    -e LEGION_E2E_KUBECONFIG="$work/kubeconfig-internal" -e LEGION_E2E_KUBE_CONTEXT="$kind_context" \
    -e LEGION_E2E_IMAGE="$image" -e LEGION_E2E_WORK="$work" -e LEGION_E2E_EXPECT="$1" \
    --env-file "$work/driver.env" \
    mirror.gcr.io/library/busybox:1.37 sh -c 'LEGION_E2E_STREAM_HOST=$(ip -4 -o addr show eth0 | awk "{print \$4}" | cut -d/ -f1) exec "$0" -test.count=1 -test.timeout=30m -test.v -test.run "^$1\$"' "$2" "$name" 2>&1 |
    tee "$work/driver-$1.log" || fail "$3 failed"
  missing=$(go_tests_passed "$work/driver-$1.log" "$name") ||
    fail "$3 printed no --- PASS line for $missing: it skipped, or -test.run matched no test; its output is above"
}

left() {
  local objects
  objects=$(kind_k -n legion get sandboxes,persistentvolumeclaims -o name)
  [ -z "$objects" ] || fail "the legion namespace still holds $(tr '\n' ' ' <<<"$objects")"
  note "kubectl -n legion get sandboxes,persistentvolumeclaims: none"
}

begin prerequisites
[ "$(uname -m)" = x86_64 ] || fail "the proof runs on amd64 (x86_64) only, since the gVisor release it installs and the driver it builds are amd64; this host is $(uname -m)"
for tool in docker go jq kubectl curl zstd tar sha256sum sha512sum "$kind_bin"; do
  command -v "$tool" >/dev/null || fail "$tool is not on PATH"
done
[[ $(tar --help 2>/dev/null) == *--zstd* ]] || fail "this tar has no --zstd; install GNU tar 1.31 or later"
image=${LEGION_E2E_IMAGE:-}
[[ $image == *@sha256:* ]] || fail "LEGION_E2E_IMAGE must name the worker image by digest (<image>@sha256:<64 hex>)"
note "worker image $image"
pass

begin drivers
CGO_ENABLED=0 go -C "$root/packages/daemon" test -c $("$root/packages/envoy/scripts/nats-server-stamp.sh") -tags e2e -o "$work/controller-sweep.test" ./internal/daemon
mkdir "$work/reverted"
go -C "$root" work edit -json go.work >"$work/workspace.json"
jq -r '.Use[].DiskPath' "$work/workspace.json" >"$work/modules"
mapfile -t modules <"$work/modules"
tar -C "$root" --exclude=node_modules -cf - go.work go.work.sum "${modules[@]}" | tar -C "$work/reverted" -xf -
swept=$work/reverted/packages/daemon/internal/runtime/sandbox/sandbox.go
sed -i '/^func (r \*Runtime) controllerOwned(/a\	return false, nil // the negative control: the sweep before the fix reads no claim' "$swept"
[ "$(sed -n '/^func (r \*Runtime) controllerOwned(/{n;p;}' "$swept")" = $'\treturn false, nil // the negative control: the sweep before the fix reads no claim' ] ||
  fail "the scratch copy's sandbox.go has no controllerOwned to revert"
note "reverted: $(diff "$root/packages/daemon/internal/runtime/sandbox/sandbox.go" "$swept" | tr '\n' ' ')"
CGO_ENABLED=0 go -C "$work/reverted/packages/daemon" test -c $("$root/packages/envoy/scripts/nats-server-stamp.sh") -tags e2e -o "$work/controller-sweep-reverted.test" ./internal/daemon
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

begin store
docker run -d --name "$pg" --cpus 2 --memory 2g --shm-size 1g --network kind --tmpfs /var/lib/postgresql -e POSTGRES_PASSWORD=p "$postgres_image" -c pg_textsearch.compress_segments=off >/dev/null
for _ in $(seq 1 60); do
  docker exec "$pg" pg_isready -h 127.0.0.1 -p 5432 -U postgres >/dev/null 2>&1 && break
  sleep 1
done
docker exec "$pg" pg_isready -h 127.0.0.1 -p 5432 -U postgres >/dev/null || fail "Postgres $pg did not accept TCP connections within 60s"
note "Postgres $pg on the kind network: $(docker exec "$pg" postgres --version)"
pass

begin sweep
drive kept "$work/controller-sweep.test" "the driver"
left
pass

begin negative-control
drive deleted "$work/controller-sweep-reverted.test" "the negative control's driver"
left
pass
run_end
