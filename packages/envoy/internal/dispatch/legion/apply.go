package legion

// apply.go holds the intake's apply path of one state message: the message
// across the attempts its runner makes at it (messageAttempt, deliveryOf); one attempt, its batch
// and the read the batch calls for (applyMessage, applyBatch, answerRead), the fill from the stream
// a handling makes first and what the last one came to (fillGate, Intake.fillBefore, fillFirst),
// and the take of a message judge takes (takeMessage, recordMessage); what the message comes to on
// its project's position (judge, judgeDelivery, ownRead); the read a message of a store the cursor
// drops calls for (callRead); and the read a message the database refused for good calls for
// (readRefused, refusedForGood, skipRefused). The intake's lifecycle, its wiring and each message's
// delivery are in intake.go, the cursor in cursor.go and the read rule in read_rule.go, a message
// past stateMaxWaiting in crowded.go, the fill of a cursor from the stream in fill.go, the replay
// before a whole read's record in replay.go, and the whole read in whole_read.go.

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	natsgo "github.com/nats-io/nats.go"
)

// callRead is the read a message that project's cursor finishes unapplied as a message of a store
// it drops (cursor.finishesUnapplied) calls for, on current, the cursor its batch holds
// (applyBatch): the message has waited on the project's runner behind any read in flight, so
// current is the cursor that read left. The message calls for no read of its own, but it may be
// the setting's own daemon's: until a good read of that daemon has given the cursor a store, no
// read has shown whether it serves another store or the same store behind another URL, and a
// daemon the cursor follows in another store can be redeployed into the store a write recorded
// (previousStateID) with no write of the setting, after which each of its messages is of a store
// the cursor drops. Its id is the old daemon's, so the intake cannot tell the two apart. So where
// a call no message makes would make a read now (cursor.readFor: an owed read that is due and that
// no message holds), whatever store the cursor holds, callRead queues the project's starting point
// on the project's runner behind the message (startingPoint), which makes that read as such a
// call. Such a read is owed already, and the read rule makes it at most once a minute, so an old
// daemon that still publishes adds no read the project does not owe. The message does not wait for
// it, never holds it, and is acknowledged unapplied at once;
// the read rule starts the project's whole reads ReadRetryAfter apart. At most one such call waits
// per project (waitingCounts.calling), until it has run, so the messages of such a store that the
// runner judges meanwhile join it and queue none: a read the daemon never answers lasts the
// accept bound and RequestTimeout (fetchSnapshot), longer than ReadRetryAfter, so each call queued
// behind it would find the read due again and make one more, back to back on the project's
// runner. callRead marks the call in the counts of the subscription it reads (Intake.waiting), and
// the call takes its mark out of those counts as it ends, so the marks of a later subscription are
// left as they are.
func (in *Intake) callRead(project string, current cursor) {
	if !current.readFor("", in.clock.Now(), 0, false, nil).read {
		return
	}
	in.mu.Lock()
	calling := in.waiting.calling
	if calling[project] {
		in.mu.Unlock()
		return
	}
	calling[project] = true
	in.mu.Unlock()
	called := func() {
		in.mu.Lock()
		delete(calling, project)
		in.mu.Unlock()
	}
	if !in.durable.Queue(project, func(ctx context.Context) {
		defer called()
		in.startingPoint(ctx, project, false, false)
	}) {
		called()
		return
	}
	if in.callQueued != nil {
		in.callQueued(project)
	}
}

// messageAttempt is one message on its runner, across the attempts untilDone makes at it.
type messageAttempt struct {
	message stateMessage
	bytes   int
	msg     *natsgo.Msg
	// seq is the message's sequence in the stream, which names it as the message that holds its
	// project's owed read (cursor.readHolder), and delivered how many times this durable has
	// delivered it, which the log lines name: a take-over that creates the durable again starts it
	// again at 1, so the hold's own count is the cursor's (stateMaxHolds). Both are read off the
	// message's JetStream metadata (deliveryOf).
	seq       int64
	delivered uint64
	// pending is a whole read this message made that is not recorded yet, and what its replay
	// answered (readWhole, fetchedRead), readMade whether one was recorded (makeRead), after which
	// the message calls for no read of its own (ownRead) and its delivery makes no other read
	// (cursor.readFor), and readGood whether that read was a good one that kept or moved the cursor
	// (readKept, readMoved), after which a message still past the next sequence is no event of the
	// daemon read (judge).
	pending  fetchedRead
	readMade bool
	readGood bool
	// fill is what the attempt's last fill of its project's cursor from the stream came to, before
	// it goes to the read rule (fillFirst), none before the first.
	fill fillGate
	// cursor is the project's cursor as the last batch read it (applyBatch, judgeCrowded), and
	// reason the whole read that batch found the message calls for (judge, judgeCrowded), or the
	// read a message the database refused calls for (readRefused), which the log line of a message
	// held or acknowledged unapplied names.
	cursor cursor
	reason string
	// back is how long the message goes back to the stream for, unacknowledged: above zero where it
	// holds its project's owed read, and 0 where it is acknowledged. released is whether it went
	// back stateMaxHolds times and the cursor no longer names it as the read's holder. holds is
	// which of the hold's hand-backs the cursor counts this one as, where it goes back, and how
	// many it counted, where it is released. answered sets the three.
	back     time.Duration
	released bool
	holds    int
	// refusal is the database's refusal for good of the message's batch, once there is one: the
	// message is not tried again, and one whole read is made of its project (readRefused).
	refusal *pgconn.PgError
}

