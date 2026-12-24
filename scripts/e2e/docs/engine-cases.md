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

| Case | Inputs and evidence |
| --- | --- |
| `backlog-freeze --source CHECKOUT [--no-freeze]` | Run with the single-node model and App inputs and `SINGLE_NODE_REPOSITORY=OWNER/REPO` naming the test repository. The candidate must contain the run-epoch stop. The test needs an empty native queue on `main`, a required `gate` check, and a singleton merge wait of at least two minutes. It checks that there are no other open pull requests to `main` before enqueueing; it removes only its own fixture entry. It records the person CLI move, the Dispatch commit time, both writers and claim reads, the saved-work store and the native queue entry. `--no-freeze` builds the same source with only the pane writer drain removed; its expected exit is 1 with late detached writes and all other checks holding. Exit 3 means the fixture could not establish the observation, for example another entry joined the queue or the fixture merged. |
