# One line in one new file, while a message about the task is lost

This issue checks how Legion tells an agent that a task waits.
The work is small on purpose.

Plan exactly two tasks, named `first` and `check`.
`first` is for an implementer with `agent="implementer"`.
`check` is for a reviewer with `agent="check"`. It needs and attests `first`.
Add no other task.

The implementer:

1. adds one new file, `agent-tasks/<key of this issue>.txt`, with one line: the key of this issue, commits it on a branch of its own, pushes the branch and opens a pull request;

2. reports the task as done, with that commit and that pull request, with the `dispatch` command.

The command `dispatch task start` can take some minutes here, because Dispatch gives no answer for a while.
Run it in the foreground with a time limit of 10 minutes (600000 ms in Claude Code, 600 seconds in Oh My Pi), and wait for its end.
Where the shell tool has the option `pty`, set its `pty` to true, and if the program moves the command to the background all the same, wait for its end in the same turn.

If an earlier start of the task already pushed that branch, go on from its last commit.
Do not make the file or the pull request again.

The reviewer looks at the commit and reports `pass`.

Do nothing else.
Nobody merges the pull request.
