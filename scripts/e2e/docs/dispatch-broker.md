# dispatch-broker.sh

- `dispatch-broker.sh`

  every Dispatch client a Legion deployment runs writes with a token the secrets broker issued (dispatch://INFRA-4425's K2, K3 and K4), and a tool's reads go through `dispatch proxy` with one trade for each renewal of the role's token (dispatch://INFRA-4799's C2), driven against the broker's own test rig on a PostgreSQL the caller names, the real Dispatch server this checkout builds on a database of its own behind a recording proxy, and the real clients — the daemon's own Dispatch client, the `dispatch` command, and one process holding the client that command builds and the client the pi-envoy plugin builds:
  the daemon's client writes on an issue of its project and on an issue of another, a comment on each and on the other a status and its step, rating, plan and role holder records, each accepted under `DPoP`;
  a write of it whose proof names an origin outside `DISPATCH_PROOF_ORIGINS` is refused 401 `BROKER_TOKEN_PROOF_INVALID`;
  `dispatch whoami`, in a role's environment read from the launch golden `pod-with-dispatch-broker.json`, acts for the role's person and names the project its token names, and without the setting both comments carry `Bearer` and whoami runs under the shared token;
  with a role's token of its project every kind of write a role makes, through the command and through the plugin's client, three writes of the command on another project's issue, and with the daemon's token every method of the daemon's client, its replies made as the daemon's own session to a person's message and mention that the listener stand-in delivers to that session and, at the direct-reply route, to a person's direct post to a session the stand-in names replaced by that session, is answered 2xx.
  With a token of another project (project Q, where the first is project P) each write on project P's objects is accepted too, but for the daemon script's step record, its rating, its experiment, its commits, its plan and its attestation, refused 403 `STEP_WRITER`, and its role holders, refused 403 `ROLE_HOLDER_FORBIDDEN`, since that token's session is no daemon's.
  Its clear of project P's controller is refused 403 `ROLE_HOLDER_FORBIDDEN`, since that token is neither that project's daemon's nor a person's.
  Its five replies are refused 403 `ACTOR_SESSION_MISMATCH`, since they name the daemon's session and that token proves another.
  `WriteHandoff` is refused 403 `HANDOFF_FORBIDDEN`: only the issue's own-project daemon with its broker token writes its step handoff.
  `OutageJoin` and `OutageEnd` are refused 403 `PROJECT_SCOPE`: that project's outage endpoint takes that project's token.
  Its `PostNoticeComment`, whose text ends in the marker of an outbox row and which names an artifact refusal, is refused 403 `NOTICE_DAEMON_REQUIRED`, since that token's session is no daemon's.
  Task custody, launch execution, task waits, prepared-pull checks, run reports and workflow imports reject the control with 403 `RUN_REPORT_FORBIDDEN`.
  Task-form plan selection rejects it with 403 `STEP_WRITER`, checked admission with 403 `STATUS_WRITE_NOT_PERMITTED`, and verified close with 403 `CLOSE_CALLER_FORBIDDEN`.
  An upload into another session's conversation is refused 403 `SESSION_SCOPE`;
  and `TestATmuxArchitectPaneSetsItsTriageChildToTodoAsItsOwnSession`, under the tmux runtime with `dispatch_token_broker` on a tmux server of its own: the managing architect's pane runs `dispatch issue-update --status todo` on a triage child of its Legion root in a project under Dispatch's parent-status rule, and Dispatch accepts it as the pane's own session, which the daemon registered at the broker with a key of the pane's own; the same move with the shared bearer is refused 403 `STATUS_WRITE_NOT_PERMITTED`, and with another pane's key the broker trades nothing;

- with `LEGION_E2E_TOKEN_RENEWAL=1`, in place of those, the three long-lived clients write over three lifetimes of a 420 s token with no restart, and once their pod's token is one the broker refuses for good they stop with the broker's refusal and send Dispatch nothing, which takes about fifteen minutes;
  and with `LEGION_E2E_PROXY=1`, alone, in place of all of those and of the `LEGION_E2E_TOKEN_RENEWAL=1` run, `TestTheProxyServesAToolRunWithOneTradeForEachRenewal` runs `dispatch proxy` in a role's environment with a Python standard-library client over its unix socket for 480 s, longer than two renewal periods, 420 s, of a 420 s token: a file's version reads back with the bytes uploaded, one comment POST sent twice under one `Idempotency-Key` is answered 201 both times and replayed the second, the client makes at least 2,000 requests and each read is answered 200, and the trades, counted as distinct tokens at the recording proxy, are exactly 3, the second and the third each traded at the half life of the one before, at most 1 + T / (L - 300) and the count the proxy's exit line names, while the same proxy without `DISPATCH_TOKEN_BROKER` exits 2 and runs no command, which takes about nine minutes past the rig's start.
  Each test writes its tables to `TMPDIR` and logs their path.
  Each test the mode selects must print its own `--- PASS` line, which [`lib/go-tests-passed.sh`](./lib/go-tests-passed.md#libgo-tests-passedsh) reads, and a run whose go test exits 0 fails naming each test that printed none, since a skipped test and a `-run` that matches no test exit 0 too.
  go test's output is kept in a file under `TMPDIR`, whose path the run prints before go test starts.
  The Envoy listener and GitHub are stand-ins.
  The listener names the daemon's own session as the holder of one role, and names one stopped session as replaced by the daemon's own session.
  When a delivery asks for any other session, the listener answers that the session is stopped, so Dispatch settles that delivery at its first try.
  The GitHub stand-in serves one repository and installation for the document-only close fixture.
  Its default branch points at the recorded result's commit.
  No test request reaches a cluster or a deployed instance of the broker, Dispatch or GitHub.

For `scripts/red-at-base.sh`, the script prints `== <test>` for each test the mode selects before go test starts, and after go test `ok <test>` for each that printed its own `--- PASS` line or `FAIL <test>: <why>` for each that did not.

The script needs `bun`, `go`, `psql`, `python3` and `tmux` on `PATH`, and fails before it starts anything when one is missing.

`bazel test //scripts:dispatch_broker_test` runs the daemon, role, controller and tmux-pane cases in separate tests.
The broker clients and Dispatch command arrive as built bundles, and the tests use their declared PostgreSQL and JetStream services.
The PostgreSQL service is `postgres_dispatch`, which already holds Dispatch's migrated template, so each test's Dispatch starts on a copy of it and runs no migration.

[`require_loopback_env`](./lib/loopback-dsn.md#libloopback-dsnsh) reads `LEGION_TEST_PG_DSN` by its variable name.
The test child receives `BROKER_TEST_DATABASE_URL` and inherits `LEGION_TEST_PG_DSN` in its environment.
Both variables hold the DSN.

No process argument contains the DSN.
The export function disables xtrace only for the export.
The rest of the script keeps the caller's tracing setting.
`bash -x` prints no DSN credentials.

## Verified close

The own-project daemon requests verified close on a separate document-only issue whose default-branch check has a standing pass.
The proof reads back its verified disposition and confirms it has no cancellation-fold sequence.

## Commands at the same time

`TestARoleWritesEveryKindWithItsOwnToken` runs the `dispatch` commands that need no result of one another at the same time.
Each of them reaches Dispatch through a recording proxy of its own, whose origin `DISPATCH_PROOF_ORIGINS` names, so the tables tell its requests from the others'.
Every request in the tables must carry `DPoP` and an active token of the session that its client writes as.

## Keyed writes and request addresses

`TestARoleWritesEveryKindWithItsOwnToken` runs `daemonScript` with the daemon's project P token, then with the project Q control token.
In each invocation, the script calls `SetStatusAt` and `SetStatusAtKeyed`.
The keyed write uses a fresh UUID and the sequence from a fresh `IssueRow` read.
`HandOver` uses another fresh `IssueRow` read after the keyed write.

The request tables and the control's address check classify `/api/v1/` and `/api/v2/` paths by the same resource and project rules.
