package legion

// read_rule.go holds the one read rule every call for a whole read decides by: the read a call
// makes or owes (owedRead, readOf), what the rule answers each call (cursor.readFor, readAnswer),
// with the whole read in flight it reads (readInFlight), when the project's next read is due
// (readOwed, readDueIn, dueAfter), the reasons made where no sequence gap stands (noGapReason),
// what a read comes to on the cursor (readOutcome, cursor.outcomeOf, cursor.keeps), the bounds of
// a message's hold of an owed read (holdAtLeast, stateMaxHolds), and what the rule owes, recorded
// on the cursor's row (owe, oweAgain, dropOwed). What a read's record leaves on the cursor is
// cursor.afterRead's rule, in cursor.go, and the record itself is in read_record.go.

import (
	"context"
	"fmt"
	"slices"
	"time"
)

// holdAtLeast is the shortest time a message that holds its project's owed read goes back to the
// stream for (cursor.readFor), so a message that comes back a moment before the read is due on
// Dispatch's clock does not come straight back again.
const holdAtLeast = time.Second

// stateMaxHolds is how many times one message goes back to the stream holding its project's owed
// whole read (cursor.readFor): the hand-back that waits for the read to be due, where the message
// arrived inside ReadRetryAfter of the start of the last read, and one for each read its deliveries
// made that failed or that the intake cut short (Intake.readWhole), each until ReadRetryAfter after
// that read began, and one for each of its deliveries past the cap, beside the runner, which makes
// no read and goes back, due or not (judgeCrowded). The cursor counts the hand-backs beside the
// holder (cursor.readHolds): 1 when it records the message as the holder, one more at each
// hand-back after it (owe), and 0 once it names no holder. A take-over that creates the durable
// again starts the message's NumDelivered again at 1; every take-over keeps the cursor's count, so
// the bound holds for the message across every take-over. Neither a take-over's call for the read
// nor a settings change's makes a read while the message holds it, a starting read's included, and
// neither defers a call for it (cursor.readFor, Intake.startingPoint), so neither adds a read to
// the hold. A write of the setting, a delete included, either leaves the holder and its count as
// they are or ends the hold, by the rule that resetCursor and cursor.reset hold whole, so no write
// starts the count again. A message whose hold a write ended is acknowledged unapplied at its next
// delivery (outcomeReleased), and another message may then hold the read from a count of 1. A
// holder that has gone back stateMaxHolds times holds the read no more: its next delivery is
// acknowledged; on the project's runner it makes the read first where it is due (readFor), and on
// its crowded key it makes none (judgeCrowded). Where a read is still owed then, for the reasons
// the cursor holds (readReasons, as afterRead and owe leave them), the cursor names no holder from
// then on (readAnswer.release), and the read waits for the project's next message, boot, settings
// change or take-over, which makes it once it is due, as every failed read is made. A read waits
// 70 s at the most (the snapshot's accept and transfer bounds, or the accept bound and the address
// read's RequestTimeout), so each message holds the durable's ack floor below it for about 13
// minutes at the most, however many take-overs and writes of the setting there are, and a
// take-over replays at most that long of messages (consumerConfig). One case is past that bound: a
// write of another URL or a delete that ends a hold while maxReleasedHolders messages released
// before it are all still out, whose oldest record then goes (cursor.reset), so that message may
// hold a read again for about 13 minutes more.
const stateMaxHolds = 10

// owedRead is a whole read to make: the read source whose daemon it reads, the reason its
// legion_reads row records, and every reason it is made for in the order they called for it,
// reason first (joined), which its log line names (Intake.logRead). clears is the reasons the cursor
// owed when the read was decided, which its record clears; what the record leaves of a reason that
// a message adds while the read is in flight (judgeCrowded) is cursor.afterRead's rule.
//
// store is the store of the message that makes the read where that message is of another store
// than the cursor's (ReadReasonStore), and "" for every other read, a read that no message makes
// among them: a good read that finds the cursor's store unchanged marks it as no daemon of the
// project (cursor.afterRead, foreign_state_ids).
type owedRead struct {
	source ReadSource
	reason string
	joined []string
	clears []string
	store  string
}

// readOf is the whole read of source's daemon made for reason alone, decided while the cursor owed
// no read: its record clears no reason.
func readOf(source ReadSource, reason string) owedRead {
	return owedRead{source: source, reason: reason, joined: []string{reason}}
}

