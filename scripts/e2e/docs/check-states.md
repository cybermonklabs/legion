# check-states.sh

- `check-states.sh`

  Dispatch takes a CI job's result for a check's state from the listener's CI record of the head and never from GitHub, driven through the real Envoy listener's GitHub webhook route, the real `envoy-dispatch` with its delivery intake, its check states settler and its CI reconcile pass, and the whole daemon `legion start` boots, over a PostgreSQL the caller names, a `nats-server` of the run's own and a stand-in of GitHub's REST API that logs what made each request (case group `ci-results-from-record`):
  a terminal success the record held before Dispatch started is published yes at its first settle;
  a terminal success in the record is published yes;
  a run in progress is not yes until its terminal success reaches the listener, whose settlement then publishes yes;
  a pull request's new head's success never makes its former head pass, and nothing reads the former head from GitHub;
  and a current head no webhook of its run reached, and one whose record expired, are each recovered by the CI reconcile pass and published yes;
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

The driver runs, each as a process of its own over the run's broker: the real Envoy listener, with its GitHub webhook route on and its CI record in the bucket `envoy_ci_state`, serving on a loopback socket the driver holds for the whole run, so a restart serves on the same port;
and the real `envoy-dispatch`, on a database of its own, with its events on the broker, its delivery intake, its CI record watch, its check states settler and its CI reconcile pass running, and a GitHub App of the run's own, a client id and a key made for the run, whose every call goes to the driver's stand-in of GitHub's REST API.
It boots the whole daemon through `run` over the fake runtime, with `dispatch_url` at that Dispatch, which takes Dispatch's events off the broker; no agent runs.
The project, its default repository `acme/widgets` and each issue are made through Dispatch's routes as a person makes them, and the daemon's record of each issue, in testing on its open pull request, is seeded through its store.
A case drives GitHub's side alone: each `pull_request`, `workflow_run` and `check_run` delivery is posted to the listener's `/webhook/github`, signed as GitHub signs one, and what GitHub holds of each head is told to the stand-in, which only a process's read of GitHub can learn.
Each run's `workflow_run` delivery, which gives the facts of its check suite, comes before the run's first `check_run` delivery, as GitHub sends them: Dispatch reads a run of an open pull request's current head only once the record holds those facts.
The stand-in answers a head's check runs and the listing of its workflow runs (`/actions/runs?head_sha=`) from what it holds.
It reads each state as Dispatch's outbox publishes it on `notifications.dispatch.issue.<key>.…`, each settlement as the listener publishes it on `notifications.github.acme.widgets.pr.<n>.checks`, Dispatch's `check_states`, the CI record's bucket, and what the daemon holds (its store's `HeadStates`, and its engine's `workflow: a check state is held`).

The stand-in logs each request with what made it, read off the credential it carries: an App JWT is Dispatch's App (an installation lookup or a token mint), the daemon's workflow token is the daemon's own read, and each installation token it mints is one of Dispatch's two App clients'.
A minted token is the CI reconcile pass's once the stand-in has seen it list the runs of the CI-results workflows, which that pass alone lists, in every pass; the driver waits for that listing before any case drives a head.
Every other minted token is the client of Dispatch's API, the one GitHub client the check states settler could reach, and a read of a commit's check runs, check suites or statuses made with it is attributable to state settlement: the stand-in answers it 500 and logs it so.
The listener is given no GitHub address and reads nothing from GitHub.

Two inputs differ from a deployment's, so a row sees in minutes what a deployment sees in days.
The CI record's bucket is made before the listener starts with an age limit of three minutes in place of seven days: the listener opens a bucket it finds as it is, and Dispatch reads the limit off it.
The `pull_request` deliveries of `former-head` and `recovered-current` carry GitHub's `updated_at` of eleven minutes ago, past the ten minutes the CI reconcile pass leaves a head's webhooks before it takes the head up.
Dispatch runs that pass at its start and every ten seconds (`DISPATCH_TEST_CI_RECONCILE_AT_START`, `DISPATCH_TEST_CI_RECONCILE_INTERVAL`); no setting touches the settler, the delivery intake or the record watch.

| case | row | driven by | read back as |
| :--- | :--- | :--- | :--- |
| `ci-results-from-record` | `before-start` | #n opened at H; Dispatch stopped; `acme-unit`'s terminal success at H posted to the listener, which is then killed before its summary loop settles it; Dispatch started again with the listener down | the record holds the success and no settlement of #n reached the bus; the first state of `k3` at H after the start is yes, CI case `success` (`initial-event`) |
| | `record-only` | #n opened at H; `acme-unit`'s workflow run, then its one `check_run` delivery, its terminal success | `k3` at H yes, CI case `success`, in Dispatch's `check_states` too (`yes`) |
| | `late-terminal` | #n opened at H; `acme-unit`'s check run started; ten seconds; its terminal success | the in-progress state is not yes, CI case `not_completed`, and no yes comes in the ten seconds (`no-yes-before-terminal`); the listener's settlement of #n, then yes (`yes-after-settlement`) |
| | `former-head` | `acme-unit` in progress at H1 and #n opened there; its terminal success at H2; #n's `synchronize` from H1 to H2 | `k3` at H2 yes (`h2-yes`); `k3` at H1 never yes, and not yes in Dispatch or the daemon (`no-yes-at-h1`); a CI reconcile pass after the move took #n up at H2 (`h2-taken-up`) and no request read H1 (`no-read-of-h1`) |
| | `recovered-current` | #c opened at Hc, no webhook of `acme-unit` there, GitHub holding its success; #e opened at He before the second row with `acme-unit` in progress, GitHub holding its success since | the CI reconcile pass's read of Hc (`recovery-read`), then yes, CI case `success`, none before the read, and the listener's settlement of #c within 90 seconds of the read, before or after the yes (`current-yes`); He's record gone from the bucket (`expired`), the pass's read of He (`expired-recovery-read`), then yes and a settlement of #e (`expired-yes`) |

