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
// it beside the read until the read is recorded (fetchedRead), and the record decides what the read
// comes to on the cursor from it (cursor.outcomeOf) and sets the stream position past its floor
// (cursor.afterRead).
type replayResult struct {
	floor int64 // the highest stream sequence the replay recorded or passed as the snapshot's; 0 for none
	// seq is the highest sequence of the snapshot's run the replay recorded: the counter of the
	// snapshot's prefix while the cursor keeps its old baseline, so a retry or a take-over can still
	// tell restored low counters from old high ones (replayOne).
	seq       int64
	retryOwed bool // a replayed commit owed the read for retry
	// deferred is a read that records nothing: a newer message of the cursor's run past the live
	// suffix, or a message of another run above the snapshot that nothing orders against it.
	deferred bool
	// named is whether the replay logged the read's position line, and namedThrough the highest
	// stream sequence of a message it named unplaced: a replay the read makes again, after a record
	// that failed, logs the line no second time and names only what it meets for the first time
	// (Intake.namePlacement).
	named        bool
	namedThrough uint64
}

// namedAt is where a project's cursor stood, with no stream position, when a read's replay that
// deferred named the messages it passed unplaced, and the highest stream sequence it named
// (Intake.named). A deferred read moves the cursor nowhere, so the read made again meets those
// messages again while the cursor stands there, and names none of them twice. The first delivery's
// fill can meet them first instead: it knows no snapshot, so it may see no restore and pass them as
// late rows the baseline holds, which is why the deferred read names them itself.
type namedAt struct {
	position fillPosition
	through  uint64
}

// namedBefore is the highest stream sequence of project's messages that a deferred read's replay
// named while the cursor stood at current, as it stands now, 0 for none.
func (in *Intake) namedBefore(project string, current cursor) uint64 {
	in.mu.Lock()
	defer in.mu.Unlock()
	at, ok := in.named[project]
	if !ok {
		return 0
	}
	if at.position != positionOf(current) {
		delete(in.named, project)
		return 0
	}
	return at.through
}

// deferredNamed records that a deferred read's replay of project's cursor current named its
// messages through stream sequence through (namedAt).
func (in *Intake) deferredNamed(project string, current cursor, through uint64) {
	if through == 0 {
		return
	}
	in.mu.Lock()
	defer in.mu.Unlock()
	in.named[project] = namedAt{position: positionOf(current), through: through}
}

