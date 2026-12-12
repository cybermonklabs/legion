# legion-state-snapshot.sh

- `legion-state-snapshot.sh`

  checks k1, k2 and k5 of the Verification document of Dispatch's Legion state snapshot, each as its text gives it, against the real Dispatch server and the real Envoy listener of this checkout and of a base commit, the daemon of this checkout in the driver's process and a daemon of the base commit in a process of its own, on a `nats-server` of the run's own and databases of the run's own on a loopback PostgreSQL the caller names:
  Dispatch records a project from its daemon's first state message with no setting, logs a message it cannot record while no whole read can be made and records its change at the next one, and answers not configured for a project whose daemon publishes nothing (k1);
  it reads a daemon restarted at another port with nothing written, by snapshot (k2);
  and it keeps every move of a project whose address was typed across the release of Dispatch and the release of the daemon, retires that address, and states what `PUT` and `DELETE` of `/legion/daemon` override (k5).
  Two more stages are the implementer's evidence: a Dispatch of the base commit takes a snapshot part without losing a move, and reads an address this release retired after a rollback.
  `--negative-controls` runs each check's negative control in place of the checks.
  No GitHub, no cluster, no Docker

```sh
LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
  [LEGION_E2E_NATS_BIN=<nats-server>] bash scripts/e2e/legion-state-snapshot.sh [--base-commit <rev>]     # → "legion state snapshot e2e: PASS in <n>s", exit 0
LEGION_TEST_PG_DSN=… \
  bash scripts/e2e/legion-state-snapshot.sh [--base-commit <rev>] --negative-controls     # → "legion state snapshot negative controls e2e: PASS in <n>s", exit 0
```

