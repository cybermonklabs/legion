#!/usr/bin/env bash
# The no-plugin-install control on a throwaway kind cluster: a claim whose launch installs no
# plugin, a Claude Code role in an issue pod whose plugin is the pod image's own claude-envoy, is
# served on the older contract it registers with and is never relaunched for its plugin, by the
# daemon of the checkout's head. A refresh that waits for a role's background work changes nothing
# for such a claim, and this is the control that says so on a real pod.
#
# The daemon is the whole daemon at the head, booted by its driver
# (internal/daemon/stale_plugin_no_install_kind_live_test.go, -tags e2e) under runtime: kubernetes
# with the Agent Sandbox runtime on this cluster, as the kind proofs build theirs. One Claude Code
# implementer runs in an issue pod of an OLDER worker image, so the claude-envoy that registers it
# declares an older contract than the head's daemon speaks. That image is the newest first-parent
# ancestor of the head's merge base with origin/main whose
# ghcr.io/cybermonklabs/legion-worker:sha-<12 hex> the registry holds (main's commits do not all
# publish one), read with an anonymous pull token. Each side's contract is read from its commit's
# tree: api.LastNumberedContract as contracts.go declares it plus the count of contract entry
# files under packages/daemon/internal/api, which is api.DaemonAPIVersion of a build of that
# tree. The preflight fails where the two are one, and the driver fails where the head's is not
# the contract it speaks itself. The chosen commit, its image by digest, the head's and both
# contracts go to images.txt in the evidence directory.
#
# The driver boots the daemon twice on one store. The first boot is configured with the older
# image and launches the implementer; the second is configured with the head's own image, which is
# a deployment's upgrade, and keeps that pod. Its checks, each printed by the driver as
# `check <name>: pass <detail>` or `check <name>: fail <detail>`, the first failure ending the run:
#   no-install-register     the worker's one registration answered 200, the daemon's own line for
#                           it naming the older contract;
#   no-install-served       each of its ready and activity calls answered 204, its report stored;
#   no-install-no-relaunch  across the second boot and two orphan sweeps, read by the Sandbox
#                           runtime's image-drift warning for the worker's pod, the claim keeps
#                           its generation and its process and registers nothing more;
#   no-install-not-counted  the state's claimsToRefresh reads 0 with that stale claim the project's
#                           one.
# The sweeps are read by the drift warning because the stale-plugin pass writes its own line only
# where it posts a claim, and it never posts one whose launch installs no plugin.
# This script's own steps print `== <name>`, what they observed and `ok <name> (<s>s)`; the first
# that fails ends the run non-zero, naming it, and the verdict names the first of the four checks
# the driver printed no pass line for.
#
# Run it from a checkout on an amd64 (x86_64) Linux host whose HEAD is pushed to
# cybermonklabs/legion, as
#   bash scripts/e2e/stale-plugin-no-install-kind.sh
# with docker, go, git, kubectl, curl, jq, zstd and a tar that supports --zstd. It installs kind
# v0.33.0 by sha256 and makes the cluster on that release's node image (lib/kind-sandbox.sh's
# kind_sandbox_install_kind), unless LEGION_E2E_KIND names a kind binary. The head's image is
# LEGION_E2E_IMAGE, by digest, or, where it is unset, the digest of
# ghcr.io/cybermonklabs/legion-worker:sha-<the first 12 hex of HEAD>, which e2e.yaml's
# head-worker-image job builds before the proof starts. .github/e2e-scripts.json marks it
# dispatch_only for shared-clone-kind.sh's reason: `gh workflow run e2e.yaml --ref <branch> -f
# script=stale-plugin-no-install-kind`. It fetches main's history and the head's, without blobs,
# for the merge base and the contracts. The cluster, the Postgres and the NATS server are the
# run's own; every kubectl call names the cluster's kubeconfig and context, so the caller's
# kubeconfig is never read. Each is deleted on any exit; STALE_PLUGIN_NO_INSTALL_EVIDENCE_DIR
# (default a fresh /tmp directory, kept and printed) keeps the transcript, images.txt, the driver's
# output, the daemon's log, both legion.yaml files, and the worker's pod and its roles container's
# log.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
evidence=${STALE_PLUGIN_NO_INSTALL_EVIDENCE_DIR:-$(mktemp -d /tmp/legion-e2e-stale-plugin-no-install-evidence.XXXXXXXX)}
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
# shellcheck source-path=SCRIPTDIR source=lib/nats-image.sh
. "$root/scripts/e2e/lib/nats-image.sh"

