# Four commands of 4 minutes

This issue checks that an agent works on while a part of Legion starts again.
The work is small on purpose.

Plan exactly one task, for an implementer, with `agent="implementer"`. Do not split it, and add no other task.
Copy the steps below into the task word for word, and do none of them yourself.

The implementer does these steps in this order.
Each step is a tool call of its own, and the next one starts when the one before has returned.
Run nothing in the background.

1. Run this with the tool `bash`, with its `pty` set to true and its `timeout` set to 300: `: agent-restart-call; for i in $(seq 240); do date +%s; sleep 1; done`
2. Run the command of step 1 again, in the same way.
3. Run the command of step 1 a third time, in the same way.
4. Run the command of step 1 a fourth time, in the same way.
5. Add one new file, `agent-restart/<key of this issue>.txt`, with one line: the key of this issue.
   Commit it on a branch of its own, push the branch and open a pull request.
6. Report the task as done, with that commit and that pull request, with the `dispatch` command.

Do nothing else.
Nobody merges the pull request.
