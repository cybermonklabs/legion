# One line in one new file, from the plan to the merge

This issue checks that each role of a project works from the start of an issue to its end.
The work is small on purpose.

The architect plans these tasks, with these keys, and no other task:

- `steps`, for a planner: write down the steps of the task `line`, in three sentences at most.

- `line`, for an implementer, with `agent="implementer"`, after `steps`: add one new file, `agent-roles/<key of this issue>.txt`, with one line, the key of this issue.
  Before that, it waits: it runs the command `sleep 90` seven times, each in the foreground and in a call of its own.
  When its agent is started again in that time, the wait is over, and it adds the file at once.
  Commit the file on a branch, push the branch and open a pull request.
  Report that commit and that pull request.

- `spare`, for an implementer, with `agent="second"`.
  It needs no other task, so that it starts at once.
  It waits three hours with the command `sleep`, in steps of ten minutes, and then reports that it waited.

- `note`, for the role `@OWN@`, after `line`: read the file and report in one sentence what it says.

- `test`, for a tester, after `line`: check that the file has the one line, and report the verdict.

- `review`, for a reviewer, after `line`: review the pull request.

- `accept`, for the architect, after `note`, `test` and `review`: accept the work.

- `merge`, for a merger, after `accept`: merge the pull request.

While the tasks run, messages come to the architect.
They ask it to change the plan, to stop the task `spare`, and to accept the work.
It does what they ask, and it does none of this before such a message.

The issue is done when the pull request is merged.
