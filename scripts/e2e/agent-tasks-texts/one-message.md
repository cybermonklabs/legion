# Two small files, one after the other

This issue checks how Legion tells an agent that a task waits. The work is small on purpose.

Plan exactly two tasks, both for the same implementer, with `agent="implementer"`. The second one starts after the first one is done. Add no other task.

The first task of the implementer:

1. adds one new file, `agent-tasks/<key of this issue>.txt`, with one line: `first`;
2. commits it on a branch of its own, pushes the branch and opens a pull request;
3. reports the task as done, with that commit and that pull request, with the `dispatch` command.

The second task of the implementer:

1. adds the line `second` to the same file on the same branch, commits it and pushes the branch;
2. reports the task as done, with that commit and the same pull request, with the `dispatch` command.

If an earlier start of a task already pushed its commit, go on from there. Do not do it again.

Do nothing else. Nobody merges the pull request.
