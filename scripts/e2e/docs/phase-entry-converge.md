# phase-entry-converge.sh

The proof runs Legion and a scratch Dispatch server against loopback PostgreSQL and a test-owned NATS broker.
It uses a local Git repository and a GitHub stand-in for the pull request.

1. The tester waits for the implementer’s report before it takes the first attempt.
   A failed check returns the input to the implementer, whose new report makes a fresh tester attempt ready on the repaired head.
2. The fresh tester submits a report for the original head.
   Dispatch refuses it with `409 RUN_REPORT_CONFLICT`, records no report on the current attempt, and keeps review waiting.
3. The fresh tester reports on the repaired head.
   Dispatch records the pass against the check for that head and gives review the current tester result.

```sh
LEGION_TEST_PG_DSN='postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable' \
  bash scripts/e2e/phase-entry-converge.sh
```

The script requires a PostgreSQL server supplied by the caller, git, jj, awk and Python 3.
It builds the Go test driver, the scratch Dispatch server and `nats-server` if the caller supplies no binaries.
Bazel supplies these executables through `//scripts:phase_entry_converge_test`.
The wrapper gives the Go case 60 seconds.
Set `PHASE_ENTRY_CONVERGE_EVIDENCE_DIR` to keep the transcript, proof log and service logs in a named directory.
