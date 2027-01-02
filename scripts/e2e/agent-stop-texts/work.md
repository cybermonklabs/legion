# Two agents that write the time until a person stops them

This issue checks how Legion stops the work of an issue. The work is small on purpose, and nothing of it goes into the repository.

Plan exactly two tasks, for implementers, with `agent="turn"` and `agent="job"`. Neither needs the other, so both start at once. Do not split them, add no other task, and let neither task merge anything.

The implementer `turn` runs this command as one call of its shell tool, in the foreground, in the root of its working copy, with the longest timeout that the tool takes (600000 ms):

```sh
sh -c 'while :; do date +%s.%N >>"$1"; sleep 1; done' agent-stop-turn "$PWD/agent-stop-turn.log"
```

The command does not end by itself. Each time the tool ends it, the implementer runs the same command again in the same way.

The implementer `job` first runs this command as one call of its shell tool, in the root of its working copy:

```sh
setsid sh -c 'while :; do date +%s.%N >>"$1"; sleep 1; done' agent-stop-job "$PWD/agent-stop-job.log" </dev/null >/dev/null 2>&1 &
```

Then it runs `sleep 590` as one call of the tool, in the foreground, with a timeout of 600000 ms, and runs it again each time it ends.

Neither implementer does anything else: no commit, no push, no pull request and no report. A person ends this work.

The architect starts no background work, and ends its turn when it has written the plan.
