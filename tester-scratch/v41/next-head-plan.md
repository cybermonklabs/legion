# Draft run-or-carry list for the pushed head, against spec v34 and Verification v41

Prepared on the implementer's unpushed `9d0199f2ee` (tree `2af9d449`). Nothing here is a result. Decide again from the pushed head's diff since `8df3c00b`, and have an independent reader qualify the list first.

| Check | Draft | Why |
| --- | --- | --- |
| `c-order` | run, all cases and all 28 controls | No earlier pass. The rule for an event that may have been sent before is new |
| `c-stream` | run | Passed at `8df3c00b` (`778054f0`). Main came in, and with it `internal/bus/stream.go`. Read main's generation again |
| `c-import` | run | Passed at `8df3c00b` (`04926880`). The merge brings Go files from the whole repository, which is what the check reads |
| `c-burst` pod test | run, with the window of 1 | `lane_batch.go`, `batch_read.go` and `publisher.go` changed |
| `c-burst` feedback pair | INFRA-7159's, at `8df3c00b` | Judge from the diff: a send of a new event on a live connection gains no lock, no request and no wait. The read of waiting events gains one subselect on `duty_holds` in the same statement. The extra statement runs only after a read that found nothing. The pair's logs must show no lost outbox connection and no batch that stopped part-way |

`c-reader-grants`, `c-reader-dump`, `c-reader-preparation` and `c-reader-code-order` are gone from v41, and so is the migration diff for INFRA-10022.

## Cases of c-order

- The rule: the ten cases in `prior_sends_test.go`, and `TestATakeByAnotherProcessThatLeavesTheTakesIDEndsTheTurn`.
- The roll: `TestAnEventOneBuildSentAndDidNotMarkIsStoredOnceAfterTheOtherTakesTheHold` (tag `twobuild`), against the build of the head's merge base.
- The containment render: `TestTheContainmentRenderAnswersDispatchsOutboxOnItsInbox` and `TestNoPushConsumerReachesDispatchsOutboxInbox` (module `packages/envoy/infra`, `core`).
- The AWS health check: `TestDispatchHoldsBackARefusedReleaseOnlyThroughTheTargetGroup`.
- The 2.10 row: `//packages/envoy/internal/dispatch/outbox:outbox_natslive_test`.
- The seven outbox tests of the base, `TestShutdownWaitsForTheOutboxToReleaseThePublisherHold`, and the `internal/bus` tests of a message past the max payload. Name each whose body changed.

## Controls

`mk41.py` writes them from a clean checkout and refuses an edit whose text moved. `c20` reads no highest id at all, `c20b` reads it at the first take only. `c18` also turns one `Fatalf` of the test into `Errorf`, so that the sends after it show. Read each failure against v41's sentence, not only that a test failed.

- `c27` needs the two-build test, which compiles the server apart: pass the overlay in `GOFLAGS`.

## The real programs

- NATS restarted under Dispatch, a start with NATS down, a backlog and a transaction of 200 events on a stream that allows batches.
- New: kill Dispatch with `SIGKILL` between a send and its mark, start it again, and read from the metric and the stream that the old events go alone, once, in order, and that new ones go in a batch.
- New: two Dispatch processes on one database, with the holder stopped by `SIGSTOP` past the hold's 6 s, events committed meanwhile, then `SIGCONT`.
- The parallel dial at start: NATS down, the outbox's inbox refused, and the stream missing, which must still refuse the start.

## The c-burst pair: judgement from the source, `8df3c00b..865de3ed`

On the path from a commit to the acknowledgement of a new event on a live connection:

- Gone: `recordChainForms`, a transaction that wrote each event's form before every batch's sends, and the join on `event_message_ids` in the read.
- Added: one subselect on `duty_holds` inside the statement that reads the waiting events, a map under an in-process mutex, and three parameters in the record's statement, which runs after the acknowledgement.
- Only after a refusal, a stop or a read that found nothing: `pinLost` before a refusal is given, `CurrentLife` before a batch is closed, and the second read of the hold's row.
- Before the commit, from main: the append also writes `issue_last_event`. The time counts from the commit, so it is outside the measure.

So the pair counts for a head with this send path if its logs show: no lost outbox connection, no batch that stopped part-way, and no take of the publisher hold between the pass's commit and its last acknowledgement. The last condition is mine: at the new head the events that wait at a take go one at a time, and at `8df3c00b` they did not. Read the diff again at the pushed head.

## After 865de3ed (reviewer's early read, PR comment 8128581890)

`865de3ed` is not the pushed code. The implementer changes three parts of the rule: an event is noted just before its own send, the read tests the expiry with `now()`, and the read of the highest id gets a time limit and runs only with NATS on.

- Write `c20` to `c24` and `c26` again on the new commit. `c23` must then leave out the note before a single publish.
- Add a control of mine: note every planned send before the pass's first one, as at `865de3ed`. The case of events held back behind a failed single send must fail (`zz_tester_held_back_test.go`: 42 single publishes and no batch at `865de3ed`; 2 and one batch of 20 with the fix).
- The read that stalls past the old expiry while the hold is renewed (item 2) is not reproduced. Look for a case of it in the new commit's tests.
- Dry run at `865de3ed`, no result for a head: every named case passes, and controls 1 to 19 and 27 fail as v41 words them, 5, 7 and 19 after I corrected my edits.
