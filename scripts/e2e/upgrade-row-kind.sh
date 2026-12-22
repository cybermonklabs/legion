#!/usr/bin/env bash
# shellcheck disable=SC2154 # lib/kind-sandbox.sh and lib/kind-broker.sh assign the kind_* variables
# The first replacement of a Claude Code worker pod across the upgrade, on a kind cluster of its
# own with Agent Sandbox v1.0.3 and gVisor: from the worker image every deployment on record runs
# (built at f050e034, whose bridge keeps no journal) onto the image of this checkout's head, through
# an update round that ends at its bound with a turn running. Three
# person's Sends meet the replacement (one whose turn the bound steps over, one taken just before
# the kill, one arriving during the stop grace), beside an anchor before and one after. The verdict:
# no Send is lost, none reaches the model twice, none comes back as a card, and the session resumes
# as the same session, each a gate. The driver is
# packages/daemon/internal/daemon/upgrade_row_kind_live_test.go (-tags e2e); its header says what
# each Send is and why the bound is where a Send can be in flight, and
# scripts/e2e/docs/upgrade-row-kind.md lists its steps and its evidence.
#
# Run on an amd64 Linux host with docker, go, git, bun, openssl, jq, kubectl, curl, zstd, GNU tar
# (with --zstd), awk, sha256sum, sha512sum and timeout, as `bash scripts/e2e/upgrade-row-kind.sh`.
# The images supply the real pinned Claude Code, its plugins, the bridge and the launcher of each
# side; the model is the driver's stand-in, so no secret or model service is used. The run's
# Dispatch, Envoy listener and NATS are this checkout's, in the driver's container on the kind
# network beside a private Postgres. The daemon is on dispatch_token_broker: it trades its own
# Dispatch token at the driver's broker, and its runtime.kubernetes.agent_secrets is
# lib/kind-broker.sh's fake broker, served over https in the cluster under a CA of the run's, where
# it registers each role's session for its pod and each role trades its pod's exchange identity for
# the token the run's Dispatch reads back there. The head's image is the one
# ghcr.io/cybermonklabs/legion-worker publishes for the checkout's commit (sha-<first 12 hex>),
# which e2e.yaml's head-worker-image job builds first.
#
# The outer guard sends TERM at 135 minutes and allows five more for termination; the driver's own
# bound is 100 minutes, and the hosted row's 150 adds ten for workflow setup and upload.
# UPGRADE_ROW_KIND_EVIDENCE_DIR names the kept evidence directory (default under TMPDIR), which
# holds the broker's log beside the driver's evidence. The cluster, the containers and the private
# work directory are deleted on exit.
set -euo pipefail

if [ "${1:-}" != --bounded-proof ]; then
  [ "$#" -eq 0 ] || { echo "usage: $0" >&2; exit 2; }
  exec timeout --foreground --kill-after=5m 135m bash "$0" --bounded-proof
fi
[ "$#" -eq 1 ] || exit 2

root=$(cd "$(dirname "$0")/../.." && pwd)
evidence=${UPGRADE_ROW_KIND_EVIDENCE_DIR:-$(mktemp -d "${TMPDIR:-/tmp}/legion-upgrade-row-kind-evidence.XXXXXXXX")}
mkdir -p "$evidence/images/deployed" "$evidence/images/head"
evidence=$(cd "$evidence" && pwd)
# shellcheck source-path=SCRIPTDIR source=lib/transcript.sh disable=SC1091 # followed under shellcheck -x
. "$root/scripts/e2e/lib/transcript.sh"
transcript_to "$evidence/transcript.log"
# shellcheck source-path=SCRIPTDIR source=lib/kind-sandbox.sh disable=SC1091 # followed under shellcheck -x
. "$root/scripts/e2e/lib/kind-sandbox.sh"
# shellcheck source-path=SCRIPTDIR source=lib/kind-broker.sh disable=SC1091 # followed under shellcheck -x
. "$root/scripts/e2e/lib/kind-broker.sh"
# shellcheck source-path=SCRIPTDIR source=lib/run-verdict.sh disable=SC1091 # followed under shellcheck -x
. "$root/scripts/e2e/lib/run-verdict.sh"
# shellcheck source-path=SCRIPTDIR source=lib/go-tests-passed.sh disable=SC1091 # followed under shellcheck -x
. "$root/scripts/e2e/lib/go-tests-passed.sh"