// noGap reports whether every reason the read is made for is one made where no sequence gap stands
// (noGapReason): a read a good answer leaves the cursor where it stands for (keepsCursor,
// cursor.keeps), and that the intake cuts short where the messages behind it pile up on the
// project's runner (Intake.readWhole, stateKeepWaiting).
func (o owedRead) noGap() bool {
	if len(o.joined) == 0 {
		return false
	}
	for _, reason := range o.joined {
		if !noGapReason(reason) {
			return false
		}
	}
	return true
}

// keepsCursor reports whether every reason keeps the cursor when a good answer is ahead in the
// same store: address/schema reads, a store read that finds the store unchanged, and recovery of
// a refused message. These retain their own reasons on failure. Only address/schema reads are
// cut short for the waiting messages (noGap).
func (o owedRead) keepsCursor() bool {
	if len(o.joined) == 0 {
		return false
	}
	for _, reason := range o.joined {
		if !noGapReason(reason) && reason != ReadReasonStore && reason != ReadReasonRefused {
			return false
		}
	}
	return true
}

// forGap reports whether gap is among the read's reasons. A completed fill removes it; missing
// intervals require snapshot-authorized replay, and a failed stream request is retried.
func (o owedRead) forGap() bool {
	return slices.Contains(o.joined, ReadReasonGap)
}

// noGapReason reports whether reason calls for a read where no sequence gap stands, so that the
// stream still holds every event above the cursor when the read is made: the read of a typed
// address (ReadReasonAddress) and of a boot that moved the store's schema (ReadReasonSchema).
func noGapReason(reason string) bool {
	return reason == ReadReasonAddress || reason == ReadReasonSchema
}

// readOutcome is what a whole read comes to on its project's cursor, which the read's replay
// (Intake.replaySnapshot), its record (recordWhole, recordLate), the cursor it leaves
// (cursor.afterRead) and the delivery that made it (Intake.makeRead) act on. cursor.outcomeOf
// decides it from the cursor and the read, and each caller adds what its own call knows besides.
type readOutcome int

const (
	// readFailed is a read that failed (wholeRead.failure): it leaves its reasons owed, and records
	// its observations but where the intake's replay places nothing against them (recordWhole).
	readFailed readOutcome = iota
	// readDeferred is a good read whose replay deferred the cutover (replayResult.deferred), which
	// its record decides (recordWhole): it records its legion_reads row and none of its
	// observations, owes the read again, and leaves the cursor, the pending snapshot and the held
	// parts as its replay left them, until a later snapshot orders both baselines.
	readDeferred
	// readKept is a good read that leaves the cursor where it stands (cursor.keeps): its
	// observations wait pending at its stateSeq (keepPending).
	readKept
	// readMoved is every other good read: its record moves the cursor to its stateSeq (afterRead).
	// A late answer's record moves no cursor, and keeps nothing pending (recordLate).
	readMoved
)

// outcomeOf is what read, made for owed, comes to on the cursor c (readOutcome): failed, kept where
// it leaves the cursor where it stands (keeps), and moved otherwise. Each caller adds the one fact
// of its call that neither the cursor nor the read holds:
//   - the replay, before it runs, takes a kept read as kept only where it is made where no sequence
//     gap stands (owedRead.noGap): only such a read needs no replay, since the stream holds every
//     event above the cursor (Intake.replaySnapshot);
//   - the record of a good read whose replay deferred the cutover makes it readDeferred
//     (recordWhole);
//   - the record of a late answer makes a kept read readMoved where a whole read of the project
//     began after it, whose record is the newer word (recordLate).
func (c cursor) outcomeOf(owed owedRead, read *wholeRead) readOutcome {
	switch {
	case read.failure != nil:
		return readFailed
	case c.keeps(owed, read):
		return readKept
	}
	return readMoved
}

