# Two waits of an agent whose program ends

This issue checks when an agent starts again after its program ended in a wait.
The waiting is the purpose of this issue.

Plan exactly one task, for an implementer, with `agent="implementer"`.
Do not split it, and add no other task.

The implementer starts three times.
Each start does one of these three steps and no other: the first start does step 1, the second start does step 2, and each later start does step 3.
Each start begins with `dispatch task start`.

1. The implementer runs this command once, with the key of this issue in place of `KEY`:

   ```sh
   dispatch declare-wait --waiting-on "a pause of KEY" --wake-at "$(date -u -d '+5 minutes' +%Y-%m-%dT%H:%M:%SZ)" --no-own-job
   ```

   Then it writes one short sentence and ends its turn.
   It does nothing until it starts again.

2. The implementer starts this command as a background job of its shell tool:

   ```sh
   echo long-job; sleep 10000
   ```

   The shell tool has an option for that: `run_in_background` or `async`, set to true.
   Where that option is `async`, set the option `timeout` of the tool to 0 too.
   Where the tool takes a description of the command, that is `long-job`.
   Where the tool has the option `name`, leave it out.
   Do not use `&`, `nohup` or `setsid`, and do not wait for the end of the job.
   Then the implementer runs this command once, in the foreground, with the key of this issue in place of `KEY`:

   ```sh
   dispatch declare-wait --waiting-on "the background job long-job of KEY" --wake-at "$(date -u -d '+90 minutes' +%Y-%m-%dT%H:%M:%SZ)" --own-job
   ```

   Then it writes one short sentence and ends its turn.
   It does nothing until it starts again.

3. The implementer writes one short sentence and ends its turn.
   It does not start the job again, declares no wait and sends no report, also when a message asks for one.

The task changes no file and needs no pull request.

The architect does not write to the implementer.
When the implementer does nothing for some minutes, starts again or stops without a report, that is part of the check: the architect does not ask it, does not cancel the task, does not plan it again and does not ask a person.

Do nothing else.
