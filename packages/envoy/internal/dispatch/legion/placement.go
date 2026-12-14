package legion

// placement.go holds what places a cursor with no stream position among the retained state
// messages a scan of the stream meets (Intake.fill's bootstrap, Intake.replaySnapshot): what a scan
// reads back before it places anything (retained, Intake.survey), the observables that place the
// cursor's baseline (the placed values, positionLine), the messages a scan passes with nothing to
// place them (unplaced, unplacedLine), the late rows of the cursor's store it passes as the
// baseline's (storeOrder), and what a whole read's replay knows of all of them as it scans
// (placement, Intake.placeByDelivery).

import (
	"context"
	"errors"
	"fmt"
	"time"

	natsgo "github.com/nats-io/nats.go"
)

// positionLine is logged at INFO at each whole read of a cursor that had no stream position, and
// where a fill gives such a cursor its first position: project, scan (scanRead or scanFill), by
// (the observable that placed the cursor's baseline, one of the placed values) and, for a read,
// its reasons.
const positionLine = "legion intake: a scan of a cursor with no stream position"

// unplacedLine is logged at WARN where a scan of a cursor with no stream position passes retained
// messages of the cursor's store or of the snapshot's that nothing places before or after the
// cursor's baseline, one line for each stream range of them: project, reason (unplacedBefore,
// unplacedOnly or unplacedRestore), from and through (the range's first and last stream sequences)
// and messages (how many it holds). A range holds no other message of the project, so from and
// through name no message the scan placed. The scan records none of them: a read's snapshot covers
// them, and each message the scan places is still recorded as its own change. A late row of the
// cursor's store (storeOrder) is the baseline's, and is not one of them. Messages passed before
// the scan places the baseline are named when it places it, or at its end; a late row after a
// restore (unplacedRestore) is named right after the first take or commit after it, before
// the scan reads, records or fails on anything else, since once a commit gives the cursor a stream
// position past it no later scan meets it again.
const unplacedLine = "legion intake: retained state messages that nothing places before or after the cursor's baseline are passed"

// The scans positionLine names.
const (
	scanRead = "read"
	scanFill = "fill"
)

// The observables that place a cursor with no stream position (positionLine's by).
const (
	// placedCursorRun is a retained message of the cursor's run: at or below its sequence, it is
	// the baseline or before it, and so is every message stored before it, so no message stored
	// before the last such message places the baseline (retained.anchor); above it, it is after.
	placedCursorRun = "cursor-run"
	// placedStoreSequence is a retained message of the cursor's store above its sequence, of
	// another run: the store counts its sequence across its runs, so the message was stored after
	// the baseline. A boot at the cursor's next sequence is one (stateMessage.bootsNext). So is a
	// message at or below the cursor's sequence that follows a message of the store at or above its
	// own: the store's sequence went back after the baseline (replayPass). A message above the
	// cursor's sequence that the store's sequence steps down after (retained.down), a boot at its
	// next sequence among them, may be from before a restore that came before the baseline, so its
	// sequence places nothing.
	placedStoreSequence = "store-sequence"
	// placedSnapshotRun is the project's first retained message being of the snapshot's run, which
	// serves the cursor's store and is not the cursor's run. Each boot makes a run of its own and one
	// daemon holds a store's project at a time, so that run began after the baseline; the store
	// publishes its rows in order and the stream removes the oldest first, so nothing retained before
	// that run's first message is left to place. It holds while at most one copy of a store's
	// database runs a daemon of the project.
	placedSnapshotRun = "snapshot-run"
	// placedDelivery is the cursor's last move having come by a delivered message
	// (lastMoveDelivered) with no message of the cursor's run at or below its sequence retained: the
	// stream removes a project's messages oldest first, so with that baseline gone every retained
	// message was stored after it. It holds while no operator deletes or purges state messages.
	placedDelivery = "delivery"
	// placedStreamEnd is the stream end read before the request (wholeRead.floor): a message of the
	// snapshot's store, or of the cursor's above its sequence, stored above it was stored after the
	// read began, so after the baseline, and where nothing of those stores is retained, it is the
	// read's position. The floor shows when a message reached the stream, not when it was
	// committed, so it orders no message of the cursor's store at or below the cursor's sequence.
	placedStreamEnd = "stream-end"
	// placedKept is a read that kept the cursor where it stands (cursor.keeps): the fill places it.
	placedKept = "kept"
	// placedFailed is a read that failed.
	placedFailed = "failed"
	// placedNone is a read whose scan met retained messages and placed none of them (unplacedLine).
	placedNone = "none"
)

