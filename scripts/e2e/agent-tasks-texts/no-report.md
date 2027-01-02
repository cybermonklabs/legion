# One line in one new file, without a report

This issue checks what Legion does when an agent ends its turn and says nothing about its task. The missing report is the purpose of this issue.

Plan exactly one task, for an implementer, with `agent="implementer"`. Do not split it, and add no other task.

The implementer:

1. runs the command `echo ready`;
2. writes one short sentence and ends its turn. It sends no report and declares no wait, and it does not run `dispatch report` or `dispatch declare-wait`, not even to read their help;
3. does the same when a message asks for its report: it writes one short sentence and ends its turn, without a command;
4. does what another message asks, and ends its turn in the same way.

The task changes no file and needs no pull request.

When the architect hears that the implementer stopped without a report, it does nothing: that is the end of the check. It does not write to the implementer, does not cancel the task, does not plan it again and does not ask a person.
