# shellcheck shell=bash
# A throwaway kind cluster running Agent Sandbox's controller under gVisor, for a live proof of
# Legion's Sandbox runtime on an amd64 Linux host. Sourced by the entry script, never run. The entry
# script defines `note MESSAGE` (one indented observation line) and `fail MESSAGE` (ends the run,
# naming its check) before it calls a function here, and calls kind_sandbox_teardown from its EXIT
# trap, so the cluster goes on any exit.
#
# kind_sandbox_install_kind WORK installs kind v0.33.0, pinned by sha256, into WORK and makes it
# kind_bin, with that release's default node image, kindest/node:v1.37.0, as the copy
# .github/ci-images.yaml makes of it by digest (kind_node_image): a caller that runs on a
# GitHub-hosted runner calls it, so the cluster's node and its kind are one pair whatever kind the
# runner carries, and the node image comes from this repository's own package, not Docker Hub. A
# caller that does not call it creates the cluster with the kind on PATH (or LEGION_E2E_KIND) and
# that kind's own default node image.
# kind_sandbox_create NAME WORK [VOLUMES] makes the cluster NAME with its kubeconfig in a file of
# WORK (kind_kubeconfig) and the context kind-NAME (kind_context). Its one node (kind_node) carries
# no label or taint of Legion's, since Legion's pods share a cluster's general nodes, and the
# cluster has the legion namespace and kind's standard storage class. VOLUMES, where given, is a
# host directory that holds the node's local-path volumes, the ones that class makes: a kind
# extraMounts entry puts it at /var/local-path-provisioner, where kind's provisioner writes each
# volume, so a proof whose volumes outgrow the disk of docker's own storage puts them on a disk
# with room. kind delete cluster leaves the volumes' files there, for the caller to remove. Without
# it the cluster is made with no configuration file, on the node's own disk. kind_k runs kubectl
# against that file and context alone, so the caller's kubeconfig and its current context are
# never read.
# kind_sandbox_install_agent_sandbox WORK applies Agent Sandbox's release manifest at the version
# internal/runtime/sandbox speaks, pinned by sha256, after pulling its controller image into the
# node, and waits for its controller.
# kind_sandbox_install_gvisor WORK installs gVisor's dated release, pinned by sha512, into the
# node's containerd as the runsc handler with a gvisor RuntimeClass, and holds a runtimeClassName:
# gvisor pod of kind_busybox, busybox 1.37 as .github/ci-images.yaml copies it by digest, to
# gVisor's kernel.
# kind_sandbox_load_image IMAGE pulls IMAGE, a reference by digest, into the node's containerd under
# that digest, so a pod's start never waits on a registry.
# kind_sandbox_internal_kubeconfig FILE writes the kubeconfig a container on the kind network reads,
# whose server is the node's address on that network.
# kind_sandbox_on_kind NAME WORK OPTION… -- COMMAND… runs COMMAND, a static binary of WORK, in a
# busybox container (kind_busybox) named <the cluster>-NAME on the kind network beside the node,
# with WORK mounted at its own path, as the caller's user, and each docker run OPTION: the pods
# reach the kind network's containers, while a host firewall can drop what they send the host at
# the network's gateway. The caller's EXIT trap removes the container by that name.
# kind_sandbox_worker_image COMMIT prints the worker image of COMMIT by digest: the digest the
# registry gives ghcr.io/cybermonklabs/legion-worker:sha-<the first 12 hex of COMMIT>, which
# .github/workflows/worker-image.yaml publishes, read with an anonymous pull token. It fails where
# ghcr.io gives no token, and returns 1, printing nothing, where the registry has no such tag, so
# the caller fails naming the tag and what publishes it.
# kind_sandbox_teardown STATUS EVIDENCE writes, when STATUS is not 0, what the cluster held (pods,
# Sandboxes, volume claims, events and the legion namespace's container logs) to
# EVIDENCE/cluster-at-failure.txt, then deletes the cluster. It does nothing before
# kind_sandbox_create has named a cluster, or once kind lists the cluster as gone; a listing that
# fails says neither, so the delete still runs.
#
# The three install functions each download a file from a host outside this repository: kind and
# Agent Sandbox's manifest from github.com, gVisor's tarball from storage.googleapis.com; Agent
# Sandbox's also pulls its controller image from registry.k8s.io (kind_agent_sandbox_controller
# says how). e2e.yaml runs shared-clone-kind.sh, which calls all three, on a GitHub-hosted runner.
# So each download runs under retry_fetch of .github/scripts/ci-retry.sh, as every download of this
# repository's CI does. retry_fetch makes five attempts, with 10, 20, 40 and
# 80 s between them. Each file's attempt is bounded at 60 s, the bound the Retries note of
# .github/ci-budgets.md gives a release asset or release archive. From an issue pod on 2026-11-25
# the three took 0.46 s, 0.26 s and 0.66 s, for 10.5 MB, 206 kB and 76.4 MB. The checksum check
# runs after the retried download, so a corrupt file still fails the run by name. This file
# sources ci-retry.sh from `root`, the repository root, which every caller sets before it sources
# this file.
#
# LEGION_E2E_KIND names the kind binary when it is not on PATH.