// The reasons unplacedLine names.
const (
	unplacedBefore  = "stored before the first retained message placed after the cursor's baseline"
	unplacedOnly    = "no retained message places the cursor's baseline"
	unplacedRestore = "the store's sequence went back, and nothing orders them against the cursor's baseline"
)

// unplaced is the retained messages a scan passed with nothing to place them (unplacedLine), as
// the stream ranges they make, and how many they are. A range holds the messages added at
// consecutive places in the scan (retained.messages), so another message of the project ends it.
type unplaced struct {
	ranges []streamRange
	count  int
	last   int
}

// streamRange is a run of unplaced messages: the first and last stream sequence, and how many.
type streamRange struct {
	from, through uint64
	count         int
}

// add counts the message at stream sequence seq, at place at of the scan, which a scan meets after
// every message counted.
func (u *unplaced) add(seq uint64, at int) {
	if u.count > 0 && at == u.last+1 {
		r := &u.ranges[len(u.ranges)-1]
		r.through, r.count = seq, r.count+1
	} else {
		u.ranges = append(u.ranges, streamRange{from: seq, through: seq, count: 1})
	}
	u.last = at
	u.count++
}

// placement is what a whole read's replay of a cursor with no stream position knows, in stream
// order, of where the cursor's baseline stands (replaySnapshot). past is set once a message placed
// after the baseline has been met, or from the scan's start where the delivery places it
// (delivered): every message of the cursor's store or of the snapshot's met from then on was stored
// after it. by is the observable that placed it, "" for none yet, which the position line names.
// lost is what the scan met before past that nothing has placed yet, and late how many messages it
// passed before past as the baseline's (lateHeld). unordered is what it passed as lateUnordered and
// has not named on a WARN yet. The delivery places all of them, since the baseline it came by was
// stored before every retained message. baselineMet is whether the scan holds a message of the
// cursor's run at or below its sequence (retained.anchor), and consulted whether the delivery was
// read (placeByDelivery). logged is whether the read's position line was logged.
type placement struct {
	past        bool
	delivered   bool
	by          string
	lost        unplaced
	late        int
	unordered   unplaced
	baselineMet bool
	consulted   bool
	logged      bool
}

// placeByDelivery places the baseline by its delivery (placedDelivery) where messages would
// otherwise go unplaced or be skipped as late: once per read, where the scan holds no message of
// the cursor's run at or below its sequence, and where the cursor last moved by a delivered message
// (lastMoveDelivered).
// It reports whether it did; the replay then scans again from its start with past set, since it
// skipped, and recorded nothing of, every message before past.
func (in *Intake) placeByDelivery(ctx context.Context, project string, place *placement) (bool, error) {
	if place.consulted || place.baselineMet {
		return false, nil
	}
	place.consulted = true
	delivered, err := lastMoveDelivered(ctx, in.pool, project)
	if err != nil || !delivered {
		return false, err
	}
	place.past, place.delivered, place.by, place.lost, place.late, place.unordered = true, true, placedDelivery, unplaced{}, 0, unplaced{}
	return true, nil
}

// scanPayloadBudget is the most bytes of message payloads a scan holds while it reads the stream
// (Intake.survey), so that it records the messages it places without reading them again; a message
// read past it keeps its head alone, and is read again where the scan records it (Intake.full).
const scanPayloadBudget = 64 << 20

