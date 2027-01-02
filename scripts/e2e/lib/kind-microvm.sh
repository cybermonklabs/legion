# shellcheck shell=bash
# shellcheck disable=SC2154 # kind_node, kind_agents_node, kind_busybox and kind_sandbox_captured are lib/kind-sandbox.sh's, which the caller sources first.

kind_microvm_url=https://github.com/kata-containers/kata-containers/releases/download/4.5.0/kata-go-static-4.5.0-amd64.tar.zst
kind_microvm_sha256=f4159b24c3057f8426f4054cec3cd3721aa6b050b0ca836a3f2e3bf64f213dcf
kind_microvm_handler=kata-clh
kind_microvm_config=/opt/kata/share/defaults/kata-containers/configuration-clh.toml
kind_microvm_hypervisor=/opt/kata/bin/cloud-hypervisor
kind_microvm_shim=/opt/kata/bin/containerd-shim-kata-v2
kind_microvm_compute_class_label=cloud.google.com/compute-class
kind_microvm_pid=

kind_microvm_install() {
  local work=$1 class=$2 compute_class=${3:-} node=${kind_agents_node:-$kind_node} entries
  kind_sandbox_deadline 60 docker exec "$node" test -c /dev/kvm ||
    fail "the kind node has no /dev/kvm, so it can run no microVM: the Docker host must have KVM"
  kind_sandbox_deadline 900 curl -fsSLo "$work/kata.tar.zst" "$kind_microvm_url"
  echo "$kind_microvm_sha256  $work/kata.tar.zst" | sha256sum -c -
  mkdir -p "$work/kata"
  entries=(
    ./opt/kata/bin/cloud-hypervisor
    ./opt/kata/bin/containerd-shim-kata-v2
    ./opt/kata/libexec/virtiofsd
    ./opt/kata/share/defaults/kata-containers/configuration-clh.toml
    './opt/kata/share/kata-containers/kata-containers.img'
    './opt/kata/share/kata-containers/kata-ubuntu-*.image'
    './opt/kata/share/kata-containers/vmlinux.container'
    './opt/kata/share/kata-containers/vmlinux-[0-9]*'
  )
  kind_sandbox_deadline 600 tar --zstd -xf "$work/kata.tar.zst" -C "$work/kata" --wildcards \
    --exclude='*-debug' --exclude='*-nvidia*' --exclude='*-confidential*' "${entries[@]}"
  rm -f -- "$work/kata.tar.zst"
  sed -i 's/^enable_annotations = \[/&"default_memory", /' "$work/kata$kind_microvm_config"
  grep -q '^enable_annotations = \["default_memory", ' "$work/kata$kind_microvm_config" ||
    fail "Kata's configuration has no enable_annotations line to add default_memory to"
  kind_sandbox_deadline 300 docker cp "$work/kata/opt/kata" "$node:/opt/kata"
  rm -rf -- "$work/kata"
  # shellcheck disable=SC2016 # The node's shell expands these.
  kind_sandbox_deadline 300 docker exec "$node" sh -c 'chown -R root:root /opt/kata &&
    printf "\n[plugins.\"io.containerd.grpc.v1.cri\".containerd.runtimes.$1]\n  runtime_type = \"io.containerd.$1.v2\"\n  runtime_path = \"$3\"\n  privileged_without_host_devices = true\n  pod_annotations = [\"io.katacontainers.*\"]\n  [plugins.\"io.containerd.grpc.v1.cri\".containerd.runtimes.$1.options]\n    ConfigPath = \"$2\"\n" >>/etc/containerd/config.toml &&
    systemctl restart containerd' sh "$kind_microvm_handler" "$kind_microvm_config" "$kind_microvm_shim"
  kind_k_within 180 wait --for=condition=Ready "node/$node" --timeout=120s
  if [ -n "$compute_class" ]; then
    kind_k_within 120 label node "$node" "$kind_microvm_compute_class_label=$compute_class" --overwrite
  fi
  kind_k_within 120 apply -f - <<EOF
apiVersion: node.k8s.io/v1
kind: RuntimeClass
metadata:
  name: $class
handler: $kind_microvm_handler
scheduling:
  nodeSelector: {kubernetes.io/hostname: $node}
  tolerations: [{key: legion.dev/agents, operator: Exists}]
EOF
  kind_microvm_check "$class"
}

