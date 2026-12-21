# failure-on-main-stands.sh

- `failure-on-main-stands.sh`

  a tester's failure of work already on main stands, driven through the whole daemon `legion start` boots, over a PostgreSQL the caller names and a `nats-server` of the run's own, with GitHub's merge as a GitHub envelope and each role's registration, turns and completions over the daemon's own HTTP routes and worker stream:
  with the issue's own pull request merged at the head the tester tests, the tester's failing completion over `POST /legion/v1/handoff/complete` is taken `200`, never `409 FAILED_INPUTS_ON_MAIN`, whether it names that head or no commit;
  the issue holds one defect of kind `defect` at the tester and that head, whose text names the task and holds the report, the tester's phases row is linked to it, the tester's step ends failed, the architect is told, and the task goes on to its reviewer;
  and with the pull request open, the same failure records no defect and sends the work back to the implementer

```sh
LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
  [LEGION_E2E_NATS_BIN=<nats-server>] bash scripts/e2e/failure-on-main-stands.sh     # → "failure on main stands e2e: PASS in <n>s", exit 0
```

The live proof of INFRA-3570's spec v129 R7 on the completion route (the contract entry 20261219222820 `failed-inputs-on-main-stand`).
A current failing completion of a step whose own task has its own pull request merged is taken: no return can take merged work back, so the failure stands.
For the failed task the issue records a defect of kind `defect` at the completing role, at the head the completion names or, where it names none (the contract lets a tester's completion name none), at the head of the merged pull request, the work on main the record holds.
The defect's text names the task and holds the completion's record and summary, the completing role's phases row is linked to it (`phases.main_failure_defect_id`), the architect is told (`defect-reported`), and the task goes on as after a pass.
Runs on any Linux host with `go`, `git`, `jj` 0.38 or later (the daemon's boot refuses to start without them), `awk` and `python3` (for [`lib/loopback-dsn.py`](./lib/loopback-dsn.md#libloopback-dsnpy)) — no Docker, no cluster, no agent — so a Legion pod, CI and a devbox all run it.
`LEGION_TEST_PG_DSN` is required and names the PostgreSQL the daemon migrates and runs on;
the script starts none.
The DSN's host must be loopback: `prerequisites` refuses one that is not with exit 2, before the driver is built and before the broker starts.
The broker is the run's own: the `nats-server` `LEGION_E2E_NATS_BIN` names, or the `v2.15.4` that `packages/envoy` pins, which the script builds into a directory of its own, started with JetStream on a port the kernel picks for it and stopped on any exit.
The four checks below are [`lib/live-daemon-proof.sh`](./lib/live-daemon-proof.md#liblive-daemon-proofsh)'s.

| check | what it holds |
| :--- | :--- |
| `prerequisites` | `LEGION_TEST_PG_DSN` is set (the DSN itself is not printed), `go`, `awk` and `python3` are on PATH, the DSN names a loopback host, and a `nats-server` is named or built |
| `broker` | that `nats-server`, with JetStream, listening on a loopback address of the run's own and ready |
| `driver` | a test binary of `TestATesterFailureOfWorkOnMainStandsThroughTheCompletionRouteLive` (`internal/daemon/failure_on_main_live_test.go`, `-tags e2e`) |
| `proof` | the three cases below, each on a daemon of its own, each step printing what it drove and what it read back between its own `== <name>` and `ok <name>` |

Each case seeds one root implementing on an open pull request at `f3a…`, the proof's head padded with zeros to a full commit ID, holding its tree's slot, with its implementer's claim mid-launch, which the boot relaunches.
The implementer completes at that head, which hands testing to the tester, and the tester registers and takes its testing task.
Facts enter only as production's do:
GitHub's merge of the pull request as a `notifications.github.…` envelope on the `ENVOY_NOTIFICATIONS` stream;
the daemon's own HTTP routes for each role's registration, readiness, grants and completions;
and the daemon's worker stream for each role's turns, which the driver speaks as `legion worker-shim` does (`shimwire` frames).

| case | driven by | read back as |
| :--- | :--- | :--- |
| `on-main-naming-its-commit` | GitHub's merge of the pull request at the head into `main` while the tester tests; the tester's completion, verdict `fail`, naming that head | the pull request merged as the task's own (`pull_requests.merged_as_own`), the issue still in `testing`; the completion `200`; one defect, kind `defect`, role `tester`, at that head, its text naming task `default` and holding the report's record and summary; the tester's phases row holding that commit with `main_failure_defect_id` the defect's id, which the loader reads too; the tester's run (`step_starts`) ended and its step record on the board `failed`; the architect told `defect-reported`; the issue in `reviewing`, and the reviewer launched and sent its review task once the tester's turn ends |
| `on-main-naming-no-commit` | the same, the completion naming no commit | the same, the tester's phases row holding no commit, and the defect at the merged pull request's head |
| `control-pull-request-open` | no merge; the same completion naming the head | the completion `200`; no defect and no link on the tester's row; the tester's run ended and its step record `failed`; the issue back in `implementing`, and the implementer sent its implementing task again once the tester's turn ends |

What the proof stands in for lies outside the rule:
the broker is a native `nats-server`, GitHub is a REST stand-in for the one pull request (`liveGitHub`), Dispatch is the board the whole-daemon drivers share (`liveDispatch`, in `internal/daemon/dispatch_board_test.go`), which holds the handoff record each completion names and the step records the daemon writes, Envoy's listener is that harness's `noticeListener`, the two Apps' tokens are placeholders, and no agent runs:
every claim is launched by the package's fake runtime, which provisions its own workspace so the daemon clones nothing, and each role the proof acts as is driven over the daemon's own worker stream and HTTP routes.
The issue, its pull request, its slot and the implementer's claim are seeded through the store, as every daemon test seeds its fixture; the merge, the completions and the moves are driven.
The store is read for what no route shows whole: the issue's defects, the tester's phases row and run, and the pull request's row.
`FAILURE_ON_MAIN_STANDS_EVIDENCE_DIR` (default a fresh directory under `TMPDIR`, kept and printed) keeps the transcript, the `nats-server`'s log, and each case's daemon log in a directory named for the case, which the driver writes through `LEGION_E2E_DAEMON_LOG`.
