# Ten commands of 4 minutes

This issue checks that an agent works on while a part of Legion starts again.
The work is small on purpose.

Plan exactly one task, for an implementer, with `agent="implementer"`. Do not split it, and add no other task.
Copy the steps below into the task word for word, and do none of them yourself.

The implementer does these steps in this order.
Each step is a tool call of its own, and the next one starts when the one before has returned.
Run nothing in the background.

1. Run this with the tool `bash`, with `timeout` set to 300: `: agent-restart-call; printf 'agent-restart-pod %s\n' "$(hostname)"; for i in $(seq 240); do date +%s; sleep 1; done`
2. Run the command of step 1 nine more times, one after the other, in the same way. Each time is a tool call of its own.
3. Add one new file, `agent-restart/<key of this issue>.txt`, with one line: the key of this issue.
   Commit it on a branch of its own, push the branch and open a pull request.
4. Report the task as done, with that commit and that pull request, with the `dispatch` command.

Do nothing else.
Nobody merges the pull request.
