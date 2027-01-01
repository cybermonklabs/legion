# handoff-records-restart.sh

Tools: `awk`, `bun`, `git`, `go`, `jj`, `python3`.
Cases: `daemon-restart-exact-report-ack`, `excluded-subject-control`.

The live daemon test starts Dispatch and an isolated JetStream broker.
It drives the tester and reviewer through the scripted worker runtime.

- `daemon-restart-exact-report-ack` holds the reviewer's Take, stops the daemon after the tester's accepted report commits, and republishes that exact event while the daemon is down.
  The replacement acknowledges the exact stream sequence that holds the accepted report's subject and bytes.
  One reviewer starts and reads the original handoff with its registered session, and replaying the original report returns the same receipt.

- `excluded-subject-control` observes a consumer with a filter that excludes the report subject.
  It acknowledges a later stream sequence, so its acknowledgement floor passes the report sequence without acknowledging the report.

The managed job supplies `DATABASE_URL` for an isolated loopback PostgreSQL database.
A local run can supply `LEGION_TEST_PG_DSN` as for [handoff-records.sh](handoff-records.md).
The proof writes its logs and exact acknowledgement receipt under `HANDOFF_RECORDS_RESTART_EVIDENCE_DIR` or a fresh directory under `TMPDIR`.
