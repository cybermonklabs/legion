# Retired CI-results readers

Run `CHECK_STATES_E2E_CASES=no-ci-results-reads bash scripts/e2e/check-states.sh` with `LEGION_TEST_PG_DSN` naming a test PostgreSQL server.
The driver also creates Dispatch's own database on that server, so the DSN's role must be allowed to create databases and the server must offer `pgvector`, and its host must be loopback.
The scenario starts the real Dispatch server and listener over JetStream and records HTTP requests at a GitHub stand-in.

| Row | Assertion |
| --- | --- |
| `reconcile` | A scheduled delivery reconcile pass completes without listing the runs of either retired CI-results workflow. |
| `event` | The listener publishes a completed run of each retired workflow. Dispatch's delivery consumer acknowledges each envelope and makes no request for its run. |
| `ci-reconcile` | The listener receives the terminal check-run webhook. Its receipt survives the deliberate loss of the copy to Dispatch. The CI repair reads the check run and stores its terminal result. |
| `legacy-ci-reconcile` | In legacy mode the listener starts without a record of the check. The reconcile pass reads the head's check runs from GitHub and records the terminal state. No check-run webhook is sent. |

Plant each fault in the Dispatch server separately and use the same driver and listener for every run.
Pass the faulted server as `CHECK_STATES_DISPATCH_BIN` and use a fresh `CHECK_STATES_EVIDENCE_DIR`.

1. List runs of `.github/workflows/ci-results.yaml` in the delivery reconcile pass.
   The `reconcile` row reports the request.

2. Fetch a completed `.github/workflows/ci-results-push.yaml` run from the delivery intake.
   The `event` row reports the request.

3. Disable the legacy reconcile pass.
   The `legacy-ci-reconcile` row reports the missing record.

4. Disable receipt repair in delivery reconcile.
   The event-mode `ci-reconcile` row reports the missing repair.
