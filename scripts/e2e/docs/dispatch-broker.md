# dispatch-broker.sh

- `dispatch-broker.sh`

  every Dispatch client a Legion deployment runs writes with a token the secrets broker issued (dispatch://INFRA-4425's K2, K3 and K4), and a tool's reads go through `dispatch proxy` with one trade for each renewal of the role's token (dispatch://INFRA-4799's C2), driven against the broker's own test rig on a PostgreSQL the caller names, the real Dispatch server this checkout builds on a database of its own behind a recording proxy, and the real clients — the daemon's own Dispatch client, the `dispatch` command, and one process holding the client that command builds and the client the pi-envoy plugin builds:
  the daemon's client writes on an issue of its project and on an issue of another, a comment on each and on the other a status and its step, rating, plan and role holder records, each accepted under `DPoP`;
  a write of it whose proof names an origin outside `DISPATCH_PROOF_ORIGINS` is refused 401 `BROKER_TOKEN_PROOF_INVALID`;
  `dispatch whoami`, in a role's environment read from the launch golden `pod-with-dispatch-broker.json`, acts for the role's person and names the project its token names, and without the setting both comments carry `Bearer` and whoami runs under the shared token;
  with a role's token of its project every kind of write a role makes, through the command and through the plugin's client, three writes of the command on another project's issue, and with the daemon's token every method of the daemon's client, its replies made as the daemon's own session to a person's message and mention that the listener stand-in delivers to that session, is answered 2xx, but for its direct reply, which this Dispatch answers with its router's 404 `NO_ROUTE` under either token, since it serves no direct-reply route, while with a token of another project each write on the first project's objects is accepted too, but for the daemon script's step record, its rating, its experiment, its commits, its plan and its attestation, refused 403 `STEP_WRITER`, and its role holders, refused 403 `ROLE_HOLDER_FORBIDDEN`, since that token's session is no daemon's, its clear of the first project's controller, refused 403 `ROLE_HOLDER_FORBIDDEN`, since that token is neither that project's daemon's nor a person's, and its four replies, refused 403 `ACTOR_SESSION_MISMATCH`, since they name the daemon's session and that token proves another, and an upload into another session's conversation is refused 403 `SESSION_SCOPE`;
  and `TestATmuxArchitectPaneSetsItsTriageChildToTodoAsItsOwnSession`, under the tmux runtime with `dispatch_token_broker` on a tmux server of its own: the managing architect's pane runs `dispatch issue-update --status todo` on a triage child of its Legion root in a project under Dispatch's parent-status rule, and Dispatch accepts it as the pane's own session, which the daemon registered at the broker with a key of the pane's own; the same move with the shared bearer is refused 403 `STATUS_WRITE_NOT_PERMITTED`, and with another pane's key the broker trades nothing;

- with `LEGION_E2E_TOKEN_RENEWAL=1`, in place of those, the three long-lived clients write over three lifetimes of a 420 s token with no restart, and once their pod's token is one the broker refuses for good they stop with the broker's refusal and send Dispatch nothing, which takes about fifteen minutes;
  and with `LEGION_E2E_PROXY=1`, alone, in place of all of those and of the `LEGION_E2E_TOKEN_RENEWAL=1` run, `TestTheProxyServesAToolRunWithOneTradeForEachRenewal` runs `dispatch proxy` in a role's environment with a Python standard-library client over its unix socket for 480 s, longer than two renewal periods, 420 s, of a 420 s token: a file's version reads back with the bytes uploaded, one comment POST sent twice under one `Idempotency-Key` is answered 201 both times and replayed the second, the client makes at least 2,000 requests and each read is answered 200, and the trades, counted as distinct tokens at the recording proxy, are exactly 3, the second and the third each traded at the half life of the one before, at most 1 + T / (L - 300) and the count the proxy's exit line names, while the same proxy without `DISPATCH_TOKEN_BROKER` exits 2 and runs no command, which takes about nine minutes past the rig's start.
  Each test writes its tables to `TMPDIR` and logs their path.
  Each test the mode selects must print its own `--- PASS` line, which [`lib/go-tests-passed.sh`](./lib/go-tests-passed.md#libgo-tests-passedsh) reads, and a run whose go test exits 0 fails naming each test that printed none, since a skipped test and a `-run` that matches no test exit 0 too.
  go test's output is kept in a file under `TMPDIR`, whose path the run prints before go test starts.
  The Envoy listener and GitHub are stand-ins that know no session and no installation, but for one role, whose holder the listener names as the daemon's own session.
  No test request reaches a cluster or a deployed instance of the broker, Dispatch or GitHub.

For `scripts/red-at-base.sh`, the script prints `== <test>` for each test the mode selects before go test starts, and after go test `ok <test>` for each that printed its own `--- PASS` line or `FAIL <test>: <why>` for each that did not.

The script needs `bun`, `go`, `psql`, `python3` and `tmux` on `PATH`, and fails before it starts anything when one is missing.

`bazel test //scripts:dispatch_broker_test` runs the daemon, controller and tmux-pane cases in separate tests.
The broker clients and Dispatch command arrive as built bundles, and the tests use their declared PostgreSQL and JetStream services.
Run the script directly to include `TestARoleWritesEveryKindWithItsOwnToken`.

[`require_loopback_env`](./lib/loopback-dsn.md#libloopback-dsnsh) reads `LEGION_TEST_PG_DSN` by its variable name.
The test child receives `BROKER_TEST_DATABASE_URL` and inherits `LEGION_TEST_PG_DSN` in its environment.
Both variables hold the DSN.

No process argument contains the DSN.
The export function disables xtrace only for the export.
The rest of the script keeps the caller's tracing setting.
`bash -x` prints no DSN credentials.

## Marked writes and request addresses

`TestARoleWritesEveryKindWithItsOwnToken` runs `daemonScript` with the daemon's project P token, then with the project Q control token.
In each invocation, the script calls `SetStatusAt` and `SetStatusMarked`.
Each marked write uses a fresh UUID, key round 0 and the sequence from a fresh `IssueRow` read.
`HandOver` uses another fresh `IssueRow` read after the marked write.

The request tables and the control's address check classify `/api/v1/` and `/api/v2/` paths by the same resource and project rules.

## Held reports of a tmux pane's bearer

`TestAPaneBearerProvesNoBridgeSessionToHeldReports` runs only with `LEGION_E2E_HELD=1`, alone, in place of the default run and of the `LEGION_E2E_TOKEN_RENEWAL=1` and `LEGION_E2E_PROXY=1` runs.
The default run does not include it, and `LEGION_E2E_CONTROLLER=1` wins over it.
It answers whether a held report that `legion claude-bridge` sends with a tmux pane's `DISPATCH_TOKEN_FILE` proves the bridge's session, in a project that records proven sessions, and what the live view then shows.

The pane's file holds the deployment's shared agent token, as the copy of `dispatch_token_file` the daemon writes for every pane does.
The control is the pod's credential: the bridge under `DISPATCH_TOKEN_BROKER=1` trades its role's pod identity at the broker for a token naming its session.
The session is one of project P's, since P's daemon publishes it as the implementer of P's issue under its broker token.
The rig's listener lists the session as live, so the live view's state read lists it.
The attempt is a person's direct message to the session, written as sent straight into Dispatch's tables: the rig's listener takes no send.

After each report the test reads the session's `session_holds` row and the attempt's `held_reason`.
It also makes the live view's two reads as the person, as the web app makes them:

- `GET /api/v1/agents/states?id=<session>`: its `held_count` and `held_reason` draw the session line while the count is positive and a reason is set.

- `GET /api/v1/agents/<session>/messages`: the attempt's `held_reason` draws its held line.
  The test requires the attempt to read as sent, with no reply, receipt, withdrawal or reply reason, so the view draws that line exactly when `held_reason` is set.

With P's `proven_sessions` on:

- `legion claude-bridge`, built from the checkout, runs behind a stand-in Claude Code under each credential.
  Each of its held reports with the pane's bearer is refused 403 `HELD_NOT_PROVEN`, and the bridge prints that refusal on the pane.
  Each of its held reports with the broker's token is answered 200.

- The bridge's bodies for the session's held count, 4 and a clear, and for the attempt's hold, held and a clear, are posted under each credential to `POST /api/v2/agents/{session_id}/held-reports` and `POST /api/v2/messages/{id}/deliveries/{attempt}/held-reports`.
  The pane's posts are refused 403 `HELD_NOT_PROVEN` and leave the `session_holds` row and the attempt's `held_reason` as they were.
  While only the pane has reported, the live view shows no session line and no held line.
  After a broker report the pane cannot clear it either.
  The broker's count and hold are stored, the live view shows the session line and the attempt's held line, and the broker's clears remove both.

With `proven_sessions` off, the pane's count and hold are stored and shown, its clears remove them, and the bridge's own reports are answered 200.
The test writes each report, its credential, the stored state after it and the two live view lines to a table under `TMPDIR`, and prints the table in go test's output.

## Held reports under each credential, M1's decisions and the rollout

`LEGION_E2E_HELD=1` runs four more tests beside it.
Each runs `legion claude-bridge` built from the checkout behind the stand-in Claude Code.
A waiting line on the bridge's inbox announces a person's Send undecided, which the bridge reports held `undecided_input` with its session's count until the line's connection closes.
A journal seeded with one `withdrawn` record of a Send the session accepted makes the bridge post that withdrawal's reply when its journal opens (the mirror gap).

- `TestHeldReportsAndTheMirrorGapReplyUnderEachCredential`: a pod whose role is not told `DISPATCH_TOKEN_BROKER=1` reports on the shared bearer `DISPATCH_TOKEN_FILE` names, taken and shown with P's `proven_sessions` off and refused 403 `HELD_NOT_PROVEN` with no change with it on, and its mirror-gap reply is taken under both.
  Under the proof rule the pane's bearer, a person's own token and a service-account token (from `dev-oidc-issuer`, which Dispatch reads through `DISPATCH_OIDC_ISSUER`) are refused each held report, while the accept, written and reply routes take the pane's bearer.
  With the rule off the held route takes a report under each credential exactly where the accept route takes the accept, and another session's broker token is refused by both.

- `TestAnExpiredOrAnotherSessionsBrokerTokenChangesNoHoldLive`: on a broker whose tokens live two minutes, the session's token is taken, then refused 401 `BROKER_TOKEN_NOT_ACTIVE` once it has expired, and another session's token is refused 403 `ACTOR_SESSION_MISMATCH`; neither changes the hold.

- `TestHeldReportsChangeNoRecoveryReceiptOrGoneDeadlineDecisionLive`: with `ENVOY_SESSION_GONE_HORIZON=60s`, the recovery, the written receipt and the gone deadline of a held Send answer and store what they do for a Send with no report, held fields apart.

- `TestHeldReportsRollOutBehindDispatch`: main's bridge behind the checkout's Dispatch makes no held report and changes nothing; main's Dispatch answers the checkout's bridge 404, which the bridge sends again and names once; and once the checkout's Dispatch replaces main's on the same database, the newest state shows within 30 s.
  It runs main's builds, which `LEGION_E2E_HELD_BASE_DISPATCH` and `LEGION_E2E_HELD_BASE_LEGION` name, else builds the script makes from the merge base of main and `HEAD` (`BASE_COMMIT` replaces it) and removes.