# retry_fetch, for the downloads of the three install functions (the header says why).
# shellcheck source=.github/scripts/ci-retry.sh
. "$root/.github/scripts/ci-retry.sh"

kind_bin=${LEGION_E2E_KIND:-kind}
kind_cluster=
kind_context=
kind_kubeconfig=
kind_node=
kind_node_image=

kind_busybox=ghcr.io/cybermonklabs/legion/ci@sha256:a7dbc319b1438115a207e11930dc4bb3e643dcb3ec0bdd694bb36cd8fad289ec
kind_release_url=https://github.com/kubernetes-sigs/kind/releases/download/v0.33.0/kind-linux-amd64
kind_release_sha256=aee6151561422756b764a4ae28e7f44cda5af5a9eead3cc9985112b1de8d8e0d

kind_agent_sandbox_url=https://github.com/kubernetes-sigs/agent-sandbox/releases/download/v1.0.3/sandbox.yaml
kind_agent_sandbox_sha256=725fafdabe6aac202a89dc57f1cfe0e2e92f3164c8c2bd343fffca52f7039d96
# The manifest's one container image. It names a fixed tag and no imagePullPolicy, so the kubelet
# takes (IfNotPresent) the copy kind_sandbox_install_agent_sandbox pulls into the node's containerd
# under retry_fetch, rather than pulling it with only the kubelet's own backoff. Each attempt is
# bounded by a timeout inside the node, so the signal reaches crictl rather than the docker exec
# client, at 300 s, the bound .github/scripts/mirror-ci-images.sh gives a whole image's copy.
kind_agent_sandbox_controller=registry.k8s.io/agent-sandbox/agent-sandbox-controller:v1.0.3
kind_gvisor_url=https://storage.googleapis.com/gvisor/releases/release/20261012.0/x86_64/gvisor.tar.zstd
kind_gvisor_sha512=ce2e1aeb853c104e854dea6644333a1dba0fbc9dd1646af97e1d013fdf810da6d4176dd96f2139d7b055e5382117c0d7c4567ebd64ed9bef47fdd15f80fd67ab

kind_k() { kubectl --kubeconfig "$kind_kubeconfig" --context "$kind_context" "$@"; }

kind_sandbox_install_kind() {
  retry_fetch "kind v0.33.0" 60 -- curl -fsSLo "$1/kind" "$kind_release_url"
  echo "$kind_release_sha256  $1/kind" | sha256sum -c -
  chmod +x "$1/kind"
  kind_bin=$1/kind
  kind_node_image=ghcr.io/cybermonklabs/legion/ci@sha256:a1ed56cfb0e7b93589bdf97c8cd566405a265939e3620fc4f5de89adff580ae5
}

