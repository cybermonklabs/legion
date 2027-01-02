# Two small files, with the first report in the middle of a turn

This issue checks that a message and a new task reach an agent while it works.
The work is small on purpose.

Plan exactly two tasks, named `first` and `second`, both for the same implementer, with `agent="implementer"`.
Neither waits for the other, so give them no dependency.
Add no other task.

The task `first` of the implementer:

1. adds one new file, `agent-tasks/<key of this issue>.txt`, with one line: `first`, commits it on a branch of its own, pushes the branch and opens a pull request;

2. runs the command `sleep 100`;

3. runs the command `sleep 6`;

4. reports the task `first` as done, with that commit and that pull request, with one `dispatch` command;

5. runs the command `sleep 6` eight times, one after the other, in the same turn as the report, each time with its number behind it, as in `sleep 6 # 1`;

6. ends its turn with one short sentence.

Each command of the steps 2 to 5 is a shell command of its own, in the foreground, with a time limit of at least 120 seconds and with nothing else before or after it.
The waiting after the report is the purpose of this issue: do not leave one out, do not join the commands and do not run them in the background.
Run each `sleep 100` command in the foreground: where the shell tool has the option `pty`, set its `pty` to true and its `timeout` to 150, and if the program moves the command to the background all the same, wait for its end in the same turn.
Copy this rule into each task that has such a command.

A message can arrive in between.
Do what it says, and then go on with the next step.
When it says that another task waits, finish all the steps of `first` before you start that task.

The task `second` of the implementer:

1. adds the line `second` to the same file on the same branch, commits it and pushes the branch;

2. reports the task as done, with that commit and the same pull request, with the `dispatch` command.

If an earlier start of a task already pushed its commit, go on from there.
Do not do it again.

Do nothing else.
Nobody merges the pull request.
