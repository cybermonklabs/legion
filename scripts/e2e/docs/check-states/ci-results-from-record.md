# CI results from the record

Run `CHECK_STATES_E2E_CASES=ci-results-from-record bash scripts/e2e/check-states.sh`.

Dispatch takes a CI job's result for a check's state from its own CI record of the head, which its CI intake writes from the listener's copies of GitHub's CI deliveries, and never from GitHub, driven through the real Envoy listener's GitHub webhook route, the real `envoy-dispatch` with its delivery intake, its CI intake, its check states settler and its delivery reconcile with its CI repair step, an operator's run of `envoy-dispatch ci-backfill`, and the whole daemon `legion start` boots, over a PostgreSQL the caller names, a `nats-server` of the run's own and a stand-in of GitHub's REST API that logs what made each request (case group `ci-results-from-record`):
a terminal success the listener copied onto the lane while Dispatch was stopped is published yes once Dispatch, started again, applies it;
a terminal success delivered with its workflow run and its suite is published yes;
a run in progress is not yes until its terminal success, its workflow run and its suite arrive, and then is yes;
a pull request's new head's success never makes its former head pass, and nothing reads the former head from GitHub;
a current head whose run's end no delivery brought is read by the CI repair, once for each object its record lacks, and published yes;
and a current head no webhook of its run reached is read by nothing until the backfill runs, and is then published yes;
in every row the stand-in logs no request attributable to state settlement.
Each row waits for its states on the `check.state_changed` events Dispatch appends.

The group's issues are filed in `acme/widgets`, and the daemon runs over the fake runtime; no agent runs.
A run that ends is delivered whole: its `check_run`, then its workflow run's and its suite's `completed`, since Dispatch's record reads a GitHub Actions run as unread until it holds the run's suite.
It reads each state as Dispatch's outbox publishes it on `notifications.dispatch.issue.<key>.…`, each settlement as the listener publishes it on `notifications.github.acme.widgets.pr.<n>.checks`, Dispatch's `check_states`, the CI record's bucket, the cutoff of each CI repair pass in Dispatch's log, and what the daemon holds (its store's `HeadStates`, and its engine's `workflow: a check state is held`).

The stand-in logs each request with what made it, read off its User-Agent, the credential it carries and its path: the User-Agent `envoy-dispatch-ci-repair` is Dispatch's CI repair step and `envoy-dispatch-ci-backfill` the backfill, each of which marks every request so, its token mints included; otherwise an App JWT is Dispatch's App (an installation lookup or a token mint), the daemon's workflow token is the daemon's own read, and an installation token the stand-in minted is the client of Dispatch's API, which the delivery intakes, the delivery reconcile with its CI-results repair, and the API routes share and which is the one GitHub client the check states settler could reach.
Since every part of the server that holds that client carries the same token, its requests are told apart by their path alone: a listing of the runs of the CI-results workflows is the CI-results repair's, and the driver waits for one before any case drives a head; a read of a commit's check runs, check suites or statuses, or of one check run or check suite, is attributable to state settlement, and the stand-in answers it 500 and logs it so.
Every answer carries `X-RateLimit-Limit`, `X-RateLimit-Remaining` and `X-RateLimit-Reset`, and `GET /rate_limit`, which the backfill reads its allowance from, is left out of every count.
The listener is given no GitHub address and reads nothing from GitHub.
The run's stream-owning listener enables per-message TTL on the notification stream, so the CI copies and their receipts use their production lifetimes.

Some inputs differ from a deployment's, so a row sees in minutes what a deployment sees in days.
The CI record's bucket is made before the listener starts with an age limit of three minutes in place of seven days: the listener opens a bucket it finds as it is.
Dispatch runs its delivery reconcile, and so its CI repair step, at its start and every five seconds, with the repair's waits of two seconds ([`check-states.sh`](../check-states.md)).
The backfill runs as an operator runs it, with the server's binary, database, broker, App and GitHub and `--steady-hour acme=0`, so its allowance is 40 % of the stand-in's limit.

| row | driven by | read back as |
| :--- | :--- | :--- |
| `before-start` | #n opened at H; Dispatch stopped; `acme-unit`'s terminal success at H, its workflow run and its suite posted to the listener, which is then killed before its summary loop settles them; Dispatch started again with the listener down | the record holds the success and no settlement of #n reached the bus; the first state of `k3` at H after the start is yes, CI case `success` (`initial-event`) |
| `record-only` | #n opened at H; `acme-unit`'s terminal success, its workflow run and its suite | `k3` at H yes, CI case `success`, in Dispatch's `check_states` too (`yes`) |
| `late-terminal` | #n opened at H; `acme-unit`'s check run started; ten seconds; its terminal success, its workflow run and its suite | no yes in the ten seconds, and Dispatch holds `k3` at H not yes (`no-yes-before-terminal`); then yes, CI case `success` (`yes-after-terminal`) |
| `former-head` | `acme-unit` in progress at H1 and #n opened there; at once its terminal success at H2, its workflow run and its suite, and #n's `synchronize` from H1 to H2 | `k3` at H2 yes (`h2-yes`); `k3` at H1 never yes, and not yes in Dispatch or the daemon (`no-yes-at-h1`); once a CI repair pass has run past the quiet-head read's wait for H1's run, no request read H1 (`no-read-of-h1`) |
| `recovered-current` | #e opened at He before the second row with `acme-unit` in progress, GitHub holding its success, its suite and its workflow run, which no delivery brings; #c opened at Hc, no webhook of `acme-unit` there, GitHub holding its success; once a CI repair pass has run past the quiet-head read's wait for Hc, `envoy-dispatch ci-backfill --steady-hour acme=0` run once | `k3` at He yes (`expired-yes`) after the CI repair read its check run, its suite and its workflow run, each once and nothing else (`repair-reads`); nothing read Hc and `k3` there not yes (`no-read-of-hc`); then `k3` at Hc yes (`current-yes`) after the backfill's read of Hc and never before (`backfill-read`); He's record gone from the listener's bucket (`expired`), and Dispatch still holding `k3` at He yes |

In every row the daemon holds the row's yes (`daemon-holds-yes`) and the stand-in's log holds no request attributable to state settlement (`settler-requests`).
Neither yes of `recovered-current` waits on a listener settlement: the listener holds no record of Hc, and Dispatch keeps He's yes once the listener's record of He is gone.

**Negative controls.**
Each is a planted fault in the product code of `packages/envoy`, run alone, with the driver unchanged: a settler that reads a commit's check runs from GitHub fails `record-only` at `settler-requests`; a run not completed read as a pass fails `late-terminal` at `no-yes-before-terminal`; H2's record read for H1 fails `former-head` at `no-yes-at-h1`; the CI repair's quiet-head read (need 9) at a former head of an open pull request too fails `former-head` at `no-read-of-h1`; need 9 removed fails `recovered-current` at `expired-yes`; and a backfill that skips heads with no row fails `recovered-current` at `current-yes`.
