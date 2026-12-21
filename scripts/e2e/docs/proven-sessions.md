# proven-sessions.sh

- `proven-sessions.sh`

  a Legion project's proven sessions hold end to end, driven against the real Dispatch server this checkout builds, on a database of its own, and the whole daemon booted on `dispatch_token_broker` with `dispatch_url` at it, over a PostgreSQL the caller names and a `nats-server` of the run's own, with one Legion root and its architect:
  the daemon's publication of the root's role holders is written by its own session, proven;
  with the project's proven sessions on, Dispatch takes the managing architect's `todo` on a new child of the root on the architect's own token, and refuses a forged architect: the shared token's role holders naming a session the daemon never gave a role (`403 ROLE_HOLDER_NOT_PROVEN`), that session's own `todo` on a child (`403 STATUS_WRITE_NOT_PERMITTED`), and the shared token naming the real architect (`403 STATUS_WRITE_NOT_PERMITTED`);
  control, run first: with the project's proven sessions off, Dispatch takes the forged role holders and the forged architect's `todo`, and the run fails at those two checks alone.
  No GitHub, no cluster

```sh
LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
  [LEGION_E2E_NATS_BIN=<nats-server>] bash scripts/e2e/proven-sessions.sh     # → "proven sessions e2e: PASS in <n>s", exit 0
LEGION_TEST_PG_DSN=... bash scripts/e2e/proven-sessions.sh --control         # → "proven sessions control e2e: FAIL at proof after <n>s", exit 1
```

