package docs

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// One live operation is one speculation (dispatch://INFRA-7453, section 6). A write to a live
// document used to run on a fork of the room: a whole copy of the document, made at the write's
// read point and kept until the transaction ended. The copy is gone. Each operation runs its
// change inside crdt.Doc.Speculate on the document the write reads - the room's own document for
// a warm write, the private document a cold write decoded from the store (coldFork) - authored
// by the write's client, with the write's earlier updates applied as priors, and the speculation
// restores the document byte for byte when the operation ends, however it ends. What the
// operation keeps is the update Speculate answers with and the values it read inside it, each
// owned: nothing of the room's state leaves the speculation by pointer.
//
// Why the priors. Speculate applies each prior before it calls the change, so the change sees the
// write's earlier operations, which the room does not hold yet: a second operation of one
// transaction edits what the first left. They are applied with no format cleanup and with
// whatever the document held parked left parked (crdt.WithoutFormatCleanup,
// crdt.WithoutPendingRetry), the apply the base's fork made of the write's own operations, so a
// replay cannot hold formatting the fork never held (render_formatting_test.go) nor drain work
// the fork left parked.
//
// Why a commit since the read point releases the operation. A commit of the room can hold a
// change the read point lacks, inside the fragment or outside it, and can leave a browser update
// parked that the apply of a prior would drain, so an operation run on the room then would not be
// the operation the base ran on its fork. This step answers errForkReleased there
// (releasedSinceReadPoint, the one place it is decided); dispatch://INFRA-7453's later-operation
// step puts the write's stored state in its place, which is the state the base's fork held.

// maxClientDraws is how many clients one operation draws before it gives up: a client the
// document already holds is no author for a speculation, since its items would collide with the
// ones the document holds, and a draw collides only by chance (crdt.NewClientID).
const maxClientDraws = 3

// errClientCollided ends a speculation whose client the document it speculates on already holds,
// before that speculation writes anything. It never leaves speculateOperation: the operation
// draws another client and speculates again (maxClientDraws).
var errClientCollided = errors.New("the document already holds the write's client")

// speculationDocument is the document write's operations speculate on: the room's own document
// for a warm write, the private document a cold write decoded from the store (coldFork), and the
// write's stored state once a commit has landed since its read point (writeStoredState).
//
// A warm write's room must still be the instance its read point names. A room that was replaced
// while the write was open - one that failed and reloaded, one that retired - holds none of the
// state the write was made on, so the operation is released (errForkReleased).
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
	live := s.srv.GetDoc(write.artifactID)
	if live == nil {
		return nil, errForkReleased
	}
	if write.point.cursor != nil && s.cursorOf(live) != write.point.cursor {
		return nil, errForkReleased
	}
	return live, nil
}

// releasedSinceReadPoint is errForkReleased where the room has committed anything since write's
// read point and the write has no stored state to run on, and nil otherwise. An operation of a
// warm write runs on the room's document only while the room stands where the write read it;
// once a commit has landed, operationDocument builds the write's stored state - the read point
// with the write's own updates, which is the state the base's fork held - and the operations run
// there. A cold write speculates on its own document, which no room commits into.
func (s *Service) releasedSinceReadPoint(write *liveWrite, doc *crdt.Doc) error {
	if write.cold || !write.opened || write.storedState != nil {
		return nil
	}
	if s.committedSince(write.artifactID, doc, write.point) {
		return errForkReleased
	}
	return nil
}

// operationDocument is the document this operation speculates on, answered as the operation
// opens: the room's own document while no commit at all has landed since the write's read point,
// and the write's stored state otherwise (dispatch://INFRA-7453, section 6, "A later operation of
// the same write"). Once an operation has taken the stored state every later one takes it too:
// the write's state is there and nowhere else.
//
// A write with no registration on the room - one whose room held no rendering state at its read
// point - and one whose registration a failed commit note left incomplete are released, as every
// commit since the read point released them before: nothing says what those commits touched.
func (s *Service) operationDocument(ctx context.Context, write *liveWrite, live *crdt.Doc) (*crdt.Doc, error) {
	if write.storedState != nil {
		return write.storedState, nil
	}
	if write.cold || !write.opened || !s.committedSince(write.artifactID, live, write.point) {
		return live, nil
	}
	held := write.registration
	if held == nil {
		s.liveWrites.releasedNoRegistration.Add(1)
		return nil, errForkReleased
	}
	if held.unknown {
		s.liveWrites.releasedUnknownCommit.Add(1)
		return nil, errForkReleased
	}
	held.kindTheRest()
	s.liveWrites.countStoredStatePath(held)
	doc, err := s.writeStoredState(ctx, write)
	if err != nil {
		return nil, err
	}
	s.log().Info("dispatch: a live write runs on its stored state",
		"room", write.artifactID, "commits", held.commits,
		"parked", held.parked, "changed_fragment", held.changedFragment, "margin_only", held.marginOnly)
	return doc, nil
}

