# shellcheck shell=bash

kind_bin=${LEGION_E2E_KIND:-kind}
kind_cluster=
kind_context=
kind_kubeconfig=
kind_node=
kind_agents_node=
kind_node_image=

kind_busybox=ghcr.io/cybermonklabs/legion/ci@sha256:a7dbc319b1438115a207e11930dc4bb3e643dcb3ec0bdd694bb36cd8fad289ec
kind_release_url=https://github.com/kubernetes-sigs/kind/releases/download/v0.33.0/kind-linux-amd64
kind_release_sha256=aee6151561422756b764a4ae28e7f44cda5af5a9eead3cc9985112b1de8d8e0d

kind_agent_sandbox_url=https://github.com/kubernetes-sigs/agent-sandbox/releases/download/v1.0.3/sandbox.yaml
kind_agent_sandbox_sha256=725fafdabe6aac202a89dc57f1cfe0e2e92f3164c8c2bd343fffca52f7039d96
kind_gvisor_url=https://storage.googleapis.com/gvisor/releases/release/20261012.0/x86_64/gvisor.tar.zstd
kind_gvisor_sha512=ce2e1aeb853c104e854dea6644333a1dba0fbc9dd1646af97e1d013fdf810da6d4176dd96f2139d7b055e5382117c0d7c4567ebd64ed9bef47fdd15f80fd67ab

kind_k() { kubectl --kubeconfig "$kind_kubeconfig" --context "$kind_context" "$@"; }

kind_sandbox_bounded=
kind_sandbox_launch=
kind_sandbox_reaped=
kind_sandbox_output=
kind_sandbox_captured=
kind_sandbox_image=

kind_sandbox_wait() {
  local pid=$1 status again
  while :; do
    status=0
    wait "$pid" || status=$?
    if [ "$status" -le 128 ] || ! kill -0 "$pid" 2>/dev/null; then break; fi
  done
  if [ "$status" -gt 128 ]; then
    again=0
    wait "$pid" 2>/dev/null || again=$?
    [ "$again" -eq 127 ] || status=$again
  fi
  return "$status"
}

