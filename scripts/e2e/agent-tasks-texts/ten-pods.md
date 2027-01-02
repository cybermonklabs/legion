# One line in one new file, in a pod that is replaced

This issue checks that an agent gets its task also when its pod was replaced many times before. The work is small on purpose.

Plan exactly one task, for an implementer, with `agent="implementer"`. Do not split it, and add no other task.

The implementer:

1. adds one new file, `agent-tasks/<key of this issue>.txt`, with one line: the key of this issue;
2. commits it on a branch of its own, pushes the branch and opens a pull request;
3. reports the task as done, with that commit and that pull request, with the `dispatch` command.

When the implementer says that its task cannot be read, or its pod goes away, do nothing: that is part of the check. Do not cancel the task, do not plan it again and do not ask a person.

Do nothing else. Nobody merges the pull request.
