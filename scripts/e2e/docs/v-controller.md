<<<<<<< A
=======
# v-controller.sh

- `v-controller.sh`

  check v-controller (amendment R42): the whole daemon keeps one session on each open step of an issue's plan.
  The script runs `TestTheDaemonKeepsOneSessionOnEachOpenStep` (`packages/daemon/internal/daemon/open_step_sessions_test.go`) off this machine, in a build Job of [`daemon-go-job.sh`](./daemon-go-job.md).
  Dispatch, the PostgreSQL, the `nats-server` and `git` are real.
  GitHub, the runtime and the agents are stand-ins.
  No GitHub, no cluster

```sh
LEGION_BUILD_JOB_SETTINGS=<settings.json> \
  bash scripts/e2e/v-controller.sh --ref <commit>     # a pass ends with "PASS", exit 0
LEGION_BUILD_JOB_SETTINGS=<settings.json> \
  bash scripts/e2e/v-controller.sh --ref <commit> --control <control>     # a bite ends with "control bites at <point>", exit 0
```

`--out <dir>` names the evidence directory, which must be new or empty.
By default, the script makes a fresh directory under `TMPDIR` and prints its path.

## The test

The test boots the whole daemon under the Kubernetes runtime's fake, over a real Dispatch whose events reach the daemon on its broker.
The issue runs the spec's example plan, whose tasks `a` and `b` run at one time.
One test clock is every clock the daemon reads.
It starts 80 minutes behind the wall clock, so the rows the engine stamps on it after a jump are due by the outbox's wall clock.
The runtime answers whether it holds the issue's Sandbox, so the daemon runs its pod pass, every 200 ms.
The test counts each pass by its first statement, and fails `UNKNOWN pod pass` when it counts none.

The test walks eight points in order.
Each point prints `== <point>`, the issue's Dispatch status and the daemon's record of each claim of the issue (`GET /legion/v1/operator/claims`, what `legion claims list` reads), and `ok <point> (<s>s)`.
Each record must read as one of R42's three words: starting, running or failed to start.
The first failure ends the test, and its sentence starts with the point's name.

| point | what it holds |
| :--- | :--- |
| `two tasks at one time` | the first steps of `a` and `b` run at one time, on two agents in two directories of the issue's one pod |
| `kill` | the process of `a`'s open step dies, the daemon starts it again, and the pod's launcher refuses that one start: the record reads failed to start with the refusal, and `b` keeps its process |
| `start again` | the daemon starts `a`'s agent again in its session, and gives it `a`'s step again |
| `quiet past the old sleep` | the clock moves past the old idle release's 10 minutes of quiet; after two pod passes and two sweeps, every claim keeps its process and runs |
| `quiet past the old backstop` | the clock moves past the old backstop's 60 minutes more; every claim keeps its process, and a task sent again goes only to its own open step |
| `ready task in another agent's turn` | `b`'s implementer completes inside a turn of its own; the first task of `b`'s reviewer reaches it within 10 s of its ready, while that turn is still open |
| `backlog` | a person moves the issue to `backlog` in Dispatch; its work is saved, no claim has a process, each keeps its session, and its admission slot is free |
| `todo` | a person moves the issue to `todo`; the issue is back `in_progress` at the same generation with a slot, and the agents of the open steps resume their sessions with the saved work |

## Controls

`--control` names one control: a patch of the daemon's code that puts back behaviour this release deleted.
The script runs the test at the commit and, at the same time, the test with the patch applied.
The script refuses a patch that does not apply at the commit with exit 2: `the control does not apply at <commit>: regenerate it`.
It prints the patch's sha256.

| `--control` | patch | the point it must fail |
| :--- | :--- | :--- |
| `idle-release` | `v-controller-idle-release.patch`: the pod pass releases an issue whose claims were all quiet for the old idle period | `quiet past the old sleep` |
| `hand-over-gate` | `v-controller-hand-over-gate.patch`: a phase task waits while another claim of the issue is in a turn in its working copy | `ready task in another agent's turn` |
| `stored-suspension` | `v-controller-stored-suspension.patch`: a stored stop keeps the claim whose process died from being started again: the death ends its session to `queued`, and every later launch of it is refused while its last death is newer than its last ready | `kill` |

Each patch logs a line that starts `v-controller mutation:` in the daemon's log, which the test keeps as the Job's artifact `v-controller-daemon.log`.

A control bites only when all of these hold:

- the run at the commit passed;

- the patched run failed, and its daemon logged the mutation;

- the patched run printed the `ok` line of each point before the control's point, and not that point's;

- the first failure of a point is the control's own sentence.

Every other ending is `FAIL no control: <why>`.

## Verdict

The last line is `PASS`, `control bites at <point>`, or `FAIL <why>`.
A pass needs the Job's `RESULT ... pass`, the test's own `--- PASS:` line ([`lib/go-tests-passed.sh`](./lib/go-tests-passed.md)) and the `ok` line of all eight points, so a `-run` that matched nothing, or a test that skipped, passes nothing.
The script exits 0 for a pass or a bite, 1 for a `FAIL`, 2 for an input it refuses, and 3 when a Job gave no evidence.

## Evidence

The evidence directory holds `run/` and, with a control, `control-<control>/`: each is a [`daemon-go-job.sh`](./daemon-go-job.md) output directory, beside its client's output (`<dir>.client.log`) and exit status (`<dir>.status`).
`<dir>/test.txt` is the test's own output, decoded from the step's `go test -json` log.
`<dir>/artifacts/v-controller-daemon.log` is the daemon's whole JSON log.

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
>>>>>>> A-target