// keeps reports whether read, a good read made for owed, leaves the cursor where it stands; it is
// asked of a good read alone (outcomeOf). It does where every reason of the read leaves the cursor
// so (owedRead.keepsCursor), and the read is of the source the cursor follows, in the store the
// cursor holds, at a stateSeq past the cursor's. Such a read is made at a boot that follows the
// cursor, or at a take-over: to retire a typed address at its daemon's first good snapshot answer
// (ReadReasonAddress), or to take what a migration of the daemon's store rewrote outside any event
// (ReadReasonSchema); or for a message of another store, where the read finds the cursor's store
// unchanged (ReadReasonStore); or for a message whose events the database refused for good
// (ReadReasonRefused). The stream still holds every event of the store above the cursor: the
// daemon commits each event before it publishes it, and publishes every one. A snapshot carries
// each field at its current value alone (State.Observations), and a cursor moved to its stateSeq
// would drop the events between (eventsAfter), so recording it would keep only the last value of
// each field those events moved. Kept where it stands, the cursor takes those events after the
// read in their order, each move recorded as its own change. Such a read records its legion_reads
// row and the retirement of the address it made, keeps its observations pending at its stateSeq
// (recordWhole, keepPending), and keeps the parts held for the cursor; the batch that moves the
// cursor to that stateSeq records the observations after the events at or below it, which writes
// only what the events did not carry, a migration's rewrites (applyBatch). A store read so kept
// still marks the store of the message that made it (afterRead). A read whose stateSeq is the
// cursor's records its snapshot as every read does: no event stands between. A read made where no
// sequence gap stands that fails is owed again for its own reasons (afterRead), and one that the
// intake cuts short before the messages behind it reach stateMaxWaiting is owed again as it was
// (Intake.readWhole, stateKeepWaiting), its answer recorded once it comes and kept pending where it
// keeps the cursor as the cursor stands then (recordLate), so neither turns into a catch-up. A
// message that passes stateMaxWaiting is taken in order by the fill a message past the cap queues,
// or the one its redelivery makes (judgeCrowded, Intake.fill). A good read made for any other
// reason moves the cursor, and its replay first records the messages the stream retains past the
// cursor that it can place (Intake.replaySnapshot), so no move it places is merged into the
// snapshot. A read that keeps the cursor keeps its stream position too, which still stands below
// every message past the cursor (afterRead). A read whose daemon serves another run than the
// cursor's (sharesRun) moves the cursor as any other read.
func (c cursor) keeps(owed owedRead, read *wholeRead) bool {
	return owed.keepsCursor() && c.follows(read.source) && c.lastSeq != nil &&
		read.stateID != nil && c.holdsStore(*read.stateID) && read.stateSeq != nil && *read.stateSeq > *c.lastSeq &&
		c.sharesRun(read)
}

// owe records on project's cursor, through db (a batch's transaction, or the pool), what answer
// owes (cursor.readFor): its reason after the reasons the read is owed for already; the message at
// stream sequence seq as the owed read's holder where answer records it so (readAnswer.hold); the
// hand-backs of the holder counted to answer's holds where answer sends the message back; and no
// holder and no hand-back at all where answer releases the message that held the read. It writes
// nothing where answer does none of these.
func owe(ctx context.Context, db Execer, project string, answer readAnswer, seq int64) error {
	if answer.owe == "" && answer.back == 0 && !answer.release {
		return nil
	}
	reasons := []string{}
	if answer.owe != "" {
		reasons = append(reasons, answer.owe)
	}
	var holder *int64
	if answer.hold {
		holder = &seq
	}
	var holds *int
	if answer.back > 0 {
		holds = &answer.holds
	}
	if _, err := db.Exec(ctx, `
		update legion_event_cursors
		set read_reasons = read_reasons || $2::text[],
			read_holder = case when $4::boolean then null else coalesce($3, read_holder) end,
			read_holds = case when $4::boolean then 0 else coalesce($5, read_holds) end
		where project = $1
	`, project, reasons, holder, answer.release, holds); err != nil {
		return fmt.Errorf("record the whole read %s owes: %w", project, err)
	}
	return nil
}

// oweAgain records on project's cursor, through db, each of reasons that the cursor does not owe
// yet, in reasons' order, after the reasons it owes, as owe appends one: what a whole read that the
// intake cut short leaves owed (Intake.readWhole), what a message taken or refused by a fill owes
// (Intake.fillOne), an address read a take-over joins to a message's hold (Intake.startingPoint),
// and the address read a write of the same address owes (resetCursor). It writes only where the
// cursor still follows identity (ReadSource.Identity): every other write or a delete of the
// setting resets the cursor to follow no daemon, with no read owed, and the reset calls for a
// starting read. It leaves the holder and its count of hand-backs as they are.
func oweAgain(ctx context.Context, db Execer, project, identity string, reasons []string) error {
	if _, err := db.Exec(ctx, `
		update legion_event_cursors
		set read_reasons = read_reasons || array(
			select owed.reason from unnest($2::text[]) with ordinality as owed(reason, place)
			where owed.reason <> all(read_reasons)
			order by owed.place)
		where project = $1 and state_url = $3
	`, project, reasons, identity); err != nil {
		return fmt.Errorf("record the whole read %s owes again: %w", project, err)
	}
	return nil
}

