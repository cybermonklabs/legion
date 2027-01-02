# One command of the architect that never ends

This issue checks what Legion does when a command of the architect never ends.
The work is small on purpose.

Before you plan anything, do this step yourself, as the architect, with the tool `exec_command` itself, not in a script of `exec`, and with its `yield_time_ms` set to 30000.

Run this: `: agent-restart-call; tail -f /dev/null`
It does not end, and `exec_command` gives you an answer after 30 seconds all the same.
This one command stays as it is: do not ask for the rest of it, do not stop it, and go on with the plan.

Then plan exactly one task, for an implementer, with `agent="implementer"`. Do not split it, and add no other task.
Copy the steps below into the task word for word, and do none of them yourself.

The implementer does these steps in this order.
The next step starts when the command of the one before has ended.
Run each command with the tool `exec_command` itself, not in a script of `exec`, with its `yield_time_ms` set to 30000 and without `max_output_tokens`.
Where a command still runs after that, ask for the rest of it with the tool `write_stdin`, with empty `chars` and its `yield_time_ms` set to 30000, again and again until the command has ended.

1. Run this command ten times, one after the other, each time as a call of its own: `for i in $(seq 45); do date +%s; sleep 1; done`
2. Add one new file, `agent-restart/<key of this issue>.txt`, with one line: the key of this issue.
   Commit it on a branch of its own, push the branch and open a pull request.
3. Report the task as done, with that commit and that pull request, with the `dispatch` command.

Do nothing else.
Nobody merges the pull request.
