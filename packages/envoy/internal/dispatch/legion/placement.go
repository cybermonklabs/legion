package legion

// placement.go holds what places a cursor with no stream position among the retained state
// messages a scan of the stream meets (Intake.fill's bootstrap, Intake.replaySnapshot): the
// observables that place the cursor's baseline (the placed values, positionLine), the messages a
// scan passes with nothing to place them (unplaced, unplacedLine), and what a whole read's replay
// knows of both as it scans (placement, Intake.placeByDelivery).

import (
	"context"
)

// positionLine is logged at INFO at each whole read of a cursor that had no stream position, and
// where a fill gives such a cursor its first position: project, scan (scanRead or scanFill), by
// (the observable that placed the cursor's baseline, one of the placed values) and, for a read,
// its reasons.
const positionLine = "legion intake: a scan of a cursor with no stream position"

// unplacedLine is logged at WARN where a scan of a cursor with no stream position passes retained
// messages of the cursor's store or of the snapshot's that nothing places before or after the
// cursor's baseline: project, reason (unplacedBefore or unplacedOnly), from and through (their
// first and last stream sequences) and messages (how many). The scan records none of them: a
// read's snapshot covers them, as every read of the release before this one covered every
// retained message, and each message the scan places is still recorded as its own change.
const unplacedLine = "legion intake: retained state messages that nothing places before or after the cursor's baseline are passed"

// The scans positionLine names.
const (
	scanRead = "read"
	scanFill = "fill"
)

// The observables that place a cursor with no stream position (positionLine's by).
const (
	// placedCursorRun is a retained message of the cursor's run: at or below its sequence, it is
	// the baseline or before it, and so is every message stored before it; above it, it is after.
	placedCursorRun = "cursor-run"
	// placedStoreSequence is a retained message of the cursor's store above its sequence, of
	// another run: the store counts its sequence across its runs, so the message was stored after
	// the baseline. A boot at the cursor's next sequence is one (stateMessage.bootsNext).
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
	// cursor's store or the snapshot's stored above it was stored after the read began, so after the
	// baseline, and where nothing of those stores is retained, it is the read's position.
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
	unplacedBefore = "stored before the first retained message placed after the cursor's baseline"
	unplacedOnly   = "no retained message places the cursor's baseline"
)

// unplaced is the stream range of the retained messages a scan passed with nothing to place them
// (unplacedLine): the first and last stream sequence, and how many.
type unplaced struct {
	from, through uint64
	count         int
}

// add counts the message at stream sequence seq, which a scan meets after every message counted.
func (u *unplaced) add(seq uint64) {
	if u.count == 0 {
		u.from = seq
	}
	u.through = seq
	u.count++
}

// placement is what a whole read's replay of a cursor with no stream position knows, in stream
// order, of where the cursor's baseline stands (replaySnapshot). past is set once a message placed
// after the baseline has been met, or from the scan's start where the delivery places it: every
// message of the cursor's store or of the snapshot's met from then on was stored after it. by is
// the observable that placed it, "" for none yet. lost is what the scan met before past that
// nothing has placed yet. baselineMet is whether a message of the cursor's run at or below its
// sequence was met, and consulted whether the delivery was read (placeByDelivery).
type placement struct {
	past        bool
	by          string
	lost        unplaced
	baselineMet bool
	consulted   bool
}

// placeByDelivery places the baseline by its delivery (placedDelivery) where messages would
// otherwise go unplaced: once per read, where the scan met no message of the cursor's run at or
// below its sequence, and where the cursor last moved by a delivered message (lastMoveDelivered).
// It reports whether it did; the replay then scans again from its start with past set, since it
// skipped, and recorded nothing of, every message before past. A store publishes its rows in
// order, so no message of the cursor's run at or below its sequence comes after the first one of
// its store above it, where the replay asks.
func (in *Intake) placeByDelivery(ctx context.Context, project string, place *placement) (bool, error) {
	if place.consulted || place.baselineMet {
		return false, nil
	}
	place.consulted = true
	delivered, err := lastMoveDelivered(ctx, in.pool, project)
	if err != nil || !delivered {
		return false, err
	}
	place.past, place.by, place.lost = true, placedDelivery, unplaced{}
	return true, nil
}

// logPlaced logs positionLine for project's scan with what placed its cursor, and attributes,
// a read's reasons where it is one.
func (in *Intake) logPlaced(project, scan, by string, attributes ...any) {
	in.logger().Info(positionLine, append([]any{"project", project, "scan", scan, "by", by}, attributes...)...)
}

// warnUnplaced logs unplacedLine for lost, the messages of project a scan passed for reason.
func (in *Intake) warnUnplaced(project, reason string, lost unplaced) {
	in.logger().Warn(unplacedLine, "project", project, "reason", reason, "from", lost.from, "through", lost.through,
		"messages", lost.count)
}
