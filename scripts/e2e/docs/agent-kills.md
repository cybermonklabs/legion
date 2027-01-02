# agent-kills.sh

The script shows that an agent finishes its task once although a process of Legion is killed right after it wrote something.
It judges what Dispatch and the disk of the pod have, when the agent called tools, and what the daemon sent, and never what an agent answers.

Call it as `scripts/e2e/agent-kills.sh --program NAME --case PROCESS --spec-file FILE --run-dir DIR`, with the settings of [`staging-run.ts`](staging-run.md), which makes and cleans up the issue.
The program is `omp` or `claude-code`, because nobody can read the conversation of another one.
`PROCESS` is `launcher`, `envoy-agent`, `agent` (the agent program) or `daemon`.
The issue text is `scripts/e2e/agent-kills-texts/kills.md`, and [`agent-kills.runs`](../agent-kills.runs) has the arguments of each run, one run a line.
The case `daemon` kills the daemon of the whole project, so it must be the only run in its project.

With [`agent-restart.sh --case daemon-restart`](agent-restart.md), [`agent-recovery.sh`](agent-recovery.md) and [`agent-daemon-down.sh`](agent-daemon-down.md) it covers the check `c-daemon-restart`.

## One run

The implementer runs slow commands, ends a turn in the middle of its work, declares a wait, runs three more, goes on when its time has come, and reports.
One process is killed six times in that run, each time right after the agent's disk has a new write:

1. a message is in the conversation; the script sends that message itself

2. a task is started

3. a wait is declared

4. a turn has ended

5. a turn is open

6. a report is saved

[`agent-staging.ts do ISSUE kill-after`](agent-staging.md) watches for the write inside the pod, and then kills the process that runs at that moment.
The daemon runs in another pod, so its kill comes about a second after the write.

The run holds when:

- the work was given once, and Dispatch has one report of it

- the agent reported once, each saved report has its answer, and no turn stays open

- the agent ran a command within 15 minutes after each kill but the last, or after the time for which it waited

- it ran no slow command again after its report

- its architect got no message that it stopped, stalled, or is not started again

It exits 2 when one of the six writes did not come within 30 minutes, when no process was there to kill at a write, or when nobody saw any message of the daemon.
It also exits 2 where the project has `role_service: true`: there the daemon sends its notices over NATS, where nobody sees them.

## The control

When a run holds, the script plants two faults into the readings of that same run: an agent that did nothing after the wait, and a slow command after the report.
The judge must name both, and the script prints `control ... red with the planted fault`.
When it does not, the run exits 2.
This shows that the judge reads the run's real conversation.
It does not show a launcher that forgets an open turn: that needs a build of Legion with that fault.

## What it needs

`AGENT_STAGING` is the absolute path of [`agent-staging.ts`](../agent-staging.ts); [its guide](agent-staging.md) says what that needs.
`launch_failure_limit` of the project must be at least 3, as it is when nobody sets it.
An agent that dies that often in the middle of its work, without one finished turn between the deaths, is not started again, and its architect is told.
Of the six kills at most two come one after the other without a finished turn, because the agent ends one turn between the start and the wait.

## Results

The script exits 0 when the case holds and 1 when it does not.
It exits 2 when the run did not show the case or an observation is missing.
`scripts/e2e/agent-kills.sh --self-test` gives the judge a good run and one run for each fault that it must name.
Each run of a case starts with the same check.
