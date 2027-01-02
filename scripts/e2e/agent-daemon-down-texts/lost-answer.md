# A turn that ends without a report, twice

This issue checks what Legion does while its daemon is away. The missing report is the purpose of this issue.

Plan exactly one task, for an implementer, with `agent="implementer"`. Do not split it, and add no other task.
Copy the steps below into the task word for word, and do none of them yourself.

The implementer does these steps in this order.
Each command is a tool call of its own, and the next one starts when the one before has returned.
Run nothing in the background.

1. Run the command `echo ready`.
2. Write one short sentence and end your turn. Send no report and declare no wait, and do not run `dispatch report` or `dispatch declare-wait`, not even to read their help.
3. When a message asks for your report, run this command three times: `: agent-daemon-down-call; for i in $(seq 45); do date +%s; sleep 1; done`
   Then write one short sentence and end your turn in the same way, without a report.

The task changes no file and needs no pull request.

When the architect hears that the implementer stopped without a report, it does nothing: that is the end of the check. It does not write to the implementer, does not cancel the task, does not plan it again and does not ask a person.
