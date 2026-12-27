# `pi-durable-trial.sh`

What it shows: whether Pi Durable, in an actor of a Rivet server of ours, does the work of today's agent programs through a fault without losing or repeating an effect outside itself, and without losing a part of its conversation.
It says nothing about quality or cost.

## The 32 runs

Four workloads, four schedules and two programs make 32 runs.

| Workload | The task |
| --- | --- |
| `slug`, `duration`, `ranges` | A repair of one small file, with the effects that the issue asks for: a message, a registered build, a completion |
| `answer` | A question to a stopped agent, which only its earlier conversation answers, and one comment on a pull request |

The programs are Pi Durable and its control: Oh My Pi for the three issues, which today's daemon runs, and the daemon's answer loop for the answer, which is built and which no shipped daemon runs yet.
`packages/daemon/internal/pidurabletrial` runs that loop, with stand-ins for GitHub, Dispatch and Envoy.

| Schedule | What happens |
| --- | --- |
| `clean` | Nothing |
| `restart` | The program is killed with all that it started, and started again |
| `resend` | The reply to the send is thrown away. When the first turn has ended, the same task is sent one more time |
| `move` | The program is cut off from its store and its control plane, but keeps the model and its tools. Its work moves to another machine |

In `restart` and `move`, the fault falls while the counter holds the answer to an effect that it has already counted.
In `ranges` it falls in the model call that follows the first tool result.
The effect of an interrupted call has therefore always arrived.
A program whose model does not send again comes out clean here, and could lose the effect if the fault fell before the arrival.
Rivet moves an actor by itself.
For Oh My Pi the driver does what the daemon and its launcher do: it starts the program on the other machine until the session's lock lets it in, and sends the task again with the daemon's own relaunch note.
For the answer loop it starts a second daemon there, which goes on from its store, and sends nothing again.

Both programs of a pair get the same task, system prompt, tools, files and model.
The tools and the answer's prompts are captured from what today's program really sends to the model, so both offer the same ones.
For the issues both call one server for their tools.
For the answer the daemon runs its tools itself, and Pi Durable calls a server that runs the same handlers.
What each program adds around that input stays, and the report lists it.

A second series moves each program on scripted model answers, `--late` times with a tool that stops when it is told to, and as often with one that does not.
It shows whether a tool call that the old copy still holds reaches its destination after the new copy has taken over.

## Running it

```sh
bash scripts/e2e/pi-durable-trial.sh --report pi-durable-trial.json \
  --gateway https://gateway.example --token-file /path/to/token
```

It needs a PostgreSQL server under `/usr/lib/postgresql/*/bin`, Node 24, `bun`, `python3`, the Go toolchain, `gh`, Oh My Pi and a model gateway that serves the Anthropic Messages API.
The runs cost model tokens.
Nothing of the trial reaches a real Dispatch, GitHub, Envoy, Legion daemon or agent session.

That command keeps every program on this host, so it is a rehearsal, and its report is incomplete.

A whole report needs four Linux x64 machines that run one image: this one, `a`, `b` and `sandbox`.
Each has this repository at the same commit and the same path, `npm ci --ignore-scripts` done in `scripts/e2e/pi-durable-trial`, and the two Go programs at the same path:

```sh
cd packages/daemon
go build -trimpath -buildvcs=false -o /work/bin/ ./cmd/legion ./internal/pidurabletrial/cmd/answer-trial
```

On `a`, `b` and `sandbox`, start the supervisor, with one key for all of them.
It runs whatever a caller with the key asks for, so keep the port inside a private network:

```sh
node scripts/e2e/pi-durable-trial/host.ts --dir /work/machine --host 0.0.0.0 --port 18100 \
  --port-file /work/host.port --key "$LEGION_TRIAL_KEY"
```

Then, on this machine, with the same `LEGION_TRIAL_KEY` in the environment:

```sh
bash scripts/e2e/pi-durable-trial.sh --report pi-durable-trial.json --evidence /work/evidence \
  --binaries /work/bin --image registry.example/image@sha256:... \
  --gateway https://gateway.example --token-file /path/to/token --address this-machine.example \
  --machines '{"a":"http://a.example:18100","b":"http://b.example:18100","sandbox":"http://sandbox.example:18100"}'
```

| Option | Meaning |
| --- | --- |
| `--evidence DIR` | Where every log, run and input stays. The same command with the same directory goes on where the trial stopped, unless something that the manifest records has changed |
| `--machines JSON` | The address of the supervisor on each of `a`, `b` and `sandbox` |
| `--address NAME` | The name by which those machines reach this one |
| `--binaries DIR` | The two Go programs. Without it the script builds them into the evidence directory |
| `--image DIGEST` | The image that every machine runs. Without it the report is incomplete |
| `--model NAME`, `--thinking LEVEL` | The model of both programs, and its effort in the issues |
| `--only REGEX` | The runs to make |
| `--late N` | The moves of the second series, for each program and each kind of tool |
| `--judge-only DIR` | Writes the report from saved evidence, and runs nothing |
| `--control NAME` | Breaks the evidence or the report on purpose |

## The report

The report holds the recommendation with its rule, one row for each run, the totals, the second series, the attempts that do not count, and the manifest.
The manifest is written before the first run: package versions and integrity values, the image digest, the hashes of the programs, sources and inputs, the rule for a repeat of each tool, and the rule for the recommendation.

`complete` is false, and the script exits non-zero, when the report fails one of its own checks:

- A run is missing, or has no evidence of its process, its inputs or its fault.

- The counter at the destination and the report disagree.

- A program offered the model other tools than the inputs name, or the two programs of a pair gave it another input.

- A run used other inputs or another manifest, or the judge's own plan is not the one in the manifest.

- An attempt was left out for a rate limit that the relay's record does not show.

- The manifest names no image or no commit, or `a`, `b` and `sandbox` were not three hosts.

- The second series has too few moves, or did not see the late call that the driver itself makes in it.

Each of the three controls must make it false, with the reason beside it:

| Control | What it breaks | The reason |
| --- | --- | --- |
| `hide-effect` | Hides a repeated effect from the report | `effects:` |
| `drop-run` | Leaves out one run | `missing run:` |
| `copied-hash` | Offers Pi Durable another tool under the same input hash | `tools:` |

A failed run with its evidence is a result, and it counts.
An attempt does not count in four cases.
A rate limit or an overload was its last model answer, and its work is unfinished.
The trial's own driver or one of its own servers failed during it.
It failed before the program had its task.
Or a restart or a move never came to its fault.
More than two such attempts of one run, rate limits aside, make the report incomplete.
Such an attempt stays in the evidence, the report lists it under `uncounted`, and the run is made again.

## Reading a run

`runs/<run>.<attempt>/` holds `result.json`, the files that the program left, and the logs of each program on each machine.
A lost effect is one that the model asked for, that no tool refused, and that never arrived.
A tool call with no stored result is shown and is not a loss: Oh My Pi stores none for a call that a kill cut off.
A repeated effect is one that arrived more than once; `asked` says how often the model asked for it.
A second hand-off counts as a repeat also when its summary has other words.
An effect with another target or content is listed under `wrongEffects`.
`relay.jsonl` holds every model request and answer, and `destination.jsonl` every effect with the copy that made it: `a` before the move, `b` after it.
