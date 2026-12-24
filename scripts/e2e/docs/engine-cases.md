# engine-cases.sh

Run `scripts/e2e/engine-cases.sh --list` to list the daemon cases available in this checkout.
Each daemon case is a shell file directly under `scripts/e2e/engine-cases/`.
Additional arguments go to the selected case.
Live cases use the [single-node rig](single-node-acceptance.md) and its operator session, services and test repository.

Run `scripts/e2e/engine-cases.sh architect-a2-e4 --source CHECKOUT` to check keyed conversations, cancellation and late reports, an architect's wait for a person, sub-owner startup, and acknowledged handover.
The child starts after its parent changes in Dispatch. Its first worker must report the work from the new parent's selected plan; the same check rejects the distinct text from the former parent's plan.
The subset case matches the original task's request, attempt and report in the source and claimant records while the source worker continues its separate task.
The handover case restarts Dispatch on the same socket before and after transfer, then observes the original worker's completion and the retained branch.
Use separate GitHub Apps for implementation and review so the preparation-step check can distinguish who opened and who approved its pull request.
The case records Dispatch and daemon reads in the single-node rig's evidence directory.

Run `scripts/e2e/engine-cases.sh dispatch/tap-control` or `scripts/e2e/engine-cases.sh --tier dispatch tap-control` for the same Dispatch-only proof.
The launcher passes through the proof's verdict and exit status; the [Dispatch proof guide](engine-contract.md) gives its prerequisites and evidence files.
Only the combined launcher is in the proof inventory, under `elsewhere`.

`engine-cases.sh a2-mode-probe --source <legion binary> --issue <rig issue>` reads the issue's mode through `legion engine view`.
Run it in the rig directory so the binary reads that rig's `legion.yaml`.
A matching A2 fact prints `PASS`, an observed different mode prints `FAIL`, and an unreadable or missing fact prints `UNKNOWN` and exits 3.
An old Legion build that lacks `legion engine view` therefore cannot give a passing result.

`legion engine events --project <KEY> --after <sequence>` reads one page of Dispatch's typed events.
`--config` selects the file with the Dispatch URL and project settings.
The caller's `AGENT_SECRETS_URL`, `AGENT_SECRETS_MACHINE_IDENTITY`, and identity-specific token variables supply the machine identity.
Dispatch accepts the broker proof for that project's daemon session, not a bearer token.
Use the last printed event's `event_seq` to read the next page.
The command prints one event per line and exits non-zero without printing the page if an event cannot be decoded.

Use `scripts/e2e/engine-cases.sh engine-events --source <checkout>` with Go and the [single-node rig inputs](single-node-acceptance.md).
The command uses the rig daemon's broker identity, not the driver's.
The evidence directory retains the command's JSON Lines and the NATS control: the daemon's NATS user and the monitor receive the same event ID, while the equivalent daemon user without the engine subscription grant gets a permission error.

Run `scripts/e2e/engine-cases.sh v-engine-wait-order` with `LEGION_TEST_PG_DSN` to check that matching engine events wake registered waits before their deadlines and unrelated events do not.
Use `--person-answer` to have a scratch Dispatch commit a person's answer between declaring and checking the architect's wait.
Use `--test-first` to apply a real child's status change before declaring the wait, then check readiness after declaration.
The control must print `FAIL`: the wait has not seen a child status change since it was declared.

Run `scripts/e2e/engine-cases.sh engine-first-turn-receipt` with the same test database to check that a launch without a receipt sends no work.
Run `scripts/e2e/engine-cases.sh engine-launch-receipt-recovery` to check that boot adopts a process of an unreceipted attempt, a lost reply retries with the same receipt ID, and each receipted attempt gets one first turn.
These cases do not crash a live daemon.