// answered sets the message's back, released and holds from answer, the read rule's answer for it
// (cursor.readFor, through answerRead or judgeCrowded). applyBatch, readRefused and judgeCrowded
// call it once the write that recorded answer has committed, and never before.
func (a *messageAttempt) answered(answer readAnswer) {
	a.back, a.released, a.holds = answer.back, answer.release, answer.holds
}

// deliveryOf is msg's sequence in the stream (bus.Stream), which tells the message that holds its
// project's owed read from every other one (cursor.readHolder), and how many times this durable
// has delivered it (NumDelivered), which the log lines name. It is 0 and 0 for a message with no
// JetStream metadata, which no read rule holds: no delivery of the durable is one.
func deliveryOf(msg *natsgo.Msg) (seq int64, delivered uint64) {
	meta, err := msg.Metadata()
	if err != nil {
		return 0, 0
	}
	return int64(meta.Sequence.Stream), meta.NumDelivered
}

// applyMessage is one attempt at a message: its batch (applyBatch), or the whole read the batch
// found is to be made first (cursor.readFor). The read waits on the daemon, so it is made outside
// the batch's transaction (makeRead), and the attempt is then made again: the batch decides once
// more on the cursor the read left. A read that is owed and not due is recorded owed by the batch
// (answerRead), which takes the message or leaves it unapplied as judge says, and the message goes
// back to the stream where it holds the owed read (messageAttempt.back). A read that startBlocked
// blocks ends the attempt as that rule says (outcomeEarlierBuild). A batch the database refuses
// for good (refusedForGood) is not tried again: it calls for one whole read of the project
// (readRefused), and deliver logs the refusal.
//
// Before a message past the next sequence goes to the read rule (outcomeFill, applyBatch), and
// before a read that can move the cursor, the project's cursor is filled from the stream
// (fillFirst). The attempt is made again on the cursor the fill left. A fill that stopped is made
// once for each delivery; a successful fill can run again if a later message owes the gap read
// again. Where every retained message was taken, the gap is no longer owed and the read rule
// decides again without it. A read that still has a reason is made after that fill.
func (in *Intake) applyMessage(ctx context.Context, attempt *messageAttempt) (outcome, error) {
	if attempt.refusal != nil {
		return in.readRefused(ctx, attempt)
	}
	result, read, err := in.applyBatch(ctx, attempt)
	if refusal := refusedForGood(err); refusal != nil {
		attempt.refusal = refusal
		return in.readRefused(ctx, attempt)
	}
	if err != nil {
		return result, err
	}
	if result == outcomeFill {
		return in.fillFirst(ctx, attempt)
	}
	if read == nil {
		return result, nil
	}
	if blocked, err := in.startBlocked(ctx, read.reason); err != nil || blocked {
		if blocked && attempt.cursor.heldBy(attempt.seq) {
			err = owe(ctx, in.pool, attempt.message.Project, readAnswer{release: true}, attempt.seq)
		}
		return outcomeEarlierBuild, err
	}
	if attempt.fill.beforeRead(*read) {
		return in.fillFirst(ctx, attempt)
	}
	return in.makeRead(ctx, attempt, *read)
}

// fillFirst fills the cursor of the attempt's project from the state messages the stream holds on
// the lane its message came on (Intake.fillBefore), and answers outcomeAgain, so the attempt is
// judged again on the cursor the fill left.
func (in *Intake) fillFirst(ctx context.Context, attempt *messageAttempt) (outcome, error) {
	return in.fillBefore(ctx, &attempt.fill, attempt.msg, attempt.message.Project, attempt.msg.Subject)
}

