# One small file, and a second task that nobody starts

This issue checks what Legion does when an agent reads that a task waits for it and does not start that task.
The missing start is the purpose of this issue.

Plan exactly two tasks, named `first` and `second`, both for the same implementer, with `agent="implementer"`.
`second` needs `first`.
Add no other task.

The task `first` of the implementer:

1. runs the command `sleep 100` three times, one after the other.
   Each one is a shell command of its own, in the foreground, with a time limit of at least 120 seconds and with nothing before or after it.
   Run each `sleep 100` command in the foreground: where the shell tool has the option `pty`, set its `pty` to true and its `timeout` to 150, and if the program moves the command to the background all the same, wait for its end in the same turn.
   Copy this rule into each task that has such a command.
   In this time a person writes to the implementer what it does after its report;

2. adds one new file, `agent-tasks/<key of this issue>.txt`, with one line: `first`, commits it on a branch of its own, pushes the branch and opens a pull request;

3. reports the task as done, with that commit and that pull request, with the `dispatch` command;

4. ends its turn right after that, and then does what the person wrote.

The task `second` of the implementer: run the command `echo second`, and report the task as done.

If an earlier start of `first` already pushed its commit, go on from there.
Do not do it again.

The architect does not write to the implementer.
When the architect hears that the implementer stopped, it does nothing: that is the end of the check.
It does not cancel a task, does not plan it again and does not ask a person.

Do nothing else.
Nobody merges the pull request.
