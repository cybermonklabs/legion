package legion

// replay.go holds a whole read's replay of the state messages the notification stream holds past
// its cursor, before the read's snapshot is recorded (Intake.replaySnapshot, replayResult), and
// the record of each message it replays (Intake.replayOne). It places a cursor with no stream
// position by the placement step the fill takes too (placer, placement.go).

import (
	"context"
	"fmt"
	"time"

	natsgo "github.com/nats-io/nats.go"
)

// replayResult is what a whole read's replay found and did (Intake.replaySnapshot). readWhole keeps
// it beside the read until the read is recorded (fetchedRead), and the record reads from it what
// the read comes to on the cursor (recordWhole) and sets the stream position past its floor
// (cursor.afterRead).
type replayResult struct {
	floor int64 // the highest stream sequence the replay recorded or passed as the snapshot's; 0 for none
	// seq is the highest sequence of the snapshot's run the replay recorded: the counter of the
	// snapshot's prefix while the cursor keeps its old baseline, so a retry or a take-over can still
	// tell restored low counters from old high ones (replayOne).
	seq       int64
	retryOwed bool // a replayed commit owed the read for retry
	// deferred is a replay that met a newer message of the cursor's run past the live suffix, or a
	// message of another run above the snapshot that nothing orders against it: the read is
	// deferred (readDeferred) until a later snapshot orders both. What the replay recorded before
	// that message stays recorded, each message as its own change, and the cursor stays where those
	// records left it.
	deferred bool
	// baselineUnplaced is whether the stream did not place the baseline of the cursor the replay
	// placed against (cursor.baselineUnplaced): the cursor had no stream position, or a marked one.
	// The replay sets it where the read is of the source the cursor follows and the cursor holds a
	// baseline (cursor.holdsBaseline), before it asks what the read comes to, so a failed read's
	// replay sets it too; a replay made again for the same read keeps it, whatever the first one's
	// commits did to the cursor's stream position.
	baselineUnplaced bool
	// done is whether the replay of the read is over: it acted on its pass's last step and named
	// what it passed, or it places nothing for the read (beginReplay answered no pass). A replay
	// made again for the same read then does nothing, so it logs no second position line.
	done bool
	// pass is the replay's pass over the stream (replayPass), nil until the replay has begun one, and
	// for a read it places nothing for.
	pass *replayPass
}

// replayPass is a replay's pass over the messages its survey read back: their placement step
// (place), the place of the message the pass stands at (at), or the end of the pass past the last
// one, and the step decided there (step), which the replay acts on before the pass moves on
// (next). A replay of the same read made again, after the stream, the database or the read's
// record failed, goes on with the same pass: it acts again on the step it stopped at, places every
// other message as the first did, whatever the first one's commits did to the cursor, and meets no
// message twice, so it names none twice and logs no second position line.
type replayPass struct {
	place *placer
	at    int
	step  placeStep
}

// newReplayPass is a pass of place over its scan that stands at the first message.
func newReplayPass(place *placer) *replayPass {
	pass := &replayPass{place: place}
	pass.step = pass.decide()
	return pass
}

// decide is the placement step's decision on the message the pass stands at, or on the end of the
// pass past the last one.
func (pass *replayPass) decide() placeStep {
	if pass.at < len(pass.place.scan.messages) {
		return pass.place.step(pass.at, pass.place.scan.messages[pass.at])
	}
	return pass.place.end()
}

// settle answers the step the replay acts on where the pass stands: where the step waits for the
// delivery fact, what the fact that fact reads decides (placer.settle), and where the fact places
// the baseline before every message, the step at the first message, from which the pass starts
// again (stepRestart): the replay recorded nothing before the fact was read. Where fact fails, the
// step still waits, and settle reads the fact again when the replay is made again.
func (pass *replayPass) settle(fact func() (bool, error)) (placeStep, error) {
	for {
		step, err := pass.place.settle(pass.step, fact)
		if err != nil {
			return step, err
		}
		pass.step = step
		if step.kind != stepRestart {
			return step, nil
		}
		pass.at = 0
		pass.step = pass.decide()
	}
}

// next moves the pass past the step the replay acted on, to the next message's, and reports
// whether the pass goes on. A later message of the snapshot's run in the cursor's store
// (stepLive), a deferral (stepDefer, stepNoFloor) and the end of the pass (stepEnd) end it, and the
// pass stays at that step.
func (pass *replayPass) next() bool {
	switch pass.step.kind {
	case stepLive, stepDefer, stepNoFloor, stepEnd:
		return false
	}
	pass.at++
	pass.step = pass.decide()
	return true
}

