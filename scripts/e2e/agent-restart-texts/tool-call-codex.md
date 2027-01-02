# One command that takes 15 minutes

This issue checks that a pod stays while its agent waits long for one command.
The work is small on purpose.

Plan exactly one task, for an implementer, with `agent="implementer"`. Do not split it, and add no other task.
Copy the steps below into the task word for word, and do none of them yourself.

The implementer does these steps in this order.
The next step starts when the command of the one before has ended.
Run nothing in the background.
Run each command with the tool `exec_command` itself, not in a script of `exec`, with its `yield_time_ms` set to 30000 and without `max_output_tokens`.
Where a command still runs after that, ask for the rest of it with the tool `write_stdin`, with empty `chars` and its `yield_time_ms` set to 300000, again and again until the command has ended.

1. Run this: `: agent-restart-call; sleep 930`
   It ends after about 15 minutes, which is expected: run it only once.
2. Add one new file, `agent-restart/<key of this issue>.txt`, with one line: the key of this issue.
   Commit it on a branch of its own, push the branch and open a pull request.
3. Report the task as done, with that commit and that pull request, with the `dispatch` command.

Do nothing else.
Nobody merges the pull request.
