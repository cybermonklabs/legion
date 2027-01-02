# One line in one new file, and a wait before the report

This issue checks how Legion carries a declared wait. The work is small on purpose.

Plan exactly one task, for an implementer, with `agent="implementer"`. Do not split it, and add no other task.

The implementer:

1. adds one new file, `agent-report/<key of this issue>.txt`, with one line: the key of this issue;
2. commits it on a branch of its own, pushes the branch and opens a pull request;
3. declares one wait with `dispatch declare-wait --waiting-on "the end of the test wait" --wake-at <25 minutes from now, in RFC 3339> --no-own-job`, and ends its turn. It declares the wait one time, also when the command says that Dispatch gave no answer;
4. when it hears that the wait is over, or when it starts again, reports the task as done, with that commit and that pull request, with the `dispatch` command.

If an earlier start of the task already pushed that branch, go on from its last commit. Do not make the file or the pull request again, and declare no second wait.

Do nothing else. Nobody merges the pull request.
