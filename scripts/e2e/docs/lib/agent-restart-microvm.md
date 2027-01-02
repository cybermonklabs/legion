# lib/agent-restart-microvm.sh

[`agent-restart.sh`](../agent-restart.md) sources this file.
It holds the two runs of the case `frozen-pod` in which the microVM of the issue's pod is frozen, their judge and its self-test.
[`kind-case/microvm-fault.sh`](../kind-case/microvm-fault.md) makes each fault.
The runs exist only on a copy of the system in a kind cluster whose agents run in microVMs: `KIND_CASE_NODE` is set and `KIND_CASE_RUNTIME` is `microvm`.
Anywhere else, each of them makes no issue and exits 3.

The fault begins one minute after a command of the agent began, as in [`lib/agent-restart-kind.sh`](./agent-restart-kind.md), whose readings these runs use.

In `microvm-hypervisor` only the hypervisor stops.
Kata then ends the sandbox by itself, and the container starts again in the same pod.
The pod may not be replaced.
The agent must go on with the same task in the same conversation within 2 minutes after the fault, and its first request must say that a turn was interrupted.
Nobody may write to the agent, and nobody may be told.

In `microvm-sandbox` the hypervisor and Kata's shim stop, so the pod stays frozen and cannot be ended.
The judge is that of the run `sandbox`: no new pod may come while the old one stays, and the controller must get one notice.
After that notice the script lets the microVM go and gives the controller's order, and the agent must go on in a new pod with the same task and conversation.
