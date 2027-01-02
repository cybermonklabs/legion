# Fan-out's look at its stores

This package says whether the log and the mailboxes still have what fan-out knows from its own confirmed work, and which gap a session is owed.
It writes to no store: its caller stops slices, writes gaps, moves places, raises alarms and notes signs.

## Boundaries

`judge.go` is pure and imports no NATS package.
It decides over numbers, stored times and identities that it is given, and every age counts on the leader's clock.
`look.go` reads those through `Store`, which `*logread.Reader` satisfies, and confirms what counts only when the leader shows it twice.
`compare.go` compares many known numbers with the log under one lead, and the last number that a loss value has proved.
`ages.go` holds every age by which fan-out trusts its stores, since some of them rest on others.
`leader.go` reads a stream at its leader: who leads it, as logread's `Info` gives it, the newest message on a subject, and whether any list entry stands in it.
`read.go` judges each single read of `StreamLeader`: an answer that does not fit the question is an error, and "no such message" counts only where the leader's state or its list of subjects agrees.
Any client can write a message whose header nats.go cannot decode, so such a one comes without a header, as nats.go gives it to a subscriber.
Where they do not agree the read is made once more, and a message that stands but is not found then is an error too.
A read by time has to give the first message from there, so `Since` also looks at the message before the one that it got: where that one is not older than the time, the answer belongs to another request.

An identity here is a complete one: the stream's id and the store's loss value.
`Config.Loss` completes the stream id that `Store.Info` names; empty, that id is taken as it is.
A new loss value needs a new `Log` or `Mailboxes`.

The caller reads the log's settings before its first look: on a stream that lets a message leave other than by age, an absent one proves nothing.
The caller looks at the message at its place after it has read the next ones and before it moves the place, since new messages can fill the numbers of lost ones.
It gives `Compare` only numbers of the log's present identity.
Before each first row it reads the newest entry of that session's mailbox once at the leader, at a first list too.
It keeps `Place.EmptyAt` on the leader's clock, and writes 0 there when mail is left to read.

## Invariants

- `Uncounted` is the zero verdict and allows nothing: no gap, no skipped number and no moved place.

- A `Sign` from `Log` or `Mailboxes` was shown by two readings a pause apart, between two answers that name one lead of the stream.
  A change of leader in between starts a fresh pair, also where the same server took the lead back.

- An error gives no verdict, and the caller looks again before it moves its place.
  Each read ends at the client's own limit, so one lost answer does not use up the time of a whole look.

- A number that the caller knows without a time is judged by its position alone: above the log's last number it is a sign, and anywhere else it is none.

- A list entry whose write id the caller knows is judged by that id and not by its time.
  Its time can come from the session's record, and then it is the clock of the read service from before the log took the entry.

- `Compare` asks its caller for the numbers of each lead that it meets, and starts again where the lead changes meanwhile.
  It compares every number it gets, and with several signs it names the one of the oldest message: a higher number can be right while a lower one is lost.
  A lead younger than a minute is `Young`, since the server that delivers can still hold the messages of the lead before.

- `Limit` compares the last number that a loss value has proved, or the nearest lower one where no message stood there, by its stored time in whole milliseconds.
  While that message is the right one, each lower one is right too.

- A slice without a place is at its first start only where no session's entry, no row that names a list entry and no mark stands.
  It then begins 20,000 numbers below the log's last one, or just below the first one of a shorter log.
  Another slice's place says nothing, since all eight slices begin alike.
  A row that only notes a subagent's mail says nothing, since it can come before every list, and a row that cannot be read counts.
  Otherwise the place was lost, and the slice begins just below the log's first message.

- A message below the first number has ended by age from 71 hours on; the hour below the stores' 72 is for the clocks.

- A first number more than one above a place is a sign only where the place's last write had nothing left to read and is under 71 hours old.
  A place written with mail left to read gives no such sign, since that mail can have ended by age.

- A behind mark's number is the first message that its session is still owed, where a place's number is the last one answered.
  Its range that ended counts only by a look at the slice's own place that came after the reading of the first number.

- A row is judged as missing by the newest entry that the place has passed, never by the number of an entry's first writing or by what a list rests on.

- `FirstRowAt` takes a session as new only at a first list beside an empty mailbox: no entry before it, no first writing and no list on which it rests.
  Every first row takes the mailbox's newest number, so that the next copy names it.
  It says nothing of a list that is missing below that entry.

- A standing row can be both `Lost` and `Older`: the age of its list alone gives the notice, and a newer passed entry alone gives the alarm.

- `Unchecked` asks for a gap once a place of any slice has had no write for 24 hours, and a missing place counts as just that old.
  The gap reaches back 120 hours from that write.

- `Spares` lets a standing gap do for another one only where it begins no later, is less than 40 hours old, and was stored at least ten minutes after the write that asks.
  Both times are whole milliseconds, as a gap stores them.

- A handover leads nowhere by the same rule by which route leaves a message in the replaced session's own mailbox, and `TestHearsStoodStill` holds the two together.

- A copy that is not found between the first number and the last damages its session alone, after twenty tries.
  One that the leader lists and does not give out counts as not found.
  One above the last is `Above` at once, so that its caller can hold every mailbox write.

- A search's lower number is never returned while the session's own copy stands.

## Tests

`judge_test.go` holds each rule's table, `compare_test.go` the comparison under changing leads, and neither needs a server.
`look_live_test.go` runs with `-tags natslive` against three-server clusters.
Each patch in `faults` breaks one rule and must fail the one case that its row in `BUILD.bazel` names; `faults/README.md` says what each one breaks.
