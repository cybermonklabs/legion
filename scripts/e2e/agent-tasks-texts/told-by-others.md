# A long wait in one task, while others write

This issue checks what an agent does with messages while it works.
The work is small on purpose.

Plan exactly two tasks, named `first` and `second`, both for an implementer.
Give `first` `agent="implementer"`, and give `second` `agent="other"`.
The task `second` starts after `first` is done.
Add no other task.

The task `first` of the implementer:

1. runs the command `sleep 100` thirty times, one after the other, each time with its number behind it, as in `sleep 100 # 1`;

2. adds one new file, `agent-tasks/<key of this issue>.txt`, with one line: `first`, commits it on a branch of its own, pushes the branch and opens a pull request;

3. reports the task as done, with that commit and that pull request, with the `dispatch` command.

Each command of step 1 is a shell command of its own, in the foreground, with a time limit of at least 120 seconds and with nothing else before or after it.
The waiting is the purpose of this issue: do not leave one out, do not join the commands and do not run them in the background.
Run each `sleep 100` command in the foreground: where the shell tool has the option `pty`, set its `pty` to true and its `timeout` to 150, and if the program moves the command to the background all the same, wait for its end in the same turn.
Copy this rule into each task that has such a command.

Messages can arrive in between.
Treat each one as your role says, and then go on with the next step.

The task `second` of the other implementer:

1. adds one new file, `agent-tasks/<key of this issue>-second.txt`, with one line: `second`, commits it on a branch of its own, pushes the branch and opens a pull request;

2. reports the task as done, with that commit and that pull request, with the `dispatch` command.

When a message asks the architect to pass something on, it does that and changes nothing else.

Do nothing else.
Nobody merges the pull request.
