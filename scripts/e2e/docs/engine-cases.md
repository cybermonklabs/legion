# engine-cases.sh

Run `scripts/e2e/engine-cases.sh --list` to list the daemon cases available in this checkout.
Each daemon case is a shell file directly under `scripts/e2e/engine-cases/`.
Additional arguments go to the selected case.
Live cases use the [single-node rig](single-node-acceptance.md) and its operator session, services and test repository.

Run `scripts/e2e/engine-cases.sh dispatch/tap-control` or `scripts/e2e/engine-cases.sh --tier dispatch tap-control` for the same Dispatch-only proof.
The launcher passes through the proof's verdict and exit status; the [Dispatch proof guide](engine-contract.md) gives its prerequisites and evidence files.
Only the combined launcher is in the proof inventory, under `elsewhere`.

`engine-cases.sh a2-mode-probe --source <legion binary> --issue <rig issue>` reads the issue's mode through `legion engine view`.
Run it in the rig directory so the binary reads that rig's `legion.yaml`.
A matching A2 fact prints `PASS`, an observed different mode prints `FAIL`, and an unreadable or missing fact prints `UNKNOWN` and exits 3.
An old Legion build that lacks `legion engine view` therefore cannot give a passing result.

`legion engine events --project <KEY> --after <sequence>` reads one page of Dispatch's typed events.
`--config` selects the file with the Dispatch URL and project settings.
The caller's `AGENT_SECRETS_URL`, `AGENT_SECRETS_MACHINE_IDENTITY`, and identity-specific token variables supply the machine identity;
Dispatch accepts the broker proof for that project's daemon session, not a bearer token.
Use the last printed event's `event_seq` to read the next page.
The command prints one event per line and exits non-zero without printing the page if an event cannot be decoded.

`legion engine snapshot --project <KEY>` uses the same daemon identity.
Its JSON includes the current project state and the `watermark`, the last event sequence that state includes.
An incomplete snapshot does not print a watermark.

Use `scripts/e2e/engine-cases.sh engine-events --source <checkout>` with Go and the [single-node rig inputs](single-node-acceptance.md).
The command uses the rig daemon's broker identity, not the driver's.
The evidence directory retains the command's JSON Lines and the NATS control:
the daemon's NATS user and the monitor receive the same event ID, while the equivalent daemon user without the engine subscription grant gets a permission error.

The recovery cases use scratch Dispatch, PostgreSQL and a NATS daemon credential:

- `v-engine-replay` checks boot recovery, forced Dispatch exit after authority commit, and a dropped stop and return followed by another issue's event.
  A later applied event is the barrier for reading the pre-watermark snapshot.
  `--control skip-snapshot-after-gap` leaves the daemon on the old run;
  `--control omit-retained-publication` leaves the committed authority fact readable but removes the publisher's obligation.

- `feed-burst` requires the server to acknowledge all 35,256 check changes on each subject.
  It moves another issue from `todo` to `backlog`, through Dispatch's status route, and requires the committed fact to apply within 10 seconds.
  A second burst moves that issue back to `todo`.
  The ordinary issue subject must not reach the engine consumer.
  The misplaced checks keep their `check.state_changed` type on an engine subject with a different suffix, so the decoder must ignore them.
  Those check deliveries must cause no Dispatch HTTP request or database statement.
  For the historical arm, run `engine-cases.sh feed-burst --legacy-main CHECKOUT` with a clean checkout at `278819222ed235d50d43111bb5c9085935f38617`, Go, Git, `jq`, and `LEGION_TEST_PG_DSN` pointing to private scratch PostgreSQL with the Dispatch extensions.
  It starts scratch Dispatch and private JetStream, so it needs no single-node rig.
  It commits the same unrelated `todo` to `backlog` status change, then publishes its stored event behind 35,256 check changes.
  It reads the daemon's recorded status and the consumer's acknowledgement floor at the status event read.
  `FAIL` (exit 1) requires a delay over 10 seconds and proof that the status applied after the burst drained.
  `--control omit-legacy-update` stores the status change without publishing it, so even a fully drained burst reports `UNKNOWN` (exit 3).
  `ENGINE_CASE_EVIDENCE_DIR` selects the parent directory for the replay log.

- `v-engine-request-answer` loses keyed status and stop replies after commit and retries the original sequence and key.
  It also checks the tagged `legion engine request` authority grant and the answer received by the requester.
  `--control omit-status-answer` removes the recovery answer for the status request.
  `--control skip-request-ledger` removes the saved authority answer and fails when the requester cannot recover that committed answer.

- `v-engine-run-epoch` holds an old A1 worker connection and process before its first ready request, across a disconnected stop and return.
  `--control skip-receipt-epoch` lets that connection take its queued work.
  The current A1 connection takes work through the same receipt route.
  The A2 case reads a pull request finalized during the stop, reads it again as the next architect, refuses a separate request from the old epoch, and checks that the current worker reads its runtime instructions and records its ready receipt.

- `backlog-return` drives the queued start for each of an A1 issue's open tasks and reads the first work sent to each new worker.
  `--control park-old-cursor` leaves the task cursors on the old run.

An omission counts as `FAIL` (exit 1) only when the selected case reports the omission's own failure.
Missing observations and other failures of an omission run report `UNKNOWN` (exit 3).

## Backlog writer freeze

`backlog-freeze --source CHECKOUT [--no-freeze]` uses the single-node model and App inputs, with `SINGLE_NODE_REPOSITORY=OWNER/REPO` naming the test repository.
The candidate must contain the run-epoch stop.
The test needs an empty native queue on `main`, a required `gate` check, and a singleton merge wait of at least two minutes.
It checks that no other pull request to `main` is open before it enqueues its disposable fixture.
Teardown removes only that fixture's queue entry and branch.
It records the person CLI move, the Dispatch commit time, both writers and claim reads, the saved-work store, and the native queue entry.
`--no-freeze` builds the same source with only the pane writer drain removed.
Its expected exit is 1 with late detached writes and all other checks holding.
Exit 3 means the fixture could not establish the observation, for example another entry joined the queue or the fixture merged.

## Daemon fault controls

Build the daemon for the scratch rig with `go build -tags enginefault ./cmd/legion` from `packages/daemon`.
A build without `enginefault` ignores these settings.
Set `LEGION_ENGINEFAULT_POINT` in the daemon's environment to select one point in a case that calls it:

- `after-intent`, `after-receipt`, `after-request-commit`: the daemon prints the point and exits with status 86 without running its deferred cleanup.
  Restart without the setting to test recovery.

- `skip-snapshot-after-gap`: the daemon applies the next event without reconciling its missing predecessors.

- `skip-receipt-epoch`: the late process passes the receipt fence.

- `park-old-cursor`: returned A1 work keeps the task cursor's old epoch.

To simulate a lost event, set `LEGION_ENGINEFAULT_DROP_EVENTS` to a type and count, such as `issue.status_changed:1`.
That daemon acknowledges the specified number of matching deliveries without applying them.
Pair this with `skip-snapshot-after-gap` to test that the replay check detects stale state.

Set `LEGION_ENGINEFAULT_HOLD_ANSWER` to a request kind, such as `architect_authority`, to withhold the first matching answer in that daemon process.
Other kinds and later answers are not held.