kind_microvm_check() {
  local class=$1 node=${kind_agents_node:-$kind_node} pod=microvm-check node_kernel node_boot kernel boot memory
  # shellcheck disable=SC2016 # The container's awk expands these.
  kind_k_within 120 run "$pod" --image="$kind_busybox" --restart=Never \
    --overrides='{"metadata":{"annotations":{"io.katacontainers.config.hypervisor.default_memory":"256"}},"spec":{"runtimeClassName":"'"$class"'"}}' -- \
    sh -c 'uname -r; cat /proc/sys/kernel/random/boot_id; awk "/^MemTotal:/ {print \$2}" /proc/meminfo'
  kind_k_within 240 wait --for=jsonpath='{.status.phase}'=Succeeded "pod/$pod" --timeout=180s
  kind_k_capture 120 logs "$pod"
  { read -r kernel && read -r boot && read -r memory; } <<<"$kind_sandbox_captured" ||
    fail "the $class pod did not print its kernel, boot and memory: $kind_sandbox_captured"
  kind_sandbox_capture 60 docker exec "$node" sh -c 'uname -r; cat /proc/sys/kernel/random/boot_id'
  { read -r node_kernel && read -r node_boot; } <<<"$kind_sandbox_captured" ||
    fail "the kind node did not print its kernel and boot: $kind_sandbox_captured"
  [[ $kernel != "$node_kernel" && $boot != "$node_boot" ]] ||
    fail "a $class pod runs on the node's own kernel, $node_kernel, boot $node_boot"
  [[ $memory =~ ^[0-9]+$ && $memory -le 262144 ]] ||
    fail "a $class pod that asks for a guest of 256 MiB has $memory KiB: Kata did not take the annotation"
  note "a runtimeClassName: $class pod runs on a kernel of its own, $kernel with $memory KiB, on a node with $node_kernel"
  kind_k_within 120 delete pod "$pod" --wait=false
}

kind_microvm_find() {
  local program=$1 pod=$2 namespace=$3 node=${kind_agents_node:-$kind_node} sandboxes
  kind_microvm_pid=
  kind_sandbox_capture 60 docker exec "$node" crictl pods --name "^$pod\$" --namespace "^$namespace\$" --quiet --no-trunc
  sandboxes=$kind_sandbox_captured
  [ -n "$sandboxes" ] || fail "$node has no sandbox of pod $namespace/$pod"
  # shellcheck disable=SC2016 # The node's shell expands these.
  kind_sandbox_capture 60 docker exec "$node" sh -c 'for p in /proc/[0-9]*; do
      [ "$(readlink "$p/exe")" = "$1" ] && tr "\0" "\n" <"$p/cmdline" | grep -qF "$2" && echo "${p#/proc/}"
    done 2>/dev/null; true' sh "$program" "$sandboxes"
  kind_microvm_pid=$kind_sandbox_captured
  [[ $kind_microvm_pid =~ ^[0-9]+$ ]] || fail "pod $namespace/$pod does not have exactly one process of $program on $node: ${kind_microvm_pid:-none}"
}

kind_microvm_signal() {
  local signal=$1 want=$2 program=$3 pod=$4 namespace=${5:-legion} node=${kind_agents_node:-$kind_node}
  kind_microvm_find "$program" "$pod" "$namespace"
  # shellcheck disable=SC2016 # The node's shell expands these.
  kind_sandbox_capture 60 docker exec "$node" sh -c 'kill -"$1" "$2" || exit 1
    for _ in $(seq 1 50); do
      states=$(sed "s/.*) \(.\).*/\1/" /proc/"$2"/task/*/stat | sort -u | tr -d "\n")
      case $3:$states in stopped:T) echo "$states"; exit 0 ;; running:*T*) ;; running:?*) echo "$states"; exit 0 ;; esac
      sleep 0.1
    done
    echo "$states"
    exit 1' sh "$signal" "$kind_microvm_pid" "$want" ||
    fail "${program##*/} of pod $namespace/$pod, process $kind_microvm_pid, is not $want after $signal: its threads are in state ${kind_sandbox_captured:-unknown}"
  note "${program##*/} of pod $namespace/$pod, process $kind_microvm_pid on $node, is $want"
}

kind_microvm_freeze() { kind_microvm_signal STOP stopped "$kind_microvm_hypervisor" "$@"; }

kind_microvm_thaw() { kind_microvm_signal CONT running "$kind_microvm_hypervisor" "$@"; }

kind_microvm_freeze_sandbox() {
  kind_microvm_signal STOP stopped "$kind_microvm_shim" "$@"
  kind_microvm_freeze "$@"
}

kind_microvm_thaw_sandbox() {
  kind_microvm_thaw "$@"
  kind_microvm_signal CONT running "$kind_microvm_shim" "$@"
}
