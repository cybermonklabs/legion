# Conditional mailbox copies

`New` takes an existing JetStream handle and a mailbox identity.
It creates no stream.
The default stream is `ENVOY_MAILBOXES`, the request timeout is five seconds, and `QuietOpen` defaults to one.

Call `Known(session, seq, at)` before queuing that session's copies.
`at` is nanoseconds since 1970; zero means that the row does not know the time.
`Send` retains immutable copy inputs and calls its callback once for each settled request.
A session's next copy waits for its callback to return.
Copies of different sessions can proceed together.
Callbacks must not call `Close` or wait for a later copy of the same session.

Every write conditions on the last sequence under `notifications.envoy.mailbox.session.<session>.*`, across every context.
Only fan-out's copy headers and the two condition headers are published; sender headers are not forwarded.
An ordinary success's `Result.At` is the writer's publish-start time, a conservative lower bound used by the quiet-session brake.
When settlement finds an already stored copy, `At` is that copy's server metadata time.

A numbered refusal starts an exact read at the number NATS names.
A lost answer reads the session's newest copy from the stream leader with `last_by_subj`, then follows exact `Envoy-Mailbox-Before` links back to the known number.
An identical write, or a copy naming the same log identity and message number, counts as stored.
A refusal's standing copy also covers every queued nongap copy of that session at or below its source number in the same log.
Each covered request still receives one `Stored` callback, whose `Answer`, `Before`, `At` and `Header` name the standing copy, possibly later than the queued input in `Copy`.
Row writers take the stored identity from `Header` and `Answer`, not from `Copy`.
Gaps have no source and are never suppressed by this rule.
A `Stored` result can name a copy at or below one already returned for that session.
A row writer ignores such a result for its row and history, but still settles the queued source message.
Otherwise the writer retries on the newest condition.
A refusal with no number retries without advancing the known sequence.

Unreadable copies, a broken predecessor chain or a lower number return `Unknown` and hold that session.
Recovery must establish its state before calling `Known` again.
The loss classification, gaps and wrong-search alerts belong to the later recovery layer; this package does not infer that unreadable mail was delivered.
`Close` stops new admission and waits for queued work within its context, including work held for recovery.

A session with no known time, or a newest copy older than two minutes, is quiet.
Quiet copies wait in encounter order once `QuietOpen` is reached; nonquiet sessions pass them.

## Live checks and control

Run the package's `natslive` tests on its three-server `testnats` clusters.
`BenchmarkCopies` measures nonquiet sessions at 1, 100 and 1,000 sessions.
The helper's file stores use shared memory in the pod, so these rates are not disk-capacity measurements.

`faults/one-copy-in-flight.patch` adds a writer-wide mutex around each copy's write and settlement.
The pace control applies this patch to a private build; the release source contains no fault switch.
The patch also applies with `patch --batch --forward --fuzz=0 -p1`.
