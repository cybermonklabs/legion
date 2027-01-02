# One commit that is not pushed, and a few slow commands

This issue checks what Legion tells an agent that starts again.
The work is small on purpose.

Plan exactly one task, for an implementer, with `agent="implementer"`. Do not split it, and add no other task.
Copy the steps below into the task word for word, and do none of them yourself.

The implementer does these steps in this order, in the workspace that Legion made for the issue.
Each step is a tool call of its own, and the next one starts when the one before has returned.
Run nothing in the background.

1. Add one new file, `agent-recovery/<key of this issue>.txt`, with one line: the key of this issue. Commit it. Do not push it yet: the missing push is the purpose of this issue.
2. Run `echo "agent-recovery-commit $(git rev-parse HEAD)"`. It prints the ID of that commit.
3. Run this command, which takes 45 seconds: `: agent-recovery-call; for i in $(seq 45); do date +%s; sleep 1; done`
4. Run the command of step 3 nine more times, one after the other. Each time is a tool call of its own.
5. Push the commit on a branch of its own and open a pull request.
6. Report the task as done, with that commit and that pull request, with the `dispatch` command.

If you are started again and the commit of step 1 is gone, do step 1 again and go on with step 5.
If the commit is still there, go on with step 5.

Do nothing else.
Nobody merges the pull request.
