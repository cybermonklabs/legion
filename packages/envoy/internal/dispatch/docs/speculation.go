package docs

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// Each live operation runs inside crdt.Doc.Speculate on the document the write reads:
// the room's own document for a warm write, or the private stored document for a cold one
// (coldFork). It authors under the write's client with earlier updates as priors.
// The speculation restores the document byte for byte however the operation ends.
// Only the answered update and owned values survive; no pointer into room state escapes.
//
// Why the priors. Speculate applies each prior before it calls the change, so the change sees the
// write's earlier operations, which the room does not hold yet: a second operation of one
// transaction edits what the first left. They are applied with no format cleanup and with
// whatever the document held parked left parked (crdt.WithoutFormatCleanup,
// crdt.WithoutPendingRetry), matching a local operation's apply. Replay must neither add
// formatting nor drain work that the local operation left parked (render_formatting_test.go).
//
// Once a read or operation has used the read point, later room commits cannot enter the write's
// state: they may change its fragment or drain parked work. Such a write uses writeStoredState,
// the read point plus its own updates. Before anything has used the point, a first operation takes
// the room's present state instead, under the speculation's lock: a conditional edit's
// precondition is judged there, so no commit lands between the state it judges and its operation.

// maxClientDraws is how many clients one operation draws before it gives up: a client the
// document already holds is no author for a speculation, since its items would collide with the
// ones the document holds, and a draw collides only by chance (crdt.NewClientID).
const maxClientDraws = 3

// errClientCollided ends a speculation whose client the document it speculates on already holds,
// before that speculation writes anything. It never leaves speculateOperation: the operation
// draws another client and speculates again (maxClientDraws).
var errClientCollided = errors.New("the document already holds the write's client")

// errMovedPastReadPoint ends a speculation on the room's own document when the room has committed
// past the write's read point by the time the speculation holds the document's write lock. The
// check that chose the room (operationDocument, committedSince) and the speculation take that lock
// one after the other, never together, so a browser's commit can land between them, and a
// speculation run then reads a document holding a commit the write's state lacks: a rendering or
// a token taken from it describes no state the write stores. The speculation ends before the
// change runs, so nothing of it is kept. It never leaves speculateWrite, which chooses the
// document again: the write's stored state, where a commit landed before the check would have
// sent the operation. It is ErrServiceUnavailable all the same, so it could never answer a 500.
var errMovedPastReadPoint = fmt.Errorf("%w: the room committed past the write's read point before the write's speculation", ErrServiceUnavailable)

// speculationDocument is the document write's operations stand on before this operation's own
// decision: the write's stored state once it has one, the private document a cold write decoded
// from the store (coldFork), and otherwise the room resident for the document, which is the one
// a warm write speculates on while the room stands where its read point found it.
//
// A room that was replaced while the write was open - one that failed and reloaded, one that
// retired - holds none of the state the write was made on, and nor does a room that committed
// past the write's read point. A room that is gone holds nothing at all, which this answers
// with errForkReleased. In each case operationDocument, the one caller that decides, puts the
// write's stored state in its place, or releases the operation.
func (s *Service) speculationDocument(write *liveWrite) (*crdt.Doc, error) {
	if write.storedState != nil {
		return write.storedState, nil
	}
	if write.cold {
		if write.private == nil {
			return nil, errForkReleased
		}
		return write.private, nil
	}
	live := s.residentRoomAt(write.artifactID, write.deletes)
	if live == nil {
		return nil, errForkReleased
	}
	return live, nil
}

// releasedSinceReadPoint is errForkReleased where the state write's operations stand on is in no
// document the room holds any more - the room has committed since write's read point, or the
// room that stood behind that read point was replaced or is gone - and the write has no stored
// state to run on; and nil where the room still stands where the write read it. A cold write
// speculates on its own document, which no room commits into, and a write that has not read the
// document yet stands behind no room at all.
//
// It is where an operation learns that the room is no longer the write's state:
// operationDocument then builds the read point plus the write's own updates from the store,
// or releases the operation if that state is unreachable.
func (s *Service) releasedSinceReadPoint(write *liveWrite, doc *crdt.Doc) error {
	if write.cold || !write.opened || write.storedState != nil {
		return nil
	}
	if s.committedSince(write.artifactID, doc, write.point) {
		return errForkReleased
	}
	return nil
}

