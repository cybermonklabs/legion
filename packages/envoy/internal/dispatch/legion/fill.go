package legion

// fill.go holds the fill of a project's cursor from the state messages the notification stream
// still holds past it: the stored-message reader the intake reads them with (storedMessages), the
// fill and what it comes to (Intake.fill, fillResult, Intake.fillOne, Intake.fillEnd), the
// position its last gap stood at (fillPosition), the fill a message past stateMaxWaiting queues
// (Intake.queueFill), a fill with its database steps tried again in place (Intake.fillInPlace),
// and the stream's last sequence on the state lanes a whole read reads before it begins
// (Intake.streamFloor).

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
)

// storedMessages reads the messages the notification stream stores: the first one at or after a
// stream sequence on a subject (wildcards allowed), nats.ErrMsgNotFound past the last, and the
// newest stream sequence on a subject, 0 for none. bus.Client's NextStoredMessage and
// LastStoredSequence are it, each a request Dispatch's NATS user holds the grant of, and neither
// takes a message of the durable's window. NewIntake gives the intake its bus client (Intake.stored).
type storedMessages interface {
	NextStoredMessage(ctx context.Context, subject string, seq uint64) (bus.StoredMessage, error)
	LastStoredSequence(ctx context.Context, subject string) (uint64, error)
}

// fillResult is what a fill of a project's cursor from the stream came to (Intake.fill).
type fillResult int

const (
	// fillUnavailable is an intake with no stored-message reader or no established source/store,
	// or a cursor whose source moved. Stream failures return an error and block snapshot recording.
	fillUnavailable fillResult = iota
	// fillGap stopped at missing sequences or a counter rollback, or found the cursor where its
	// last fill stopped. A good snapshot must authorize replay across that boundary.
	fillGap
	// fillFilled is a fill that took, in their order, every message of the cursor's store the
	// stream holds past the cursor, and took the gap read out of what the cursor owes.
	fillFilled
	// Later deliveries cannot pass a retained run/store boundary until a read verifies it.
	fillBlocked
)

// String is the result as fillLine names it.
func (r fillResult) String() string {
	switch r {
	case fillGap, fillBlocked:
		return "gap"
	case fillFilled:
		return "filled"
	default:
		return "unavailable"
	}
}

// fillPosition is where a project's cursor stood when a fill stopped at a gap the stream does not
// hold (Intake.gapAt): its sequence and its stream position, each 0 for none. A fill that finds
// the cursor there again answers fillGap with no scan, so the messages a real gap leaves behind it
// do not each read the stream from the cursor to its end; a batch, a read or a fill that moves
// either ends it.
type fillPosition struct {
	lastSeq, streamSeq int64
}

// positionOf is c's position as a fill reads it (fillPosition).
func positionOf(c cursor) fillPosition {
	var position fillPosition
	if c.lastSeq != nil {
		position.lastSeq = *c.lastSeq
	}
	if c.streamSeq != nil {
		position.streamSeq = *c.streamSeq
	}
	return position
}

// fillStep is what one message a fill read back came to (Intake.fillOne).
type fillStep int

const (
	// fillTook is a state message of the project that judge takes, taken (takeMessage).
	fillTook fillStep = iota
	// fillSkipped is a message the fill leaves to its own delivery: one of a store the cursor drops.
	fillSkipped
	// fillStopped is a message the fill stops at: one judge finds past a gap or a boot that does not
	// follow (outcomeUnfollowed), or one the database refuses for good.
	fillStopped
	// fillMoved is a message the fill could not judge on the cursor it began on: the setting was
	// written meanwhile, or the project deleted.
	fillMoved
	// The cursor's counter cannot order this run/store against the messages behind it.
	fillBoundary
)

