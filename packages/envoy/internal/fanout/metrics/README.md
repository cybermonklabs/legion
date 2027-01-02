# What a slice owes, as series

`New` registers the series of all eight slices, and `Values.Slice` gives the values of one slice that this process has claimed.
Every series has the label `partition`, the decimal number of the slice.
`packages/envoy/alerts/README.md` says what an operator does at each fault.

| Series | Labels | Meaning |
| --- | --- | --- |
| `envoy_fanout_partition_late_seconds` | `partition` | Age of the oldest log message of which a required copy is missing, 0 for none |
| `envoy_fanout_partition_lag_seconds` | `partition` | Age of the oldest log message that the slice still owes to a session, each mark included, 0 for none |
| `envoy_fanout_partition_stopped` | `partition`, `cause` | 1 while the slice stands still for the cause: `sign_note`, `loss_look`, `hub_refused` or `settings` |
| `envoy_fanout_partition_copies_stored_total` | `partition` | Copies that the slice stored in mailboxes |
| `envoy_fanout_partition_copies_stored_again_total` | `partition` | Copies that came due again while the mailbox already held the message or a later one |
| `envoy_fanout_partition_copies_refused_total` | `partition` | Copies that the mailboxes refused, each try |
| `envoy_fanout_partition_mail_ended_total` | `partition` | Log messages that ended by their age before they were read, once for the slice or for each session behind |
| `envoy_fanout_partition_sessions_set_aside_total` | `partition`, `cause` | Sessions that the slice set aside to go on for all others, each time again. The pass over the old log then gives the session its mail. No rule fires for it |
| `envoy_fanout_partition_faults_total` | `partition`, `fault` | Things that the slice met and that never happen in good order |
| `envoy_fanout_forged_messages_total` | `partition`, `reason` | Log messages that no session gets because they count as forged, by the reason of `internal/fanout/route`. Every slice reads each message and one of them counts it, so the sum over the slices is the number of messages. No rule fires for it |

| `cause` of a session set aside | What made the slice set it aside |
| --- | --- |
| `window_full` | The slice had read as far ahead of the session's oldest open copy as it may, and no message was completed at its place for 5 seconds |
| `mailbox_refuses` | The mailbox store refused a copy |
| `copy_unclear` | Nothing said whether a copy stands: the mailbox contradicts the newest one, or the writer ended without an answer |
| `rights_unreadable` | The rights or lists that decide whether the session may have a message could not be read |

The cause is not always what the session's oldest open copy waits for: that one can still wait for its answer while the rights for a later message are not readable.

| `fault` | What is counted |
| --- | --- |
| `form_refused` | A row, a mark or a place that its own form refuses, at a takeover that reads it and at each try to write it |
| `older_row` | A row older than the slice's own work, or one that names an older list entry than the slice has passed |
| `place_lost` | A takeover that finds the slice's place gone although it is no first start, once |
| `damaged_copy` | A number of the mailboxes at which their leader gave out no entry in twenty tries |
| `copy_not_found` | A message of which a mailbox holds no copy although a later one stands there |
| `copy_impossible` | A message of which no copy can be made, once for each of its sessions |
| `no_border` | A daemon's instruction that no session got because no border of instructions is set |
| `search_unanswered` | A search of the log for the direct mail that waited for a new session, which ended without an answer |

## Boundaries

The package only reports: nothing may be decided by a value of it, and it writes to no store.
It reads the log at its leader alone, and asks the running slice for everything else.

## The two ages

- The late value leaves out what fan-out does not wait for itself: a mailbox that refuses, mail that waited for an absent session, and a move.
- It is at least that of the old-log pass, which alone knows that a session waits for rights that cannot be read.
- A message that the slice has not read yet counts in both, from the later of two moments: the stored time of the last message that the slice has read, and the last sample at which nothing was unread.
- Before the first read it counts from the stored time of the message at which the slice begins, or of the log's first message if none stands there.
- A log that lost its end gives its numbers again, so while a slice stands still the log's last message is unread if it was stored later than the last one read.
- An age is the difference of two times of the log's leader, so no other clock enters it.
- The log is asked before the slice, so a message that arrives in between makes no healthy slice late.

## When a series stands

The two ages stand only while this process owns the slice and can judge it.
Where the log or the slice gives no answer, where the slice's place is in another log, or where a takeover has not read its marks and nothing is unread, the sample fails and both series go until the next good one.
So a slice that cannot know its value never shows 0 or an old age, and the rule for a missing value opens the alarm.
All other series stand at 0 from the start of the process, since a counter that is first seen at 1 shows no rise.

## Who calls what

`Slice.Watch` takes a sample at once and then every 15 seconds until its context, the claim, ends.
`Slice.Waits` is `slice.Takeover.Waits`, so a takeover that waits for the log's settings or for a note of a sign has its ages and its cause before a `slice.Runner` exists.
`Slice.Finds` is `slice.Takeover.Finds`, for the faults of a takeover, which has no runner that could count them.
`Slice.Runs` takes the runner and the old-log pass's late value, and nothing for both once that runner has ended and the slice is taken over again.
The counters take what a runner has counted at each sample, at the next `Slice.Runs` and when the claim ends.
`Slice.Stand` takes the cause for which the process makes the slice stand still, `hub_refused`, and an empty one once it goes on.
Under such a cause a runner that no longer answers owes what it owed at its last answer, and the ages rise with the log's clock.

## Tests

`lag_test` holds the rules of both ages, the name of each fault and the life of every series, without a server.
`late_live_test` runs a real slice on three servers: copies that hang, a mailbox that refuses, a note of a sign, and a takeover of a log that lost its end.