// readPointRoom is the rendering state whose commit position a speculation of write on doc checks:
// doc's own, where doc is the room's document a warm write stands on - one that has read the room
// and holds no stored state, the write releasedSinceReadPoint asks about. The room's commit note
// moves that position under the document's write lock, which the speculation holds while it reads
// it (speculateOperation). room is nil for every other write: neither a cold write's document nor
// a stored state takes a commit of the room. moved is committedSince's answer where it needs no
// lock: doc is another room instance's document, or one no load listed a rendering state for.
func (s *Service) readPointRoom(write *liveWrite, doc *crdt.Doc) (room *roomRendering, moved bool) {
	if write.cold || !write.opened || write.storedState != nil {
		return nil, false
	}
	if write.point.cursor == nil || write.point.cursor != s.cursorOf(doc) {
		return nil, true
	}
	room = s.renderingOf(doc)
	return room, room == nil
}

// operationDocument is the document a read joined to the write's transaction runs on: the room's
// own document while no commit at all has landed since the write's read point, and the write's
// stored state otherwise (writeStateAt). The read takes the write's state at its read point, so
// the write keeps that point from here on (liveWrite.pointRead).
func (s *Service) operationDocument(ctx context.Context, write *liveWrite) (*crdt.Doc, error) {
	write.pointRead = true
	return s.writeStateAt(ctx, write)
}

// changeDocument leaves an unread first operation on the room even if a peer committed since
// openWrite. Its speculation takes the current point under the document's write lock, so no
// second peer commit can enter between that point and the operation's reads.
func (s *Service) changeDocument(ctx context.Context, write *liveWrite) (*crdt.Doc, error) {
	if write.mayRetakeReadPoint() {
		if live, err := s.speculationDocument(write); err == nil && write.point.cursor != nil && write.point.cursor == s.cursorOf(live) {
			return live, nil
		}
	}
	return s.writeStateAt(ctx, write)
}

// writeStateAt is the document the write's state stands in: the room's own document while no
// commit at all has landed since the write's read point, and the write's stored state otherwise.
// Once an operation has taken the stored state every later one takes it too: the write's state is
// there and nowhere else. A cold write stands on its private document, which no room commits into,
// until an abandon sends it to its stored state too.
//
// A room that has committed since the read point, one that replaced the instance the write read,
// and one that is gone - a failed room's eviction, whose reload waits on the document's advisory
// lock the write holds - each leave the write's state in no document: it is built from the store
// instead, the read point with the write's own updates, which its appends still follow
// (writeStoredState). An unread first operation may instead take the room's current point
// inside its speculation (changeDocument, retakeReadPoint).
//
// A write whose operation abandoned after appending is released whenever a warm room has
// committed since its read point, regardless of which blocks changed. Otherwise it uses its
// stored state, replaying updates before the abandon with pending retry under the client
// that replay takes (applyWriteUpdates).
//
// A write with no room registration, or with an incomplete registration after a failed commit
// note, is released because nothing says what concurrent commits touched.
// A write with no read point and no room, or a cold write whose private document is gone, is
// also released (speculationDocument).
func (s *Service) writeStateAt(ctx context.Context, write *liveWrite) (*crdt.Doc, error) {
	if write.storedState != nil {
		return write.storedState, nil
	}
	live, gone := s.speculationDocument(write)
	stands := gone == nil && s.releasedSinceReadPoint(write, live) == nil
	if write.replayed > 0 {
		if !stands {
			return nil, s.releaseLiveOperation(write, releaseAfterAbandon)
		}
		write.storedStateCause = storedStateAbandoned
		return s.writeStoredState(ctx, write)
	}
	if stands {
		return live, nil
	}
	if write.cold || !write.opened {
		// A cold write whose private document is gone, and a write that has taken no read point
		// and finds no room: neither has a state of its own to build from.
		return nil, gone
	}
	held := write.registration
	if held == nil {
		return nil, s.releaseLiveOperation(write, releaseNoRegistration)
	}
	counts := held.kindTheRest()
	if !counts.readPoint {
		return nil, s.releaseLiveOperation(write, releaseNoRegistration)
	}
	if counts.unknown {
		return nil, s.releaseLiveOperation(write, releaseUnknownCommit)
	}
	s.liveWrites.countStoredStatePath(counts)
	var causes []string
	if counts.parked > 0 {
		causes = append(causes, storedStateParked)
	}
	if counts.fragment > 0 {
		causes = append(causes, storedStateChangedFragment)
	}
	if counts.margin > 0 {
		causes = append(causes, storedStateMarginOnly)
	}
	write.storedStateCause = strings.Join(causes, ",")
	if write.storedStateCause == "" {
		write.storedStateCause = storedStateRoomReplaced
		if gone != nil {
			write.storedStateCause = storedStateRoomGone
		}
	}
	doc, err := s.writeStoredState(ctx, write)
	if err != nil {
		return nil, err
	}
	s.log().Info("dispatch: a live write runs on its stored state",
		"room", write.artifactID, "commits", counts.commits,
		"parked", counts.parked, "changed_fragment", counts.fragment, "margin_only", counts.margin)
	return doc, nil
}

