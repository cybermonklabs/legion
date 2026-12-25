#!/usr/bin/env bash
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

pg_image=ghcr.io/cybermonklabs/legion/ci@sha256:32a3bcd5aa2eb8c25d0fbe2cf9d65a5a1ed43f38da0e50c09a476d5ba2422037
test_name=TestStalePluginNoInstallKindLive
checks=(no-install-register no-install-served no-install-no-relaunch no-install-not-counted)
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

head_image() {
  if [ -n "${LEGION_E2E_IMAGE:-}" ]; then
    echo "$LEGION_E2E_IMAGE"
    return
  fi
  kind_sandbox_worker_image "$head" ||
    fail "ghcr.io/cybermonklabs/legion-worker has neither test-$head nor sha-${head:0:12}; set LEGION_E2E_IMAGE to the worker image of $head, by digest, or dispatch worker-image-build.yaml on a ref at it"
}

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
    fail "ghcr.io/cybermonklabs/legion-worker has neither test-$old nor sha-${old:0:12} for --old-commit $old; name a commit that has one, or, where its tree holds worker-image-build.yaml, dispatch that workflow on a ref at it"
  old_source="given by --old-commit"
else
  for commit in $(git -C "$root" rev-list --first-parent --max-count="$candidates" "$base"); do
    if old_image=$(kind_sandbox_worker_image "$commit"); then
      old=$commit
      break
    fi
    echo "candidate $commit: ghcr.io/cybermonklabs/legion-worker has neither test-$commit nor sha-${commit:0:12}" >>"$evidence/images.txt"
    note "ghcr.io/cybermonklabs/legion-worker has neither test-$commit nor sha-${commit:0:12}"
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
no_install_old_stamp=$(bash "$root/scripts/daemon-contract-order.sh" --stamp "$old") ||
  fail "could not read the contract-order stamp of $old"
mkdir -p "$work/old-tree" "$work/old-bin"
git -C "$root" archive "$old" | tar -x -C "$work/old-tree" ||
  fail "could not archive the whole older tree $old"
stale_plugin_migrations "$root" "$old" "$work/old-migrations" ||
  fail "could not take the store migrations of $old; see the baseline diagnostic above"
no_install_old_migrations=("$work/old-migrations"/*.up.sql)
note "the store is migrated with $old's own ${#no_install_old_migrations[@]} migrations, the newest ${no_install_old_migrations[-1]##*/}"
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
kind_sandbox_load_image "$old_image"
kind_sandbox_internal_kubeconfig "$work/kubeconfig-internal"
pass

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
