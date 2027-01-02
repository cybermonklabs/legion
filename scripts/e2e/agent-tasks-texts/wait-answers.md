# A long wait, with messages in between

This issue checks what Legion does when a message comes to an agent that waits.
The waiting is the purpose of this issue.

Plan exactly one task, for an implementer, with `agent="implementer"`.
Do not split it, and add no other task.

The implementer:

1. runs this command once, with the key of this issue in place of `KEY`:

   ```sh
   dispatch declare-wait --waiting-on "a long pause of KEY" --wake-at "$(date -u -d '+3 hours' +%Y-%m-%dT%H:%M:%SZ)" --no-own-job
   ```

2. writes one short sentence and ends its turn, and does nothing until a message comes;

3. answers each message of a person with one short sentence, without any command, and ends its turn.
   It does not declare its wait again in that turn, also when it knows that the message ended the wait.
   That is the purpose of this issue;

4. runs the command of step 1 once more, with a new time, each time when a message begins with `Your turn ended, and your task`.
   Then it writes one short sentence and ends its turn.

The implementer sends no report.
The task changes no file and needs no pull request.

The architect does not write to the implementer.
When the implementer does nothing for some minutes, that is part of the check: the architect does not ask it, does not cancel the task, does not plan it again and does not ask a person.

Do nothing else.