// replaySnapshot replays, before read's snapshot is recorded, the state messages the notification
// stream holds past the cursor of owed's project, for the delivery of msg, nil for none, which it
// tells NATS is still in hand every applyLastRetry, and moves result on with what it found and did.
// result is what the replays of the same read answered before, whose pass it goes on with
// (replayPass), the zero result for the first; it holds what a replay that fails part way got to.
//
// A snapshot authorizes missing intervals, not replacement of retained transitions. Past the
// cursor's baseline, a message of the cursor's run, of another run of the cursor's store, or of
// the snapshot's verified store is history: each is recorded where the stream holds it, and only
// the cursor's run and the snapshot's move the baseline counter, so the stream position never
// passes a message the replay neither recorded nor left to its own delivery. The snapshot's store
// is recorded even where the cursor marked it as no daemon of the project, a mark the good read
// clears (cursor.afterRead); a message of any other store, one the cursor drops among them, is
// skipped. The stream end observed at the start bounds the scan. Nothing after a newer
// snapshot-baseline message is recorded, and a later old-baseline message there defers the cutover
// until a later snapshot can order both.
//
// The replay reads back the messages it scans before it records any (survey), and records from
// what it read back, deciding each by the placement step (placer.step). Past a known stream
// position every message is past the baseline. Where that position is marked (cursor.marked), one
// the replay of a read before, which was not recorded, gave the cursor under a baseline the stream
// does not place, or a later one a fill moved that mark to, the replay scans from the stream's first
// message, counts the messages at or below the position only in the store's order, and judges the
// late rows past it as for a cursor with no stream position. A cursor with no stream position is
// placed as the scan goes: the replay records nothing until a message places the baseline behind
// it, skips what it met before as the baseline's or older where a message of the cursor's run at or
// below its sequence placed it, and otherwise names it unplaced (unplacedLine), which the snapshot
// then covers. Nothing stored before the last message of the cursor's run at or below its sequence
// places the baseline (retained.anchor), whatever a restore of the store left before it. A message
// of the snapshot's store, or of the cursor's above its sequence, stored above the stream end read
// before the request (wholeRead.floor) was stored after the read began, so after the baseline, and
// places it; a floor that could not be read places nothing. A message of another run of the
// cursor's store above its sequence places it by the store's sequence, unless the store's sequence
// steps down after it (retained.down). A message of the cursor's store at or below its sequence,
// of another run, is late (storeOrder): recorded where the scan shows the store's sequence went
// back after the baseline, or where the cursor's own message comes before it; unplaced where
// Dispatch sees a restore it cannot place; and otherwise the snapshot's already and skipped
// without a WARN. A message of another run of the snapshot's store above the snapshot's sequence
// is recorded where it was stored before the snapshot was taken, and left to its delivery where it
// was stored after; where the store's sequence went back and neither the floor nor a retained
// message of the snapshot's run orders it, the read is deferred, so the next read, with a floor of
// its own, orders it (placer.unorderable).
//
// Each read of such a cursor logs positionLine once, and names the messages it passed unplaced
// right after each commit that moves the cursor's stream position, past which no later scan reads
// them, and at its end (Intake.namePlacement). A replay made again for the same read goes on with
// the first one's pass, so it logs the line no second time and names nothing twice; the read a
// deferral owes is another read, whose replay names again what it meets again.
func (in *Intake) replaySnapshot(ctx context.Context, owed owedRead, msg *natsgo.Msg, read *wholeRead, result *replayResult) error {
	if in.stored == nil || result.done {
		return nil
	}
	if result.pass == nil {
		pass, err := in.beginReplay(ctx, owed, msg, read, result)
		if err != nil {
			return err
		}
		if pass == nil {
			result.done = true
			return nil
		}
		result.pass = pass
	}
	pass, project := result.pass, owed.source.Project
	p := pass.place
	name := func() {
		if p.baselineUnplaced {
			in.namePlacement(project, scanRead, p, "reasons", owed.joined)
		}
	}
	fact := func() (bool, error) { return lastMoveDelivered(ctx, in.pool, project) }
	progress := time.Now()
	for {
		if msg != nil && time.Since(progress) >= applyLastRetry {
			in.inProgress(msg)
			progress = time.Now()
		}
		step, err := pass.settle(fact)
		if err != nil {
			return err
		}
		switch step.kind {
		case stepOlder, stepLateHeld, stepUnordered:
			// The snapshot holds it or covers it: the position may pass it, or its delivery would
			// owe a read whose replay, past the position, records it.
			if step.passes {
				result.floor = max(result.floor, int64(p.scan.messages[pass.at].stored.Sequence))
			}
		case stepPlaces, stepRestored, stepAfter:
			m := p.scan.messages[pass.at]
			recorded, held, err := in.full(ctx, project, m)
			if err != nil {
				return err
			}
			if held {
				positioned, err := in.replayOne(ctx, project, read, result, &recorded.message, recorded.stored)
				if err != nil {
					return err
				}
				if positioned {
					name()
				}
			}
			result.floor = max(result.floor, int64(m.stored.Sequence))
		case stepNoFloor:
			if !result.retryOwed {
				if err := oweAgain(ctx, in.pool, project, read.source, []string{ReadReasonRetry}); err != nil {
					return err
				}
				result.retryOwed = true
			}
			result.deferred = true
		case stepDefer:
			result.deferred = true
		}
		if !pass.next() {
			break
		}
	}
	// The pass's last step: the held parts the read covers are completed, and what the pass passed
	// is named.
	if _, err := in.replayOne(ctx, project, read, result, nil, storedMessage{}); err != nil {
		return err
	}
	name()
	result.done = true
	return nil
}

