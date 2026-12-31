# shellcheck shell=bash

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
kind_gvisor_url=https://storage.googleapis.com/gvisor/releases/release/20261012.0/x86_64/gvisor.tar.zstd
kind_gvisor_sha512=ce2e1aeb853c104e854dea6644333a1dba0fbc9dd1646af97e1d013fdf810da6d4176dd96f2139d7b055e5382117c0d7c4567ebd64ed9bef47fdd15f80fd67ab

kind_k() { kubectl --kubeconfig "$kind_kubeconfig" --context "$kind_context" "$@"; }

kind_sandbox_deadline() {
  local limit=$1 started=$SECONDS status=0
  shift
  timeout -k 10 --foreground --verbose -- "$limit" "$@" || status=$?
  if [ "$status" -eq 124 ] || { [ "$status" -eq 137 ] && [ $((SECONDS - started)) -ge "$limit" ]; }; then
    printf '%s did not finish within %ss\n' "$*" "$limit" >&2
  fi
  return "$status"
}

kind_k_within() {
  local limit=$1
  shift
  kind_sandbox_deadline "$limit" kubectl --kubeconfig "$kind_kubeconfig" --context "$kind_context" "$@"
}

kind_sandbox_install_kind() {
  kind_sandbox_deadline 600 curl -fsSLo "$1/kind" "$kind_release_url"
  echo "$kind_release_sha256  $1/kind" | sha256sum -c -
  chmod +x "$1/kind"
  kind_bin=$1/kind
  kind_node_image=ghcr.io/cybermonklabs/legion/ci@sha256:a1ed56cfb0e7b93589bdf97c8cd566405a265939e3620fc4f5de89adff580ae5
}

kind_sandbox_create() {
  kind_cluster=$1 kind_context=kind-$1 kind_kubeconfig=$2/kubeconfig kind_node=$1-control-plane
  local host_kmsg mounts=
  if [ -n "${3:-}" ]; then
    mounts+="
      - hostPath: $3
        containerPath: /var/local-path-provisioner"
  fi
  host_kmsg=$(kind_sandbox_deadline 300 docker run --rm --cpus 0.1 --memory 64m --userns=host -v /dev:/hostdev:ro "$kind_busybox" \
    sh -c 'if [ -e /hostdev/kmsg ]; then echo present; else echo absent; fi') ||
    fail "a container could not read the Docker host's /dev"
  case $host_kmsg in
    present) ;;
    absent)
      mounts+="
      - hostPath: /dev/null
        containerPath: /dev/kmsg"
      note "the Docker host has no /dev/kmsg, so the node reads /dev/null there, and its kubelet reads no out-of-memory message from the kernel"
      ;;
    *) fail "a container that reads the Docker host's /dev printed '$host_kmsg', not present or absent" ;;
  esac
  if [ -n "$mounts" ]; then
    cat >"$2/kind-config.yaml" <<EOF
kind: Cluster
apiVersion: kind.x-k8s.io/v1alpha4
nodes:
  - role: control-plane
    extraMounts:$mounts
EOF
  fi
  kind_sandbox_deadline 1200 "$kind_bin" create cluster --name "$kind_cluster" --kubeconfig "$kind_kubeconfig" --wait 180s ${kind_node_image:+--image "$kind_node_image"} ${mounts:+--config "$2/kind-config.yaml"}
  kind_k_within 120 create namespace legion
  kind_k_within 120 get storageclass standard -o name
  note "kind $(kind_sandbox_deadline 60 "$kind_bin" version), node $(kind_k_within 120 get node "$kind_node" -o jsonpath='{.status.nodeInfo.kubeletVersion} {.status.allocatable.cpu} cpu {.status.allocatable.memory} memory')${3:+, local-path volumes in $3}"
}

kind_sandbox_install_agent_sandbox() {
  kind_sandbox_deadline 600 curl -fsSLo "$1/sandbox.yaml" "$kind_agent_sandbox_url"
  echo "$kind_agent_sandbox_sha256  $1/sandbox.yaml" | sha256sum -c -
  kind_k_within 120 apply -f "$1/sandbox.yaml"
  kind_k_within 360 -n agent-sandbox-system rollout status deployment/agent-sandbox-controller --timeout=300s
}

