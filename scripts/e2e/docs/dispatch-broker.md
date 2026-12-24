# dispatch-broker.sh

- `dispatch-broker.sh`

  checks three live scenarios against the secrets broker's test rig, a real Dispatch server with its own database, and the real daemon and command clients:
  the daemon's client writes on an issue of its project and on an issue of another, on the other a status and its step, rating, plan and role holder records, each accepted under `DPoP`;
  a write of it whose proof names an origin outside `DISPATCH_PROOF_ORIGINS` is refused 401 `BROKER_TOKEN_PROOF_INVALID`;
  `dispatch whoami`, in a role's environment read from the launch golden `pod-with-dispatch-broker.json`, acts for the role's person and names the project its token names, and without the setting whoami runs under the shared token;
  a project controller's registered session can set Priority 0, while a replaced controller cannot;
  and `TestATmuxArchitectPaneSetsItsTriageChildToTodoAsItsOwnSession`, under the tmux runtime with `dispatch_token_broker` on a tmux server of its own: the managing architect's pane runs `dispatch issue-update --status todo` on a triage child of its Legion root in a project under Dispatch's parent-status rule, and Dispatch accepts it as the pane's own session, which the daemon registered at the broker with a key of the pane's own; the same move with the shared bearer is refused 403 `STATUS_WRITE_NOT_PERMITTED`, and with another pane's key the broker trades nothing;

- with `LEGION_E2E_TOKEN_RENEWAL=1`, in place of those, the three long-lived clients write over three lifetimes of a 420 s token with no restart, and once their pod's token is one the broker refuses for good they stop with the broker's refusal and send Dispatch nothing, which takes about fifteen minutes;
  and with `LEGION_E2E_PROXY=1`, alone, in place of all of those and of the `LEGION_E2E_TOKEN_RENEWAL=1` run, `TestTheProxyServesAToolRunWithOneTradeForEachRenewal` runs `dispatch proxy` in a role's environment with a Python standard-library client over its unix socket for 480 s, longer than two renewal periods, 420 s, of a 420 s token: a file's version reads back with the bytes uploaded, one comment POST sent twice under one `Idempotency-Key` is answered 201 both times and replayed the second, the client makes at least 2,000 requests and each read is answered 200, and the trades, counted as distinct tokens at the recording proxy, are exactly 3, the second and the third each traded at the half life of the one before, at most 1 + T / (L - 300) and the count the proxy's exit line names, while the same proxy without `DISPATCH_TOKEN_BROKER` exits 2 and runs no command, which takes about nine minutes past the rig's start.
  Each test writes its tables to `TMPDIR` and logs their path.
  Each test the mode selects must print its own `--- PASS` line, which [`lib/go-tests-passed.sh`](./lib/go-tests-passed.md#libgo-tests-passedsh) reads, and a run whose go test exits 0 fails naming each test that printed none, since a skipped test and a `-run` that matches no test exit 0 too.
  go test's output is kept in a file under `TMPDIR`, whose path the run prints before go test starts.
  The Envoy listener and GitHub are stand-ins that know no sessions or installations.
  No test request reaches a cluster or a deployed instance of the broker, Dispatch or GitHub.

For `scripts/red-at-base.sh`, the script prints `== <test>` for each test the mode selects before go test starts, and after go test `ok <test>` for each that printed its own `--- PASS` line or `FAIL <test>: <why>` for each that did not.

The script needs `bun`, `go`, `psql`, `python3` and `tmux` on `PATH`, and fails before it starts anything when one is missing.

`bazel test //scripts:dispatch_broker_test` runs the daemon, controller and tmux-pane cases in separate tests.
The Dispatch command is a built bundle, and the tests use their declared PostgreSQL and JetStream services.

[`require_loopback_env`](./lib/loopback-dsn.md#libloopback-dsnsh) reads `LEGION_TEST_PG_DSN` by its variable name.
The test child receives `BROKER_TEST_DATABASE_URL` and inherits `LEGION_TEST_PG_DSN` in its environment.
Both variables hold the DSN.

No process argument contains the DSN.
The export function disables xtrace only for the export.
The rest of the script keeps the caller's tracing setting.
`bash -x` prints no DSN credentials.
