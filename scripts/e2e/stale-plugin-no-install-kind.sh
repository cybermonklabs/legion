#!/usr/bin/env bash
# The no-plugin-install control on a throwaway kind cluster: a claim whose launch installs no
# plugin, a Claude Code role in an issue pod whose plugin is the pod image's own claude-envoy, is
# served on the older contract it registers with and is never relaunched for its plugin, by the
# daemon of the checkout's head. A refresh that waits for a role's background work changes nothing
# for such a claim, and this is the control that says so on a real pod.
#
# Boot 1 runs the older commit's own legion start as a separate process in the driver container,
# under runtime: kubernetes with that commit's worker image and contract, on a store the driver
# migrated with that commit's own store migrations (lib/stale-plugin-baseline.sh's
# stale_plugin_migrations) and the HEAD migrations its seed needs (seedMigrations). Boot 2 runs HEAD
# in-process over the same store, which its boot migrates the rest of, as an upgrade does,
# configured with HEAD's image, and must keep the older pod. The older claude-envoy's genuine
# initial ready is held until HEAD serves and then forwarded unchanged; no ready is synthesized. The
# older image is the newest first-parent ancestor of the head's merge base with origin/main whose
# ghcr.io/cybermonklabs/legion-worker:sha-<12 hex> the registry holds (main's commits do not all
# publish one), read with an anonymous pull token, or, with --old-commit <rev>, exactly that
# commit's image, which the registry must hold, of a commit of HEAD's history whose tree does not
# hold the repair yet (stale_plugin_ancestor, stale_plugin_before_repair). Each side's contract is
# what scripts/daemon-contract.sh prints for its commit, the number a build of that tree speaks. The
# preflight fails where the two are one, and the driver fails where the head's is not the contract
# it speaks itself. The chosen commit, its image by digest, the head's and both contracts go to
# images.txt in the evidence directory.
#
# The driver stops boot 1 with its own legion stop and waits for its exit before boot 2. The pod
# and its process stay. Each check is printed as `check <name>: pass <detail>` or
# `check <name>: fail <detail>`, the first failure ending the run:
#   no-install-register     the worker's one registration answered 200 under the older daemon,
#                           whose own log names the older contract;
#   no-install-served       HEAD answers the worker's ready and activity with 2xx, stores its
#                           report, and delivers a marked operator task to the model;
#   no-install-no-relaunch  across the second boot and two orphan sweeps, read by the Sandbox
#                           runtime's image-drift warning for the worker's pod, the claim keeps
#                           its generation and its process and registers nothing more;
#   no-install-not-counted  the stale-plugin pass posts nothing for the claim, and the state's
#                           claimsToRefresh reads 0 with that stale claim the project's one.
# The sweeps are read by the drift warning because the stale-plugin pass writes its own line only
# where it posts a claim, and it never posts one whose launch installs no plugin; the boot's
# reconciliation writes the warning too, and a sweep writes it before its pass, so the driver
# waits for a fourth, the third sweep's, which follows the second sweep's pass.
# This script's own steps print `== <name>`, what they observed and `ok <name> (<s>s)`; the first
# that fails ends the run non-zero, naming it, and the verdict names the first of the four checks
# the driver printed no pass line for.
#
# Run it from a checkout on an amd64 (x86_64) Linux host whose HEAD is pushed to
# cybermonklabs/legion, as
#   bash scripts/e2e/stale-plugin-no-install-kind.sh [--old-commit <rev>]
# with docker, go, git, bun, openssl, kubectl, curl, jq, zstd and a tar that supports --zstd. It
# installs kind v0.33.0 by sha256 and makes the cluster on that release's node image
# (lib/kind-sandbox.sh's kind_sandbox_install_kind), unless LEGION_E2E_KIND names a kind binary.
# The head's image is LEGION_E2E_IMAGE, by digest, or, where it is unset, the digest of
# ghcr.io/cybermonklabs/legion-worker:sha-<the first 12 hex of HEAD>, which e2e.yaml's
# head-worker-image job builds before the proof starts. .github/e2e-scripts.json marks it
# dispatch_only for shared-clone-kind.sh's reason: `gh workflow run e2e.yaml --ref <branch> -f
# script=stale-plugin-no-install-kind`. It fetches main's history and the head's, without blobs,
# for the merge base and the contracts, then fetches the older tree's blobs to build its binary.
# The older build archives the whole tree for the daemon module's ../envoy replacement and uses
# Go alone with the commit's contract-order stamp; its own version --contracts must agree.
# The cluster, the Postgres and the NATS server are the
# run's own; every kubectl call names the cluster's kubeconfig and context, so the caller's
# kubeconfig is never read. Each is deleted on any exit; STALE_PLUGIN_NO_INSTALL_EVIDENCE_DIR
# (default a fresh /tmp directory, kept and printed) keeps the transcript, images.txt, the driver's
# output, both daemons' logs, both legion.yaml files, the kind broker's log, and the worker's pod
# and its roles container's log.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
old_commit=''
while [ $# -gt 0 ]; do
  case "$1" in
    --old-commit)
      [ $# -ge 2 ] && [ -n "$2" ] || {
        echo "FAIL setup: --old-commit takes a value" >&2
        exit 2
      }
      old_commit=$2
      shift 2
      ;;
    *)
      echo "FAIL setup: unknown argument '$1': this script takes --old-commit alone" >&2
      exit 2
      ;;
  esac