// A successful or refused read fixes the point even when it appends nothing, and a replacement with
// a content precondition (ReplaceText, liveWrite.conditional) keeps the point it took.
func (w *liveWrite) mayRetakeReadPoint() bool {
	return !w.cold && w.opened && w.storedState == nil && w.replayed == 0 && !w.rebuilt &&
		len(w.updates) == 0 && !w.pointRead && !w.conditional
}

// forkReadInSpeculation says the seam that lands a commit just after write's read point
// (afterForkRead) runs inside write's first speculation: an agent edit with a content precondition
// (ApplyOps, liveWrite.conditionalEdit) that nothing has read takes its point there, so the commit
// waits for the operation, as one after the base's fork never reaches it. Every other write runs
// the seam before its operation (writeDocument).
func (w *liveWrite) forkReadInSpeculation() bool {
	return w.conditionalEdit && w.mayRetakeReadPoint()
}

// retakeReadPoint runs under the room document's write lock before the first operation reads
// anything. Registration and the rendering must move with the point; its log is drained after
// the speculation releases the lock, before any append can flush through the new point.
func (s *Service) retakeReadPoint(write *liveWrite, room *roomRendering) {
	write.point.seq = room.seq
	write.forkSeq = write.state.creditSeq.Load()
	write.forkRead = forkReadMark{roomPoint: write.point}
	write.pointRendering = room.heldRendering()
	write.parked, write.pointInside = nil, false
	room.registerLiveWrite(write.registration, write.point.seq)
	s.liveWrites.readPointsRetaken.Add(1)
}

// The causes that send a live write to its stored state (writeStateAt), which its log line
// reports as stored_state_cause: an operation after an abandoned one, and otherwise each kind of
// commit the room made since the read point, joined by commas, or, where it made none of those,
// a room replaced since the read point or gone.
const (
	storedStateAbandoned       = "an abandoned operation"
	storedStateParked          = "parked"
	storedStateChangedFragment = "changed fragment"
	storedStateMarginOnly      = "margin only"
	storedStateRoomReplaced    = "room replaced"
	storedStateRoomGone        = "room gone"
)

// blockWorkWriteState tags the decode of the write's stored state, which the recorder holds in
// `loaded`.
const blockWorkWriteState = "write's stored state"

// writeStoredState is the write's stored state, built once and kept for its later operations: the
// read point's state with the write's own updates, applied in this order: the committed rows
// through the durable head the write read under
// the document's advisory lock, which it holds from its read to its commit so no other append
// commits meanwhile; the room's updates through the read point that those rows lack, from this
// transaction's own flush where it has flushed and from the room's queue where it has not
// (readPointRoomUpdates); the work the room held parked at the read point, encoded inside the
// write's first speculation (liveWrite.parked); and the write's own updates, split at its last
// abandon rebuild (applyWriteUpdates).
//
// The decode is counted (the recorder's `loaded`, tagged blockWorkWriteState). The write's author
// becomes the client the rebuilt document takes: a document whose clock a non-local apply
// advanced gets a client of its own.
func (s *Service) writeStoredState(ctx context.Context, write *liveWrite) (*crdt.Doc, error) {
	loaded, err := s.persistence.Load(ctx, write.artifactID)
	if err != nil {
		if errors.Is(err, ErrDocumentUnloadable) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return nil, err
		}
		return nil, fmt.Errorf("%w: read the document's rows for a live write's stored state: %w", ErrServiceUnavailable, err)
	}
	write.blockWork().loadedState(blockWorkWriteState)
	doc, err := buildFork(write.clientID, loaded.Update)
	loaded.Update = nil
	if err != nil {
		return nil, fmt.Errorf("%w: decode the document's rows for a live write's stored state: %w", ErrDocumentUnloadable, err)
	}
	apply := func(what string, update []byte) error {
		if len(update) == 0 {
			return nil
		}
		if err := crdt.ApplyUpdateV1(doc, update, nil); err != nil {
			return fmt.Errorf("%w: apply %s to a live write's stored state: %w", ErrServiceUnavailable, what, err)
		}
		return nil
	}
	for _, update := range s.readPointRoomUpdates(write) {
		if err := apply("the room's updates through the read point", update); err != nil {
			return nil, err
		}
	}
	if err := apply("the read point's parked work", write.parked); err != nil {
		return nil, err
	}
	if err := applyWriteUpdates(doc, write.updates, write.replayed); err != nil {
		return nil, fmt.Errorf("%w: rebuild a live write's stored state: %w", ErrServiceUnavailable, err)
	}
	write.clientID = doc.ClientID()
	write.storedState = doc
	return doc, nil
}

