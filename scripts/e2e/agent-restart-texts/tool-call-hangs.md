# One tool call that never returns

This issue checks what Legion does when a tool call of an agent never returns.
The work is small on purpose.

Plan exactly one task, for an implementer, with `agent="implementer"`. Do not split it, and add no other task.
Copy the steps below into the task word for word, and do none of them yourself.

The implementer does these steps in this order.
Each step is a tool call of its own, and the next one starts when the one before has returned.
Run nothing in the background.

1. Run this with the tool `Bash`: `mkfifo /tmp/agent-restart-call; (setsid sh -c 'exec sleep 3600 3<>/tmp/agent-restart-call' >/dev/null 2>&1 &)`
2. Read the file `/tmp/agent-restart-call` with the tool `Read`.
   This call never returns by itself.
   Legion cancels it and tells you so, which is expected: do not read the file again, and go on with step 3.
3. Run this with the tool `Bash` and its `timeout` of 540000: `for i in $(seq 480); do date +%s; sleep 1; done`
4. Add one new file, `agent-restart/<key of this issue>.txt`, with one line: the key of this issue.
   Commit it on a branch of its own, push the branch and open a pull request.
5. Report the task as done, with that commit and that pull request, with the `dispatch` command.

Do nothing else.
Nobody merges the pull request.