done
evidence=${STALE_PLUGIN_NO_INSTALL_EVIDENCE_DIR:-$(mktemp -d /tmp/legion-e2e-stale-plugin-no-install-evidence.XXXXXXXX)}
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
# shellcheck source-path=SCRIPTDIR source=lib/nats-image.sh
. "$root/scripts/e2e/lib/nats-image.sh"
# shellcheck source-path=SCRIPTDIR source=lib/stale-plugin-baseline.sh
. "$root/scripts/e2e/lib/stale-plugin-baseline.sh"

# The store's image: the pinned Postgres the repository's CI tests against, as
# controller-sweep-kind.sh runs it.
pg_image=ghcr.io/cybermonklabs/legion/ci@sha256:32a3bcd5aa2eb8c25d0fbe2cf9d65a5a1ed43f38da0e50c09a476d5ba2422037
# The driver's test, and the four checks it prints, in the order it runs them.
test_name=TestStalePluginNoInstallKindLive
checks=(no-install-register no-install-served no-install-no-relaunch no-install-not-counted)
# How many first-parent ancestors of the merge base are asked for an image, the merge base first.
# Only the last commit of a merge-queue group publishes an image, because the group's newer pushes
# cancel the release runs of its older commits, so the bound has to reach past the largest group.
# A commit with no image costs two registry requests.
candidates=200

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
  kind_broker_logs "$evidence/fake-broker.log"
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

# address_of CONTAINER prints CONTAINER's address on the kind network, which pods reach.
address_of() {
  docker inspect -f '{{(index .NetworkSettings.Networks "kind").IPAddress}}' "$1"
}

begin prerequisites
[ "$(uname -m)" = x86_64 ] || fail "the control runs on amd64 (x86_64) only, since the gVisor release it installs and the driver it builds are amd64; this host is $(uname -m)"
for tool in docker go git bun openssl kubectl curl jq zstd tar sha256sum sha512sum; do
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
head_contract=$(bash "$root/scripts/daemon-contract.sh" "$head") || fail "scripts/daemon-contract.sh $head names no contract for the head's tree"
{
  echo "head $head contract $head_contract image $image"
  echo "base $base (merge base of HEAD and origin/main)"
} >"$evidence/images.txt"
old='' old_image='' old_source="the newest first-parent ancestor of $base with an image"
if [ -n "$old_commit" ]; then
  old=$(git -C "$root" rev-parse --verify --end-of-options "$old_commit^{commit}" 2>/dev/null) ||
    fail "--old-commit '$old_commit' names no commit of this repository"
  { stale_plugin_before_repair "$root" "$old" && stale_plugin_ancestor "$root" "$old"; } ||
    fail "--old-commit $old is no older side for this control; see the baseline diagnostic above"
  old_image=$(kind_sandbox_worker_image "$old") ||
    fail "ghcr.io/cybermonklabs/legion-worker has no sha-${old:0:12} for --old-commit $old; run worker-image.yaml on a branch at it, or name a commit that has one"
  old_source="given by --old-commit"