// readPointRoomUpdates are the room's own updates through write's read point that the committed
// rows the stored state was decoded from do not hold, in commit order. An operation of the write
// that recorded an update ran its transaction's flushThrough for the read point first
// (recordLiveOperation), so those updates are the classes that flush stored, which this
// transaction has not committed; a write that has recorded none ran no flush - its first
// operation changed nothing and returned before it (applyLiveOperation's ErrNoChanges) - and
// they are the room instance's queued classes at or below the read point that no writer has
// stored. The queue is read under the room's own record lock and nothing is applied inside it;
// the write holds the document's advisory lock from its read, so no append stores those classes
// meanwhile.
func (s *Service) readPointRoomUpdates(write *liveWrite) [][]byte {
	if len(write.updates) > 0 || write.flushed != nil {
		if write.flushed == nil {
			return nil
		}
		updates := make([][]byte, 0, len(write.flushed.classes))
		for _, class := range write.flushed.classes {
			updates = append(updates, class.update)
		}
		return updates
	}
	if write.point.cursor == nil {
		return nil
	}
	state := s.lockExistingState(write.artifactID)
	if state == nil {
		return nil
	}
	defer s.unlockState(write.artifactID, state)
	var updates [][]byte
	for _, class := range state.updateClasses {
		if class.cursor != write.point.cursor || !class.durable || class.seq > write.point.seq || class.stored.Load() {
			continue
		}
		updates = append(updates, class.update)
	}
	return updates
}

// applyWriteUpdates applies a write's updates to doc in recorded order. Updates before
// replayed, the last abandon boundary, use the default apply and retry pending work. Later
// updates use crdt.WithoutPendingRetry to preserve what their local operations left.
// With no abandon replayed is 0, so every update preserves that pending work.
// writeStoredState and roomShadow.rebuilt share this replay rule.
func applyWriteUpdates(doc *crdt.Doc, updates [][]byte, replayed int) error {
	for index, update := range updates {
		if len(update) == 0 {
			continue
		}
		var err error
		if index < replayed {
			err = crdt.ApplyUpdateV1(doc, update, nil)
		} else {
			err = crdt.ApplyUpdateV1With(doc, update, nil, crdt.WithoutPendingRetry())
		}
		if err != nil {
			return fmt.Errorf("apply the write's own update %d: %w", index, err)
		}
	}
	return nil
}

// endWriteRegistration takes write's registration off the room instance that holds it, which the
// write does when it ends however it ends (finishLiveWrite).
func (s *Service) endWriteRegistration(write *liveWrite) {
	if live := s.srv.GetDoc(write.artifactID); live != nil {
		s.renderingOf(live).endLiveWrite(write.registration)
	}
}

// The causes a later operation of a live write is released for: each release is logged with its
// cause and counted apart (Service.releaseLiveOperation,
// liveWriteCounts), so a person can see how often each one costs a caller a 503.
const (
	// releaseTargetBlock: a commit of the room since the read point changed a top-level block
	// the write's version holds its own text of (refuseStoredStateConflict).
	releaseTargetBlock = "a commit of the target block"
	// releaseStructural: that commit and the write both changed the fragment's own children.
	releaseStructural = "a structural commit"
	// releaseCountedCatchUp: the conflicting commit was a catch-up of another process's
	// stored rows, which a cold write already read from the store while its room lagged
	// behind (coldFork, liveWriteRegistration.caughtUp).
	releaseCountedCatchUp = "a counted catch-up"
	// releaseAfterAbandon: an operation of the write abandoned its change and the room has
	// committed since its read point, regardless of which blocks changed (liveWrite.abandoned).
	releaseAfterAbandon = "an operation after an abandoned one"
	// releaseClientCollided: every client the operation drew was one the document it
	// speculates on already holds (maxClientDraws, speculateOperation).
	releaseClientCollided = "a client that collided three times"
	// releaseNoRegistration: no read point of the write registered on a room, so nothing says
	// what the room committed since; releaseUnknownCommit: a failed commit note left the
	// registration unable to say what one commit touched (roomRendering.forgetLiveWriteCommit).
	releaseNoRegistration = "a read point behind no room"
	releaseUnknownCommit  = "a commit the room could not read"
)

// liveWriteReleaseCauses are those causes in the order the figures report them.
var liveWriteReleaseCauses = [...]string{
	releaseTargetBlock, releaseStructural, releaseCountedCatchUp, releaseAfterAbandon,
	releaseClientCollided, releaseNoRegistration, releaseUnknownCommit,
}

