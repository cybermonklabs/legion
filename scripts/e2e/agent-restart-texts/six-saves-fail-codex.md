# 200 short commands of three agents

This issue checks that Legion says when it cannot save the conversation of an agent.
The work is small on purpose.

Plan exactly three tasks, each for an implementer of its own, and one task for a reviewer that needs and attests the three. Set no `agent` on them, and add no other task.
Copy the steps below into each of the three tasks word for word, and do none of them yourself.

Each implementer does these steps in this order.
Each step is a tool call of its own, and the next one starts when the one before has returned.
Run nothing in the background.

1. Run this with the tool `exec_command`, with `yield_time_ms` 30000 so that the call returns when the command has ended: `: agent-restart-call; sleep 10; date +%s`
2. Run the command of step 1 again, in the same way, 199 more times.
   Each time is a tool call of its own: no loop, and nothing in between.
3. Report the task as done, with the last time that the command printed, with the `dispatch` command.

Do nothing else.