kind_sandbox_group_runs() {
  local stat line state pgrp
  kill -0 -- "-$1" 2>/dev/null || return 1
  for stat in /proc/[0-9]*/stat; do
    { read -r line <"$stat"; } 2>/dev/null || continue
    line=${line##*) }
    state=${line%% *}
    line=${line#* }
    line=${line#* }
    pgrp=${line%% *}
    if [[ $pgrp == "$1" && $state != Z ]]; then return 0; fi
  done
  return 1
}

kind_sandbox_end_group() {
  local group=$1 tries=0
  while kind_sandbox_group_runs "$group"; do
    if [ "$tries" -ge 50 ]; then
      printf 'process group %s still runs 5s after KILL\n' "$group" >&2
      return 1
    fi
    kill -KILL -- "-$group" 2>/dev/null || true
    tries=$((tries + 1))
    sleep 0.1
  done
}

kind_sandbox_stop() {
  local pid=$kind_sandbox_bounded output=$kind_sandbox_output
  if [[ -z $pid && -n $kind_sandbox_launch && ${!:-none} != "$kind_sandbox_launch" ]]; then pid=$!; fi
  if [[ -n $pid && -z $kind_sandbox_reaped ]]; then
    kill -TERM "$pid" 2>/dev/null || true
    kind_sandbox_wait "$pid" || true
    kind_sandbox_reaped=1
  fi
  if [[ -n $pid ]]; then kind_sandbox_end_group "$pid" || true; fi
  kind_sandbox_bounded=
  kind_sandbox_launch=
  kind_sandbox_reaped=
  kind_sandbox_output=
  [ -z "$output" ] || rm -f -- "$output"
}

kind_sandbox_deadline() {
  local limit=$1 started=$SECONDS status=0 int='' term=''
  shift
  if [ "$BASHPID" != "$$" ] || [ -z "$(trap -p INT)" ]; then
    trap "trap '' INT TERM; kind_sandbox_stop; exit 130" INT
    int=1
  fi
  if [ "$BASHPID" != "$$" ] || [ -z "$(trap -p TERM)" ]; then
    trap "trap '' INT TERM; kind_sandbox_stop; exit 143" TERM
    term=1
  fi
  kind_sandbox_launch=${!:-none}
  timeout -k 10 --verbose -- "$limit" "$@" <&0 &
  kind_sandbox_bounded=$!
  kind_sandbox_launch=
  kind_sandbox_wait "$kind_sandbox_bounded" || status=$?
  kind_sandbox_reaped=1
  if [[ $status == 124 || $status == 137 ]]; then kind_sandbox_end_group "$kind_sandbox_bounded" || true; fi
  kind_sandbox_bounded=
  kind_sandbox_reaped=
  if [ -n "$int" ]; then trap - INT; fi
  if [ -n "$term" ]; then trap - TERM; fi
  if [ "$status" -eq 124 ] || { [ "$status" -eq 137 ] && [ $((SECONDS - started)) -ge "$limit" ]; }; then
    printf '%s did not finish within %ss\n' "$*" "$limit" >&2
  fi
  return "$status"
}

kind_sandbox_capture() {
  local streams=out text='' status=0
  case $1 in --stderr|--both) streams=${1#--}; shift ;; esac
  kind_sandbox_captured=
  kind_sandbox_output=$(mktemp "${TMPDIR:-/tmp}/kind-sandbox-capture.XXXXXXXX") || return 1
  case $streams in
    out) kind_sandbox_deadline "$@" >"$kind_sandbox_output" || status=$? ;;
    stderr) kind_sandbox_deadline "$@" 2>"$kind_sandbox_output" >/dev/null || status=$? ;;
    both) kind_sandbox_deadline "$@" >"$kind_sandbox_output" 2>&1 || status=$? ;;
  esac
  IFS= read -r -d '' text <"$kind_sandbox_output" || true
  rm -f -- "$kind_sandbox_output"
  kind_sandbox_output=
  kind_sandbox_captured=${text%"${text##*[!$'\n']}"}
  return "$status"
}

kind_k_within() {
  local limit=$1
  shift
  kind_sandbox_deadline "$limit" kubectl --kubeconfig "$kind_kubeconfig" --context "$kind_context" "$@"
}

kind_k_capture() {
  case $1 in
    --stderr|--both) kind_sandbox_capture "$1" "$2" kubectl --kubeconfig "$kind_kubeconfig" --context "$kind_context" "${@:3}" ;;
    *) kind_sandbox_capture "$1" kubectl --kubeconfig "$kind_kubeconfig" --context "$kind_context" "${@:2}" ;;
  esac
}

kind_sandbox_install_kind() {
  kind_sandbox_deadline 600 curl -fsSLo "$1/kind" "$kind_release_url"
  echo "$kind_release_sha256  $1/kind" | sha256sum -c -
  chmod +x "$1/kind"
  kind_bin=$1/kind
  kind_node_image=ghcr.io/cybermonklabs/legion/ci@sha256:a1ed56cfb0e7b93589bdf97c8cd566405a265939e3620fc4f5de89adff580ae5
}

