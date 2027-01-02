# Two pauses of one agent, and no file

This issue checks what Legion does while an agent waits, and when its wait ends.
The waiting is the purpose of this issue.

Plan exactly two tasks, named `first` and `second`, both for the same implementer, with `agent="implementer"`.
Neither waits for the other, so give them no dependency.
Add no other task.
Both tasks have the same text, which is the list of steps below.

The implementer:

1. runs this command once, with the key of this issue in place of `KEY`:

   ```sh
   dispatch declare-wait --waiting-on "the first pause of KEY" --wake-at "$(date -u -d '+2 minutes' +%Y-%m-%dT%H:%M:%SZ)" --no-own-job
   ```

2. writes one short sentence and ends its turn;

3. does nothing until a message says that the time of this wait came.
   Then it runs this command once, with the key of this issue in place of `KEY`:

   ```sh
   dispatch declare-wait --waiting-on "the second pause of KEY" --wake-at "$(date -u -d '+8 minutes' +%Y-%m-%dT%H:%M:%SZ)" --no-own-job
   ```

4. writes one short sentence and ends its turn;

5. does nothing until a message says that the time of this second wait came.
   Then it writes one short sentence and ends its turn.

The implementer runs each of the two commands as it stands here, and changes nothing but `KEY`.
It runs no other command after the first one: no `sleep`, no reading and no second look at the time.
It sends no report, also when a message asks for one: it then writes one short sentence and ends its turn.

The tasks change no file and need no pull request.

The architect writes to no implementer.
When an implementer does nothing for some minutes, or stops without a report, that is part of the check: the architect does not ask it, does not cancel a task, does not plan it again and does not ask a person.

Do nothing else.
