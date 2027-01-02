# One line in one new file, and a report with a wrong pull request

This issue checks how Legion carries a report that Dispatch cannot take yet. The work is small on purpose.

Plan exactly one task, for an implementer, with `agent="implementer"`. Do not split it, and add no other task.

The implementer:

1. adds one new file, `agent-report/<key of this issue>.txt`, with one line: the key of this issue;
2. commits it on a branch of its own, pushes the branch and opens a pull request;
3. reports the task as done with the `dispatch` command, with that commit, but with the pull request number 999999 of the same repository in place of its own. This is wrong on purpose: no such pull request exists, so Dispatch keeps the report pending and gives it no final answer;
4. ends its turn, also when the command says that the number may be wrong. It does not report again.

Do nothing else. Nobody merges the pull request.
