**Outcome:** One command now shows who hears of it when the program of one agent cannot start: the architect for a worker, the controller for the architect of a top issue, and the parent's architect for the architect of a child issue.

**Why:** INFRA-8609's check `c-frozen-pod` asks for an agent that cannot start while the launcher of its pod answers. No script could plant that fault for one agent alone.

**Change:**
- `agent-restart.sh --case frozen-pod` has three new runs: `worker-fails`, `architect-fails` and `child-architect-fails`. In each one a loop in the pod ends the program of that agent at each start.
- The judge fails when the right one is not told after `launch_failure_limit` starts, when it is told twice, when anybody else is told, and when the notice names the wrong role, no issue, or for the controller no last error.
- The judge says UNKNOWN when no message about the issue was seen, when the pod was replaced, or when nobody was told and fewer starts than the limit were ended.
- `agent-staging.ts` has `do ISSUE bar|unbar ROLE` and `read ISSUE barred ROLE`.

**Proven by:** the self-tests and 18 whole runs of the script on a stand-in for the daemon, the pods and Envoy. Each of the three runs was told the truth, silence, two notices, a wrong receiver, a new pod and too few starts, and each gave the exit that it must give.

**Not proven:** no run on real pods yet. The first one is on a kind cluster with gVisor.

Checks: `dispatch results --issue INFRA-8609`, head `HEAD_COMMIT`

## Verification

VERIFICATION
