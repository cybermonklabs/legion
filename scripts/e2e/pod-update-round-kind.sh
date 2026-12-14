#!/usr/bin/env bash
# Run the real supervision update sweep against Agent Sandbox on one private kind cluster.
# The no-sweep control runs first, then the clean and unpushed-work cases at the checkout head.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
evidence=${POD_UPDATE_ROUND_EVIDENCE_DIR:-$(mktemp -d /tmp/legion-pod-update-round-evidence.XXXXXXXX)}
mkdir -p "$evidence"
evidence=$(cd "$evidence" && pwd)
# shellcheck source-path=SCRIPTDIR source=lib/transcript.sh
. "$root/scripts/e2e/lib/transcript.sh"
transcript_to "$evidence/transcript.log"
# shellcheck source-path=SCRIPTDIR source=lib/kind-sandbox.sh
. "$root/scripts/e2e/lib/kind-sandbox.sh"
# shellcheck source-path=SCRIPTDIR source=lib/go-tests-passed.sh
. "$root/scripts/e2e/lib/go-tests-passed.sh"
# shellcheck source-path=SCRIPTDIR source=lib/run-verdict.sh
. "$root/scripts/e2e/lib/run-verdict.sh"

work=$(mktemp -d /tmp/legion-pod-update-round.XXXXXXXX)
cluster=legion-pod-round-$$
pg=$cluster-pg
broker=$cluster-nats
driver=$cluster-driver
# .github/ci-images.yaml's pgvector-textsearch row, shared with the daemon's CI suite.
pg_image=ghcr.io/cybermonklabs/legion/ci@sha256:32a3bcd5aa2eb8c25d0fbe2cf9d65a5a1ed43f38da0e50c09a476d5ba2422037
check=setup
started=$SECONDS
check_started=$SECONDS

begin() { check=$1; check_started=$SECONDS; echo "== $check"; }
note() { echo "   $*"; }
pass() { echo "ok $check ($((SECONDS - check_started))s)"; }
fail() { echo "FAIL $check: $*" >&2; exit 1; }

cleanup() {
  local status=$?
  docker logs "$broker" >"$evidence/nats.log" 2>&1 || true
  docker logs "$pg" >"$evidence/postgres.log" 2>&1 || true
  docker rm -f -v "$driver" "$broker" "$pg" >/dev/null 2>&1 || true
  kind_sandbox_teardown "$(run_status "$status")" "$evidence"
  run_verdict "$status" \
    "pod update round kind e2e: PASS in $((SECONDS - started))s (evidence: $evidence; binaries: $work)" \
    "pod update round kind e2e: FAIL at $check after $((SECONDS - started))s (evidence: $evidence; binaries: $work)"
}
trap cleanup EXIT

drive() {
  local arm=$1 binary=$2
  mkdir -p "$evidence/$arm"
  # The driver's API and stream bind its container's address; pods can reach that address on
  # the kind network without depending on the host firewall. The only database is this run's.
  # shellcheck disable=SC2016 # the container shell expands its own interface address
  kind_sandbox_on_kind driver "$work" \
    -v "$evidence:$evidence" --env-file "$work/driver.env" \
    -e LEGION_E2E_KUBECONFIG="$work/kubeconfig-internal" -e LEGION_E2E_KUBE_CONTEXT="$kind_context" \
    -e LEGION_E2E_IMAGE="$image" -e LEGION_E2E_WORK="$evidence/$arm" -- \
    sh -c 'LEGION_E2E_STREAM_HOST=$(ip -4 -o addr show eth0 | awk "{print \$4}" | cut -d/ -f1) exec "$0" -test.count=1 -test.timeout=45m -test.v -test.run "^TestADriftedIssuePodsUpdateRoundLive$"' \
    "$binary"
}

begin prerequisites
[ "$(uname -m)" = x86_64 ] || fail "the kind proof requires an amd64 Linux host"
for tool in docker go git kubectl curl jq zstd tar python3 sha256sum sha512sum; do
  command -v "$tool" >/dev/null || fail "$tool is not on PATH"
done
if [ -n "${LEGION_E2E_KIND:-}" ]; then
  command -v "$kind_bin" >/dev/null || fail "$kind_bin is not executable"
else
  kind_sandbox_install_kind "$work"
fi
[[ $(tar --help 2>/dev/null) == *--zstd* ]] || fail "tar must support --zstd"
head=$(git -C "$root" rev-parse HEAD)
image=$(kind_sandbox_worker_image "$head") ||
  fail "no worker image sha-${head:0:12}; run e2e.yaml on the branch so head-worker-image publishes it"
note "checkout $head; worker $image"
pass

begin binaries
CGO_ENABLED=0 go -C "$root/packages/daemon" test -c -tags e2e -o "$work/head.test" ./internal/daemon
# A Go overlay changes only this scratch source. The real call is removed, not a test hook:
# all other orphan reconciliation, runtime observations and machine decisions still run.
python3 - "$root/packages/daemon/internal/daemon/daemon.go" "$work/no-sweep.go" "$work/no-sweep.json" <<'PY'
import json
import pathlib
import sys
source, changed, overlay = map(pathlib.Path, sys.argv[1:])
call = "\t\ts.reconcilePodUpdates(ctx, claims)\n"
text = source.read_text()
if text.count(call) != 1:
    raise SystemExit("UNKNOWN: expected exactly one update-sweep call to disable")
