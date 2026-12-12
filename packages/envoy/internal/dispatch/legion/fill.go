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
	// fillUnavailable is a fill that read nothing back, or stopped before the stream's end: the
	// intake has no stored-message reader, the cursor names no stream position or holds no store,
	// the cursor moved under the fill (a write of the setting), or the stream could not be read.
	fillUnavailable fillResult = iota
	// fillGap is a fill that stopped at a message past a gap the stream does not hold, a boot of a
	// daemon whose counter went back, or a message the database refuses for good, or that found the
	// cursor where its last fill stopped so (fillPosition).
	fillGap
	// fillFilled is a fill that took, in their order, every message of the cursor's store the
	// stream holds past the cursor, and took the gap read out of what the cursor owes.
	fillFilled
)

// String is the result as fillLine names it.
func (r fillResult) String() string {
	switch r {
	case fillGap:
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
	// fillSkipped is a message the fill leaves to its own delivery: one of a store the cursor drops
	// or of another store, whose delivery calls for what it calls for.
	fillSkipped
	// fillStopped is a message the fill stops at: one judge finds past a gap or a boot that does not
	// follow (outcomeUnfollowed), or one the database refuses for good.
	fillStopped
	// fillMoved is a message the fill could not judge on the cursor it began on: the setting was
	// written meanwhile, or the project deleted.
	fillMoved
)

// fill takes into project's cursor, in their order, the state messages of the cursor's store the
// notification stream holds on subject past the cursor, and answers what it came to (fillResult).
// It runs on the project's runner, outside any transaction of the caller's: before a message whose
// first sequence is past the cursor's next one goes to the read rule (applyBatch, fillFirst),
// before a whole read a gap is among the reasons of is made (applyMessage, readRefused,
// startingPoint), and where a message past stateMaxWaiting was acknowledged unapplied (queueFill).
// msg is the message whose delivery the fill is made for, which it tells NATS is still in hand
// every applyLastRetry of a long fill, and nil for none. subject is the lane that message came on,
// or the cursor's own lane, or every state lane (stateSubject).
//
// It answers fillUnavailable, and changes nothing, for an intake with no stored-message reader
// (ReadWhole's), a cursor that does not follow its source, holds no store or names no stream
// position (cursor.streamSeq), and answers fillGap with no scan where the cursor stands where its
// last fill stopped at a gap (fillPosition). Otherwise it reads the stream from the sequence after
// the cursor's stream position: NextStoredMessage, then the next one after each answer, until
// nats.ErrMsgNotFound. It skips each message that is no state message of the project (another
// project's, one whose payload does not decode, and a snapshot answer's part, which shares the
// state lane: payloadHead), and judges each of the project's on the cursor as a delivery is judged
// (fillOne), in a transaction of its own. Where it reaches the stream's end with no stop it makes
// sure of it under the cursor's lock and takes ReadReasonGap out of what the cursor owes (fillEnd):
// every message the stream holds past the cursor has been taken, so no gap the stream could fill
// stands. A message it takes is never acknowledged by it and never holds a read: its delivery or
// redelivery later finds it at or below the cursor and is acknowledged as one.
//
// A stream read that fails answers fillUnavailable, and what the fill took stays taken; ctx's end
// answers its error. A database step that fails answers its error, for the caller to try the fill
// again in place (fillInPlace). It logs fillLine where it took or skipped any message, and where
// pastCap, the messages past stateMaxWaiting that called for it (queueFill), is above 0, whatever it
// came to.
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
		if bootstrap && current.holdsStore(message.StateID) {
			if message.Seq <= *current.lastSeq {
				skipped++
				continue
			}
			bootstrap = false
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
			taken++
			if subject == stateSubject {
				subject = stored.Subject
			}
			continue
		}
		result = fillGap
		if step == fillMoved {
			result = fillUnavailable
		}
		break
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
//   - A message of a store the cursor drops, or of another store (outcomeForgotten,
//     outcomeOtherStore), is skipped: its own delivery calls for what it calls for.
//   - A message that does not follow the cursor (outcomeUnfollowed: a gap the stream does not
//     hold, a boot that does not follow) stops the fill, which records where the cursor stood
//     (Intake.gapAt). So does a message whose take the database refuses for good
//     (refusedForGood), which owes ReadReasonRefused with no holder where the cursor does not owe
//     it yet, as readRefused would have it read, so no runner is held on a write the database will
//     never take.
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
	result, reason := judge(current, held, source, message, false, false)
	switch result {
	case outcomeDone:
	case outcomeForgotten, outcomeOtherStore:
		return fillSkipped, nil
	default:
		in.stopAt(project, current)
		return fillStopped, nil
	}
	err = func() error {
		moved, err := takeMessage(ctx, tx, project, message, len(stored.Data), current, held, stored.Subject, int64(stored.Sequence))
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
	if err := oweAgain(ctx, in.pool, project, identity, []string{ReadReasonRefused}); err != nil {
		return fillMoved, err
	}
	in.stopAt(project, current)
	return fillStopped, nil
}

// fillEnd ends a fill of project's cursor that found nothing on subject at or after the stream
// sequence next, in one transaction that first locks the cursor (lockPosition): under that lock it
// reads the stream once more at next, and where a message is stored there it commits nothing and
// answers more, so the fill reads on; where none is, it takes ReadReasonGap out of what the cursor
// owes, and the holder and its count where nothing is left owed, where the cursor still follows
// identity (dropOwed), and answers fillFilled. A message past stateMaxWaiting whose owed gap read
// committed before the lock was stored before it, so the read under the lock finds it; one whose
// owe commits after it owes the gap read again and queues a fill of its own (judgeCrowded). A
// stream read that fails, and a cursor that follows another daemon by now, answer
// fillUnavailable; ctx's end and a database step that fails answer their error.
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
// before a whole read begins (readWhole, wholeRead.floor), and nil for an intake with no
// stored-message reader or where the read fails, which it logs at WARN: a good read that moves the
// cursor then leaves it no stream position, and the next batch gives it one.
func (in *Intake) streamFloor(ctx context.Context) *int64 {
	if in.stored == nil {
		return nil
	}
	last, err := in.stored.LastStoredSequence(ctx, stateSubject)
	if err != nil {
		if ctx.Err() == nil {
			in.logger().Warn("legion intake: read the stream's last sequence on the state lanes before a whole read; the read sets no stream position",
				"error", err)
		}
		return nil
	}
	floor := int64(last)
	return &floor
}