kind_sandbox_create() {
  kind_cluster=$1 kind_context=kind-$1 kind_kubeconfig=$2/kubeconfig kind_node=$1-control-plane kind_agents_node=
  local host_kmsg mounts='' config='' roles=control-plane role
  if [ -n "${4:-}" ]; then roles+=' worker' kind_agents_node=$1-worker; fi
  if [ -n "${3:-}" ]; then
    mounts+="
      - hostPath: $3
        containerPath: /var/local-path-provisioner"
  fi
  kind_sandbox_capture 300 docker run --rm --name "$kind_cluster-dev-probe" --cpus 0.1 --memory 64m --userns=host -v /dev:/hostdev:ro "$kind_busybox" \
    sh -c 'if [ -e /hostdev/kmsg ]; then echo present; else echo absent; fi' ||
    fail "a container could not read the Docker host's /dev"
  host_kmsg=$kind_sandbox_captured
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
  if [ -n "$mounts$kind_agents_node" ]; then
    config=$2/kind-config.yaml
    printf 'kind: Cluster\napiVersion: kind.x-k8s.io/v1alpha4\nnodes:\n' >"$config"
    for role in $roles; do
      printf '  - role: %s\n' "$role" >>"$config"
      [ -z "$mounts" ] || printf '    extraMounts:%s\n' "$mounts" >>"$config"
    done
  fi
  kind_sandbox_deadline 1200 "$kind_bin" create cluster --name "$kind_cluster" --kubeconfig "$kind_kubeconfig" --wait 180s ${kind_node_image:+--image "$kind_node_image"} ${config:+--config "$config"}
  if [ -n "$kind_agents_node" ]; then
    kind_k_within 60 taint node "$kind_node" node-role.kubernetes.io/control-plane- >/dev/null
    kind_k_within 60 taint node "$kind_agents_node" legion.dev/agents=only:NoSchedule >/dev/null
  fi
  kind_k_within 120 create namespace legion
  kind_k_within 120 get storageclass standard -o name
  local kind_version node_info
  kind_sandbox_capture 60 "$kind_bin" version || true
  kind_version=$kind_sandbox_captured
  kind_k_capture 120 get node "$kind_node" -o jsonpath='{.status.nodeInfo.kubeletVersion} {.status.allocatable.cpu} cpu {.status.allocatable.memory} memory' || true
  node_info=$kind_sandbox_captured
  note "kind $kind_version, node $node_info${3:+, local-path volumes in $3}"
}

kind_sandbox_install_agent_sandbox() {
  kind_sandbox_deadline 600 curl -fsSLo "$1/sandbox.yaml" "$kind_agent_sandbox_url"
  echo "$kind_agent_sandbox_sha256  $1/sandbox.yaml" | sha256sum -c -
  kind_k_within 120 apply -f "$1/sandbox.yaml"
  kind_k_within 360 -n agent-sandbox-system rollout status deployment/agent-sandbox-controller --timeout=300s
}

kind_sandbox_install_gvisor() {
  local node=${kind_agents_node:-$kind_node}
  kind_sandbox_deadline 600 curl -fsSLo "$1/gvisor.tar.zstd" "$kind_gvisor_url"
  echo "$kind_gvisor_sha512  $1/gvisor.tar.zstd" | sha512sum -c -
  mkdir -p "$1/gvisor"
  tar --zstd -xf "$1/gvisor.tar.zstd" -C "$1/gvisor"
  local part
  for part in runsc containerd-shim-runsc-v1 gvisor-bin; do
    kind_sandbox_deadline 300 docker cp "$1/gvisor/$part" "$node:/usr/local/bin/$part"
  done
  kind_sandbox_deadline 300 docker exec "$node" sh -c 'chown -R root:root /usr/local/bin/gvisor-bin &&
    printf "\n[plugins.\"io.containerd.grpc.v1.cri\".containerd.runtimes.runsc]\n  runtime_type = \"io.containerd.runsc.v1\"\n  pod_annotations = [\"dev.gvisor.*\"]\n" >>/etc/containerd/config.toml &&
    systemctl restart containerd'
  kind_k_within 180 wait --for=condition=Ready "node/$node" --timeout=120s
  kind_k_within 120 apply -f - <<EOF
apiVersion: node.k8s.io/v1
kind: RuntimeClass
metadata:
  name: gvisor
handler: runsc
scheduling:
  nodeSelector: {kubernetes.io/hostname: $node}
  tolerations: [{key: legion.dev/agents, operator: Exists}]
EOF
  kind_k_within 120 run gvisor-check --image="$kind_busybox" --restart=Never \
    --overrides='{"spec":{"runtimeClassName":"gvisor"}}' -- dmesg
  kind_k_within 240 wait --for=jsonpath='{.status.phase}'=Succeeded pod/gvisor-check --timeout=180s
  local kernel
  kind_k_capture 120 logs gvisor-check
  kernel=$kind_sandbox_captured
  [[ $kernel == *'Starting gVisor'* ]] || fail "a gvisor pod's kernel is not gVisor's: $kernel"
  kind_sandbox_capture 60 docker exec "$node" /usr/local/bin/runsc --version || true
  note "a runtimeClassName: gvisor pod runs under ${kind_sandbox_captured%%$'\n'*}"
  kind_k_within 120 delete pod gvisor-check --wait=false
}

