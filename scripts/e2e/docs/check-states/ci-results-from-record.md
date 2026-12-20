# CI results from the record

Run `CHECK_STATES_E2E_CASES=ci-results-from-record bash scripts/e2e/check-states.sh`.
Each row uses the real listener, Dispatch and daemon and reads the stored state and daemon event.
The stand-in must log no request attributable to state settlement.

| Row | Input | Assertion |
| :--- | :--- | :--- |
| `before-start` | A terminal success enters the listener's record while Dispatch is stopped; the listener is killed before settlement. | The first settle after Dispatch starts publishes `k3` yes, with CI case `success`, without a settlement event. |
| `record-only` | The listener receives a terminal success for the open pull request's head. | `k3` is stored and published yes, with CI case `success`. |
| `late-terminal` | A run starts, stays in progress for ten seconds, and then succeeds. | `k3` is never yes during the wait and becomes yes after the terminal settlement. |
| `former-head` | A pull request moves from H1 to H2, where its run succeeds. | H2 is yes; H1 is never yes and is not read from GitHub after H2 is recovered. |
| `recovered-current` | One current head has a missing terminal webhook and another has an expired record. | The reconcile pass reads each head, the listener settles each recovered record, and each becomes yes. |

Every row requires the daemon to hold the published yes and the GitHub request log to hold no state-settler request.

## Controls

Plant each fault alone in product code, leaving the driver unchanged.

| Fault | Required failure |
| :--- | :--- |
| Make the settler call `CommitCheckRuns`. | `record-only` fails at `settler-requests`. |
| Skip the first settle after Dispatch starts. | `before-start` fails at `initial-event`. |
| Treat an in-progress run as a pass. | `late-terminal` fails at `no-yes-before-terminal`. |
| Substitute H2's record for H1's. | `former-head` fails at `no-yes-at-h1`. |
| Remove the recovery-to-settler mark. | `recovered-current` fails at `current-yes`. |
| Make `handleChecksEnvelope` mark nothing. | `late-terminal` fails at `yes-after-settlement` and `recovered-current` at `current-yes`. |

The recovery-to-settler mark is the mark from `handleChecksEnvelope`: the reconcile pass writes the recovered run into the record and the listener's settlement reaches that handler.
