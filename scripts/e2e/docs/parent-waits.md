# parent-waits.sh

`parent-waits.sh` runs the daemon against a PostgreSQL database and a fresh NATS broker per case.
The Go tests seed an implementing parent and drive child observations through the Dispatch and GitHub stand-ins.

```sh
bazel test //scripts:parent_waits_released_and_closed_test //scripts:parent_waits_held_boot_test
```

`bash scripts/e2e/parent-waits.sh --list-parts` lists the parts.
Pass a part as the sole argument to run it by hand, or omit the argument to run both.
Running by hand requires `go`, `awk`, `python3`, and `LEGION_TEST_PG_DSN` for a PostgreSQL server on loopback.
Set `LEGION_E2E_NATS_BIN` to use an existing `nats-server` executable.
Bazel supplies the database, broker and Go driver and gives each part a 60-second deadline.
The script compares `PARENT_WAITS_DECLARED_PARTS` from Bazel with its matrix and exits 2 when the lists differ.

| Part | Case | What the driver asserts |
| :--- | :--- | :--- |
| `released-and-closed` | `TestParentWaitsLive` | The released child moves the parent to `awaiting_children` and releases its slot. The worker and architect receive notices. The implementer's completion after the release is refused (`HANDOFF_NO_RUN`: its claim serves no imported launch) and the parent stays in `awaiting_children` with no slot. |
| `released-and-closed` | `TestAClosedChildThatIsATreeOfItsOwnMovedToInProgressKeepsItsParentLive` | A person's move of a closed child that was a tree of its own to `in_progress` without a Legion label leaves the parent's work and durable outbox history undisturbed before and after the child's event. |
| `held-boot` | `TestAnEqualSequenceTodoListingOfAClosedOwnTreeChildKeepsItsParentLive` | An already-applied `todo` at the same sequence in the boot listing cannot replace the child's recorded close or disturb the parent's work. |

The script runs `TestParentWaitsTemplate` once per invocation.
It creates a connection-disabled database template and drops it after the case runner returns.
Each case gets its own database cloned from the template and its own driver process.
The `equal-sequence-todo` case gives the Go driver a five-minute deadline when run by hand.
With Go test wrapping enabled, Bazel receives one JUnit report for the selected cases.
The script records the required case names before it starts them, so a missing case fails the report.

`PARENT_WAITS_EVIDENCE_DIR` defaults to a fresh directory under `TMPDIR`.
It holds `transcript.log`, the template and case output in `cases.log`, and the selected case directories `released-child/`, `closed-root-child/`, and `equal-sequence-todo/`.
Each case directory holds its transcript, `nats.log`, `daemon.log` and `proof.log`.

## Negative controls

Run each mutation separately with the same fixture.
A control must reach its named assertion and exit nonzero there.

- Make `record.ChildOpen` return false for every child.
  In `released-child`, the check for the ended-phase message fails after the architect releases the child.

- In `record.ChildOpen`, move the `ClosedByItsRecord` branch above the own-tree branch.
  In `closed-root-child`, the assertion that a newer observation leaves the parent's work unchanged fails before the child's event.

- For `equal-sequence-todo`, the regression is a boot listing that re-admits the closed child at its already-applied sequence.
  `applyListed` requires both a newer event sequence and proof of a status move before it re-admits from this listing.
  A control that admits that listing must reach the child-state assertion starting `equal-sequence todo listing re-admitted the committed close of own-tree child`, before the separate parent-work assertion.

## Related tests

`packages/daemon/internal/record/closed_child_backlog_test.go` covers a child's move to backlog or triage before the event applies.
`packages/daemon/internal/daemon/boot_listing_write_test.go` covers selecting the author of a child's newest status change, reading history across an event page boundary, and retrying a listing after a server error.
Its boot and retry edit cases also check that a newer title edit cannot replay a person's already-applied move.
