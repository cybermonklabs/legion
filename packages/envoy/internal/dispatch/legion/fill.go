package legion

// fill.go holds the fill of a project's cursor from the state messages the notification stream
// still holds past it: the fill and what it comes to (Intake.fill, fillResult, fillLine,
// Intake.fillOne, Intake.fillEnd), where it starts on a cursor with no stream position
// (placeFill) and what it reads (fillSource), the position its last gap stood at
// (fillPosition), the fill a message past stateMaxWaiting queues (Intake.queueFill), a fill with its
// database steps tried again in place (Intake.fillInPlace), and the stream's last sequence on the
// state lanes a whole read reads before it begins (Intake.streamFloor). It reads the stream through
// storedMessages (intake.go).

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	natsgo "github.com/nats-io/nats.go"
)

// fillLine is the log line of each fill of a project's cursor from the state messages the
// notification stream holds past it that took or skipped any message, or that messages past
// stateMaxWaiting called for (Intake.fill), at INFO, naming the project, the subject read, the
// sequence the scan starts from (from, stream_seq + 1, or 1 for a bootstrap) and the last message
// read (through), how many of the project's state messages it took and how many messages it skipped
// (another project's, a snapshot answer's part, one that does not decode, one of a store the cursor
// drops, and, for a cursor with no stream position, each message before the one it starts at:
// placeFill), how many of the project's messages past stateMaxWaiting were acknowledged beside its
// runner since the last fill they called for started (pastCap, 0 for a fill they did not call for:
// Intake.queueFill), and its result: filled when all retained messages were taken; gap at missing
// sequences, a counter rollback, a run or store boundary, or where a cursor with no stream position
// leaves its messages to the read's replay (placeFill); unavailable with no established
// source/store, no reader, or a changed source. A failed stream read returns an error and is
// retried before recording any snapshot.
const fillLine = "legion intake: the cursor took the state messages the stream holds past it"