changed.write_text(text.replace(call, "\t\t// Negative control: the update-round sweep is disabled.\n"))
overlay.write_text(json.dumps({"Replace": {str(source): str(changed)}}))
PY
CGO_ENABLED=0 go -C "$root/packages/daemon" test -c -tags e2e -overlay "$work/no-sweep.json" -o "$work/no-sweep.test" ./internal/daemon
# Keep the broker at the version packages/envoy/go.mod pins, as lib/live-daemon-proof.sh does.
goroot=$(go env GOROOT)
CGO_ENABLED=0 GOBIN="$work/bin" GOROOT="$goroot" "$goroot/bin/go" install github.com/nats-io/nats-server/v2@v2.15.1
pass

begin cluster
kind_sandbox_create "$cluster" "$work"
kind_sandbox_install_agent_sandbox "$work"
kind_sandbox_install_gvisor "$work"
kind_sandbox_load_image "$image"
kind_sandbox_internal_kubeconfig "$work/kubeconfig-internal"
pass

begin services
docker run -d --init --name "$pg" --cpus 2 --memory 2g --network kind --tmpfs /var/lib/postgresql \
  -e POSTGRES_PASSWORD="${POD_ROUND_PG_PASSWORD:?set POD_ROUND_PG_PASSWORD to the throwaway Postgres password}" "$pg_image" >/dev/null
for _ in $(seq 1 60); do
  if docker exec "$pg" pg_isready -h 127.0.0.1 -U postgres >/dev/null 2>&1; then break; fi
  sleep 1
done
docker exec "$pg" pg_isready -h 127.0.0.1 -U postgres >/dev/null || fail "the run's Postgres did not become ready"
docker run -d --init --name "$broker" --cpus 1 --memory 256m --network kind \
  -v "$work:$work:ro" "$kind_busybox" "$work/bin/nats-server" -js -a 0.0.0.0 -p 4222 -sd /tmp/nats >/dev/null
pg_host=$(docker inspect -f '{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}' "$pg")
nats_host=$(docker inspect -f '{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}' "$broker")
[ -n "$pg_host" ] && [ -n "$nats_host" ] || fail "a service container has no address on the kind network"
# Addresses rather than Docker DNS names also resolve inside Kubernetes pods.
(umask 077 && printf 'LEGION_TEST_PG_DSN=postgres://postgres:%s@%s:5432/postgres?sslmode=disable\nLEGION_E2E_NATS_URL=nats://%s:4222\n' \
  "$POD_ROUND_PG_PASSWORD" "$pg_host" "$nats_host" >"$work/driver.env")
for _ in $(seq 1 60); do
  if docker logs "$broker" 2>&1 | grep -q 'Server is ready'; then break; fi
  sleep 1
done
docker logs "$broker" >"$evidence/nats-startup.log" 2>&1
grep -q 'Server is ready' "$evidence/nats-startup.log" || fail "the run's nats-server did not become ready"
pass

begin no-sweep-control
control_status=0
drive control "$work/no-sweep.test" >"$evidence/control-driver.log" 2>&1 || control_status=$?
cat "$evidence/control-driver.log"
[ "$control_status" -ne 0 ] || fail "the disabled-sweep control passed"
grep -q 'UNKNOWN: no round opened by the daemon.s own sweep' "$evidence/control-driver.log" ||
  fail "the disabled-sweep control failed before it reached the no-round assertion"
if go_tests_passed "$evidence/control-driver.log" TestADriftedIssuePodsUpdateRoundLive >/dev/null; then
  fail "the no-round control printed a passing test verdict"
fi
kind_k -n legion get sandboxes,pods,persistentvolumeclaims -o yaml >"$evidence/control-cluster.yaml"
# Only this cluster's namespace goes: the head must launch fresh pods, not inherit the control.
kind_k delete namespace legion --wait=true --timeout=180s
kind_k create namespace legion
pass

begin update-rounds
if drive head "$work/head.test" >"$evidence/head-driver.log" 2>&1; then
  cat "$evidence/head-driver.log"
else
  cat "$evidence/head-driver.log"
  fail "the real-sweep driver failed"
fi
missing=$(go_tests_passed "$evidence/head-driver.log" TestADriftedIssuePodsUpdateRoundLive) ||
  fail "UNKNOWN: no --- PASS line for $missing; a skip or unmatched test is not a pass"
for name in clean unpushed; do
  jq -e '.roles == 2 and .observed_uids == 2 and (.old_uid | length > 0) and (.new_uid | length > 0) and
    .old_uid != .new_uid and (.round_opened | startswith("0001-") | not)' \
    "$evidence/head/$name/result.json" >/dev/null || fail "$name has no opened round and changed pod UID evidence"
  [ -s "$evidence/head/$name/role-topics.jsonl" ] || fail "UNKNOWN: $name recorded no role-topic publish"
done
kind_k -n legion get sandboxes,pods,persistentvolumeclaims -o yaml >"$evidence/head-cluster.yaml"
pass
run_end
