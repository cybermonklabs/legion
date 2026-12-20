# check-states.sh

- `check-states.sh`

  Dispatch takes a CI job's result for a check's state from its own CI record of the head, which its CI intake writes from the listener's copies of GitHub's CI deliveries, and never from GitHub, driven through the real Envoy listener's GitHub webhook route, the real `envoy-dispatch` with its delivery intake, its CI intake, its check states settler and its delivery reconcile with its CI repair step, an operator's run of `envoy-dispatch ci-backfill`, and the whole daemon `legion start` boots, over a PostgreSQL the caller names, a `nats-server` of the run's own and a stand-in of GitHub's REST API that logs what made each request (case group `ci-results-from-record`):
  a terminal success the listener copied onto the lane while Dispatch was stopped is published yes once Dispatch, started again, applies it;
  a terminal success delivered with its workflow run and its suite is published yes;
  a run in progress is not yes until its terminal success, its workflow run and its suite arrive, and then is yes;
  a pull request's new head's success never makes its former head pass, and nothing reads the former head from GitHub;
  a current head whose run's end no delivery brought is read by the CI repair, once for each object its record lacks, and published yes;
  and a current head no webhook of its run reached is read by nothing until the backfill runs, and is then published yes;
  in every row the stand-in logs no request attributable to state settlement.
  Each row waits for its states on the `check.state_changed` events Dispatch appends.

```sh
LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
  [LEGION_E2E_NATS_BIN=<nats-server>] [CHECK_STATES_E2E_CASES=<case>[,<case>...]] \
  bash scripts/e2e/check-states.sh     # → "check states e2e: PASS in <n>s (evidence: <dir>)", exit 0
```