// fillReadFailedLine reports a retained-message read that must succeed before a snapshot can
// replace the project's observations. The runner retries it while keeping its message in hand.
const fillReadFailedLine = "legion intake: read retained state messages; retrying before recording a snapshot"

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
	// fillBlocked stopped at a retained run or store boundary, which later deliveries cannot pass
	// until a read verifies it.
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
	// fillTook is a message whose transaction moved the cursor's stream position to it
	// (moveCursor): one judge takes, taken (takeMessage) or passed at or below the cursor, or one the
	// database refuses for good, passed (skipRefused).
	fillTook fillStep = iota
	// fillHeld is a message taken that moved no stream position: a part of a split message, which
	// is held (holdPart), or one the database refuses for good that does not follow the cursor.
	fillHeld
	// fillSkipped is a message the fill leaves to its own delivery: one of a store the cursor drops.
	fillSkipped
	// fillStopped is a message the fill stops at: one judge finds past a gap or a boot that does not
	// follow (outcomeUnfollowed).
	fillStopped
	// fillMoved is a message the fill could not judge on the cursor it began on: the setting was
	// written meanwhile, or the project deleted.
	fillMoved
	// fillBoundary is a message of another run at or below the cursor's sequence (cursor.lowerRun),
	// for which the fill owes the boot read, or one of a store the cursor has not verified
	// (outcomeOtherStore): the cursor's counter cannot order it against the messages behind it.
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
// places the cursor's baseline among the project's messages by the placement step a whole read's
// replay takes too (placeFill, placer) before it takes any. It starts at the last message of the
// cursor's run at or below its sequence where the stream holds the cursor's own message, which moves
// no cursor but gives it a stream position there (fillOne), or after that message where it does
// not, or at the first message that places the baseline before it: a message of the cursor's run
// above its sequence, or a boot at the cursor's next sequence, of any run, that no step down of the
// store's sequence follows. Nothing stored before the last message of the cursor's run at or below
// its sequence places the baseline. It stops at a gap for the read's replay to record what it
// passed where the step orders a late row after the baseline, or where the cursor last moved by a
// delivered message (lastMoveDelivered), and to place or name what it passed where nothing places
// the baseline. Right after the first message it takes that moves the cursor's stream position,
// past which no scan meets the messages before it again, it names what placed the baseline and the
// messages it passed unplaced (Intake.namePlacement); a part of a split message, which is held,
// moves none.
// A known position starts after cursor.streamSeq. A prior stopped position answers fillGap
// without scanning. The fill then reads the messages the survey read back past where it starts,
// and those the stream holds past them, until ErrMsgNotFound (fillSource). It skips messages that
// are not state messages of the project (another project's, one whose payload does not decode, and
// a snapshot answer's part, which shares the state lane: payloadHead), and judges each of the
// project's on the cursor as a delivery is judged (fillOne), in a transaction of its own. Where it
// reaches the stream's end with no stop it makes sure of it under the cursor's lock and takes
// ReadReasonGap out of what the cursor owes (fillEnd): every message the stream holds past the
// cursor has been taken, so no gap the stream could fill stands. A message it takes is never
// acknowledged by it and never holds a read: its delivery or redelivery later finds it at or below
// the cursor and is acknowledged as one.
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
	if !current.holdsBaseline(identity) {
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
	src := fillSource{subject: subject}
	from, through, skipped := uint64(1), uint64(0), 0
	var place *placer
	// places is the stream sequence of the message at which the fill's placement step found the
	// stream places the cursor's baseline (placeFill), 0 for none.
	var places uint64
	if current.streamSeq == nil {
		last, err := in.stored.LastStoredSequence(ctx, subject)
		if err != nil {
			return fillUnavailable, in.streamReadFailed(ctx, err, project, subject, "read the last retained state message")
		}
		scan, err := in.survey(ctx, msg, project, subject, 1, last, current, nil)
		if err != nil {
			return fillUnavailable, err
		}
		place = fillPlacer(current, identity, scan)
		start, own, stop, err := placeFill(place, func() (bool, error) { return lastMoveDelivered(ctx, in.pool, project) })
		if err != nil {
			return fillUnavailable, err
		}
		// The read this stop leaves owed scans the stream again in its replay (beginReplay) rather
		// than take this scan, since placement needs a whole scan before it places a message and the
		// two scans are not the same: this one reads the lane the fill was called for and holds no
		// snapshot (survey's read is nil), while the replay reads the cursor's lane, or every state
		// lane for another store, after the daemon answers, against that answer's snapshot and floor.
		// Keeping this scan, up to scanPayloadBudget, for the read would hold it from before the read
		// began until the daemon answered.
		if stop {
			in.stopAt(project, current)
			stoppedEarly(fillGap)
			return fillGap, nil
		}
		if own {
			places = scan.messages[start].stored.Sequence
		}
		// Every message before start is passed, and so is every message of another project.
		src.placed, src.next, through, skipped = scan.messages[start:], last+1, last, scan.others+start
	} else {
		from = uint64(*current.streamSeq) + 1
		src.next = from
	}
	taken := 0
	progress := time.Now()
	result := fillFilled
	for {
		if msg != nil && time.Since(progress) >= applyLastRetry {
			in.inProgress(msg)
			progress = time.Now()
		}
		m, ok, err := src.read(ctx, in, project, current)
		if errors.Is(err, natsgo.ErrMsgNotFound) {
			ended, more, err := in.fillEnd(ctx, project, identity, src.subject, src.next)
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
			return fillUnavailable, err
		}
		through = max(through, m.stored.Sequence)
		if !ok {
			skipped++
			continue
		}
		step, err := in.fillOne(ctx, project, identity, m.message, m.stored, m.stored.Sequence == places)
		if err != nil {
			return fillUnavailable, err
		}
		if step == fillSkipped {
			skipped++
			continue
		}
		if step == fillTook || step == fillHeld {
			if place != nil && step == fillTook {
				// Past the position this take moved, no scan meets what the placement passed.
				in.namePlacement(project, scanFill, place)
				place = nil
			}
			taken++
			if src.subject == stateSubject {
				src.subject = m.stored.Subject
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
	if taken+skipped+pastCap > 0 {
		in.logger().Info(fillLine, "project", project, "subject", src.subject, "from", from, "through", through,
			"taken", taken, "skipped", skipped, "pastCap", pastCap, "result", result.String())
	}
	return result, nil
}

// placeFill takes the placement step (placer.step) over the messages a fill of a cursor with no
// stream position read back, with fact reading the delivery fact where a step waits for it
// (placer.settle), and answers where the fill starts to take them: the place of the first message
// it hands to fillOne, own where the stream places the baseline at that message, and stop where it
// stops at a gap for the read's replay instead. It starts at the last message of the cursor's run
// at or below its sequence where the stream holds the cursor's own message (stepOwn, own): its take
// gives the cursor a stream position, with no move, past which every message was stored after the
// baseline. Where the stream does not hold it (stepBaseline), that message gives no such position,
// and the fill starts at the next message, which fillOne judges. It starts at a message that places
// the baseline before it (stepPlaces), and at the first message of another store (stepOtherStore),
// at which fillOne stops at that boundary. It stops where the step orders a late row after the
// baseline (stepRestored) or the delivery places every message it passed after the baseline
// (stepRestart), both of which the replay records. At the end, where the pass passed messages of
// the cursor's store that nothing placed, the end of the pass waits for the delivery fact
// (placer.end): the fill stops there too, with no read of the fact, since the replay records them
// where the fact places them and names them where it does not. Otherwise it met no message of the
// cursor's store, and starts past the last message.
func placeFill(place *placer, fact func() (bool, error)) (start int, own, stop bool, err error) {
	for at, m := range place.scan.messages {
		step, err := place.settle(place.step(at, m), fact)
		if err != nil {
			return 0, false, false, err
		}
		switch step.kind {
		case stepOwn:
			return at, true, false, nil
		case stepPlaces, stepOtherStore:
			return at, false, false, nil
		case stepBaseline:
			return at + 1, false, false, nil
		case stepRestored, stepRestart:
			return 0, false, true, nil
		}
	}
	if place.end().kind == stepDelivery {
		return 0, false, true, nil
	}
	return len(place.scan.messages), false, false, nil
}

// fillSource is what a fill reads, in stream order: the messages its survey read back from where
// it starts (placed), then those the stream holds on subject from next on.
type fillSource struct {
	placed  []retainedMessage
	subject string
	next    uint64
}

// read answers the source's next message, read back as a scan reads it (readBack), with its
// payload read again where the survey let it go (Intake.full). ok is false for a message the fill
// skips: another project's, a snapshot answer's part, one that does not decode, and one the stream
// no longer holds. It answers natsgo.ErrMsgNotFound past the stream's last message.
func (s *fillSource) read(ctx context.Context, in *Intake, project string, current cursor) (m retainedMessage, ok bool, err error) {
	if len(s.placed) > 0 {
		m, s.placed = s.placed[0], s.placed[1:]
		if !m.state {
			return m, false, nil
		}
		return in.full(ctx, project, m)
	}
	stored, err := in.stored.NextStoredMessage(ctx, s.subject, s.next)
	if errors.Is(err, natsgo.ErrMsgNotFound) {
		return m, false, err
	}
	if err != nil {
		return m, false, in.streamReadFailed(ctx, err, project, s.subject, "read retained state messages", "seq", s.next)
	}
	s.next = stored.Sequence + 1
	m, of := readBack(stored, project, current)
	return m, of && m.state, nil
}

// fillOne judges message, a state message of project that a fill read back from the stream at
// stored, on the cursor as a delivery is judged (judge), in one transaction that holds the
// project's position as a batch's does (lockPosition, heldParts), and answers what it came to
// (fillStep). identity is the daemon the cursor followed as the fill began; a cursor that follows
// another, or none, or holds no store by now answers fillMoved. places is whether the fill's
// placement step found that the stream places the cursor's baseline at message (placeFill).
//   - A message judge takes is taken as a delivery's batch takes it (takeMessage), the cursor's
//     stream position moved with it, and a reason judge gives for it (ReadReasonSchema,
//     ReadReasonAddress) owed with no holder where the cursor does not owe it yet, so the read it
//     calls for is made as any owed read is. A message at or below the cursor moves no cursor, and
//     the stream position still moves to it where it stands below: marked where nothing in the
//     stream placed the baseline before (baselineUnplaced) and the message does not place it either,
//     being neither where places says nor the cursor's own (cursor.owns). A part of a split message
//     is held, and moves neither (fillHeld).
//   - A message of a store the cursor drops (outcomeForgotten) is skipped. An unverified other
//     store is a boundary: a later message cannot move stream progress past a possible new
//     baseline before a read orders both stores. So is a message of another run at or below the
//     cursor's sequence (cursor.lowerRun), which the cursor alone cannot order: the fill owes the
//     boot read for it, a crowded delivery's acknowledgement of it notwithstanding (fillBoundary).
//   - A message that does not follow the cursor stops at missing sequences or a counter
//     rollback. A good snapshot later authorizes replay across that boundary.
//   - A message refused for good advances the cursor without its events and owes refused via
//     skipRefused: fillTook where that moved the stream position, fillHeld where the message does
//     not follow the cursor. Later retained messages still run in order; the read keeps its
//     observations pending until those events reach its sequence.
//
// Any other failure of the database answers its error.
func (in *Intake) fillOne(ctx context.Context, project, identity string, message stateMessage, stored storedMessage, places bool) (fillStep, error) {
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
	if current.lowerRun(message) {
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
	positioned := false
	err = func() error {
		moved, err := takeMessage(ctx, tx, project, message, len(stored.Data), current, held, stored.Subject, int64(stored.Sequence))
		if err != nil {
			return err
		}
		positioned = moved
		if !moved && current.lastSeq != nil && message.Seq <= *current.lastSeq {
			move := cursorMove{streamSeq: int64(stored.Sequence), subject: &stored.Subject,
				unplaced: current.baselineUnplaced() && !places && !current.owns(message)}
			if positioned, err = moveCursor(ctx, tx, project, move); err != nil {
				return err
			}
		}
		if reason != "" {
			if err := oweAgain(ctx, tx, project, identity, []string{reason}); err != nil {
				return err
			}
		}
		return tx.Commit(ctx)
	}()
	if refusedForGood(err) != nil {
		_ = tx.Rollback(ctx)
		positioned, err = in.skipRefused(ctx, project, message, stored.Subject, int64(stored.Sequence))
	}
	switch {
	case err != nil:
		return fillMoved, err
	case positioned:
		return fillTook, nil
	default:
		return fillHeld, nil
	}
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
	case ctx.Err() != nil || !errors.Is(err, natsgo.ErrMsgNotFound):
		return fillUnavailable, false, in.streamReadFailed(ctx, err, project, subject, "recheck retained state messages", "seq", next)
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
// messages by the floor an earlier read kept, if any, and otherwise places none by it (placer), and
// defers where that leaves a message of another run above the snapshot it cannot order
// (placer.unorderable).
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