# The store's image: the pinned Postgres the repository's CI tests against, as
# controller-sweep-kind.sh runs it.
pg_image=ghcr.io/cybermonklabs/legion/ci@sha256:32a3bcd5aa2eb8c25d0fbe2cf9d65a5a1ed43f38da0e50c09a476d5ba2422037
# The driver's test, and the four checks it prints, in the order it runs them.
test_name=TestStalePluginNoInstallKindLive
checks=(no-install-register no-install-served no-install-no-relaunch no-install-not-counted)
# How many first-parent ancestors of the merge base are asked for an image, the merge base first.
candidates=30

cluster=legion-stale-no-install-$$
work=$(mktemp -d "/tmp/legion-e2e-stale-no-install.$$.XXXXXXXX")
pg=$cluster-pg
nats=$cluster-nats
check=setup
started=$SECONDS
check_started=$SECONDS

begin() { check=$1; check_started=$SECONDS; echo "== $check"; }
note() { echo "   $*"; }
pass() { echo "ok $check ($((SECONDS - check_started))s)"; }
fail() { echo "FAIL $check: $*" >&2; exit 1; }

# cleanup tears the run down and prints its last line through lib/run-verdict.sh: PASS only for a
# run that reached run_end, the script's last statement.
cleanup() {
  local status=$? ended
  ended=$(run_status "$status")
  docker rm -f -v "$cluster-driver" "$pg" "$nats" >/dev/null 2>&1 || true
  kind_sandbox_teardown "$ended" "$evidence"
  rm -rf "$work"
  run_verdict "$status" \
    "stale plugin no-install kind e2e: PASS in $((SECONDS - started))s (evidence: $evidence)" \
    "stale plugin no-install kind e2e: FAIL at $check after $((SECONDS - started))s (evidence: $evidence)"
}
trap cleanup EXIT

# head_image is the image the second boot configures: LEGION_E2E_IMAGE, or the worker image of the
# checkout's own commit (lib/kind-sandbox.sh's kind_sandbox_worker_image).
head_image() {
  if [ -n "${LEGION_E2E_IMAGE:-}" ]; then
    echo "$LEGION_E2E_IMAGE"
    return
  fi
  kind_sandbox_worker_image "$head" ||
    fail "ghcr.io/cybermonklabs/legion-worker has no sha-${head:0:12}; set LEGION_E2E_IMAGE to the worker image of $head, by digest, or run worker-image.yaml on it"
}

# contract_of REV prints the daemon API contract REV's tree speaks: api.LastNumberedContract as
# its contracts.go declares it, plus the number of contract entry files the tree holds
# (scripts/daemon-contract-order.sh's pattern), which is what api.DaemonAPIVersion adds to it in
# any build of that tree, stamped or not. It returns 1, printing nothing, where the tree declares
# no such constant: a tree from before the entry files.
contract_of() {
  local last entries
  last=$(git -C "$root" show "$1:packages/daemon/internal/api/contracts.go" |
    sed -n 's/^const LastNumberedContract = \([0-9][0-9]*\)$/\1/p') || return 1
  [[ $last =~ ^[0-9]+$ ]] || return 1
  entries=$(git -C "$root" ls-tree --name-only "$1" packages/daemon/internal/api/ |
    grep -cE '^packages/daemon/internal/api/contract_[0-9]{14}_[a-z0-9]+(-[a-z0-9]+)*[.]go$') || true
  echo $((last + entries))
}

# address_of CONTAINER prints CONTAINER's address on the kind network, which pods reach.
address_of() {
  docker inspect -f '{{(index .NetworkSettings.Networks "kind").IPAddress}}' "$1"
}

