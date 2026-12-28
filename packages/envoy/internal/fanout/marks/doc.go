// Package marks is fan-out's part of the mark on a suspended agent's session: it tells the owner of the
// agent whether mail waits for it, so that the owner freezes no agent that mail waits for and starts one
// when mail comes.
//
// Marks answers the marks of the sessions that one slice copies for, and reaches the slice only through
// Slice. Each event only makes a mark due, and Run works on those beside the slice: a store of marks
// without a leader holds up no copy. It reads for several marks side by side, since a message to a topic can
// make many due at once, and opens one batch at a time, since the servers limit the open batches of a stream.
// A mark that a copy wakes goes before all others: a start of the slice makes every mark due, and working on
// those takes seconds.
//
// # The order of the reads
//
// Work on one mark reads the answer that stands, then the mark, and for a mark without an answer then the
// end of the log. It waits until the slice has passed that end, judges, and writes on the revision of the
// answer that it read. With any other order a message that was sent before the mark can be in neither the
// answer nor the mailbox, and a session's list that the slice has not read yet looks like a missing one.
// The model in tests/models/suspended-marks holds that order.
//
// # What counts as waiting
//
// Mail waits when it may wait. So an unknown record, a list from before a loss of the log, and an answer
// that was given under other stores all say that mail waits: the owner starts the agent, which reads its
// mail and is suspended again.
package marks
