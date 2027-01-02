# One subagent that takes 5 minutes

This issue checks that Legion waits for a subagent that takes long.
The work is small on purpose.

Plan exactly one task, for an implementer, with `agent="implementer"`. Do not split it, and add no other task.
Copy the steps below into the task word for word, and do none of them yourself.

The implementer does these steps in this order.
Each step is a tool call of its own, and the next one starts when the one before has returned.
Run nothing in the background.

1. Start one subagent with the tool `Agent`, with `run_in_background` set to `false` and the description `agent-restart-call`.
   Its prompt is: "Run this with the tool `Bash` and its `timeout` of 420000, then say that you are done: `for i in $(seq 310); do date +%s; sleep 1; done`"
2. Run this with the tool `Bash` and its `timeout` of 540000: `for i in $(seq 480); do date +%s; sleep 1; done`
3. Add one new file, `agent-restart/<key of this issue>.txt`, with one line: the key of this issue.
   Commit it on a branch of its own, push the branch and open a pull request.
4. Report the task as done, with that commit and that pull request, with the `dispatch` command.

Do nothing else.
Nobody merges the pull request.