kind_sandbox_memory_volumes_as_gke() {
  kind_k_within 120 apply -f - <<'EOF'
apiVersion: admissionregistration.k8s.io/v1
kind: MutatingAdmissionPolicy
metadata:
  name: gvisor-empty-dirs
spec:
  failurePolicy: Fail
  reinvocationPolicy: Never
  matchConstraints:
    resourceRules:
      - {apiGroups: [""], apiVersions: [v1], operations: [CREATE], resources: [pods]}
  matchConditions:
    - name: gvisor
      expression: object.spec.?runtimeClassName.orValue("") == "gvisor" && has(object.metadata.annotations)
  variables:
    - name: empty
      expression: object.spec.?volumes.orValue([]).filter(v, has(v.emptyDir))
  mutations:
    - patchType: JSONPatch
      jsonPatch:
        expression: |
          variables.empty.map(v, JSONPatch{op: "add",
            path: "/metadata/annotations/dev.gvisor.spec.mount." + v.name + ".type",
            value: v.emptyDir.?medium.orValue("") == "Memory" ? "tmpfs" : "bind"}) +
          variables.empty.map(v, JSONPatch{op: "add",
            path: "/metadata/annotations/dev.gvisor.spec.mount." + v.name + ".share", value: "pod"}) +
          variables.empty.map(v, JSONPatch{op: "add",
            path: "/metadata/annotations/dev.gvisor.spec.mount." + v.name + ".options", value: "rw,rprivate"})
---
apiVersion: admissionregistration.k8s.io/v1
kind: MutatingAdmissionPolicyBinding
metadata:
  name: gvisor-empty-dirs
spec:
  policyName: gvisor-empty-dirs
EOF
  local check=(run gvisor-memory --image="$kind_busybox" --restart=Never --annotations=legion.dev/check=memory --overrides='{"spec":{"runtimeClassName":"gvisor",
    "containers":[{"name":"gvisor-memory","image":"'"$kind_busybox"'","command":["mount"],"volumeMounts":[{"name":"memory","mountPath":"/memory"}]}],
    "volumes":[{"name":"memory","emptyDir":{"medium":"Memory"}}]}}')
  for _ in $(seq 60); do
    kind_k_capture 30 "${check[@]}" --dry-run=server -o jsonpath='{.metadata.annotations}'
    [[ $kind_sandbox_captured != *dev.gvisor.spec.mount.memory* ]] || break
    sleep 1
  done
  kind_k_within 120 "${check[@]}"
  kind_k_within 240 wait --for=jsonpath='{.status.phase}'=Succeeded pod/gvisor-memory --timeout=180s
  kind_k_capture 120 logs gvisor-memory
  [[ $kind_sandbox_captured == *' on /memory type tmpfs '* ]] ||
    fail "a memory volume of a gvisor pod is no tmpfs inside it, so a socket in it has two links and Claude Code refuses it: $kind_sandbox_captured"
  kind_k_within 120 delete pod gvisor-memory --wait=false
}

kind_sandbox_load_image() {
  local node
  [[ $1 == *@sha256:* ]] || fail "the image to load must be named by digest (<image>@sha256:<64 hex>), got $1"
  for node in "$kind_node" $kind_agents_node; do
    kind_sandbox_deadline 1800 docker exec "$node" crictl pull "$1" >/dev/null
  done
  kind_sandbox_capture 120 docker exec "$kind_node" crictl inspecti -o go-template --template '{{.status.size}}' "$1" || true
  note "the node's containerd holds $1: $kind_sandbox_captured bytes"
}

