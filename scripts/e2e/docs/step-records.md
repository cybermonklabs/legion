# step-records.sh

- `step-records.sh`

  each phase of an issue leaves a step record on its Dispatch issue, and a person reads the records back with the real `dispatch steps` command, driven against the real Dispatch server this checkout builds, on a database of its own, and the whole daemon booted with `dispatch_url` at it, over a PostgreSQL the caller names and a `nats-server` of the run's own, with one issue that walks planning to done with one failed review:
  the whole Dispatch server stops once the issue is in reviewing for the second time; the review approves, but sign-off is refused `502 DISPATCH_FAILED`, leaving the issue accepting with no applied sign-off fact.
  The same server restarts for the acceptance status write, then stops after that write lands and before the sign-off fact applies.
  The sign-off applies and the retro completes in that outage; `dispatch steps` fails naming the unreachable server, and the daemon's outbox holds the issue's step records unfinished.
  Dispatch restarts again on the same database and port; the ended second review, acceptance and retro records reach it within the outbox's longest backoff and one lease.
  Only then does the merge walk the issue to done, and its ended record reaches Dispatch within the same bound of the merge;
  `dispatch steps --issue <KEY>`, run as a person with their personal token, prints `<KEY>: 10 steps in 1 tasks`, the line `task default needs …` of the default plan, which the check passes over, and the ten runs, each ended with its result and an agent, each of kind `step` with its model, and reports the failed review missing once its record is deleted from Dispatch's database;
  a step write that names another session is refused `403 STEP_WRITER`, and the same body as the daemon's own session is taken.
  No GitHub, no cluster

```sh
LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
  [LEGION_E2E_NATS_BIN=<nats-server>] bash scripts/e2e/step-records.sh     # → "step records e2e: PASS in <n>s", exit 0
```

