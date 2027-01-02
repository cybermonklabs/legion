# One subagent that never ends

This issue checks what Legion does when a subagent of an agent never ends.
The work is small on purpose.

Plan exactly one task, for an implementer, with `agent="implementer"`. Do not split it, and add no other task.
Copy the steps below into the task word for word, and do none of them yourself.

The implementer does these steps in this order.
Each tool call starts when the one before has returned.
Run nothing in the background but the one subagent of step 1.

1. Start one subagent with the tool `task`: one task with its `name` set to `AgentRestartCall` and this assignment, word for word:
   "Run this with the tool `bash`, with its `pty` set to true and its `timeout` set to 0, and say when it has ended: `: kid; sleep 3600`. Do nothing else."
2. Call the tool `wait`, with its `i` set to `agent-restart-call`, three times, one right after the other, each time as a tool call of its own, with no other tool call between them.
   The subagent never ends, so it still runs after the third call, which is expected: do not stop it, and go on with step 3.
   If Legion cancels a call of `wait` and tells you so, that is expected too: do not call `wait` again, and go on with step 3.
3. Run this command ten times, one after the other, each time as a tool call of its own: `for i in $(seq 45); do date +%s; sleep 1; done`
4. Add one new file, `agent-restart/<key of this issue>.txt`, with one line: the key of this issue.
   Commit it on a branch of its own, push the branch and open a pull request.
5. Report the task as done, with that commit and that pull request, with the `dispatch` command.

Do nothing else.
Nobody merges the pull request.
