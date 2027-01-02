package legion

import "fmt"

type replayState struct {
	storeID string
	run     string
	seq     int64
}

func (s replayState) matches(message stateMessage) bool {
	return s.storeID == message.StateID && s.run == message.Run
}

func replayStateOf(message stateMessage) replayState {
	return replayState{storeID: message.StateID, run: message.Run, seq: message.Seq}
}

type replayCounter struct {
	StoreID  string `json:"storeId"`
	Run      string `json:"run"`
	StateSeq int64  `json:"stateSeq"`
}

func (s replayState) counter() replayCounter {
	return replayCounter{StoreID: s.storeID, Run: s.run, StateSeq: s.seq}
}

func (c replayCounter) state() replayState {
	return replayState{storeID: c.StoreID, run: c.Run, seq: c.StateSeq}
}

type replayResume struct {
	Baseline replayCounter   `json:"baseline"`
	Counters []replayCounter `json:"counters"`
}

type replayCursor struct {
	replayState
	streamSeq    uint64
	positioned   bool
	legacyPrefix func() (uint64, error)
	counters     []replayCounter
}

func (c replayCursor) hasPosition() bool {
	return c.positioned || c.streamSeq != 0
}

type replayMessage struct {
	streamSeq uint64
	message   stateMessage
	bytes     int
}

type replayScan func(after uint64, visit func(replayMessage) error) error

type replayTransaction struct {
	messages []replayMessage
	afterSeq int64
}

type replayRange struct {
	from, through uint64
}

type replaySink struct {
	apply func(replayTransaction) error
	leave func(replayMessage) error
	warn  func(replayRange) error
}

type replayResult struct {
	streamSeq     uint64
	leftFrom      uint64
	deferSnapshot bool
	by            string
}

type replayAnchors struct {
	exact, lower     uint64
	snapshotExact    uint64
	snapshotLower    uint64
	snapshotNewer    uint64
	firstSnapshotRun bool
	sawBaselineRun   bool
}

func findReplayAnchors(current replayCursor, floor *uint64, snapshot replayState, scan replayScan) (replayAnchors, error) {
	var anchors replayAnchors
	needsBaseline := !current.hasPosition() && current.run != ""
	first, past := true, false
	var snapshotSeq int64
	err := scanReplay(scan, current.streamSeq, func(item replayMessage) error {
		message := item.message
		if needsBaseline {
			if first {
				anchors.firstSnapshotRun = current.storeID == snapshot.storeID &&
					snapshot.run != "" && snapshot.run != current.run && snapshot.matches(message)
				first = false
			}
			if current.matches(message) && message.FirstSeq <= current.seq {
				anchors.sawBaselineRun = true
				if message.Seq >= current.seq && anchors.exact == 0 {
					anchors.exact = item.streamSeq
				}
				if !past && anchors.exact == 0 && message.Seq < current.seq {
					anchors.lower = item.streamSeq
				}
			}
		}
		if snapshot.run != "" && snapshot.matches(message) && anchors.snapshotExact == 0 && anchors.snapshotNewer == 0 {
			switch {
			case message.FirstSeq > snapshot.seq:
				anchors.snapshotNewer = item.streamSeq
			case message.Seq >= snapshot.seq:
				anchors.snapshotExact = item.streamSeq
			case message.Seq > snapshotSeq:
				anchors.snapshotLower = item.streamSeq
				snapshotSeq = message.Seq
			}
		}
		past = past || anchors.firstSnapshotRun ||
			message.StateID == current.storeID && message.Seq > current.seq ||
			message.StateID == snapshot.storeID && !current.matches(message) && floor != nil && item.streamSeq > *floor
		return nil
	})
	return anchors, err
}

func scanReplay(scan replayScan, after uint64, visit func(replayMessage) error) error {
	last := after
	return scan(after, func(item replayMessage) error {
		switch {
		case item.streamSeq < last:
			return fmt.Errorf("retained state scan returned sequence %d after %d", item.streamSeq, last)
		case item.streamSeq == last:
			return nil
		default:
			last = item.streamSeq
			return visit(item)
		}
	})
}

type replayDisposition uint8

const (
	replaySkip replayDisposition = iota
	replayApply
	replayUnplaced
	replayLeave
)

type replayPlacement struct {
	current, snapshot replayState
	floor             *uint64
	anchors           replayAnchors
	deliveryFrom      uint64
	lastStoreSeq      int64
	sawStoreReset     bool
	past, pastStore   bool
	by                string
	snapshotCovered   bool
}