// blockWorkWriteState tags the decode of the write's stored state, which the recorder holds in
// `loaded`.
const blockWorkWriteState = "write's stored state"

// writeStoredState is the write's stored state, built once and kept for its later operations: the
// read point's state with the write's own updates, in the order the plan names (section 6, "A
// later operation of the same write") - the committed rows, through the head the write read under
// the document's advisory lock, which it holds from its read to its commit so no other append
// commits meanwhile; the room's updates through the read point that those rows lack, which this
// transaction stored ahead of its own appends (Ledger.flushThrough) and has not committed; the
// work the room held parked at the read point, encoded inside the write's first speculation
// (liveWrite.parked); and the write's own updates.
//
// The decode is counted (the recorder's `loaded`, tagged blockWorkWriteState). The write's author
// becomes the client the rebuilt document takes, as the base's rebuildFork takes it: a document
// whose clock a non-local apply advanced gets a client of its own.
func (s *Service) writeStoredState(ctx context.Context, write *liveWrite) (*crdt.Doc, error) {
	loaded, err := s.persistence.Load(ctx, write.artifactID)
	if err != nil {
		if errors.Is(err, ErrDocumentUnloadable) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return nil, err
		}
		return nil, fmt.Errorf("%w: read the document's rows for a live write's stored state: %w", ErrServiceUnavailable, err)
	}
	currentBlockWork().loadedState(blockWorkWriteState)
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
	if write.flushed != nil {
		for _, class := range write.flushed.classes {
			if err := apply("the room's updates through the read point", class.update); err != nil {
				return nil, err
			}
		}
	}
	if err := apply("the read point's parked work", write.parked); err != nil {
		return nil, err
	}
	for _, update := range write.updates {
		if err := apply("the write's own update", update); err != nil {
			return nil, err
		}
	}
	write.clientID = doc.ClientID()
	write.storedState = doc
	return doc, nil
}

// endWriteRegistration takes write's registration off the room instance that holds it, which the
// write does when it ends however it ends (finishLiveWrite).
func (s *Service) endWriteRegistration(write *liveWrite) {
	if write.registration == nil {
		return
	}
	if live := s.srv.GetDoc(write.artifactID); live != nil {
		s.renderingOf(live).endLiveWrite(write.registration)
	}
	write.registration = nil
}

// liveWriteCounts is what the later operations of live writes did: liveWriteStoredStatePaths, one
// counter for each kind of commit a write saw before it took its stored state, and
// liveWriteReleases, one for each cause a later operation was released for
// (dispatch://INFRA-7453, section 6).
type liveWriteCounts struct {
	// storedStateParked, storedStateChangedFragment and storedStateMarginOnly count the writes
	// that took their stored state, by the kinds of commit each had seen (the plan's three): one
	// that left work parked, one that changed the fragment, and one that changed only the
	// margin. A write that saw several kinds is counted under each.
	storedStateParked          atomic.Uint64
	storedStateChangedFragment atomic.Uint64
	storedStateMarginOnly      atomic.Uint64
	// releasedNoRegistration counts the later operations released because no registration stood
	// on the room, releasedUnknownCommit those released because a failed commit note left one
	// incomplete, releasedTouchedBlock those released because a commit changed a block the
	// operation touched, and releasedFragmentChildren those released because the operation and a
	// commit both changed the fragment's own children.
	releasedNoRegistration   atomic.Uint64
	releasedUnknownCommit    atomic.Uint64
	releasedTouchedBlock     atomic.Uint64
	releasedFragmentChildren atomic.Uint64
}