else
  for commit in $(git -C "$root" rev-list --first-parent --max-count="$candidates" "$base"); do
    if old_image=$(kind_sandbox_worker_image "$commit"); then
      old=$commit
      break
    fi
    echo "candidate $commit: ghcr.io/cybermonklabs/legion-worker has no sha-${commit:0:12}" >>"$evidence/images.txt"
    note "ghcr.io/cybermonklabs/legion-worker has no sha-${commit:0:12}"
  done
  [ -n "$old" ] || fail "none of the $candidates first-parent ancestors of $base, the merge base of HEAD and origin/main, has a published worker image (images.txt names each)"
fi
old_contract=$(bash "$root/scripts/daemon-contract.sh" "$old") || fail "scripts/daemon-contract.sh $old names no contract for the older image's tree"
echo "older $old contract $old_contract image $old_image ($old_source)" >>"$evidence/images.txt"
note "head $head speaks contract $head_contract and runs $image"
note "base $base; the older commit $old, $old_source, speaks contract $old_contract and runs $old_image"
[ "$old_contract" != "$head_contract" ] ||
  fail "the older image's contract $old_contract is the head's own, so its claim would be no stale one"
pass

begin older-binary
# Archive the whole tree because packages/daemon replaces github.com/sjawhar/envoy with ../envoy.
# The history fetched above has no blobs, so the archive fetches the older tree's missing blobs
# from origin, the partial clone's promisor remote, as stale-plugin-background.sh's archive_tree
# does; no fetch with --depth makes the checkout shallow under the history it read.
no_install_old_stamp=$(bash "$root/scripts/daemon-contract-order.sh" --stamp "$old") ||
  fail "could not read the contract-order stamp of $old"
mkdir -p "$work/old-tree" "$work/old-bin"
git -C "$root" archive "$old" | tar -x -C "$work/old-tree" ||
  fail "could not archive the whole older tree $old"
stale_plugin_migrations "$root" "$old" "$work/old-migrations" ||
  fail "could not take the store migrations of $old; see the baseline diagnostic above"
no_install_old_migrations=("$work/old-migrations"/*.up.sql)
note "the store is migrated with $old's own ${#no_install_old_migrations[@]} migrations, the newest ${no_install_old_migrations[-1]##*/}"
# The binary is named legion: a tree's `legion stop` before the daemon's control socket signals the
# registered pid only while that process's argv[0] is named legion (registry.Alive), and otherwise
# drops the entry and signals nothing.
CGO_ENABLED=0 go -C "$work/old-tree/packages/daemon" build -buildvcs=false \
  -ldflags "-X github.com/sjawhar/legion/daemon/internal/api.contractOrder=$no_install_old_stamp" \
  -o "$work/old-bin/legion" ./cmd/legion >"$evidence/build-older.log" 2>&1 ||
  fail "could not build the older legion from $old; see $evidence/build-older.log"
if [ -d "$work/old-tree/packages/daemon/cmd/legiond" ]; then
  CGO_ENABLED=0 go -C "$work/old-tree/packages/daemon" build -buildvcs=false \
    -ldflags "-X github.com/sjawhar/legion/daemon/internal/api.contractOrder=$no_install_old_stamp" \
    -o "$work/old-bin/legiond" ./cmd/legiond >>"$evidence/build-older.log" 2>&1 ||
    fail "could not build the older legiond from $old; see $evidence/build-older.log"
