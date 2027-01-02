# lib/agent-restart-bar.sh

It holds the runs of `agent-restart.sh --case frozen-pod` in which the program of one agent cannot start, while the launcher of its pod answers.

As soon as the pod runs, the script lets a loop in it end the program of that agent at each start.
After `launch_failure_limit` failed starts, and not before, the agent's owner must get a notice that names the issue.

|Run|Whose program ends|Who gets the notice|How often|
|---|---|---|---|
|`worker-fails`|The implementer|The architect of the issue|At most once for each `launch_failure_limit` starts|
|`architect-fails`|The architect of a top issue|The controller, with the last error|Once|
|`child-architect-fails`|The architect of a child issue|The architect of the parent|At most once for each `launch_failure_limit` starts|

Nobody else may get one.
The architect of the issue can order its worker again after the notice.
That order lifts the limit of the hour, so the daemon starts the worker again, and tells the architect again when those starts fail too.
Of an architect, only a notice that an agent died (`worker-died`) counts.
The controller may get no other message about the issue, whatever its kind, except a request of an architect to it (`architect-escalation`).
In `architect-fails` the daemon also writes one to the architect itself, which cannot read it, and the script lets that pass.
In `child-architect-fails` the script makes the child when the architect of the parent runs, and cleans it up before the parent.
The two runs of an architect need a project where the architect is in `acp_roles`; where it is not, the script exits 3.

The script watches for 150 seconds after the last notice to the owner, and until no start came for 2 minutes, for at most 25 minutes.
The daemon waits at most 64 seconds between two starts, and after `launch_failure_limit` failures it makes the next one when the oldest of them is an hour old.
Where a daemon goes on before that, the script watches until 150 seconds after twice the limit, where a second notice would come, also past the 25 minutes.
It says UNKNOWN when no message about the issue came through the door of Envoy, when the pod was replaced, when the program that it ended is not the one of `--program`, when a notice has no answer of Envoy yet, when nobody was told and fewer starts than the limit were ended, or when the daemon still started the agent at the end of the watch and fewer than twice the limit were ended.
