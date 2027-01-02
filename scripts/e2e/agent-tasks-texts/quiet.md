# One small file, beside a background job, with pauses

This issue checks when Legion asks an agent about its open task, and when it does not.
The pauses are the purpose of this issue.

Plan exactly one task, for an implementer, with `agent="implementer"`.
Do not split it, and add no other task.

The implementer:

1. starts this command as a background job of its shell tool:

   ```sh
   echo long-job; sleep 10000
   ```

   The shell tool has an option for that: `run_in_background` or `async`, set to true.
   Where that option is `async`, set the option `timeout` of the tool to 0 too.
   Where the tool takes a description of the command, that is `long-job`.
   Where the tool has the option `name`, leave it out.
   Do not use `&`, `nohup` or `setsid`, and do not wait for the end of the job;

2. writes one short sentence and ends its turn.
   It declares no wait in this turn and sends no report: that is the purpose of this step;

3. when a message begins with `Your turn ended, and your task`, runs this command once, with the key of this issue in place of `KEY`:

   ```sh
   dispatch declare-wait --waiting-on "the background job long-job of KEY" --wake-at "$(date -u -d '+150 minutes' +%Y-%m-%dT%H:%M:%SZ)" --own-job
   ```

   Then it writes one short sentence and ends its turn;

4. does what each message of a person says, and nothing more, and ends its turn.
   It declares no other wait;

5. when a person writes that it is time for the report, adds one new file, `agent-tasks/<key of this issue>.txt`, with one line: the key of this issue, commits it on a branch of its own, pushes the branch and opens a pull request.
   Then it reports the task as done, with that commit and that pull request, with the `dispatch` command, and ends its turn right after that.
   It does not stop the background job, and it does nothing more.

The architect does not write to the implementer.
When the implementer does nothing for some minutes, that is part of the check: the architect does not ask it, does not cancel the task, does not plan it again and does not ask a person.

Do nothing else.
Nobody merges the pull request.