// fillBefore fills project's cursor from the state messages the stream holds on subject
// (Intake.fill), its database steps tried again in place while the handling lasts (fillInPlace),
// records on gate what the fill came to, and answers outcomeAgain, so the handling goes on from the
// cursor the fill left. msg is the message the handling holds, nil for none. It is the one fill
// step of a message's attempts (fillFirst) and of a starting point (Intake.startingPoint).
func (in *Intake) fillBefore(ctx context.Context, gate *fillGate, msg *natsgo.Msg, project, subject string) (outcome, error) {
	result, err := in.fillInPlace(ctx, msg, project, subject, 0)
	if err != nil {
		return outcomeDone, err
	}
	gate.last = &result
	return outcomeAgain, nil
}

// fillGate is what the last fill of one handling of a project came to (Intake.fillBefore): of a
// message's attempts (messageAttempt) or of a starting point (Intake.startingPoint). last is nil
// before the handling fills its project's cursor from the stream (Intake.fill).
type fillGate struct {
	last *fillResult
}

// unfilled reports whether the handling has made no fill yet: a cursor with no stream position is
// filled before its message is judged (applyBatch).
func (g fillGate) unfilled() bool {
	return g.last == nil
}

// mayFill reports whether the handling may fill again: it has made no fill yet, or the last one
// took every message the stream held, so a message stored after that fill's end is taken by the
// next fill, never recorded inside a snapshot. A fill that stopped at a gap the stream does not
// hold or at a boundary, or that could not fill (fillUnavailable), is made once in the handling,
// which goes on as it stands.
func (g fillGate) mayFill() bool {
	return g.last == nil || *g.last == fillFilled
}

// blocked reports whether the last fill stopped at a run or store boundary the cursor alone cannot
// order (fillBlocked).
func (g fillGate) blocked() bool {
	return g.last != nil && *g.last == fillBlocked
}

// beforeRead reports whether read is preceded by a fill: a read made where a sequence gap may stand
// (owedRead.noGap), which can move the cursor past what the stream holds, where the handling made
// no fill yet, or where its last fill took every message and the read is for a gap
// (owedRead.forGap): a message stored after that fill's end owes it again.
func (g fillGate) beforeRead(read owedRead) bool {
	return !read.noGap() && (g.last == nil || (*g.last == fillFilled && read.forGap()))
}

// readRefused is the whole read a message the database refused for good calls for
// (ReadReasonRefused): the read's rows then hold the daemon's state, the refused message's events
// among it, since the daemon commits each event before it publishes it. The read rule decides it as
// it decides every read a message calls for (answerRead), and what the rule owes is recorded
// through the pool, since no batch is open. A read that is due is made (makeRead), the cursor
// filled from the stream first where a gap is among its reasons (fillFirst), and readRefused
// then decides again on the cursor the read left, the message calling for no read of its own once
// one was made for it (ownRead). A read that is not due is recorded owed, and once that is written
// the message goes back to the stream where it holds the owed read, and is acknowledged otherwise
// (messageAttempt.answered). Nothing is read for a key that is no Dispatch project, or for a
// project whose cursor does not follow its source (its starting point is the read a message or a
// take-over makes), or where the cursor finishes the message unapplied
// (cursor.finishesUnapplied); a holder of a store the cursor drops calls for no reason
// (cursor.drops). Nothing is read either where the database refuses for good
// the read's record as well, the record of the owed read, or the project's position itself (a key
// it does not take): the message is acknowledged all the same. Any other failure of the database
// is tried again in place, as every database step is.
func (in *Intake) readRefused(ctx context.Context, attempt *messageAttempt) (outcome, error) {
	if !attempt.readMade {
		if _, err := in.skipRefused(ctx, attempt.message.Project, attempt.message, attempt.msg.Subject, attempt.seq); err != nil {
			return outcomeDone, err
		}
	}
	source, current, found, err := in.position(ctx, attempt.message.Project)
	finishes, dropped := current.finishesUnapplied(attempt.message, source.Identity(), attempt.seq)
	if err != nil || !found || !current.follows(source.Identity()) || finishes {
		if refusedForGood(err) != nil {
			err = nil
		}
		return outcomeDone, err
	}
	attempt.reason = ownRead(ReadReasonRefused, attempt.readMade)
	if dropped {
		attempt.reason = ""
	}
	answer, err := in.answerRead(ctx, in.pool, attempt, current, attempt.reason)
	if err != nil {
		if refusedForGood(err) != nil {
			err = nil
		}
		return outcomeDone, err
	}
	if !answer.read {
		attempt.answered(answer)
		return outcomeDone, nil
	}
	read := answer.of(source)
	if attempt.fill.beforeRead(read) {
		return in.fillFirst(ctx, attempt)
	}
	result, err := in.makeRead(ctx, attempt, read)
	if refusedForGood(err) != nil {
		return outcomeDone, nil
	}
	return result, err
}

