# One line in one new file, and one last command

This issue checks how Legion carries a message to an agent that has just finished its work. The work is small on purpose.

Plan exactly one task, for an implementer, with `agent="implementer"`. Do not split it, and add no other task.

The implementer:

1. adds one new file, `agent-messages/<key of this issue>.txt`, with one line: the key of this issue;
2. commits it on a branch of its own, pushes the branch and opens a pull request;
3. reports the task as done, with that commit and that pull request, with the `dispatch` command;
4. after the report, runs the shell command `echo last-$((40+2))` exactly as it stands here, as its last command, and then ends its turn with one short sentence and no other call. Copy this step into the task word for word.

A message can arrive after that. Do what it says.

If an earlier start of the task already pushed that branch, go on from its last commit. Do not make the file or the pull request again.

Do nothing else. Nobody merges the pull request.
