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

`basic` asks the model for an answer that needs thought.
A model can send no reasoning, and then the view has none to show.
So the case asks the counter of the deployment, with `--reasoned`, how many answers came with reasoning, and with none the result is not known.
A model can also send its reasoning together with the first words of the answer, and then no view can show it first.
So with `--reasoned-first` the counter says how many answers sent it clearly before, and with none that part is not known.

`rewind` takes a message back while the agent writes a long answer, and not while a command runs.
Codex counts a running command as a background job and then refuses, and Oh My Pi can end a command when the next message comes.
`AGENT_VIEW_PROGRAM` names the program of the agent, since Claude Code and Codex cannot go back behind the first turn.

Two cases need a deployment that is wrong on purpose, to show that they can fail:

- `basic` must fail on an agent whose `envoy-agent` does not serve the view, since the view stays empty.

- `stranger` must fail when the third person may see the agent.