// liveWriteCounts is what the later operations of live writes did: one counter for each kind of
// commit a write saw before it took its stored state, and one for each cause a later operation
// was released for.
type liveWriteCounts struct {
	// storedStateParked, storedStateChangedFragment and storedStateMarginOnly count the writes
	// that took their stored state, by the kinds of commit each had seen: one
	// that left work parked, one that changed the fragment, and one that changed only the
	// margin. A write that saw several kinds is counted under each.
	storedStateParked          atomic.Uint64
	storedStateChangedFragment atomic.Uint64
	storedStateMarginOnly      atomic.Uint64
	// readPointsRetaken counts the read points a write's first operation took again in place of
	// its stored state (retakeReadPoint).
	readPointsRetaken atomic.Uint64
	// One counter for each cause a later operation was released for
	// (liveWriteReleaseCauses): releasedTouchedBlock for a commit of a block the write's
	// version holds its own text of, releasedFragmentChildren for a structural commit beside a
	// structural operation, releasedCountedCatchUp where the commit that did either was a
	// catch-up, releasedAfterAbandon, releasedClientCollided, releasedNoRegistration and
	// releasedUnknownCommit.
	releasedTouchedBlock     atomic.Uint64
	releasedFragmentChildren atomic.Uint64
	releasedCountedCatchUp   atomic.Uint64
	releasedAfterAbandon     atomic.Uint64
	releasedClientCollided   atomic.Uint64
	releasedNoRegistration   atomic.Uint64
	releasedUnknownCommit    atomic.Uint64
}

// counter is the count of the operations released for cause, and nil for a cause no release
// names.
func (c *liveWriteCounts) counter(cause string) *atomic.Uint64 {
	switch cause {
	case releaseTargetBlock:
		return &c.releasedTouchedBlock
	case releaseStructural:
		return &c.releasedFragmentChildren
	case releaseCountedCatchUp:
		return &c.releasedCountedCatchUp
	case releaseAfterAbandon:
		return &c.releasedAfterAbandon
	case releaseClientCollided:
		return &c.releasedClientCollided
	case releaseNoRegistration:
		return &c.releasedNoRegistration
	case releaseUnknownCommit:
		return &c.releasedUnknownCommit
	}
	return nil
}

// releasesByCause is how many operations were released under each cause, every cause listed.
func (c *liveWriteCounts) releasesByCause() map[string]uint64 {
	counts := make(map[string]uint64, len(liveWriteReleaseCauses))
	for _, cause := range liveWriteReleaseCauses {
		if counter := c.counter(cause); counter != nil {
			counts[cause] = counter.Load()
		}
	}
	return counts
}

// releaseLiveOperation logs one release of a live operation with its cause and counts it, marks
// its write released, so the write's later operations, its version and its commit answer the
// release too and nothing of it commits, and answers errForkReleased, the 503 its caller retries
// on. about are the log's extra key and value pairs, the block an operation may no longer touch
// among them.
func (s *Service) releaseLiveOperation(write *liveWrite, cause string, about ...any) error {
	if counter := s.liveWrites.counter(cause); counter != nil {
		counter.Add(1)
	}
	s.log().Info("dispatch: release a live write's operation",
		append([]any{"room", write.artifactID, "cause", cause}, about...)...)
	write.released = true
	return errForkReleased
}

// countStoredStatePath counts one write taking its stored state, by each kind of commit its
// registration saw.
func (c *liveWriteCounts) countStoredStatePath(counts liveWriteCommitCounts) {
	if counts.parked > 0 {
		c.storedStateParked.Add(1)
	}
	if counts.fragment > 0 {
		c.storedStateChangedFragment.Add(1)
	}
	if counts.margin > 0 {
		c.storedStateMarginOnly.Add(1)
	}
}