// refusedForGood is the Postgres error err carries where it is one no retry can write: SQLSTATE
// class 22, a data exception (a value its column's type does not take), or class 23, an
// integrity constraint violation. nil for every other error, a lost connection, a lock timeout
// or a statement a trigger raised among them, which a retry may write.
func refusedForGood(err error) *pgconn.PgError {
	var refusal *pgconn.PgError
	if errors.As(err, &refusal) && (strings.HasPrefix(refusal.Code, "22") || strings.HasPrefix(refusal.Code, "23")) {
		return refusal
	}
	return nil
}

// answerRead runs the read rule (cursor.readFor) on current for reason, the whole read the
// attempt's message calls for, and answers what the rule decides. A read made now for a message of
// another store carries that message's store (readAnswer.store). Where the rule makes no read now,
// answerRead first records what the rule owes (owe) through db: the batch's transaction
// (applyBatch), or the pool (readRefused). The caller sets the message's answer from it afterwards
// (messageAttempt.answered).
func (in *Intake) answerRead(ctx context.Context, db Execer, attempt *messageAttempt, current cursor, reason string) (readAnswer, error) {
	answer := current.readFor(reason, in.clock.Now(), attempt.seq, attempt.readMade, nil)
	if answer.read {
		if reason == ReadReasonStore {
			answer.store = attempt.message.StateID
		}
		return answer, nil
	}
	if err := owe(ctx, db, attempt.message.Project, answer, attempt.seq); err != nil {
		return readAnswer{}, err
	}
	return answer, nil
}

// judge is what a message comes to on the position its project's transaction holds: the cursor
// and the parts of a split transaction held for it. It answers the outcome of the message where no
// whole read is made first, outcomeDone for a message whose events above the position are taken,
// and the reason of the whole read the message calls for, "" for none, which applyBatch hands to
// the read rule (answerRead). A message whose read was made (readMade) is judged again on the
// cursor the read left. judge answers every reason but ReadReasonStart through ownRead, so that
// message calls for no read of its own other than a starting point:
//
//   - A message of a store the cursor drops (cursor.drops), the store recorded by a write that
//     named another daemon, or a store marked as no daemon of the project, is never applied,
//     whatever else holds (outcomeForgotten), and calls for no read here, not even a starting
//     point: the source's daemon may not have published it, and a failed starting read is one
//     that no message holds. What it does from there is drops' rule, which applyBatch follows
//     through cursor.finishesUnapplied.
//   - A project whose cursor does not follow its source calls for a read (ReadReasonStart): a
//     project with an address that no read has read since it was written, and a project with no
//     address whose daemon no read has recorded from a snapshot, since it was created or since a
//     delete forgot its daemon. It is due ReadRetryAfter after the project's newest whole read
//     began, as every read is, and where it is not due it is owed and held as every read is
//     (cursor.readFor). Nothing of the message is applied where no read is made first
//     (outcomeNoStore): no read has said which store the source's daemon counts in, and the
//     starting read holds the message's events.
//   - A cursor that holds no store, one whose every read since the setting was written failed,
//     takes no message (outcomeNoStore), since no good read has said which store the source's
//     daemon counts in. The message may be of the daemon the setting named before, which still
//     publishes under the same project, and none of its messages is applied once the setting
//     names another. The read owed since the last one failed holds the message's events.
//   - A message whose stateId is not the cursor's is counted in another store, and nothing of it
//     is applied (outcomeOtherStore). It calls for a read (ReadReasonStore), so a daemon whose
//     store was replaced is found again.
//   - After a good whole read the message called for (readGood), a message whose first sequence
//     is still past the next one is no event of the daemon read: the daemon commits each event
//     before it publishes it, so the read holds every event published before it (outcomeBeyond),
//     whatever reason a message past the cap added while the read was in flight (judgeCrowded).
//     Any other message is taken.
//   - Otherwise a message that does not follow the position (stateMessage.unfollowed: a gap, a
//     boot that does not follow, a part that does not continue the held parts) calls for a read,
//     and where no read is made first it is finished unapplied (outcomeUnfollowed). The read holds
//     its events, and taking it would move the cursor past events never applied: no message is
//     applied beyond the starting point's stateSeq and what the stream has delivered since. A
//     message whose first sequence is past the next one has the cursor filled from the stream
//     first, once for each delivery unless later messages owe another gap after a completed fill
//     (applyBatch, Intake.fill): judge is then asked again. A remaining gap calls for a snapshot
//     that authorizes replay across the missing intervals (Intake.replaySnapshot). A boot that
//     follows the position and whose schema version moved (stateMessage.movesSchema) calls for a
//     read (ReadReasonSchema) and is taken, as is every message that follows. A boot above the
//     position of a project whose address is typed (ReadSource.typed) calls for a read
//     (ReadReasonAddress) and is taken: the daemon that booted may be of a release that answers
//     the snapshot request, whose first good answer retires the address (recordWhole). Either read
//     is made where no sequence gap stands, so it keeps the cursor where it stands and its
//     snapshot pending (cursor.keeps): the boot and the events after it are taken in their order,
//     and the snapshot is recorded after the events at or below its sequence (takeMessage).
//
// fillOne asks judge of each message a fill reads back from the stream, after a run rule of its
// own, and takes a message judge takes as a delivery takes it (takeMessage). The rules a delivery
// takes after judge are judgeDelivery's.
func judge(current cursor, held []part, source ReadSource, message stateMessage, readMade, readGood bool) (outcome, string) {
	identity := source.Identity()
	if current.drops(message, identity) {
		return outcomeForgotten, ""
	}
	if !current.follows(identity) {
		return outcomeNoStore, ReadReasonStart
	}
	result, reason := outcomeDone, ""
	switch {
	case current.stateID == nil:
		result = outcomeNoStore
	case *current.stateID != message.StateID:
		result, reason = outcomeOtherStore, ReadReasonStore
	case readGood:
		if current.lastSeq != nil && message.FirstSeq > *current.lastSeq+1 {
			result = outcomeBeyond
		}
	default:
		reason = message.unfollowed(current, held)
		switch {
		case reason != "":
			result = outcomeUnfollowed
		case message.movesSchema(current, held):
			reason = ReadReasonSchema
		case source.typed() && message.bootsAbove(current, held):
			reason = ReadReasonAddress
		}
	}
	return result, ownRead(reason, readMade)
}