// countStoredStatePath counts one write taking its stored state, by each kind of commit its
// registration saw.
func (c *liveWriteCounts) countStoredStatePath(held *liveWriteRegistration) {
	if held.parked > 0 {
		c.storedStateParked.Add(1)
	}
	if held.changedFragment > 0 {
		c.storedStateChangedFragment.Add(1)
	}
	if held.marginOnly > 0 {
		c.storedStateMarginOnly.Add(1)
	}
}

// refuseStoredStateConflict releases an operation that ran on the write's stored state and
// touched a top-level block a commit since the read point changed, or changed the fragment's own
// children where such a commit changed them too (errForkReleased, the 503 the base's rebuilt
// fork answers). touched is the top-level block ids the operation changed, inserted or deleted,
// and children whether it changed the fragment's own children.
//
// It runs for a later operation on the stored state alone: one on the room's own document ran
// on the state every commit left, and a write that has recorded no update of its own is running
// its first, on the read point itself, which is the fork the base copied there and which the
// base releases for no commit since (forkLive reads it afresh while the transaction has
// appended nothing, and only rebuildFork releases a write). The condition is the write's
// recorded updates, not how many operations it has opened, as the base's is: an operation that
// changed nothing records none, and the base reads the room again for the one after it.
func (s *Service) refuseStoredStateConflict(write *liveWrite, touched map[string]struct{}, children bool) error {
	held := write.registration
	if write.storedState == nil || held == nil || len(write.updates) == 0 {
		return nil
	}
	for id := range touched {
		if _, changed := held.touched[id]; changed {
			s.liveWrites.releasedTouchedBlock.Add(1)
			s.log().Info("dispatch: release a live write whose operation touched a block the room changed",
				"room", write.artifactID, "block", id)
			return errForkReleased
		}
	}
	if children && held.children {
		s.liveWrites.releasedFragmentChildren.Add(1)
		s.log().Info("dispatch: release a live write whose operation and a commit both changed the document's blocks",
			"room", write.artifactID)
		return errForkReleased
	}
	return nil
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
// The first speculation of a write also takes what only a read inside a transaction can see of
// the read point: whether the document held no pending delete range there
// (forkReadMark.noPendingDeletes, which the room's commit note leads its proof with) and the
// bytes of what it held parked, kept owned for the shadow's rebuild (roomShadow.rebuilt). It
// also reads whether the document already holds the write's client, before the change writes
// anything: a collision ends that speculation, the write draws another client and the operation
// speculates again, so every speculation that writes runs under a client chosen before it, and
// after maxClientDraws collisions the operation is released.
func (s *Service) speculateOperation(write *liveWrite, doc *crdt.Doc, change func(txn *crdt.Transaction) error) ([]byte, speculation, error) {
	priors := write.priors()
	first := len(priors) == 0 && !write.pointInside
	for draw := 0; ; draw++ {
		var read speculation
		collided := false
		update, err := doc.Speculate(write.clientID, priors, func(txn *crdt.Transaction) error {
			if first && txn.StateVector()[write.clientID] != 0 {
				collided = true
				return errClientCollided
			}
			if first {
				write.forkRead.noPendingDeletes = txn.PendingDeleteRanges() == 0
				write.parked = txn.EncodePendingAsUpdateV1()
				write.pointInside = true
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
		if collided {
			if draw+1 >= maxClientDraws {
				return nil, speculation{}, fmt.Errorf("%w: the write's client collided with the document's %d times", errForkReleased, maxClientDraws)
			}
			write.clientID = crdt.NewClientID()
			continue
		}
		if err != nil {
			return nil, speculation{}, err
		}
		return update, read, nil
	}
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
// points into it (pmdoc.ReadInTransaction copies what it reads).
func (s *Service) readWriteState(ctx context.Context, write *liveWrite) (pmdoc.ValidDocument, error) {
	doc, err := s.speculationDocument(write)
	if err != nil {
		return pmdoc.ValidDocument{}, err
	}
	if err := s.releasedSinceReadPoint(write, doc); err != nil {
		return pmdoc.ValidDocument{}, err
	}
	var valid pmdoc.ValidDocument
	if _, _, err := s.speculateOperation(write, doc, func(txn *crdt.Transaction) error {
		var readErr error
		valid, readErr = treeInTransaction(txn)
		return readErr
	}); err != nil {
		return pmdoc.ValidDocument{}, err
	}
	return valid, nil
}

// treeInTransaction is the document's whole tree as the transaction has left it, validated once
// (pmdoc.ValidDocument) so the renders and reads that follow do not validate it again. A tree
// outside the Proof schema is the document's own refusal, as treeOf makes it.
func treeInTransaction(txn *crdt.Transaction) (pmdoc.ValidDocument, error) {
	tree, err := treeOfTransaction(txn, txn.GetXmlFragment(fragmentName))
	if err != nil {
		return pmdoc.ValidDocument{}, err
	}
	valid, err := pmdoc.ValidateDocument(tree, "ReadInTransaction")
	if err != nil {
		return pmdoc.ValidDocument{}, documentSchemaError(err)
	}
	return valid, nil
}

// SetAfterSpeculativeMutationForTest makes every live operation of this service from now on call
// run once its speculative mutation has made its change and before anything else reads what the
// speculation left, which is where a test raises a panic the operation must answer
// (TestARefusedOrRolledBackEditLeavesTheLiveRoomUnchanged). A nil function takes the hook off.
//
// dispatch://INFRA-7385 will move this package's test hooks under `//go:build testhooks` with
// no-op twins.
func (s *Service) SetAfterSpeculativeMutationForTest(run func()) {
	s.afterSpeculativeMutation.Store(&run)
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
	doc, err := s.speculationDocument(write)
	if err != nil {
		return nil, err
	}
	currentBlockWork().loadedState(blockWorkLossState)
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

// writtenDocument is the tree a mutation left, validated once (pmdoc.ValidDocument) so the
// renders and reads that follow do not validate it again. A mutation answers it in place of the
// operation reading the document back (liveMutation), and a tree the validation refuses is the
// write's own fault, not the document's (producedSchemaError).
func writtenDocument(tree *pmdoc.Node) (pmdoc.ValidDocument, error) {
	valid, err := pmdoc.ValidateDocument(tree, "writtenRendering")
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

// rewriteInTransaction rewrites the document's tree inside the speculation's transaction, as
// rewriteLive rewrites a room's in one of its own: edit is handed the tree as the transaction
// holds it, read there, and reports whether it changed it; only a changed tree is written. It
// answers the tree the transaction leaves.
func rewriteInTransaction(txn *crdt.Transaction, edit func(live *pmdoc.Node) bool) (*pmdoc.Node, error) {
	fragment := txn.GetXmlFragment(fragmentName)
	countWholeRead("ReadInTransaction")
	live, err := treeOfTransaction(txn, fragment)
	if err != nil {
		return nil, err
	}
	if !edit(live) {
		return live, nil
	}
	if err := pmdoc.Update(txn, fragment, live); err != nil {
		return nil, documentSchemaError(err)
	}
	return live, nil
}

// WriteStateForTest is a document of its own holding the state the calling transaction's write
// to artifactID has left: the document its operations ran on with its updates applied
// (writeStateDocument). It is nil outside a write and where the write's document is gone. The
// lost-text tests take it where the base takes the write's fork.
//
// dispatch://INFRA-7385 will move this package's test hooks under `//go:build testhooks` with
// no-op twins.
func (s *Service) WriteStateForTest(ctx context.Context, artifactID string) *crdt.Doc {
	write := joinedLiveWrite(ctx, artifactID)
	if write == nil {
		return nil
	}
	state, err := s.writeStateDocument(write)
	if err != nil {
		return nil
	}
	return state
}

// readOperationTree is the whole tree of the document an operation's speculation holds, counted
// as one read of the write's state (forkTreeCounts.read, countForkTreeRead): the read the
// operation starts from, and the read back it makes only where its change answered with no tree
// of its own (applyLiveOperation).
func (s *Service) readOperationTree(txn *crdt.Transaction) (pmdoc.ValidDocument, error) {
	s.forkTrees.read.Add(1)
	countForkTreeRead("ReadInTransaction")
	return treeInTransaction(txn)
}
