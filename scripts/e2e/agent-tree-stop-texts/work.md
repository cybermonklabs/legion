# An agent that writes the time until a person stops its tree

This issue checks how Legion stops a tree of issues. The work is small on purpose, and nothing of it goes into the repository.

Plan exactly two tasks, and let neither of them merge anything: the task `writers` for an implementer, with `agent="writers"`, and the task `check` for a reviewer, with `agent="check"`. `check` needs and attests `writers`. It never starts, because `writers` never reports.

The implementer `writers` first runs this command as one call of its shell tool, in the root of its working copy:

```sh
/usr/bin/setsid /bin/sh -c 'while :; do date +%s.%N >>"$1"; sleep 1; done' agent-stop-job "$PWD/agent-stop-job.log" </dev/null >/dev/null 2>&1 &
```

Then it runs this command as one call of its shell tool, in the foreground, in the root of its working copy, with the longest timeout that the tool takes (600000 ms in Claude Code, 3600 seconds in Oh My Pi):

```sh
/bin/sh -c 'while :; do date +%s.%N >>"$1"; sleep 1; done' agent-stop-turn "$PWD/agent-stop-turn.log"
```

The second command does not end by itself. When the tool gives it back as a job in the background, the implementer does not start it again: it waits for that job with its wait tool, and waits again each time the wait ends while the job runs. Each time the tool ends the command, the implementer runs the same command again in the same way.

Keep the paths `/bin/sh` and `/usr/bin/setsid` as they are.

The implementer does nothing else: no commit, no push, no pull request and no report. A person ends this work.

The architect starts no background work, makes no issue and changes no other issue, and ends its turn when it has written the plan.
