# v-controller.sh

The daemon keeps one session on each open step of an issue's plan (requirement R42).
This script runs `TestTheDaemonKeepsOneSessionOnEachOpenStep` in a build job through [`daemon-go-job.sh`](./daemon-go-job.md).

```sh
LEGION_BUILD_JOB_SETTINGS=<settings.json> \
  bash scripts/e2e/v-controller.sh --ref <commit>     # a pass ends with "PASS", exit 0
LEGION_BUILD_JOB_SETTINGS=<settings.json> \
  bash scripts/e2e/v-controller.sh --ref <commit> --control <control>     # a bite ends with "control bites at <point>", exit 0
```

`--out <dir>` names the evidence directory, which must be new or empty.
By default, the script makes a fresh directory under `TMPDIR` and prints its path.

## The proofs

The test boots the whole daemon under the Kubernetes runtime's fake, over a real Dispatch whose events reach the daemon on its broker.
It runs the example plan, whose tasks `a` and `b` run at one time.
One test clock is every clock the daemon reads.
It starts 80 minutes behind the wall clock, so the rows the engine stamps on it after a jump are due by the outbox's wall clock.
The runtime answers whether it holds the issue's Sandbox, so the daemon runs its pod pass, every 200 ms.
The test counts each pass by its first statement, and fails `UNKNOWN pod pass` when it counts none.

The test walks six points in order.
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

A person's move of the issue to `backlog` and back to `todo`, and the return of the open steps' agents to their sessions at the same generation, is Agents B's (#11585), and B's tests walk those two points.
So is the registry proof (`TestTheDaemonKeepsOpenStepsWhenADeploymentDropsARoleOrModel` and its `registry-boot-refusal` control): with B, a task whose later step names a role or model the deployment dropped runs until that step is due, rather than stopping at the boot.

## Controls

`--control` names one control: a patch of the daemon's code that puts back behaviour this release deleted.
The script runs the test under the patch first.
It runs the unpatched test at the same commit only when the patched test fails at the named point.
The script refuses a patch that does not apply at the commit with exit 2: `the control does not apply at <commit>: regenerate it`.
It prints the patch's sha256.

| `--control` | patch | the point it must fail |
| :--- | :--- | :--- |
| `idle-release` | `v-controller-idle-release.patch`: the pod pass ends the claims of an issue whose pod has been quiet for the old idle period | `quiet past the old sleep` |
| `hand-over-gate` | `v-controller-hand-over-gate.patch`: a phase task waits while another claim of the issue is in a turn in its working copy | `ready task in another agent's turn` |
| `stored-suspension` | `v-controller-stored-suspension.patch`: a persistent hold stops a dead claim from launching again | `kill` |

Each patch logs a line that starts `v-controller mutation:`.
The script reads that line from the test's daemon log.

A control bites only when all of these hold:

- the run at the commit passed;

- the patched run failed, and its daemon logged the mutation;

- the patched run printed the `ok` line of each point before the control's point, and not that point's;

- the first failure of a point is the control's own sentence.

An incorrect failure or a failed unpatched run ends with `FAIL no control: <why>`.

## Verdict

The last line is `PASS`, `control bites at <point>`, `FAIL <why>`, or `UNKNOWN` with a path to the client log.
A pass needs the Job's `RESULT ... pass` and the test's `--- PASS:` line ([`lib/go-tests-passed.sh`](./lib/go-tests-passed.md)), the daemon log, and every `ok` line.
A skipped test or a selector that matches nothing does not pass.
The script exits 0 for a pass or a bite, 1 for `FAIL`, 2 for an input it refuses, and 3 if a job did not produce evidence.

## Evidence

The evidence directory holds `run/` and, with a control, `control-<control>/`: each is a [`daemon-go-job.sh`](./daemon-go-job.md) output directory, beside its client's output (`<dir>.client.log`) and exit status (`<dir>.status`).
`<dir>/test.txt` is the test's own output, decoded from the step's `go test -json` log.
`<dir>/artifacts/v-controller-daemon.log` holds the daemon's JSON log.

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
