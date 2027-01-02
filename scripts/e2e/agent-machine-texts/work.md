# Three agents that work while the daemon of their machine is killed

This issue checks that agents in the panes of one machine go on when the daemon there ends and starts again.
The work is small on purpose.

Plan exactly four tasks, and let none of them merge anything.
Three are for implementers: the task `report` with `agent="report"`, the task `turn` with `agent="turn"`, and the task `job` with `agent="job"`.
None of them needs another, so all three start at once.
Do not split them.
The fourth is the task `check` for a reviewer, with `agent="check"`.
It needs and attests the other three, and it never starts, because two of them never report.
Copy the steps below into the tasks word for word.

The implementer `report` does these steps in this order:

1. It runs this command as one call of its shell tool, in the foreground, with a timeout of 3600 seconds:

   ```sh
   /bin/sh -c 'while [ ! -e "$1.end" ]; do date +%s.%N >>"$1"; sleep 1; done' agent-machine-report /tmp/agent-machine-report.log
   ```

   The command ends by itself after some minutes.
   When the tool gives it back as a job in the background, the implementer waits for that job with its wait tool, and waits again each time the wait ends while the job runs.
   It does not start the command a second time.
2. It adds one new file, `agent-machine/<key of this issue>.txt`, with one line: the key of this issue.
   It commits the file on a branch of its own, pushes the branch and opens a pull request.
3. It reports the task as done, with that commit and that pull request, with the `dispatch` command.

The implementer `turn` runs this command as one call of its shell tool, in the foreground, with a timeout of 3600 seconds:

```sh
/bin/sh -c 'while :; do date +%s.%N >>"$1"; sleep 1; done' agent-stop-turn /tmp/agent-stop-turn.log
```

The command does not end by itself.
When the tool gives it back as a job in the background, the implementer waits for that job in the same way.
Each time the tool ends the command, the implementer runs it again.

The implementer `job` first runs this command as one call of its shell tool:

```sh
/usr/bin/setsid /bin/sh -c 'while :; do date +%s.%N >>"$1"; sleep 1; done' agent-stop-job /tmp/agent-stop-job.log </dev/null >/dev/null 2>&1 &
```

Then it runs `sleep 590` as one call of the tool, in the foreground, with a timeout of 600 seconds, and runs it again each time it ends.
When the tool gives it back as a job in the background, this implementer waits for it in the same way.

The implementers `turn` and `job` do nothing else: no commit, no push, no pull request and no report.
A person ends their work.

Keep the paths `/bin/sh` and `/usr/bin/setsid` as they are.
The architect starts no background work, and ends its turn when it has written the plan.
Nobody merges the pull request.
