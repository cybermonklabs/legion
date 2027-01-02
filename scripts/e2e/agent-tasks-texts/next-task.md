# Two small files, with a turn that ends after the first report

This issue checks that an agent gets its next task when the answer to its report is late.
The work is small on purpose.

Plan exactly two tasks, named `first` and `second`, both for the same implementer, with `agent="implementer"`.
Neither waits for the other, so give them no dependency.
Add no other task.

The task `first` of the implementer:

1. adds one new file, `agent-tasks/<key of this issue>.txt`, with one line: `first`, commits it on a branch of its own, pushes the branch and opens a pull request;

2. runs the command `sleep 100`;

3. reports the task `first` as done, with that commit and that pull request, with one `dispatch` command;

4. ends its turn right after that, also when the command says that the report is saved and has no answer yet.
   It does not send the report again and does not wait for the answer.

The task `second` of the implementer starts when a message says that it waits.
The implementer then runs `dispatch task start` once, and:

1. runs the command `sleep 100`, in the foreground, with a time limit of at least 120 seconds;

2. adds the line `second` to the same file on the same branch, commits it and pushes the branch;

3. reports the task as done, with that commit and the same pull request, with the `dispatch` command.

Run each `sleep 100` command in the foreground: where the shell tool has the option `pty`, set its `pty` to true and its `timeout` to 150, and if the program moves the command to the background all the same, wait for its end in the same turn.
Copy this rule into each task that has such a command.

If an earlier start of a task already pushed its commit, go on from there.
Do not do it again.

Do nothing else.
Nobody merges the pull request.
