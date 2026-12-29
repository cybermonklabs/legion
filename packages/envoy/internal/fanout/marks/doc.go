// Package marks is fan-out's part of the mark on a suspended agent's session: it tells the owner of the
// agent whether mail waits for it, so that the owner freezes no agent that mail waits for and starts one
// when mail comes.
//
// Marks answers the marks of the sessions that one slice copies for, and reaches the slice only through
// Slice. Each event only makes a mark due, and Run works on those beside the slice: a store of marks
// without a leader holds up no copy. It works on several marks side by side, since a message to a topic can
// make many due at once, and a call that gets no answer then holds back one mark alone.
// A mark that a copy wakes goes before all others: a start of the slice makes every mark due, and working on
// those takes seconds.
//
// A Watch follows the store of marks for all slices of a process, and has each of them compare its marks once a
// minute. That finds what no event tells: a list that has left the log by its age, an answer that the servers have
// lost, and one that a former owner of the slice has written late.
//
// # While the store of marks is silent
//
// The slice's own "nothing waits" then counts as a mark that stands, and is judged as every other: it says that an
// agent may be frozen. So mail wakes that agent all the same. A new mark gets no answer until the store speaks.
//
// # The order of the reads
//
// Work on one mark reads the answer that stands, then the mark, and for a mark without an answer then the
// end of the log. It waits until the slice has passed that end, judges, and writes on the revision of the
// answer that it read. With any other order a message that was sent before the mark can be in neither the
// answer nor the mailbox, and a session's list that the slice has not read yet looks like a missing one.
// The model in tests/models/suspended-marks holds that order.
//
// # The writes
//
// The answer is one message on its own revision, without a condition on the slice's owner. A former owner can
// still answer a mark that the present one has not answered yet. The present owner's write is refused then,
// and it looks again. So no late answer stands over waiting mail, and the slice needs no batch.
//
// The projects are a message of their own before the answer, also at a removal. No agent is frozen before its
// projects are shown. They follow the session's list for as long as the mark stands, so a session that leaves a project
// is no longer shown to those who see that project alone.
//
// # What counts as waiting
//
// Mail waits when it may wait. So an unknown record, a list from before a loss of the log, and an answer
// that was given under other stores all say that mail waits: the owner starts the agent, which reads its
// mail and is suspended again.
package marks
