# Fan-out checkpoint writes

`New` takes an existing `bus.KeyValue` handle for `envoy_fanout` and creates no store.
`WriteRow` and `TakeOwner` condition on their own key's revision, including zero for a first write.
Every row write carries `Nats-TTL: 144h`, including a renewal that changes only list fields.
Each kind of write states its own lifetime, and an ended mark states that it is a delete; the key's name decides neither.
The bucket must allow per-message TTL; places and owner claims carry none.
`WritePlace` conditions on the answered owner's revision with the owner key's full KV subject, not the place key's revision.
A new owner therefore fences a former owner's late place write at the server.
Place and owner writes within one handle share the owner key's turn.
Before writing, `WritePlace` reads the stored place under that same turn, so `began` stays where the slice's first place began across later places and owner changes.
`WriteBehind` and `EndBehind` condition on the same owner claim; an ended mark leaves a delete marker that lives one hour.
A stored place whose `began` is absent or malformed gets number 0 of the current log and one log line: every list entry then counts as passed, and a session whose row is lost is told.

`ReadRow`, `ReadPlace` and `ReadOwner` read the bucket's stream leader, never a direct-get replica.
A missing key is returned as `nats.ErrKeyNotFound`.
Row and place reads return the stored value and its revision; `Owner` carries its own revision.

No request waits longer than the bucket client's own limit, five seconds by default, whatever deadline its caller has.
Each write returns `Stored`, `Refused` with the revision NATS names (zero when none is named), or `Unknown` with its error.
An answer that names another stream, or a number that is not above the condition's, belongs to another request: that write is unknown.
Refused and unknown writes are remembered until the next write of that key.
That next call first reads the leader; it counts as stored without a second publish where what stands there has its own value and headers, its condition's revision among them.
An owner who claims a slice again with the same value therefore still gets a new revision, which refuses every write that is on its way under the one before.
A delete marker holds no value to match, so an end of a mark whose answer was lost is written once more.
Otherwise the next write retains its caller's revision, so a leader read alone grants no permission to replace a value.
The caller must merge newer state and resubmit after a stale revision is refused.

Values and key validation use the generated native contracts.
This package writes session rows, slice places, owner claims and behind marks.

`TestMaximumStoredFanoutForms` stores each form with its largest body on a three-server cluster and measures what the leader returns.
Rows, places, claims and marks go through this package's own writes.
Sign notes, mail answers and loss notes have no writer here; the test publishes them itself, to bound their later writers.
It counts each condition's revision as twenty digits, since a real one is shorter.

`TestTheLargestFormsReadBackUnchangedThroughOneImport` writes each form at its largest into the bucket that `topology.Declared` declares, from an account that reaches it by service imports alone, and reads it back at the leader.
It holds the bucket's largest message to the largest behind mark with the line that the server adds at an import.
`TestARowStandsUntil144HoursAfterItsLastWrite` runs a server on a controlled clock: a row ends 144 hours after its last write, and each kind of list entry gives it a new life and leaves its copy fields as they were.
