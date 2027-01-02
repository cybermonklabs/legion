# One call of a tool that takes 15 minutes

This issue checks that a pod stays while its agent waits long for one call of a tool.
The work is small on purpose.

Plan exactly one task, for an implementer, with `agent="implementer"`. Do not split it, and add no other task.
Copy the steps below into the task word for word, and do none of them yourself.

The implementer does these steps in this order.
Each step is a tool call of its own, and the next one starts when the one before has returned.
Run nothing in the background.

1. Run this with the tool `Bash`: `mkfifo /tmp/agent-restart-call; (setsid sh -c 'exec 3<>/tmp/agent-restart-call; sleep 930; echo done >&3; sleep 2' >/dev/null 2>&1 &)`
2. Read the file `/tmp/agent-restart-call` with the tool `Read`.
   This call returns after about 15 minutes, which is expected: wait for it, and read the file only once.
3. Add one new file, `agent-restart/<key of this issue>.txt`, with one line: the key of this issue.
   Commit it on a branch of its own, push the branch and open a pull request.
4. Report the task as done, with that commit and that pull request, with the `dispatch` command.

Do nothing else.
Nobody merges the pull request.
