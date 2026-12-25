# check-states.sh

- `check-states.sh`

  The real listener, Dispatch and daemon run against a local database and broker, with a GitHub stand-in.
  The [case documents](./check-states/) describe each case, its rows and its controls.

```sh
LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
  [LEGION_OMP_PATH=/path/to/omp] [LEGION_E2E_NATS_BIN=<nats-server>] [CHECK_STATES_E2E_CASES=<case>[,<case>...]] \
  bash scripts/e2e/check-states.sh     # → "check states e2e: PASS in <n>s (evidence: <dir>)", exit 0
```

Runs on any Linux host with `go`, `git`, `tmux`, `jj` 0.38 or later (the daemon's boot refuses to start without them), `awk`, and `python3` with libpq (for [`lib/loopback-dsn.py`](./lib/loopback-dsn.md#libloopback-dsnpy)) — no Docker, no cluster.
`LEGION_TEST_PG_DSN` is required and means what it means for [`handoff-records.sh`](./handoff-records.md#handoff-recordssh): the driver also creates Dispatch's own database on that server, so the DSN's role must be allowed to create databases and the server must offer `pgvector`, and its host must be loopback.
The broker is the run's own, as for [`child-adoption.sh`](./child-adoption.md#child-adoptionsh).
The four checks of the run are [`lib/live-daemon-proof.sh`](./lib/live-daemon-proof.md#liblive-daemon-proofsh)'s; its `driver` check builds the driver into the run's work directory, which the run removes, unless `CHECK_STATES_DRIVER` names one built with `-tags e2e`, which the run leaves as it is.
The driver builds `./cmd/dispatch` (with `-tags testhooks`, the test server) and `./cmd/listener` from this checkout's `packages/envoy`, unless `CHECK_STATES_DISPATCH_BIN` and `CHECK_STATES_LISTENER_BIN` name binaries built from it, the Dispatch one with `go build -tags testhooks ./cmd/dispatch`.
The driver's `-states.bound` prints the sum of the selected cases' bounds, with a minimum of 30 minutes; the `driver` check reads it once the driver exists (`driver_timeout_flag`) and runs the proof under it.
`CHECK_STATES_E2E_CASES` names the cases, a comma- or space-separated list; unset or empty, every case.
A case may be a group of rows, which always runs whole: the list names the group, never a row of it.
A stack part a case starts checks the host programs it needs when it starts, and a run that starts no such part needs none of them; each case document names its parts' needs.

The driver runs, each as a process of its own over the run's broker: the real Envoy listener, with its GitHub webhook route on, its CI record in the bucket `envoy_ci_state`, and its copy of each CI delivery on `ENVOY_CI_COPIES` with a receipt of each copy on `ENVOY_CI_RECEIPTS` (`ENVOY_GITHUB_CI_COPIES`; `fixturebuckets -ci-evidence` makes both streams before the listener starts), serving on a loopback socket the driver holds for the whole run, so a restart serves on the same port;
and the real `envoy-dispatch`, on a database of its own, with its events on the broker, its delivery intake, its CI intake, its check states settler and its delivery reconcile running, and a GitHub App of the run's own, a client id and a key made for the run, whose every call goes to the driver's stand-in of GitHub's REST API.
It boots the whole daemon through `run` with `dispatch_url` at that Dispatch, which takes Dispatch's events off the broker.
The daemon runs over the fake runtime, unless a selected case starts the tester pane: a real tester under `legion worker-shim` with a scripted model stand-in.
The project and its issues are made through Dispatch's routes, and the daemon's record of each issue is seeded in testing on its open pull request, with its spec's design gate opened.
Each case registers the fixture it needs: the project key its fixtures name, if any, the repository Dispatch files its issues in, and, for a case that starts the tester pane, the issue and pull request whose tester runs there.
The project's default repository is the first selected case's.
Each `pull_request`, `check_run`, `check_suite` and `workflow_run` delivery is posted to the listener's `/webhook/github`, signed as GitHub signs one, and what GitHub holds of each head is told to the stand-in.
A case reads each state as Dispatch's outbox publishes it on `notifications.dispatch.issue.<key>.…`, Dispatch's `check_states`, and what the daemon holds; its case document names what else it reads.

Dispatch runs with `DISPATCH_TEST_HOOKS=1` and three settings, each of which only shortens a deployment's interval or wait or runs a first pass at the start: its delivery reconcile, and so its CI repair step, runs at its start and every five seconds (`DISPATCH_TEST_RECONCILE_AT_START`, `DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL=5s`), where a deployment runs it every five minutes; and the repair's quiet and graces are two seconds (`DISPATCH_TEST_CI_OVERDUE_AFTER=2s`), where a deployment's are ten minutes and two.
A selected case's stack parts add settings of their own; no setting touches the settler or the intakes.
Before any case drives a head, the driver waits until Dispatch's `duty_passes` holds a period of its delivery reconcile (lease `delivery-reconcile`), which a leased pass records once it has run, whatever it asked GitHub; when the merge bot's land part restarts Dispatch ([`applicability`](./check-states/applicability.md), `unnamed-gates`), the row waits for a period that began after that restart.

Nothing makes the runs of `.github/workflows/ci-results.yaml` and `.github/workflows/ci-results-push.yaml`, and nothing in Dispatch reads them.
The stand-in answers a listing of those runs 404, as GitHub answers a listing of a workflow file the repository does not hold.
A row during which such a listing arrives fails at `no-ci-results-listing`, and a listing at any time fails the run.

**Negative control.**
Run against a Dispatch built with its CI-results repair restored, which lists those runs at each delivery reconcile pass once a project defaults to a repository: each row that a pass overlaps fails at `no-ci-results-listing`, and the run fails.

Each case prints `== <case>`, what it drove and read, and `ok <case>` or `FAIL <case>: <why>`; each row prints `== <row>`, what it drove and read, and `ok <row> (<n>s)` or `FAIL <row> at <assertion>: …`, and every row runs whatever an earlier one did.
`CHECK_STATES_EVIDENCE_DIR` (default a fresh directory under `TMPDIR`, kept and printed) keeps the transcript, the `nats-server`'s log, the daemon's own, Dispatch's (`dispatch.log`), the listener's (`listener.log`) and the driver's output.