// refuseStoredStateConflict releases an operation of a write that no longer runs on the room's
// own document - one on the write's stored state, and a cold write's on its private document -
// where a commit of the room since the read point changed a top-level block the write's own
// version holds its own text of, or changed the fragment's own children where the write changed
// them too (errForkReleased). touched describes this operation's blocks and is weighed with
// liveWrite.touched, which records earlier operations. The version renders all of those blocks
// from the write's state, so publishing over a concurrent change would otherwise overwrite it.
//
// A block is named by its block id, and a block that had no block id by the Yjs item of its
// top-level element, which the room and the write both hold, whatever ids either side then gave
// it. A write whose touched block had no id and no readable item conflicts with every such block
// a commit touched.
//
// An operation still running on the room needs no such check.
func (s *Service) refuseStoredStateConflict(write *liveWrite, touched operationTouch) error {
	if write.storedState == nil && !write.cold {
		return nil
	}
	held := write.registration
	if held == nil {
		return nil
	}
	cause, block := func() (string, string) {
		held.mu.Lock()
		defer held.mu.Unlock()
		if held.commits == 0 {
			return "", ""
		}
		if held.unknown {
			return releaseUnknownCommit, ""
		}
		for id := range held.touched {
			_, changed := touched.ids[id]
			if _, earlier := write.touched[id]; !changed && !earlier {
				continue
			}
			if _, carried := held.caughtUp[id]; carried {
				return releaseCountedCatchUp, id
			}
			return releaseTargetBlock, id
		}
		unplaced := touched.unplaced || write.touchedUnplaced
		for item := range held.items {
			_, changed := touched.items[item]
			if _, earlier := write.touchedItems[item]; !changed && !earlier && !unplaced {
				continue
			}
			name := fmt.Sprintf("the block with no id whose item is %d:%d", item.Client, item.Clock)
			if _, carried := held.caughtUpItems[item]; carried {
				return releaseCountedCatchUp, name
			}
			return releaseTargetBlock, name
		}
		if (touched.children || write.touchedChildren) && held.children {
			if held.childrenCaughtUp {
				return releaseCountedCatchUp, ""
			}
			return releaseStructural, ""
		}
		return "", ""
	}()
	if block != "" {
		return s.releaseLiveOperation(write, cause, "block", block)
	}
	if cause != "" {
		return s.releaseLiveOperation(write, cause)
	}
	return nil
}

// foldTouched folds what one recorded operation did to the document's own blocks into the
// write's own record of them (liveWrite.touched, touchedItems), which the guard above weighs
// against the room's commits: a block the write has changed is one its version holds its own
// text of until the write ends.
func (w *liveWrite) foldTouched(touched operationTouch) {
	if touched.children {
		w.touchedChildren = true
	}
	if touched.unplaced {
		w.touchedUnplaced = true
	}
	for item := range touched.items {
		if w.touchedItems == nil {
			w.touchedItems = make(map[crdt.ID]struct{}, len(touched.items))
		}
		w.touchedItems[item] = struct{}{}
	}
	if len(touched.ids) == 0 {
		return
	}
	if w.touched == nil {
		w.touched = make(map[string]struct{}, len(touched.ids))
	}
	for id := range touched.ids {
		w.touched[id] = struct{}{}
	}
}

// speculation is what one operation's speculation read of the document it ran on, beside the
// update it made: forkVector, the state vector once the change had run, which the room's commit
// note compares with the room's after the publish (publishedRendering); clocks, the sum of that
// vector, which the decode refusal weighs (refuseUndecodable); and structs, the number of
// structs the document's full encode would write then, which that refusal takes in place of
// encoding and decoding the document (crdt.WithEncodeStructCount).
type speculation struct {
	forkVector crdt.StateVector
	clocks     uint64
	structs    int
}