`bazel test //scripts:step_records_test` runs the script whole on inputs that its target declares ([`lib/proofs.bzl`](./lib/proofs.md#libproofsbzl)), so it builds nothing and uses no network.
The prerequisites below are those of a run by hand.

The live proof that each phase of an issue leaves a step record on its Dispatch issue and that a person reads the records back with `dispatch steps`.
It runs on any Linux host with `go`, `git`, `jj` 0.38 or later (the daemon's boot refuses to start without them), `awk`, `bun` (after `bun install` at the checkout's root) and `python3` (for [`lib/loopback-dsn.py`](./lib/loopback-dsn.md#libloopback-dsnpy)) — no Docker, no cluster, no GitHub, no deployed Dispatch.
`LEGION_TEST_PG_DSN` is required, its host must be loopback, and, as for [`handoff-records.sh`](./handoff-records.md#handoff-recordssh), the driver also creates Dispatch's own database on that server and drops it on exit, so the DSN's role must be allowed to create and drop databases and the server must offer `pgvector`.
The script starts no database, and the broker is the run's own.
The four checks are [`lib/live-daemon-proof.sh`](./lib/live-daemon-proof.md#liblive-daemon-proofsh)'s;
before them the script refuses a host with no `bun` or no `node_modules`, and exports `LEGION_E2E_REPO_ROOT`, the checkout the driver builds Dispatch from and runs the CLI out of.

| check | what it holds |
| :--- | :--- |
| `prerequisites` | as for [`handoff-records.sh`](./handoff-records.md#handoff-recordssh) |
| `broker` | that `nats-server`, with JetStream, listening on a loopback address of the run's own and ready |
| `driver` | a test binary of `TestStepRecordsLive` (`internal/daemon/step_records_live_test.go`, `-tags e2e`) |
| `proof` | the steps below, each printing what it drove and what it read back between its own `== <name>` and `ok <name>` |

Nothing of the record path is stood in for.
The driver starts Dispatch as `handoff-records.sh`'s driver does (`startHandoffDispatch`), on a database of its own with NATS off, creates a project of the run's own (`SR<6 hex>`), sets `acme/widgets` as its default repository, and creates one issue, in progress with the `legion` label.
It seeds that issue in the daemon's store at `admitted` with its design gate approved and an open pull request at a clean head, and boots the whole daemon through `run`, the function `legion start` calls, with `dispatch_url` at that server, so each step record goes through the daemon's outbox and its Dispatch client to the real `PUT /api/v1/issues/{key}/steps/{id}`.
The issue walks as the package's whole-daemon tests walk it (`stepRecordsRig`, `internal/daemon/step_records_rig_test.go`):
each role over the daemon's worker stream and its own routes, each answer a `message_end` frame naming the model `stand-in/model`, each handoff record written to Dispatch under the role's own session;
a person's review and GitHub's merge as envelopes on the broker; and the architect's sign-off through `POST /legion/v1/signoff`.
The reader is the real `dispatch` CLI (`bun packages/envoy-client/bin/dispatch.ts steps --issue <KEY>`), run as a person's own shell runs it by hand (`DISPATCH_HOST=omp`, a session of its own, `DISPATCH_URL`) with the personal token Dispatch minted for the person who set the project up (`POST /api/v1/me/agent-tokens`), and with a home, configuration file (absent) and session state of the run's own.

| step | driven by | read back as |
| :--- | :--- | :--- |
| `walk-to-the-second-review-with-dispatch-up` | planning, implementing and testing, each completing with its handoff record; a person's review requesting changes on the pull request's head; implementing and testing again | the issue in `implementing` after the review, then in `reviewing` again; each of those completions reads its handoff record from Dispatch, which is why Dispatch is up for them (with it stopped, the completion is refused `502 DISPATCH_READ_FAILED`) |
| `a-phase-moves-while-dispatch-is-down` | the whole Dispatch process stopped (SIGINT); the second review approving; an offline sign-off attempt; the same server restarted for the acceptance status write, then stopped through `afterSignOffStatusWrite` after the write lands and before the sign-off fact applies; the successful sign-off and the retro's completion in that outage; Dispatch restarted again on the same database and port; GitHub's merge only after the three outage records are read back | the offline sign-off is refused `502 DISPATCH_FAILED`, the issue stays accepting and no sign-off fact is applied; control during the second whole-server outage: `dispatch steps` exits non-zero with `Dispatch at <url> is unreachable`, and the daemon's outbox holds the issue's `step_record` rows unfinished; within the outbox's longest backoff and one lease (94 s) after the second restart, `dispatch steps` prints the review's second run, the acceptance and the retro, each ended `passed`; then the merge walks the issue to `verifying`, where its close waits for the read of its checks from Dispatch, and that read closes it, `done`, since the project runs no production check and the issue has no check to wait for; within the same bound after the merge `dispatch steps` prints the merge ended `passed` |
| `walk-to-done-with-one-failed-review` | `dispatch steps --issue <KEY>` as the person | the header `<KEY>: 10 steps in 1 tasks`, the line of the plan's one task (`task default needs []: 1 planner passed, …`), which the parse passes over as no run, and exactly ten lines of runs: step 1; steps 2 and 3 attempts 1 and 2; step 4 attempt 1 `failed` and attempt 2 `passed`; step 5; the retro; the merge; each of task `default` with its role and type, an agent, a start, an end and its result, and each of kind `step` with the model `stand-in/model`; control: the failed review's record deleted from Dispatch's database (its `workflow_nodes` row and every `workflow_tuples` row naming it), the same parse of the same command reports `4 step reviewer review attempt 1 … failed` missing |
| `a-write-that-names-another-session-is-refused` | a step write to a new id with the agent's bearer and the actor `ses_step_agent`; then the same body with the daemon's own credential (the token its `dispatch_token_file` holds) and the actor `legion-daemon:<PROJECT>` | `403 STEP_WRITER` and no record of that id; control: `200` and the record read back; what the check holds, and no more: a write that names another session is refused, while a credential that proves no session can still name the daemon's session, as it can for the daemon's status writes |

Each read of the runs also wants each step and the retro to print `set stand-in/model answered stand-in/model=1(100%) profile legacy`: each agent answers once a run.
The merge prints `set - answered unknown`, since its agent never registers and no read of its calls is answered.

The final `a-launch-profile` step uses a second issue through the same native rig.
It switches the project from the omitted setting to `rebuilt`, restarts the daemon while the pane keeps its session, refuses one relaunch try and holds the next.
The operator and state answers must still name `legacy`, as must the root architect that has not relaunched.
The actual same-session launch opens a distinct planning run: the old run ends `stopped` with `profile legacy`, and the new one ends `passed` with `profile rebuilt`.
One more relaunch without a profile change stays in that new run and adds its calls there.
The proof reads every immutable launch row and both CLI records, and rejects controls that relabel either run with the other profile.
`actual-launch-profile-steps.txt` in `STEP_RECORDS_EVIDENCE_DIR` is the raw, actually captured `dispatch steps` answer, suitable for a downstream reader fixture.
After the proof, record the tested source head beside it with `git rev-parse HEAD | tee "$STEP_RECORDS_EVIDENCE_DIR/actual-launch-profile-head.txt"`.
The unit state table `TestLaunchProfileTracksActualRuns` also covers a process that dies before registration or ready, a final frame that inserts its launch row first, and an unknown older launch whose row `KeepRead` inserts first.
It also holds a fresh Claude Code start while an authenticated final frame inserts its new-profile row, stops the daemon before the locator write, and requires the recovered launch to start another fresh session rather than resume the old profile's transcript.
The supervisor regressions `TestAClaudeCodeProfileSwitchKeepsItsForgetAcrossAnEarlyLaunchRow` and `TestAClaudeCodeProfileSwitchWaitsForItsForgetWrite` cover a refused locator write and both refused and unanswered writes of the profile-change forget.
A second crash case keeps a late final with an unknown profile after the earlier daemon's private launch facts are gone, switches to legacy, and requires a fresh Claude Code session instead of resuming the rebuilt transcript.
It checks the retained unknown launch row, all final counts, the public profiles and both run records.
`SessionRun.Profile` stays private in the existing session JSON; registration records it with the transcript, a finished turn keeps it, and forgetting the transcript clears it.

What the proof stands in for lies outside the records:
the broker is a native `nats-server`; GitHub's REST API is the driver's stand-in for the one pull request;
the Apps' tokens are placeholders; Envoy's listener is the package's `noticeListener`;
and no agent runs: each claim is launched by the package's fake runtime, which provisions its own workspace, and played by the driver over its pane's connection.
`STEP_RECORDS_EVIDENCE_DIR` (default a fresh directory under `TMPDIR`, kept and printed) keeps the transcript, the `nats-server`'s log, the daemon's own, Dispatch's (`dispatch.log`) and the driver's output.
