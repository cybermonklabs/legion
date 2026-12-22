# v-controller.sh

The daemon keeps one session on each open step of an issue's plan (requirement R42).
This script runs `TestABacklogAndTodoKeepOneSessionOnEachOpenStep` and `TestTheDaemonKeepsOpenStepsWhenADeploymentDropsARoleOrModel` in a build job through [`daemon-go-job.sh`](./daemon-go-job.md).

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
Each proof point prints `== <point>`, the issue's Dispatch status and the daemon's record of each claim of the issue (`GET /legion/v1/operator/claims`, what `legion claims list` reads), and `ok <point> (<s>s)`.
The operator route serves the three session lifecycle words — starting, running and failed to start — and `queued` when no session runs.
The first failure ends the test, and its sentence starts with the point's name.

The backlog test runs the example plan to its two open steps, the first steps of tasks `a` and `b`, each on its own agent.
The runtime answers whether it holds the issue's Sandbox, so the daemon runs its pod pass, every 200 ms.
The test counts each pass by its first statement, and fails `UNKNOWN pod pass` when it counts none.

| point | what it holds |
| :--- | :--- |
| `two open steps` | the first steps of `a` and `b` run at one time, each on its own agent |
| `backlog` | a person moves the issue to `backlog` in Dispatch; once its stop ends, the issue is still in the workflow at its generation, no claim has a process, each keeps its session and stands queued, and its admission slot is free |
| `todo` | a person moves the issue to `todo`; it returns to `in_progress` at the same generation with a slot, the agents of the open steps resume their sessions, and no new claim of the issue launches |

The registry test starts two open steps before each restart.
Step 2 of task `a` alone uses `prober`.
In the first case `prober` belongs to the deployment and the new deployment drops it.
In the second case `prober` belongs to the plan and the new deployment drops its `prober-model`.
Both deployments still list `retained-model`.

| point | what it holds |
| :--- | :--- |
| `boot with missing role` and `boot with missing model` | Once the boot's own fact is applied, both open steps keep their running processes, and no task or issue is held. |
| `step due with missing role` and `step due with missing model` | Once `a.2` is due, the workflow core refuses its start alone: one start error on record against the owed start, and one core-obligation notice to the controller, each naming the step, the role and the deployment's setting. No agent of `prober` launches, no claim fails, the controller gets no `worker-died` notice, and task `a` stays running at its step with no hold. |
| `repair missing role` and `repair missing model` | The registered plan changes the definition of `prober` to use `retained-model`, the same step `a.2` starts on that model, task `b` keeps its process, and the controller gets no repeat notice. |

## Controls

`--control` names one control: a patch of the daemon's code that puts back behaviour this release deleted.
The script runs the affected test under the patch first.
It runs both unpatched tests at the same commit only when the patched test fails at the named point.
The script refuses a patch that does not apply at the commit with exit 2: `the control does not apply at <commit>: regenerate it`.
It prints the patch's sha256.

| `--control` | patch | the point it must fail |
| :--- | :--- | :--- |
| `backlog-leave` | `v-controller-backlog-leave.patch`: a person's backlog takes the issue out of the workflow, and a todo admits it again | `backlog` |
| `lost-role-boot-stop` | `v-controller-lost-role-boot-stop.patch`: the boot holds a running task whose step at its place or later names a role or model the deployment no longer defines | `boot with missing role` |
| `registry-boot-refusal` | `v-controller-registry-boot-refusal.patch`: boot refuses a registered plan whose deployment no longer supplies a step's role or model | `boot with missing role` |

Each patch logs a line that starts `v-controller mutation:`.
The script reads that line from the log of the affected test.

A control bites only when all of these hold:

- the run at the commit passed;

- the patched run failed, and its daemon logged the mutation;

- the patched run printed the `ok` line of each point of its test before the control's point, and not that point's;

- the first failure of a point is the control's own sentence.

An incorrect failure or a failed unpatched run ends with `FAIL no control: <why>`.

## Verdict

The last line is `PASS`, `control bites at <point>`, `FAIL <why>`, or `UNKNOWN` with a path to the client log.
A pass needs the Job's `RESULT ... pass` and the `--- PASS:` line for each test ([`lib/go-tests-passed.sh`](./lib/go-tests-passed.md)), both daemon logs, and every `ok` line.
A skipped test or a selector that matches nothing does not pass.
The script exits 0 for a pass or a bite, 1 for `FAIL`, 2 for an input it refuses, and 3 if a job did not produce evidence.

## Evidence

The evidence directory holds `run/` and, with a control, `control-<control>/`: each is a [`daemon-go-job.sh`](./daemon-go-job.md) output directory, beside its client's output (`<dir>.client.log`) and exit status (`<dir>.status`).
`<dir>/test.txt` is the tests' own output, decoded from the step's `go test -json` log.
`<dir>/artifacts/v-controller-backlog-daemon.log` and `v-controller-registry-daemon.log` hold the daemons' JSON logs.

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
