# check-states.sh

- `check-states.sh`

  The real listener, Dispatch and daemon run against a local database and broker, with a GitHub stand-in.
  The [case documents](./check-states/) describe each case, its rows and its controls.

```sh
LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
  LEGION_OMP_PATH=/path/to/omp [LEGION_E2E_NATS_BIN=<nats-server>] [CHECK_STATES_E2E_CASES=<case>[,<case>...]] \
  bash scripts/e2e/check-states.sh     # → "check states e2e: PASS in <n>s (evidence: <dir>)", exit 0
```

Runs on any Linux host with `go`, `git`, `tmux`, `jj` 0.38 or later (the daemon's boot refuses to start without them), `awk`, and `python3` with libpq (for [`lib/loopback-dsn.py`](./lib/loopback-dsn.md#libloopback-dsnpy)) — no Docker, no cluster.
`LEGION_TEST_PG_DSN` is required and means what it means for [`handoff-records.sh`](./handoff-records.md#handoff-recordssh): the driver also creates Dispatch's own database on that server, so the DSN's role must be allowed to create databases and the server must offer `pgvector`, and its host must be loopback.
The broker is the run's own, as for [`child-adoption.sh`](./child-adoption.md#child-adoptionsh).
The four checks of the run are [`lib/live-daemon-proof.sh`](./lib/live-daemon-proof.md#liblive-daemon-proofsh)'s; the script builds the driver in the evidence directory unless `CHECK_STATES_DRIVER` names one built with `-tags e2e`.
The driver builds `./cmd/dispatch` and `./cmd/listener` from this checkout's `packages/envoy`, unless `CHECK_STATES_DISPATCH_BIN` and `CHECK_STATES_LISTENER_BIN` name binaries built from it.
The driver's `-states.bound` prints the sum of the selected cases' bounds, with a minimum of 30 minutes; the script passes that bound to the proof.
`CHECK_STATES_E2E_CASES` names the cases, a comma- or space-separated list; unset or empty, every case.
A case may be a group of rows, which always runs whole: the list names the group, never a row of it.
The applicability case also needs `bun`, the checkout's `node_modules`, and `LEGION_OMP_PATH` set to an absolute path to an executable Oh My Pi.

The driver runs, each as a process of its own over the run's broker: the real Envoy listener, with its GitHub webhook route on and its CI record in the bucket `envoy_ci_state`, serving on a loopback socket the driver holds for the whole run, so a restart serves on the same port;
and the real `envoy-dispatch`, on a database of its own, with its events on the broker, its delivery intake, its CI record watch, its check states settler and its CI reconcile pass running, and a GitHub App of the run's own, a client id and a key made for the run, whose every call goes to the driver's stand-in of GitHub's REST API.
It boots the whole daemon through `run` with `dispatch_url` at that Dispatch, which takes Dispatch's events off the broker.
The CI-record case uses the fake runtime; the applicability case starts a real tester under `legion worker-shim` with a scripted model stand-in.
The project and its issues are made through Dispatch's routes, and the daemon's record of each issue is seeded in testing on its open pull request.
The project's default repository is `acme/legion` when the applicability case runs and `acme/widgets` otherwise; CI-record issues explicitly name `acme/widgets` when both cases run.
Each `pull_request` and `check_run` delivery is posted to the listener's `/webhook/github`, signed as GitHub signs one, and what GitHub holds of each head is told to the stand-in.
The applicability driver writes results and its test handoff through the real `dispatch` command under the tester's registered session.
The applicability case starts a real merge-window worker over local git origins, and uses a broker and GitHub stand-in for the bot's land-mode writes.
It reads each state as Dispatch's outbox publishes it on `notifications.dispatch.issue.<key>.…`, each settlement as the listener publishes it on `notifications.github.acme.widgets.pr.<n>.checks`, Dispatch's `check_states`, the CI record's bucket, and what the daemon holds (its store's `HeadStates`, and its engine's `workflow: a check state is held`).

For `ci-results-from-record`, the stand-in logs each request with what made it, read off the credential it carries: an App JWT is Dispatch's App (an installation lookup or a token mint), the daemon's workflow token is the daemon's own read, and each installation token it mints is one of Dispatch's two App clients'.
A minted token is the CI reconcile pass's once the stand-in has seen it list the runs of the CI-results workflows, which that pass alone lists, in every pass; the driver waits for that listing before any case drives a head.
Every other minted token is the client of Dispatch's API, the one GitHub client the check states settler could reach, and a read of a commit's check runs, check suites or statuses made with it is attributable to state settlement: the stand-in answers it 500 and logs it so.
The listener is given no GitHub address and reads nothing from GitHub.

Two inputs differ from a deployment's, so a row sees in minutes what a deployment sees in days.
The CI record's bucket is made before the listener starts with an age limit of three minutes in place of seven days: the listener opens a bucket it finds as it is, and Dispatch reads the limit off it.
The `pull_request` deliveries of `former-head` and `recovered-current` carry GitHub's `updated_at` of eleven minutes ago, past the ten minutes the CI reconcile pass leaves a head's webhooks before it takes the head up.
Dispatch runs that pass at its start and every ten seconds (`DISPATCH_TEST_CI_RECONCILE_AT_START`, `DISPATCH_TEST_CI_RECONCILE_INTERVAL`); no setting touches the settler, the delivery intake or the record watch.

Each case prints `== <case>`, what it drove and read, and `ok <case>` or `FAIL <case>: <why>`; each row prints `== <row>`, what it drove and read, and `ok <row> (<n>s)` or `FAIL <row> at <assertion>: …`, and every row runs whatever an earlier one did.
`CHECK_STATES_EVIDENCE_DIR` (default a fresh directory under `TMPDIR`, kept and printed) keeps the transcript, the `nats-server`'s log, the daemon's own, Dispatch's (`dispatch.log`), the listener's (`listener.log`) and the driver's output.

