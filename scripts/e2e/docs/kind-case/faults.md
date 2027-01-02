# kind-case/faults.sh

The script makes one fault of an issue's pod, or of the node that runs it, in a kind cluster.
Each fault comes from outside the pod, through `docker exec` in the container of the node or through the Kubernetes API.
[`lib/agent-restart-kind.sh`](../lib/agent-restart-kind.md) uses it.

`KIND_CASE_NODE` is the name of the node's container.
`AGENT_STAGING_NAMESPACE` is the namespace of the pods, `legion` where it is not set.
`AGENT_STAGING_CONTEXT` is the context of `kubectl`.
The node needs `runsc`, `crictl` and systemd, and the script needs `docker`, `kubectl` and `jq`.

`faults.sh FAULT on POD` begins a fault and prints one line of JSON with its time.
It fails where it does not see the fault act.
`faults.sh FAULT off POD` ends it.

- `sandbox` sends SIGSTOP to the process of the pod's gVisor sandbox, and reads that the process is stopped.

- `sandbox-paused` calls `runsc pause` for the sandbox, and reads that runsc says `paused`.

- `launcher-lock` makes the file `/tmp/launcher-lock` in the pod.
  A launcher built with [`launcher-lock.patch`](../../controls/frozen-pod/launcher-lock.patch) then takes the locks of its agents and makes `/tmp/launcher-lock-held`.
  The launcher never lets go, so this fault has no `off`.

- `create-refused` sets a quota of no pods in the namespace, asks Kubernetes for a pod to see the refusal, and deletes the pod.
  Pods that run stay.

- `old-pod-stays` puts a finalizer on the pod and deletes it, so the pod stays after its containers ended.

`faults.sh silent-node on [SECONDS]` stops the kubelet with SIGSTOP, and `silent-node-restart` stops its service.
A unit of systemd on the node lets the kubelet go again after the seconds, 120 where none are given, so the fault ends also when the script's caller dies.
These two take no pod.

`faults.sh node` prints what Kubernetes says of the node and when the kubelet last renewed its lease, and the state of the kubelet's process.