# The worker image every deployment on record runs: worker-image.yaml's build of
# f050e034025bbf29e0a20e24251e38f65dc922c7 (sha-f050e034025b), by its digest. The driver holds
# the same digest (rowKDeployedImage).
old_image=ghcr.io/cybermonklabs/legion-worker@sha256:65228db123a485da3cb12e49aa0be82a8e05ce81a63d540a6f591657568b0ba0
old_commit=f050e034025bbf29e0a20e24251e38f65dc922c7
# The store's image: pgvector with pg_textsearch preloaded (.github/ci-images.yaml's
# pgvector-textsearch row), since the run's Dispatch migrates that extension.
pg_image=ghcr.io/cybermonklabs/legion/ci@sha256:6f31c588b6e2967c443496f3f42d1dbdf62404963e0749e0bf52a12afc88b8c6
# The nats-server the driver starts: the version packages/envoy/go.mod pins.
nats_version=v2.15.1
test_name=TestUpgradeRowCaseKLive
cluster=legion-upgrade-row-k-$$
work=$(mktemp -d "${TMPDIR:-/tmp}/legion-upgrade-row-kind.XXXXXXXX")
pg=$cluster-pg
driver=$cluster-driver
check=setup
started=$SECONDS
check_started=$SECONDS
begin() { check=$1; check_started=$SECONDS; echo "== $check"; }
note() { echo "   $*"; }
pass() { echo "ok $check ($((SECONDS - check_started))s)"; }
fail() { echo "FAIL $check: $*" >&2; exit 1; }

# cleanup keeps, on a failure, the project's pods' metadata and status and the namespace's events,
# but no PodSpec, Sandbox spec or describe output, which can carry a launch's credentials, so the
# shared teardown is called without its failure dump.
cleanup() {
  local status=$?
  if ! run_passed "$status" && [ -n "$kind_cluster" ]; then
    kind_k -n legion get pods -o json | jq '[.items[] | {metadata: {name: .metadata.name, uid: .metadata.uid, creationTimestamp: .metadata.creationTimestamp, deletionTimestamp: .metadata.deletionTimestamp}, status}]' \
      >"$evidence/pods-at-failure.json" 2>"$evidence/pods-at-failure.error.txt" || true
    kind_k -n legion get sandboxes -o json | jq '[.items[] | {metadata: {name: .metadata.name, uid: .metadata.uid, annotations: .metadata.annotations}, status}]' \
      >"$evidence/sandboxes-at-failure.json" 2>"$evidence/sandboxes-at-failure.error.txt" || true
    kind_k -n legion get events -o json >"$evidence/events-at-failure.json" 2>"$evidence/events-at-failure.error.txt" || true
  fi
  docker rm -f -v "$driver" "$pg" >/dev/null 2>&1 || true
  kind_broker_logs "$evidence/fake-broker.log"
  kind_sandbox_teardown 0 "$evidence"
  rm -rf "$work"
  run_verdict "$status" \
    "upgrade row kind e2e (case K): PASS in $((SECONDS - started))s (evidence: $evidence)" \
    "upgrade row kind e2e (case K): FAIL at $check after $((SECONDS - started))s (evidence: $evidence)"
}
trap cleanup EXIT

begin prerequisites
[ "$(uname -m)" = x86_64 ] || fail "the run needs amd64 (x86_64): the deployed image, gVisor's release and the binaries it builds are amd64; this host is $(uname -m)"
for tool in docker go git bun openssl jq kubectl curl zstd tar awk sha256sum sha512sum timeout; do
  command -v "$tool" >/dev/null || fail "$tool is not on PATH"
done
[[ $(tar --help 2>/dev/null) == *--zstd* ]] || fail "this tar has no --zstd; install GNU tar 1.31 or later"
if [ -n "${LEGION_E2E_KIND:-}" ]; then
  command -v "$kind_bin" >/dev/null || fail "LEGION_E2E_KIND names $kind_bin, which is not on PATH"
else
  kind_sandbox_install_kind "$work"
fi
head=$(git -C "$root" rev-parse HEAD) || fail "git rev-parse HEAD failed in $root"
image=$(kind_sandbox_worker_image "$head") ||
  fail "no worker image of $head (ghcr.io/cybermonklabs/legion-worker:sha-${head:0:12}); e2e.yaml's head-worker-image job builds it before this script"
[[ $image =~ @sha256:[0-9a-f]{64}$ ]] || fail "the head's image is not named by digest: $image"
[ "$image" != "$old_image" ] || fail "the head's image is the deployed image, $image"
jq -n --arg head "$head" --arg deployed "$old_image" --arg deployedCommit "$old_commit" --arg current "$image" \
  --arg run "${GITHUB_RUN_ID:-}" --arg attempt "${GITHUB_RUN_ATTEMPT:-}" \
  '{head: $head, deployedImage: $deployed, deployedCommit: $deployedCommit, headImage: $current, runID: $run, runAttempt: $attempt, driverMinutes: 100, scriptMinutes: 140}' \
  >"$evidence/run.json"
