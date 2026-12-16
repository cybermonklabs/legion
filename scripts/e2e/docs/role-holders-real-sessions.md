# role-holders-real-sessions.sh

```sh
LEGION_OMP_PATH="$LEGION_TEST_OMP" \
  LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
  RH_MODE='' bash scripts/e2e/role-holders-real-sessions.sh [DRIVER]
```

`LEGION_TEST_OMP` in this command names the absolute executable path of the build `.omp-pin` pins, as exported by `.github/actions/install-omp`.
Use the complete default mode, `RH_MODE=''`, to check the tester's completion; the other modes do not run `1d-a-role-the-daemon-starts-is-listed`.
That step writes the tester's `test` handoff under its real session, naming the same full-SHA head as the seeded pull request and GitHub stand-in.
Before releasing the held model turn, it applies the passing state at that head through `testedAs` and `checkstatetest.ApplyTested`.
The real plugin then calls `handoff_complete` without a verdict, the daemon moves the issue from testing to reviewing, and the reviewer the daemon starts must ready its real pane.

The host needs `go`, `awk`, `bash`, `tar`, `bun`, `jj`, `git` and `python3`, the checkout's `node_modules` from `bun install --frozen-lockfile`, and libpq for the loopback-DSN guard.
The PostgreSQL role must be able to create and drop the run's databases, and the server must offer pgvector.
`LEGION_E2E_NATS_BIN` can name a supplied `nats-server`; otherwise the script installs its pinned server.
All model and GitHub endpoints are loopback stand-ins, and Dispatch's token is minted inside the run.
No model, GitHub or deployed Dispatch credential is needed.

The live proof of role-holder publication with real role sessions: after each start of a role and each end of a claim, Dispatch's set of an issue's role sessions (`GET /api/v1/issues/<key>/role-holders`) names each session that holds a role, and no other.
Each step compares that set with what the daemon's own operator listing says is live for the issue at that moment, and every failed comparison prints `CHECK FAILED:`; the run ends non-zero naming every one.

Every role session is a real `omp --mode rpc` under the real `legion worker-shim`, started by the package's local runtime (`internal/daemon/localruntime_live_test.go`), with this checkout's `@sjawhar/pi-envoy` and `@sjawhar/pi-legion` in an Oh My Pi profile of the run's own.
The plugin registers each session and reports it ready over the daemon's own routes, as in production.
A suspension, a stop and a fresh-session retry end the real process; a resume starts Oh My Pi again over the session it kept; a daemon restart leaves the processes running, and their shims dial the new daemon, which serves on the same port.
Dispatch is the real server this checkout builds, run as for [`handoff-records.sh`](./handoff-records.md#handoff-recordssh).

What stands in: each pane's model endpoint, one HTTP stand-in per claim, which answers each turn with one `WAITING` line, and for two steps a call of the `legion` tool or a refusal; Envoy's listener as a pane sees it (`newPaneListener`); GitHub's REST API; and, in the modes other than `""`, a proxy between the daemon and Dispatch that can hold or refuse a role-holder PUT.
A role-holder PUT is the daemon's publication, `PUT /api/v2/issues/<key>/role-holder-session-set`: the proxy records each one with its issue and the fault it answered it with, and mode `""`'s restart counts the ones Dispatch's access log records.
The model endpoint has no part in registering, readying, suspending, stopping or restarting a claim.
The start of each seeded claim is held at the runtime until the step that drives it opens it (`rhrGatedRuntime`), as a Sandbox launch waits out its pod; the process that starts then is the real one, and it registers and readies by itself.
Mode `landed`'s same-session relaunch holds its claim's start again, for the resume, and opens it once it has read the set the held start leaves.

`RH_MODE` picks the run:

| mode | what it drives |
| :--- | :--- |
| `""` | the start of a role (a tester and an implementer; a reviewer the daemon starts itself once the real tester's own `legion` tool completes testing without a verdict and the check state passes at its recorded head; a planner whose first ready the store refuses with 503 and whose own plugin's retry is taken; a planner that readies while Dispatch is down; fifty planners whose starts open at once), the end of a claim (an operator suspend, an operator stop, and a suspend and resume), and a restart after an end whose queue the store refused, an end whose claim then reads as last changed eight days ago, and an end whose row was queued while Dispatch was down; the restart fails when Dispatch logs no role-holder PUT after the boot, or its PUTs never go 10 s without another within 3 minutes |
| `owed` | an end whose write the daemon owes, for a suspend and for a stop: another transaction holds the claim's row until the request has answered, which must be the 500 of a write that ran out its deadline, with the daemon's memory holding the end and the row not; then, with no new request, the claim's next decision must make the write and Dispatch must list the session no more |
| `r4` | a restart with the end's PUT held in flight at the proxy, a stop whose outbox insert the store refuses, and a restart after the publish rows were deleted, which only the boot's own pass publishes: before that daemon stops, the proxy must have answered a role-holder PUT for that issue with the step's 503 fault, since a PUT it passed to Dispatch is no refused publication |
| `landed` | a walk of one issue's roles: an end whose first write the store refused, for a suspend and for a stop; a relaunch in a fresh session; a same-session relaunch; and a claim that fails because its model refuses every turn with an `invalid_request_error` |
| `stale` | a stop whose outbox insert the store refuses (500), the same stop asked again with the insert allowed, and then a restart: the store must hold the claim retired after the second stop, and after the restart the daemon must list it in no live state and Dispatch must list its session no more |

The check's two negative controls are one-file `-overlay` builds of the daemon package, handed to the script as `DRIVER`:
a daemon whose boot queues no publication (`queueRoleHoldersPublish` in `internal/daemon/workflow_publications.go` returns at once) must fail mode `r4` on the deleted row, and a daemon whose end never queues a publication (`putClaim` in `internal/store/claims.go` queues none for a claim leaving its role) must fail mode `owed` on both repaired ends.

The driver builds `legion` and Dispatch from the checkout when it starts, and a build of either that fails ends the driver with the compiler's output in `proof.log`; without `DRIVER`, the run compiles the driver from the checkout before that, and the compiler's output goes to `transcript.log`.

`ROLE_HOLDERS_REAL_SESSIONS_EVIDENCE_DIR` (default a fresh directory under `TMPDIR`) keeps the transcript, the `nats-server`'s log, the daemon's own, Dispatch's (`dispatch.log`), each pane's (`panes/`) and the driver's output.
The run around the driver is [`lib/live-daemon-proof.sh`](./lib/live-daemon-proof.md#liblive-daemon-proofsh)'s.
Mode `""` runs 59 Oh My Pi processes, so it does not run in a shared issue pod or on a GitHub-hosted runner.
In the build cluster, run it as a credential-free `builds` Job submitted through the MultiKueue manager.
Profile this workload before choosing its resources, set the Job's deadline within its class's limit, and keep the script's 40-minute driver bound.
Keep the complete default run, including the fleet and restart checks, and require the script's final PASS and the driver's `--- PASS: TestRoleHoldersRealSessionsLive (` line.
These are verification instructions, not a recorded run of the repaired completion.
