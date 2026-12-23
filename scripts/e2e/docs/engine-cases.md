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

`legion engine events --project <KEY> --after <sequence>` reads one page of Dispatch's typed events. `--config` selects the file with the Dispatch URL and project settings. The caller's `AGENT_SECRETS_URL`, `AGENT_SECRETS_MACHINE_IDENTITY`, and identity-specific token variables supply the machine identity; Dispatch accepts the broker proof for that project's daemon session, not a bearer token.
Use the last printed event's `event_seq` to read the next page.
The command prints one event per line and exits non-zero without printing the page if an event cannot be decoded.

`legion engine snapshot --project <KEY>` uses the same daemon identity. Its JSON includes the current project state and the `watermark`, the last event sequence that state includes. An incomplete snapshot does not print a watermark.

Use `scripts/e2e/engine-cases.sh engine-events --source <checkout>` with the [single-node rig inputs](single-node-acceptance.md) to check that path. The rig sets its own daemon identity for the command; it does not use the driver's identity. The evidence directory retains the command's JSON Lines and the NATS control: the daemon and monitor receive the same status event, while the equivalent daemon user without the engine subscription grant gets a permission error.

The recovery cases use scratch Dispatch, PostgreSQL and a NATS daemon credential:

- `v-engine-replay` checks boot recovery, publication after Dispatch restarts, and a dropped status event followed by a different issue's event. Add `--control skip-snapshot-after-gap` to make the last check fail on the stale issue.
- `feed-burst` requires the server to acknowledge all 35,256 check changes on each subject and measures how fast an unrelated eligibility change reaches the daemon.
- `v-engine-request-answer` queues a request with the tagged `legion engine request` command, then drops its reply after Dispatch commits. A retry must return the one saved answer, and a stale request must queue one architect notice. `--control skip-request-ledger` removes the saved answer from scratch Dispatch after the first commit, so the same request records a second answer and the case fails.
- `v-engine-run-epoch` keeps an old process alive across a disconnected stop and return. It checks that the daemon refuses its late receipt and stops that process. `--control skip-receipt-epoch` lets the late receipt return without a refusal.
- `backlog-return` starts an A1 issue's two open tasks again at their previous steps. `--control park-old-cursor` leaves their cursors on the old run.

## Daemon fault controls

Build the daemon for the scratch rig with `go build -tags enginefault ./cmd/legion` from `packages/daemon`. A build without `enginefault` ignores these settings.
Set `LEGION_ENGINEFAULT_POINT` in the daemon's environment to select one point in a case that calls it:

- `after-intent`, `after-grant-commit`, `after-receipt`, `after-request-commit`: the daemon prints the point and exits with status 86 without running its deferred cleanup. Restart without the setting to test recovery.
- `skip-release-drain`: the case suppresses the release drain.
- `refuse-lost-role-at-apply`: the case exercises the negative control that rejects a missing role when the plan is applied, rather than when that role is due.
- `skip-snapshot-after-gap`: the daemon applies the next event without reconciling its missing predecessors.

To simulate a lost event, set `LEGION_ENGINEFAULT_DROP_EVENTS` to a type and count, such as `issue.status_changed:1`. That daemon acknowledges the specified number of matching deliveries without applying them. Pair this with `skip-snapshot-after-gap` to test that the replay check detects stale state.

Set `LEGION_ENGINEFAULT_HOLD_ANSWER` to a request kind, such as `architect_authority`, to withhold the first matching answer in that daemon process. Other kinds and later answers are not held.
