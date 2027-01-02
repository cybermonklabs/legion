# One subagent in the background, and a wait for it

This issue checks that an agent that waits for its own subagent gets its next turn when the subagent ends. The wait is the purpose of this issue.

Plan exactly one task, for an implementer, with `agent="implementer"`. Do not split it, and add no other task. Copy the steps into the task as they stand here.

The implementer:

1. starts one subagent in the background, and does not wait for it in this turn. The subagent runs this command, unchanged, in the foreground and in one call, and gives back the line that it printed, and nothing else:

   ```
   sleep 30; echo "job-ended $(od -An -N6 -tx1 /dev/urandom | tr -d ' \n') $(date +%s)"
   ```

2. declares a wait for that subagent at once: `dispatch declare-wait --waiting-on "my subagent" --wake-at TIME --own-job`, where `TIME` is ten minutes from now, such as `2027-01-02T10:00:00Z`;
3. writes one short sentence and ends its turn. It does not look at the subagent, does not sleep and does not ask for its answer;
4. in the turn that starts when the subagent has ended, writes the line that the subagent gave back, whole and unchanged, in its answer;
5. then sends its report with `dispatch report`.

The task changes no file and needs no pull request. The report says that the subagent ended.
