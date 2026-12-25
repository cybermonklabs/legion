# conflict-no-takeover.sh

A confirmed conflict does not replace a running tester's assignment.
The tester submits its report at the head it tested, and the issue advances to reviewing.

```sh
LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
  bash scripts/e2e/conflict-no-takeover.sh
```

The script runs `TestAConflictKeepsThePhaseAndTakesNoTurnOverLive` with `-tags e2e`.
It has the same PostgreSQL, tool and broker requirements as [`conflict-merger.sh`](./conflict-merger.md).

| Step | What the driver observes |
| --- | --- |
| `step1-the-tester-works-the-assignment-its-phase-handed-it` | The tester starts the ordinary testing task. |
| `step2-the-first-conflicting-read-waits-for-a-second-and-sends-nothing` | GitHub reports a conflict. The daemon schedules a second read but sends nothing to the tester or implementer. |
| `step3-the-second-read-tells-the-tester-once` | The second read confirms the conflict. The tester receives one informational notice, and its turn continues. |
| `step4-the-tester-completes-at-the-head-it-tested` | The daemon takes the report, advances to reviewing, and does not request a base merge. |

The driver uses the daemon's HTTP routes, worker stream and GitHub event handlers with test stand-ins for external services.
The driver checks that the first read leaves one scheduled confirmation and does not take over the tester's turn.
It moves the first-read time and the scheduled confirmation's due time back together only after those checks, so the live executor runs the second GitHub read without a one-minute wall-clock wait.
The driver counts role messages after their outbox rows finish and separately watches the worker stream for unexpected frames.
`CONFLICT_NO_TAKEOVER_EVIDENCE_DIR` keeps the driver transcript, NATS log and daemon log.
