package legion

// placement.go holds the one placement step that the fill (Intake.fill) and a whole read's replay
// (Intake.replaySnapshot) both take over the retained state messages of a cursor, message by message
// in stream order (placer, placeStep): what a scan reads back before it places anything (retained,
// Intake.survey, Intake.full), the observables that place the cursor's baseline (the placed values,
// positionLine), the messages a scan passes with nothing to place them (unplaced, unplacedLine) and
// when it names them (Intake.namePlacement), the late rows of the cursor's store (storeOrder), and
// the failure of a stream read every scan makes (Intake.streamReadFailed).

import (
	"context"
	"errors"
	"fmt"
	"time"

	natsgo "github.com/nats-io/nats.go"
)

// positionLine is logged at INFO at each whole read of a cursor whose baseline the stream does not
// place (cursor.baselineUnplaced): one with no stream position, or with a marked one (cursor.marked).
// It is logged too where a fill gives a cursor with no stream position its first one: project, scan
// (scanRead or scanFill), by (the observable that placed the cursor's baseline, one of the placed
// values) and, for a read, its reasons.
const positionLine = "legion intake: a scan of a cursor whose baseline the stream does not place"

// unplacedLine is logged at WARN where a scan of a cursor whose baseline the stream does not place
// passes retained messages of the cursor's store or of the snapshot's that nothing places before or
// after the cursor's baseline, one line for each stream range of them: project, reason
// (unplacedBefore, unplacedOnly or unplacedRestore), from and through (the range's first and last
// stream sequences) and messages (how many it holds). A range holds no other message of the
// project, so from and through name no message the scan placed. The scan records none of them: a
// read's snapshot covers them, and each message the scan places is still recorded as its own
// change. A late row of the cursor's store the baseline holds (lateHeld) is not one of them. The
// scan names them right after the first commit that moves the cursor's stream position past them,
// since no later scan meets them again, and a read's replay at its end (Intake.namePlacement). The
// replay of a read that the same intake makes again goes on with the first one's pass (replayPass),
// so it meets none of them twice. A later scan that meets them again, as the read a deferred read
// owes does, names them again.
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
	// own: the store's sequence went back after the baseline (storeOrder). A message above the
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
	// placedReplay is a marked stream position (cursor.marked): the one the replay of a read before
	// this one, which was not recorded, gave the cursor under its baseline, or a later one a fill
	// moved that mark to. That replay placed the baseline before every message past the position it
	// gave.
	placedReplay = "replay"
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
	u.count++
	if len(u.ranges) > 0 && at == u.last+1 {
		r := &u.ranges[len(u.ranges)-1]
		r.through, r.count = seq, r.count+1
	} else {
		u.ranges = append(u.ranges, streamRange{from: seq, through: seq, count: 1})
	}
	u.last = at
}

// placeKind is what the placement step decides of one retained message (placer.step).
type placeKind int

