# Three small files, one after the other, by two implementers

This issue checks that a message about a task starts a turn of an agent that does nothing at the time.
The work is small on purpose.

Plan exactly three tasks, named `first`, `between` and `second`, each one for an implementer.
`first` and `second` have `agent="one"`, and `between` has `agent="two"`.
`between` needs `first`, and `second` needs `between`.
Add no other task.

The task `first`:

1. adds one new file, `agent-tasks/<key of this issue>-first.txt`, with one line: `first`, commits it on the branch of the task, pushes the branch and opens a pull request;

2. reports the task as done, with that commit and that pull request, with the `dispatch` command.

Then the implementer ends its turn, and does nothing until a message comes.

The task `between`:

1. runs the command `sleep 100` two times, one after the other, each one as a shell command of its own, in the foreground, with a time limit of at least 120 seconds.
   Run each `sleep 100` command in the foreground: where the shell tool has the option `pty`, set its `pty` to true and its `timeout` to 150, and if the program moves the command to the background all the same, wait for its end in the same turn.
   Copy this rule into each task that has such a command;

2. does the same as `first`, with the file `agent-tasks/<key of this issue>-between.txt` and the line `between`.

The task `second` does the same as `first`, with the file `agent-tasks/<key of this issue>-second.txt` and the line `second`.

A branch that already has an open pull request keeps it.
If an earlier start of a task already pushed its commit, go on from there.
Do not do it again.

The architect writes to no implementer.
When an implementer does nothing for some minutes, that is part of the check: the architect does not ask it, does not plan the task again and does not ask a person.

Do nothing else.
Nobody merges the pull requests.
