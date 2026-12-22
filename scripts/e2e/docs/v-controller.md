# v-controller.sh

The daemon keeps one session on each open step of an issue's plan (requirement R42).
This script runs `TestTheDaemonKeepsOneSessionOnEachOpenStep` and `TestTheDaemonKeepsOpenStepsWhenADeploymentDropsARoleOrModel` in a build job through [`daemon-go-job.sh`](./daemon-go-job.md).

```sh
LEGION_BUILD_JOB_SETTINGS=<settings.json> \
  bash scripts/e2e/v-controller.sh --ref <commit>     # a pass ends with "PASS", exit 0
LEGION_BUILD_JOB_SETTINGS=<settings.json> \
  bash scripts/e2e/v-controller.sh --ref <commit> --control <control>     # a bite ends with "control bites at <point>", exit 0
```

`--out <dir>` names the evidence directory, which must be new or empty.
By default, the script makes a fresh directory under `TMPDIR` and prints its path.

## The proofs

Both tests boot the whole daemon under the Kubernetes runtime's fake, over a real Dispatch whose events reach the daemon on its broker.
The first test runs the example plan, whose tasks `a` and `b` run at one time.
One test clock is every clock the daemon reads.
It starts 80 minutes behind the wall clock, so the rows the engine stamps on it after a jump are due by the outbox's wall clock.
The runtime answers whether it holds the issue's Sandbox, so the daemon runs its pod pass, every 200 ms.
The test counts each pass by its first statement, and fails `UNKNOWN pod pass` when it counts none.

The first test walks eight points in order.
Each proof point prints `== <point>`, the issue's Dispatch status and the daemon's record of each claim of the issue (`GET /legion/v1/operator/claims`, what `legion claims list` reads), and `ok <point> (<s>s)`.
The operator route serves the three session lifecycle words — starting, running and failed to start — and `queued` when no session runs.
The first failure ends the test, and its sentence starts with the point's name.

| point | what it holds |
| :--- | :--- |
| `two tasks at one time` | the first steps of `a` and `b` run at one time, on two agents in two directories of the issue's one pod |
| `kill` | the process of `a`'s open step dies; the launcher refuses the next start, the claim records the refusal, and `b` keeps its process |
| `start again` | the daemon starts `a`'s agent again in its session, and gives it `a`'s step again |
| `quiet past the old sleep` | the clock moves past the old idle release's 10 minutes of quiet; after two pod passes and two sweeps, every claim keeps its process and runs |
| `quiet past the old backstop` | the clock moves past the old backstop's 60 minutes more; every claim keeps its process, and a task sent again goes only to its own open step |
| `ready task in another agent's turn` | `b`'s implementer completes inside a turn of its own; the first task of `b`'s reviewer reaches it within 10 s of its ready, while that turn is still open |
| `backlog` | a person moves the issue to `backlog` in Dispatch; no claim has a process, each keeps its session, and its admission slot is free |
| `todo` | a person moves the issue to `todo`; it returns to `in_progress` at the same generation with a slot, and the agents of the open steps resume their sessions |

The registry test starts two open steps before each restart.
Step 2 of task `a` alone uses `prober`.
In the first case `prober` belongs to the deployment and the new deployment drops it.
In the second case `prober` belongs to the plan and the new deployment drops its `prober-model`.
Both deployments still list `retained-model`.

| point | what it holds |
| :--- | :--- |
| `boot with missing role` and `boot with missing model` | The daemon boots and both open steps keep their running processes. |
| `step due with missing role` and `step due with missing model` | Once `a.2` is due, its claim records `failed to start`, the exact unavailable role or model and no process, and the controller gets one `worker-died` notice that names the issue, task and step. |
| `repair missing role` and `repair missing model` | The registered plan changes the definition of `prober` to use `retained-model`, the same step `a.2` starts on that model, task `b` keeps its process, and the controller gets no repeat notice. |

## Controls

`--control` names one control: a patch of the daemon's code that puts back behaviour this release deleted.
The script runs the affected test under the patch first.
It runs both unpatched tests at the same commit only when the patched test fails at the named point.
The script refuses a patch that does not apply at the commit with exit 2: `the control does not apply at <commit>: regenerate it`.
It prints the patch's sha256.

| `--control` | patch | the point it must fail |
| :--- | :--- | :--- |
| `idle-release` | `v-controller-idle-release.patch`: the pod pass ends the claims of an issue whose pod has been quiet for the old idle period | `quiet past the old sleep` |
| `hand-over-gate` | `v-controller-hand-over-gate.patch`: a phase task waits while another claim of the issue is in a turn in its working copy | `ready task in another agent's turn` |
| `stored-suspension` | `v-controller-stored-suspension.patch`: a persistent hold stops a dead claim from launching again | `kill` |
| `registry-boot-refusal` | `v-controller-registry-boot-refusal.patch`: boot refuses a registered plan whose deployment no longer supplies a step's role or model | `boot with missing role` |

Each patch logs a line that starts `v-controller mutation:`.
The script reads that line from the log of the affected test.

A control bites only when all of these hold:

- the run at the commit passed;

- the patched run failed, and its daemon logged the mutation;

- the patched run printed the `ok` line of each point before the control's point, and not that point's;

- the first failure of a point is the control's own sentence.

An incorrect failure or a failed unpatched run ends with `FAIL no control: <why>`.

## Verdict

The last line is `PASS`, `control bites at <point>`, `FAIL <why>`, or `UNKNOWN` with a path to the client log.
A pass needs the Job's `RESULT ... pass` and the `--- PASS:` line for each test ([`lib/go-tests-passed.sh`](./lib/go-tests-passed.md)), both daemon logs, and every `ok` line.
A skipped test or a selector that matches nothing does not pass.
The script exits 0 for a pass or a bite, 1 for `FAIL`, 2 for an input it refuses, and 3 if a job did not produce evidence.

## Evidence

The evidence directory holds `run/` and, with a control, `control-<control>/`: each is a [`daemon-go-job.sh`](./daemon-go-job.md) output directory, beside its client's output (`<dir>.client.log`) and exit status (`<dir>.status`).
`<dir>/test.txt` is the test's own output, decoded from the step's `go test -json` log.
`<dir>/artifacts/v-controller-daemon.log` and `v-controller-registry-daemon.log` hold the daemons' JSON logs.

## Real parts and stand-ins

| part | in this check |
| :--- | :--- |
| Dispatch | the real server that the commit's `packages/envoy` builds, with its events on the daemon's broker |
| daemon | the whole daemon, booted in the test's process |
| PostgreSQL, `nats-server`, `git` | real, in the Job |
| GitHub | a fake REST API over a real git repository |
| runtime | the Kubernetes runtime's fake: the issue's pod is a directory of the test's own |
| agents and models | none run: the test plays each agent over the worker stream |

The check shows nothing about a real pod, a real Kubernetes API or a model session.