const (
	// stepPassed is no state message, one of a store the cursor drops (the fill's input), or one at
	// or below the stream position a replay of a read before gave the cursor (placer.through): it
	// places nothing.
	stepPassed placeKind = iota
	// stepOtherStore is a message of neither the cursor's store nor the snapshot's. The fill starts
	// at it, where fillOne stops at the store's boundary; the replay passes it.
	stepOtherStore
	// stepOlder is the baseline's or older: stored before the last message of the cursor's run at
	// or below its sequence (retained.anchor).
	stepOlder
	// stepLost is a message nothing places yet. Unless the delivery places it, it is named unplaced.
	stepLost
	// stepLateHeld is a late publish of a row the baseline holds (lateHeld).
	stepLateHeld
	// stepUnordered is a late row after a restore that nothing orders against the baseline
	// (lateUnordered), named unplaced (unplacedRestore).
	stepUnordered
	// stepOwn is the last message of the cursor's run at or below its sequence, where the stream
	// holds the cursor's own message (retained.own): it places the baseline by the cursor's run, and
	// every message after it was stored after the baseline. The fill starts at it, which gives the
	// cursor a stream position with no move.
	stepOwn
	// stepBaseline is the last message of the cursor's run at or below its sequence, where the
	// stream does not hold the cursor's own message: the baseline or before it, so a later message
	// must still place the baseline. The fill starts after it.
	stepBaseline
	// stepPlaces places the baseline before the message, by placeStep.by: the replay records it, and
	// the fill starts at it.
	stepPlaces
	// stepRestored is a late row that the store's order, the cursor's own message stored before it,
	// or the delivery orders after the baseline: it is recorded as its own change. A fill stops at
	// it, for the read's replay to record it.
	stepRestored
	// stepAfter is a message after the baseline that the replay records.
	stepAfter
	// stepDelivery waits for the delivery fact (lastMoveDelivered), which placer.settle reads and
	// placer.delivery takes.
	stepDelivery
	// stepRestart is the delivery placing the baseline before every retained message. The replay,
	// which recorded nothing of what it passed, scans again from the start; the fill stops, for the
	// read's replay to record them.
	stepRestart
	// stepLive is a later message of the snapshot's run in the cursor's store: the replay ends, and
	// leaves it and what follows to their delivery.
	stepLive
	// stepPastLive is past the snapshot: the replay leaves it to its delivery.
	stepPastLive
	// stepDefer is a newer message of the cursor's run past the live suffix: the replay ends there,
	// and the read is deferred (replayResult.deferred) until a later snapshot orders both
	// baselines. What the replay recorded before it stays recorded, and the cursor stays where those
	// records left it.
	stepDefer
	// stepNoFloor is a message of another run of the snapshot's store above its sequence that
	// nothing orders against the snapshot (placer.unorderable): the read is deferred, and owed for
	// retry too, which no fill takes out (fillEnd), so the next read, with a floor of its own,
	// orders it.
	stepNoFloor
	// stepEnd is the end of a pass (placer.end).
	stepEnd
)

// placeStep is the placement step's decision on one retained message: its kind, by for a message
// that places the baseline (positionLine's by), and passes for a message the replay passes
// unrecorded whose move the snapshot holds, which the read's stream position may pass.
type placeStep struct {
	kind   placeKind
	by     string
	passes bool
}

// placer is the one placement step of a scan of a cursor's retained messages (step), and what it
// knows, in stream order, of where the cursor's baseline stands. The fill and the replay take the
// same step; what differs between them is its inputs (fillPlacer, replayPlacer):
//   - floor, the stream end read before the read's request (wholeRead.floor): nil for a fill, and
//     where it could not be read;
//   - read, whose snapshot's store, run and sequence the replay places against: nil for a fill;
//   - bootOnly, the fill's rule that another run above the cursor's sequence places the baseline
//     only at a boot at its next sequence, the one message of another run fillOne takes;
//   - drops, the fill's drop of a store the cursor drops, as fillOne drops it: the replay records
//     the snapshot's store whatever the cursor marked (cursor.afterRead clears the mark).
//
// baselineUnplaced is whether the stream does not place the cursor's baseline
// (cursor.baselineUnplaced): a message of its store at or below its sequence, of another run, is
// then judged as a late row (storeOrder), where past a baseline the stream placed every message is
// past it. past is set once a message placed after the baseline has been met, from the start where
// the cursor has a stream position, or from the start where the delivery places it (delivered):
// every message of the cursor's store or of the snapshot's met from then on was stored after it.
// through is, where the cursor's stream position is marked (cursor.marked), that position: the
// replay that gave it, or a fill past it, recorded or passed each message at or below it, which
// counts here only in the store's order. by is what placed the baseline, "" for none yet. lost is
// what the scan met before past that nothing has placed yet, and late how many late rows the
// baseline holds it passed before past; before and only are the lost messages it names as stored
// before the message that placed the baseline, or as placed by nothing, and unordered the late rows
// after a restore that nothing orders, until the scan names them (Intake.namePlacement). consulted
// is whether the scan read the delivery fact, and logged whether it logged its position line.
//
// order, first, firstOfSnapshot, pastLive and lastCursor are one pass's (restart). firstOfSnapshot
// is whether the scan's first state message is of the snapshot's run, another run of the cursor's
// store, after the last message of the cursor's run at or below its sequence (retained.anchor):
// that run began after the baseline (placedSnapshotRun). pastLive is set at the first message past
// the snapshot that the replay leaves to its delivery, and lastCursor is the cursor's sequence, or
// the highest sequence of a whole message of the cursor's run the replay placed after the baseline
// before then: a message of the cursor's run above it past the live suffix is newer, and defers the
// read (stepDefer), while one at or below it, as a message published again is, does not. waiting is
// the message whose decision waits for the delivery fact.
type placer struct {
	current          cursor
	scan             retained
	baselineUnplaced bool
	through          uint64
	floor            *int64
	read             *wholeRead
	bootOnly         bool
	drops            func(stateMessage) bool

	past, delivered, consulted, logged bool
	by                                 string
	lost, before, only, unordered      unplaced
	late                               int

	order                            storeOrder
	first, firstOfSnapshot, pastLive bool
	lastCursor                       int64

	waiting *waitingStep
}

