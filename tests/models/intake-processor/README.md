# Intake processor

[`intake_processor.qnt`](intake_processor.qnt) is R22 of dispatch://INFRA-8421: how webhook intake's processor handles a delivery, and how its reads answer a verify request.
The parameterized module `processor` holds the model, and two modules check it:

- `intake_processor`, the main module, which the simulation samples and the Go replay replays: two deliveries, whose handlings interleave as the processor's do, beside one head's verify requests, with at most two crashes and two settlement episodes.
- `intake_processor_tlc`, which TLC checks: one delivery, and the deliveries and the verify requests each alone, the part chosen at the start. The two parts share no variable, so the states each part reaches alone are the states it reaches beside the other, and TLC need not walk their product.

## What it covers

A delivery's handling, with a crash wherever it falls:

- `receive`: GitHub sends the delivery. The receiver stores it and answers 2xx, or is killed before the delivery stream's acknowledgement or after it and answers nothing. A delivery sent again within the intake stream's duplicate window is a duplicate: answered, and stored no second time.
- `publish`: the processor takes the delivery from its durable and publishes its two envelopes in order. `ENVOY_NOTIFICATIONS` stores each under its publication id, keyed on the sender's id and the topic, so a delivery processed again within the 72-hour window publishes no second copy; or NATS refuses an envelope for good, which ends the envelopes of that handling.
- `laneTry`, `copy` and `countGap`: the CI lane (R20). While it works, it publishes the delivery's CI-lane publication to `ENVOY_CI_EVENTS`, or fails and copies the delivery into `ENVOY_INTAKE_CI_PENDING`; while it fails or drains, the processor copies the delivery with no try. `countGap` is the count of a gap, a transition of its own that names the sender's id and ends the CI-lane publication's obligation: NATS refused the publication for good, or the pending stores refused or did not store the copy. A handling that met a refused envelope writes the held record of R7 after its CI-lane publication and before its acknowledgement.
- `ack`: the processor acknowledges the delivery, and its durable lets it go.
- `drain` and `restoreLane`: the pending durable publishes the oldest copy, at the probe's pace while the lane fails; a published probe drains the copies, and once none is left the lane works again. Where every copy of a failed lane was a gap, the lane works again once the probe's pace has passed.
- `crash`: the processor is killed and another starts. Each delivery it did not acknowledge comes back from its durable, each copy stays in the pending stream, and the new process's lane works.

A head's verify request (R10):

- `ask`: the listener asks a read of the head in a new settlement episode, under a claim of its own, which is the request's fence.
- `prMoves` and `suiteEnds`: while the request waits, its pull request is closed, moves to another commit or comes back to the head, and GitHub finishes the check suite it runs on the head.
- `readVerify`: a pass of the reads answers the request once no suite runs. While one runs, it reads the request's own pull request, and only an authoritative read, conclusive and finding the pull request closed or open at another commit under the request's fence, retires the episode and deletes the request unanswered.

Its properties:

- `processedToItsEnd`: each delivery the receiver answered with a 2xx stays in the delivery stream until each of its publications is stored or owed: each envelope stored or kept owed by its held record, and its CI-lane publication stored, kept owed by a pending copy, or ended by a counted gap. No envelope is stored twice.
- `retiredOnlyWithEvidence`: no verify request is retired unless an authoritative read gave that evidence under its fence.
- `answeredOrRetired`, temporal: under weak fairness of the reads' passes and of the suite's end, each pending verify request is answered, or retired only with that evidence. TLC alone checks it, in the exhaustive stage.
- `ackAfterPendingCopy`, a witness: the processor acknowledged a delivery while a pending copy of it was stored, and the delivery is then processed to its end, each envelope stored and its copy published.
- `replayAgrees`: the Go replay below.

Its planted faults:

- `ack-without-obligation`: the processor may acknowledge a delivery it holds at any point, so it acknowledges one with none of its publications stored, no durable copy and no counted gap, and a crash before it publishes loses them. It fails `processedToItsEnd`.
- `verify-dropped-while-open`: the reads discard a request while GitHub runs a suite and its pull request stays open at the requested head, with no authoritative read's evidence. It fails `answeredOrRetired` in the exhaustive stage and, as `verify-dropped-while-open-safety`, `retiredOnlyWithEvidence` in the simulation stage too.

## The Go replay

`replayAgrees` replays eight traces of `intake_processor` at seed `0x853d` against the processor's code (`packages/envoy/modelreplay/intakeprocessor`), each trace on a webhook intake of its own (`proctest.Rig`). The test fails unless the traces take every action of the model's step and end a verify request both answered and retired.
It sends each delivery through the receiver, runs the real processor, kills it at each `crash` and starts another, and holds each publish, each CI-lane try, each pending copy's write and each acknowledgement until the trace's action reaches it.
It answers the verify requests with the processor's reads over a fake GitHub, on a NATS server of their own.
After each action it compares the streams, the held bucket, the gap lines and the verify request with the model's state, and it fails for an action it has no Go step for, naming it.
Install the pinned Quint tools as described in [Tools](../README.md#tools), and run `go -C packages/envoy test -count=1 -v ./modelreplay/intakeprocessor` from the repository root.

## What it leaves out

- The 72-hour window passing: every copy in the model is processed within it. A copy taken later publishes again and is counted late, which the processor's own tests prove.
- The held records' timer, which publishes a held delivery again: in the model a held record stays owed. The replay's processor finds the timer's lease held by another process, and `internal/intake/held`'s tests prove the timer.
- A failed step the processor tries again, such as a write to a full store or a publish nothing answered: a try again is a step the model does not take.
- Large bodies and their objects, Slack events, malformed bodies, deliveries of a hook not on the list, and the reclaim.
- The reads' memory of a head they failed on and their pace of currentness reads: each `readVerify` is a pass at least the currentness interval after the one before.
- More than one head, a whole read of a head that fails, and the reconcile.
