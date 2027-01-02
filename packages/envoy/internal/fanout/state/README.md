# Fan-out checkpoint writes

`New` takes an existing `bus.KeyValue` handle for `envoy_fanout` and creates no store.

## Conditions

Every write goes through one path and carries one condition.

| Write | Condition |
| --- | --- |
| `WriteRow`, `TakeOwner`, `DeleteSign`, `WriteLoss` | its own key's revision that the caller read |
| `RenewOwner`, `ReleaseOwner` | the claim's revision, which is the owner key's own |
| `WritePlace`, `WriteBehind`, `EndBehind`, `WriteSign` | the claim's revision on the owner key's full KV subject, not on the written key |

A new owner therefore fences a former owner's late place, mark, end and sign note at the server.
A mark's end does not condition on the mark's own revision, since a former owner's late end would meet it and take away a mark on which the new owner relies.
Every row write carries `Nats-TTL: 144h`, including a renewal that changes only list fields, and a mark's end is a delete marker with `Nats-TTL: 1h`.
The bucket must allow per-message TTL; places, owner claims, standing marks, sign notes and loss values carry none.
A release and a sign's end are delete markers without a TTL.

`WritePlace` reads the stored place under the owner key's turn before it writes, so a readable `began` stays across later places and owner changes.
Where no place is stored, the new one carries the `began` that its caller gives, since only the caller can tell a new slice from one whose place was lost; without one it is refused before anything is sent.
`WritePlace` and `WriteBehind` store the start of the next look (`look_sum`, `look_seq`, `look_at`) and the time of an owed gap (`owes_since`) as their caller gives them: a place or a mark without them drops those that stood.
A stored place whose `began` is absent or malformed gets number 0 of the current log and one log line: every list entry then counts as passed, and a session whose row is lost is told.

## Answers

No request waits longer than the bucket client's own limit, five seconds by default, whatever deadline its caller has.
Within that limit a read is asked again each second, since a bucket that gets its leader only after a question came never answers it.
Each write returns `Stored`, `Refused` with the revision NATS names (zero when none is named), or `Unknown` with its error.
An answer that names another stream, or a number that the sender knew before, belongs to another request: that write is unknown.
The sender knows its condition's number, and `WritePlace` also that of the place that stood.
Refused and unknown writes are remembered until the next write of that key.
That next call first reads the leader, and counts as stored without a second publish where its own value and headers stand there.
Among these headers is the number of its condition, so an owner who claims a slice again with the same value still gets a new revision, which refuses every write that is on its way under the one before.
Only a write under the owner condition can stand under another number, that of the claim before its renewal: a renewed claim lets nothing older land, so what stands stays.
An end is matched by its headers, since a delete marker holds no value.
Otherwise the next write retains its caller's revision, so a leader read alone grants no permission to replace a value.
The caller must merge newer state and resubmit after a stale revision is refused.

A mark write or end without an answer can still land, and its condition is the owner key's revision, which no later mark changes.
So the slice's next mark write or end under that claim returns `ErrOwnerRenewalNeeded` and writes nothing until `RenewOwner` is answered as stored.
Places go on meanwhile.

A refusal that names a lower number for the owner key than the claim's own shows a store that lost messages.
The handle writes one error line, and from then on every place, mark, end and renewal under that claim returns `ErrOwnerNumberLowered` and writes nothing.
A sign note and a release still go out, since the one tells of the loss and the other gives the slice up.
Only an answered `TakeOwner` gives a claim that can write again.

Writes under one handle take turns on their own key, and those under the owner condition also on the owner key.
Where a place and marks wait for the owner key, the place goes first.
So the marks of one slice are written one after another.
The replicated bucket refuses each write whose condition names a key while another write with that condition, or one of the key itself, is being replicated.

## Reads

`ReadRow`, `ReadPlace`, `ReadOwner`, `ReadBehind`, `ReadSign` and `ReadLoss` read the bucket's stream leader, never a direct-get replica.
A missing key is returned as `nats.ErrKeyNotFound`.
`PlaceWritten` gives the time at which the leader stored a slice's place, and the zero time for a missing one or one that does not decode.
`ReadOwner` returns a released key's marker revision beside that error, and `TakeOwner` takes the slice on it.
A place without a readable `began` is returned without an error and with `Began` nil, and a row that names no list entry with `List` nil, so neither looks like a missing key.

`Rows` gives every row, mark and end of a slice in one pass of the provisioned reader `topology.FanoutRowsReaderName`, which it sets back to the bucket's first number.
The reader must filter the slice's `newest` and `behind` keys, confirm nothing and deliver from the first number.
The pass is complete only where it ends without an error: the deliveries then came one after another up to the newest number that the leader names for the rows and for the marks, and no key that the leader lists is missing.
The reader's own count of what is left can be wrong, so it only says how much one pull asks for.
`ErrReadCutShort` means that the caller drops what the pass gave and starts another.
A value that does not decode comes with its error, session and revision, and does not end the pass.
Only a reader's leader answers its set-back, and a question from before the reader has one never gets an answer, so the pass asks once a second.
A server that is only slow takes each question, and one that it took during the pass would set the reader back again: the first answer ends the asking, and the newest question's answer counts, for which the server has five seconds from when it was asked.
Where the reader is missing or gets no leader, the pass ends with `context.DeadlineExceeded` after five seconds.

## What a row names

`ApplyEntry` makes an entry of the session's mailbox the newest one that the row names, and `ApplyList` does so for a list entry.
An entry at or below the row's own number changes nothing.
The row also names the entries before its own, the newest first, up to `FanoutStepsMax` of them.

A row goes by one log number: that of its copy with the time at which the log stored it, or that of a gap with the time at which the mailbox stored the gap.

| New entry | The row's log number |
| --- | --- |
| A message | The message's own, also where it is lower: the log can use a number again. |
| A `project_removed` word | The word's own. Where the row's is of the same stay and log and higher, it stays. |
| A gap of the row's stay and log | The gap's last lost number where it is higher. Otherwise the row's stays, also where the gap names none. |
| A gap of another stay or log | None. |
| A gap in a row without an entry | The gap's last lost number, if it names one. |

Neither a gap nor a late word says that the session got less than the row said before.
A list entry that is written back keeps its `write_id`, so the entry before it stays the one before it.

## First writes

`WriteLoss` at revision zero goes through `bus.CreateIfAbsent`, so a value that the leader lists but cannot return is never drawn a second time.
The other keys' first writes do not: a row and an owner claim at revision zero rest on the hub's own refusal, and a place, a mark and a sign note on the owner condition.

Values and key validation use the generated native contracts.
The rules by which an owner takes over a slice remain outside this package.

`TestMaximumStoredFanoutForms` stores each form with its largest body on a three-server cluster and measures what the leader returns.
Rows, places, claims and marks go through this package's own writes, and the test publishes the four forms of a sign note and the loss values itself.
It includes a gap row with its change and log number, and the end marker of a mark.
It counts each condition's revision as twenty digits, since a real one is shorter.

`TestTheLargestFormsReadBackUnchangedThroughOneImport` writes each form at its largest into the bucket that `topology.Declared` declares, from an account that reaches it by service imports alone, and reads it back at the leader.
It holds the bucket's largest message to the largest behind mark with the line that the server adds at an import.
`TestARowStandsUntil144HoursAfterItsLastWrite` runs a server on a controlled clock: a row ends 144 hours after its last write, and each kind of list entry gives it a new life and leaves its copy fields as they were.