// waitingStep is a message whose decision waits for the delivery fact: its place, the message,
// and what the step found of it.
type waitingStep struct {
	at    int
	m     retainedMessage
	facts stepFacts
}

// stepFacts is what the placement step finds of one state message: whether it is of the cursor's
// store or the snapshot's, of the cursor's run or the snapshot's, the scan's first state message, a
// late row ordered after the baseline (restored), and stored above the read's floor (afterFloor).
type stepFacts struct {
	inCursorStore, inSnapshotStore bool
	ofCursor, ofSnapshot           bool
	first, restored, afterFloor    bool
}

// fillPlacer is the placement step of a fill of current, which has no stream position and follows
// identity, over scan.
func fillPlacer(current cursor, identity string, scan retained) *placer {
	p := &placer{current: current, scan: scan, baselineUnplaced: true, bootOnly: true,
		drops: func(message stateMessage) bool { return current.drops(message, identity) }}
	p.restart()
	return p
}

// replayPlacer is the placement step of read's replay of current over scan, where baselineUnplaced
// is whether the stream does not place current's baseline (cursor.baselineUnplaced), which the
// replay reads once (replayResult.baselineUnplaced). Past a stream position every message is past
// the baseline; where the position is marked, the scan starts at the stream's first message, so
// the store's order counts the messages the replay that marked it met.
func replayPlacer(current cursor, read *wholeRead, scan retained, baselineUnplaced bool) *placer {
	p := &placer{current: current, scan: scan, baselineUnplaced: baselineUnplaced, floor: read.floor, read: read}
	if current.streamSeq != nil {
		p.past = true
		if p.baselineUnplaced {
			p.through, p.by = uint64(*current.streamSeq), placedReplay
		}
	}
	p.restart()
	return p
}

// restart begins a pass over the scan's messages: a first, and another after the delivery placed
// the baseline before all of them.
func (p *placer) restart() {
	p.order = storeOrder{lastSeq: *p.current.lastSeq, restore: p.snapshotBelow()}
	p.first, p.firstOfSnapshot, p.pastLive, p.lastCursor = true, false, false, *p.current.lastSeq
}

// step decides m, the message at place at of the scan, and counts it.
func (p *placer) step(at int, m retainedMessage) placeStep {
	if !m.state {
		return placeStep{kind: stepPassed}
	}
	message := m.message
	f := stepFacts{first: p.first}
	p.first = false
	if p.drops != nil && p.drops(message) {
		return placeStep{kind: stepPassed}
	}
	f.inCursorStore = p.current.holdsStore(message.StateID)
	f.inSnapshotStore = p.read != nil && message.StateID == *p.read.stateID
	if !f.inCursorStore && !f.inSnapshotStore {
		return placeStep{kind: stepOtherStore}
	}
	// A cursor with no run places nothing by its run: no run tells which messages are the baseline's.
	f.ofCursor = p.current.ofRun(message)
	// A snapshot that names no run takes every message of its store as its run's.
	f.ofSnapshot = p.read != nil && p.read.ofSnapshotRun(message)
	if f.first {
		p.firstOfSnapshot = p.snapshotRun() && f.ofSnapshot && at > p.scan.anchor
	}
	sequence := int64(m.stored.Sequence)
	below := p.floor == nil || sequence <= *p.floor
	if m.stored.Sequence <= p.through {
		// The replay of a read before recorded or passed it: it counts only in the store's order.
		if f.inCursorStore {
			p.order.judge(message, f.ofCursor, below)
		}
		return placeStep{kind: stepPassed}
	}
	if p.baselineUnplaced && f.inCursorStore {
		switch verdict := p.order.judge(message, f.ofCursor, below); {
		case verdict == notLate:
		case verdict == lateRestored || p.delivered:
			// The baseline a delivery placed was stored before every retained message.
			f.restored = true
		case verdict == lateUnordered && p.scan.own >= 0 && at > p.scan.own:
			// The cursor's own message, stored before it, orders it after the baseline.
			f.restored = true
		case p.firstOfSnapshot && f.ofSnapshot:
			// The snapshot's run placed the baseline before its first message, so before this one.
		default:
			if !p.past && at < p.scan.anchor {
				return placeStep{kind: stepOlder, passes: true}
			}
			if verdict == lateHeld {
				if !p.past {
					p.late++
				}
				return placeStep{kind: stepLateHeld, passes: !p.pastLive}
			}
			p.unordered.add(m.stored.Sequence, at)
			return placeStep{kind: stepUnordered, passes: !p.pastLive}
		}
	}
	f.afterFloor = !(f.inCursorStore && message.Seq <= *p.current.lastSeq) && p.floor != nil && sequence > *p.floor
	return p.place(at, m, f)
}