note "kind $("$kind_bin" version)${kind_node_image:+, node image $kind_node_image}; checkout $head; deployed image $old_image; head image $image"
pass

begin inspect-images
for arm in deployed head; do
  ref=$image
  [ "$arm" != deployed ] || ref=$old_image
  dir=$evidence/images/$arm
  docker pull --quiet "$ref" >/dev/null || fail "docker could not pull $ref"
  docker image inspect --format '{{json .Config.Labels}}' "$ref" >"$dir/labels.json" || fail "read the labels of $ref"
  docker run --rm --entrypoint /opt/legion/bin/legion "$ref" version >"$dir/version.txt" || fail "read the version of $ref"
  docker run --rm --entrypoint /opt/legion/bin/legion "$ref" version --contracts >"$dir/contracts.txt" || fail "read the contracts of $ref"
  awk '$1 == "contract" && $2 ~ /^[0-9]+$/ { print $2; found = 1; exit } END { exit !found }' "$dir/contracts.txt" >"$dir/contract.txt" ||
    fail "the contracts of $ref name no contract"
  docker run --rm --entrypoint /bin/cat "$ref" /opt/legion/claude-code/package.json >"$dir/claude-code-package.json" || fail "read the Claude Code pin of $ref"
  docker run --rm --entrypoint /usr/bin/find "$ref" /opt/legion/claude-envoy -maxdepth 2 -name package.json -printf '%p\n' -exec /bin/cat {} \; \
    >"$dir/claude-envoy-packages.txt" || fail "read the claude-envoy packages of $ref"
  note "$arm: $ref, contract $(cat "$dir/contract.txt"), Claude Code $(jq -r '.dependencies["@anthropic-ai/claude-code"]' "$dir/claude-code-package.json"), $(head -1 "$dir/version.txt")"
done
[ "$(jq -r '.["org.opencontainers.image.revision"]' "$evidence/images/deployed/labels.json")" = "$old_commit" ] ||
  fail "the deployed image does not name $old_commit as its revision"
[[ $(cat "$evidence/images/head/version.txt") == *"$head"* ]] || fail "the head's image does not name the checkout $head"
pass

begin build
mkdir -p "$work/bin" "$work/tmp"
CGO_ENABLED=0 go -C "$root/packages/daemon" test -c -tags e2e -o "$work/upgrade-row-kind.test" ./internal/daemon || fail "the driver did not build"
CGO_ENABLED=0 go -C "$root/packages/envoy" build -o "$work/bin/envoy-listener" ./cmd/listener || fail "the Envoy listener did not build"
CGO_ENABLED=0 go -C "$root/packages/envoy" build -o "$work/bin/fixturebuckets" ./internal/testnats/cmd/fixturebuckets || fail "fixturebuckets did not build"
CGO_ENABLED=0 go -C "$root/packages/envoy" build -tags testhooks -ldflags "-X main.buildCommit=$head" -o "$work/bin/dispatch" ./cmd/dispatch || fail "Dispatch did not build"
# Dispatch's own identity at the listener, which the driver mints with it (rowKDispatchIdentity).
CGO_ENABLED=0 go -C "$root/packages/envoy" build -o "$work/bin/dev-oidc-issuer" ./cmd/dev-oidc-issuer || fail "dev-oidc-issuer did not build"
goroot=$(go env GOROOT) || fail "go env GOROOT failed"
CGO_ENABLED=0 GOBIN="$work/bin" GOROOT=$goroot "$goroot/bin/go" install "github.com/nats-io/nats-server/v2@$nats_version" ||
  fail "could not install nats-server $nats_version"
# The driver's container has no kubectl; it runs the host's to read the new pod's transcript file.
cp -- "$(command -v kubectl)" "$work/bin/kubectl"
docker run --rm -v "$work:$work" --user "$(id -u):$(id -g)" "$kind_busybox" "$work/bin/kubectl" version --client=true >/dev/null ||
  fail "the host's kubectl does not run in the driver's container"
note "static driver, listener, fixturebuckets, Dispatch, dev-oidc-issuer and nats-server $nats_version in $work/bin"
pass

