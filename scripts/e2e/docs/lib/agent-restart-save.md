# lib/agent-restart-save.sh

It holds the runs of `agent-restart.sh --case save-failure`, in which the door `store` of the pass-through refuses each connection from the pods of an issue.
So no agent of the issue can save its conversation outside its pod, and every other part of Legion works.

|Run|Whose saves fail, and for how long|Who gets the notice|
|---|---|---|
|`save-fails`|One implementer, for 30 seconds and then for 3 minutes|Nobody after the 30 seconds, and then the architect of the issue|
|`six-saves-fail`|Three implementers in each of two issues, for 3 minutes|The controller, and no architect|

The owner must get exactly one notice, with the name of each agent and the error of the store, and nobody else may get one.
The script compares whole names, because the name of one agent can begin the name of another.
A notice is each message that says that a conversation is not saved outside its pod, whatever its kind, except a request of an architect to the controller (`architect-escalation`).
The architect shares the pod, so its own conversation can fail too, and a notice about that one passes.
In `save-fails` it must come within 2 minutes after the first refusal.
When Envoy does not answer the first sending and takes a later one, the time of the first counts, because Envoy can have taken that one too.

The script reads every five seconds how many connections the door refused.
At its start the fault also cuts the connections that are open, and one of these may have carried no save.
So a refusal counts only from the second reading on, and the script takes it to be as old as the reading before.

The agent runs 200 short commands, each a call of its own, so that new lines of its conversation wait for a save at each moment.
Each fault starts only when as many of these commands run at one moment as the issue has agents, so each agent then has a result to save.
An agent that only waits has nothing to save, and nobody is told about it.
The script cannot read the conversation of Codex, so with `--program codex` a FAIL that the owner was not told can also mean that an agent did not work.
The text for Codex gives each command a `yield_time_ms` above its 10 seconds, because `exec_command` otherwise answers while the command still runs.
The pods must reach the database of the conversations through the door `store`; where they do not, no refusal is counted and the script says UNKNOWN.
It also says UNKNOWN when no message about the issue came through the door of Envoy, when a notice has no answer of Envoy yet, when fewer agents ran than the run needs, when not every agent is at work before each fault, when one of them ran another program than `NAME`, when an agent ended its task or started again, or when the refusals lasted less than 2 minutes.
With `--program codex` it only refuses an agent whose program is Claude Code or Oh My Pi, because nothing names the program of Codex.

`six-saves-fail` makes a second issue in `DIR/second` with the same text and plan, and it cleans up both.
Its judge does not say which of the six agents had a save refused, since the door counts for a whole pod.
