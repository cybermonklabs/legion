# agent-view-cases.ts

[`agent-view-cases.ts`](../agent-view-cases.ts) runs the cases of a person who watches an agent of the launcher in Dispatch's live view, writes to it, stops it and runs a command beside it (INFRA-8609).
It is the person of [`agent-view-person.ts`](agent-view-person.md), and it needs a live agent that is idle.

`scripts/e2e/agent-view-cases.ts CASE SESSION --run-dir DIR` runs one case on the agent SESSION.
With no argument it lists the cases and the settings that each one needs.

Each run has three steps:

1. The case acts as the person and writes all that the views hear into `DIR/tape.json`.

2. The case judges the tape.

3. The case plants each of its faults in a copy of the tape, and the judge must find it.

The exit code is 0 when the case passes, 1 when it fails, and 2 when the result is not known.
A fault that the judge does not find makes the result not known.
Each wait goes to the tape with its end, and a wait that ran out makes the result not known.

`scripts/e2e/agent-view-cases.ts judge DIR` judges a tape again, without an agent.
`scripts/e2e/agent-view-cases.ts --self-test` judges made tapes of all cases, and needs no deployment.

`job`, `subagent` and `jobstop` are about background work of the agent.
In `job` the agent starts a command of 30 seconds in the background and ends its turn, and in `subagent` a subagent runs that command.
Within ten seconds of the end, the agent must start a turn of its own and repeat a line that only the command printed, and the view shows the end of the job once.
In `jobstop` a person stops a turn while the command runs, and the agent must still get the line, in a turn of its own or with the next message.
`AGENT_VIEW_JOB_CONTROL` makes `job` fail on purpose: with `detached` no program follows the command, so no turn starts, and with `silent` its output goes nowhere, so the agent cannot repeat the line.
[`agent-own-turns.md`](agent-own-turns.md) has the same with a task and a declared wait.

Two cases need a deployment that is wrong on purpose, to show that they can fail:

- `basic` must fail on an agent whose `envoy-agent` does not serve the view, since the view stays empty.

- `stranger` must fail when the third person may see the agent.