// speculateOperation runs change inside crdt.Doc.Speculate on doc, the document write's
// operations run on (speculationDocument), authored by the write's client and with the write's
// earlier updates as priors. It answers the update the change made - nil where it changed
// nothing, as ygo emits an update only for a transaction that changes the document - and what
// the speculation read of the document (speculation).
//
// The first speculation of a write at its read point - the first once the write has read the
// document (openWrite) - also takes what only a read inside a transaction can see of that read
// point: whether the document held no pending delete range there (forkReadMark.noPendingDeletes,
// which the room's commit note leads its proof with) and the bytes of what it held parked, kept
// owned for the shadow's rebuild (roomShadow.rebuilt) and for the write's stored state
// (writeStoredState). A speculation before the read stands at no read point, and takes neither:
// a conditional edit's table-anchor prevalidation (prevalidateLiveOperations) speculates on the
// room before the write reads it, and a browser commit between the two can change both. Each
// speculation until that first one also reads whether the document already holds the write's
// client, before the change writes anything: a collision ends that speculation, the write draws
// another client and the operation speculates again, so every speculation that writes runs under
// a client chosen before it, and after maxClientDraws collisions the operation is released. Once
// that first speculation at the read point has returned, and so let go of ygo's write lock, a
// test's hook runs (SetAfterFirstSpeculationForTest): it is where a commit is landed between the
// read point and everything the write does after it.
//
// The room's position is checked under the speculation's write lock. An unread first operation
// may move its point there; otherwise a moved room requires the write's stored state.
func (s *Service) speculateOperation(write *liveWrite, doc *crdt.Doc, change func(txn *crdt.Transaction) error) ([]byte, speculation, error) {
	room, moved := s.readPointRoom(write, doc)
	if moved {
		return nil, speculation{}, errMovedPastReadPoint
	}
	priors := write.priors()
	// unread: no speculation of this write has read the document at its read point yet. first:
	// and the write has one, so this speculation reads it.
	unread := len(priors) == 0 && !write.pointInside
	first := unread && write.opened
	forkReadSeam := first && write.forkReadInSpeculation() && s.afterForkRead != nil
	for draw := 0; ; draw++ {
		var read speculation
		collided, retaken := false, false
		update, err := doc.Speculate(write.clientID, priors, func(txn *crdt.Transaction) error {
			if room != nil && room.seq != write.point.seq {
				if !write.mayRetakeReadPoint() {
					return errMovedPastReadPoint
				}
				s.retakeReadPoint(write, room)
				retaken = true
			}
			if unread && txn.StateVector()[write.clientID] != 0 {
				collided = true
				return errClientCollided
			}
			if first {
				write.forkRead.noPendingDeletes = txn.PendingDeleteRanges() == 0
				write.parked = txn.EncodePendingAsUpdateV1()
				write.pointInside = true
			}
			if forkReadSeam {
				s.afterForkRead(write.artifactID)
			}
			if write.opened {
				write.pointRead = true
			}
			if err := change(txn); err != nil {
				return err
			}
			read.forkVector = txn.StateVector()
			for _, clock := range read.forkVector {
				read.clocks += clock
			}
			return nil
		}, crdt.WithoutFormatCleanup(), crdt.WithoutPendingRetry(), crdt.WithEncodeStructCount(func(structs int) { read.structs = structs }))
		if retaken {
			_, before, after := room.drain(write.point.seq)
			s.armDrainedSettle(write.artifactID, after)
			if before.settles {
				s.scheduleSettle(write.artifactID)
			}
		}
		if collided {
			if draw+1 >= maxClientDraws {
				return nil, speculation{}, fmt.Errorf("%w: the write's client collided with the document's %d times",
					s.releaseLiveOperation(write, releaseClientCollided), maxClientDraws)
			}
			write.clientID = crdt.NewClientID()
			continue
		}
		if err != nil {
			return nil, speculation{}, err
		}
		if first {
			// The hook runs outside the speculation: what it does - a browser's commit into the
			// room - takes the document's write lock this speculation held.
			if hook := s.commitHooks.afterFirstSpeculation.Load(); hook != nil && *hook != nil {
				(*hook)()
			}
		}
		return update, read, nil
	}
}

// speculateWrite is speculateOperation on doc, the document operationDocument chose for write,
// answered with the document the speculation ran on. Where the room committed past the write's
// read point after that choice and before the speculation took the document's write lock
// (errMovedPastReadPoint), the document is chosen again and the speculation runs there: the
// write's stored state, or the operation's release, as a commit landed before the choice would
// have had it. The second choice meets the commit the first missed, since a room's commit
// position only moves on, so it is never the room again.
func (s *Service) speculateWrite(ctx context.Context, write *liveWrite, doc *crdt.Doc, change func(txn *crdt.Transaction) error) (*crdt.Doc, []byte, speculation, error) {
	update, read, err := s.speculateOperation(write, doc, change)
	if !errors.Is(err, errMovedPastReadPoint) {
		return doc, update, read, err
	}
	if doc, err = s.operationDocument(ctx, write); err != nil {
		return nil, nil, speculation{}, err
	}
	update, read, err = s.speculateOperation(write, doc, change)
	return doc, update, read, err
}

// priors are the updates the write's speculations apply before their change: the write's own
// updates, so each operation sees what the operations before it left. A write whose transaction
// replaced the document's stored history speculates on the seed that replaced it, so its priors
// start where that seed was written (reseatRebuilt).
func (w *liveWrite) priors() [][]byte {
	if w.rebuilt {
		return w.updates[w.rebuiltAt:]
	}
	return w.updates
}

// readWriteState is the whole tree of the state write's transaction stands at: a read inside a
// speculation on the document its operations run on, with the write's own updates as priors and
// no change of its own, so the speculation restores the document and nothing of the read's tree
// points into it (pmdoc.ReadInTransaction copies what it reads). It takes that document by the
// rule the write's operations take it by (operationDocument), so a read joined to the write's
// transaction answers the write's state wherever an operation of it would run.
func (s *Service) readWriteState(ctx context.Context, write *liveWrite) (pmdoc.ValidDocument, error) {
	doc, err := s.operationDocument(ctx, write)
	if err != nil {
		return pmdoc.ValidDocument{}, err
	}
	var valid pmdoc.ValidDocument
	schema := write.schema
	if pinned, err := schemaContextOf(ctx); err == nil {
		schema = pinned
	}
	if _, _, _, err := s.speculateWrite(ctx, write, doc, func(txn *crdt.Transaction) error {
		var readErr error
		valid, readErr = treeInTransactionSchema(txn, schema)
		return readErr
	}); err != nil {
		return pmdoc.ValidDocument{}, err
	}
	return valid, nil
}

