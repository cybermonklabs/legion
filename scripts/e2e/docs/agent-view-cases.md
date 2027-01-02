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

Two cases need a deployment that is wrong on purpose, to show that they can fail:

- `basic` must fail on an agent whose `envoy-agent` does not serve the view, since the view stays empty.

- `stranger` must fail when the third person may see the agent.