// place decides m, at place at, of which the step found f: where it stands against the baseline,
// and, for the replay, against the snapshot.
func (p *placer) place(at int, m retainedMessage, f stepFacts) placeStep {
	message := m.message
	placed := false
	if !p.past {
		switch {
		case at < p.scan.anchor:
			return placeStep{kind: stepOlder}
		case f.ofCursor && message.Seq <= *p.current.lastSeq:
			p.lost, p.by, p.past = unplaced{}, placedCursorRun, p.scan.own >= 0
			if p.past {
				return placeStep{kind: stepOwn, by: placedCursorRun}
			}
			return placeStep{kind: stepBaseline, by: placedCursorRun}
		case at > p.scan.anchor && (f.restored || f.afterFloor || f.inCursorStore && message.Seq > *p.current.lastSeq &&
			(f.ofCursor || (!p.bootOnly || m.bootsNext) && !p.scan.stepsDownAfter(at, message.StateID))):
			if p.asksDelivery() {
				p.waiting = &waitingStep{at: at, m: m, facts: f}
				return placeStep{kind: stepDelivery}
			}
			p.before, p.lost, p.past, placed = p.lost, unplaced{}, true, true
			if p.by == "" {
				switch {
				case f.afterFloor:
					p.by = placedStreamEnd
				case f.ofCursor:
					p.by = placedCursorRun
				default:
					p.by = placedStoreSequence
				}
			}
		case f.first && p.firstOfSnapshot:
			p.past, p.by, placed = true, placedSnapshotRun, true
		default:
			p.lost.add(m.stored.Sequence, at)
			return placeStep{kind: stepLost}
		}
	}
	if p.read != nil {
		// A later message of the snapshot's store is past the snapshot, whatever its run, since the
		// store counts its sequence across its runs: it is left to its delivery. A message of another
		// run stored before the snapshot was taken is recorded in its order (beforeSnapshot).
		if f.inSnapshotStore && message.Seq > *p.read.stateSeq && (f.ofSnapshot || !f.ofCursor && !p.beforeSnapshot(at, int64(m.stored.Sequence))) {
			switch {
			case f.ofSnapshot && p.current.holdsStore(*p.read.stateID) && p.current.sharesRun(p.read):
				return placeStep{kind: stepLive}
			case !f.ofSnapshot && p.unorderable():
				return placeStep{kind: stepNoFloor}
			}
			p.pastLive = true
			return placeStep{kind: stepPastLive}
		}
		if p.pastLive {
			// A newer message of the cursor's run past the live suffix: a later snapshot must order
			// both baselines.
			if f.ofCursor && message.Seq > p.lastCursor {
				return placeStep{kind: stepDefer}
			}
			return placeStep{kind: stepPastLive}
		}
		if f.ofCursor && !message.More {
			p.lastCursor = max(p.lastCursor, message.Seq)
		}
	}
	switch {
	case f.restored:
		return placeStep{kind: stepRestored, by: p.by}
	case placed:
		return placeStep{kind: stepPlaces, by: p.by}
	default:
		return placeStep{kind: stepAfter}
	}
}