kind_sandbox_await_image() {
  local node=$1 image=$2
  for _ in $(seq 1 30); do
    if kind_sandbox_deadline 10 docker exec "$node" crictl inspecti "$image" >/dev/null 2>&1; then return 0; fi
    sleep 1
  done
  return 1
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
  kind_sandbox_image=
  if ! kind_sandbox_capture 60 curl -fsS "https://ghcr.io/token?scope=repository:cybermonklabs/legion-worker:pull" || ! token=$(jq -er .token <<<"$kind_sandbox_captured"); then
    echo "no anonymous pull token for ghcr.io/cybermonklabs/legion-worker" >&2
    return 1
  fi
  for tag in "test-$1" "sha-${1:0:12}"; do
    kind_sandbox_capture 60 curl -fsSI -H @- \
      -H 'Accept: application/vnd.oci.image.index.v1+json, application/vnd.oci.image.manifest.v1+json, application/vnd.docker.distribution.manifest.list.v2+json, application/vnd.docker.distribution.manifest.v2+json' \
      "https://ghcr.io/v2/cybermonklabs/legion-worker/manifests/$tag" <<<"Authorization: Bearer $token" || continue
    digest=$(tr -d '\r' <<<"$kind_sandbox_captured" | awk 'tolower($1) == "docker-content-digest:" {print $2}')
    if [[ $digest =~ ^sha256:[0-9a-f]{64}$ ]]; then
      kind_sandbox_image=ghcr.io/cybermonklabs/legion-worker@$digest
      printf '%s\n' "$kind_sandbox_image"
      return 0
    fi
  done
  return 1
}

kind_sandbox_remove_container() {
  local name=$1 said
  kind_sandbox_capture --stderr 60 docker rm -f -v "$name" || kind_sandbox_captured="docker rm -f -v $name exited $?: $kind_sandbox_captured"
  said=${kind_sandbox_captured:-docker rm -f -v $name exited 0}
  if ! kind_sandbox_capture 60 docker ps -aq --no-trunc --filter "name=^/$name\$"; then
    printf 'could not list containers, so container %s may remain; %s; remove it with: docker rm -f -v %s\n' "$name" "$said" "$name" >&2
    return 1
  fi
  if [ -n "$kind_sandbox_captured" ]; then
    printf 'container %s is still present; %s; remove it with: docker rm -f -v %s\n' "$name" "$said" "$name" >&2
    return 1
  fi
}

kind_sandbox_teardown() {
  local status=$1 evidence=$2
  kind_sandbox_stop
  [ -n "$kind_cluster" ] || return 0
  local kept=0 probe=$kind_cluster-dev-probe
  kind_sandbox_deadline 60 docker rm -f -v "$probe" >/dev/null 2>&1 || true
  if ! kind_sandbox_capture 60 docker ps -aq --no-trunc --filter "name=^/$probe\$" || [ -n "$kind_sandbox_captured" ]; then
    echo "container $probe may remain; remove it with: docker rm -f -v $probe" >&2
    kept=1
  fi
  if kind_sandbox_capture --both 60 "$kind_bin" get clusters; then
    grep -qx "$kind_cluster" <<<"$kind_sandbox_captured" || return "$kept"
  else
    echo "could not list kind clusters (${kind_sandbox_captured##*$'\n'}), so kind cluster $kind_cluster is deleted all the same" >&2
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
  if ! kind_sandbox_capture --stderr 600 "$kind_bin" delete cluster --name "$kind_cluster" --kubeconfig "$kind_kubeconfig"; then
    echo "could not delete kind cluster $kind_cluster (${kind_sandbox_captured##*$'\n'}); delete it with: $kind_bin delete cluster --name $kind_cluster" >&2
    kept=1
  elif ! kind_sandbox_capture --both 60 "$kind_bin" get clusters; then
    echo "could not list kind clusters after deleting kind cluster $kind_cluster (${kind_sandbox_captured##*$'\n'}), so it may remain; delete it with: $kind_bin delete cluster --name $kind_cluster" >&2
    kept=1
  elif grep -Fqx -- "$kind_cluster" <<<"$kind_sandbox_captured"; then
    echo "kind still lists kind cluster $kind_cluster after its delete; delete it with: $kind_bin delete cluster --name $kind_cluster" >&2
    kept=1
  fi
  return "$kept"
}
