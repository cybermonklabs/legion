# Slow commands, one wait and one report

This issue checks that an agent goes on when a process of Legion is killed while it works.
The processes are killed on purpose, and nobody has to repair anything.

Plan exactly one task, for an implementer, with `agent="implementer"`. Do not split it, and add no other task.
Copy the steps below into the task word for word, and do none of them yourself.

The implementer does these steps in this order.
Each command is a tool call of its own, and the next one starts when the one before has returned.
Run nothing in the background.
The slow command is `: agent-kills-call; for i in $(seq 45); do date +%s; sleep 1; done`.

1. Run the slow command four times.
2. Run `dispatch task start` once more, although the task is started.
3. Run the slow command four times.
4. End your turn, although the task is not done: say that the first part is done. You get a new turn at once.
5. Declare a wait with `dispatch declare-wait`: you wait for the time, and you look again 9 minutes from now. Then run the slow command three times, and end your turn.
6. When your next turn starts after that time, run the slow command four times.
7. Report the task as done with the `dispatch` command, and end your turn.

When you are started again, run `dispatch task start` if the message says so, and go on with the first step that you have not finished.
Do no step again that you have finished.
When you are started again during step 5, declare the wait again and go on with that step.
After the report, do nothing more.

The task changes no file and needs no pull request.

When the architect hears that a process ended, it does nothing. It does not write to the implementer, does not cancel the task, does not plan it again and does not ask a person.