// asksDelivery reports whether the delivery fact is to be read: the scan passed messages before any
// message placed the baseline, and holds no message of the cursor's run at or below its sequence,
// and has not read it yet (lastMoveDelivered is read once per scan).
func (p *placer) asksDelivery() bool {
	return (p.lost.count > 0 || p.late > 0 || p.unordered.count > 0) && p.scan.anchor < 0 && !p.consulted
}

// delivery takes the delivery fact a stepDelivery waits for: whether the cursor last moved by a
// delivered message (lastMoveDelivered). Where it did, the baseline it came by was stored before
// every retained message, so it places all of them (stepRestart). Otherwise it decides the message
// that waited, or the end of the pass.
func (p *placer) delivery(delivered bool) placeStep {
	p.consulted = true
	waiting := p.waiting
	p.waiting = nil
	if delivered {
		p.past, p.delivered, p.by, p.lost, p.late, p.unordered = true, true, placedDelivery, unplaced{}, 0, unplaced{}
		p.restart()
		return placeStep{kind: stepRestart}
	}
	if waiting == nil {
		return p.end()
	}
	return p.place(waiting.at, waiting.m, waiting.facts)
}

// settle is step, the placement step's decision on a message or on the end of a pass, where it does
// not wait for the delivery fact, and otherwise what the fact that fact reads (lastMoveDelivered)
// decides (delivery): the one place both scans read the fact (placeFill, replayPass.settle). Where
// fact fails, it answers step, still waiting, with the error, and the caller takes it again.
func (p *placer) settle(step placeStep, fact func() (bool, error)) (placeStep, error) {
	if step.kind != stepDelivery {
		return step, nil
	}
	delivered, err := fact()
	if err != nil {
		return step, err
	}
	return p.delivery(delivered), nil
}

// end is the step at the end of a pass: stepDelivery where the delivery fact may place what the
// pass passed before any message placed the baseline, and otherwise stepEnd, what nothing placed
// then named as such (unplacedOnly).
func (p *placer) end() placeStep {
	if !p.past && p.asksDelivery() {
		return placeStep{kind: stepDelivery}
	}
	if !p.past {
		p.only, p.lost = p.lost, unplaced{}
	}
	return placeStep{kind: stepEnd}
}

// label is what the scan's position line names as having placed the baseline: by, and where
// nothing placed it, none where the scan passed messages unplaced, and otherwise the stream end,
// which the read's position then stands at.
func (p *placer) label() string {
	switch {
	case p.by != "":
		return p.by
	case p.lost.count > 0 || p.only.count > 0 || p.unordered.count > 0:
		return placedNone
	default:
		return placedStreamEnd
	}
}

// snapshotRun reports whether the read's snapshot is of another run of the cursor's store: one the
// cursor's run does not share (cursor.sharesRun), a snapshot or a cursor that names no run counting
// as of any, since such a snapshot continues the cursor's baseline.
func (p *placer) snapshotRun() bool {
	return p.read != nil && p.current.holdsStore(*p.read.stateID) && !p.current.sharesRun(p.read)
}

// snapshotBelow reports whether the read's snapshot is of the cursor's store below the cursor's
// sequence: the store's sequence went back.
func (p *placer) snapshotBelow() bool {
	return p.read != nil && p.current.holdsStore(*p.read.stateID) && *p.read.stateSeq < *p.current.lastSeq
}

// beforeSnapshot reports whether the message at place at, stream sequence sequence, of another run
// of the snapshot's store above the snapshot's sequence, was stored before the snapshot was taken,
// a restore between them: a retained message of the snapshot's run at or below its sequence comes
// after it, or it was stored at or below the stream end read before the request (wholeRead.floor),
// which the daemon answered after.
func (p *placer) beforeSnapshot(at int, sequence int64) bool {
	return at < p.scan.snapshot || p.floor != nil && sequence <= *p.floor
}