begin prerequisites
[ "$(uname -m)" = x86_64 ] || fail "the control runs on amd64 (x86_64) only, since the gVisor release it installs and the driver it builds are amd64; this host is $(uname -m)"
for tool in docker go git kubectl curl jq zstd tar sha256sum sha512sum; do
  command -v "$tool" >/dev/null || fail "$tool is not on PATH"
done
if [ -n "${LEGION_E2E_KIND:-}" ]; then
  command -v "$kind_bin" >/dev/null || fail "LEGION_E2E_KIND names $kind_bin, which is not on PATH"
else
  kind_sandbox_install_kind "$work"
fi
note "kind $("$kind_bin" version)${kind_node_image:+, node image $kind_node_image}"
[[ $(tar --help 2>/dev/null) == *--zstd* ]] || fail "this tar has no --zstd; install GNU tar 1.31 or later"
pass

begin images
head=$(git -C "$root" rev-parse HEAD)
# The head's history and main's, without blobs, as worker-image.yaml fetches them for
# scripts/daemon-contract-order.sh: a checkout one commit deep has neither the merge base nor the
# commits before it.
fetch=(--no-tags --filter=blob:none)
[ "$(git -C "$root" rev-parse --is-shallow-repository)" = true ] && fetch+=(--unshallow)
git -C "$root" fetch -q "${fetch[@]}" origin "$head" '+refs/heads/main:refs/remotes/origin/main' ||
  fail "could not fetch $head and main's history from origin"
base=$(git -C "$root" merge-base HEAD refs/remotes/origin/main) || fail "HEAD has no merge base with origin/main"
image=$(head_image)
[[ $image == *@sha256:* ]] || fail "LEGION_E2E_IMAGE must name the worker image by digest (<image>@sha256:<64 hex>)"
head_contract=$(contract_of "$head") || fail "the head's tree $head declares no api.LastNumberedContract"
{
  echo "head $head contract $head_contract image $image"
  echo "base $base (merge base of HEAD and origin/main)"
} >"$evidence/images.txt"
old='' old_image=''
for commit in $(git -C "$root" rev-list --first-parent --max-count="$candidates" "$base"); do
  if old_image=$(kind_sandbox_worker_image "$commit"); then
    old=$commit
    break
  fi
  echo "candidate $commit: ghcr.io/cybermonklabs/legion-worker has no sha-${commit:0:12}" >>"$evidence/images.txt"
  note "ghcr.io/cybermonklabs/legion-worker has no sha-${commit:0:12}"
done
[ -n "$old" ] || fail "none of the $candidates first-parent ancestors of $base, the merge base of HEAD and origin/main, has a published worker image (images.txt names each)"
old_contract=$(contract_of "$old") || fail "the older image's tree $old declares no api.LastNumberedContract"
echo "older $old contract $old_contract image $old_image" >>"$evidence/images.txt"
note "head $head speaks contract $head_contract and runs $image"
note "base $base; the newest first-parent ancestor with an image, $old, speaks contract $old_contract and runs $old_image"
[ "$old_contract" != "$head_contract" ] ||
  fail "the older image's contract $old_contract is the head's own, so its claim would be no stale one"
pass

begin binaries
CGO_ENABLED=0 go -C "$root/packages/daemon" test -c -tags e2e -o "$work/no-install.test" ./internal/daemon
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

begin worker-image
# Only the older image runs a pod: the second boot keeps the worker's pod as it stands, so the
# head's image is configured and never pulled.
kind_sandbox_load_image "$old_image"
kind_sandbox_internal_kubeconfig "$work/kubeconfig-internal"
pass

begin store
docker run -d --name "$pg" --cpus 2 --memory 2g --network kind --tmpfs /var/lib/postgresql -e POSTGRES_PASSWORD=p "$pg_image" >/dev/null
for _ in $(seq 1 60); do
  docker exec "$pg" pg_isready -h 127.0.0.1 -p 5432 -U postgres >/dev/null 2>&1 && break
  sleep 1