kind_sandbox_install_gvisor() {
  kind_sandbox_deadline 600 curl -fsSLo "$1/gvisor.tar.zstd" "$kind_gvisor_url"
  echo "$kind_gvisor_sha512  $1/gvisor.tar.zstd" | sha512sum -c -
  mkdir -p "$1/gvisor"
  tar --zstd -xf "$1/gvisor.tar.zstd" -C "$1/gvisor"
  local part
  for part in runsc containerd-shim-runsc-v1 gvisor-bin; do
    kind_sandbox_deadline 300 docker cp "$1/gvisor/$part" "$kind_node:/usr/local/bin/$part"
  done
  kind_sandbox_deadline 300 docker exec "$kind_node" sh -c 'chown -R root:root /usr/local/bin/gvisor-bin &&
    printf "\n[plugins.\"io.containerd.grpc.v1.cri\".containerd.runtimes.runsc]\n  runtime_type = \"io.containerd.runsc.v1\"\n" >>/etc/containerd/config.toml &&
    systemctl restart containerd'
  kind_k_within 180 wait --for=condition=Ready "node/$kind_node" --timeout=120s
  kind_k_within 120 apply -f - <<'EOF'
apiVersion: node.k8s.io/v1
kind: RuntimeClass
metadata:
  name: gvisor
handler: runsc
EOF
  kind_k_within 120 run gvisor-check --image="$kind_busybox" --restart=Never \
    --overrides='{"spec":{"runtimeClassName":"gvisor"}}' -- dmesg
  kind_k_within 240 wait --for=jsonpath='{.status.phase}'=Succeeded pod/gvisor-check --timeout=180s
  local kernel
  kernel=$(kind_k_within 120 logs gvisor-check)
  [[ $kernel == *'Starting gVisor'* ]] || fail "a gvisor pod's kernel is not gVisor's: $kernel"
  note "a runtimeClassName: gvisor pod runs under $(kind_sandbox_deadline 60 docker exec "$kind_node" /usr/local/bin/runsc --version | head -1)"
  kind_k_within 120 delete pod gvisor-check --wait=false
}

kind_sandbox_load_image() {
  [[ $1 == *@sha256:* ]] || fail "the image to load must be named by digest (<image>@sha256:<64 hex>), got $1"
  kind_sandbox_deadline 1800 docker exec "$kind_node" crictl pull "$1" >/dev/null
  note "the node's containerd holds $1: $(kind_sandbox_deadline 120 docker exec "$kind_node" crictl inspecti -o go-template --template '{{.status.size}}' "$1") bytes"
}

kind_sandbox_internal_kubeconfig() {
  kind_sandbox_deadline 60 "$kind_bin" get kubeconfig --internal --name "$kind_cluster" >"$1"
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
  local token digest tag
  token=$(kind_sandbox_deadline 60 curl -fsS "https://ghcr.io/token?scope=repository:cybermonklabs/legion-worker:pull" | jq -er .token) ||
    fail "no anonymous pull token for ghcr.io/cybermonklabs/legion-worker"
  for tag in "test-$1" "sha-${1:0:12}"; do
    digest=$(printf 'Authorization: Bearer %s\n' "$token" | kind_sandbox_deadline 60 curl -fsSI -H @- \
      -H 'Accept: application/vnd.oci.image.index.v1+json, application/vnd.oci.image.manifest.v1+json, application/vnd.docker.distribution.manifest.list.v2+json, application/vnd.docker.distribution.manifest.v2+json' \
      "https://ghcr.io/v2/cybermonklabs/legion-worker/manifests/$tag" | tr -d '\r' | awk 'tolower($1) == "docker-content-digest:" {print $2}') || continue
    if [[ $digest =~ ^sha256:[0-9a-f]{64}$ ]]; then
      printf 'ghcr.io/cybermonklabs/legion-worker@%s\n' "$digest"
      return 0
    fi
  done
  return 1
}

kind_sandbox_teardown() {
  local status=$1 evidence=$2
  [ -n "$kind_cluster" ] || return 0
  local clusters said
  if clusters=$(kind_sandbox_deadline 60 "$kind_bin" get clusters 2>&1); then
    grep -qx "$kind_cluster" <<<"$clusters" || return 0
  else
    echo "could not list kind clusters (${clusters##*$'\n'}), so kind cluster $kind_cluster is deleted all the same" >&2
  fi
  if [ "$status" -ne 0 ]; then
    {
      kind_k_within 120 get pods -A -o wide
      kind_k_within 120 -n legion get sandboxes,persistentvolumeclaims -o yaml
      kind_k_within 120 -n legion describe pods
      kind_k_within 120 -n legion get events --sort-by=.lastTimestamp
      kind_k_within 120 -n legion logs --all-containers --prefix --tail=200 -l legion.dev/project 2>&1
    } >"$evidence/cluster-at-failure.txt" 2>&1 || true
    echo "the cluster's pods, Sandboxes, volume claims, events and container logs at the failure: $evidence/cluster-at-failure.txt" >&2
  fi
  said=$(kind_sandbox_deadline 600 "$kind_bin" delete cluster --name "$kind_cluster" --kubeconfig "$kind_kubeconfig" 2>&1 >/dev/null) ||
    echo "could not delete kind cluster $kind_cluster (${said##*$'\n'}); delete it with: $kind_bin delete cluster --name $kind_cluster" >&2
}
