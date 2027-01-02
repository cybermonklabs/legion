# Two small files, one after the other, with a pause of the project

This issue checks that a task starts once when the project was paused.
The work is small on purpose.

Plan exactly two tasks, named `first` and `second`, both for the same implementer, with `agent="implementer"`.
Neither waits for the other, so give them no dependency.
Add no other task.

The task `first` of the implementer:

1. adds one new file, `agent-tasks/<key of this issue>.txt`, with one line: `first`, commits it on a branch of its own, pushes the branch and opens a pull request;

2. runs the command `sleep 100` four times, one after the other;

3. reports the task as done, with that commit and that pull request, with the `dispatch` command.

Each command of step 2 is a shell command of its own, in the foreground, with a time limit of at least 120 seconds and with nothing before or after it.
The waiting is the purpose of this issue: do not leave one out, do not join the commands and do not run them in the background.
Run each `sleep 100` command in the foreground: where the shell tool has the option `pty`, set its `pty` to true and its `timeout` to 150, and if the program moves the command to the background all the same, wait for its end in the same turn.
Copy this rule into each task that has such a command.

The task `second` of the implementer:

1. adds the line `second` to the same file on the same branch, commits it and pushes the branch;

2. reports the task as done, with that commit and the same pull request, with the `dispatch` command.

If an earlier start of a task already pushed its commit, go on from there.
Do not do it again.

Do nothing else.
Nobody merges the pull request.