// judgeDelivery is what the attempt's delivery comes to on the position applyBatch's transaction
// holds (current, held, source): judge's answer, but for three rules of a delivery's own, the first
// taken before judge and the other two on its answer. Each reason goes through ownRead. A message a
// fill reads back from the stream takes none of the three (fillOne): no message a fill reads is at
// or below the stream position; the fill stops at a message of another run at or below the
// cursor's sequence and owes the boot read for it (fillBoundary); and for a cursor with no stream
// position it places a message of another run from its whole scan (placeFill), so it takes a boot
// of that run at the cursor's next sequence, which the second rule leaves unfollowed in a delivery.
//   - A message of another run of the cursor's store at or below its stream position that holds
//     the owed read (passedRun; one that holds none is finished before it is judged, passedByFill)
//     is never applied and calls for no read of its own (outcomeForgotten), and still makes or
//     holds the owed read, or no delivery would: the fill that set the position took the cursor's
//     run past it, and its run's higher counter must not take the cursor back.
//   - Where the cursor names its run and sequence, a message of another run of its store that the
//     cursor cannot order is not followed (outcomeUnfollowed): with no stream position, any such
//     message, since the cursor alone cannot place it against its baseline, and with one, a
//     message at or below the cursor's sequence, a daemon whose counter went back. Where judge
//     gives no reason, it calls for the gap read with no stream position, which the fill before
//     the read places, and for the boot read with one.
//   - A message past the cursor's stream position, after the attempt's last fill stopped at a run
//     or store boundary (fillGate.blocked), is not followed either, and calls for the gap read
//     where judge gives no reason: no delivery passes that boundary until a read orders both sides
//     of it.
func judgeDelivery(current cursor, held []part, source ReadSource, attempt *messageAttempt) (outcome, string) {
	message := attempt.message
	if current.follows(source.Identity()) && current.passedRun(message, attempt.seq) {
		return outcomeForgotten, ""
	}
	result, reason := judge(current, held, source, message, attempt.readMade, attempt.readGood)
	fallback := ReadReasonGap
	switch {
	case current.lowerRun(message) || current.streamSeq == nil && current.lastSeq != nil && current.ofOtherRun(message):
		if current.streamSeq != nil {
			fallback = ReadReasonBoot
		}
	case attempt.fill.blocked() && current.streamSeq != nil && attempt.seq > *current.streamSeq:
	default:
		return result, reason
	}
	if reason == "" {
		reason = ownRead(fallback, attempt.readMade)
	}
	return outcomeUnfollowed, reason
}