// beginReplay begins the replay of read, made for owed, for the delivery of msg (replaySnapshot):
// where read is of the source that project's cursor follows and the cursor holds a baseline
// (cursor.holdsBaseline), it sets result.baselineUnplaced, and answers the pass over the messages
// the stream holds past the cursor, read back (survey) and placed by the replay's placement step
// (replayPlacer). It answers no pass for a read the replay places nothing for: where there is no
// cursor to replay against, where the read names no snapshot, and for a failed read or one kept
// where no sequence gap stands, which it logs. A stream or database failure answers its error,
// before the replay committed anything.
func (in *Intake) beginReplay(ctx context.Context, owed owedRead, msg *natsgo.Msg, read *wholeRead, result *replayResult) (*replayPass, error) {
	project := owed.source.Project
	source, current, found, err := in.position(ctx, project)
	if err != nil || !found {
		return nil, err
	}
	if source.Identity() != read.source || !current.holdsBaseline(read.source) {
		return nil, nil
	}
	result.baselineUnplaced = current.baselineUnplaced()
	// Before it replays, a read counts as kept only where it is made where no sequence gap stands:
	// the stream holds every event above the cursor, so such a read needs no replay.
	switch came := current.outcomeOf(owed, read); {
	case came == readFailed, came == readKept && owed.noGap():
		if result.baselineUnplaced {
			by := placedFailed
			if came == readKept {
				by = placedKept
			}
			in.logPlaced(project, scanRead, by, "reasons", owed.joined)
		}
		return nil, nil
	}
	if read.stateID == nil || read.stateSeq == nil {
		return nil, nil
	}
	// The cursor's lane holds its store's messages; another store's can come on another lane.
	subject, start := stateSubject, uint64(1)
	if current.streamSubject != nil && current.holdsStore(*read.stateID) {
		subject = *current.streamSubject
	}
	if !result.baselineUnplaced {
		start = uint64(*current.streamSeq) + 1
	}
	through, err := in.stored.LastStoredSequence(ctx, subject)
	if err != nil {
		return nil, in.streamReadFailed(ctx, err, project, subject, "read the retained replay boundary")
	}
	scan, err := in.survey(ctx, msg, project, subject, start, through, current, read)
	if err != nil {
		return nil, err
	}
	return newReplayPass(replayPlacer(current, read, scan, result.baselineUnplaced)), nil
}

