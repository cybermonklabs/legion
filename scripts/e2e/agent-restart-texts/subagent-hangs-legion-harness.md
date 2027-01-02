# One subagent that never ends

This issue checks what Legion does when a subagent of an agent never ends.
The work is small on purpose.

Plan exactly one task, for an implementer, with `agent="implementer"`. Do not split it, and add no other task.
Copy the steps below into the task word for word, and do none of them yourself.

The implementer does these steps in this order.
Each step is a tool call of its own, and the next one starts when the one before has returned.
Run nothing in the background.

1. Call the Go harness tool `task` with `agent` set to `implementer`.
   Ask the child to run `: agent-restart-call; sleep 3600` with the `bash` tool and a timeout of 480 seconds, then end its session after the tool times out.
   The tool returns the child’s session ID. End your turn and wait for the harness to deliver that child’s completion before continuing.
2. Run this command ten times, one after the other, each time as a tool call of its own: `for i in $(seq 45); do date +%s; sleep 1; done`
3. Add one new file, `agent-restart/<key of this issue>.txt`, with one line: the key of this issue.
   Commit it on a branch of its own, push the branch and open a pull request.
4. Report the task as done, with that commit and that pull request, with the `dispatch` command.

Do nothing else.
Nobody merges the pull request.
