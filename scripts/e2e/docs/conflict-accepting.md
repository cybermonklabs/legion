# conflict-accepting.sh and conflict-retro.sh

- `conflict-accepting.sh` and `conflict-retro.sh`

  an outstanding forward merge lands after the reviewer's approval while the issue stands in `accepting` or `retro`, driven through the live daemon's GitHub envelopes, HTTP routes and worker stream;
  the reviewer first takes its conflict hold, proving its topic is reachable, then takes no message or task after the landing;
  in `accepting`, CI's settlement tells the architect the merged head, and after `retro` the merger's start task names that head

```sh
LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
  bash scripts/e2e/conflict-accepting.sh
LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
  bash scripts/e2e/conflict-retro.sh
```

These proofs land an outstanding forward merge after the reviewer's approval, in `accepting` and in `retro` respectively.
They use the same prerequisites, loopback database, private broker and external-service stand-ins as [`conflict-merger.sh`](./conflict-merger.md#conflict-mergersh), through `lib/live-daemon-proof.sh`.
Each runs one named test in `internal/daemon/conflict_after_review_live_test.go` with `-tags e2e`.
The driver seeds an implementing issue, then drives the implementer's completion, the tester's pass and the reviewer's task through the daemon.
A push onto the base confirms a conflict in two reads a minute apart while a required check is not green, asking the implementer for a forward merge and telling the reviewer to hold.
The reviewer's approval moves the issue to `accepting` before that merge lands.
The retro proof also drives the architect's sign-off before the landing.

Both assert that the landing keeps the phase, records the merged head, sends nothing to the reviewer's role topic or live connection, and logs no review request.
The earlier delivery of the hold to that reviewer is the observation's positive control.
In `accepting`, a CI settlement tells the architect the merged head before it signs off.
Both then complete retro and read a merger start task that names the merged head.
Running the same driver on code that still asks for a review at a landing fails at the reviewer-message assertion.

Both also read the two lines the daemon writes for its conflict decisions as its production handler writes them, as JSON (`internal/daemon/decision_lines_live_test.go`), and hold each line to its exact keys.
Each expected value comes from the seed, the drive, a line the daemon wrote beside it for the same event, or the record read back from the store, and never from the line under test.
Before the technical handoff they read the line `workflow: the conflict rule was evaluated` of the confirming read in `reviewing`: its `read` as the read's own line names it, `rules` that require `ci` and no current head, no check run and nothing green, the head held conflicting, the reviewer's row as the store holds it, and `why` `none`.
After the handoff they read the line of the first read that evaluates the rule, with the reviewer's `handoffRecord` and `handoffCommit` as its phases row holds them, no merge forward yet, and the `why` the line `workflow: merge forward asked` names, `required-check-not-green`.
That line's reviewer also names the `decision` the technical handoff left waiting for a decisive read, its `deferredStuck` naming that handoff at the conflicting head, which the same read's transaction consumes after the evaluation, so the row read back after it holds none.
At every move they read one `workflow: the conflict state at a phase entry` stamped with the time of the move's `workflow: phase changed` line, with the entry the move raised for the role that works the phase it entered and the merge forward the record holds at that move: the implementer's ask, not landed, at the move into `accepting`, and that ask landed at the merged head at the move into `merging`.
Over the whole run they read one conflict rule line for each read that evaluates the rule and none at a move, and one phase-entry line for each move.

`CONFLICT_ACCEPTING_EVIDENCE_DIR` and `CONFLICT_RETRO_EVIDENCE_DIR` keep each script's transcript, proof output, broker log and daemon log; each defaults to a fresh temporary directory that the script prints.
`LEGION_E2E_NATS_BIN` can name an existing `nats-server`; otherwise the shared harness installs its pinned version.
