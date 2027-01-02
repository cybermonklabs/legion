# One subagent that takes 5 minutes

This issue checks that Legion waits for a subagent that takes long.
The work is small on purpose.

Plan exactly one task, for an implementer, with `agent="implementer"`. Do not split it, and add no other task.
Copy the steps below into the task word for word, and do none of them yourself.

The implementer does these steps in this order.
The next step starts when the command of the one before has ended.
Run nothing in the background but the one subagent of step 1.
Run each command with the tool `exec_command` itself, not in a script of `exec`, with its `yield_time_ms` set to 30000 and without `max_output_tokens`.
Where a command still runs after that, ask for the rest of it with the tool `write_stdin`, with empty `chars` and its `yield_time_ms` set to 30000, again and again until the command has ended.

1. Start one subagent with the tool `spawn_agent`, with its `task_name` set to `agent_restart_call` and this message, word for word:
   "Run this with the tool `exec_command`, with its `yield_time_ms` set to 30000: `: kid; for i in $(seq 330); do date +%s; sleep 1; done`. Where it still runs after that, ask for the rest of it with `write_stdin`, with empty `chars` and its `yield_time_ms` set to 30000, again and again until it has ended, and then say that you are done. Do nothing else."
2. Right after that, call the tool `wait_agent` with its `timeout_ms` set to 600000, until a call of it gives you the end of the subagent, with no other tool call between.
   Then go on with step 3.
3. Run this command ten times, one after the other, each time as a call of its own: `for i in $(seq 45); do date +%s; sleep 1; done`
4. Add one new file, `agent-restart/<key of this issue>.txt`, with one line: the key of this issue.
   Commit it on a branch of its own, push the branch and open a pull request.
5. Report the task as done, with that commit and that pull request, with the `dispatch` command.

Do nothing else.
Nobody merges the pull request.
