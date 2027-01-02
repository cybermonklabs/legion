# Two agents that write the time until a person stops them

This issue checks how Legion stops the work of an issue. The work is small on purpose, and nothing of it goes into the repository.

Plan exactly three tasks, and let none of them merge anything. Two are for implementers: the task `turn` with `agent="turn"`, and the task `job` with `agent="job"`. Neither needs the other, so both start at once. Do not split them. The third is the task `check` for a reviewer, with `agent="check"`. It needs and attests the other two. It never starts, because the other two never report.

The implementer `turn` runs this command as one call of its shell tool, in the foreground, in the root of its working copy, with the longest timeout that the tool takes (600000 ms in Claude Code, 3600 seconds in Oh My Pi):

```sh
/bin/sh -c 'while :; do date +%s.%N >>"$1"; sleep 1; done' agent-stop-turn "$PWD/agent-stop-turn.log"
```

The command does not end by itself. When the tool gives it back as a job in the background, the implementer does not start it again: it waits for that job with its wait tool, and waits again each time the wait ends while the job runs. Each time the tool ends the command, the implementer runs the same command again in the same way.

The implementer `job` first runs this command as one call of its shell tool, in the root of its working copy:

```sh
/usr/bin/setsid /bin/sh -c 'while :; do date +%s.%N >>"$1"; sleep 1; done' agent-stop-job "$PWD/agent-stop-job.log" </dev/null >/dev/null 2>&1 &
```

Then it runs `sleep 590` as one call of the tool, in the foreground, with a timeout of 600000 ms (600 seconds in Oh My Pi), and runs it again each time it ends. When the tool gives it back as a job in the background, this implementer waits for it in the same way.

Keep the paths `/bin/sh` and `/usr/bin/setsid` as they are.

Neither implementer does anything else: no commit, no push, no pull request and no report. A person ends this work.

The architect starts no background work, and ends its turn when it has written the plan. A comment can ask it later to stop the task `job`: it then registers the next version of the plan without that task, and names the task in `cancellations`.
