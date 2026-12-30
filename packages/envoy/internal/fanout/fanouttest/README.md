# Fan-out pace harness

The harness runs one fan-out replica that owns all eight slices against three `nats-server` processes, and gives it the mail of 23 December 2026.
`pace:pace_test` runs the replica in a container with 2 CPUs and 8 GiB.
Without arguments it is a smoke: the day's first minute, with every copy stored once.
`-arrangement=<name>` runs one of the measured loads below, at a commit that carries `pace/full-run-timeout.patch`.

## Loads

`Arrangements` in `arrangement.go` holds each load.

| Name | Window of the day | Sets | Fault's events | Pace | Judged by |
| --- | --- | --- | --- | --- | --- |
| `busiest-15m` | 03:30:00, 15 min | 10 | left out | the day's | 290 messages/s read; copies within 2 s |
| `busiest-2m` | 06:12:00, 2 min | 16 | left out | the day's | 700 messages/s read; copies within 2 s |
| `burst` | 23:19:15, 2 min | 10 | kept | the day's | reads within 2 s; copies within 2 s to sessions outside the fault |
| `burst-2306` | 23:06:00, 2 min | 10 | kept | the day's | as `burst` |
| `one-session` | 23:06:00, 2 min, its busiest session alone | 1 | kept | the day's | reported only |
| `one-session-fast` | as `one-session` | 1 | kept | as fast as it can | reported only |
| `day` | the whole day | 1 | kept | as fast as it can | 290 messages/s read; ten times the day's copies/s |

- A set is the whole window once more, beside the others. Session `s` is `s-0` in the first set and `s-1` in the second. The token of each subject and topic that says whose mail it is takes the set's number too, so a set's mail reaches only its own sessions.
- A load at the day's pace starts two minutes before its window, with the same sets and pace. Those two minutes are not judged. Before them the loader writes the lists that are in force, and the writer is told when each session got its newest copy.
- The loader waits for no answer of the log before it sends the next message of such a load.
- The `day` is in the log before the replica starts.
- A fault's event is a message whose subject starts with `notifications.dispatch.` and ends with `.check.state_changed`.

## Judging

`Judge` reads each stored copy from `ENVOY_MAILBOXES` and compares it with the sessions that the listener had for its message on the day.
Every load is judged by this: each copy is stored once and in order.
A copy counts as lost when it comes more than 5 minutes after the window's last message, or for the `day` more than 8,640 seconds after the first message that a slice passed.

- "Within 2 s" runs from when the log stored the message to when the mailbox stored the copy, or to when the slice has the message. It holds for 99% of a slice's copies or reads.
- A copy is left out of the 2 s when its session got no mail on the day in the two minutes before the message. Mail that the load leaves out does not count. The copies behind such a copy are judged.
- The messages a second run from the first message that the slice has to the last.

A run ends as `pass`, `miss` or `no result`. It gives no result when:

- the record lacks the servers' `sync_interval: always`, their leaders' wait, the replica's CPU or memory bound, or a process's number of cores;
- the loader sent more than 1% of the window's messages over one second late;
- the log stored more than 1% of them over one second late, and no bar was missed;
- the log refused a message of the load or gave no answer to it, since the loader sends none again;
- something outside the program and its servers stopped it before a bar was missed.

The test's outputs hold `summary.txt`, `result.json`, `copies.tsv.gz` with the times of each copy, and `reads.tsv.gz` with the time at which each slice had each message.

## Servers

The rig runs the hub's build of `nats-server`, or the release archive that `-server-input=<input>` names; `-server-commit=<commit>` refuses any other build.
Each member has `sync_interval: always`, as the hub's have, and the rig refuses a member that does not report it.
A measured run also refuses servers whose leaders do not wait 10 ms between two entries of a stream's Raft log: without the wait a write costs less than in production.

- `TestRigGivesEachMemberTheHubsSync` fails under `faults/server-without-sync.patch`.
- `TestRigRefusesServersWhoseLeadersDoNotWait` fails under `faults/server-without-wait.patch`.

## Sessions that hold a slice's place

A slice reads at most 10,000 messages past its place.
When it can read no further, it marks behind each session with an unwritten copy in the first 5,000 of them, and its place passes those copies once the mark is stored.
The session's copies stay in memory in their order, and its mark ends after the last of them and its row.
The harness keeps at most 2 GiB of such copies. A run that needs more ends and gives no result.

`TestASliceReadsPastASessionThatHoldsItsPlaceAndLosesNoneOfItsCopies` holds one session's first copy.
`faults/slice-waits-for-one-session.patch` drops the marks, so the slice stops; `faults/marked-session-loses-a-copy.patch` drops a copy of a session that is behind. The test must fail under each.

## Rows

The harness writes a session's newest mailbox entry from the copy writer's stored `Header` and `Answer`, not from the queued `Copy`.
A covered request can name a standing gap.
That result makes a gap row: its mailbox number, mailbox identity, message id, log identity and stay change are the gap's, and it has no source log time.
The request's source message still settles even when its result names an entry already in the row.
A result whose mailbox number is at or below the row's newest number changes neither the row nor its history.

A gap's last lost log number applies only when the gap's log identity and stay change match the row before the update.
An empty row accepts the gap's identity and number.
The new row always takes the gap's identity, whether or not its number applies.
`rowSession.apply` omits an inapplicable or absent number rather than writing `log_seq: 0`.

| Row before the update | Standing gap | New gap row's `log_seq` |
| --- | --- | --- |
| Same log identity and change | Last lost number 50 | 50 |
| Another log identity | Last lost number 50 | Omitted |
| Another stay change | Last lost number 50 | Omitted |
| No mailbox entry yet | Last lost number 50 | 50 |
| Same log identity and change | `subagent_mail_before_list`, with no lost number | Omitted |

`TestCoveredCopyMakesAStandingGapRow` exercises these five cases, ignores equal and older results, and then advances to an ordinary copy.
`faults/gap-result-as-copy.patch` makes the harness treat the standing gap as a copy; the test must fail.

A renewed list keeps each entry's own number, first-writing number and writer id.
`TestRenewedListRowKeepsOwnFirstWritingAndWriter` checks those stored fields without comparing a reader's progress.
`faults/renewal-first-number.patch` replaces the first-writing number with the entry's own number, and `faults/renewal-writer-id.patch` drops its writer id.
Both controls must fail that test.

## Order of the load

The loader waits until the log takes a session's list before it writes the day.
`TestTheDayKeepsItsOrderInALogThatTakesTheListsLate` adds the lists' subjects to the log while a load waits, and `faults/day-before-the-lists-are-taken.patch` drops the wait; the test must fail.
