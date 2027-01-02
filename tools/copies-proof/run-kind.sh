#!/usr/bin/env bash
set -euo pipefail

phase=${1:?red or green}
bundle=$(realpath "${2:?pinned input bundle directory}")
out=$(realpath -m "${3:?artifact output directory outside the checkout}")
[[ $(uname -m) == x86_64 ]] || { printf '%s\n' 'kind issue-volume proof needs an x86-64 runner' >&2; exit 64; }
step=setup
pg=
finish() {
  local status=$?
  if [[ -n $pg ]]; then
    docker rm -f "$pg" >/dev/null || status=70
  fi
  if declare -F kind_sandbox_teardown >/dev/null; then
    kind_sandbox_teardown 0 "$out" || status=70
  fi
  printf '%s\t%s\n' "$step" "$status" > "$out/driver-end.tsv"
  (cd "$out" && find . -type f ! -path './SHA256SUMS' -print0 | sort -z | xargs -0 sha256sum) > "$out/SHA256SUMS"
  exit "$status"
}
trap finish EXIT
umask 077
mkdir -p "$out"
kind_work=$(mktemp -d "${RUNNER_TEMP:-${TMPDIR:-/tmp}}/copies-v13-kind.XXXXXX")
source .github/scripts/ci-tools.sh
mkdir -p "$kind_work/bin"
ci_tools_fetch jj "$kind_work/bin/jj"
chmod 0755 "$kind_work/bin/jj"
export PATH="$kind_work/bin:$PATH"
fail() { printf 'kind setup: %s\n' "$*" >&2; exit 70; }
note() { printf '%s\n' "$*"; }
source scripts/e2e/lib/kind-sandbox.sh
cluster=legion-copies-v13-$(basename "$kind_work" | tr '[:upper:]' '[:lower:]' | tr . -)
step=cluster
docker version --format '{{.Server.Version}}' > "$out/docker-server-version.txt"
kind_sandbox_install_kind "$kind_work"
kind_sandbox_create "$cluster" "$kind_work"
kind_sandbox_install_agent_sandbox "$kind_work"
kind_k get crd sandboxes.agents.x-k8s.io -o json | jq -er '
  .spec.versions[] | select(.served and .storage and .name == "v1beta1") | .name
' > "$out/agent-sandbox-api-version.txt"
kind_sandbox_install_gvisor "$kind_work"
kind_sandbox_load_image "$(jq -er .worker_image "$bundle/job.json")"
kind_sandbox_internal_kubeconfig "$kind_work/kubeconfig-internal"
docker exec "$kind_node" /usr/local/bin/runsc --version > "$out/runsc-version.txt"
docker exec "$kind_node" /usr/local/bin/runsc flags >"$kind_work/runsc-flags.txt" 2>&1
awk '/^[[:space:]]+-+directfs([[:space:]]|$)/ { print; if (getline) print }' "$kind_work/runsc-flags.txt" >"$out/directfs-default.txt"
[[ $(<"$out/directfs-default.txt") == *'default true'* ]] || fail 'runsc did not report directfs enabled by default'
COPIES_RUNSC_VERSION=$(<"$out/runsc-version.txt")
export COPIES_RUNSC_VERSION
kind_k get runtimeclass gvisor -o jsonpath='{.handler}' > "$out/runtime-handler.txt"
[[ $(<"$out/runtime-handler.txt") == runsc ]] || fail 'gvisor RuntimeClass did not resolve to runsc'
if jq -e 'any(.arms[].groups[]; .argv[-1] == "./internal/daemon")' "$bundle/job.json" >/dev/null; then
  step=postgres
  pg=$(docker run -d --init --name "$cluster-postgres" --network kind --cpus 2 --memory 2g --shm-size 1g \
    --tmpfs /var/lib/postgresql -e POSTGRES_HOST_AUTH_METHOD=trust \
    ghcr.io/cybermonklabs/legion/ci@sha256:9521c4ab0b2ae31cd2bcd7463955935f0d0ed836af89895f74ecc708a3314442)
  # shellcheck disable=SC2016
  timeout 60 bash -c 'until docker exec "$1" pg_isready -U postgres >/dev/null; do sleep 1; done' sh "$pg"
  pg_host=$(docker inspect -f '{{(index .NetworkSettings.Networks "kind").IPAddress}}' "$pg")
  [[ -n $pg_host ]] || fail 'isolated PostgreSQL has no kind network address'
  export COPIES_KIND_PG_DSN="postgres://postgres@$pg_host:5432/postgres?sslmode=disable"
fi
export LEGION_E2E_REPO_ROOT=$PWD LEGION_E2E_KUBECONFIG="$kind_kubeconfig" LEGION_E2E_KUBE_CONTEXT="$kind_context"
export COPIES_KIND_NODE="$kind_node" COPIES_KIND_WORK="$kind_work" COPIES_KIND_INTERNAL_KUBECONFIG="$kind_work/kubeconfig-internal"
export COPIES_ISSUE_PVC_OBSERVER="$bundle/capture-issue-pvc.sh"
step=tests
python3 "$bundle/verify-jobs.py" "$phase" issue-pvc "$bundle" "$out"
step=finished
