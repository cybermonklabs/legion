package legion

// fill.go holds the fill of a project's cursor from the state messages the notification stream
// still holds past it: the fill and what it comes to (Intake.fill, fillResult, Intake.fillOne,
// Intake.fillEnd), the position its last gap stood at (fillPosition), the fill a message past
// stateMaxWaiting queues (Intake.queueFill), a fill with its database steps tried again in place
// (Intake.fillInPlace), and the stream's last sequence on the state lanes a whole read reads before
// it begins (Intake.streamFloor). It reads the stream through storedMessages (intake.go).

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	natsgo "github.com/nats-io/nats.go"
)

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
// A null stream position first reads back every message the stream holds on subject (survey), and
// places the cursor's baseline among the project's messages (placeFill, placement.go) before it
// takes any: it skips the messages of the cursor's store until one places the baseline, a message
// of the cursor's run (placedCursorRun), or a boot at the cursor's next sequence, of any run
// (placedStoreSequence, stateMessage.bootsNext). What is stored before the last message of the
// cursor's run at or below its sequence is the baseline's or older, and places nothing. A message
// of the cursor's store at or below its sequence, of another run, is late (storeOrder): where the
// store's order shows its sequence went back after the baseline it stops at a gap for the read's
// replay to record it; after a step down of the store's sequence that nothing places, it is
// unplaced, unless the cursor's own message, of its run at exactly its sequence, comes after it;
// otherwise it is a late publish the baseline holds and is skipped with no WARN. A boot at the
// cursor's next sequence that the store's sequence steps down after may be from before a restore
// older than the baseline, and places nothing. What it skipped before any other placing message
// nothing places: where the cursor last moved by a delivered message (lastMoveDelivered) those
// messages, the late ones among them, are after the baseline, and it stops at a gap for the read's
// replay to record them; otherwise it logs the unplaced ones
// (unplacedLine) and goes on. With nothing to place the baseline it stops at a gap, and the read
// places it (replaySnapshot). The first message such a fill takes gives the cursor its first stream
// position, unless it is the first part of a split one, which is held, after which no scan meets the
// messages before it again: right after that first take, the fill logs positionLine and the
// unplaced late messages it passed (unplacedRestore).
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
	from, through, next := uint64(1), uint64(0), uint64(1)
	bootstrap := current.streamSeq == nil
	var place fillPlacement
	var placed []retainedMessage
	if bootstrap {
		last, err := in.stored.LastStoredSequence(ctx, subject)
		if err != nil {
			if ctx.Err() != nil {
				return fillUnavailable, ctx.Err()
			}
			in.logger().Warn(fillReadFailedLine, "project", project, "subject", subject, "error", err)
			return fillUnavailable, fmt.Errorf("read the last retained state message of %s: %w", project, err)
		}
		scan, err := in.survey(ctx, msg, project, subject, 1, last, current)
		if err != nil {
			return fillUnavailable, err
		}
		if place, err = in.placeFill(ctx, project, identity, current, scan); err != nil {
			return fillUnavailable, err
		}
		if place.stop {
			in.stopAt(project, current)
			return fillGap, nil
		}
		placed, through, next = scan.messages[place.start:], last, last+1
	} else {
		from = uint64(*current.streamSeq) + 1
		next = from
	}
	taken, skipped := 0, place.skipped
	named := false
	progress := time.Now()
	result := fillFilled
	for {
		if msg != nil && time.Since(progress) >= applyLastRetry {
			in.inProgress(msg)
			progress = time.Now()
		}
		var stored storedMessage
		var message stateMessage
		if len(placed) > 0 {
			m, held, err := in.full(ctx, project, placed[0])
			if err != nil {
				return fillUnavailable, err
			}
			placed = placed[1:]
			if !m.state || !held {
				skipped++
				continue
			}
			stored, message = m.stored, m.message
		} else {
			var err error
			stored, err = in.stored.NextStoredMessage(ctx, subject, next)
			if errors.Is(err, natsgo.ErrMsgNotFound) {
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
			if message, err = decodeStateMessage(envelope, stored.Data); err != nil {
				skipped++
				continue
			}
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
				in.logPlaced(project, scanFill, place.by)
				in.warnUnplaced(project, unplacedRestore, place.unordered)
				named = true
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
	if bootstrap && !named && result == fillFilled {
		in.warnUnplaced(project, unplacedRestore, place.unordered)
	}
	if taken+skipped+pastCap > 0 {
		in.logger().Info(fillLine, "project", project, "subject", subject, "from", from, "through", through,
			"taken", taken, "skipped", skipped, "pastCap", pastCap, "result", result.String())
	}
	return result, nil
}

// fillPlacement is where a fill of a cursor with no stream position begins to take messages, as
// placeFill placed the cursor's baseline among the messages the fill read back: start, the place
// of the first message it hands to fillOne, by, what placed the baseline (positionLine), skipped,
// how many messages it passed before start, another project's among them, unordered, the late
// messages after a restore it passed that nothing places (unplacedRestore), and stop, whether it
// stops at a gap for the read's replay instead.
type fillPlacement struct {
	start     int
	by        string
	skipped   int
	unordered unplaced
	stop      bool
}

// placeFill places project's cursor current, which has no stream position and follows identity,
// among the messages scan read back, by the rules fill names: a message of a store the cursor
// drops is passed, as fillOne passes it; the first message of another store goes to fillOne, which
// stops the fill at that boundary; a message of the cursor's run at or below its sequence places
// the baseline at it, and the fill takes what follows it; nothing stored before the last such
// message places the baseline; a message of the cursor's run above its sequence, or a boot at its
// next sequence that no step down of the store follows, places the baseline before it, and the fill
// takes it. It logs the unplaced messages before that place (unplacedBefore), and stops at a gap
// where the cursor last moved by a delivered message instead, or where the store's order shows a
// late message after a restore after the baseline (lateRestored), or where nothing places the
// baseline among the cursor's store's messages.
func (in *Intake) placeFill(ctx context.Context, project, identity string, current cursor, scan retained) (fillPlacement, error) {
	place := fillPlacement{skipped: scan.others}
	var lost unplaced
	order, late, retainedStore := storeOrder{lastSeq: *current.lastSeq}, 0, false
	for at, m := range scan.messages {
		message := m.message
		if !m.state || current.drops(message, identity) {
			place.skipped++
			continue
		}
		if !current.holdsStore(message.StateID) {
			place.start = at
			return place, nil
		}
		retainedStore = true
		ofCursor := current.run != nil && message.Run == *current.run
		switch order.judge(message, ofCursor, true) {
		case lateRestored:
			if at < scan.anchor {
				place.skipped++
				continue
			}
			// The store's sequence went back after the baseline: the read's replay records it.
			place.stop = true
			return place, nil
		case lateHeld:
			late++
			place.skipped++
			continue
		case lateUnordered:
			if at > scan.own {
				place.unordered.add(m.stored.Sequence, at)
			}
			place.skipped++
			continue
		}
		switch {
		case ofCursor && message.Seq <= *current.lastSeq:
			place.start, place.by = at+1, placedCursorRun
			place.skipped++
			return place, nil
		case at < scan.anchor:
			place.skipped++
		case ofCursor || m.bootsNext && !scan.stepsDownAfter(at, message.StateID):
			if lost.count > 0 || late > 0 || place.unordered.count > 0 {
				delivered, err := lastMoveDelivered(ctx, in.pool, project)
				if err != nil {
					return place, err
				}
				if delivered {
					// The baseline came by delivery and has left the stream, so the messages
					// skipped before this one were stored after it: the read's replay records them.
					place.stop = true
					return place, nil
				}
				in.warnUnplaced(project, unplacedBefore, lost)
			}
			place.start, place.by = at, placedStoreSequence
			if ofCursor {
				place.by = placedCursorRun
			}
			return place, nil
		default:
			lost.add(m.stored.Sequence, at)
			place.skipped++
		}
	}
	place.start, place.stop = len(scan.messages), retainedStore
	return place, nil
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
func (in *Intake) fillOne(ctx context.Context, project, identity string, message stateMessage, stored storedMessage) (fillStep, error) {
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
// The replay reads back the messages it scans before it records any (survey), and records from
// what it read back. Past a known stream position every message is past the baseline. A cursor
// with no stream position is placed as the scan goes (placement): the replay records nothing until
// a message places the baseline behind it, skips what it met before as the baseline's or older
// where a message of the cursor's run at or below its sequence placed it, and otherwise logs it as
// unplaced (unplacedLine), which the snapshot then covers. Nothing stored before the last message
// of the cursor's run at or below its sequence places the baseline (retained.anchor), whatever a
// restore of the store left before it. A message of the snapshot's store, or of the cursor's above
// its sequence, stored above the stream end read before the request (wholeRead.floor) was stored
// after the read began, so after the baseline, and places it; a floor that could not be read
// places nothing. A message of another run of the cursor's store above its sequence places it by
// the store's sequence, unless the store's sequence steps down after it (retained.down). A message
// of the cursor's store at or below its sequence, of another run, is late (storeOrder): recorded
// where the scan shows the store's sequence went back after the baseline, unplaced where Dispatch
// sees a restore it cannot place, and otherwise the snapshot's already and skipped without a WARN.
// Each read of such a cursor logs positionLine, and names the late messages it passed unplaced
// (unplacedRestore), right after its first commit, which gives the cursor a stream position past
// which no later scan reads them, and at its end.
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
	scan, err := in.survey(ctx, owed.message, project, subject, start, through, current)
	if err != nil {
		return err
	}
	place := placement{past: !legacy, baselineMet: scan.anchor >= 0}
	for {
		again, err := in.replayPass(ctx, owed, read, current, &place, scan)
		if err != nil || !again {
			return err
		}
	}
}

// replayPass is one pass of replaySnapshot's over the messages scan read back, and reports whether
// the replay passes over them again: placeByDelivery placed the baseline at the start, after the
// pass had skipped every message it met.
func (in *Intake) replayPass(ctx context.Context, owed owedRead, read *wholeRead, current cursor, place *placement,
	scan retained) (bool, error) {
	project := owed.source.Project
	legacy := current.streamSeq == nil
	snapshotRun := read.stateRun != nil && current.run != nil && current.holdsStore(*read.stateID) && *read.stateRun != *current.run
	// committed names, once a replayed message gave a cursor with no stream position its first one,
	// what placed it and the late messages passed unplaced so far: no later scan reads them again.
	committed := func() {
		if !legacy {
			return
		}
		if !place.logged {
			in.logPlaced(project, scanRead, place.by, "reasons", owed.joined)
			place.logged = true
		}
		in.warnUnplaced(project, unplacedRestore, place.unordered)
		place.unordered = unplaced{}
	}
	finish := func() (bool, error) {
		if !place.past && (place.lost.count > 0 || place.late > 0 || place.unordered.count > 0) {
			if again, err := in.placeByDelivery(ctx, project, place); err != nil || again {
				return again, err
			}
			in.warnUnplaced(project, unplacedOnly, place.lost)
		}
		in.warnUnplaced(project, unplacedRestore, place.unordered)
		if legacy && !place.logged {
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
		return false, in.replayOne(ctx, project, read, nil, storedMessage{})
	}
	pastLive, first := false, true
	// firstOfSnapshot is the project's first retained message being of the snapshot's run
	// (placedSnapshotRun), after which a late message of that run is recorded too. A snapshot of
	// the cursor's store below its sequence shows the store's sequence went back.
	order := storeOrder{lastSeq: *current.lastSeq, restore: current.holdsStore(*read.stateID) && *read.stateSeq < *current.lastSeq}
	firstOfSnapshot := false
	lastCursor := *current.lastSeq
	// beforeSnapshot is whether a message of another run, at place at and stream sequence sequence,
	// was stored before the snapshot was taken, a restore between them where its sequence is above
	// the snapshot's: a retained message of the snapshot's run at or below its sequence comes after
	// it, or it was stored at or below the stream end read before the request (wholeRead.floor),
	// which the daemon answered after.
	lastOfSnapshot := -1
	for at, m := range scan.messages {
		if m.state && m.message.StateID == *read.stateID && (read.stateRun == nil || m.message.Run == *read.stateRun) &&
			m.message.Seq <= *read.stateSeq {
			lastOfSnapshot = at
		}
	}
	beforeSnapshot := func(at int, sequence int64) bool {
		return at < lastOfSnapshot || read.floor != nil && sequence <= *read.floor
	}
	progress := time.Now()
	for at, m := range scan.messages {
		if owed.message != nil && time.Since(progress) >= applyLastRetry {
			in.inProgress(owed.message)
			progress = time.Now()
		}
		if !m.state {
			continue
		}
		message, sequence := m.message, int64(m.stored.Sequence)
		inCursorStore := current.holdsStore(message.StateID)
		inSnapshotStore := message.StateID == *read.stateID
		ofCursor := inCursorStore && current.run != nil && message.Run == *current.run
		ofSnapshot := inSnapshotStore && (read.stateRun == nil || message.Run == *read.stateRun)
		wasFirst := first
		first = false
		if wasFirst {
			firstOfSnapshot = snapshotRun && ofSnapshot && at > scan.anchor
		}
		restored := false
		if legacy && inCursorStore {
			switch verdict := order.judge(message, ofCursor, read.floor == nil || sequence <= *read.floor); {
			case verdict == notLate:
			// The baseline a delivery placed was stored before every retained message.
			case verdict == lateRestored || place.delivered:
				restored = true
			case firstOfSnapshot && ofSnapshot:
			default:
				// A late message after a restore that the cursor's own message comes after is the
				// baseline's or older (retained.own).
				switch {
				case verdict == lateHeld:
					if !place.past {
						place.late++
					}
				case at > scan.own:
					place.unordered.add(m.stored.Sequence, at)
				}
				// The snapshot holds it or covers it: the position may pass it, or its delivery would
				// owe a read whose replay, past the position, records it.
				if !pastLive {
					read.replayFloor = max(read.replayFloor, sequence)
				}
				continue
			}
		}
		afterFloor := !(inCursorStore && message.Seq <= *current.lastSeq) && (inCursorStore || inSnapshotStore) &&
			read.floor != nil && sequence > *read.floor
		if !place.past {
			placing := at > scan.anchor && (restored || afterFloor ||
				inCursorStore && message.Seq > *current.lastSeq && (ofCursor || !scan.stepsDownAfter(at, message.StateID)))
			switch {
			case ofCursor && message.Seq <= *current.lastSeq:
				place.lost, place.by = unplaced{}, placedCursorRun
				place.past = message.Seq == *current.lastSeq
				continue
			case placing:
				if place.lost.count > 0 || place.late > 0 || place.unordered.count > 0 {
					if again, err := in.placeByDelivery(ctx, project, place); err != nil || again {
						return again, err
					}
					in.warnUnplaced(project, unplacedBefore, place.lost)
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
			case wasFirst && firstOfSnapshot:
				place.past, place.by = true, placedSnapshotRun
			}
		}
		if !place.past {
			if inCursorStore || inSnapshotStore {
				place.lost.add(m.stored.Sequence, at)
			}
			continue
		}
		if !inCursorStore && !inSnapshotStore {
			continue
		}
		// A later message of the snapshot's store is past the snapshot, whatever its run, since the
		// store counts its sequence across its runs: it is left to its delivery. A message of another
		// run stored before the snapshot was taken is recorded in its order (beforeSnapshot).
		if inSnapshotStore && message.Seq > *read.stateSeq && (ofSnapshot || !ofCursor && !beforeSnapshot(at, sequence)) {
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
		recorded, held, err := in.full(ctx, project, m)
		if err != nil {
			return false, err
		}
		if held {
			if err := in.replayOne(ctx, project, read, &recorded.message, recorded.stored); err != nil {
				return false, err
			}
			committed()
		}
		if ofCursor && !message.More {
			lastCursor = max(lastCursor, message.Seq)
		}
		read.replayFloor = max(read.replayFloor, sequence)
	}
	return finish()
}

// replayOne records message, which the replay of read places after the cursor's baseline, nil for
// none, and completes the held parts the read covers, in one transaction that holds the project's
// position. A message of the snapshot's run or of another run is taken with the cursor's baseline
// kept until the snapshot's record (takeMessage's keep), while the stream position passes it: the
// first such commit of a read also owes the read for retry, which no fill takes out (fillEnd), so
// a stop before the record leaves a read that records the snapshot and moves the baseline, not a
// position past messages the baseline does not hold.
func (in *Intake) replayOne(ctx context.Context, project string, read *wholeRead, message *stateMessage, stored storedMessage) error {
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
	replayed, kept := read.replaySeq, false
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
		moved, err := takeMessage(ctx, tx, project, message, bytes, position, held, subject, sequence, keep)
		if err == nil && snapshotRun && !message.More && message.Seq > replayed {
			replayed = message.Seq
		}
		kept = kept || moved && keep != nil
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
	if kept && !read.retryOwed {
		if err := oweAgain(ctx, tx, project, read.source, []string{ReadReasonRetry}); err != nil {
			return err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	read.replaySeq, read.retryOwed = replayed, read.retryOwed || kept
	return nil
}
