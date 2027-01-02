# role-holders-real-sessions.sh

```sh
LEGION_OMP_PATH=/opt/omp/bin/omp \
  LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
  RH_MODE=<"" | owed | r4 | landed | stale> bash scripts/e2e/role-holders-real-sessions.sh [DRIVER]     # → "role holders real sessions e2e: PASS in <n>s", exit 0
```

The live proof of role-holder publication with real role sessions: after each start of a role and each end of a claim, Dispatch's whole set of an issue's role sessions by session (`GET /api/v2/issues/<key>/role-holder-session-set`) names each session that holds a role, and no other.
One issue can hold two live claims of one role at once, the phase claim and the task claim the task workflow starts for the role's step, and the one-session-per-role `GET /api/v2/issues/<key>/role-holder-set` answers the fold of the set, so the fold cannot name such a live set.
Each step that waits for one issue's set to settle compares the whole set with what the daemon's own operator listing says is live for the issue at that moment.
That comparison also reads the fold against the set it folds: for each role the set names, the holder the published `works_step` names, else the one recorded last, else the greater session, and no other session.
It also needs each holder the set publishes, with its claim and `works_step`, to be the daemon's own read of the issue's role holders (`RoleHolders` in `internal/record/store_claim_readers.go`).
The steps that wait for a session to leave the set read the set alone, the restart's sweep over every issue compares each issue's whole set with the daemon's listing and reads no fold, and the step that runs an old outbox row reads neither.
Each wait that a step passes on ends at its bound: a reading that ends after the bound does not pass it.
Every failed comparison prints `CHECK FAILED:`; the run ends non-zero naming every one.