In every row the daemon holds the row's yes (`daemon-holds-yes`) and the stand-in's log holds no request attributable to state settlement (`settler-requests`).

The case `merged-head-ci` files no issue and drives two pull requests of its own; each row reads Dispatch's `ci_merged_head_runs` with `psql` from Dispatch's own database, so the run needs `psql` on `PATH`:

| case | row | driven by | read back as |
| :--- | :--- | :--- | :--- |
| `merged-head-ci` | `merge-keeps` | #a opened at H, a commit of 64 hexadecimal digits as a SHA-256 repository names one; `acme-unit`'s terminal success under `acme/widgets` and `acme-lint`'s terminal failure under `Acme/Widgets`; the listener settles #a; then #a's `closed` delivery with `merged` true | the record holds both runs under two keys (`record-held`); no row while #a is open (`open-keeps-nothing`); #a stored merged at H and one row per run name (`rows-written`), each the record's run under both keys folded, `source` merge (`rows-equal-record`) |
| | `redelivery` | the same `closed` delivery under its own id, then the same body under a new id | Dispatch claims the new id (`redelivery-reached-dispatch`); no row changes, `written_at` included (`no-row-changed`) |
| | `unmerged-close` | #b opened at H2 with `acme-unit`'s terminal success; #b's `closed` delivery with `merged` false | #b stored closed (`close-stored`); no row at H2 (`unmerged-keeps-nothing`) |
| | `rerun-after-merge` | `acme-unit` rerun at H after the merge: in progress, then its terminal success | no row moves before a settlement (`no-move-without-settlement`); after the listener's settlement `acme-unit`'s row is the rerun, `source` settlement, and `acme-lint`'s row is unchanged (`row-moves-to-rerun`) |
| | `rerun-as-github-sends` | `acme-lint`, failed at the merge, rerun at H after the merge and passing, its terminal `check_run` delivery as GitHub sends one for a merged pull request's head: `pull_requests` empty (GitHub lists open pull requests only), `check_suite.head_branch` #a's branch | the listener writes the run onto the record it holds of H and settles #a again, naming H; `acme-lint`'s row is the rerun's success, `source` settlement, `pull_request` #a (`row-moves-to-rerun`) |
| | `unheld-commit` | the same delivery at H3, a commit no pull request of the run heads, `check_suite.head_branch` `merged-head/c` | the CI record's bucket holds no key at H3 (`no-record-at-the-commit`), and no settlement names H3 (`no-settlement`) |
| | `restart` | Dispatch stopped and started again | every row as before (`rows-survive-restart`) |
| | `record-expired` | the record of #a at H leaves the bucket at its age limit | every row as before (`rows-outlive-record`) |

The case `missed-delivery` files no issue; it shows that the listener settles no head while a GitHub Actions suite of it is short of a run, and settles it once Dispatch's repair answer brings the run (`check_states_live_settlement_test.go`):

| case | row | driven by | read back as |
| :--- | :--- | :--- | :--- |
| `missed-delivery` | `missed-delivery` | #n opened at H; two of a GitHub Actions suite's three check runs posted completed, and the suite's completion counting three (`latest_check_runs_count`); the third run withheld; two minutes; then that run's repair answer published on `notifications.github.<owner>.<repo>.ci.repair` as Dispatch's read of the suite's newest-attempt runs publishes it (reason `suite_short`, attempt 1) | the record holds the two runs (`short-recorded`); no settlement of #n in the two minutes (`short-held`); the record holds all three runs, then one settlement of #n (`settled-whole`) |

Each case prints `== <case>`, what it drove and read, and `ok <case>` or `FAIL <case>: <why>`; each row prints `== <row>`, what it drove and read, and `ok <row> (<n>s)` or `FAIL <row> at <assertion>: …`, and every row runs whatever an earlier one did.
`CHECK_STATES_EVIDENCE_DIR` (default a fresh directory under `TMPDIR`, kept and printed) keeps the transcript, the `nats-server`'s log, the daemon's own, Dispatch's (`dispatch.log`), the listener's (`listener.log`) and the driver's output.

**Negative controls.**
Each is a planted fault in the product code of `packages/envoy`, run alone, with the driver unchanged: a settler that calls `CommitCheckRuns` fails `record-only` at `settler-requests`; a start that does not settle the heads held then fails `before-start` at `initial-event`; a run not completed read as a pass fails `late-terminal` at `no-yes-before-terminal`; H2's record read for H1 fails `former-head` at `no-yes-at-h1`; and a `handleChecksEnvelope` (`internal/dispatch/delivery/intake.go`) that marks nothing fails `late-terminal` at `yes-after-settlement`.
The recovered success of `recovered-current` reaches the settler two ways: the CI record watch marks the issue at the CI reconcile pass's write, which adds the run to the record (`internal/dispatch/delivery/ci_record_marks.go`), and `handleChecksEnvelope` marks it at the listener's settlement of that record, which trails the listener's debounce; so the yes can come before that settlement, and a control that removes one of the two marks leaves the row passing.
Built from main, the driver does not build: it reads the daemon's states through `record.Store.HeadStates`, which main does not have.