// unorderable reports whether nothing orders a message of another run of the snapshot's store above
// the snapshot's sequence against the snapshot: the store's sequence went back, before the
// snapshot or after it, and neither the floor nor a retained message of the snapshot's run at or
// below its sequence shows on which side of the snapshot the message was stored. Left to its
// delivery, it would be lost, or recorded after the snapshot though it came before it; a later
// read, which reads a floor of its own, orders it.
func (p *placer) unorderable() bool {
	_, steps := p.scan.down[*p.read.stateID]
	return p.floor == nil && p.scan.snapshot < 0 && (p.snapshotBelow() || steps)
}

// namePlacement logs, for project's scan, what placed the cursor's baseline (positionLine), once,
// and each stream range of the unplaced messages p holds (unplacedLine), with attributes, which it
// then lets go. A scan calls it right after a commit that moved the cursor's stream position, past
// which no later scan meets those messages, a message the database refused for good among them
// (skipRefused), and a read's replay at its end, so a commit that failed, or a held part, which
// moves no position, names nothing, and the scan that next meets them names them.
func (in *Intake) namePlacement(project, scan string, p *placer, attributes ...any) {
	if !p.logged {
		in.logPlaced(project, scan, p.label(), attributes...)
		p.logged = true
	}
	in.warnUnplaced(project, unplacedBefore, p.before)
	in.warnUnplaced(project, unplacedOnly, p.only)
	in.warnUnplaced(project, unplacedRestore, p.unordered)
	p.before, p.only, p.unordered = unplaced{}, unplaced{}, unplaced{}
}

// scanPayloadBudget is the most bytes of message payloads a scan holds while it reads the stream
// (Intake.survey, Intake.scanBudget), so that it records the messages it places without reading
// them again; a message read past it keeps its head alone, and is read again where the scan
// records it (Intake.full).
const scanPayloadBudget = 64 << 20

// retainedMessage is one of a project's messages a scan read back from the stream (readBack): its
// stored copy, its size, and, where it is a state message (state), the message decoded and whether
// it is a boot at the cursor's next sequence (stateMessage.bootsNext). A snapshot answer's part, or
// a message that does not decode, is one too, with state false. Past the scan's payload budget, and
// for every message that is no state message, its payload and events are let go.
type retainedMessage struct {
	stored    storedMessage
	bytes     int
	message   stateMessage
	state     bool
	bootsNext bool
}

// readBack is stored, a message a scan read back for project's cursor current; of is false for
// another project's message.
func readBack(stored storedMessage, project string, current cursor) (m retainedMessage, of bool) {
	m = retainedMessage{stored: stored, bytes: len(stored.Data)}
	envelope, ofProject, snapshot := payloadHead(stored.Data)
	if ofProject != project {
		return m, false
	}
	if !snapshot {
		if message, err := decodeStateMessage(envelope, stored.Data); err == nil {
			m.message, m.state, m.bootsNext = message, true, message.bootsNext(current)
		}
	}
	return m, true
}

// retained is what a scan of the stream for a cursor read back before it places anything: the
// project's messages in stream order, how many messages of other projects it read (others), and the
// places in that order of what orders a cursor with no stream position against them, each the
// index of a message, -1 for none. anchor is the last message of the cursor's run at or below its
// sequence: it is the baseline or before it, and so is every message stored before it, so nothing
// before it places the baseline (placedCursorRun). own is the last at exactly its sequence: the
// baseline itself, which also orders the late messages stored after it after the baseline. snapshot
// is the last message of the read's snapshot's run at or below the snapshot's sequence, -1 for a
// fill (placer.beforeSnapshot). down is, for each store, the last message whose sequence is below the
// message of the store before it: the store's sequence went back there, so a message of another run
// of the store stored before it may be from before a restore that came before the baseline
// (placedStoreSequence). seqs is each store's last sequence so far.
type retained struct {
	messages              []retainedMessage
	others                int
	anchor, own, snapshot int
	down                  map[string]int
	seqs                  map[string]int64
}

// newRetained is a scan that has read back nothing yet.
func newRetained() retained {
	return retained{anchor: -1, own: -1, snapshot: -1, down: map[string]int{}, seqs: map[string]int64{}}
}

