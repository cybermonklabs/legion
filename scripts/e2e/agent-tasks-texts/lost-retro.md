# One line in one new file, from the plan to the retrospective

This issue checks that the retrospective of a merged pull request is not forgotten.
The work is small on purpose.

Plan exactly two tasks, named `first` and `check`.
`first` is for an implementer with `agent="implementer"`.
`check` is for a reviewer with `agent="check"`. It needs and attests `first`.
Add no other task: Dispatch adds the merge and the retrospective itself.

The implementer:

1. adds one new file, `agent-tasks/<key of this issue>.txt`, with one line: the key of this issue, commits it on a branch of its own, pushes the branch and opens a pull request;

2. reports the task as done, with that commit and that pull request, in the way that its instructions give.

The reviewer looks at the commit and reports `pass`.

Then the architect accepts the work without a question to a person, and the pull request is merged.

The agent that gets the retrospective writes it in two sentences and reports it.
This issue runs on a copy of the system, where some checks of a retrospective cannot pass.
The agent then names such a check in its report, and it asks nobody and waits for nobody.
It makes no new issue, no new pull request and no other change.