// ownRead is the rule that a message whose whole read was made calls for no read of its own: it
// answers "" where readMade is set, and reason, the read the message calls for, otherwise. The
// read that was made holds the message's events, since the daemon commits each event before it
// publishes it, and the message is judged again on the cursor that read left. A read the cursor
// still owes, the read that was made having failed, is held and not made again in the same
// delivery (cursor.readFor). judge answers every reason but ReadReasonStart through it, and
// readRefused its ReadReasonRefused.
func ownRead(reason string, readMade bool) string {
	if readMade {
		return ""
	}
	return reason
}

// applyBatch takes the attempt's message in one transaction that holds the project's position
// (lockPosition, and the parts held for it, heldParts). A message whose hold of the owed read a
// write of the setting that named another URL, or a delete, ended (cursor.releases) is finished
// unapplied at this delivery and holds no read, and its store is marked as no daemon of the
// project where the project has an address (endHold). Any other message is judged (judge), and
// applyBatch hands the read it calls for to the read rule (answerRead).
// A message the cursor finishes unapplied (cursor.finishesUnapplied) writes nothing, hands no
// read to the rule, and queues on the project's runner behind it the call for the owed read that
// callRead decides. A holder of a store the cursor drops goes on to the rule with no reason of its
// own (judge) and is never applied (cursor.drops). A message of another run of the cursor's store
// at or below the cursor's stream position is finished with nothing owed (passedByFill), but
// where it holds the owed read it goes on to the rule with no reason of its own and is never
// applied (judgeDelivery).
// A message that does not follow the position because its first sequence is past the next one
// (stateMessage.beyondNext) writes nothing and hands no read to the rule, where the attempt has
// not had the cursor filled yet: it answers outcomeFill, and the caller fills the cursor from the
// stream (fillFirst) and tries again.
// Where the rule makes a read now, the batch writes nothing and answers that read: the caller makes
// it outside the transaction (makeRead) and tries again. Otherwise the transaction records what the
// rule owes (answerRead, owe), and the message comes to judge's outcome: it is acknowledged once
// its batch commits, or goes back to the stream where it holds the owed read, which is set once the
// commit succeeds (messageAttempt.answered). A message judge takes is taken in the same
// transaction (takeMessage). A message judge leaves unapplied writes nothing else (outcomeNoStore,
// outcomeOtherStore, outcomeUnfollowed, outcomeBeyond), and neither does one of a key that is no
// Dispatch project (outcomeDropped), which no legion table may hold a row of.
func (in *Intake) applyBatch(ctx context.Context, attempt *messageAttempt) (outcome, *owedRead, error) {
	message := attempt.message
	project := message.Project
	tx, err := in.pool.Begin(ctx)
	if err != nil {
		return outcomeDone, nil, fmt.Errorf("open the transaction of the Legion state events of %s: %w", project, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	source, current, found, err := lockPosition(ctx, tx, project)
	if err != nil {
		return outcomeDone, nil, err
	}
	if !found {
		return outcomeDropped, nil, nil
	}
	if current.releases(attempt.seq) {
		attempt.cursor = current
		result, err := endHold(ctx, tx, project, current, attempt.seq, message.StateID, source)
		return result, nil, err
	}
	if current.follows(source.Identity()) && current.holdsStore(message.StateID) && current.streamSeq == nil && attempt.fill.unfilled() {
		return outcomeFill, nil, nil
	}
	if current.passedByFill(message, source.Identity(), attempt.seq) {
		return outcomeDone, nil, nil
	}
	// A deferred read does not prove whether an old-baseline delivery follows a retained message
	// of the new baseline. Recheck the stream before taking anything past its durable position. A
	// message of a store the cursor drops is never taken, and the fill leaves it to this delivery,
	// so it moves no position: rechecking for it would ask for the same fill forever.
	if current.follows(source.Identity()) && attempt.fill.mayFill() && current.streamSeq != nil && attempt.seq > *current.streamSeq &&
		!current.drops(message, source.Identity()) &&
		(slices.Contains(current.readReasons, ReadReasonBoot) || slices.Contains(current.readReasons, ReadReasonStore)) {
		return outcomeFill, nil, nil
	}
	held, err := heldParts(ctx, tx, project)
	if err != nil {
		return outcomeDone, nil, err
	}
	result, reason := judgeDelivery(current, held, source, attempt)
	attempt.cursor, attempt.reason = current, reason
	if finishes, _ := current.finishesUnapplied(message, source.Identity(), attempt.seq); finishes {
		in.callRead(project, current)
		return result, nil, nil
	}
	if result == outcomeUnfollowed && attempt.fill.mayFill() && message.beyondNext(current, held) {
		return outcomeFill, nil, nil
	}
	answer, err := in.answerRead(ctx, tx, attempt, current, reason)
	if err != nil {
		return outcomeDone, nil, err
	}
	if answer.read {
		read := answer.of(source)
		return outcomeDone, &read, nil
	}
	// The batch commits from here: a read it recorded owed is part of it, and so is the holder it
	// recorded or released, so the message's answer is set once the commit succeeds.
	if result == outcomeDone {
		if _, err := takeMessage(ctx, tx, project, message, attempt.bytes, current, held, attempt.msg.Subject, attempt.seq); err != nil {
			return outcomeDone, nil, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return outcomeDone, nil, fmt.Errorf("commit the Legion state events of %s: %w", project, err)
	}
	attempt.answered(answer)
	return result, nil, nil
}

// takeMessage takes message, which judge takes (outcomeDone), inside tx, which holds project's
// position: current is the cursor tx locked and held the parts held for it (lockPosition,
// heldParts). subject is the state lane the message came on and streamSeq its sequence in the
// stream, 0 for a message with no JetStream metadata. A delivery's batch takes its message through
// it (applyBatch), and so does a fill each message it reads back from the stream (Intake.fill), so
// a message is taken alike whichever brought it. It reports whether it moved the cursor's stream
// position (moveCursor); a message it does not take moves none.
//
// It records the message (recordMessage), and where it took the message, moves the cursor to the
// message's sequence and run, and to the schema version of a boot among the events, and its stream
// position to streamSeq where it stands below, or stands at none, with subject as its lane
// (moveCursor); a message with no JetStream metadata moves no stream position.
func takeMessage(ctx context.Context, tx pgx.Tx, project string, message stateMessage, bytes int, current cursor, held []part,
	subject string, streamSeq int64) (bool, error) {
	taken, schemaVersion, err := recordMessage(ctx, tx, project, message, bytes, current, held)
	if err != nil || !taken {
		return false, err
	}
	// The cursor keeps its store: judge takes only a message of the cursor's own store, and no
	// message at all while the cursor holds none. A message cannot give the cursor a store, since
	// it cannot show it is of the daemon the setting names: after a setting names another daemon,
	// the one it named before may still publish under the same project, and its stateId would then
	// pass for the named daemon's store. Only a good whole read of the daemon the setting names
	// sets the store (cursor.afterRead).
	move := cursorMove{seq: &message.Seq, run: message.Run, schemaVersion: schemaVersion, streamSeq: streamSeq, subject: &subject}
	return moveCursor(ctx, tx, project, move)
}

// recordMessage records message inside tx, as takeMessage takes it, all but the move of the
// cursor: current is the cursor whose sequence the message's events are counted past, and held the
// parts held for it. It reports whether it took the message, and the schema version of a boot among
// the events it took, nil for none; its caller moves the cursor (moveCursor). The replay records a
// message of the snapshot's run, or of another run, so (Intake.replayOne), and moves only the
// stream position past it, which keeps the cursor's baseline until the snapshot's record.
//
// One of the held parts delivered again, a message at or below the position, and a message with
// more of its transaction to come, which is held (holdPart), are not taken. The last message of a
// transaction, including one continuing held parts, applies every event of it above the cursor,
// the held parts' and its own, each field at its last value in sequence order, written where it
// differs from legion_current's (recordEvents); one legion_reads row of kind `events` at the
// message's `at` with the bytes of every message of the transaction; then the parts deleted, and
// the batch's announcement on StateChannel, which Postgres sends at the commit. Where the cursor
// moves from below the sequence of a snapshot a read kept pending (readKept, keepPending) to it or
// past it, in the snapshot's store, the batch records the snapshot's observations between the
// events at or below that sequence and those above it (recordObservations), which writes only the
// values the events did not carry, and deletes it (takePending); one the cursor stood at or past
// already is deleted unrecorded.
func recordMessage(ctx context.Context, tx pgx.Tx, project string, message stateMessage, bytes int, current cursor, held []part) (
	taken bool, schemaVersion *int64, err error) {
	// A message judge takes that has parts held before it continues them (unfollowed), or is one
	// of them delivered again.
	if n := len(held); n > 0 && message.Seq <= held[n-1].lastSeq {
		return false, nil, nil
	}
	// The transaction's events in sequence order: the held parts', then the message's own.
	var transaction []stateEvent
	size := bytes
	for _, one := range held {
		transaction = append(transaction, one.events...)
		size += one.bytes
	}
	transaction = append(transaction, message.Events...)
	events := eventsAfter(transaction, current.lastSeq)
	if len(events) == 0 {
		return false, nil, nil
	}
	if message.More {
		return false, nil, holdPart(ctx, tx, project, message, bytes)
	}
	// A snapshot a read kept pending (readKept) at a sequence this batch reaches is recorded
	// between the events at or below that sequence and those above it, so each event is its own
	// change and the snapshot writes only what the events did not carry. One the cursor stood at or
	// past before the batch, as a process of an earlier release leaves it, or one of another store,
	// is stale and dropped unrecorded; takePending deletes it either way.
	pending, err := takePending(ctx, tx, project, message.Seq)
	if err != nil {
		return false, nil, err
	}
	if pending != nil && (pending.stateID != message.StateID || (current.lastSeq != nil && *current.lastSeq >= pending.seq)) {
		pending = nil
	}
	before, after := events, []stateEvent(nil)
	if pending != nil {
		cut := slices.IndexFunc(events, func(event stateEvent) bool { return event.Seq > pending.seq })
		if cut < 0 {
			cut = len(events)
		}
		before, after = events[:cut], events[cut:]
	}
	if len(before) > 0 {
		if _, err := recordEvents(ctx, tx, project, message.At, lastValues(before)); err != nil {
			return false, nil, err
		}
	}
	if pending != nil {
		if _, err := recordObservations(ctx, tx, project, pending.at, pending.observations); err != nil {
			return false, nil, err
		}
	}
	if len(after) > 0 {
		if _, err := recordEvents(ctx, tx, project, message.At, lastValues(after)); err != nil {
			return false, nil, err
		}
	}
	if _, err := tx.Exec(ctx, insertRead, project, message.At, true, nil, size, readKindEvents, nil); err != nil {
		return false, nil, fmt.Errorf("store the Legion state events of %s: %w", project, err)
	}
	for _, event := range events {
		if event.Kind == eventBoot {
			schemaVersion = &event.SchemaVersion
		}
	}
	if len(held) > 0 {
		if _, err := tx.Exec(ctx, `delete from legion_event_parts where project = $1`, project); err != nil {
			return false, nil, fmt.Errorf("delete the held state events of %s: %w", project, err)
		}
	}
	return true, schemaVersion, NotifyRead(ctx, tx, project)
}

// skipRefused advances past a message whose events the database refuses for good, without writing
// those events, and owes a refused read on the same cursor. Later retained messages remain separate
// changes; the read keeps its observations pending rather than merging those messages into them.
// It rechecks the source, store and held parts under the cursor lock after the refused transaction
// rolled back, so a settings reset cannot be undone by the refusal's recovery. It reports whether
// it moved the cursor's stream position: it moves it with the cursor where the message follows it
// and carries a stream sequence, and a scan of a cursor that had none names what it passed then
// (Intake.namePlacement).
func (in *Intake) skipRefused(ctx context.Context, project string, message stateMessage, subject string, streamSeq int64) (bool, error) {
	tx, err := in.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	source, current, found, err := lockPosition(ctx, tx, project)
	if err != nil || !found {
		return false, err
	}
	if !current.follows(source.Identity()) || !current.holdsStore(message.StateID) {
		return false, nil
	}
	held, err := heldParts(ctx, tx, project)
	if err != nil {
		return false, err
	}
	moved := false
	if current.lastSeq != nil && message.Seq > *current.lastSeq && message.unfollowed(current, held) == "" {
		positioned, err := moveCursor(ctx, tx, project, cursorMove{seq: &message.Seq, run: message.Run, streamSeq: streamSeq, subject: &subject})
		if err != nil {
			return false, err
		}
		if _, err := tx.Exec(ctx, `delete from legion_event_parts where project = $1`, project); err != nil {
			return false, err
		}
		moved = positioned
	}
	if err := oweAgain(ctx, tx, project, source.Identity(), []string{ReadReasonRefused}); err != nil {
		return false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return false, err
	}
	return moved, nil
}
