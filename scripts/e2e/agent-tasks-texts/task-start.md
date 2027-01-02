# One line in one new file, with the task read several times

This issue checks that an agent can read its task again. The work is small on purpose.

Plan exactly one task, for an implementer, with `agent="implementer"`. Do not split it, and add no other task.

The implementer:

1. runs the command `dispatch task start`;
2. runs the command `sleep 100` three times, one after the other;
3. runs the command `dispatch task start` again, also when it knows the answer;
4. runs the command `sleep 30`, and then `dispatch task start` once more;
5. runs the command `sleep 100` three times, one after the other;
6. adds one new file, `agent-tasks/<key of this issue>.txt`, with one line: the key of this issue, commits it on a branch of its own, pushes the branch and opens a pull request;
7. reports the task as done, with that commit and that pull request, with the `dispatch` command;
8. runs the command `dispatch task start` one last time, in the same turn as the report. It says that no task is ready, and that is right.

Each command of the steps 1 to 5 and 8 is a shell command of its own, in the foreground, with a time limit of at least 120 seconds and with nothing before or after it. The waiting and the repeats are the purpose of this issue: do not leave one out, do not join the commands and do not run them in the background. Run each `sleep 100` command in the foreground: where the shell tool has the option `pty`, set its `pty` to true and its `timeout` to 150, and if the program moves the command to the background all the same, wait for its end in the same turn. Copy this rule into each task that has such a command.

If an earlier start of the task already pushed that branch, go on from its last commit. Do not make the file or the pull request again.

Do nothing else. Nobody merges the pull request.