// retainedMessage is one of a project's messages a scan read back from the stream (Intake.survey):
// its stored copy, its size, and, where it is a state message (state), the message decoded and
// whether it is a boot at the cursor's next sequence (stateMessage.bootsNext). A snapshot answer's
// part, or a message that does not decode, is one too, with state false. Past scanPayloadBudget its
// payload and events are let go.
type retainedMessage struct {
	stored    storedMessage
	bytes     int
	message   stateMessage
	state     bool
	bootsNext bool
}

// retained is what a scan of the stream for a cursor read back before it places anything: the
// project's messages in stream order, how many messages of other projects it read (others), and the
// places in that order of what orders a cursor with no stream position against them, each the
// index of a message, -1 for none. anchor is the last message of the cursor's run at or below its
// sequence: it is the baseline or before it, and so is every message stored before it, so nothing
// before it places the baseline (placedCursorRun). own is the last at exactly its sequence: the
// baseline itself, which also orders the late messages stored before it after a restore
// (lateUnordered). down is, for each store, the last message whose sequence is below the message of
// the store before it: the store's sequence went back there, so a message of another run of the
// store stored before it may be from before a restore that came before the baseline
// (placedStoreSequence).
type retained struct {
	messages    []retainedMessage
	others      int
	anchor, own int
	down        map[string]int
}

// stepsDownAfter reports whether store's sequence steps down after the message at place at of the
// scan: that message is from before the restore the step down shows.
func (r retained) stepsDownAfter(at int, store string) bool {
	down, ok := r.down[store]
	return ok && at < down
}

// survey reads back the messages the notification stream holds on subject from stream sequence
// from through through, for project's cursor current, which holds a store and a sequence: each of
// project's messages, and where the facts that place a cursor with no stream position stand among
// them (retained). It tells NATS that msg, the delivery the scan is made for, nil for none, is
// still in hand every applyLastRetry. A stream failure returns its error, which the caller retries
// while it keeps its message: it never shows that a message is absent.
func (in *Intake) survey(ctx context.Context, msg *natsgo.Msg, project, subject string, from, through uint64, current cursor) (retained, error) {
	scan := retained{anchor: -1, own: -1, down: map[string]int{}}
	last := map[string]int64{}
	kept := 0
	progress := time.Now()
	for next := from; next <= through; {
		if msg != nil && time.Since(progress) >= applyLastRetry {
			in.inProgress(msg)
			progress = time.Now()
		}
		stored, err := in.stored.NextStoredMessage(ctx, subject, next)
		if errors.Is(err, natsgo.ErrMsgNotFound) {
			break
		}
		if err != nil {
			if ctx.Err() != nil {
				return retained{}, ctx.Err()
			}
			in.logger().Warn(fillReadFailedLine, "project", project, "subject", subject, "seq", next, "error", err)
			return retained{}, fmt.Errorf("read retained state messages of %s: %w", project, err)
		}
		if stored.Sequence > through {
			break
		}
		next = stored.Sequence + 1
		envelope, of, snapshot := payloadHead(stored.Data)
		if of != project {
			scan.others++
			continue
		}
		m := retainedMessage{stored: stored, bytes: len(stored.Data)}
		if !snapshot {
			if message, err := decodeStateMessage(envelope, stored.Data); err == nil {
				m.message, m.state, m.bootsNext = message, true, message.bootsNext(current)
			}
		}
		if kept += m.bytes; kept > scanPayloadBudget {
			m.stored.Data, m.message.RawEvents, m.message.Events = nil, nil, nil
		}
		at := len(scan.messages)
		if message := m.message; m.state {
			if current.holdsStore(message.StateID) && current.run != nil && message.Run == *current.run && message.Seq <= *current.lastSeq {
				scan.anchor = at
				if message.Seq == *current.lastSeq {
					scan.own = at
				}
			}
			if before, met := last[message.StateID]; met && message.Seq < before {
				scan.down[message.StateID] = at
			}
			last[message.StateID] = message.Seq
		}
		scan.messages = append(scan.messages, m)
	}
	return scan, nil
}