// replayOne records message, which the replay of read places after the cursor's baseline, nil for
// none, and completes the held parts the read covers, in one transaction that holds the project's
// position, and reports whether it moved the cursor's stream position, a message the database
// refuses for good among them (skipRefused). result is what the replay
// recorded so far, which it moves on. A message of the cursor's run, or of its store where the
// cursor names no run, is taken as any message (takeMessage). A message of the snapshot's run or of
// another run is recorded with the cursor's baseline kept until the snapshot's record
// (recordMessage), while the stream position passes it (moveCursor): the first such commit of a
// read also owes the read for retry, which no fill takes out (fillEnd), so a stop before the record
// leaves a read that records the snapshot and moves the baseline, not a position past messages the
// baseline does not hold.
func (in *Intake) replayOne(ctx context.Context, project string, read *wholeRead, result *replayResult, message *stateMessage,
	stored storedMessage) (bool, error) {
	tx, err := in.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	source, current, found, err := lockPosition(ctx, tx, project)
	if err != nil || !found {
		return false, err
	}
	if source.Identity() != read.source || !current.follows(read.source) || current.stateID == nil {
		return false, nil
	}
	replayed, kept, positioned := result.seq, false, false
	take := func(message stateMessage, bytes int, held []part, subject string, sequence int64) error {
		if current.holdsStore(message.StateID) && !current.ofOtherRun(message) {
			// The cursor's run, or its store where it names no run to tell another by.
			moved, err := takeMessage(ctx, tx, project, message, bytes, current, held, subject, sequence)
			positioned = positioned || moved
			return err
		}
		// Only the cursor's run and the snapshot's count the baseline sequence: the snapshot's prefix
		// may interleave with the old store's suffix, and only its final record changes the
		// baseline, so a retry or a take-over can still identify old-store messages interleaved with
		// it.
		after := current
		snapshotRun := read.ofSnapshotRun(message)
		switch {
		case snapshotRun:
			after.lastSeq, after.run, after.stateID = &replayed, &message.Run, &message.StateID
		case current.holdsStore(message.StateID) || message.StateID == *read.stateID:
			after.lastSeq, after.run = nil, &message.Run
		default:
			return fmt.Errorf("no verified snapshot replay anchor for %s's retained run %s", project, message.Run)
		}
		taken, _, err := recordMessage(ctx, tx, project, message, bytes, after, held)
		if err != nil {
			return err
		}
		if snapshotRun && !message.More && message.Seq > replayed {
			replayed = message.Seq
		}
		if !taken {
			return nil
		}
		kept = true
		if sequence == 0 {
			return nil
		}
		// Stream progress still makes each retained message once. The move keeps the cursor's
		// baseline, so where the stream did not place it, the position it moves to does not either.
		moved, err := moveCursor(ctx, tx, project, cursorMove{streamSeq: sequence, subject: &subject, unplaced: current.baselineUnplaced()})
		positioned = positioned || moved
		return err
	}
	held, err := heldParts(ctx, tx, project)
	if err != nil {
		return false, err
	}
	if len(held) > 0 {
		last := held[len(held)-1]
		complete := stateMessage{Project: project, Run: last.run, StateID: last.stateID,
			FirstSeq: last.firstSeq, Seq: last.lastSeq, At: read.at, Events: last.events}
		ofSnapshot := read.ofSnapshotRun(complete)
		covered := current.ofRun(complete) || (ofSnapshot && last.lastSeq <= *read.stateSeq) ||
			(!ofSnapshot && (current.ofOtherRun(complete) || last.stateID == *read.stateID))
		if covered && (message == nil || (!message.continues(last) &&
			(message.Run != last.run || message.StateID != last.stateID || message.Seq > last.lastSeq))) {
			if err := take(complete, last.bytes, held[:len(held)-1], "", 0); err != nil {
				return false, err
			}
			// A take deletes the parts only where parts precede the one completed (recordMessage),
			// and another run's counter cannot show a later replay that a lone part was taken.
			if _, err := tx.Exec(ctx, `delete from legion_event_parts where project = $1`, project); err != nil {
				return false, fmt.Errorf("delete the held state events of %s: %w", project, err)
			}
			_, current, _, err = lockPosition(ctx, tx, project)
			if err != nil {
				return false, err
			}
			held = nil
		}
	}
	if message != nil {
		if err := take(*message, len(stored.Data), held, stored.Subject, int64(stored.Sequence)); err != nil {
			if refusedForGood(err) != nil {
				_ = tx.Rollback(ctx)
				return in.skipRefused(ctx, project, *message, stored.Subject, int64(stored.Sequence))
			}
			return false, err
		}
	}
	if kept && !result.retryOwed {
		if err := oweAgain(ctx, tx, project, read.source, []string{ReadReasonRetry}); err != nil {
			return false, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return false, err
	}
	result.seq, result.retryOwed = replayed, result.retryOwed || kept
	return positioned, nil
}