Every role session is a real `omp --mode rpc` under the real `legion worker-shim`, started by the package's local runtime (`internal/daemon/localruntime_live_test.go`), with this checkout's `@sjawhar/pi-dispatch`, `@sjawhar/pi-envoy` and `@sjawhar/pi-legion` in an Oh My Pi profile of the run's own.
The plugin registers each session and reports it ready over the daemon's own routes, as in production.
A stop and a fresh-session retry end the real process; a retry of a stopped claim starts Oh My Pi again over the session it kept; a daemon restart leaves the processes running, and their shims dial the new daemon, which serves on the same port.
Dispatch is the real server this checkout builds, run as for [`handoff-records.sh`](./handoff-records.md#handoff-recordssh).

What stands in: each seeded claim's model endpoint, one HTTP stand-in per claim, which answers each turn with one line of plain prose, and for one step a refusal; Envoy's listener as a pane sees it (`newPaneListener`); GitHub's REST API; and, in the modes other than `""`, a proxy between the daemon and Dispatch that can hold or refuse a role-holder PUT.
A role-holder PUT is the daemon's publication, `PUT /api/v2/issues/<key>/role-holder-session-set`: the proxy records each one with its issue and the fault it answered it with, and mode `""`'s restart counts the ones Dispatch's access log records.
The model endpoint has no part in registering, readying, stopping or restarting a claim.
The start of each seeded claim is held at the runtime until the step that drives it opens it (`rhrGatedRuntime`), as a Sandbox launch waits out its pod; the process that starts then is the real one, and it registers and readies by itself.
In mode `""` the runtime also holds the start of every hashed task claim (`task-` and 24 hex digits) on the last of the fifty issues; step 1d lets go the one start it reads, and no other.
Mode `landed`'s same-session relaunch holds its claim's start again, for the retry, waits until that start is held, and opens it once it has read the set the held start leaves.

`RH_MODE` picks the run:

| mode | what it drives |
| :--- | :--- |
| `""` | the start of a role (a tester and an implementer; a planner whose first ready the store refuses with 503 and whose own plugin's retry is taken; a planner that readies while Dispatch is down, whose session Dispatch must list once it is back; fifty planners whose starts open at once), the end of a claim (an operator stop, and a stop and retry), a restart after an end whose queue the store refused, an end whose claim then reads as last changed eight days ago, and a done the daemon is told of while Dispatch is down, which it can settle only once Dispatch is back; the restart fails when Dispatch logs no role-holder PUT after the boot, or its PUTs never go 10 s without another within 3 minutes; and after that restart, a role the daemon starts by itself, the claim of the task roster's own pass (`legion-<project>-<issue>-task-<hex>`), which the proof seeds none of: with that claim's start held, no publication of its issue left in the outbox, and Dispatch listing the issue's one seeded planner, the start is let go; once the claim is ready, Dispatch must list exactly that planner and the claim's session, and the store must record the issue's publication queued between the claim's last move and its ready, after every write of another claim of the issue in that window, with no move of another claim of the issue from that move until 3 s pass with no write of one |
| `owed` | an end whose write the daemon owes, for a stop: another transaction holds the claim's row until the request has answered, which must be the 500 of a write that ran out its deadline, with the daemon's memory holding the end and the row not; then, with no new request, the claim's next decision must make the write, after which Dispatch must still list the session, since a queued claim holds its role; only once the person's done is applied must Dispatch list it no more |
| `r4` | a restart with the end's PUT held in flight at the proxy, a stop whose outbox insert the store refuses, and a restart after the publish rows were deleted, which only the boot's own pass publishes: before that daemon stops, the proxy must have answered a role-holder PUT for that issue with the step's 503 fault, since a PUT it passed to Dispatch is no refused publication |
| `landed` | a walk of one issue's roles: an end whose first write the store refused, for a stop; a relaunch in a fresh session; a same-session relaunch, where Dispatch must list the kept session at both reads while the retried start is held, and, once the outbox holds no publication of the issue after the claim readies, the proxy must have recorded a role-holder PUT of the issue since the retry, and every such PUT must name the kept session; and a claim that fails because its model refuses every turn with an `invalid_request_error` |
| `stale` | a stop that keeps the session listed; the person's done, whose outbox insert the store refuses; the same done applied, with no new delivery, once the insert is allowed, after which the store must hold the claim queued; and then a restart, after which the daemon must not start the over claim again, must list it in no live state, and Dispatch must list its session no more |

The check's six negative controls are `-overlay` builds of the daemon package, handed to the script as `DRIVER`.
A daemon whose boot queues no publication (`queueRoleHoldersPublish` in `internal/daemon/workflow_publications.go` returns at once) must fail mode `r4` on the deleted row, and a daemon whose end never queues a publication must fail mode `owed` at the done that follows the repaired stop.
The end control cuts both paths that queue an end's publication: `putClaim` in `internal/store/claims.go`, which queues one where a claim leaves its role, and the trigger function `issues_status_moves_claims_over`, which queues one in the store itself when the person's done marks the issue's claims over.
The trigger's current body is the `create or replace` in `internal/store/migrations/20261228174929_open_check_claims_over.up.sql`, so the overlay replaces that file; an overlay of the first body alone, in `20261225235304_claims_over.up.sql`, leaves the later body in place.
A control that cuts `putClaim` alone passes mode `owed`, since the trigger still queues the done's publication, so it proves nothing.
A daemon whose task claim's ready queues no publication, and which queues one 1 s after that ready is written (`readyPublication` and `ready` in `internal/api/claims.go`, for the hashed task claim of the issue whose key ends `-57`), must fail mode `""` at step 1d, which needs the issue's queue between that claim's last move and its ready.
A daemon that does the same and, inside that ready, readies the issue's planner again through the planner's own machine, which queues the issue's publication there, must also fail step 1d: the step records each whole-row write of the issue's other claims, and needs the queue between the task claim's last move and its ready to come after every such write in that window.
A daemon whose launch over a kept session holds no role (`roleHolder` in `internal/store/role_holders.go` and `roleHoldingStates` in `internal/record/store.go` leave out `launching`), and which sends each publication of an issue with such a launch 2 s late (`publishRoleHolders` in `internal/daemon/outbox.go`), must fail mode `landed` at the same-session relaunch, on the PUT that drops the kept session.
A daemon that publishes each holder without its `works_step` (`publishRoleHolders` in `internal/daemon/outbox.go`) must fail mode `""` at its first comparison of the fold, which needs the published `works_step` of each holder to be the daemon's own.

The driver builds `legion` and Dispatch from the checkout when it starts, and a build of either that fails ends the driver with the compiler's output in `proof.log`; without `DRIVER`, the run compiles the driver from the checkout before that, and the compiler's output goes to `transcript.log`.

`ROLE_HOLDERS_REAL_SESSIONS_EVIDENCE_DIR` (default a fresh directory under `TMPDIR`) keeps the transcript, the `nats-server`'s log, the daemon's own, Dispatch's (`dispatch.log`), each pane's (`panes/`) and the driver's output.
The run around the driver is [`lib/live-daemon-proof.sh`](./lib/live-daemon-proof.md#liblive-daemon-proofsh)'s.
Mode `""` runs 59 Oh My Pi processes, so it runs on a devbox or a pod with the memory for them, and not on a GitHub-hosted runner.