The live proof that the daemon's role holders carry its session's proof and that Dispatch judges a managing architect from that proof, not from a name, run before the change merges.
It runs on any Linux host with `go`, `git`, `jj` 0.38 or later (the daemon's boot refuses to start without them), `awk` and `python3` (for [`lib/loopback-dsn.py`](./lib/loopback-dsn.md#libloopback-dsnpy)): no Docker, no cluster, no GitHub, no deployed Dispatch.
`LEGION_TEST_PG_DSN` is required, its host must be loopback, and, as for [`handoff-records.sh`](./handoff-records.md#handoff-recordssh), the driver also creates Dispatch's own database on that server and drops it on exit, so the DSN's role must be allowed to create and drop databases and the server must offer `pgvector`.
The script starts no database, and each run's broker is its own.
A run takes four to ten minutes, most of it building Dispatch and the driver.

The script's own checks come first: `prerequisites`, as for [`handoff-records.sh`](./handoff-records.md#handoff-recordssh), with the `nats-server` from `LEGION_E2E_NATS_BIN` or built at `packages/envoy`'s pin, and `driver`, one test binary of `TestProvenSessionsLive` (`internal/daemon/proven_sessions_live_test.go`, `-tags e2e`).
Both runs take that binary and that `nats-server`.
Then `control` makes the control's run in a subshell, so its exit trap and end mark are the subshell's ([`lib/run-verdict.sh`](./lib/run-verdict.md#librun-verdictsh)).
That run must end with status 1, its `proof.log` must hold `FAIL forged-role-holders-refused: Dispatch took the forged write: ` and `FAIL forged-architect-todo-refused: Dispatch took the forged write: `, no other `FAIL` line, and the `ok` line of every other step.
A control that ends any other way fails the script at `control`, before the proof's run starts; `--control` makes the control's run alone.
Then `proof` makes the proof's run.
Each run's checks are [`lib/live-daemon-proof.sh`](./lib/live-daemon-proof.md#liblive-daemon-proofsh)'s:

| check | what it holds |
| :--- | :--- |
| `prerequisites` | as for [`handoff-records.sh`](./handoff-records.md#handoff-recordssh) |
| `broker` | that `nats-server`, with JetStream, listening on 127.0.0.1 and ready |
| `driver` | the script's driver binary, which this check builds only for `--control` alone |
| `proof` | the steps below, each printing what it drove and what it read back between its own `== <name>` and `ok <name>`, or `FAIL <name>: <why>`; every step runs whatever the one before answered |

The driver sets the run up as `provenSessionsRun` (`internal/daemon/proven_sessions_scratch_dispatch_test.go`) does, over the walk's rig of the package's whole-daemon tests (`stepRecordsRig`).
It starts Dispatch as `handoff-records.sh`'s driver does (`startHandoffDispatch`), creates a project of the run's own (`SR<6 hex>`) and one issue in progress with the `legion` label, and starts Dispatch again with that project in `DISPATCH_PARENT_STATUS_RULE_PROJECTS`: Dispatch judges who writes a child's status only in the projects its parent-status rule lists.
In the proof's run a person then turns the project's proven sessions on (`PUT /api/v1/projects/{key}/proven-sessions`); the control's run leaves them off.
The driver seeds the issue in the daemon's store as an admitted root with its architect's claim mid-launch, and boots the whole daemon through `run`, the function `legion start` calls.
The daemon trades its machine identity at the package's test broker (`scratch_broker_test.go`) for a token of `legion-daemon:<PROJECT>` that holds `legion-status`, and Dispatch reads every token back at that broker.
The architect's pane is played by the driver over the daemon's worker stream, registered under a session of its own.
Each session's own token is one the broker mints for that session, naming the project, as a pod's exchange mints its role's ([`packages/dispatch/e2e/fake-broker-exchange.ts`](../../../packages/dispatch/e2e/fake-broker-exchange.ts)), presented under DPoP with a proof of a key of the call's own.

| step | driven by | read back as |
| :--- | :--- | :--- |
| `proven-sessions-setting` | the run's setting | `GET /api/v1/projects` lists the project with `proven_sessions` `true` in the proof's run and `false` in the control's |
| `daemon-role-holders-carry-the-proof` | the daemon's own publication of the root's role holders once the architect registered | the root's `issue.role_holders_changed` that names the architect's session is written by session `legion-daemon:<PROJECT>`, `proven: true` |
| `managing-architect-todo-taken` | a person creates a child of the root; the architect, on a token of its session, `PATCH /api/v1/issues/{child}` with status `todo` | `200`, and the child's status event names the architect's session, `proven: true` |
| `forged-role-holders-refused` | the shared agent token, as session `legion-daemon:<PROJECT>` in its body, `PUT /api/v2/issues/{root}/role-holder-session-set` with the stored set and a session the daemon never gave a role as a second architect | `403 ROLE_HOLDER_NOT_PROVEN`, and the stored set holds no such session |
| `forged-architect-todo-refused` | a person creates a second child; that session, on a token of its own, sets it to `todo` | `403 STATUS_WRITE_NOT_PERMITTED`, and the child stays in triage with no new event |
| `named-architect-without-proof-refused` | a person creates a third child; the shared agent token, naming the real architect in its body, sets it to `todo` | `403 STATUS_WRITE_NOT_PERMITTED`, and the child stays in triage with no new event |

In the control's run, Dispatch takes the forged role holders (`200`, and the stored set names the forged session as an architect of the root), and then takes that session's `todo` (`200`, and the child stands `todo`): each of those two steps fails with `Dispatch took the forged write`, and any other answer fails it with what Dispatch answered instead.
`named-architect-without-proof-refused` holds in both runs: Dispatch reads the architect's session only from a credential that proves it, whatever the project's setting.
`TestDispatchJudgesAManagingArchitectFromTheDaemonsProof`, a test of the package's ordinary suite, runs the same steps with the setting on, where none fails, and off, where exactly those two fail, each on Dispatch taking the forged write.

What the proof stands in for lies outside the steps:
the broker is a native `nats-server`, and Dispatch publishes no event on it, so the daemon reads none of the children;
the secrets broker is the package's test broker, which checks no subject token;
GitHub's REST API is the driver's stand-in (`stepRecordsGitHub`); the Apps' tokens are placeholders; Envoy's listener is the package's `noticeListener`;
and no agent runs: each claim is launched by the package's fake runtime and the architect is played by the driver over its pane's connection.
`PROVEN_SESSIONS_EVIDENCE_DIR` (default a fresh directory under `TMPDIR`, kept and printed) keeps the script's transcript and, under `control/` and `run/`, each run's transcript, the `nats-server`'s log, the daemon's own, Dispatch's (`dispatch.log`) and the driver's output.
