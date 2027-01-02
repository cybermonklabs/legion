**Outcome:** One command now shows whether Legion stops trying when each new pod of an issue freezes, and whether the controller is told once, with what it needs to act.

**Why:** INFRA-8609's check `c-frozen-pod` asks for a pod that cannot start, also when the project had no controller at that moment. No script could plant either fault.

**Change:**
- `agent-restart.sh --case frozen-pod --run cannot-start` pauses each new pod of the issue until the daemon stops. It then restarts the daemon and gives the controller's order with `legion controller delete-pod`.
- `--run no-controller` does the same while the controller's pod is silent, and gives the order with `legion controller retry --issue`.
- The judge fails when the daemon starts more pods than `launch_failure_limit`, when the controller gets no notice or a second one, when the notice lacks the issue, the pod, the node or the last error, and when the agent does not go on with the same task in the same conversation.
- The judge prints UNKNOWN when it read nothing, or when the controller can have acted by itself.
- Each frozen-pod run also takes `--program omp`.

**Proven by:** SELFTEST_AND_FLOWS

**Not proven:** No run on real pods yet. The runs above use a stand-in for the daemon, the pods and Envoy. The first real run is on a kind cluster with gVisor.

Checks: `dispatch results --issue INFRA-8609`, head HEAD_COMMIT

## Verification

VERIFICATION
