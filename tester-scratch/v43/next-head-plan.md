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

# Verification v43, spec v36, plan v103 replace v41, v34 and v101

- `c-order` has 29 controls. New: 29, without `ENVOY_MACHINE_ID` the outbox keeps its window. Control 24 must now fail both cases of the paused holder, with the variable and without it.
- The reads of production before the merge are gone: #12926 waits for no deploy and not for #13272 on main.
- `c-burst`: a feedback run whose Dispatch has no `ENVOY_MACHINE_ID` does not count. Read the variable of both runs, not only the stream's setting.

## New cases of c-order to run

Three senders on one lane: without the variable, with it, and with it at a window of 1. Two events wait at each change of holder, one sent and not marked and one never sent. Each 20 events are committed in one transaction after the take. The first and last 20 go by single publishes, the middle 20 as one fast batch on the outbox's own inbox. The first process runs under a grant without the row of that inbox.

## On the real programs

- Dispatch without the variable, on a stream that allows batches: `/healthz` and `/readyz`, the sentence in health's body, one Warn line, and 30 events in one transaction with no batch counted. The same with `DISPATCH_OUTBOX_LANE_WINDOW` at 200.
- `ENVOY_MACHINE_ID` empty is unset. A malformed value refuses the start, and so does `config check`; without the variable `config check` and `migrate` pass.
- `dispatch.compose.yml` with the listener's `ENVOY_MACHINE_ID` set on the host and `DISPATCH_MACHINE_ID` missing, then empty: Dispatch's container gets no id.
- The rollback step: a running Dispatch restarted with `DISPATCH_OUTBOX_LANE_WINDOW=1`, then no batch.
- `gcp:Dispatch` and `aws:Dispatch` with the new input off render as on main; on, they set the variable.

## What the fault list of 865de3ed leaves

- `event <= p.through`: no test at `865de3ed` notices `<`. See whether the held-back case catches it.

## The c-burst pair: what it was built from (read 20:32Z)

- Both Jobs are version 2, at `d90a6d5857` (branch `scratch/INFRA-9586-c-burst-8df3c00b`), not `c1c3f1a9`. The first try failed while it seeded. `c1c3f1a9..d90a6d58` changes `loadtest/seed.go` alone.
- The merge is `8df3c00b` with INFRA-7159's `acefc558`. Its send path differs from `8df3c00b` only by INFRA-7159's own parts: `outbox/oldest_unsent.go`, `lease.go` and `publisher.go`.
- The copy's Dispatch has `ENVOY_MACHINE_ID=dispatch-local` (`loadtest/cluster/manifests/dispatch.yaml:202`), so v43's new exclusion does not apply.
- `lt-7159-cburst-w200` runs since 20:26:59Z, deadline 23:27Z. `lt-7159-cburst-w1` starts once it completes. Status: dispatch://INFRA-7159/comment/ee1f0b22-31e5-425a-b9c8-1fcb547580d4.
- In each report read: the window read back from the pod, the stream's `allow_batched` true and `allow_atomic` false, the windows by outcome (none `stopped`), and the outbox's log for a lost connection or a second take.


## Next head, after aced53b6 (written 21:35Z, before any run there)

Decide again from the real diff `aced53b6..head`; have a reader challenge the carries first.

Expected fixes: the standby's wake-up (reviewer's item 1), the weakened order test (item 2), and the reviewer's smaller items.

- Run: every outbox case and outbox control (lease.go is under all of them), my standby test (it must pass), x10 (it must fail on the repaired order test; at aced53b6 it survives order_test.go and lane_window_test.go), c-burst's pod test and w1, the two-build roll with control 27, the old-server outbox label, the real-program drives, c-import with its controls.
- Run if the diff reaches them: bus cases and controls (internal/bus), cmd/dispatch cases and controls (they start the outbox, so lease.go reaches them), natsgrant and containment (bus.WindowUntil).
- Likely carries, from 565b5de3 or aced53b6: c-stream, duty, aws, gcp.
- c-burst's feedback pair: the standby's wake-up is outside a send on a live connection; read the diff for it.

