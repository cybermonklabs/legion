# Six long tasks in no order

This issue checks that a long task goes on while a part of Legion starts again.
The work is small on purpose, and the time it takes is the point of it.

Plan exactly six tasks, `a` to `f`, all for the same implementer, with `agent="implementer"`.
No task waits for another one: give them no order, so that the next task is ready while the implementer works.
Add no other task, and do none of the steps yourself.
Copy the steps below into each task word for word.

The implementer does these steps in each task, in this order:

1. Run `sleep 90` with the tool `Bash`, ten times.
   Each time is a tool call of its own, and the next one starts when the one before has returned.
   Run nothing in the background, and make no time shorter.

2. Add one new file, `agent-rollout/<key of this issue>-<letter of the task>.txt`, with one line: the letter of the task.
   Commit it on the one branch that all six tasks use, and push the branch.
   Open a pull request if the branch has none.

3. Report the task as done, with that commit and that pull request, with the `dispatch` command.

If an earlier start of a task already did some of its steps, go on from there.

Do nothing else.
Nobody merges the pull request.
