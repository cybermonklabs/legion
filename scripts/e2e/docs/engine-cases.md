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

Use `scripts/e2e/engine-cases.sh engine-events --source <checkout>` with Go and the [single-node rig inputs](single-node-acceptance.md). The command uses the rig daemon's broker identity, not the driver's. The evidence directory retains the command's JSON Lines and the NATS control: the daemon's NATS user and the monitor receive the same event ID, while the equivalent daemon user without the engine subscription grant gets a permission error.

Run `scripts/e2e/engine-cases.sh v-engine-wait-order` with `LEGION_TEST_PG_DSN` to check that a session fact wakes the matching wait before its deadline.
A session fact wait names a work request and a session state, for example `{"type":"session.fact_recorded","request_id":"00000000-0000-4000-8000-000000000031","state":"running"}`.
The daemon reads its own session attempt of that request in the wait's run: the wait wakes when the request's current attempt holds that state, and for `running` while that attempt holds its receipt and has not ended.
The command prints a verdict for each expected test row and does not pass if a row is missing.
