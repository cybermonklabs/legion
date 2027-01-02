# Slow commands, and a model that gives no answer

This issue checks what Legion does while its daemon is away. The model stops answering during the commands, which is the purpose of this issue.

Plan exactly one task, for an implementer, with `agent="implementer"`. Do not split it, and add no other task.
Copy the steps below into the task word for word, and do none of them yourself.

The implementer does these steps in this order.
Each command is a tool call of its own, and the next one starts when the one before has returned.
Run nothing in the background.

1. Run this command twenty times: `: agent-daemon-down-call; for i in $(seq 45); do date +%s; sleep 1; done`
2. Report the task as done with the `dispatch` command, and end your turn.

The task changes no file and needs no pull request.

When the architect hears that the implementer ended because its model gave only errors, it does nothing: that is the end of the check. It does not write to the implementer, does not cancel the task, does not plan it again and does not ask a person.