// replaySnapshot replays, before read's snapshot is recorded, the state messages the notification
// stream holds past the cursor of owed's project, for the delivery of msg, nil for none, which it
// tells NATS is still in hand every applyLastRetry, and answers what it found and did. prior is
// what an earlier replay of the same read answered, from which it goes on.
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
// position every message is past the baseline. A cursor with no stream position is placed as the
// scan goes: the replay records nothing until a message places the baseline behind it, skips what
// it met before as the baseline's or older where a message of the cursor's run at or below its
// sequence placed it, and otherwise names it unplaced (unplacedLine), which the snapshot then
// covers. Nothing stored before the last message of the cursor's run at or below its sequence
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
// them, and at its end (Intake.namePlacement). A replay made again for the same read, or for the
// read a deferral owes while the cursor stands where it stood, names only what it meets for the
// first time (replayResult.namedThrough, namedAt).
func (in *Intake) replaySnapshot(ctx context.Context, owed owedRead, msg *natsgo.Msg, read *wholeRead, prior replayResult) (replayResult, error) {
	result := prior
	if in.stored == nil {
		return result, nil
	}
	project := owed.source.Project
	source, current, found, err := in.position(ctx, project)
	if err != nil || !found {
		return result, err
	}
	if source.Identity() != read.source || !current.follows(read.source) || current.stateID == nil || current.lastSeq == nil {
		return result, nil
	}
	legacy := current.streamSeq == nil
	logOnce := func(by string) {
		if legacy && !result.named {
			in.logPlaced(project, scanRead, by, "reasons", owed.joined)
			result.named = true
		}
	}
	// Before it replays, a read counts as kept only where it is made where no sequence gap stands:
	// the stream holds every event above the cursor, so such a read needs no replay.
	switch current.outcomeOf(owed, read, replayResult{}, true, false) {
	case readFailed:
		logOnce(placedFailed)
		return result, nil
	case readKept:
		logOnce(placedKept)
		return result, nil
	}
	if read.stateID == nil || read.stateSeq == nil {
		return result, nil
	}
	// The cursor's lane holds its store's messages; another store's can come on another lane.
	subject, start := stateSubject, uint64(1)
	if current.streamSubject != nil && current.holdsStore(*read.stateID) {
		subject = *current.streamSubject
	}
	if !legacy {
		start = uint64(*current.streamSeq) + 1
	}
	through, err := in.stored.LastStoredSequence(ctx, subject)
	if err != nil {
		return result, in.streamReadFailed(ctx, err, project, subject, "read the retained replay boundary")
	}
	scan, err := in.survey(ctx, msg, project, subject, start, through, current, read)
	if err != nil {
		return result, err
	}
	p := replayPlacer(current, read, scan)
	if legacy {
		// An earlier replay of this read that named messages ended with the cursor where it stood,
		// since a commit that moved the stream position leaves the cursor one with a position, and so
		// did a deferred read before it; this replay meets those messages again, and maybe more.
		p.logged, p.namedThrough = result.named, max(result.namedThrough, in.namedBefore(project, current))
	}
	name := func() {
		if legacy {
			in.namePlacement(project, scanRead, p, "reasons", owed.joined)
			result.named, result.namedThrough = p.logged, p.namedThrough
		}
	}
	finish := func() (replayResult, error) {
		if _, err := in.replayOne(ctx, project, read, &result, nil, storedMessage{}); err != nil {
			return result, err
		}
		name()
		if legacy && result.deferred {
			in.deferredNamed(project, current, result.namedThrough)
		}
		return result, nil
	}
	progress := time.Now()
	for at := 0; ; at++ {
		var step placeStep
		if at < len(scan.messages) {
			if msg != nil && time.Since(progress) >= applyLastRetry {
				in.inProgress(msg)
				progress = time.Now()
			}
			step = p.step(at, scan.messages[at])
		} else {
			step = p.end()
		}
		if step.kind == stepDelivery {
			delivered, err := lastMoveDelivered(ctx, in.pool, project)
			if err != nil {
				return result, err
			}
			step = p.delivery(delivered)
		}
		switch step.kind {
		case stepRestart:
			at = -1
		case stepOlder, stepLateHeld, stepUnordered:
			// The snapshot holds it or covers it: the position may pass it, or its delivery would
			// owe a read whose replay, past the position, records it.
			if step.passes {
				result.floor = max(result.floor, int64(scan.messages[at].stored.Sequence))
			}
		case stepPlaces, stepRestored, stepAfter:
			m := scan.messages[at]
			recorded, held, err := in.full(ctx, project, m)
			if err != nil {
				return result, err
			}
			if held {
				positioned, err := in.replayOne(ctx, project, read, &result, &recorded.message, recorded.stored)
				if err != nil {
					return result, err
				}
				if positioned {
					name()
				}
			}
			result.floor = max(result.floor, int64(m.stored.Sequence))
		case stepNoFloor:
			if !result.retryOwed {
				if err := oweAgain(ctx, in.pool, project, read.source, []string{ReadReasonRetry}); err != nil {
					return result, err
				}
				result.retryOwed = true
			}
			result.deferred = true
			return finish()
		case stepDefer:
			result.deferred = true
			return finish()
		case stepLive, stepEnd:
			return finish()
		}
	}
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
			positioned = positioned || moved && sequence != 0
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
		kept, positioned = true, positioned || sequence != 0
		if sequence == 0 {
			return nil
		}
		// Stream progress still makes each retained message once.
		return moveCursor(ctx, tx, project, cursorMove{streamSeq: sequence, subject: &subject})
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
