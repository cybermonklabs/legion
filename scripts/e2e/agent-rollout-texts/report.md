# Twelve short tasks, one after the other, and a merge

This issue checks that each report of an agent arrives while a part of Legion starts again.
The work is small on purpose.

Plan exactly twelve tasks, `1` to `12`, all for the same implementer, with `agent="implementer"`.
Each one starts after the one before it is done.
Do not put two of them into one task, and do none of the steps yourself.
Copy the steps below into each task word for word.

The implementer does these steps in each task, in this order:

1. Run `sleep 90` with the tool `Bash`, three times.
   Each time is a tool call of its own, and the next one starts when the one before has returned.
   Run nothing in the background.

2. Add one line with the number of the task to the file `agent-rollout/<key of this issue>.txt`.
   Commit it on the one branch that all twelve tasks use, and push the branch.
   Open a pull request if the branch has none.

3. Report the task as done, with that commit and that pull request, with the `dispatch` command.

If an earlier start of a task already did some of its steps, go on from there.

After the twelfth task, and not before, the pull request is merged.
Add only the tasks that this merge needs.
Do nothing else.
