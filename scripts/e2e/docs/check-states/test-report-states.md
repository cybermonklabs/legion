# Test reports and check states

Run this group with the [check-states stack prerequisites](../check-states.md), including an isolated loopback PostgreSQL server:

```sh
CHECK_STATES_E2E_CASES=test-report-states bash scripts/e2e/check-states.sh
```

The driver starts the real secrets broker with a test database and local identity issuers. It uses the same result grant fixture as `packages/envoy/cmd/cipherd/result_write_test.go`. The broker trades a fixture run's GitHub OpenID Connect token for an airlock placeholder. The airlock presents the run's result token and proof to the real `POST /api/v2/projects/{key}/test-reports` route. Dispatch checks the token at the broker and checks the repository, attempt, job, and check run against the GitHub HTTP stand-in. The stand-in gives the token a synthetic merge commit distinct from the pull request head in the report. It provides identity facts, not the check outcome.

Each row has its own issue, open pull request, and branch-scoped `k3` check with no `ci_check`. Each report binds `//fixture:unit_test` to `k3` at the revision read from the issue's checks route. The driver requires a forwarded `201` receipt with a report ID and no refused or stale bindings. It compares each check-state event with `check_states`, including the issue event sequence, and waits for the daemon's held state and `workflow: a check state is held` log line. The GitHub log separates successful report identity requests from any request for check-run outcomes by the settler.

| Row | What the driver requires |
| --- | --- |
| `report-before-start` | The real route accepts a passing report while the driver holds the issue's settlement lease. The driver stops Dispatch, removes the pending marks for that issue, and restarts Dispatch on the same database. Its first event at H1 is `yes/test_pass`. The listener stays down until after the assertion, so no GitHub CI settlement can drive the change. |
| `late-report` | A report at earlier head H0 supplies the declaration. At H1, with no report, `k3` stores `no` with `test_not_run`. The driver stops the listener and waits for pending marks to drain. A passing report at H1 changes the state to `yes/test_pass` without a new webhook. |
| `former-head` | H2's passing report makes H2 `yes/test_pass` but never makes H1 pass. A report for H1 arrives after the move and stores `no/test_fail` at H1. H2 stays `yes/test_pass`. |
| `no-outcome-read` | A passing report settles normally. No GitHub request attributable to the settler reads the check's outcome. This assertion also runs in every other row. |
| `state-and-event` | Dispatch stores the new `yes/test_pass` and publishes the matching event. An event alone does not pass the row. |

The script prints the evidence directory, including the daemon, Dispatch, and listener logs. This group also keeps the result grant driver's log and the broker's `cipherd.log`. Set `CHECK_STATES_RESULT_GRANT_DRIVER` to reuse a fixture binary from the same checkout, built with `go -C packages/envoy test -c -tags e2e -o /absolute/path/result-grant.test ./cmd/cipherd`.

## Planted faults

Apply each patch alone in a separate scratch copy of the same head. Run the command above in that copy. Build Dispatch from the patched source: do not point `CHECK_STATES_DISPATCH_BIN` at the clean binary. Check the named row and assertion, not just the exit status.

| Patch in `scripts/e2e/testdata` | Expected failure |
| --- | --- |
| `check-states-report-no-outcome-read.patch` | `no-outcome-read` fails at `no-outcome-read`. The settler asks for the declared check's commit check-runs list, which the stand-in logs and refuses. |
| `check-states-report-late-report.patch` | `late-report` fails at `late-yes`. H0's report is accepted before Dispatch sees that head, so the open and move deliveries still establish the initial states. Only the late H1 report's own transaction can mark H1 again. |
| `check-states-report-report-before-start.patch` | `report-before-start` fails at `initial-event`. Neither startup mark marks the open head: `delivery.markOpenHeadsOwed` (the delivery durable's take-over and the CI record watch) and `cievents.MarkOpenHeadsOwed` (every caller, the CI intake's hold among them) both mark nothing. |
| `check-states-report-former-head.patch` | `former-head` fails at `no-yes-at-h1`. The settler uses the current head's report when it settles the former head. |
| `check-states-report-state-and-event.patch` | `state-and-event` fails at `stored-state`. Dispatch publishes the `yes` event without writing its `check_states` row. |

For the base control, copy the group driver and its test fixtures onto the base and run the same command. `report-before-start` must reach `post-report` and receive a forwarded HTTP `404` from Dispatch. A setup or build failure does not prove the route is absent.
