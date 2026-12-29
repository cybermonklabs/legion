# lib/host-records-pi-rows.ts

Journal projections and unique markers for Oh My Pi assertions in the [relay proof](../host-records-relay.md) and [pod proof](../host-records-pod-kind.md).
These helpers read evidence and never write the host's store.

`piEntries(raw)` parses complete JSONL entries and removes session headers and title entries.
`piRows(raw, session)` projects real `envoy-message` custom messages and user-role messages into the shared user-row shape, retaining the source entry and whether it is a card.
Other custom state is not a shown conversation row.
`piRecords(raw)` flattens the `data.records` batches of `envoy-host-record` custom entries and rejects an entry with no records array.
`piRow(entry, session)` and `piEntryRecords(entry)` give the same projections of one parsed entry, for a journal that is read as a stream.
`saysItMayBeARepeat(words)` tells whether a message says that it may be a repeat and what to check first.

`piTag(name)` creates the UUID-bearing marker recognized by the provider-before-save check.
`teamTopic(name)` creates an isolated team topic.
`asJsonl(rows)` serializes every row with a terminating newline.
The shared JSONL reader ignores an incomplete last line but propagates malformed complete JSON.
