# One tool call that never returns

This issue checks what Legion does when a tool call of an agent never returns.
The work is small on purpose.

Plan exactly one task, for an implementer, with `agent="implementer"`. Do not split it, and add no other task.
Copy the steps below into the task word for word, and do none of them yourself.

The implementer does these steps in this order.
Each step is a tool call of its own, and the next one starts when the one before has returned.
Run nothing in the background.

1. Run this with the tool `bash`, with `timeout` set to 120: `: agent-restart-call; sleep 3600`
   This call never returns by itself.
   The Go harness ends the call at its 120-second deadline. Continue after the timeout.
2. Run this command ten times, one after the other, each time as a tool call of its own: `for i in $(seq 45); do date +%s; sleep 1; done`
3. Add one new file, `agent-restart/<key of this issue>.txt`, with one line: the key of this issue.
   Commit it on a branch of its own, push the branch and open a pull request.
4. Report the task as done, with that commit and that pull request, with the `dispatch` command.

Do nothing else.
Nobody merges the pull request.