Runs on any Linux host with `go`, `git`, `tmux`, `jj` 0.38 or later (the daemon's boot refuses to start without them), `awk`, and `python3` with libpq (for [`lib/loopback-dsn.py`](./lib/loopback-dsn.md#libloopback-dsnpy)) — no Docker, no cluster.
`LEGION_TEST_PG_DSN` is required and means what it means for [`handoff-records.sh`](./handoff-records.md#handoff-recordssh): the driver also creates Dispatch's own database on that server, so the DSN's role must be allowed to create databases and the server must offer `pgvector`, and its host must be loopback.
The broker is the run's own, as for [`child-adoption.sh`](./child-adoption.md#child-adoptionsh).
The four checks of the run are [`lib/live-daemon-proof.sh`](./lib/live-daemon-proof.md#liblive-daemon-proofsh)'s; the `driver` check builds `TestCheckStatesLive` (`internal/daemon/check_states_live_test.go` and the `check_states_live_*_test.go` files beside it, `-tags e2e`), unless `CHECK_STATES_DRIVER` names a driver built that way, and the driver builds `./cmd/dispatch` (with `-tags testhooks`, the test server) and `./cmd/listener` from this checkout's `packages/envoy`, unless `CHECK_STATES_DISPATCH_BIN` and `CHECK_STATES_LISTENER_BIN` name binaries built from it, the Dispatch one with `go build -tags testhooks ./cmd/dispatch`.
`CHECK_STATES_E2E_CASES` names the cases, a comma- or space-separated list; unset or empty, every case.
A case may be a group of rows, which always runs whole: the list names the group, never a row of it.

The driver runs, each as a process of its own over the run's broker: the real Envoy listener, with its GitHub webhook route on, its CI record in the bucket `envoy_ci_state` and its copies of each CI delivery on GitHub's lane (`ENVOY_GITHUB_CI_COPIES`), serving on a loopback socket the driver holds for the whole run, so a restart serves on the same port;
and the real `envoy-dispatch`, on a database of its own, with its events on the broker, its delivery intake, its CI intake, its check states settler and its delivery reconcile running, and a GitHub App of the run's own, a client id and a key made for the run, whose every call goes to the driver's stand-in of GitHub's REST API.
It boots the whole daemon through `run` over the fake runtime, with `dispatch_url` at that Dispatch, which takes Dispatch's events off the broker; no agent runs.
The project, its default repository `acme/widgets` and each issue are made through Dispatch's routes as a person makes them, and the daemon's record of each issue, in testing on its open pull request, is seeded through its store.
A case drives GitHub's side alone: each `pull_request`, `check_run`, `check_suite` and `workflow_run` delivery is posted to the listener's `/webhook/github`, signed as GitHub signs one, and what GitHub holds of each head is told to the stand-in, which only a process's read of GitHub can learn.
A run that ends is delivered whole: its `check_run`, then its workflow run's and its suite's `completed`, since Dispatch's record reads a GitHub Actions run as unread until it holds the run's suite.
It reads each state as Dispatch's outbox publishes it on `notifications.dispatch.issue.<key>.…`, each settlement as the listener publishes it on `notifications.github.acme.widgets.pr.<n>.checks`, Dispatch's `check_states`, the CI record's bucket, the cutoff of each CI repair pass in Dispatch's log, and what the daemon holds (its store's `HeadStates`, and its engine's `workflow: a check state is held`).

The stand-in logs each request with what made it, read off its User-Agent and the credential it carries: the User-Agent `envoy-dispatch-ci-repair` is Dispatch's CI repair step and `envoy-dispatch-ci-backfill` the backfill, each of which marks every request so, its token mints included; otherwise an App JWT is Dispatch's App (an installation lookup or a token mint), the daemon's workflow token is the daemon's own read, and an installation token the stand-in minted is the client of Dispatch's API, which the delivery intakes, the delivery reconcile and the API routes share.
That client is the one GitHub client the check states settler could reach, and a read of a commit's check runs, check suites or statuses, or of one check run or check suite, made with its token is attributable to state settlement: the stand-in answers it 500 and logs it so.
Every answer carries `X-RateLimit-Limit`, `X-RateLimit-Remaining` and `X-RateLimit-Reset`, and `GET /rate_limit`, which the backfill reads its allowance from, is left out of every count.
The listener is given no GitHub address and reads nothing from GitHub.

Some inputs differ from a deployment's, so a row sees in minutes what a deployment sees in days.
The CI record's bucket is made before the listener starts with an age limit of three minutes in place of seven days: the listener opens a bucket it finds as it is.
Dispatch runs with `DISPATCH_TEST_HOOKS=1` and three settings, each of which only shortens a deployment's interval or wait or runs a first pass at the start: its delivery reconcile, and so its CI repair step, runs at its start and every five seconds (`DISPATCH_TEST_RECONCILE_AT_START`, `DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL=5s`), where a deployment runs it every five minutes, and the repair's quiet and graces are two seconds (`DISPATCH_TEST_CI_OVERDUE_AFTER=2s`), where a deployment's are ten minutes and two; no setting touches the settler or the intakes.
The backfill runs as an operator runs it, with the server's binary, database, broker, App and GitHub and `--steady-hour acme=0`, so its allowance is 40 % of the stand-in's limit.

| case | row | driven by | read back as |
| :--- | :--- | :--- | :--- |
| `ci-results-from-record` | `before-start` | #n opened at H; Dispatch stopped; `acme-unit`'s terminal success at H, its workflow run and its suite posted to the listener, which is then killed before its summary loop settles them; Dispatch started again with the listener down | the record holds the success and no settlement of #n reached the bus; the first state of `k3` at H after the start is yes, CI case `success` (`initial-event`) |
| | `record-only` | #n opened at H; `acme-unit`'s terminal success, its workflow run and its suite | `k3` at H yes, CI case `success`, in Dispatch's `check_states` too (`yes`) |
| | `late-terminal` | #n opened at H; `acme-unit`'s check run started; ten seconds; its terminal success, its workflow run and its suite | no yes in the ten seconds, and Dispatch holds `k3` at H not yes (`no-yes-before-terminal`); then yes, CI case `success` (`yes-after-terminal`) |
| | `former-head` | `acme-unit` in progress at H1 and #n opened there; at once its terminal success at H2, its workflow run and its suite, and #n's `synchronize` from H1 to H2 | `k3` at H2 yes (`h2-yes`); `k3` at H1 never yes, and not yes in Dispatch or the daemon (`no-yes-at-h1`); once a CI repair pass has run past the quiet-head read's wait for H1's run, no request read H1 (`no-read-of-h1`) |
| | `recovered-current` | #e opened at He before the second row with `acme-unit` in progress, GitHub holding its success, its suite and its workflow run, which no delivery brings; #c opened at Hc, no webhook of `acme-unit` there, GitHub holding its success; once a CI repair pass has run past the quiet-head read's wait for Hc, `envoy-dispatch ci-backfill --steady-hour acme=0` run once | `k3` at He yes (`expired-yes`) after the CI repair read its check run, its suite and its workflow run, each once and nothing else (`repair-reads`); nothing read Hc and `k3` there not yes (`no-read-of-hc`); then `k3` at Hc yes (`current-yes`) after the backfill's read of Hc and never before (`backfill-read`); He's record gone from the listener's bucket (`expired`), and Dispatch still holding `k3` at He yes |

In every row the daemon holds the row's yes (`daemon-holds-yes`) and the stand-in's log holds no request attributable to state settlement (`settler-requests`).
Neither yes of `recovered-current` waits on a listener settlement: the listener holds no record of Hc, and Dispatch keeps He's yes once the listener's record of He is gone.

Each case prints `== <case>`, what it drove and read, and `ok <case>` or `FAIL <case>: <why>`; each row prints `== <row>`, what it drove and read, and `ok <row> (<n>s)` or `FAIL <row> at <assertion>: …`, and every row runs whatever an earlier one did.
`CHECK_STATES_EVIDENCE_DIR` (default a fresh directory under `TMPDIR`, kept and printed) keeps the transcript, the `nats-server`'s log, the daemon's own, Dispatch's (`dispatch.log`), the listener's (`listener.log`) and the driver's output.

**Negative controls.**
Each is a planted fault in the product code of `packages/envoy`, run alone, with the driver unchanged: a settler that reads a commit's check runs from GitHub fails `record-only` at `settler-requests`; a run not completed read as a pass fails `late-terminal` at `no-yes-before-terminal`; H2's record read for H1 fails `former-head` at `no-yes-at-h1`; the CI repair's quiet-head read (need 9) at a former head of an open pull request too fails `former-head` at `no-read-of-h1`; need 9 removed fails `recovered-current` at `expired-yes`; and a backfill that skips heads with no row fails `recovered-current` at `current-yes`.
Built from main, the driver does not build: it reads the daemon's states through `record.Store.HeadStates`, which main does not have.
