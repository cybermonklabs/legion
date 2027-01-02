# One line in one new file, after some waiting

This issue checks how Legion carries a message to an agent. The work is small on purpose.

Plan exactly one task, for an implementer, with `agent="implementer"`. Do not split it, and add no other task.

The implementer:

1. runs these eight shell commands, one after the other, each exactly as it stands here, with its comment: `sleep 100 # 1`, `sleep 100 # 2`, `sleep 100 # 3`, `sleep 100 # 4`, `sleep 100 # 5`, `sleep 100 # 6`, `sleep 100 # 7` and `sleep 100 # 8`. Each one is a shell command of its own, in the foreground, with nothing before or after it. Where the shell tool has the option `pty`, set its `pty` to true and its `timeout` to 150; elsewhere give it a time limit of at least 150 seconds. If the program moves the command to the background all the same, wait for its end in the same turn. Copy this rule into each task that has such a command. The waiting is the purpose of this issue: do not shorten it, do not join the commands and do not run them in the background;
2. adds one new file, `agent-messages/<key of this issue>.txt`, with one line: the key of this issue;
3. commits it on a branch of its own, pushes the branch and opens a pull request;
4. reports the task as done, with that commit and that pull request, with the `dispatch` command.

A message can arrive in between. Do what it says, and then go on with the next step. A message that stopped a command does not change the count: run the commands that did not end again, with their own numbers.

If an earlier start of the task already pushed that branch, go on from its last commit. Do not make the file or the pull request again.

Do nothing else. Nobody merges the pull request.