// full is m with its payload and its events, read again from the stream where the scan let them go
// (scanPayloadBudget): ok is false where the stream no longer holds it.
func (in *Intake) full(ctx context.Context, project string, m retainedMessage) (retainedMessage, bool, error) {
	if m.stored.Data != nil {
		return m, true, nil
	}
	stored, err := in.stored.NextStoredMessage(ctx, m.stored.Subject, m.stored.Sequence)
	if errors.Is(err, natsgo.ErrMsgNotFound) {
		return m, false, nil
	}
	if err != nil {
		if ctx.Err() != nil {
			return m, false, ctx.Err()
		}
		in.logger().Warn(fillReadFailedLine, "project", project, "subject", m.stored.Subject, "seq", m.stored.Sequence, "error", err)
		return m, false, fmt.Errorf("read a retained state message of %s again: %w", project, err)
	}
	if stored.Sequence != m.stored.Sequence {
		return m, false, nil
	}
	message, err := decodeStateMessage(nil, stored.Data)
	if err != nil {
		return m, false, nil
	}
	m.stored, m.message = stored, message
	return m, true, nil
}

// storeOrder judges, in stream order, the messages of a cursor's store that a scan of a cursor with
// no stream position meets (replayPass, the fill's bootstrap). A message at or below the cursor's
// sequence, of another run, is late: the daemon's lane publishes a store's rows in sequence order,
// so absent a restore it is a late publish of a row the baseline already holds. A message of the
// store before it, at or above its sequence, shows the store's sequence went back after the
// baseline where it was stored above the read's floor (highAbove), or below the floor after the
// store's old history (highBelow), which ends at its last message above the cursor's sequence or
// its last step down, since a restore before the read is in the read's snapshot. With no floor, as
// for a fill or a failed floor read, every message is below it. restore is set once Dispatch sees
// a restore it cannot place: a step down among the messages judged, or a snapshot of the store
// below the cursor's sequence.
type storeOrder struct {
	lastSeq              int64
	highAbove, highBelow int64
	prev                 int64
	met, restore         bool
}

// lateness is storeOrder's verdict on a message of the cursor's store.
type lateness int

const (
	// notLate is a message of the cursor's run, or one above the cursor's sequence: the scan's other
	// rules place it.
	notLate lateness = iota
	// lateRestored is a late message after the store's sequence went back after the baseline: it is
	// recorded as its own change.
	lateRestored
	// lateHeld is a late publish of a row the baseline holds: it passes with no record and no WARN.
	lateHeld
	// lateUnordered is a late message after a restore Dispatch sees but cannot place against the
	// baseline: the snapshot covers it and unplacedLine names it.
	lateUnordered
)

// judge gives its verdict on message, of the cursor's store and stored below the read's floor or
// not, from the messages judged before it and its own step down, and then counts it.
func (o *storeOrder) judge(message stateMessage, ofCursor, below bool) lateness {
	down := o.met && message.Seq < o.prev
	end := below && (message.Seq > o.lastSeq || down)
	if end {
		o.highBelow = 0
	}
	o.restore = o.restore || down
	verdict := notLate
	if !ofCursor && message.Seq <= o.lastSeq {
		switch {
		case max(o.highAbove, o.highBelow) >= message.Seq:
			verdict = lateRestored
		case o.restore:
			verdict = lateUnordered
		default:
			verdict = lateHeld
		}
	}
	switch {
	case !below:
		o.highAbove = max(o.highAbove, message.Seq)
	case !end:
		o.highBelow = max(o.highBelow, message.Seq)
	}
	o.prev, o.met = message.Seq, true
	return verdict
}

// logPlaced logs positionLine for project's scan with what placed its cursor, and attributes,
// a read's reasons where it is one.
func (in *Intake) logPlaced(project, scan, by string, attributes ...any) {
	in.logger().Info(positionLine, append([]any{"project", project, "scan", scan, "by", by}, attributes...)...)
}

// warnUnplaced logs unplacedLine for each stream range of lost, the messages of project a scan
// passed for reason.
func (in *Intake) warnUnplaced(project, reason string, lost unplaced) {
	for _, r := range lost.ranges {
		in.logger().Warn(unplacedLine, "project", project, "reason", reason, "from", r.from, "through", r.through, "messages", r.count)
	}
}