It runs on any Linux host with `go`, `git`, `tar`, `awk` and `python3` (for [`lib/loopback-dsn.py`](./lib/loopback-dsn.md#libloopback-dsnpy)).
`LEGION_TEST_PG_DSN` is required, and its host must be loopback: every Dispatch and every daemon of the run gets a database of its own on that server, dropped on exit, so the DSN's role must be allowed to create and drop databases and the server must offer `pgvector`.
The script starts no database, and the broker is the run's own, as for [`child-adoption.sh`](./child-adoption.md#child-adoptionsh).
It is a live proof that no CI job runs: run it alone, with nothing else compiling, since it builds six programs and then runs two Dispatch processes in turn, two listeners and up to three daemons.

`--base-commit <rev>` names the commit the base programs are built from.
Without it the script fetches `main` by name (`jj git fetch --branch main` in a jj checkout with `jj` on PATH, `git fetch origin main` otherwise) and takes `git merge-base HEAD origin/main`; either way its `base-commit` check prints the commit it used.
Its `builds` check takes that commit's tree with `git archive` into a directory of the run's own under `TMPDIR`, removed on any exit, lays this checkout's driver file over it, as [`hook-prompt-two-builds.sh`](./hook-prompt-two-builds.md#hook-prompt-two-buildssh)'s `--legacy-case` lays its tests, and builds, one at a time: `envoy-dispatch` and the listener of this checkout, the driver of this checkout ([`lib/live-daemon-proof.sh`](./lib/live-daemon-proof.md#liblive-daemon-proofsh)'s `build_daemon_driver`), and `envoy-dispatch`, the listener and the driver of the base tree.
Every build runs with `GOFLAGS='-p=2 -trimpath'`, so the base tree's packages this checkout did not change come from the build cache.
The driver names no Go symbol the base lacks, so the same file builds in both trees.
The run around the driver is [`lib/live-daemon-proof.sh`](./lib/live-daemon-proof.md#liblive-daemon-proofsh)'s, made in a subshell and handed the driver the `builds` check built; the script then reads the driver's `proof.log` for each subtest's own result in its `results` check.

| check | what it holds |
| :--- | :--- |
| `prerequisites` | the tools above on PATH, a missing one failing with exit 1, and `LEGION_TEST_PG_DSN` set and loopback, an unset or non-loopback DSN refused with exit 2 |
| `base-commit` | the base commit, given or computed, names a commit of this repository |
| `builds` | the base tree and the six programs |
| `prerequisites`, `broker`, `driver`, `proof` | the run of [`lib/live-daemon-proof.sh`](./lib/live-daemon-proof.md#liblive-daemon-proofsh), its driver `TestLegionStateSnapshotLive` (`internal/daemon/legion_state_snapshot_live_test.go`, `-tags e2e`) |
| `results` | each subtest of the mode passed, each printed with its `--- PASS` or `--- FAIL` line, and with `--negative-controls` each control's `CONTROL <check>` line |

The driver starts a listener of each build on the run's broker, and a Dispatch of the build a stage names over a database of its own, with its events on that broker and its output kept for the reads a check makes of its log.
k1 and k2 share one Dispatch database and k5 another; the first Dispatch stops before the second starts, since two Dispatch processes on one bus would share its Legion durable.
A daemon of this checkout runs in the driver's process, booted through `run` on the package's fake runtime with GitHub answered by a stand-in, as the person-handover proofs run it, with the design gate off.
A daemon of the base commit runs in a process of the base driver, which the driver starts with `LEGION_E2E_SNAPSHOT_HOST` naming the daemon, and drives over its standard input, so that daemon's code is the base commit's whole.
Each daemon publishes its state through the listener of its own build.
Every daemon's NATS connection goes through a TCP proxy in the driver, which k1 cuts: no snapshot request can reach the daemon then, while its state messages still reach the bus through the listener's HTTP route.
A message is dropped as a bus that lost it would leave Dispatch to meet the next one: Dispatch stopped, the message deleted from `ENVOY_NOTIFICATIONS` on an admin connection, Dispatch started again.
A move of an issue is the daemon's own workflow's, applied through the daemon's own handlers where nothing outside the daemon makes it: the person sets a root todo and the daemon admits it; its architect's registration of its design starts its planning; the planner's failure (`intake.ClaimFailed`) holds it; the operator's retry of the planner (`intake.RestartPhase`) gives its planning back.
The daemon's boot waits for Dispatch to answer its listing, so no daemon boots while Dispatch is stopped: k5 replaces TESTR's daemon while Dispatch runs, and holds that daemon's state rows in its outbox until Dispatch has stopped, so its boot event and the two moves made while Dispatch is stopped reach the bus while Dispatch is stopped, as the check's order has them.

| subtest | driven by | read back as |
| :--- | :--- | :--- |
| `k1/RecordsAProjectWithNoSetting` | Dispatch of this checkout; TESTP's daemon of this checkout, no setting written; TESTP-1 admitted and moved to planning | `GET /api/v1/projects/TESTP/legion/daemon` answers `null` before and after; the board answers TESTP-1 at planning with its slot; `GET /api/v1/issues/TESTP-1/legion` answers it configured at planning with its slot; the rows hold admitted, then planning; no `legion_settings` row; the whole-read lines name transport `snapshot` |
| `k1/LogsAndCatchesUpAfterAnUnreachableSnapshot` | a second issue, TESTP-2, brought to planning; the proxy cut; Dispatch stopped, TESTP-2 held, its message dropped, Dispatch started; TESTP-1 held; the proxy restored | the whole-read line of the read the gap called for names TESTP, its reason and `no daemon accepted the snapshot request and the project names no address`; the hand-back line names the message that holds the read; after the next whole read the rows hold TESTP-1 at held, and every phase that message moved |
| `k1/ASilentProjectIsNotConfigured` | TESTQ's daemon of this checkout, its listener a port nothing answers | for fifteen seconds TESTQ's board answers 404 `LEGION_NOT_CONFIGURED`; no row of TESTQ and no message on its state lane |
| `k2/ReadsAMovedDaemonWithNoWrite` | TESTP's daemon restarted at another port, nothing written; Dispatch's cursor of TESTP follows the restarted daemon's run (its boot event follows its store's last event, so it calls for no read); Dispatch stopped, TESTP-2 given its planning back, its message dropped, Dispatch started; TESTP-1 given its planning back | the forced read's whole-read line names transport `snapshot`, TESTP, and the `stateId` and `stateRun` the restarted daemon's state route serves; the board shows TESTP-1 at planning; `GET …/legion/daemon` answers `null` |
| `k5/KeepsEveryMoveAcrossBothUpgrades` | Dispatch and TESTR's daemon of the base commit, TESTR's setting written by `PUT`, TESTR-1 admitted and moved to planning and held; Dispatch replaced by this checkout's, TESTR-1 moved once; TESTR's daemon replaced by this checkout's, Dispatch stopped, TESTR-1 moved twice, Dispatch started, TESTR-1 moved once; `PUT` and `DELETE` of TESTR's daemon, TESTR-1 moved once | the rows hold every move of TESTR-1 in order, none missing or repeated, at each stage; the read of the base daemon names transport `address`; once TESTR's daemon runs this checkout's build `GET …/legion/daemon` answers `null` and a whole-read line names transport `snapshot`; after the `DELETE` the next move makes the board answer again with no `legion_settings` row; the `PUT` and `DELETE` descriptions of this checkout's OpenAPI documents state the override, and `settings_legion.go`'s `legionDaemonOverride` is recorded |
| `rollback/AnEarlierDispatchReadsARetiredAddress` | TESTR-2 brought to planning; TESTR's address written again and retired by its daemon's answer; Dispatch stopped, TESTR-2 held, its message dropped; Dispatch of the base commit started over that database; TESTR-1 held | the base build's whole-read line of TESTR is a good read; the rows and the board hold TESTR-1 at held |
| `earlierDispatch/TakesASnapshotWithoutLosingAMove` | a snapshot request for TESTR published on Dispatch's lane as a newer Dispatch publishes one; TESTR-1 given its planning back | TESTR's daemon answers on its state lane; Dispatch of the base commit logs one `decode a state message; acknowledging it` line for each part, and its Legion durable acknowledges past the last part; the rows and the board hold TESTR-1 at planning |

`--negative-controls` runs each control as its check's text gives it, and each passes only where the check's assertion fails as the control predicts:

| subtest | driven by | the failure it must see |
| :--- | :--- | :--- |
| `k1/BaseDispatchDropsAProjectWithNoSetting` | k1's first part with Dispatch of the base commit | TESTP's board answers 404 `LEGION_NOT_CONFIGURED`, and Dispatch's log holds `legion intake: a state message for a project with no Legion setting is dropped` |
| `k2/BaseDispatchReadsTheOldPort` | a setting naming the daemon's port on Dispatch of the base commit; the daemon restarted at another port; the same sequence gap forced; TESTP-1 held | the forced whole read fails at the old port, and for fifteen seconds the board does not show TESTP-1 held |
| `k5/BaseBuildLosesAMoveOnceTheSettingIsDeleted` | k5's first part; TESTR's setting deleted on Dispatch of the base commit; Dispatch replaced by this checkout's; TESTR-1 moved by the base daemon | for fifteen seconds the rows do not hold that move; the control records what Dispatch's log says it did with the move's message: a whole read no daemon accepts, or its drop as a message of the daemon the setting named before |

Each control prints `CONTROL <check> fails as predicted: <what it saw>`, which the `results` check prints.

What the rig stands in for lies outside the release: GitHub is one REST stand-in (`blockersGitHub`), the Apps' tokens are placeholders, and the package's fake runtime launches every claim, so no agent runs.
`LEGION_STATE_SNAPSHOT_EVIDENCE_DIR` (default a fresh directory under `TMPDIR`, kept and printed) keeps the script's transcript (`run.log`), the builds' output (`builds.log`), the run's transcript, the driver's output (`proof.log`), one transcript of each stage (`<check>-<name>.txt`: every HTTP answer it read, the `legion_observations` rows of each project in order, and the lines of Dispatch's log it judged), each Dispatch's log (`dispatch-k1-k2.log`, `dispatch-k5.log`), each listener's (`listener-head.log`, `listener-base.log`), each daemon's JSON log at debug (`daemon-TESTP.log`, `daemon-TESTQ.log`, `daemon-TESTR-base.log`, `daemon-TESTR-head.log`), the base driver's process (`host-TESTR-base.log`) and the `nats-server`'s; the run's `daemon.log` stays empty.
