# kind-case/microvm-fault.sh

The script freezes the microVM of an issue's pod in a kind cluster, from the container of the node.
[`lib/agent-restart-microvm.sh`](../lib/agent-restart-microvm.md) uses it.

`KIND_CASE_NODE` is the name of the container of the node that runs the pod.
`AGENT_STAGING_NAMESPACE` is the namespace of the pod, `legion` where it is not set.
The script needs `docker` and `jq`, and a node on which [`lib/kind-microvm.sh`](../lib/kind-microvm.md) installed Kata Containers.

`microvm-fault.sh FAULT on POD` begins a fault and prints one line of JSON with its time and the process of the hypervisor.
It fails where it does not see the processes stop.
`microvm-fault.sh FAULT off POD` ends it.

- `microvm-hypervisor` stops the hypervisor alone.
  Kata's shim then ends the sandbox after about 20 seconds, and the kubelet starts the container again in the same pod.

- `microvm-sandbox` stops the hypervisor and the shim, so the pod stays frozen until `off`.
