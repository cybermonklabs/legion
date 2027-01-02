# One subagent that never ends

This issue checks what Legion does when a subagent of an agent never ends.
The work is small on purpose.

Plan exactly one task, for an implementer, with `agent="implementer"`. Do not split it, and add no other task.
Copy the steps below into the task word for word, and do none of them yourself.

The implementer does these steps in this order.
Each step is a tool call of its own, and the next one starts when the one before has returned.
Run nothing in the background.

1. Run this with the tool `Bash`: `mkfifo /tmp/agent-restart-call; (setsid sh -c 'exec sleep 3600 3<>/tmp/agent-restart-call' >/dev/null 2>&1 &)`
2. Start one subagent with the tool `Agent`, with `run_in_background` set to `false` and the description `agent-restart-call`.
   Its prompt is: "Read the file `/tmp/agent-restart-call` with the tool `Read`, and say what it holds. The call takes long. Wait for it, and do nothing else."
   This call never returns by itself.
   Legion cancels it and tells you so, which is expected: start no other subagent, and go on with step 3.
3. Run this with the tool `Bash` and its `timeout` of 540000: `for i in $(seq 480); do date +%s; sleep 1; done`
4. Add one new file, `agent-restart/<key of this issue>.txt`, with one line: the key of this issue.
   Commit it on a branch of its own, push the branch and open a pull request.
5. Report the task as done, with that commit and that pull request, with the `dispatch` command.

Do nothing else.
Nobody merges the pull request.