// dropOwed takes each of reasons out of the reasons project's cursor owes a read for, through db,
// where the cursor still follows identity, the daemon a read was made of (ReadSource.Identity), as
// oweAgain writes only there, and keeps every other reason in its order. Where no reason is left
// owed, it clears the holder and its count of hand-backs, as a good read that leaves nothing owed
// does (afterRead). It reports whether the cursor followed identity, so that the reasons were
// taken out: what the late answer of a read the intake cut short leaves (recordLate,
// Intake.unanswered), and what a fill that took every message the stream holds past the cursor
// leaves (Intake.fill).
func dropOwed(ctx context.Context, db Execer, project, identity string, reasons []string) (bool, error) {
	tag, err := db.Exec(ctx, `
		update legion_event_cursors
		set read_reasons = array(
				select owed.reason from unnest(read_reasons) with ordinality as owed(reason, place)
				where owed.reason <> all($3::text[])
				order by owed.place),
			read_holder = case when read_reasons <@ $3::text[] then null else read_holder end,
			read_holds = case when read_reasons <@ $3::text[] then 0 else read_holds end
		where project = $1 and state_url = $2
	`, project, identity, reasons)
	if err != nil {
		return false, fmt.Errorf("take reasons out of those %s owes a whole read for: %w", project, err)
	}
	return tag.RowsAffected() == 1, nil
}

// readOwed reports whether the cursor owes a whole read: whether it names a reason for one, which
// is what the column read_owed, generated from read_reasons, says too.
func (c cursor) readOwed() bool {
	return len(c.readReasons) > 0
}

// readDueIn is how long after now a whole read of the project may start, whatever its reason, a
// starting read's included: until ReadRetryAfter after the project's newest whole read began
// (lastReadStartedAt). It is 0 where that moment has passed, or where the project has no read to
// wait after.
func (c cursor) readDueIn(now time.Time) time.Duration {
	if c.lastReadStartedAt == nil {
		return 0
	}
	return dueAfter(*c.lastReadStartedAt, now)
}

// dueAfter is how long after now a whole read is due where the project's newest whole read began
// at started: ReadRetryAfter after started, and 0 once that moment has passed.
func dueAfter(started, now time.Time) time.Duration {
	return max(started.Add(ReadRetryAfter).Sub(now), 0)
}

// readInFlight is the whole read in flight on one project's runner (Intake.reading). started is
// when it began, on the intake's clock, so a message past stateMaxWaiting that holds the read after
// it goes back to the stream until ReadRetryAfter after that start. pastCap is the stream sequence
// of the first message past stateMaxWaiting the intake judged since it began, 0 for none: that
// message takes the hold of the read after it (judgeCrowded, Intake.inFlight, cursor.readFor). cut
// cuts the read's fetch short, with a cause that names how many messages wait (readCut), where the
// read is made where no sequence gap stands (owedRead.noGap), and is nil for every other read: the
// intake calls it once stateKeepWaiting of the project's messages are keyed to its runner and
// unfinished, the message that made the read among them, as the read registers and as each
// message is keyed (Intake.cutCrowded). A cancel func is one-shot, so the read is cut once, and
// the cause, the count it names among it, is the first cut's.
type readInFlight struct {
	started time.Time
	pastCap int64
	cut     context.CancelCauseFunc
}

