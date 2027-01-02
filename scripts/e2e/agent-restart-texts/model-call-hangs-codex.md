# One call of the model that takes long

This issue checks what Legion does when a call of the model takes long or never ends.
The work is small on purpose.

Plan exactly one task, for an implementer, with `agent="implementer"`. Do not split it, and add no other task.
Copy the steps below into the task word for word, and do none of them yourself.
Write nowhere what the command of step 1 prints, because the check begins at the first request to a model that holds it.

The implementer does these steps in this order.
The next step starts when the command of the one before has ended.
Run nothing in the background.
Run each command with the tool `exec_command` itself, not in a script of `exec`, with its `yield_time_ms` set to 30000 and without `max_output_tokens`.
Where a command still runs after that, ask for the rest of it with the tool `write_stdin`, with empty `chars` and its `yield_time_ms` set to 30000, again and again until the command has ended.

1. Run this: `echo "agent-restart-ready-$((20 + 22))"`
   After it, Legion may cancel a call of your model and tell you so, which is expected: go on with step 2.
2. Run this command ten times, one after the other, each time as a call of its own: `for i in $(seq 45); do date +%s; sleep 1; done`
3. Add one new file, `agent-restart/<key of this issue>.txt`, with one line: the key of this issue.
   Commit it on a branch of its own, push the branch and open a pull request.
4. Report the task as done, with that commit and that pull request, with the `dispatch` command.

Do nothing else.
Nobody merges the pull request.
