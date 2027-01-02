# lib/agent-restart-bar.sh

It holds the runs of `agent-restart.sh --case frozen-pod` in which the program of one agent cannot start, while the launcher of its pod answers.

As soon as the pod runs, the script lets a loop in it end the program of that agent at each start.
After `launch_failure_limit` failed starts, and not before, the agent's owner must get exactly one notice that names the issue.

|Run|Whose program ends|Who gets the notice|
|---|---|---|
|`worker-fails`|The implementer|The architect of the issue|
|`architect-fails`|The architect of a top issue|The controller, with the last error|
|`child-architect-fails`|The architect of a child issue|The architect of the parent|

Nobody else may get one.
In `architect-fails` the daemon also writes one to the architect itself, which cannot read it, and the script lets that pass.
In `child-architect-fails` the script makes the child when the architect of the parent runs, and cleans it up before the parent.
The two runs of an architect need a project where the architect is in `acp_roles`; where it is not, the script exits 3.

The script waits 25 minutes for the notice, and 150 seconds more for a second one.
It says UNKNOWN when no message about the issue came through the door of Envoy, when the pod was replaced, or when nobody was told and fewer starts than the limit were ended.
