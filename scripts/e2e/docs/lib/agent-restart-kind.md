# lib/agent-restart-kind.sh

[`agent-restart.sh`](../agent-restart.md) sources this file.
It holds the runs of the case `frozen-pod` whose fault comes from outside the pod, their judge and its self-test.
[`kind-case/faults.sh`](../kind-case/faults.md) makes each fault, so the runs exist only on a copy of the system in a kind cluster.
Where `KIND_CASE_NODE` is not set, each of them makes no issue and exits 3.

Each fault begins one minute after a command of the agent began.
The script looks at the pod about every 5 seconds, and says UNKNOWN when it saw nothing for more than a minute.

| Run | Fault |
| --- | --- |
| `sandbox` | The process of the gVisor sandbox gets SIGSTOP. |
| `sandbox-paused` | `runsc pause` stops the sandbox. |
| `launcher-lock` | The launcher takes the locks that the requests of the daemon need, and never lets them go. |
| `silent-node` | The kubelet is stopped with SIGSTOP for 130 seconds. |
| `silent-node-restart` | The kubelet is down for 130 seconds and then starts again. |
| `create-refused` | Kubernetes refuses each new pod, and then the pod of the issue is deleted. |
| `old-pod-stays` | The pod of the issue is deleted and does not go away. |

## The launcher does not answer

In `sandbox`, `sandbox-paused` and `launcher-lock`, Kubernetes must mark the launcher's container as not ready within 6 minutes.
The daemon must end the pod within 30 seconds after that.
The new pod may not be there before the old one is gone, and nobody may write to the agent or be told.
The agent must go on with the same task in the same conversation, and its first request must say that a turn was interrupted.
The daemon's record of the agent must say that the launcher of that pod on that node did not answer, so the daemon ended the pod.

A kind node cannot end a pod whose sandbox is stopped: containerd gets no answer from it, so the pod stays after its delete.
In `sandbox` and `sandbox-paused` no new pod may come then, and the controller must get one notice, as below, and nobody else any.
After that notice, the script lets the sandbox go, waits until the old pod is gone, and gives the order `legion controller retry --issue` in the controller's pod.
The new pod may come only after that order, and the agent must go on there as above.

The agent works on after the launcher took its locks, so `launcher-lock` reads the first request after the daemon ended the pod.
This run needs a launcher built with [`launcher-lock.patch`](../../controls/frozen-pod/launcher-lock.patch), and says UNKNOWN with any other.

## The node says nothing

In `silent-node` and `silent-node-restart` the daemon may not replace the pod.
The same agent process must work on with the same launch, and nobody may write to it or be told.
The script reads the node's lease and its `Ready` condition during the fault.
It says UNKNOWN when neither shows at least 120 seconds of silence.
A pod that was replaced fails the run however long the node was silent.

A kubelet that starts again after such a silence marks each container as not ready until it has asked it once, which takes some seconds.
`silent-node-restart` shows that the daemon does not take that mark for a launcher that stopped answering.

## No new pod can come

In `create-refused` and `old-pod-stays`, the controller must get one notice after `launch_failure_limit` failures in a row.
The notice must name the issue, the pod, its node and the last error.
In `create-refused` there is no pod on a node, so the notice only has to say something about the node.
The script holds the agent of the controller as soon as the notice is there, because it could otherwise act by itself.
It then waits two more failures long.
The daemon sends a notice only to an agent that answers, so a second one waits while the controller is held.
So the script reads the agent and its pod, lets the controller go on, and reads what was sent 3 minutes later.
The architect may get a word of its own, and the script does not judge it.

## Controls

Each patch in `scripts/e2e/controls/frozen-pod` changes one rule of the daemon or of the launcher.
Build the copy with the patch, and the run must fail with the text.

| Patch | Run | Text of the failure |
| --- | --- | --- |
| `no-readiness-probe.patch` | `sandbox` | `the pod has no readiness probe`, and `Kubernetes did not mark the container as not ready` |
| `pod-ready-condition.patch` | `silent-node` | `the pod was replaced` |
| `no-whole-probe.patch` | `silent-node-restart` | `the pod was replaced` |
| `told-at-each-failure.patch` | `create-refused` | `the controller was told N times` |
| `told-nobody.patch` | `create-refused` | `the controller was not told` |
| `told-at-each-refused-write.patch` | `save-fails` | `the architect was told N times` |
| `refused-writes-ignored.patch` | `save-fails` | `the architect was not told` |

`launcher-lock.patch` is no control: it puts the fault of its run into the launcher, and the run must pass.