// readAnswer is what the read rule answers a call for a whole read (cursor.readFor).
type readAnswer struct {
	// read is a whole read made now, for reason, the one its legion_reads row records, joined,
	// every reason it is made for in the order they called for it, reason first, and clears, the
	// reasons the cursor owes now, which the read's record clears (owedRead.clears). store is the
	// store of the message that makes the read, where it is of another store (answerRead).
	read   bool
	reason string
	joined []string
	clears []string
	store  string
	// owe is the reason the call adds to the owed read, and "" where it adds none: no read is owed,
	// the read is made now, or the cursor owes it for that reason already.
	owe string
	// back is how long the message that called goes back to the stream for, unacknowledged, where
	// it holds the owed read: the time left until the read is due, holdAtLeast at the least and
	// ReadRetryAfter at the most. It is 0 where the message is acknowledged. hold is whether the
	// cursor records the message as the read's holder, which it does where it names none yet, and
	// where the message takes the hold over from the holder of a read in flight (readFor).
	// release is whether the cursor stops naming the message as the holder, which it does once the
	// message has gone back stateMaxHolds times. holds is the hand-backs the cursor counts once
	// back is recorded, which this one makes, and the hand-backs it counted where release is set.
	back    time.Duration
	hold    bool
	release bool
	holds   int
	// later is, for a call no message makes, the time left until the read the call is for is due,
	// where that read is the starting read (ReadReasonStart) or the read of a typed address
	// (ReadReasonAddress), the read is not due and no message holds it: a wake's or a take-over's
	// call then defers one call of the starting point for when the minute ends (startingPoint). It
	// is 0 for every other call.
	later time.Duration
}

// of is the read answer makes now, of source's daemon.
func (a readAnswer) of(source ReadSource) owedRead {
	return owedRead{source: source, reason: a.reason, joined: a.joined, clears: a.clears, store: a.store}
}

