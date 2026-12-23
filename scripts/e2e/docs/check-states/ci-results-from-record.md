# CI results from the record

Run `CHECK_STATES_E2E_CASES=ci-results-from-record bash scripts/e2e/check-states.sh`.

Dispatch takes a CI job's result for a check's state from the listener's CI record of the head and never from GitHub, driven through the real Envoy listener's GitHub webhook route, the real `envoy-dispatch` with its delivery intake, its check states settler and its CI reconcile pass, and the whole daemon `legion start` boots, over a PostgreSQL the caller names, a `nats-server` of the run's own and a stand-in of GitHub's REST API that logs what made each request (case group `ci-results-from-record`):
a terminal success the record held before Dispatch started is published yes at its first settle;
a terminal success in the record is published yes;
a run in progress is not yes until its terminal success reaches the listener, whose settlement then publishes yes;
a pull request's new head's success never makes its former head pass, and nothing reads the former head from GitHub;
and a current head no webhook of its run reached, and one whose record expired, are each recovered by the CI reconcile pass and published yes;
in every row the stand-in logs no request attributable to state settlement.
Each row waits for its states on the `check.state_changed` events Dispatch appends.

The group's issues are filed in `acme/widgets`, and the daemon runs over the fake runtime; no agent runs.
Each run's `workflow_run` delivery, which gives the facts of its check suite, comes before the run's first `check_run` delivery, as GitHub sends them: Dispatch reads a run of an open pull request's current head only once the record holds those facts.
The stand-in answers a head's check runs and the listing of its workflow runs (`/actions/runs?head_sha=`) from what it holds.
It reads each state as Dispatch's outbox publishes it on `notifications.dispatch.issue.<key>.…`, each settlement as the listener publishes it on `notifications.github.acme.widgets.pr.<n>.checks`, Dispatch's `check_states`, the CI record's bucket, and what the daemon holds (its store's `HeadStates`, and its engine's `workflow: a check state is held`).

The stand-in logs each request with what made it, read off the credential it carries: an App JWT is Dispatch's App (an installation lookup or a token mint), the daemon's workflow token is the daemon's own read, and each installation token it mints is one of Dispatch's two App clients'.
A minted token is the CI reconcile pass's once the stand-in has seen it list the runs of the CI-results workflows, which that pass alone lists, in every pass; the driver waits for that listing before any case drives a head.
Every other minted token is the client of Dispatch's API, the one GitHub client the check states settler could reach, and a read of a commit's check runs, check suites or statuses made with it is attributable to state settlement: the stand-in answers it 500 and logs it so.
The listener is given no GitHub address and reads nothing from GitHub.
The run's stream-owning listener enables per-message TTL on the notification stream, so the CI copies and their receipts use their production lifetimes.

Two inputs differ from a deployment's, so a row sees in minutes what a deployment sees in days.
The CI record's bucket is made before the listener starts with an age limit of three minutes in place of seven days: the listener opens a bucket it finds as it is, and Dispatch reads the limit off it.
The `pull_request` deliveries of `former-head` and `recovered-current` carry GitHub's `updated_at` of eleven minutes ago, past the ten minutes the CI reconcile pass leaves a head's webhooks before it takes the head up.
Dispatch runs that pass at its start and every ten seconds (`DISPATCH_TEST_CI_RECONCILE_AT_START`, `DISPATCH_TEST_CI_RECONCILE_INTERVAL`); no setting touches the settler, the delivery intake or the record watch.

| row | driven by | read back as |
| :--- | :--- | :--- |
| `before-start` | #n opened at H; Dispatch stopped; `acme-unit`'s terminal success at H posted to the listener, which is then killed before its summary loop settles it; Dispatch started again with the listener down | the record holds the success and no settlement of #n reached the bus; the first state of `k3` at H after the start is yes, CI case `success` (`initial-event`) |
| `record-only` | #n opened at H; `acme-unit`'s workflow run, then its one `check_run` delivery, its terminal success | `k3` at H yes, CI case `success`, in Dispatch's `check_states` too (`yes`) |
| `late-terminal` | #n opened at H; `acme-unit`'s check run started; ten seconds; its terminal success | the in-progress state is not yes, CI case `not_completed`, and no yes comes in the ten seconds (`no-yes-before-terminal`); the listener's settlement of #n, then yes (`yes-after-settlement`) |
| `former-head` | `acme-unit` in progress at H1 and #n opened there; its terminal success at H2; #n's `synchronize` from H1 to H2 | `k3` at H2 yes (`h2-yes`); `k3` at H1 never yes, and not yes in Dispatch or the daemon (`no-yes-at-h1`); a CI reconcile pass after the move took #n up at H2 (`h2-taken-up`) and no request read H1 (`no-read-of-h1`) |
| `recovered-current` | #c opened at Hc, no webhook of `acme-unit` there, GitHub holding its success; #e opened at He before the second row with `acme-unit` in progress, GitHub holding its success since | the CI reconcile pass's read of Hc (`recovery-read`), then yes, CI case `success`, none before the read, and the listener's settlement of #c within 90 seconds of the read, before or after the yes (`current-yes`); He's record gone from the bucket (`expired`), the pass's read of He (`expired-recovery-read`), then yes and a settlement of #e (`expired-yes`) |

In every row the daemon holds the row's yes (`daemon-holds-yes`) and the stand-in's log holds no request attributable to state settlement (`settler-requests`).

**Negative controls.**
Each is a planted fault in the product code of `packages/envoy`, run alone, with the driver unchanged: a settler that calls `CommitCheckRuns` fails `record-only` at `settler-requests`; a start that does not settle the heads held then fails `before-start` at `initial-event`; a run not completed read as a pass fails `late-terminal` at `no-yes-before-terminal`; H2's record read for H1 fails `former-head` at `no-yes-at-h1`; and a `handleChecksEnvelope` (`internal/dispatch/delivery/intake.go`) that marks nothing fails `late-terminal` at `yes-after-settlement`.
The recovered success of `recovered-current` reaches the settler two ways: the CI record watch marks the issue at the CI reconcile pass's write, which adds the run to the record (`internal/dispatch/delivery/ci_record_marks.go`), and `handleChecksEnvelope` marks it at the listener's settlement of that record, which trails the listener's debounce; so the yes can come before that settlement, and a control that removes one of the two marks leaves the row passing.
