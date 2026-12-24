#!/usr/bin/env bash
set -euo pipefail
root=$(cd "$(dirname "$0")/../.." && pwd)
lib=$root/scripts/e2e/lib

if [[ ${1:-} == --unit && $# == 1 ]]; then
  exec python3 -B "$lib/own-worktree-judge-test.py" -v
fi
if [[ $# != 0 ]]; then
  echo 'Usage: own-worktree-kind.sh [--unit]' >&2
  exit 2
fi

# shellcheck source-path=SCRIPTDIR source=lib/kind-sandbox.sh
. "$lib/kind-sandbox.sh"
# shellcheck source-path=SCRIPTDIR source=lib/transcript.sh
. "$lib/transcript.sh"
# shellcheck source-path=SCRIPTDIR source=lib/run-verdict.sh
. "$lib/run-verdict.sh"
# shellcheck source-path=SCRIPTDIR source=lib/nats-server.sh
. "$lib/nats-server.sh"
# shellcheck source-path=SCRIPTDIR source=lib/go-tests-passed.sh
. "$lib/go-tests-passed.sh"

fail() { printf 'UNKNOWN %s: %s\n' "$stage" "$*" >&2; exit 1; }
note() { printf '%s\n' "$*"; }
stage=unit
python3 -B "$lib/own-worktree-judge-test.py" -v || fail 'judge or trace parser self-test failed'

stage=prerequisites
[[ $(uname -m) == x86_64 ]] || fail 'kind and gVisor require amd64'
for tool in cc docker go git kubectl curl jq zstd tar sha256sum sha512sum; do
  command -v "$tool" >/dev/null || fail "$tool is not on PATH"
done
[[ $(tar --help) == *--zstd* ]] || fail 'tar does not support --zstd'
work=$(mktemp -d "${TMPDIR:-/tmp}/legion-own-worktree.XXXXXXXX")
evidence=${OWN_WORKTREE_KIND_EVIDENCE_DIR:-$(mktemp -d "${TMPDIR:-/tmp}/legion-own-worktree-evidence.XXXXXXXX")}
mkdir -p "$evidence"
evidence=$(cd "$evidence" && pwd)
transcript_to "$evidence/transcript.log"
cluster=legion-own-worktree-$$
pg=$cluster-pg
cleanup() {
  local status=$? ended
  ended=$(run_status "$status")
  kind_sandbox_teardown "$ended" "$evidence"
  if docker inspect "$pg" >/dev/null 2>&1; then docker rm -f "$pg" >/dev/null; fi
  rm -rf -- "$work"
  run_verdict "$status" "own worktree kind: PASS ($evidence)" "own worktree kind: FAIL at $stage ($evidence)"
}
trap cleanup EXIT
source=$(git -C "$root" rev-parse HEAD)
image=${LEGION_E2E_IMAGE:-$(kind_sandbox_worker_image "$source")}
[[ $image =~ @sha256:[0-9a-f]{64}$ ]] || fail "no worker image by digest for $source"
printf '%s\n' "$source" >"$evidence/source-revision"
printf '%s\n' "$image" >"$evidence/worker-image"

stage=binaries
jq -n --arg dest "$root/packages/daemon/internal/daemon/own_worktree_fixture_live_test.go" \
  --arg src "$lib/own-worktree-driver.go.in" '{Replace:{($dest):$src}}' >"$work/overlay.json"
go_flags=()
if [[ ${LEGION_E2E_RACE:-0} == 1 ]]; then go_flags=(-race); fi
go -C "$root/packages/daemon" test -c -tags e2e -overlay "$work/overlay.json" "${go_flags[@]}" -o "$work/proof.test" ./internal/daemon
go -C "$root/packages/envoy" build -o "$work/dispatch" ./cmd/dispatch
nats_version=$(go -C "$root/packages/envoy" list -m -f '{{.Version}}' github.com/nats-io/nats-server/v2)
build_nats_server "$root/packages/envoy" "$nats_version" "$work/nats-server"
cc -std=c11 -D_POSIX_C_SOURCE=200809L -Os -Wall -Wextra -Werror -o "$work/git-hook" "$lib/own-worktree-git-hook.c"

stage=cluster
if [[ -z ${LEGION_E2E_KIND:-} ]]; then kind_sandbox_install_kind "$work"; fi
kind_sandbox_create "$cluster" "$work"
kind_sandbox_install_agent_sandbox "$work"
kind_sandbox_install_gvisor "$work"
kind_sandbox_load_image "$image"
kind_sandbox_internal_kubeconfig "$work/kubeconfig-internal"
docker exec "$kind_node" crictl inspecti -o json "$image" >"$evidence/worker-image.json"
[[ $(jq -r '.info.imageSpec.config.Labels["org.opencontainers.image.revision"]' "$evidence/worker-image.json") == "$source" ]] ||
  fail 'the kind node did not load the worker image of this checkout'

stage=database
pg_image=ghcr.io:443/cybermonklabs/legion/ci@sha256:6f31c588b6e2967c443496f3f42d1dbdf62404963e0749e0bf52a12afc88b8c6
docker run -d --init --name "$pg" --network kind --shm-size 1g -e POSTGRES_PASSWORD=ci "$pg_image" postgres >/dev/null
for _ in {1..90}; do
  if docker exec "$pg" pg_isready -h 127.0.0.1 -U postgres >/dev/null; then break; fi
  sleep 1
done
docker exec "$pg" pg_isready -h 127.0.0.1 -U postgres || fail 'isolated PostgreSQL not ready'
host=$(docker inspect -f '{{(index .NetworkSettings.Networks "kind").IPAddress}}' "$pg")
[[ -n $host ]] || fail 'PostgreSQL container has no kind-network address'

stage=driver
kubectl_bin=$(realpath "$(command -v kubectl)")
if ! docker run --rm --init --name "$cluster-driver" --network "container:$pg" --user "$(id -u):$(id -g)" \
  -v "$root:$root:ro" -v "$work:$work" -v "$evidence:$evidence" -v "$kubectl_bin:/usr/local/bin/kubectl:ro" \
  -w "$root" -e HOME="$work" -e TMPDIR="$work" \
  -e LEGION_TEST_PG_DSN='postgres://postgres:ci@127.0.0.1:5432/postgres?sslmode=disable' \
  -e LEGION_E2E_CHECKOUT_ROOT="$root" -e LEGION_E2E_STREAM_HOST="$host" -e LEGION_E2E_IMAGE="$image" \
  -e LEGION_E2E_KUBE_CONTEXT="$kind_context" -e LEGION_E2E_KUBECONFIG="$work/kubeconfig-internal" \
  -e LEGION_E2E_WORK="$work" -e OWN_WORKTREE_KIND_EVIDENCE_DIR="$evidence" \
  --entrypoint "$work/proof.test" "$image" -test.count=1 -test.timeout=55m -test.v -test.run '^TestOwnWorktreeInKindLive$' \
  2>&1 | tee "$evidence/driver.log"; then
  fail 'the driver could not collect all evidence'
fi
missing=$(go_tests_passed "$evidence/driver.log" TestOwnWorktreeInKindLive) || fail "driver ran no $missing"

stage=judge
judge_status=0
judge() { python3 -B "$lib/own-worktree-judge.py" "$1" "$evidence/$2.json" "${@:3}" || judge_status=1; }
judge workspace force-tester-copy --reject shared-copy
judge workspace wait-for-implementer --reject overlap
judge workspace wait-for-background --reject background-overlap
judge workspace reset-file --reject preserved
judge workspace switch-branch --reject preserved
judge workspace ignore-copy-key --reject b-placement
judge workspace ignore-pod-key --reject d-placement
judge workspace launcher-checkout --reject forbidden-trace --require-git checkout
judge workspace sandbox-status --reject forbidden-trace --require-git status
judge workspace workspace
judge mismatch reused-pod-mismatch
judge drift repository-drift
(( judge_status == 0 )) || exit "$judge_status"
run_end