// readFor is the one rule of every whole read, which each call for one decides by: a message's
// (applyBatch, readRefused, judgeCrowded) and a starting point's (startingPoint). reason is the
// read the call needs, "" for none (a call that only makes a read owed already), now is the
// intake's clock, seq is the stream sequence of the message that calls, 0 for a call no message
// makes, and made whether the delivery of that message has made a whole read already
// (messageAttempt.readMade). flight is the whole read in flight on the project's runner where a
// message is judged beside the runner while that read is in flight (judgeCrowded,
// Intake.inFlight), and nil for every other call. A message of a store the cursor drops (drops)
// that the cursor finishes unapplied on the project's runner (finishesUnapplied) calls it as a
// call no message makes, to decide whether to queue the project's starting point, which calls it
// again on the project's runner (callRead). Where the cursor names it as the holder, which it can
// become past stateMaxWaiting while a read is in flight (judgeCrowded), it calls it with no reason
// as the holder (applyBatch, readRefused), so it makes the held read once that read is due and
// goes back to the stream until then. A message on its project's crowded key calls it as a
// delivery that made its read already, so it never makes the read (judgeCrowded).
//
// A read is due ReadRetryAfter after the project's newest whole read began (readDueIn). Where
// flight names a read in flight, that read is the newest: the read after it is due ReadRetryAfter
// after the start of the read in flight.
//
//   - ReadReasonStart is made now and alone where it is due and the delivery has made no read
//     yet, but for a call no message makes where the cursor names a holder (below): each reason
//     its cursor owes is for a daemon the setting no longer names, or for events the read's
//     snapshot holds, if it has a cursor at all. Where it is not due, the project's newest whole
//     read, of any kind, began less than ReadRetryAfter ago: the starting read is owed and held as
//     every read below. A call no message makes that finds it so, and that no message holds,
//     answers the time left until it is due (readAnswer.later).
//   - ReadReasonAddress is a read as any below, and a call no message makes that finds it not due,
//     and that no message holds, answers the time left until it is due as for the starting read:
//     the read of a typed address is deferred to the end of the minute, never dropped.
//   - A call with no reason, where no read is owed, makes no read and owes none.
//   - A call no message makes, where the cursor names a holder, makes no read, due or not,
//     whatever its reason, ReadReasonStart included: it joins the holder's read, which the
//     holder's redelivery makes, the cursor counting its hand-backs on from readHolds. So neither
//     a take-over nor a settings change (startingPoint) adds a read to the hold, whether the
//     cursor follows the setting's daemon or no daemon yet, and the hold's bound (stateMaxHolds)
//     stands however many of them come.
//   - A read that is due is made now, for every reason the cursor owes it for, in the order they
//     called for it, then for reason where it is not among them. It is recorded under the first.
//     Its record clears the reasons the cursor owes now (readAnswer.clears). A reason that a
//     message adds while the read is in flight stays owed where the read fails. A good read clears
//     it too, but where cursor.afterRead owes gap or store with it. A delivery makes one read at
//     the most: where it made one already, the read is held as one that is not due. The minute
//     counts from the read's start, so a read that the daemon answers only after the minute, or
//     never answers within RequestTimeout, is due again as soon as it fails, and its message goes
//     back to the stream rather than reading at once.
//   - Otherwise the read is owed, and reason joins it once: where it is not among the reasons the
//     cursor owes it for. The message that holds the owed read goes back to the stream for the
//     time left until the read is due, holdAtLeast at the least, so that its redelivery makes the
//     read. Every message that holds no read is acknowledged.
//   - A read in flight changes the holder. The first message past stateMaxWaiting since that read
//     began (flight.pastCap) holds the read after it, from a count of 1, whatever message the
//     cursor names as the holder, unless the cursor names that message already. The holder the
//     cursor names holds the read in flight, which clears the reasons it was made for. The read
//     after it is for the events past its snapshot, and only the messages past the cap since it
//     began can carry them.
//   - In every other case, the message that holds the owed read is the message the cursor names as
//     the holder, or the message that calls where the cursor names none. The cursor counts each
//     hand-back (readHolds), and a holder that has gone back stateMaxHolds times holds the read no
//     more: the cursor names no holder from then on (release).
//
// So each project that owes a read holds one message of the durable's window. Where a message
// holds the read, a project that goes quiet is ReadRetryAfter behind at the most, and a read that
// fails sends the message back until ReadRetryAfter after the read began, stateMaxHolds times at
// the most in all, across take-overs too, which make no read of their own meanwhile. A failed
// read that no message holds, a starting point's or one whose message went back stateMaxHolds
// times, is made at the project's next message, boot, settings change or take-over, once it is
// due: the next message to call holds it. A starting read, or a read of a typed address, that a
// write's wake or a take-over finds not due, and that no message holds, is made when it is due by
// one deferred call (startingPoint), which readAnswer.later times.
func (c cursor) readFor(reason string, now time.Time, seq int64, made bool, flight *readInFlight) readAnswer {
	dueIn := c.readDueIn(now)
	if flight != nil {
		dueIn = dueAfter(flight.started, now)
	}
	// A call no message makes joins the read a holder holds rather than making it, a starting
	// read included: the holder's redelivery makes it.
	reads := dueIn == 0 && !made && (seq != 0 || c.readHolder == nil)
	switch {
	case reason == ReadReasonStart && reads:
		return readAnswer{read: true, reason: ReadReasonStart, joined: []string{ReadReasonStart}, clears: c.readReasons}
	case reason == "" && !c.readOwed():
		return readAnswer{}
	case reads:
		// A call with no reason reaches here only where a read is owed, so the read has a reason
		// to be recorded under: the first it was owed for, or the call's own.
		answer := readAnswer{read: true, reason: reason, joined: []string{reason}, clears: c.readReasons}
		if c.readOwed() {
			answer.reason, answer.joined = c.readReasons[0], c.readReasons
			if reason != "" && !slices.Contains(c.readReasons, reason) {
				answer.joined = append(slices.Clone(c.readReasons), reason)
			}
		}
		return answer
	}
	var answer readAnswer
	if reason != "" && !slices.Contains(c.readReasons, reason) {
		answer.owe = reason
	}
	// back is the hand-back delay of a message that holds the read: the time left in the minute,
	// at least holdAtLeast and at most ReadRetryAfter.
	back := min(max(dueIn, holdAtLeast), ReadRetryAfter)
	switch {
	case seq == 0:
		// No message calls: none holds the read. A starting read, or a read of a typed address,
		// that no message holds is due dueIn from now, and a wake or a take-over defers its call
		// for it that long (startingPoint).
		if (reason == ReadReasonStart || reason == ReadReasonAddress) && c.readHolder == nil {
			answer.later = dueIn
		}
	case flight != nil && flight.pastCap == seq && !c.heldBy(seq):
		// The first message past the cap since the read in flight began takes the hold of the
		// read after it, from a count of 1, whatever message the cursor names.
		answer.back = back
		answer.hold, answer.holds = true, 1
	case c.readHolder != nil && *c.readHolder != seq:
		// The cursor names another message as the holder: this one holds none.
	case c.readHolder != nil && c.readHolds >= stateMaxHolds:
		answer.release, answer.holds = true, c.readHolds
	default:
		answer.back = back
		answer.hold, answer.holds = c.readHolder == nil, c.readHolds+1
	}
	return answer
}