// add appends m, the next of the project's messages a scan for current and read (nil for a fill)
// read back, and moves the places that order a cursor with no stream position against it.
func (r *retained) add(m retainedMessage, current cursor, read *wholeRead) {
	at := len(r.messages)
	r.messages = append(r.messages, m)
	if !m.state {
		return
	}
	message := m.message
	if current.ofRun(message) && message.Seq <= *current.lastSeq {
		r.anchor = at
		if current.owns(message) {
			r.own = at
		}
	}
	if read != nil && read.ofSnapshotRun(message) && message.Seq <= *read.stateSeq {
		r.snapshot = at
	}
	if before, met := r.seqs[message.StateID]; met && message.Seq < before {
		r.down[message.StateID] = at
	}
	r.seqs[message.StateID] = message.Seq
}

// stepsDownAfter reports whether store's sequence steps down after the message at place at of the
// scan: that message is from before the restore the step down shows.
func (r retained) stepsDownAfter(at int, store string) bool {
	down, ok := r.down[store]
	return ok && at < down
}

// survey reads back the messages the notification stream holds on subject from stream sequence
// from through through, for project's cursor current, which holds a store and a sequence, and for
// read's replay, nil for a fill: each of project's messages, and where the facts that place a cursor
// with no stream position stand among them (retained). It tells NATS that msg, the delivery the scan
// is made for, nil for none, is still in hand every applyLastRetry. A stream failure returns its
// error, which the caller retries while it keeps its message: it never shows that a message is
// absent.
func (in *Intake) survey(ctx context.Context, msg *natsgo.Msg, project, subject string, from, through uint64, current cursor,
	read *wholeRead) (retained, error) {
	scan := newRetained()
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
			return retained{}, in.streamReadFailed(ctx, err, project, subject, "read retained state messages", "seq", next)
		}
		if stored.Sequence > through {
			break
		}
		next = stored.Sequence + 1
		m, of := readBack(stored, project, current)
		if !of {
			scan.others++
			continue
		}
		if !m.state {
			// Both scans pass it unread, so it holds nothing of the budget.
			m.stored.Data = nil
		} else if kept += m.bytes; kept > in.scanBudget {
			m.stored.Data, m.message.RawEvents, m.message.Events = nil, nil, nil
		}
		scan.add(m, current, read)
	}
	return scan, nil
}

// full is m with its payload and its events, read again from the stream where the scan let them go
// (Intake.scanBudget): ok is false where the stream no longer holds it.
func (in *Intake) full(ctx context.Context, project string, m retainedMessage) (retainedMessage, bool, error) {
	if m.stored.Data != nil {
		return m, true, nil
	}
	stored, err := in.stored.NextStoredMessage(ctx, m.stored.Subject, m.stored.Sequence)
	if errors.Is(err, natsgo.ErrMsgNotFound) {
		return m, false, nil
	}
	if err != nil {
		return m, false, in.streamReadFailed(ctx, err, project, m.stored.Subject, "read a retained state message again", "seq", m.stored.Sequence)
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

// streamReadFailed is the error a stream read of project's messages on subject that failed with err
// answers: ctx's own where the handling ended, and otherwise err with what was read (read), logged at
// WARN (fillReadFailedLine) with attributes. Its caller returns it, and is tried again while its
// message is kept: a failed read never shows that a message is absent.
func (in *Intake) streamReadFailed(ctx context.Context, err error, project, subject, read string, attributes ...any) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	in.logger().Warn(fillReadFailedLine, append(append([]any{"project", project, "subject", subject}, attributes...), "error", err)...)
	return fmt.Errorf("%s of %s: %w", read, project, err)
}

// storeOrder judges, in stream order, the messages of a cursor's store that a scan of a cursor with
// no stream position meets (placer.step). A message at or below the cursor's sequence, of another
// run, is late: the daemon's lane publishes a store's rows in sequence order, so absent a restore it
// is a late publish of a row the baseline already holds. A message of the store before it, at or
// above its sequence, shows the store's sequence went back after the baseline where it was stored
// above the read's floor (highAbove), or below the floor after the store's old history (highBelow),
// which ends at its last message above the cursor's sequence or its last step down, since a restore
// before the read is in the read's snapshot. With no floor, as for a fill or a failed floor read,
// every message is below it. restore is set once Dispatch sees a restore it cannot place: a step
// down among the messages judged, or a snapshot of the store below the cursor's sequence.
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
	// baseline: the snapshot covers it and unplacedLine names it, unless the cursor's own message,
	// stored before it, orders it after the baseline (retained.own).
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
