# One background job, and a wait for it

This issue checks that an agent that waits for its own background job gets its next turn when the job ends. The wait is the purpose of this issue.

Plan exactly one task, for an implementer, with `agent="implementer"`. Do not split it, and add no other task. Copy the steps into the task as they stand here.

The implementer:

1. starts this command as a background job, unchanged and in one call, and does not wait for it in this turn:

   ```
   sleep 30; echo "job-ended $(od -An -N6 -tx1 /dev/urandom | tr -d ' \n') $(date +%s)"
   ```

2. declares a wait for that job at once: `dispatch declare-wait --waiting-on "my background job" --wake-at TIME --own-job`, where `TIME` is ten minutes from now, such as `2027-01-02T10:00:00Z`;
3. writes one short sentence and ends its turn. It does not look at the job, does not sleep and does not ask for the output;
4. in the turn that starts when the job has ended, writes the line that the job printed, whole and unchanged, in its answer. When the message names a file with the output, it reads that file first;
5. then sends its report with `dispatch report`.

The task changes no file and needs no pull request. The report says that the job ended.