// treeInTransaction is the document's whole tree as the transaction has left it, validated once
// (pmdoc.ValidDocument) so the renders and reads that follow do not validate it again. It is read
// by ReadUnshared's rules (pmdoc.ReadUnsharedInTransaction), lock-free under the transaction's
// lock, which keeps the document reader's own treatment of embeds and its refusals rather than the
// updater's stricter text-delta reader, and takes each element's attributes from the transaction's
// walk of them, which builds no map for an element holding only its block id.
func treeInTransaction(txn *crdt.Transaction) (pmdoc.ValidDocument, error) {
	return treeInTransactionSchema(txn, pmdoc.CurrentSchemaContext())
}

func treeInTransactionSchema(txn *crdt.Transaction, schema pmdoc.SchemaContext) (pmdoc.ValidDocument, error) {
	fragment := txn.GetXmlFragment(fragmentName)
	if fragment == nil {
		return pmdoc.ValidDocument{}, errDocUnloaded
	}
	valid, err := schema.ReadUnsharedInTransaction(txn, fragment)
	return valid, documentSchemaError(err)
}

// sharedAnyUpdates reports whether any other process answered the share query with updates its
// room holds and the store does not (roomQueryShare): the one case the loss check judges a
// state beyond what the room and the write hold.
func sharedAnyUpdates(answers []roomAnswer) bool {
	for _, answer := range answers {
		if len(answer.updates) > 0 {
			return true
		}
	}
	return false
}

// writeStateDocument is a document of its own holding the state write's operations left: the
// document they ran on, encoded and decoded into a copy, with the write's updates applied. It is
// the one place this step builds a whole document for a write, and it is reached only where
// another process shared updates the loss check must judge against (refuseLostWrite), so an
// uncontended write never pays for it. The copy is the judgement's alone: nothing of the room's
// own document is changed, and the copy is dropped with the check.
func (s *Service) writeStateDocument(write *liveWrite) (*crdt.Doc, error) {
	write.pointRead = true
	doc, err := s.speculationDocument(write)
	if err != nil {
		return nil, err
	}
	write.blockWork().loadedState(blockWorkLossState)
	state := newDocumentCopy()
	if err := crdt.ApplyUpdateV1(state, crdt.EncodeStateAsUpdateV1(doc, nil), nil); err != nil {
		return nil, fmt.Errorf("copy a write's state to judge it against the other processes' rooms: %w", err)
	}
	for _, update := range write.priors() {
		if err := crdt.ApplyUpdateV1(state, update, nil); err != nil {
			return nil, fmt.Errorf("apply a write's update to the state judging it: %w", err)
		}
	}
	return state, nil
}

// blockWorkLossState tags the decode the loss check makes of the state a write left
// (writeStateDocument), which the recorder holds in `loaded`.
const blockWorkLossState = "loss"

func writtenDocumentSchema(schema pmdoc.SchemaContext, tree *pmdoc.Node) (pmdoc.ValidDocument, error) {
	valid, err := schema.ValidateDocument(tree, "writtenRendering")
	if err != nil {
		return pmdoc.ValidDocument{}, producedSchemaError(err)
	}
	return valid, nil
}

// authoredClient is the client the calling transaction's write to artifactID authors its items
// under (liveWrite.clientID), and 0 outside a write: the client whose clock, read inside the
// operation's own speculation, is the line between the text that operation inserts and
// everything the write wrote before it (recordInsertedText).
func authoredClient(ctx context.Context, artifactID string) crdt.ClientID {
	if write := joinedLiveWrite(ctx, artifactID); write != nil {
		return write.clientID
	}
	return 0
}

// readOperationTree is the whole tree of the document an operation's speculation holds, counted
// as one read of the write's state (forkTreeCounts.read, liveWrite.countForkTreeRead): the read
// the operation starts from, and the read back it makes only where its change answered with no
// tree of its own (applyLiveOperation).
func (s *Service) readOperationTree(write *liveWrite, txn *crdt.Transaction, schema pmdoc.SchemaContext) (pmdoc.ValidDocument, error) {
	s.forkTrees.read.Add(1)
	write.countForkTreeRead("ReadInTransaction")
	return treeInTransactionSchema(txn, schema)
}