kind_sandbox_create() {
  kind_cluster=$1 kind_context=kind-$1 kind_kubeconfig=$2/kubeconfig kind_node=$1-control-plane
  if [ -n "${3:-}" ]; then
    cat >"$2/kind-config.yaml" <<EOF
kind: Cluster
apiVersion: kind.x-k8s.io/v1alpha4
nodes:
  - role: control-plane
    extraMounts:
      - hostPath: $3
        containerPath: /var/local-path-provisioner
EOF
  fi
  "$kind_bin" create cluster --name "$kind_cluster" --kubeconfig "$kind_kubeconfig" --wait 180s ${kind_node_image:+--image "$kind_node_image"} ${3:+--config "$2/kind-config.yaml"}
  kind_k create namespace legion
  kind_k get storageclass standard -o name
  note "kind $("$kind_bin" version), node $(kind_k get node "$kind_node" -o jsonpath='{.status.nodeInfo.kubeletVersion} {.status.allocatable.cpu} cpu {.status.allocatable.memory} memory')${3:+, local-path volumes in $3}"
}

kind_sandbox_install_agent_sandbox() {
  retry_fetch "Agent Sandbox v1.0.3's sandbox.yaml" 60 -- \
    curl -fsSLo "$1/sandbox.yaml" "$kind_agent_sandbox_url"
  echo "$kind_agent_sandbox_sha256  $1/sandbox.yaml" | sha256sum -c -
  grep -qxF "        image: $kind_agent_sandbox_controller" "$1/sandbox.yaml" ||
    fail "Agent Sandbox's manifest names no image $kind_agent_sandbox_controller"
  retry_fetch "Agent Sandbox v1.0.3's controller image" 305 -- \
    docker exec "$kind_node" timeout 300 crictl pull "$kind_agent_sandbox_controller" >&2
  kind_k apply -f "$1/sandbox.yaml"
  kind_k -n agent-sandbox-system rollout status deployment/agent-sandbox-controller --timeout=300s
}

kind_sandbox_install_gvisor() {
  retry_fetch "gVisor release-20261012.0" 60 -- curl -fsSLo "$1/gvisor.tar.zstd" "$kind_gvisor_url"
  echo "$kind_gvisor_sha512  $1/gvisor.tar.zstd" | sha512sum -c -
  mkdir -p "$1/gvisor"
  tar --zstd -xf "$1/gvisor.tar.zstd" -C "$1/gvisor"
  local part
  for part in runsc containerd-shim-runsc-v1 gvisor-bin; do
    docker cp "$1/gvisor/$part" "$kind_node:/usr/local/bin/$part"
  done
  docker exec "$kind_node" sh -c 'chown -R root:root /usr/local/bin/gvisor-bin &&
    printf "\n[plugins.\"io.containerd.grpc.v1.cri\".containerd.runtimes.runsc]\n  runtime_type = \"io.containerd.runsc.v1\"\n" >>/etc/containerd/config.toml &&
    systemctl restart containerd'
  kind_k wait --for=condition=Ready "node/$kind_node" --timeout=120s
  kind_k apply -f - <<'EOF'
apiVersion: node.k8s.io/v1
kind: RuntimeClass
metadata:
  name: gvisor
handler: runsc
EOF
  kind_k run gvisor-check --image="$kind_busybox" --restart=Never \
    --overrides='{"spec":{"runtimeClassName":"gvisor"}}' -- dmesg
  kind_k wait --for=jsonpath='{.status.phase}'=Succeeded pod/gvisor-check --timeout=180s
  # The whole log is read before it is matched: under the caller's pipefail, a `grep -q` reading
  # kubectl's output exits at its first match, and a kubectl still writing dies of SIGPIPE, which
  # fails the check on a log that holds the line.
  local kernel
  kernel=$(kind_k logs gvisor-check)
  [[ $kernel == *'Starting gVisor'* ]] || fail "a gvisor pod's kernel is not gVisor's: $kernel"
  note "a runtimeClassName: gvisor pod runs under $(docker exec "$kind_node" /usr/local/bin/runsc --version | head -1)"
  kind_k delete pod gvisor-check --wait=false
}

