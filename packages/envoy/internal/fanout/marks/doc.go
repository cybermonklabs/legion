// Package marks is fan-out's part of the mark on a suspended agent's session: it tells the owner of the
// agent whether mail waits for it, so that the owner freezes no agent that mail waits for and starts one
// when mail comes.
//
// Marks answers the marks of the sessions that one slice copies for, and reaches the slice only through
// Slice. Each event only makes a mark due, and Run works on those beside the slice: a store of marks
// without a leader holds up no copy. It works on up to 8 marks side by side, since a message to a topic can
// make many due at once. Each call that waits for a server has a deadline of 5 seconds, so one that gets no answer
// holds back its own mark and one worker until then. A mark that a copy wakes goes before all others: a start of the
// slice makes every mark due, and working on those takes seconds.
//
// A Watch follows the store of marks for all slices of a process, and lists the answers that fan-out's bucket holds.
//
// # What no event tells
//
// Once a minute Run compares each mark with what the slice knows. That finds a list that has left the log by its age,
// and "mail waits" where the servers have lost it. The Watch's list finds an answer to a mark that the slice does not
// know, as one that a former owner of the slice has written late.
//
// Every ten minutes each mark is judged anew, with all that is read for a new list, and a tenth of them in each minute.
// That finds the rest: "nothing waits" where the servers have lost it, projects that a former owner of the slice has
// written late, a mark that a new leader of the store cannot read, and a record that has changed. Nothing is remembered
// of what the bucket holds: each work on a mark reads it.
//
// # While the store of marks is silent
//
// The slice's own answer then stands in for the mark. It is judged in the same way, but for what only a mark that was
// read allows: nothing is ended or refused, and a mark without an answer gets none. So an end, a move or another owner
// says that mail waits, as a missing list does: its agent may be frozen, and nobody else would start it. A mark that
// cannot be read counts the same, and mail waits under it at once. Of the projects, those that carry the id of this
// answer follow the list, and all others stay, since they can belong to a newer mark.
//
// The first marks that meet the silence find it out by their own deadline. From the Watch's next question on, nothing
// asks the store but the Watch. While the bucket's keys cannot be listed either, a slice that has just started may not
// know of a mark that its former owner has answered. No message wakes that agent until one of the two answers again.
//
// # The order of the reads
//
// Work on one mark reads the answer and the projects that stand, then the mark, and for a mark without an answer then
// the end of the log. It waits until the slice has passed that end, judges, and writes on the revisions that it read.
// With any other order a message that was sent before the mark can be in neither the answer nor the mailbox, a list that
// the slice has not read yet looks like a missing one, and what another owner of the slice has written for a newer mark
// is overwritten. The end is asked for once for each mark: asking again would move it on with each message of the log.
// The model in tests/models/suspended-marks holds that order.
//
// The end of a list counts in the log in which it was written alone: after a restore under another identity the last
// entry can be the end of an earlier agent.
//
// # The writes
//
// The answer is one message on its own revision, without a condition on the slice's owner. A former owner can
// still answer a mark that the present one has not answered yet. The present owner's write is refused then,
// and it looks again. So no late answer stands over waiting mail, and the slice needs no batch.
//
// The projects are a message of their own before the answer, also at a removal: no agent is frozen before its projects
// are shown. Only "mail waits" goes first, so a failure of the projects holds back no wake. Their read comes before the
// mark's, though: where it gets no answer, the wake waits for its deadline.
//
// The projects follow the session's list for as long as the mark stands, so a session that leaves a project is no
// longer shown to those who see that project alone. A refused mark has none, and neither has one whose list was stated
// in a log that is lost.
//
// # What counts as waiting
//
// Mail waits when it may wait. So an unknown record, a list from before a loss of the log, and an answer
// that was given under other stores all say that mail waits: the owner starts the agent, which reads its
// mail and is suspended again.
package marks
