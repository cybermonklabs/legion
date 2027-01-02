# lib/kind-microvm.sh

Kata Containers with Cloud Hypervisor in the node of a kind cluster, so that a pod runs in a microVM with a kernel of its own.
[`kind-case.sh`](../kind-case.md) and [`kind-case/microvm-fault.sh`](../kind-case/microvm-fault.md) source it.

```sh
. "$root/scripts/e2e/lib/kind-sandbox.sh"     # sourced, never run
. "$root/scripts/e2e/lib/kind-microvm.sh"
```

The caller defines `note` and `fail`, as for [`lib/kind-sandbox.sh`](./kind-sandbox.md#libkind-sandboxsh), and creates the cluster with that library.
The Docker host needs KVM: the node is privileged, so it has the host's `/dev/kvm`.
A GitHub-hosted `ubuntu-24.04` runner has it.

In a cluster with a node for the agents (`kind_agents_node`), each function acts on that node.

- `kind_microvm_install WORK CLASS [COMPUTE_CLASS]`

  installs the release of Kata Containers 4.5.0 with the Go runtime, pinned by sha256, into the node's `/opt/kata`, and adds the handler `kata-clh` to its containerd.
  It makes the RuntimeClass `CLASS` for that handler, and gives the node the label `cloud.google.com/compute-class=COMPUTE_CLASS` where that is given.
  Then it calls `kind_microvm_check CLASS`

- `kind_microvm_check CLASS`

  runs one pod under `CLASS` and fails where the pod has the node's kernel release or the node's boot ID.
  The pod asks for a guest of 256 MiB with the annotation `io.katacontainers.config.hypervisor.default_memory`, and the check fails where the guest has more

- `kind_microvm_freeze POD [NAMESPACE]` and `kind_microvm_thaw POD [NAMESPACE]`

  send SIGSTOP and SIGCONT to the hypervisor of the pod, in the node's process space, and fail where its threads do not stop or go on.
  `NAMESPACE` is `legion` where it is not given.
  `kind_microvm_pid` is then the process

- `kind_microvm_freeze_sandbox POD [NAMESPACE]` and `kind_microvm_thaw_sandbox POD [NAMESPACE]`

  do the same with the hypervisor and with the shim, the process of Kata on the node that watches the hypervisor

## Two kinds of freeze

The shim asks the hypervisor every few seconds whether it answers.
About 20 seconds after only the hypervisor stopped, the shim ends the sandbox, and the kubelet starts the container again in the same pod.
So `kind_microvm_freeze` ends by itself, and a thaw helps only within the first 10 seconds.

With the shim stopped too, nobody ends the sandbox.
The pod then stays in the cluster after it was deleted, as a gVisor pod does whose sandbox is stopped, because containerd gets no answer from the shim.

Each time below counts from the freeze, or from the deletion where the column says so.
The pods had a readiness probe over HTTP each 5 seconds with 3 failures, a grace of 60 seconds, and busybox.
Each case ran three times, except those marked "once".

| Stopped | `ready: false` after | The pod after its deletion | Run |
| --- | --- | --- | --- |
| microVM, hypervisor | 19.8 to 20.3 s | gone in 0.6 to 1.2 s | [`asked`](https://github.com/cybermonklabs/legion/actions/runs/53243651860) |
| microVM, hypervisor, deleted at once | not read | gone in 20.3 to 20.8 s | the same, `early` |
| microVM, hypervisor and shim, once | 19.7 s | still there after 600 s | the same, `shim` |
| gVisor, sandbox | 20.0 s | still there after 600 s | the same, `asked` |
| gVisor, sandbox, deleted at once | not read | still there after 600 s | the same, `early` |

With the probe of an issue pod, each 10 seconds with 30 failures, and no deletion:

- A microVM whose hypervisor stopped was not ready after 21.1 to 21.5 seconds, because its container had ended, and ready again after 29.9 to 30.2 seconds in the same pod.

- A gVisor pod whose sandbox stopped was not ready after 302.9 to 303.1 seconds, and did not become ready again.

`kubectl delete --force --grace-period=0` takes a stopped gVisor pod out of the API server at once, and a new pod can then use the same volume.
The process of the old sandbox stays on the node with that volume, and nothing tells Kubernetes of it ([the run, once](https://github.com/cybermonklabs/legion/actions/runs/53247512934)).

## What an issue pod in a microVM asks for

The keys are those of `runtime.kubernetes.sandbox.microvm`.

| Key | In a kind cluster |
| --- | --- |
| `compute_class` | The node has the label `cloud.google.com/compute-class`; it has no taint for it. |
| `runtime_class` | `kind_microvm_install` makes the RuntimeClass with the name of the caller. |
| `default_memory` | Kata takes the annotation, because the library adds `default_memory` to the annotations that its configuration allows. |
| `storage_class` | kind's `standard` class serves it. Kata gives the volume to the guest over virtiofs. |
| `keep_volume` | Not tried. |
| `block_work`, and `sandbox.virtual` | No: they need a raw block volume, and the provisioner of `standard` makes none. |
| `metadata` | No: the launcher exchanges the pod's token at Google's token service. |

The image probe and the pods of the repository cache run under the RuntimeClass `gvisor` also where the issue pods are microVMs, so such a cluster needs `kind_sandbox_install_gvisor` too.

## Limits

- The hypervisor runs on KVM of the Docker host, which on a hosted runner is itself a virtual machine.

- The library installs no other hypervisor and no other handler of Kata.