fi
no_install_old_contracts=$("$work/old-bin/legion" version --contracts) ||
  fail "the older binary could not report its contract"
read -r no_install_contract_label no_install_binary_contract <<<"${no_install_old_contracts%%$'\n'*}"
[ "$no_install_contract_label" = contract ] && [ "$no_install_binary_contract" = "$old_contract" ] ||
  fail "the older binary reports ${no_install_old_contracts%%$'\n'*}, want contract $old_contract from $old"
printf '%s\n' "$no_install_old_contracts" >"$evidence/old-contracts.txt"
note "built $old with its own tree and stamped contract $no_install_binary_contract"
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

# Each boot is on dispatch_token_broker: it trades its own Dispatch token at the driver's broker,
# and its runtime.kubernetes.agent_secrets is lib/kind-broker.sh's fake broker, where it registers
# the worker's session for its pod and the pod trades its exchange identity. The broker runs on the
# older image's bun, the image the node holds.
begin broker
kind_broker_start "$root" "$work" "$old_image"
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
(umask 077 && printf 'LEGION_E2E_STORE_DSN=postgres://postgres:p@%s:5432/postgres?sslmode=disable\nLEGION_E2E_SESSION_DSN=postgres://postgres:p@%s:5432/sessions?sslmode=disable\n' "$pg" "$pg_address" >"$work/driver.env")
# shellcheck disable=SC2016 # expanded by the driver container's shell
kind_sandbox_on_kind driver "$work" \
  -e LEGION_E2E_KUBECONFIG="$work/kubeconfig-internal" -e LEGION_E2E_KUBE_CONTEXT="$kind_context" \
  -e LEGION_E2E_IMAGE="$image" -e LEGION_E2E_OLD_IMAGE="$old_image" \
  -e LEGION_E2E_OLD_LEGION="$work/old-bin/legion" -e LEGION_E2E_OLD_MIGRATIONS="$work/old-migrations" \
  -e LEGION_E2E_BROKER_URL="$kind_broker_url" -e LEGION_E2E_BROKER_TOKEN_FILE="$kind_broker_token_file" -e SSL_CERT_DIR="$kind_broker_ca_dir" \
  -e LEGION_E2E_HEAD_CONTRACT="$head_contract" -e LEGION_E2E_OLD_CONTRACT="$old_contract" -e LEGION_E2E_WORK="$work" \
  --env-file "$work/driver.env" \
  -e LEGION_E2E_NATS_URL="nats://$nats_address:4222" -- \
  sh -c 'LEGION_E2E_STREAM_HOST=$(ip -4 -o addr show eth0 | awk "{print \$4}" | cut -d/ -f1) exec "$0" -test.count=1 -test.timeout=55m -test.v -test.run "^$1\$"' \
  "$work/no-install.test" "$test_name" 2>&1 | tee "$evidence/driver.log" || driven=$?
run=$work/stale-plugin-no-install
for file in daemon.log old-daemon.log dispatch-pod-requests.log; do
  cp "$run/$file" "$evidence/$file" 2>/dev/null || true
done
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

# The proof went through the broker: the older daemon registered the worker's session there.
begin broker-registrations
registrations=$(kind_broker_registrations)
[ "${registrations:-0}" -gt 0 ] || fail "the broker wrote no registration of a pod's session; its log is $evidence/fake-broker.log"
note "the broker wrote $registrations registrations of pods' sessions"
pass

begin verdict
[ "$driven" -eq 0 ] || fail "the driver exited $driven after its four checks passed; its output is in $evidence/driver.log"
missing=$(go_tests_passed "$evidence/driver.log" "$test_name") ||
  fail "the driver printed no --- PASS line for $missing: it skipped, or -test.run matched no test"
pass
run_end
