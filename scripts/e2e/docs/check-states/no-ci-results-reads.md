# Retired CI-results readers

Run `CHECK_STATES_E2E_CASES=no-ci-results-reads bash scripts/e2e/check-states.sh` with a test PostgreSQL server as described in [Check states](../check-states.md).
The scenario starts the real Dispatch server and listener over JetStream and records HTTP requests at a GitHub stand-in.

| Row | Assertion |
| --- | --- |
| `reconcile` | A scheduled delivery reconcile pass completes without listing the runs of either retired CI-results workflow. |
| `event` | The listener publishes a completed run of each retired workflow. Dispatch's delivery consumer acknowledges each envelope and makes no request for its run. |
| `ci-reconcile` | The listener receives a check run's start and the suite's completion. The terminal check-run webhook never arrives. The CI repair makes one read of the check run and records its terminal result. |

Plant each fault in the Dispatch server separately and use the same driver and listener for every run.
Pass the faulted server as `CHECK_STATES_DISPATCH_BIN` and use a fresh `CHECK_STATES_EVIDENCE_DIR`.

1. List runs of `.github/workflows/ci-results.yaml` in the delivery reconcile pass. The `reconcile` row reports the request.
2. Fetch a completed `.github/workflows/ci-results-push.yaml` run from the delivery intake. The `event` row reports the request.
3. Remove the CI repair from the delivery reconcile pass. The `ci-reconcile` row reports the missing repair.