func (p *replayPlacement) place(by string, pastStore bool) replayDisposition {
	p.past = true
	p.pastStore = p.pastStore || pastStore
	if p.by == "" {
		p.by = by
	}
	return replayApply
}

func (p *replayPlacement) disposition(item replayMessage) replayDisposition {
	message := item.message
	inCursorStore := message.StateID == p.current.storeID
	if inCursorStore {
		p.sawStoreReset = p.sawStoreReset || message.Seq < p.lastStoreSeq
		p.lastStoreSeq = message.Seq
	}
	ofCursor := p.current.matches(message)
	if p.anchors.exact != 0 && item.streamSeq < p.anchors.exact {
		return replaySkip
	}
	if item.streamSeq == p.anchors.exact {
		p.place("cursor-run", true)
	}
	if item.streamSeq < p.anchors.lower {
		return replaySkip
	}
	if p.by == "" && item.streamSeq == p.anchors.lower {
		p.by = "cursor-run"
	}
	if p.deliveryFrom != 0 && item.streamSeq >= p.deliveryFrom {
		p.place("delivery", true)
	}
	aboveFloor := p.floor != nil && item.streamSeq > *p.floor
	if inCursorStore {
		switch {
		case ofCursor && message.Seq <= p.current.seq:
			return replaySkip
		case p.pastStore:
			return replayApply
		case aboveFloor && message.StateID == p.snapshot.storeID:
			return p.place("stream-end", true)
		case ofCursor:
			return p.place("cursor-run", true)
		case message.Seq > p.current.seq:
			return p.place("store-sequence", true)
		case p.anchors.firstSnapshotRun && p.snapshot.matches(message):
			return p.place("snapshot-run", true)
		case !p.sawStoreReset && p.current.storeID == p.snapshot.storeID &&
			p.current.run != "" && p.current.run == p.snapshot.run && p.snapshot.seq >= p.current.seq:
			return replaySkip
		default:
			return replayUnplaced
		}
	}
	switch {
	case p.past:
		return replayApply
	case aboveFloor:
		return p.place("stream-end", false)
	default:
		return replayUnplaced
	}
}

func (p replayPlacement) leaveForDelivery(item replayMessage, decision replayDisposition, transactionFrom uint64) bool {
	message := item.message
	if message.StateID == p.snapshot.storeID && (p.snapshot.run == "" || p.snapshot.matches(message)) {
		return message.Seq > p.snapshot.seq
	}
	switch {
	case p.snapshotCovered:
		return true
	case p.anchors.snapshotExact != 0:
		return item.streamSeq > p.anchors.snapshotExact
	case message.StateID != p.snapshot.storeID:
		return decision == replayApply && (p.floor == nil || item.streamSeq > *p.floor) &&
			item.streamSeq > p.anchors.snapshotLower
	case p.anchors.snapshotNewer != 0 && item.streamSeq >= p.anchors.snapshotNewer:
		return true
	case p.anchors.snapshotLower != 0 && !p.current.matches(message):
		return item.streamSeq > p.anchors.snapshotLower
	default:
		return p.anchors.snapshotLower == 0 && p.anchors.snapshotNewer == 0 &&
			!p.current.matches(message) && p.floor != nil && transactionFrom > *p.floor
	}
}

type replayRun struct {
	storeID string
	run     string
}

type replayProgress map[replayRun]int64

func (p replayProgress) after(message stateMessage) int64 {
	return p[replayRun{storeID: message.StateID, run: message.Run}]
}

func (p replayProgress) record(state replayState) {
	run := replayRun{storeID: state.storeID, run: state.run}
	p[run] = max(p[run], state.seq)
}

type replayWriter struct {
	placement replayPlacement
	progress  replayProgress
	sink      replaySink
	result    replayResult
	pending   []replayMessage
	warning   replayRange
	warned    bool
}

