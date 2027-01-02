# One tool call of the architect that never returns

This issue checks what Legion does when a tool call of the architect never returns.
The work is small on purpose.

Before you plan anything, do this step yourself, as the architect.

Run this with the tool `bash`, with `timeout` set to 120: `: agent-restart-call; sleep 3600`
This call never returns by itself.
The Go harness ends the call at its 120-second deadline. Continue after the timeout.

Then plan exactly one task, for an implementer, with `agent="implementer"`. Do not split it, and add no other task.

The implementer does these steps in this order:

1. Run this command ten times, one after the other, each time as a tool call of its own: `for i in $(seq 45); do date +%s; sleep 1; done`
2. Add one new file, `agent-restart/<key of this issue>.txt`, with one line: the key of this issue.
   Commit it on a branch of its own, push the branch and open a pull request.
3. Report the task as done, with that commit and that pull request, with the `dispatch` command.

Do nothing else.
Nobody merges the pull request.
