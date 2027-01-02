# One line in one new file, and then an agent that waits with its task open

This issue checks how Legion talks to an agent that still has its task.
The work is small on purpose.

Plan exactly one task, for an implementer, with `agent="implementer"`.
Do not split it, and add no other task.

The implementer:

1. adds one new file, `agent-roles/<key of this issue>.txt`, with one line: the key of this issue;

2. commits it on a branch of its own, pushes the branch and opens a pull request;

3. asks a person on this issue, with the `dispatch` command, whether the line is right, and ends its turn.
   Nobody answers for a long time, and that is right;

4. reports the task as done only after a person answered that question.
   Until then it keeps the task, and reports neither a result nor a fault.

While the implementer waits, messages come to it and to the architect.
Each one asks for one small step.
The agent does that step and nothing else, and ends its turn.
Such a message is not the answer to the question.

If an earlier start of the task already pushed that branch, go on from its last commit.
Do not make the file, the pull request or the question again.

Do nothing else.
Nobody merges the pull request.