func (w *replayWriter) visit(item replayMessage) error {
	message := item.message
	decision := w.placement.disposition(item)
	continues := false
	transactionFrom := item.streamSeq
	if n := len(w.pending); n > 0 {
		prev := w.pending[n-1].message
		sameRun := prev.StateID == message.StateID && prev.Run == message.Run
		if sameRun && message.Seq <= prev.Seq {
			return nil
		}
		continues = sameRun && message.FirstSeq-1 == prev.Seq
		if continues {
			transactionFrom = w.pending[0].streamSeq
		}
	}
	switch {
	case message.Seq <= w.progress.after(message):
		decision = replaySkip
	case decision != replaySkip && w.placement.leaveForDelivery(item, decision, transactionFrom):
		decision = replayLeave
	}
	if len(w.pending) > 0 {
		switch {
		case continues && decision == replayApply:
		case continues && decision == replayLeave:
			if err := w.leavePending(); err != nil {
				return err
			}
		default:
			if err := w.writePending(); err != nil {
				return err
			}
		}
	}
	if decision != replayUnplaced || (w.warning.through != 0 && w.warning.through != item.streamSeq-1) {
		if err := w.flushWarning(); err != nil {
			return err
		}
	}
	if w.result.leftFrom != 0 {
		w.result.deferSnapshot = w.result.deferSnapshot || decision == replayApply
		if decision != replaySkip {
			return w.leave(item)
		}
		return nil
	}
	switch decision {
	case replayLeave:
		return w.leave(item)
	case replayApply:
		w.pending = append(w.pending, item)
		if !message.More {
			return w.writePending()
		}
	case replayUnplaced:
		if w.warning.from == 0 {
			w.warning.from = item.streamSeq
		}
		w.warning.through = item.streamSeq
		w.result.streamSeq = item.streamSeq
	case replaySkip:
		w.result.streamSeq = item.streamSeq
	}
	return nil
}

func (w *replayWriter) flushWarning() error {
	if w.warning.from == 0 {
		return nil
	}
	if w.sink.warn != nil {
		if err := w.sink.warn(w.warning); err != nil {
			return err
		}
	}
	w.warning = replayRange{}
	w.warned = true
	return nil
}

func (w *replayWriter) writePending() error {
	if len(w.pending) == 0 {
		return nil
	}
	first, last := w.pending[0], w.pending[len(w.pending)-1]
	tx := replayTransaction{messages: w.pending, afterSeq: w.progress.after(first.message)}
	if err := w.sink.apply(tx); err != nil {
		return err
	}
	w.progress.record(replayStateOf(last.message))
	w.result.streamSeq = last.streamSeq
	clear(w.pending)
	w.pending = w.pending[:0]
	return nil
}

func (w *replayWriter) leave(item replayMessage) error {
	if w.result.leftFrom == 0 {
		w.result.leftFrom = item.streamSeq
	}
	if w.sink.leave != nil {
		return w.sink.leave(item)
	}
	return nil
}

func (w *replayWriter) leavePending() error {
	for _, item := range w.pending {
		if err := w.leave(item); err != nil {
			return err
		}
	}
	clear(w.pending)
	w.pending = w.pending[:0]
	return nil
}

func orderReplay(current replayCursor, floor *uint64, snapshot replayState, scan replayScan, sink replaySink) (replayResult, error) {
	anchors, err := findReplayAnchors(current, floor, snapshot, scan)
	if err != nil {
		return replayResult{}, err
	}
	hasPosition := current.hasPosition()
	progress := make(replayProgress, len(current.counters)+1)
	progress.record(current.replayState)
	for _, counter := range current.counters {
		progress.record(counter.state())
	}
	placement := replayPlacement{
		current: current.replayState, snapshot: snapshot, floor: floor, anchors: anchors,
		snapshotCovered: hasPosition && progress[replayRun{storeID: snapshot.storeID, run: snapshot.run}] >= snapshot.seq,
	}
	switch {
	case hasPosition:
		placement.place("position", true)
	case current.storeID == "":
		placement.place("first-discovery", false)
	case current.legacyPrefix != nil && !anchors.sawBaselineRun:
		placement.deliveryFrom, err = current.legacyPrefix()
		if err != nil {
			return replayResult{}, err
		}
	}
	writer := replayWriter{
		placement: placement,
		progress:  progress,
		sink:      sink, result: replayResult{streamSeq: current.streamSeq},
	}
	if err := scanReplay(scan, current.streamSeq, writer.visit); err != nil {
		return replayResult{}, err
	}
	if err := writer.writePending(); err != nil {
		return replayResult{}, err
	}
	if err := writer.flushWarning(); err != nil {
		return replayResult{}, err
	}
	result := writer.result
	if floor != nil {
		through := *floor
		if result.leftFrom != 0 {
			through = min(through, result.leftFrom-1)
		}
		result.streamSeq = max(result.streamSeq, through)
	}
	result.by = writer.placement.by
	if result.by == "" {
		result.by = "stream-end"
		if writer.warned {
			result.by = "none"
		}
	}
	return result, nil
}