kind_sandbox_load_image() {
  [[ $1 == *@sha256:* ]] || fail "the image to load must be named by digest (<image>@sha256:<64 hex>), got $1"
  docker exec "$kind_node" crictl pull "$1" >/dev/null
  note "the node's containerd holds $1: $(docker exec "$kind_node" crictl inspecti -o go-template --template '{{.status.size}}' "$1") bytes"
}

kind_sandbox_internal_kubeconfig() {
  "$kind_bin" get kubeconfig --internal --name "$kind_cluster" >"$1"
}

kind_sandbox_on_kind() {
  local name=$1 work=$2 options=()
  shift 2
  while [ "$1" != -- ]; do
    options+=("$1")
    shift
  done
  shift
  docker run --rm --name "$kind_cluster-$name" --cpus 2 --memory 2g --network kind --user "$(id -u):$(id -g)" \
    -v "$work:$work" -e HOME=/tmp "${options[@]}" "$kind_busybox" "$@"
}

kind_sandbox_worker_image() {
  local token digest
  token=$(curl -fsS "https://ghcr.io/token?scope=repository:cybermonklabs/legion-worker:pull" | jq -er .token) ||
    fail "no anonymous pull token for ghcr.io/cybermonklabs/legion-worker"
  # The pull token goes to curl on standard input, never as an argument every process can read.
  digest=$(printf 'Authorization: Bearer %s\n' "$token" | curl -fsSI -H @- \
    -H 'Accept: application/vnd.oci.image.index.v1+json, application/vnd.oci.image.manifest.v1+json, application/vnd.docker.distribution.manifest.list.v2+json, application/vnd.docker.distribution.manifest.v2+json' \
    "https://ghcr.io/v2/cybermonklabs/legion-worker/manifests/sha-${1:0:12}" | tr -d '\r' | awk 'tolower($1) == "docker-content-digest:" {print $2}') || true
  [[ $digest == sha256:* ]] || return 1
  echo "ghcr.io/cybermonklabs/legion-worker@$digest"
}

kind_sandbox_teardown() {
  local status=$1 evidence=$2
  [ -n "$kind_cluster" ] || return 0
  # Read whole, then matched, as the gvisor check's log is: kind writes one line per cluster, so a
  # `grep -qx` that matched before the last line leaves kind to die of SIGPIPE under pipefail, and
  # the cluster would be left behind as one already gone. Only a listing kind answered can say the
  # cluster is gone: one that failed says nothing, and the cluster is deleted all the same.
  local clusters
  if clusters=$("$kind_bin" get clusters 2>/dev/null); then
    grep -qx "$kind_cluster" <<<"$clusters" || return 0
  fi
  if [ "$status" -ne 0 ]; then
    {
      kind_k get pods -A -o wide
      kind_k -n legion get sandboxes,persistentvolumeclaims -o yaml
      kind_k -n legion describe pods
      kind_k -n legion get events --sort-by=.lastTimestamp
      kind_k -n legion logs --all-containers --prefix --tail=200 -l legion.dev/project 2>&1
    } >"$evidence/cluster-at-failure.txt" 2>&1 || true
    echo "the cluster's pods, Sandboxes, volume claims, events and container logs at the failure: $evidence/cluster-at-failure.txt" >&2
  fi
  "$kind_bin" delete cluster --name "$kind_cluster" --kubeconfig "$kind_kubeconfig" >/dev/null 2>&1 ||
    echo "could not delete kind cluster $kind_cluster; delete it with: $kind_bin delete cluster --name $kind_cluster" >&2
}