Slips not to repeat:
- Take go.lock for every pod test. x10 ran without it beside drive-reply, and that start took 58.5 s (5 s of it NATS).
- One /readyz 503 in drive-novar at 21:26:24, body not kept. 160 samples on fresh databases, no load: all 200. Under load: see ready-load.out. The drives now need to print /readyz's body.

### From the implementer's message of 21:37Z

- New in the push, on the architect's word: a batch whose close nats.go refuses on a live connection is closed again every second (it used to keep its subscription until that connection ended). This is internal/bus, so run, not carry: every bus case and control, natsgrant, containment, c-burst's pod test. c-stream only if stream.go or the listener's writer changed.
- Attack it: does the retry end with the connection's life, on Stop and at the process's end (no goroutine left)? Does a refused close hold up the lane's next batch, or a commit's answer? Does the subscription count fall back once nats.go accepts the close?
- c-burst's pair: the retry runs only after a refused close. Read the diff for any cost on the path of a batch that closes normally.
- The standby takes ConnectionChanged itself before Connected, and the watcher wakes the holder alone. Check the holder side for the same missed change: a connection lost and back between the watcher's wake and its next call (natsLossGrace), and a holder in serve.
- standby.sh head must pass; its rewritten stub gives each caller the current channel.
- x10 must fail the repaired order test (its control in the implementer's words: topic.sends[0]).
- outbox_machine_id_test.go now starts a whole Dispatch without the id. Run my whole-start test only if theirs does not drive a grant without the row.

### c-burst's feedback pair (architect, 21:44Z)

The pair at 8df3c00b failed a second time before its window, in INFRA-7159's harness. The next pair runs on #12926's next head, so nothing is carried from 8df3c00b and the source comparisons above are not needed. Give the rest of the round without waiting for it; c-burst stays open until its reports are in. In each report still read: the head it was built from, the window from the pod, allow_batched true, ENVOY_MACHINE_ID set, no stopped batch, no lost outbox connection, no change of holder during the measured events.

### The batch-close retry: what to check (read at aced53b6, window_batch.go closeBatch and closeOnNextLife)

- Each retry must go through closeBatch's life check. A close is an empty message on the batch's first subject; a server before 2.14 reached by a reconnect stores it as a message. Case: refuse the close, then reconnect to 2.10.29 before the next second: the stream must hold no empty message.
- A batch the server has already ended (its own timeout) must end the retry too: Close's error leaves IsClosed true, or the loop goes on for the connection's life.
- The retry and closeOnNextLife must not both close one publisher after a cut, and must both end with the client.
- Mutant: drop the life check from the retry; the old-server case must fail. Mutant: retry once only; the subscription count must stay up and the new case fail.

## The pushed head = 6e3a8637 + one small commit (architect, 22:06Z)

Rule (INFRA-7180, comment 2d84cabe): a refused inbox makes the gating probes not ready only until the process was confirmed once. After that both stay 200, health's body names the refusal and one Error line is written. Control 30: today's rule answers 503. Words in Verification v44 once INFRA-7177 approved it: read v44 before the list.

Expected reach (settle on the real diff, reader challenges the carries): reply_path.go's Ready, startup_healthz.go, readyz.go.

- Run: the reply path's state table and c15, c19; every cmd/dispatch case and control c10 to c14, c16, c18, c29, c30; x07, x08; my withdrawn case on a whole Dispatch (withdrawn.sh), which must now pass; drive-novar (it did not start at 6e3a8637, the pod missed dev-stack's 60 s) and drive-reply.
- c11 changes meaning: a process never confirmed must still answer 503. Its edit of Ready may no longer apply.
- c12, c16: the probes after a confirmation are now always ready, so check that each control still breaks what its sentence says and does not pass by the new rule.
- Carry if the diff allows: outbox cases and controls, bus window cases, two-build roll, old server, c-import, c-stream, c-burst's pod test.
- Edges: a new process that starts under a withdrawn row while an old one serves: never ready (the rollout's protection). Refused first, then confirmed, then refused again. One Error line per refusal, not one per probe or per resend. Without ENVOY_MACHINE_ID.

## After 7d289647 (reviewer's read, PR comment 8132206546, 22:36Z)

No product change asked for. Expected: comments and documents, TestABatchAnsweredAfterATakeOverMarksNothing gets its count back, inboxRefusedLine's comment goes. By choice only: one start of finishClose in window_batch.go:381 and :389; logtest helpers in outbox_connection_test.go.

- Comments and documents alone: carry every check from 7d289647, with a reader; run the changed outbox test and its controls c25, x02.
- If window_batch.go changes: run the bus group and the outbox group, c01 to c09, x11, x13, c-burst's pod test and w1 again.
- Main 08c7e958 merges without a conflict. If the push merges main, c-stream's generation line and c-import are read again.

## The head after 0f3a777d (architect, 23:07Z)

Test-only: TestAFastBatchBesideAnotherOpenOneDoesNotStall loses its last limit (orbit.go's 2 s ping while the commit is withheld). There: run that test 5 times with -race, and y4 on it. Carry the rest, with a reader on the diff. c-stream carries unless stream_batched_test.go changes. c-import runs only if an import line changes. Record every result at that head.
Tell the implementer in one line that I have no finding open as soon as the runs at 0f3a777d and 7d289647 are clean (plan v108, step 10); do not keep it for c-burst's pair.

## c-burst's pair on 33be4197 (checked 23:20Z)

33be4197 = 21b101a7 + INFRA-7159's series (outbox batch.go, lease.go, publisher.go, oldest_unsent.go; events broker.go, live_delivery.go). It counts for the merged head: 8c236b76..d0b51664 changes one comment in internal/bus, nothing in duty, one condition in outbox/intents_copy.go (a comment's copy to a session or role behind its mention; no topic publish asks it), and triggers on search_items, which the search items worker alone writes. Say this in the observation. In the reports read: commit 33be4197, window from the pod, allow_batched true, ENVOY_MACHINE_ID set, no stopped batch, no lost outbox connection, no change of holder while measuring.

## The window of 1 was slow twice (23:25Z)

w1 as the last control: 7.2 s at 565b5de3, 6.5 s at aced53b6, 26.9 s at 6e3a8637, 38.9 s at 7d289647 (second hundred 35 s). Fresh machine, five each: 4.2 s at aced53b6 and at 21b101a7. logs/speeddisk.log compares both under CPU load and disk load. No "no finding open" before it.

## The speed question is closed (23:47Z)

lane3 Job (main d0b51664, aced53b6, 0f3a777d in turns): 21.7, 22.0, 22.5 ms per event undisturbed, one publish outstanding on all three; slow runs wait for the stream's answers and follow the disk wait (r 0.87, 42 runs). Main slows down the same. No finding. "No finding open" sent to the implementer at 0f3a777d. For w1 in later Jobs: a slow T(200) at a window of 1 is the disk unless main in turns says otherwise.

## After the merge (Verification v50)
- c-burst-load: INFRA-7159 sends the report of one feedback run, window 200.
- c-live: subscribe to notifications.dispatch.issue.INFRA.INFRA-9586.>, tell the architect, who then writes the comment. Log: gcloud logging read, project theorem-agent-infra, namespace dispatch, "publisher hold". Metrics: monitoring.googleapis.com/v1/projects/theorem-agent-infra/location/global/prometheus/api/v1/query. Baseline on the build of 2026-12-27: takes 5 ms (16:21:06Z) and 12 ms (22:13:46Z) after the release, both "NATS lost".
