# CI from events

Run `CHECK_STATES_E2E_CASES=ci-from-events bash scripts/e2e/check-states.sh`.

The check states settler, both results routes and the daemon's read of an issue's results take a CI job's result only from Dispatch's CI record, which only its CI intake writes, from the CI lane described below, and never from GitHub (case group `ci-from-events`):
a terminal failure delivered whole reaches the lane and is published no, and both results routes read it failed, with no read of the head from GitHub;
a run whose suite and workflow run arrive later reads unread until they do, and the suite's fact, as the delivery's copy or the CI repair's answer on the lane, marks the head's states owed, so the pass follows;
a head no CI event reached is published unknown for `read_failed`, never yes, and the routes say the record holds no row of the head;
a commit status reaches Dispatch's record only from the merge window App's webhook, never from a repository's;
a run's end whose copy the copy stream lost before Dispatch read it is read once by receipt recovery, and that answer reaches every reader through the lane;
and one check name in two workflow files reads ambiguous, never the newer pass;
in every row the stand-in logs no request attributable to state settlement.
Each row waits for its states on the `check.state_changed` events Dispatch appends.

The group's issues are filed in `acme/widgets`, and the daemon runs over the fake runtime; no agent runs.
Each row drives one issue of its own, whose Verification document holds `k3`, a `before_merge` check whose `ci_check` names `acme-unit`, and its one pull request; every webhook goes to the real listener.
Each row reads `k3` at its head five ways: the state Dispatch published on the broker, Dispatch's `check_states`, `GET /api/v1/issues/{key}/results` and `GET /api/v2/issues/{key}/checks` with the agent token, and the daemon's own client (`dispatch.HTTPClient.IssueResults`, the read the daemon's close makes); and it reads what the daemon holds (its store and its engine's line).
The stand-in attributes each request as [CI results from the record](./ci-results-from-record.md) says.
The CI lane is three streams, and Dispatch's CI intake reads each with a durable of its own.
The listener publishes its copies of GitHub's deliveries on `ENVOY_CI_COPIES` (`envoy.ci.copies.<owner>.<repo>.<event>.<action>`, with a status's state in place of an action, durable `dispatch-ci`) and its receipt of each copy on `ENVOY_CI_RECEIPTS` (`envoy.ci.receipts.…` with the same tokens, durable `dispatch-ci-receipts`).
Dispatch's CI repair publishes its answers on GitHub's lane in `ENVOY_NOTIFICATIONS` (`notifications.github.<owner>.<repo>.ci.repair`, durable `dispatch-ci-notifications`).
The driver keeps every message the broker carries under `envoy.ci.copies.>`, `envoy.ci.receipts.>` and `notifications.github.*.*.ci.>`.
`late-suite` reads the record once none of the three durables holds a message pending or unacknowledged.

A row that loses a run's end loses it as the copy stream's age limit loses a copy: from the stream's front, before the intake reads it.
It waits until `dispatch-ci` holds nothing unread, pauses it, and posts the run's terminal `check_run`.
It reads the listener's receipt of that copy on `ENVOY_CI_RECEIPTS`, which names the copy's sequence and the epoch of `ENVOY_CI_COPIES` (`lost-copy-receipt`).
With that copy the one message `dispatch-ci` has not read (`pause-ci-intake`), it purges the acknowledged copies before it, so that copy is the stream's first, then purges that copy alone; the receipt stays (`lost-copy-raw`).
It then waits until Dispatch's receipt recovery has claimed and answered the receipt in `ci_receipt_debts`, with one read of the check run, `/repos/acme/widgets/check-runs/<id>`.
`ENVOY_CI_COPIES` refuses a delete of one message (`message delete not permitted`), so the row purges instead.

The rows need the run's listener to serve the webhook of the merge window App (`ENVOY_MERGE_WINDOW_APP_ID`), which `status-from-app-hook` reads; a listener that names no App records no status, and that row fails at `app-hook-copied`, naming the setting.

| row | driven by | read back as |
| :--- | :--- | :--- |
| `failure-from-lane` | #n opened at H; `acme-unit`'s terminal failure (title "2 tests failed"), its workflow run and its suite | `ENVOY_CI_COPIES` carries the three copies (`copies-on-lane`) and nothing else reached Dispatch (`lane-only`); `k3` at H no, CI case `failure`, never yes (`no-from-lane`); both results routes read it failed, with the derived result's observed text, actor and time (`routes-read-fail`) |
| `late-suite` | #n opened at H; `acme-unit`'s terminal success as its check run alone; then its suite and its workflow run, the listener killed right after the suite's delivery and started again | the routes read `k3` unread for `read_failed`, naming the run's suite, not yes, with no repair, backfill or API-client read of H (`unread-without-suite`); then yes from the suite's fact, which reaches the lane as the delivery's copy or the CI repair's answer, whichever comes first (`yes-from-suite-fact`), with no listener settlement (`no-listener-settlement`), no backfill or API-client read of H before it (`lane-only`), the delivery's copies on the lane (`copies-on-lane`), and the routes read the pass (`routes-read-pass`) |
| `no-evidence` | #n opened at H; GitHub holds `acme-unit`'s success, its suite and its workflow run, and no webhook brings them; then a second issue's #m opened at H2 with `acme-unit`'s workflow run and suite, its terminal success lost as above | receipt recovery reads H2's check run once (`quiet-head-receipt-witness`) and `k3` at H2 is yes (`quiet-head-witness-yes`); `k3` at H unknown for `read_failed` (`unread-not-absent`); the routes read it unread, the record holding no row of the head (`routes-read-unread`); no read of H by any process, and nothing on the lane naming H while the lane recorded H2's suite copy, a receipt and the repair answer, else the row reads UNKNOWN; never yes (`no-read-of-head`) |
| `status-from-app-hook` | #n opened at H, no check run; a `status` of context `acme-unit` posted as a repository's webhook, then as the merge window App's | the repository's is recorded nowhere (`repository-hook-ignored`); the App's reaches the lane (`app-hook-copied`) and the record (`status-row`); a commit status proves no check, so `k3` stays unknown for `read_failed` and is never published again (`status-proves-no-check`), nothing else reached Dispatch (`lane-only`), and the routes read `k3` unread, saying a commit status proves no check (`routes-read-status`) |
| `repaired-through-lane` | #n opened at H with `acme-unit` in progress delivered; GitHub holds its terminal failure; its workflow run and its suite delivered, its terminal failure lost as above | receipt recovery reads the check run once (`lane-receipt-repair`) and the lane carries that one answer (`repair-on-lane`); `k3` no after that read and never yes (`no-from-repair`), with no backfill or API-client read of H before it (`lane-only`); the routes read the failure (`routes-read-fail`) |
| `two-workflows` | #n opened at H; `acme-unit` fails in `.github/workflows/ci.yaml` and passes later in `.github/workflows/extra.yaml`, each delivered whole | `k3` at H no for `no_result`, CI case `ambiguous` (`ambiguous`), never yes (`never-the-newer-pass`), nothing else reached Dispatch (`lane-only`); the routes read it ambiguous, naming both runs and their files (`routes-read-ambiguous`); the listener's record of the same deliveries holds the newer pass (`listener-record-control`) |

In every row the daemon holds the state the row reaches (`daemon-holds`), the stand-in's log holds no request attributable to state settlement (`settler-requests`), and no listing of the CI-results runs arrives (`no-ci-results-listing`).
`listener-record-control` is the row's control: the listener's record keys its checks by name, so it holds the newer pass alone, the answer a reader of that record would give.
