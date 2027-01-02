# Four commands of 4 minutes

This issue checks that an agent works on while a part of Legion starts again.
The work is small on purpose.

Plan exactly one task, for an implementer, with `agent="implementer"`. Do not split it, and add no other task.
Copy the steps below into the task word for word, and do none of them yourself.

The implementer does these steps in this order.
The next step starts when the command of the one before has ended.
Run nothing in the background.
Run each command with the tool `exec_command` itself, not in a script of `exec`, with its `yield_time_ms` set to 30000 and without `max_output_tokens`.
Where a command still runs after that, ask for the rest of it with the tool `write_stdin`, with empty `chars` and its `yield_time_ms` set to 30000, again and again until the command has ended.

1. Run this: `: agent-restart-call; for i in $(seq 240); do date +%s; sleep 1; done`
2. Run the command of step 1 again, in the same way.
3. Run the command of step 1 a third time, in the same way.
4. Run the command of step 1 a fourth time, in the same way.
5. Add one new file, `agent-restart/<key of this issue>.txt`, with one line: the key of this issue.
   Commit it on a branch of its own, push the branch and open a pull request.
6. Report the task as done, with that commit and that pull request, with the `dispatch` command.

Do nothing else.
Nobody merges the pull request.
