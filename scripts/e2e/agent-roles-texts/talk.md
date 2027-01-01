# One line in one new file, and then an agent that answers

This issue checks how Legion talks to an agent.
The work is small on purpose.

Plan exactly one task, for an implementer, with `agent="implementer"`.
Do not split it, and add no other task.

The implementer:

1. adds one new file, `agent-roles/<key of this issue>.txt`, with one line: the key of this issue;

2. commits it on a branch of its own, pushes the branch and opens a pull request;

3. asks a person on this issue, with the `dispatch` command, whether the line is right.
   It does not wait for the answer;

4. reports the task as done, with that commit and that pull request, with the `dispatch` command.

After that, messages come to the implementer and to the architect.
Each one asks for one small step.
The agent does that step and nothing else.

If an earlier start of the task already pushed that branch, go on from its last commit.
Do not make the file or the pull request again.

Do nothing else.
Nobody merges the pull request.