done
docker exec "$pg" pg_isready -h 127.0.0.1 -p 5432 -U postgres >/dev/null || fail "Postgres $pg did not accept TCP connections within 60s"
# The session database the pod's launcher keeps Claude Code's transcript in, apart from the store.
docker exec "$pg" psql -q -U postgres -c 'create database sessions' || fail "could not create the session database on $pg"
pg_address=$(address_of "$pg") && [ -n "$pg_address" ] || fail "Postgres $pg has no address on the kind network"
note "Postgres $pg at $pg_address on the kind network: $(docker exec "$pg" postgres --version)"
pass

begin nats
docker run -d --name "$nats" --cpus 1 --memory 512m --network kind "$nats_image" -js >/dev/null
ready=false
for _ in $(seq 1 60); do
  logs=$(docker logs "$nats" 2>&1) || true
  if [[ $logs == *'Server is ready'* ]]; then
    ready=true
    break
  fi
  sleep 1
done
$ready || fail "NATS $nats did not say it was ready within 60s"
nats_address=$(address_of "$nats") && [ -n "$nats_address" ] || fail "NATS $nats has no address on the kind network"
note "NATS $nats ($nats_image) at $nats_address on the kind network"
pass

begin proof
# The driver runs in a container on the kind network beside the node, its daemon and stand-ins on
# that container's own address, which the pods reach. It reads the cluster through kind's internal
# kubeconfig, its store by the Postgres container's name, and hands the pods the session database
# and NATS by their addresses. Its output reaches the transcript and driver.log.
driven=0
# shellcheck disable=SC2016 # expanded by the driver container's shell
kind_sandbox_on_kind driver "$work" \
  -e LEGION_E2E_KUBECONFIG="$work/kubeconfig-internal" -e LEGION_E2E_KUBE_CONTEXT="$kind_context" \
  -e LEGION_E2E_IMAGE="$image" -e LEGION_E2E_OLD_IMAGE="$old_image" \
  -e LEGION_E2E_HEAD_CONTRACT="$head_contract" -e LEGION_E2E_OLD_CONTRACT="$old_contract" -e LEGION_E2E_WORK="$work" \
  -e LEGION_E2E_STORE_DSN="postgres://postgres:p@$pg:5432/postgres?sslmode=disable" \
  -e LEGION_E2E_SESSION_DSN="postgres://postgres:p@$pg_address:5432/sessions?sslmode=disable" \
  -e LEGION_E2E_NATS_URL="nats://$nats_address:4222" -- \
  sh -c 'LEGION_E2E_STREAM_HOST=$(ip -4 -o addr show eth0 | awk "{print \$4}" | cut -d/ -f1) exec "$0" -test.count=1 -test.timeout=55m -test.v -test.run "^$1\$"' \
  "$work/no-install.test" "$test_name" 2>&1 | tee "$evidence/driver.log" || driven=$?
run=$work/stale-plugin-no-install
cp "$run/daemon.log" "$evidence/daemon.log" 2>/dev/null || true
for boot in boot-older-image boot-head-image; do
  cp "$run/$boot/legion.yaml" "$evidence/legion-$boot.yaml" 2>/dev/null || true
done
if [ -f "$run/result" ] && read -r pod sandbox <"$run/result"; then
  kind_k -n legion get pod "$pod" -o yaml >"$evidence/pod.yaml" 2>&1 || true
  kind_k -n legion logs "$pod" -c roles >"$evidence/roles.log" 2>&1 || true
  note "the worker's pod $pod of Sandbox $sandbox: pod.yaml and roles.log in $evidence"
fi
pass

for name in "${checks[@]}"; do
  begin "$name"
  line=$(grep -m1 -E "^check $name: (pass|fail)( |$)" "$evidence/driver.log") ||
    fail "the driver printed no line for check $name; its output is in $evidence/driver.log"
  [[ $line == "check $name: pass"* ]] || fail "${line#"check $name: "}"
  note "${line#"check $name: pass "}"
  pass
done

begin verdict
[ "$driven" -eq 0 ] || fail "the driver exited $driven after its four checks passed; its output is in $evidence/driver.log"
missing=$(go_tests_passed "$evidence/driver.log" "$test_name") ||
  fail "the driver printed no --- PASS line for $missing: it skipped, or -test.run matched no test"
pass
run_end