// fill takes into project's cursor, in their order, the state messages of the cursor's store the
// notification stream holds on subject past the cursor, and answers what it came to (fillResult).
// It runs on the project's runner, outside any transaction of the caller's: before a message whose
// first sequence is past the cursor's next one goes to the read rule (applyBatch, fillFirst),
// before a whole read other than an address/schema-only read (applyMessage, readRefused,
// startingPoint), and where a message past stateMaxWaiting was acknowledged unapplied (queueFill).
// msg is the message whose delivery the fill is made for, which it tells NATS is still in hand
// every applyLastRetry of a long fill, and nil for none. subject is the lane that message came on,
// or the cursor's own lane, or every state lane (stateSubject).
//
// Without a stored-message reader or an established source/store it answers fillUnavailable.
// A null stream position starts at sequence 1 and skips the messages of the cursor's store until
// one places the cursor's baseline (placement.go): a message of the cursor's run (placedCursorRun),
// or a boot at the cursor's next sequence, of any run (placedStoreSequence, stateMessage.bootsNext).
// What it skipped before a message of the cursor's run at or below its sequence is the baseline's
// or older. A message of the cursor's store at or below its sequence, of another run, is late
// (storeOrder): where the store's order shows its sequence went back after the baseline it stops at
// a gap for the read's replay to record it; after a step down of the store's sequence that nothing
// places, it is unplaced, and only the cursor's own message, of its run at exactly its sequence,
// places it after that; otherwise it is a late publish the baseline holds and is skipped with no
// WARN. What it skipped before any other placing message nothing places: where the cursor last
// moved by a delivered message (lastMoveDelivered) those messages, the late ones among them, are
// after the baseline, and it stops at a gap for the read's replay to record them; otherwise it logs
// the unplaced ones (unplacedLine) and goes on. With nothing to place the baseline it stops at a
// gap, and the read places it (replaySnapshot). The first message such a fill takes logs
// positionLine.
// A known position starts after cursor.streamSeq. A prior stopped position answers fillGap
// without scanning. NextStoredMessage then reads each answer's sequence + 1 until ErrMsgNotFound.
// It skips messages that are not state messages of the project (another
// project's, one whose payload does not decode, and a snapshot answer's part, which shares the
// state lane: payloadHead), and judges each of the project's on the cursor as a delivery is judged
// (fillOne), in a transaction of its own. Where it reaches the stream's end with no stop it makes
// sure of it under the cursor's lock and takes ReadReasonGap out of what the cursor owes (fillEnd):
// every message the stream holds past the cursor has been taken, so no gap the stream could fill
// stands. A message it takes is never acknowledged by it and never holds a read: its delivery or
// redelivery later finds it at or below the cursor and is acknowledged as one.
//
// Stream and database failures return their error for fillInPlace to retry while retaining the
// message. They never establish that events are absent. A good snapshot authorizes missing
// intervals, then replaySnapshot records surviving messages individually before observations.
// Each fill that took or skipped messages, or whose pastCap count is positive, logs fillLine.
func (in *Intake) fill(ctx context.Context, msg *natsgo.Msg, project, subject string, pastCap int) (fillResult, error) {
	stoppedEarly := func(result fillResult) {
		if pastCap > 0 {
			in.logger().Info(fillLine, "project", project, "subject", subject, "taken", 0, "skipped", 0, "pastCap", pastCap,
				"result", result.String())
		}
	}
	if in.stored == nil {
		stoppedEarly(fillUnavailable)
		return fillUnavailable, nil
	}
	source, current, found, err := in.position(ctx, project)
	if err != nil || !found {
		return fillUnavailable, err
	}
	identity := source.Identity()
	if !current.follows(identity) || current.stateID == nil || current.lastSeq == nil {
		stoppedEarly(fillUnavailable)
		return fillUnavailable, nil
	}
	in.mu.Lock()
	stopped, stands := in.gapAt[project]
	in.mu.Unlock()
	if stands && stopped == positionOf(current) {
		stoppedEarly(fillGap)
		return fillGap, nil
	}
	from := uint64(1)
	bootstrap := current.streamSeq == nil
	anchored, retainedStore := !bootstrap, false
	var lost, unordered unplaced
	order, late := storeOrder{lastSeq: *current.lastSeq}, 0
	placedBy := ""
	if !bootstrap {
		from = uint64(*current.streamSeq) + 1
	}
	next, through := from, uint64(0)
	var taken, skipped int
	progress := time.Now()
	result := fillFilled
	for {
		if msg != nil && time.Since(progress) >= applyLastRetry {
			in.inProgress(msg)
			progress = time.Now()
		}
		stored, err := in.stored.NextStoredMessage(ctx, subject, next)
		if errors.Is(err, natsgo.ErrMsgNotFound) {
			if !anchored && retainedStore {
				in.stopAt(project, current)
				return fillGap, nil
			}
			ended, more, err := in.fillEnd(ctx, project, identity, subject, next)
			if err != nil {
				return fillUnavailable, err
			}
			if more {
				continue
			}
			result = ended
			break
		}
		if err != nil {
			if ctx.Err() != nil {
				return fillUnavailable, ctx.Err()
			}
			in.logger().Warn(fillReadFailedLine,
				"project", project, "subject", subject, "seq", next, "error", err)
			return fillUnavailable, fmt.Errorf("read retained state messages of %s: %w", project, err)
		}
		next, through = stored.Sequence+1, stored.Sequence
		envelope, of, snapshot := payloadHead(stored.Data)
		if of != project || snapshot {
			skipped++
			continue
		}
		message, err := decodeStateMessage(envelope, stored.Data)
		if err != nil {
			skipped++
			continue
		}
		if bootstrap && !anchored && current.holdsStore(message.StateID) {
			retainedStore = true
			ofCursor := current.run != nil && message.Run == *current.run
			switch order.judge(message, ofCursor, true) {
			case lateRestored:
				// The store's sequence went back after the baseline: the read's replay records it.
				in.stopAt(project, current)
				return fillGap, nil
			case lateHeld:
				late++
				skipped++
				continue
			case lateUnordered:
				unordered.add(stored.Sequence)
				skipped++
				continue
			}
			switch {
			case ofCursor && message.Seq <= *current.lastSeq:
				anchored, placedBy, lost = true, placedCursorRun, unplaced{}
				if message.Seq == *current.lastSeq {
					unordered = unplaced{}
				}
				skipped++
				continue
			case ofCursor || message.bootsNext(current):
				if lost.count > 0 || late > 0 || unordered.count > 0 {
					delivered, err := lastMoveDelivered(ctx, in.pool, project)
					if err != nil {
						return fillUnavailable, err
					}
					if delivered {
						// The baseline came by delivery and has left the stream, so the messages
						// skipped before this one were stored after it: the read's replay records them.
						in.stopAt(project, current)
						return fillGap, nil
					}
					if lost.count > 0 {
						in.warnUnplaced(project, unplacedBefore, lost)
					}
					// The cursor's own message, if it comes later, places the unordered ones.
				}
				anchored, placedBy = true, placedStoreSequence
				if ofCursor {
					placedBy = placedCursorRun
				}
			default:
				lost.add(stored.Sequence)
				skipped++
				continue
			}
		}
		// The cursor's own message is its baseline: everything stored before it is the baseline's or
		// older, an unordered message among them.
		if bootstrap && unordered.count > 0 && current.holdsStore(message.StateID) && current.run != nil &&
			message.Run == *current.run && message.Seq == *current.lastSeq {
			unordered = unplaced{}
		}
		step, err := in.fillOne(ctx, project, identity, message, stored)
		if err != nil {
			return fillUnavailable, err
		}
		if step == fillSkipped {
			skipped++
			continue
		}
		if step == fillTook {
			if bootstrap && taken == 0 {
				in.logPlaced(project, scanFill, placedBy)
			}
			taken++
			if subject == stateSubject {
				subject = stored.Subject
			}
			continue
		}
		result = fillGap
		if step == fillBoundary {
			result = fillBlocked
		}
		if step == fillMoved {
			result = fillUnavailable
		}
		break
	}
	// Once the fill gave the cursor its position, no later read scans these again; until the stream's
	// end or the fill's stop, the cursor's own message could still place them.
	if bootstrap && anchored && (taken > 0 || result == fillFilled) && unordered.count > 0 {
		in.warnUnplaced(project, unplacedRestore, unordered)
	}
	if taken+skipped+pastCap > 0 {
		in.logger().Info(fillLine, "project", project, "subject", subject, "from", from, "through", through,
			"taken", taken, "skipped", skipped, "pastCap", pastCap, "result", result.String())
	}
	return result, nil
}

