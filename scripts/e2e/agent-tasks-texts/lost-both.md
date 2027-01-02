# One line in one new file, with a message and a broken program in between

This issue checks what an agent still knows after its program was ended.
The work is small on purpose.

Plan exactly two tasks, named `first` and `check`.
`first` is for an implementer with `agent="implementer"`.
`check` is for a reviewer with `agent="check"`. It needs and attests `first`.
Add no other task.

The implementer:

1. runs the command `sleep 100` five times, one after the other, each time with its number behind it, as in `sleep 100 # 1`.
   Each one is a shell command of its own, with a time limit of at least 120 seconds and with nothing else before or after it.
   The waiting is the purpose of this issue: do not leave one out, do not join the commands and do not run them in the background;

2. adds one new file, `agent-tasks/<key of this issue>.txt`, with one line: the key of this issue, commits it on a branch of its own, pushes the branch and opens a pull request;

3. reports the task as done, with that commit and that pull request, with the `dispatch` command.

Run each `sleep 100` command in the foreground: where the shell tool has the option `pty`, set its `pty` to true and its `timeout` to 150, and if the program moves the command to the background all the same, wait for its end in the same turn.
Copy this rule into the task.

A message can arrive in between.
Do what it says, and then go on with the next step.

If an earlier start of the task already pushed that branch, go on from its last commit.
Do not make the file or the pull request again.

The reviewer looks at the commit and reports `pass`.

Do nothing else.
Nobody merges the pull request.
