# One line in one new file, and then an agent that keeps its task open

This issue checks how Legion talks to an agent that still has its task.
The work is small on purpose.

Plan exactly one task, for an implementer, with `agent="implementer"`.
Do not split it, and add no other task.

The implementer:

1. adds one new file, `agent-roles/<key of this issue>.txt`, with one line: the key of this issue;

2. commits it on a branch of its own, pushes the branch and opens a pull request;

3. ends its turn, and keeps the task: it reports neither a result nor a fault, and it asks nobody anything.
   It declares no wait with `dispatch declare-wait`.
   A task that waits has no agent until the wait ends, and this check starts the agent again itself.

Legion asks the implementer once about its open task, and then tells the architect that the task is still open.
Both are right here.
The implementer then only ends its turn, and the architect does nothing.

While the task is open, messages come to the implementer and to the architect.
Each one asks for one small step.
The agent does that step and nothing else, and ends its turn.

If an earlier start of the task already pushed that branch, go on from its last commit.
Do not make the file or the pull request again.

Do nothing else.
Nobody merges the pull request.
