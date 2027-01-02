#!/usr/bin/env bash
# usage: scripts/e2e/agent-system-build.sh OUT
#   Builds every program that scripts/e2e/agent-system.ts runs from this checkout into OUT:
#     OUT/bin      the services, the daemon, the Kubernetes control plane, the Sandbox controller
#     OUT/legion   what the worker image holds at /opt/legion
#     OUT/web      Dispatch's pages
#   It needs go, bun, npm, jq, curl and git with the history of origin/main. Run `bun install` first.
set -euo pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)
[[ $# == 1 ]] || {
  sed -n '/^# usage: /,/^set /{/^#/s/^# \{0,1\}//p}' "$0" >&2
  exit 2
}
mkdir -p "$1/bin" "$1/legion/bin" "$1/web"
out=$(cd "$1" && pwd)
scratch=$(mktemp -d)
trap 'rm -rf "$scratch"' EXIT
# shellcheck source-path=SCRIPTDIR source=lib/kind-sandbox.sh
. "$root/scripts/e2e/lib/kind-sandbox.sh"

envtest=https://github.com/kubernetes-sigs/controller-tools/releases/download/envtest-v1.36.2/envtest-v1.36.2-linux-amd64.tar.gz
envtest_sha512=ea743186c8a799f5cf8faf16969f86189d003cb7d130e0ac4b58789f1e5748dcf30ebe91c837a10d5ac415383da3e10b9e64d65785c938c23e739781cfb76f08
kubernetes=https://dl.k8s.io/release/v1.36.2/bin/linux/amd64
kubernetes_sha256="6332e45474baf6362f50394d8f7c6002274db04d68fe51dbe2229ef5c0b21e3c  kube-controller-manager
0cc42da3170baf459a534a3802640d7374381ca679e5cfb647e64f36ad318d3d  kube-scheduler"
controller=https://registry.k8s.io/v2/agent-sandbox/agent-sandbox-controller/blobs/sha256:a53f3d134ae690b0efc95b733da5173a21f092766ca1c896bc65116d0e3c2c25

cluster() {
  curl -fsSL --retry 3 -o "$scratch/envtest.tar.gz" "$envtest"
  echo "$envtest_sha512  $scratch/envtest.tar.gz" | sha512sum -c --quiet -
  tar -xzf "$scratch/envtest.tar.gz" -C "$out/bin" --strip-components=2 --no-same-owner
  (cd "$out/bin" && curl -fsSL --retry 3 --remote-name-all "$kubernetes"/{kube-controller-manager,kube-scheduler} &&
    sha256sum -c --quiet - <<<"$kubernetes_sha256" && chmod 0755 kube-controller-manager kube-scheduler)
  curl -fsSL --retry 3 -o "$scratch/controller.tar.gz" "$controller"
  echo "${controller##*:}  $scratch/controller.tar.gz" | sha256sum -c --quiet -
  tar -xzf "$scratch/controller.tar.gz" -C "$out/bin" --no-same-owner --wildcards '*agent-sandbox-controller'
  curl -fsSL --retry 3 -o "$out/sandbox.yaml" "$kind_agent_sandbox_url"
  echo "$kind_agent_sandbox_sha256  $out/sandbox.yaml" | sha256sum -c --quiet -
}

programs() {
  local commit order scripts
  commit=$(git -C "$root" rev-parse HEAD)
  order=$("$root/scripts/daemon-contract-order.sh" --stamp "$commit")
  export CGO_ENABLED=0
  "$root/packages/envoy/scripts/dev-stack.sh" --build-only "$out/bin"
  go -C "$root/packages/daemon" build -o "$out/legion/bin/legion" \
    -ldflags "-X main.revision=$commit -X github.com/sjawhar/legion/daemon/internal/api.contractOrder=$order" ./cmd/legion
  go -C "$root/packages/daemon" build -o "$out/legion/bin/legiond" \
    -ldflags "-X github.com/sjawhar/legion/daemon/internal/app.revision=$commit -X github.com/sjawhar/legion/daemon/internal/api.contractOrder=$order" ./cmd/legiond
  go -C "$root/packages/daemon" build -o "$out/legion/bin/" ./cmd/legion-toolwrap ./cmd/legion-harness
  local name
  for name in internal/testnats/cmd/nativestores cmd/catchup cmd/role-service cmd/envoy-admin; do
    go -C "$root/packages/envoy" build -o "$out/bin/" "./$name"
  done
  go -C "$root/packages/envoy" build -tags hubruletest -o "$out/bin/" ./cmd/fanout
  go -C "$root/packages/envoy/infra" build -o "$out/bin/" ./cmd/topologyrun
  for name in envoy envoy-agent; do
    [ ! -d "$root/packages/envoy/cmd/$name" ] || go -C "$root/packages/envoy" build -o "$out/legion/bin/" "./cmd/$name"
  done
  go -C "$root/tools" build -o "$out/legion/bin/" ./moves/cmd/legion-carry
  cp "$out/bin/agent-secrets" "$out/legion/bin/agent-secrets"
  mapfile -t scripts < <(awk '$1 == "COPY" && $2 == "--chmod=0755" && $NF == "/rootfs/opt/legion/bin/" { for (i = 3; i < NF; i++) print $i }' \
    "$root/packages/daemon/docker/worker.Dockerfile")
  [[ ${#scripts[@]} -gt 0 ]] || {
    echo "agent-system-build: worker.Dockerfile names no script for /opt/legion/bin" >&2
    exit 1
  }
  (cd "$root" && cp "${scripts[@]}" "$out/legion/bin/")
  chmod 0755 "$out"/legion/bin/*
}

plugin() {
  local copy=$scratch/$1 version
  mkdir -p "$out/legion/${1##*/}" "$(dirname "$copy")"
  version=$(jq -r .version "$root/$1/package.json")
  cp "$root/$1/package.json" "$copy.json"
  jq --arg entry "$2" --argjson contract "$("$root/scripts/daemon-contract.sh")" \
    '.omp.extensions = [$entry] | if .name == "@sjawhar/pi-legion" then .legion.daemonApiVersion = $contract else . end' \
    "$copy.json" >"$root/$1/package.json"
  (cd "$root/$1" && bun pm pack --quiet --destination "$copy" >/dev/null)
  cp "$copy.json" "$root/$1/package.json"
  tar -xzf "$copy"/*.tgz -C "$out/legion/${1##*/}" --strip-components=1
  echo "agent-system-build: packed ${1##*/} $version"
}

scripted() {
  cd "$root"
  bun packages/contracts/scripts/gen-api.ts
  plugin packages/pi-envoy dist/envoy.js
  plugin packages/pi-legion dist/legion.js
  plugin plugins/pi-dispatch dist/extension.js
  (cd packages/claude-envoy && bun scripts/build.ts --out "$out/legion/claude-envoy")
  cp -R packages/pi-legion/preload "$out/legion/preload"
  mkdir "$out/legion/codex-acp"
  cp packages/daemon/docker/codex-acp/package{,-lock}.json "$out/legion/codex-acp/"
  (cd "$out/legion/codex-acp" && npm ci --ignore-scripts --omit=dev --omit=optional --no-audit --no-fund)
  sh packages/daemon/docker/change-acp-adapter.sh "$out/legion/codex-acp"
  cd packages/dispatch
  bun run build:contracts
  bun run build:web
  cp -R web/dist/. "$out/web/"
}

cluster &
programs &
scripted
wait %1
wait %2
git -C "$root" rev-parse HEAD >"$out/commit"
echo "agent-system-build: everything of $(cat "$out/commit") is in $out"
