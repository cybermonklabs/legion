# CI results from the record

Run `CHECK_STATES_E2E_CASES=ci-results-from-record bash scripts/e2e/check-states.sh`.

Dispatch takes a CI job's result for a check's state from its own CI record of the head, which its CI intake writes from the listener's copies of GitHub's CI deliveries, and never from GitHub, driven through the real Envoy listener's GitHub webhook route, the real `envoy-dispatch` with its delivery intake, its CI intake, its check states settler and its delivery reconcile with its CI repair step, an operator's run of `envoy-dispatch ci-backfill`, and the whole daemon `legion start` boots, over a PostgreSQL the caller names, a `nats-server` of the run's own and a stand-in of GitHub's REST API that logs what made each request (case group `ci-results-from-record`):
a terminal success the listener copied onto `ENVOY_CI_COPIES` while Dispatch was stopped is published yes once Dispatch, started again, applies it;
a terminal success delivered with its workflow run and its suite is published yes;
a run in progress is not yes until its terminal success, its workflow run and its suite arrive, and then is yes;
a pull request's new head's success never makes its former head pass, and nothing reads the former head from GitHub;
a current head whose run's end the copy stream lost before Dispatch read it is read once by receipt recovery and published yes;
and a current head no webhook of its run reached is read by nothing until the backfill runs, and is then published yes;
in every row the stand-in logs no request attributable to state settlement.
Each row waits for its states on the `check.state_changed` events Dispatch appends.

The group's issues are filed in `acme/widgets`, and the daemon runs over the fake runtime; no agent runs.
A run that ends is delivered whole: its `check_run`, then its workflow run's and its suite's `completed`, since Dispatch's record reads a GitHub Actions run as unread until it holds the run's suite.
It reads each state as Dispatch's outbox publishes it on `notifications.dispatch.issue.<key>.…`, each settlement as the listener publishes it on `notifications.github.acme.widgets.pr.<n>.checks`, Dispatch's `check_states`, the CI record's bucket, the cutoff of each CI repair pass in Dispatch's log, and what the daemon holds (its store's `HeadStates`, and its engine's `workflow: a check state is held`).

The stand-in logs each request's path and identifies receipt recovery and backfill by their User-Agent values `envoy-dispatch-ci-repair` and `envoy-dispatch-ci-backfill`.
It identifies App installation lookups and token mints by the App credential, and daemon requests by the daemon's workflow token.
Dispatch's delivery and API callers share an installation token.
For those callers, the stand-in records and answers 500 to reads of a commit's check runs, check suites or statuses, or of an individual check run or check suite.
The driver waits for a delivery reconcile pass before driving a head.
Every answer carries `X-RateLimit-Limit`, `X-RateLimit-Remaining` and `X-RateLimit-Reset`, and `GET /rate_limit`, which the backfill reads its allowance from, is left out of every count.
The listener is given no GitHub address and reads nothing from GitHub.

Some inputs differ from a deployment's, so a row sees in minutes what a deployment sees in days.
The CI record's bucket is made before the listener starts with an age limit of three minutes in place of seven days: the listener opens a bucket it finds as it is.
Dispatch runs its delivery reconcile, and so its CI repair step, at its start and every five seconds, with the repair's waits of two seconds ([`check-states.sh`](../check-states.md)).
The backfill runs as an operator runs it, with the server's binary, database, broker, App and GitHub and `--steady-hour acme=0`, so its allowance is 40 % of the stand-in's limit.

| row | driven by | read back as |
| :--- | :--- | :--- |
| `before-start` | #n opened at H; Dispatch stopped; `acme-unit`'s terminal success at H, its workflow run and its suite posted to the listener, which is then killed before its summary loop settles them; Dispatch started again with the listener down | the record holds the success and no settlement of #n reached the bus; the first state of `k3` at H after the start is yes, CI case `success` (`initial-event`) |
| `record-only` | #n opened at H; `acme-unit`'s terminal success, its workflow run and its suite | `k3` at H yes, CI case `success`, in Dispatch's `check_states` too (`yes`) |
| `late-terminal` | #n opened at H; `acme-unit`'s check run started; ten seconds; its terminal success, its workflow run and its suite | no yes in the ten seconds, and Dispatch holds `k3` at H not yes (`no-yes-before-terminal`); then yes, CI case `success` (`yes-after-terminal`) |
| `former-head` | `acme-unit` in progress at H1 and #n opened there; #n's `synchronize` from H1 to H2; `acme-unit`'s workflow run and suite at H2, and its terminal success at H2 lost as [CI from events](./ci-from-events.md) says | receipt recovery reads H2's check run once (`h2-receipt-repair`), then `k3` at H2 yes (`h2-yes`); `k3` at H1 never yes, and not yes in Dispatch or the daemon (`no-yes-at-h1`); no request read H1 (`no-read-of-h1`) |
| `recovered-current` | #e opened at He before the second row with `acme-unit` in progress; #c opened at Hc, no webhook of `acme-unit` there, GitHub holding its success; He's workflow run and suite, and its terminal success lost as [CI from events](./ci-from-events.md) says; then `envoy-dispatch ci-backfill --steady-hour acme=0` run once | receipt recovery reads He's check run once (`current-receipt-repair`), then `k3` at He yes (`expired-yes`); nothing read Hc and `k3` there unknown for `read_failed` (`no-read-of-hc`); then `k3` at Hc yes (`current-yes`) after the backfill's read of Hc and never before (`backfill-read`); He's record gone from the listener's bucket (`expired`), Dispatch still holding `k3` at He yes, and that one read still the only repair read of He (`repair-reads`) |

In every row the daemon holds the row's yes (`daemon-holds-yes`) and the stand-in's log holds no request attributable to state settlement (`settler-requests`).
Neither yes of `recovered-current` waits on a listener settlement: the listener holds no record of Hc, and Dispatch keeps He's yes once the listener's record of He is gone.

**Negative controls.**
Each is a planted fault in the product code of `packages/envoy`, run alone, with the driver unchanged: a settler that reads a commit's check runs from GitHub fails `record-only` at `settler-requests`; a run not completed read as a pass fails `late-terminal` at `no-yes-before-terminal`; H2's record read for H1 fails `former-head` at `no-yes-at-h1`; and a backfill that skips heads with no row fails `recovered-current` at `current-yes`.
Need 9 removed from `ci_repair_needs` fails no row of this case: the CI repair step reads GitHub only for receipt recovery (`RepairStep.recoverLoss`, need 11), and nothing reads need 9 to make a GitHub read.
