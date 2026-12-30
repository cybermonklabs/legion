// Package marks is fan-out's part of the mark on a suspended agent's session: it tells the owner of the
// agent whether mail waits for it, so that the owner freezes no agent that mail waits for and starts one
// when mail comes.
//
// Marks answers the marks of the sessions that one slice copies for, and reaches the slice only through
// Slice. Each event only makes a mark due, and Run works on those beside the slice: a store of marks
// without a leader holds up no copy.
//
// A Watch follows the store of marks for all slices of a process, and lists the answers that fan-out's bucket holds.
//
// # What no event tells
//
// Once a minute Run compares each mark with what the slice knows. That finds a list that has left the log by its age,
// and "mail waits" where the servers have lost it. The Watch's list finds an answer to a mark that the slice does not
// know, as one that a former owner of the slice has written late.
//
// Every ten minutes each mark and its answer are read again, a tenth of them in each minute. That finds a mark that a
// new leader of the store cannot read, and "nothing waits" where the servers have lost it.
//
// # Each result for itself
//
// Work on one mark can end the mark, write its answer and note how long mail waits. A failure of one keeps back no
// other, and all are told. So a store of marks that has no room for an end hides no wake: the mark is judged as one
// without a list.
//
// # An answer goes with its own mark
//
// An answer stays until the end of the mark that it names (marks.Ends), whatever the store of marks shows until then: no
// mark, an older one or its end, or a later one. The mark can be lost, and then the answer is all that is left of a
// suspend whose agent sleeps. No other mark gets an answer meanwhile, and its owner knows that.
//
// The slice remembers the last answer that the bucket has confirmed. A removal of an answer is a write, so a key with a
// lower number than that one is a key that the servers have lost: the slice writes the same answer again, also without
// its mark. "Mail waits" is never taken back, and its first time stays, since an alert reads how long mail has waited.
// Where a former owner of the slice or a later release has written another answer to that mark later, or a later time,
// the slice puts the first one back. Once the slice has read the end of a mark, or has written it, an answer to that
// mark counts for nothing, also while it cannot be removed.
//
// A value that nobody can decode is damage, or the form of a later release. Where it carries an id it is an answer to
// that mark, and stays until that one ends. Everything that makes "nothing waits" wrong turns it to "mail waits" under
// that id. Where it carries none, mail waits under the mark that stands, and the value goes where none does.
//
// A copy above the one that "nothing waits" names makes that answer wrong. Where the session's record cannot be read,
// mail waits then, though the agent may have handled that copy before it was frozen: a start for nothing costs less
// than an agent that sleeps on its mail.
//
// # Who is worked on first
//
// Up to 16 marks are worked on side by side, since a message to a topic can make many due at once. What is due is of
// one of three classes: a copy came, the mark or a list changed, and the background. The background is a slice's
// start, the comparisons and what has failed, but for a wake that could not be written, which stays a wake. A start
// makes every mark due, and working on those takes seconds. So wakes go first, and the background gets at most half of
// the workers. One worker each takes changes and the background first, so a busy topic leaves neither out, and one
// takes wakes alone.
//
// Each call that waits for a server ends after 5 seconds. Once one has got no answer, no more than two of its kind are
// under way for its class until one gets its answer, and all others of the class fail at once. So a store that hangs
// holds back the marks that need it, any other for one deadline at most, and no class by the calls of another.
//
// # While the store of marks is silent
//
// The slice's own answer then stands in for the mark. It is judged in the same way, but for what only a mark that was
// read allows: nothing is ended or refused, and no mark gets its first "nothing waits". So an end, a move or another
// owner says that mail waits, as a missing list does: its agent may be frozen, and nobody else would start it. A mark
// that cannot be read counts the same, and mail waits under it at once.
//
// A mark that is missing after a loss of the store is judged like that too, until the complete key of its owner names
// the present store: the owner may only not have written it again yet. The Watch reads that key with each question. From
// then on a missing mark is none, and an answer to it stays all the same: the servers can have lost the mark alone.
//
// An operator can say in that key that the owner is gone. Then each answer goes whose mark is known not to stand, and
// none says any more that nothing waits: an owner that is back can suspend an agent before it has taken that word away,
// and that agent has to stay awake. A mark that nobody can read keeps its answer also then.
//
// Where the server cannot read that key, or nobody can decode it, it can hold that word. No answer goes for it. But no mark
// gets its first "nothing waits" until the key can be read again, and one that the servers have lost is not written again.
// An answer that is there stays, so the damage starts no agent that sleeps. Each reading of such a key is counted.
//
// The first marks that meet the silence find it out by their own deadline. From the Watch's next question on, nothing
// asks the store but the Watch. While the bucket's keys cannot be listed either, a slice that has just started may not
// know of a mark that its former owner has answered. No message wakes that agent until one of the two answers again.
//
// # The order of the reads
//
// Work on one mark reads the answer that stands, then the mark, and for a mark without an answer then the end of the
// log. It waits until the slice has passed that end, judges, and writes on the revision of the answer that it read.
// With any other order a message that was sent before the mark can be in neither the answer nor the mailbox, and a list
// that the slice has not read yet looks like a missing one. The end is asked for once for each mark: asking again would
// move it on with each message of the log. The model in tests/models/suspended-marks holds that order.
//
// The end of a list counts in the log in which it was written alone: after a restore under another identity the last
// entry can be the end of an earlier agent. A list of another owner refuses the mark in the present log alone, too.
//
// # The writes
//
// The answer is one message on its own revision, without a condition on the slice's owner. A former owner can
// still answer a mark that the present one has not answered yet. The present owner's write is refused then,
// and it looks again. So no late answer stands over waiting mail, and the slice needs no batch.
//
// # What counts as waiting
//
// Mail waits when it may wait. So an unknown record, a list from before a loss of the log, and an answer
// that was given under other stores all say that mail waits: the owner starts the agent, which reads its
// mail and is suspended again. What says so without the newest copy, as a listener that serves the session, counts also
// while the slice does not know that copy yet.
//
// An answer rests on the stores that the slice names at the start of the work and still names right before the write.
package marks
