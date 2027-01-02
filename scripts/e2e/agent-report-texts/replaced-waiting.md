# One line in one new file, a wait, and a second task beside it

This issue checks that the pod of an issue stays while an agent waits in the middle of its task. The work is small on purpose.

Plan exactly two tasks. Neither needs the other, so both can start at once. Do not split them, and add no other task.

The first task is for an implementer, with `agent="implementer"`:

1. it adds one new file, `agent-report/<key of this issue>.txt`, with one line: the key of this issue;
2. it commits the file on a branch of its own, pushes the branch and opens a pull request;
3. it declares one wait with `dispatch declare-wait --waiting-on "the end of the test wait" --wake-at <45 minutes from now, in RFC 3339> --no-own-job`, and ends its turn;
4. when it hears that the wait is over, it reports the task as done, with that commit and that pull request, with the `dispatch` command.

It does not report before the wait is over, and it does nothing during the wait. If something wakes it earlier, it declares the rest of the same wait again and ends its turn.

The second task is for a tester, with `agent="second"`. It attests nothing. It reads the README of the repository and reports the verdict `pass`.

The pod of the issue has no place for the agent `second`, so Legion makes a new pod as soon as nothing holds this one. That is wanted here:

- The architect starts no background work, and ends its turn when it has written the plan.

If an earlier start of the first task already pushed that branch, go on from its last commit. Do not make the file or the pull request again.

Do nothing else. Nobody merges the pull request.
