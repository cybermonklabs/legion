# agent-daemon-down.sh

The script shows that Legion tells an architect once of a worker that stopped, also when the daemon was away when it stopped.
It judges what the launcher saved, what the daemon logged and sent, and which messages came into the implementer's conversation, and never what an agent answers.

Call it as `scripts/e2e/agent-daemon-down.sh --program NAME --case CASE --spec-file FILE --run-dir DIR`, with the settings of [`staging-run.ts`](staging-run.md), which makes and cleans up the issue.
The program is `omp` or `claude-code`, because nobody can read the conversation of another one.
The issue texts are in `scripts/e2e/agent-daemon-down-texts/`, and [`agent-daemon-down.runs`](../agent-daemon-down.runs) has the arguments of each run, one run a line.
Each case ends the daemon of the whole project, so each run must be the only one in its project.

With [`agent-restart.sh --case daemon-restart`](agent-restart.md), [`agent-recovery.sh`](agent-recovery.md) and [`agent-kills.sh`](agent-kills.md) it covers the check `c-daemon-restart`.

## The cases

|Case|What happens|What must follow|
|---|---|---|
|`lost-answer`|The implementer ends two turns without a report. The daemon stores the second end, and the launcher never gets the answer. Then the daemon is killed, and a new one starts.|The launcher sends the end again, and the architect still gets one message|
|`hour-report`|The daemon is down for an hour. Meanwhile the implementer reports its task as done.|The implementer gets no message, and the architect gets none that it stopped or stalled|
|`hour-silent`|The daemon is down for an hour. Meanwhile the implementer ends two turns without a report.|The architect gets one message|
|`hour-errors`|The daemon is down for an hour, and longer where the launcher still tries then. Meanwhile each call of the implementer's model fails, until the launcher tries no more.|The architect gets one message|

In `lost-answer` and `hour-silent` the implementer must be asked for its report once, and not again after the daemon came back.
In each case the launcher must have the daemon's answer about the end of the turn within 15 minutes after the daemon came back.
The script then waits 5 more minutes before it counts the messages.
A message that the daemon sent again with the same key counts once, and only a message that Envoy took counts.

`AGENT_DAEMON_DOWN_SECONDS` is the time for which the daemon is down in the three cases of an hour, 3600 when it is missing.
A shorter time is for a first try: the launcher needs about six minutes for its new tries after an error of the model, and the agent program adds tries of its own.

The run exits 2 when it did not show the case, for example because the turn ended before the daemon was away, or because the launcher had the answer already.
`hour-report` also exits 2 when nobody saw any message of the daemon, because then nobody can say that the architect got none.
Each case exits 2 where the project has `role_service: true`: there the daemon sends its notices over NATS, where nobody sees them.

## The control

When a case holds, the script plants the fault of the case into the readings of that same run: a second message to the architect, or a message to the implementer that had reported.
The judge must name that fault, and the script prints `control ... red with the planted fault`.
When the judge does not name it, the run exits 2.
This shows that the judge reads the run's real messages.
It does not show a daemon that forgets what it told: that needs a build of Legion with that fault.

## What it needs

`AGENT_STAGING` is the absolute path of [`agent-staging.ts`](../agent-staging.ts); [its guide](agent-staging.md) says what that needs.
When the script ends early, it starts the daemon again within seconds and ends the fault.

## Results

The script exits 0 when the case holds and 1 when it does not.
It exits 2 when the run did not show the case or an observation is missing.
`scripts/e2e/agent-daemon-down.sh --self-test` gives the judge a good run and one run for each fault that it must name.
Each run of a case starts with the same check.
