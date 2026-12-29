# left-issue-reads.sh

The daemon's first task roster pass reads Dispatch's current workflow facts for an active issue and leaves a parked issue with no remaining work out of that pass.
The proof holds an active issue's first workflow read until the daemon's Dispatch client times out.
The retry reads the same issue and its exact protected merge.
Dispatch continues to read the pending production check at that merge when a person parks the issue.

Tools: `go`, `git`, `jj`, `awk`, `python3`.

Cases: `pending-check-refuses-close`, `backlog`, `reads-time-out`, `no-reader-no-row`, `open-check-keeps-its-read`.

```sh
LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
  bash scripts/e2e/left-issue-reads.sh
```

Use jj 0.38 or later and a loopback PostgreSQL server with the Dispatch extensions and a login that can create fixture databases.
The script starts its own NATS broker.
Set `LEGION_E2E_NATS_BIN` to supply its server and `LEFT_ISSUE_READS_DRIVER` to supply an e2e-tagged driver.
The Bazel test `//scripts:left_issue_reads_test` supplies the driver, broker, Dispatch and listener runfiles, and the PostgreSQL service.

The driver boots the whole daemon with a controlled runtime and runs the real Dispatch and Envoy listener on the test's broker.
It gives the listener events from a GitHub stand-in and reads the attributed pull request and protected default-branch merge of each issue back through Dispatch's typed workflow route.
It installs a Verification document with an after-merge check on one issue.

| Case | Observation |
| --- | --- |
| `pending-check-refuses-close` | Dispatch answers that the check at the protected merge has no result. The person's close returns `ISSUE_CHECKS_NOT_PASSING` with no changes. |
| `backlog` | A person moves the issue that has no production check to backlog. Dispatch still shows the issue open and labeled, with an empty result set. |
| `reads-time-out` | The first active issue workflow read ends at the proxy after 9 to 12 seconds. |
| `no-reader-no-row` | The first boot roster pass completes. It sends no workflow read for the parked issue, and that issue has no queued close or status write. |
| `open-check-keeps-its-read` | The native retry reads the active issue and its protected merge. Then a person parks the issue. Its check still names that merge, and a new result recorded at that exact merge stands while the issue is parked. |

The `proof.log` includes each case's verdict, the initial read's duration and the merge and result identities.
`LEFT_ISSUE_READS_EVIDENCE_DIR` selects the evidence directory, which also keeps the daemon, listener, Dispatch and NATS logs.
The default evidence directory is under `TMPDIR`.

For a negative control, run with the parked-status filter removed from the daemon's task roster read.
The driver must fail at `no-read-after-leave` when the parked issue reaches the workflow proxy.
For the early-refusal control, omit Dispatch's refusal of a close with a pending manual check.
The driver must fail at `pending-check-refuses-close`, before starting the daemon.
