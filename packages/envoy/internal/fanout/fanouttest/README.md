# Fan-out pace harness rows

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

The loader waits until the log takes a session's list before it writes the day.
`TestTheDayKeepsItsOrderInALogThatTakesTheListsLate` adds the lists' subjects to the log while a load waits, and `faults/day-before-the-lists-are-taken.patch` drops the wait; the test must fail.
