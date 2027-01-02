# One subagent that takes 5 minutes

This issue checks that Legion waits for a subagent that takes long.
The work is small on purpose.

Plan exactly one task, for an implementer, with `agent="implementer"`. Do not split it, and add no other task.
Copy the steps below into the task word for word, and do none of them yourself.

The implementer does these steps in this order.
Each step is a tool call of its own, and the next one starts when the one before has returned.
Run nothing in the background.

1. Start one subagent with the tool `task`, with the `name` `AgentRestartCall`.
   Its task is: "Run this command seven times, one after the other, each time as a tool call of its own, and then say that you are done: `: agent-restart-call; for i in $(seq 45); do date +%s; sleep 1; done`"
2. Wait for the end of that subagent with the tool `wait`, and call `wait` again each time that it returns before the end.
3. Run this command ten times, one after the other, each time as a tool call of its own: `for i in $(seq 45); do date +%s; sleep 1; done`
4. Add one new file, `agent-restart/<key of this issue>.txt`, with one line: the key of this issue.
   Commit it on a branch of its own, push the branch and open a pull request.
5. Report the task as done, with that commit and that pull request, with the `dispatch` command.

Do nothing else.
Nobody merges the pull request.