begin cluster
kind_sandbox_create "$cluster" "$work"
kind_sandbox_install_agent_sandbox "$work"
kind_sandbox_install_gvisor "$work"
kind_sandbox_load_image "$old_image"
kind_sandbox_load_image "$image"
kind_sandbox_internal_kubeconfig "$work/kubeconfig-internal"
for arm in deployed head; do
  ref=$image
  [ "$arm" != deployed ] || ref=$old_image
  docker exec "$kind_node" crictl inspecti -o json "$ref" | jq '.status | {id, repoDigests}' >"$evidence/images/$arm/cri-identity.json" ||
    fail "read the node's identity of $ref"
done
pass

begin broker
kind_broker_start "$root" "$work" "$image"
pass

begin store
docker run -d --name "$pg" --cpus 2 --memory 2g --network kind --tmpfs /var/lib/postgresql -e POSTGRES_PASSWORD=p "$pg_image" \
  -c pg_textsearch.compress_segments=off >/dev/null
for _ in $(seq 1 60); do
  if docker exec "$pg" pg_isready -h 127.0.0.1 -p 5432 -U postgres >/dev/null 2>&1; then break; fi
  sleep 1
done
docker exec "$pg" pg_isready -h 127.0.0.1 -p 5432 -U postgres >/dev/null || fail "Postgres $pg did not accept TCP connections within 60s"
docker exec "$pg" psql -q -U postgres -c 'create database sessions' || fail "could not create the pods' session database in $pg"
pg_ip=$(docker inspect -f '{{(index .NetworkSettings.Networks "kind").IPAddress}}' "$pg")
[ -n "$pg_ip" ] || fail "docker names no address of $pg on the kind network"
# The pods reach the session database by its address; the driver reaches the daemon's store and
# Dispatch's database by the container's name.
(umask 077 && printf 'LEGION_E2E_SESSION_DSN=postgres://postgres:p@%s:5432/sessions?sslmode=disable\nLEGION_TEST_PG_DSN=postgres://postgres:p@%s:5432/postgres?sslmode=disable\n' "$pg_ip" "$pg" >"$work/driver.env")
note "Postgres $pg at $pg_ip on the kind network"
pass

begin driver
docker run --rm --name "$driver" --cpus 4 --memory 8g --network kind --user "$(id -u):$(id -g)" \
  -v "$work:$work" -v "$evidence:$evidence" -v "$root:$root:ro" -w "$work" -e HOME=/tmp -e TMPDIR="$work/tmp" \
  -e LEGION_E2E_CAPTURE_DIR="$evidence" -e LEGION_E2E_REPO_ROOT="$root" \
  -e LEGION_E2E_KUBECONFIG="$work/kubeconfig-internal" -e LEGION_E2E_KUBE_CONTEXT="$kind_context" \
  -e LEGION_E2E_IMAGE="$image" -e LEGION_E2E_OLD_IMAGE="$old_image" --env-file "$work/driver.env" \
  -e LEGION_E2E_BROKER_URL="$kind_broker_url" -e LEGION_E2E_BROKER_TOKEN_FILE="$kind_broker_token_file" -e SSL_CERT_DIR="$kind_broker_ca_dir" \
  -e LEGION_E2E_NATS_BIN="$work/bin/nats-server" -e LEGION_E2E_LISTENER_BIN="$work/bin/envoy-listener" -e LEGION_E2E_KUBECTL_BIN="$work/bin/kubectl" \
  -e LEGION_E2E_PREBUILT_ENVOY="$work/bin" -e UPGRADE_ROW_KIND_DISPATCH_BIN="$work/bin/dispatch" \
  -e LEGION_STALL_RESUME_MS=7200000 -e LEGION_STALL_REMINDER_MS=7200000 \
  "$kind_busybox" sh -c 'LEGION_E2E_HOST=$(ip -4 -o addr show eth0 | awk "{print \$4}" | cut -d/ -f1) exec "$0" -test.count=1 -test.timeout=100m -test.v -test.run "^$1\$"' \
  "$work/upgrade-row-kind.test" "$test_name" 2>&1 | tee "$evidence/proof.log" || fail "the driver failed; its steps and the per-Send table so far are in $evidence"
missing=$(go_tests_passed "$evidence/proof.log" "$test_name") || fail "no --- PASS line for $missing"
pass

begin table
[ -s "$evidence/table.md" ] || fail "the driver wrote no per-Send table"
cat "$evidence/table.md"
grep '^upgrade row: ' "$evidence/proof.log" || fail "the driver printed no verdict line"
pass

# The proof went through the broker: the daemon registered at least one role's session there.
begin broker-registrations
registrations=$(kind_broker_registrations)
[ "${registrations:-0}" -gt 0 ] || fail "the broker wrote no registration of a pod's session; its log is $evidence/fake-broker.log"
note "the broker wrote $registrations registrations of pods' sessions"
pass
run_end