// fillOne judges message, a state message of project that a fill read back from the stream at
// stored, on the cursor as a delivery is judged (judge), in one transaction that holds the
// project's position as a batch's does (lockPosition, heldParts), and answers what it came to
// (fillStep). identity is the daemon the cursor followed as the fill began; a cursor that follows
// another, or none, or holds no store by now answers fillMoved.
//   - A message judge takes is taken as a delivery's batch takes it (takeMessage), the cursor's
//     stream position moved with it, and a reason judge gives for it (ReadReasonSchema,
//     ReadReasonAddress) owed with no holder where the cursor does not owe it yet, so the read it
//     calls for is made as any owed read is. A message at or below the cursor moves no cursor, and
//     the stream position still moves to it where it stands below.
//   - A message of a store the cursor drops (outcomeForgotten) is skipped. An unverified other
//     store is a boundary: a later message cannot move stream progress past a possible new
//     baseline before a read orders both stores.
//   - A message that does not follow the cursor stops at missing sequences or a counter
//     rollback. A good snapshot later authorizes replay across that boundary.
//   - A message refused for good advances the cursor without its events and owes refused via
//     skipRefused. Later retained messages still run in order; the read keeps its observations
//     pending until those events reach its sequence.
//
// Any other failure of the database answers its error.
func (in *Intake) fillOne(ctx context.Context, project, identity string, message stateMessage, stored bus.StoredMessage) (fillStep, error) {
	tx, err := in.pool.Begin(ctx)
	if err != nil {
		return fillMoved, fmt.Errorf("open the transaction of a Legion state message of %s read back from the stream: %w", project, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	source, current, found, err := lockPosition(ctx, tx, project)
	if err != nil {
		return fillMoved, err
	}
	if !found || source.Identity() != identity || !current.follows(identity) || current.stateID == nil {
		return fillMoved, nil
	}
	held, err := heldParts(ctx, tx, project)
	if err != nil {
		return fillMoved, err
	}
	if current.holdsStore(message.StateID) && current.run != nil && current.lastSeq != nil &&
		message.Run != *current.run && message.Seq <= *current.lastSeq {
		// A lower counter of another run cannot be ordered by the cursor alone. Owe the read even if
		// a crowded delivery already acknowledged this message.
		if err := oweAgain(ctx, tx, project, identity, []string{ReadReasonBoot}); err != nil {
			return fillMoved, err
		}
		if err := tx.Commit(ctx); err != nil {
			return fillMoved, fmt.Errorf("commit the retained run boundary of %s: %w", project, err)
		}
		return fillBoundary, nil
	}
	result, reason := judge(current, held, source, message, false, false)
	switch result {
	case outcomeDone:
	case outcomeForgotten:
		return fillSkipped, nil
	case outcomeOtherStore:
		return fillBoundary, nil
	default:
		in.stopAt(project, current)
		return fillStopped, nil
	}
	err = func() error {
		moved, err := takeMessage(ctx, tx, project, message, len(stored.Data), current, held, stored.Subject, int64(stored.Sequence), nil)
		if err != nil {
			return err
		}
		if !moved && current.lastSeq != nil && message.Seq <= *current.lastSeq {
			if _, err := tx.Exec(ctx, `
				update legion_event_cursors set stream_seq = greatest(stream_seq, $2), stream_subject = $3 where project = $1
			`, project, int64(stored.Sequence), stored.Subject); err != nil {
				return fmt.Errorf("move where %s's cursor stands in the stream: %w", project, err)
			}
		}
		if reason != "" {
			if err := oweAgain(ctx, tx, project, identity, []string{reason}); err != nil {
				return err
			}
		}
		return tx.Commit(ctx)
	}()
	if refusedForGood(err) == nil {
		if err != nil {
			return fillMoved, err
		}
		return fillTook, nil
	}
	_ = tx.Rollback(ctx)
	if err := in.skipRefused(ctx, project, message, stored.Subject, int64(stored.Sequence)); err != nil {
		return fillMoved, err
	}
	return fillTook, nil
}

// fillEnd locks the cursor and verifies its identity. With no gap owed it clears the stopped
// position and returns fillFilled without another stream read or row update. Otherwise it reads
// the stream again under the lock: a stored message makes the fill read on; no message removes
// gap and clears the holder only if nothing remains owed. A later crowded judgement can owe gap
// again, which its queued fill or its holder's redelivery fills. Stream/database failures return
// an error, never permission to record over retained messages.
func (in *Intake) fillEnd(ctx context.Context, project, identity, subject string, next uint64) (result fillResult, more bool, err error) {
	tx, err := in.pool.Begin(ctx)
	if err != nil {
		return fillUnavailable, false, fmt.Errorf("open the transaction of the end of a fill of %s: %w", project, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	source, current, found, err := lockPosition(ctx, tx, project)
	if err != nil {
		return fillUnavailable, false, err
	}
	if !found || source.Identity() != identity || !current.follows(identity) {
		return fillUnavailable, false, nil
	}
	if !slices.Contains(current.readReasons, ReadReasonGap) {
		in.mu.Lock()
		delete(in.gapAt, project)
		in.mu.Unlock()
		return fillFilled, false, nil
	}
	switch _, err := in.stored.NextStoredMessage(ctx, subject, next); {
	case err == nil:
		return fillUnavailable, true, nil
	case ctx.Err() != nil:
		return fillUnavailable, false, ctx.Err()
	case !errors.Is(err, natsgo.ErrMsgNotFound):
		in.logger().Warn(fillReadFailedLine,
			"project", project, "subject", subject, "seq", next, "error", err)
		return fillUnavailable, false, fmt.Errorf("recheck retained state messages of %s: %w", project, err)
	}
	if _, err := dropOwed(ctx, tx, project, identity, []string{ReadReasonGap}); err != nil {
		return fillUnavailable, false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return fillUnavailable, false, fmt.Errorf("commit the end of a fill of %s: %w", project, err)
	}
	in.mu.Lock()
	delete(in.gapAt, project)
	in.mu.Unlock()
	return fillFilled, false, nil
}

// stopAt records current as where project's cursor stood when a fill stopped at a gap the stream
// does not hold (Intake.gapAt).
func (in *Intake) stopAt(project string, current cursor) {
	in.mu.Lock()
	defer in.mu.Unlock()
	in.gapAt[project] = positionOf(current)
}

// queueFill queues a fill of project's cursor from the stream, on subject, on the project's runner
// (fillInPlace): the fill a message past stateMaxWaiting that judgeCrowded acknowledged unapplied
// calls for, once the transaction that recorded what it owes has committed. At most one such fill
// waits per project (waitingCounts.filling), which counts the messages past the cap that called for
// it: the count is taken out as the fill starts, which logs it (fillLine's pastCap), so a message
// skipped while a fill runs queues another, and a fill already queued takes every message stored
// before it starts. queueFill counts in the counts of the subscription it reads (Intake.waiting),
// and the fill takes its count out of those counts, so the counts of a later subscription are left
// as they are; a fill the stop of a subscription drops never runs, and the gap read stays owed, so
// the next delivery or take-over makes the fill or the read.
func (in *Intake) queueFill(project, subject string) {
	in.mu.Lock()
	filling := in.waiting.filling
	queued := filling[project] > 0
	filling[project]++
	in.mu.Unlock()
	if queued {
		return
	}
	started := func() int {
		in.mu.Lock()
		defer in.mu.Unlock()
		pastCap := filling[project]
		delete(filling, project)
		return pastCap
	}
	if !in.durable.Queue(project, func(ctx context.Context) {
		_, _ = in.fillInPlace(ctx, nil, project, subject, started())
	}) {
		started()
	}
}

// fillInPlace fills project's cursor from the stream on subject (fill) for the delivery of msg, nil
// for none, and tries the fill again in place after each database step that fails, as untilDone
// tries every database step, telling NATS meanwhile that msg is still in hand. pastCap is how many
// messages past stateMaxWaiting called for the fill (queueFill), 0 for a fill they did not queue,
// which the fill logs. It answers what the last fill came to, and ctx's error where the handling
// ended first.
func (in *Intake) fillInPlace(ctx context.Context, msg *natsgo.Msg, project, subject string, pastCap int) (fillResult, error) {
	result := fillUnavailable
	if _, done := in.untilDone(ctx, msg, project, func(ctx context.Context) (outcome, error) {
		var err error
		result, err = in.fill(ctx, msg, project, subject, pastCap)
		return outcomeDone, err
	}); !done {
		return fillUnavailable, ctx.Err()
	}
	return result, nil
}

// streamFloor is the notification stream's last sequence on the state lanes (stateSubject), read
// before a whole read begins (readWhole), which keeps the least such floor since the cursor's
// baseline last moved (writeReadStart, wholeRead.floor). It is nil for an intake with no
// stored-message reader or where the read fails, which it logs at WARN: that read then orders
// messages by the floor an earlier read kept, if any, and otherwise places none by it (replayPass).
func (in *Intake) streamFloor(ctx context.Context) *int64 {
	if in.stored == nil {
		return nil
	}
	last, err := in.stored.LastStoredSequence(ctx, stateSubject)
	if err != nil {
		if ctx.Err() == nil {
			in.logger().Warn("legion intake: read the stream's last sequence on the state lanes before a whole read; the read places nothing by it",
				"error", err)
		}
		return nil
	}
	floor := int64(last)
	return &floor
}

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
// Past a known stream position every message is past the baseline. A cursor with no stream
// position is placed as the scan goes (placement): the replay records nothing until a message
// places the baseline behind it, skips what it met before as the baseline's or older where a
// message of the cursor's run at or below its sequence placed it, and otherwise logs it as
// unplaced (unplacedLine), which the snapshot then covers. A message of the snapshot's store, or
// of the cursor's above its sequence, stored above the stream end read before the request
// (wholeRead.floor) was stored after the read began, so after the baseline, and places it; a floor
// that could not be read places nothing. A message of the cursor's store at or below its sequence,
// of another run, is late (storeOrder): recorded where the scan shows the store's sequence went
// back after the baseline, unplaced where Dispatch sees a restore it cannot place, and otherwise
// the snapshot's already and skipped without a WARN. Each read of such a cursor logs positionLine.
func (in *Intake) replaySnapshot(ctx context.Context, owed owedRead, read *wholeRead) error {
	if in.stored == nil {
		return nil
	}
	project := owed.source.Project
	source, current, found, err := in.position(ctx, project)
	if err != nil || !found {
		return err
	}
	if source.Identity() != read.source || !current.follows(read.source) || current.stateID == nil || current.lastSeq == nil {
		return nil
	}
	legacy := current.streamSeq == nil
	if read.failure != nil {
		if legacy {
			read.observed = false
			in.logPlaced(project, scanRead, placedFailed, "reasons", owed.joined)
		}
		return nil
	}
	if read.stateID == nil || read.stateSeq == nil {
		return nil
	}
	if owed.noGap() && current.keeps(owed, read) {
		if legacy {
			in.logPlaced(project, scanRead, placedKept, "reasons", owed.joined)
		}
		return nil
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
		return fmt.Errorf("read the retained replay boundary of %s: %w", project, err)
	}
	place := placement{past: !legacy}
	for {
		again, err := in.replayPass(ctx, owed, read, current, &place, subject, start, through)
		if err != nil || !again {
			return err
		}
	}
}

// replayPass is one scan of replaySnapshot's from stream sequence next through through, and
// reports whether the replay scans again from its start: placeByDelivery placed the baseline at
// the start, after the scan had skipped every message it met.
func (in *Intake) replayPass(ctx context.Context, owed owedRead, read *wholeRead, current cursor, place *placement,
	subject string, next, through uint64) (bool, error) {
	project := owed.source.Project
	legacy := current.streamSeq == nil
	snapshotRun := read.stateRun != nil && current.run != nil && current.holdsStore(*read.stateID) && *read.stateRun != *current.run
	finish := func() (bool, error) {
		if !place.past && (place.lost.count > 0 || place.late > 0 || place.unordered.count > 0) {
			if again, err := in.placeByDelivery(ctx, project, place); err != nil || again {
				return again, err
			}
			if place.lost.count > 0 {
				in.warnUnplaced(project, unplacedOnly, place.lost)
			}
		}
		if place.unordered.count > 0 {
			in.warnUnplaced(project, unplacedRestore, place.unordered)
		}
		if legacy {
			by := place.by
			switch {
			case by != "":
			case place.lost.count > 0 || place.unordered.count > 0:
				by = placedNone
			default:
				by = placedStreamEnd
			}
			in.logPlaced(project, scanRead, by, "reasons", owed.joined)
		}
		return false, in.replayOne(ctx, project, read, nil, bus.StoredMessage{})
	}
	pastLive, first := false, true
	// firstOfSnapshot is O5's restore: the project's first retained message is of the snapshot's run,
	// so a late message of that run is recorded too. A snapshot of the cursor's store below its
	// sequence shows the store's sequence went back.
	order := storeOrder{lastSeq: *current.lastSeq, restore: current.holdsStore(*read.stateID) && *read.stateSeq < *current.lastSeq}
	firstOfSnapshot := false
	lastCursor := *current.lastSeq
	progress := time.Now()
	for next <= through {
		if owed.message != nil && time.Since(progress) >= applyLastRetry {
			in.inProgress(owed.message)
			progress = time.Now()
		}
		stored, err := in.stored.NextStoredMessage(ctx, subject, next)
		if errors.Is(err, natsgo.ErrMsgNotFound) {
			return finish()
		}
		if err != nil {
			in.logger().Warn(fillReadFailedLine, "project", project, "subject", subject, "seq", next, "error", err)
			return false, fmt.Errorf("read retained state messages before recording %s's snapshot: %w", project, err)
		}
		if stored.Sequence > through {
			return finish()
		}
		next = stored.Sequence + 1
		envelope, of, snapshot := payloadHead(stored.Data)
		if of != project || snapshot {
			continue
		}
		message, err := decodeStateMessage(envelope, stored.Data)
		if err != nil {
			continue
		}
		inCursorStore := current.holdsStore(message.StateID)
		inSnapshotStore := message.StateID == *read.stateID
		ofCursor := inCursorStore && current.run != nil && message.Run == *current.run
		ofSnapshot := inSnapshotStore && (read.stateRun == nil || message.Run == *read.stateRun)
		wasFirst := first
		first = false
		if wasFirst {
			firstOfSnapshot = snapshotRun && ofSnapshot
		}
		restored := false
		if legacy && inCursorStore {
			// The cursor's own message is its baseline: everything stored before it is the
			// baseline's or older, an unordered message among them.
			if ofCursor && message.Seq == *current.lastSeq {
				place.unordered = unplaced{}
			}
			switch verdict := order.judge(message, ofCursor, read.floor == nil || int64(stored.Sequence) <= *read.floor); {
			case verdict == notLate:
			// The baseline a delivery placed was stored before every retained message.
			case verdict == lateRestored || place.by == placedDelivery:
				restored = true
			case firstOfSnapshot && ofSnapshot:
			default:
				if verdict == lateUnordered {
					place.unordered.add(stored.Sequence)
				} else if !place.past {
					place.late++
				}
				// The snapshot holds it or covers it: the position may pass it, or its delivery would
				// owe a read whose replay, past the position, records it.
				if !pastLive {
					read.replayFloor = max(read.replayFloor, int64(stored.Sequence))
				}
				continue
			}
		}
		afterFloor := !(inCursorStore && message.Seq <= *current.lastSeq) && (inCursorStore || inSnapshotStore) &&
			read.floor != nil && int64(stored.Sequence) > *read.floor
		if !place.past {
			switch {
			case ofCursor && message.Seq <= *current.lastSeq:
				place.lost, place.baselineMet, place.by = unplaced{}, true, placedCursorRun
				place.past = message.Seq == *current.lastSeq
				continue
			case restored || afterFloor || inCursorStore && message.Seq > *current.lastSeq:
				if place.lost.count > 0 || place.late > 0 || place.unordered.count > 0 {
					if again, err := in.placeByDelivery(ctx, project, place); err != nil || again {
						return again, err
					}
					if place.lost.count > 0 {
						in.warnUnplaced(project, unplacedBefore, place.lost)
					}
					place.lost = unplaced{}
				}
				place.past = true
				if place.by == "" {
					place.by = placedStoreSequence
					if afterFloor {
						place.by = placedStreamEnd
					} else if ofCursor {
						place.by = placedCursorRun
					}
				}
			case wasFirst && snapshotRun && ofSnapshot:
				place.past, place.by = true, placedSnapshotRun
			}
		}
		if !place.past {
			if inCursorStore || inSnapshotStore {
				place.lost.add(stored.Sequence)
			}
			continue
		}
		if !inCursorStore && !inSnapshotStore {
			continue
		}
		// A later message of the snapshot's store is past the snapshot, whatever its run, since the
		// store counts its sequence across its runs: it is left to its delivery.
		if inSnapshotStore && message.Seq > *read.stateSeq && (ofSnapshot || !ofCursor) {
			if ofSnapshot && current.holdsStore(*read.stateID) &&
				(read.stateRun == nil || current.run == nil || *read.stateRun == *current.run) {
				return finish()
			}
			pastLive = true
			continue
		}
		if pastLive {
			if ofCursor && message.Seq > lastCursor {
				read.deferred = true
				return finish()
			}
			continue
		}
		if err := in.replayOne(ctx, project, read, &message, stored); err != nil {
			return false, err
		}
		if ofCursor && !message.More {
			lastCursor = max(lastCursor, message.Seq)
		}
		read.replayFloor = max(read.replayFloor, int64(stored.Sequence))
	}
	return finish()
}

func (in *Intake) replayOne(ctx context.Context, project string, read *wholeRead, message *stateMessage, stored bus.StoredMessage) error {
	tx, err := in.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	source, current, found, err := lockPosition(ctx, tx, project)
	if err != nil || !found {
		return err
	}
	if source.Identity() != read.source || !current.follows(read.source) || current.stateID == nil {
		return nil
	}
	replayed := read.replaySeq
	take := func(message stateMessage, bytes int, held []part, subject string, sequence int64) error {
		position := current
		var keep *cursor
		snapshotRun := false
		switch {
		case current.holdsStore(message.StateID) && (current.run == nil || *current.run == message.Run):
		case message.StateID == *read.stateID && (read.stateRun == nil || message.Run == *read.stateRun):
			// Keep the old baseline until the snapshot commits, so a retry or take-over can still
			// identify old-store messages interleaved with the verified snapshot's prefix.
			keep, snapshotRun = &current, true
			position.lastSeq, position.run, position.stateID = &replayed, &message.Run, &message.StateID
		case current.holdsStore(message.StateID) || message.StateID == *read.stateID:
			// Only the cursor's run and the snapshot's count the baseline sequence.
			keep = &current
			position.lastSeq, position.run = nil, &message.Run
		default:
			return fmt.Errorf("no verified snapshot replay anchor for %s's retained run %s", project, message.Run)
		}
		_, err := takeMessage(ctx, tx, project, message, bytes, position, held, subject, sequence, keep)
		if err == nil && snapshotRun && !message.More && message.Seq > replayed {
			replayed = message.Seq
		}
		return err
	}
	held, err := heldParts(ctx, tx, project)
	if err != nil {
		return err
	}
	if len(held) > 0 {
		last := held[len(held)-1]
		ofCursor := current.holdsStore(last.stateID) && current.run != nil && last.run == *current.run
		ofSnapshot := last.stateID == *read.stateID && (read.stateRun == nil || last.run == *read.stateRun)
		covered := ofCursor || (ofSnapshot && last.lastSeq <= *read.stateSeq) ||
			(!ofSnapshot && (current.run != nil && current.holdsStore(last.stateID) || last.stateID == *read.stateID))
		if covered && (message == nil || (!message.continues(last) &&
			(message.Run != last.run || message.StateID != last.stateID || message.Seq > last.lastSeq))) {
			complete := stateMessage{Project: project, Run: last.run, StateID: last.stateID,
				FirstSeq: last.firstSeq, Seq: last.lastSeq, At: read.at, Events: last.events}
			if err := take(complete, last.bytes, held[:len(held)-1], "", 0); err != nil {
				return err
			}
			// takeMessage deletes the parts only where parts precede the one completed, and another
			// run's counter cannot show a later replay that a lone part was taken.
			if _, err := tx.Exec(ctx, `delete from legion_event_parts where project = $1`, project); err != nil {
				return fmt.Errorf("delete the held state events of %s: %w", project, err)
			}
			_, current, _, err = lockPosition(ctx, tx, project)
			if err != nil {
				return err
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
			return err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	read.replaySeq = replayed
	return nil
}
