package docs

import (
	"context"
	"fmt"
	"log/slog"
	"sort"
	"strings"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// A write to a live document is computed on its transaction's fork of the room, so a change a
// browser makes while the write is in flight merges with it rather than blocking it. The document
// outcome of that merge is correct CRDT behaviour: a human's deletion wins over an agent's edit
// inside the deleted text. What is not correct is telling the agent its edit applied. The merge
// annihilates the change - pmdoc.Update splices a paragraph's text in place, a browser's paragraph
// delete is an element delete, and ygo's delete cascades over the element's children, so whichever
// side merges first the inserted run ends up tombstoned or live under a tombstoned element - and
// the write still committed, versioned and returned 200 (LEGION-269).
//
// lossCheck is what a write carries so it can tell. It records the text the write's own Yjs
// update inserted, by the block each run landed in, and which operation wrote each of those
// blocks. Read again after a merge, it answers whether every inserted run is still live inside an
// element carrying the block id it was written into, and names the operations whose text is not.
//
// Two windows need the answer, both on the same write:
//
//   - Before the version is rendered, on a scratch merge of the transaction's fork with what the
//     room committed since the transaction read it (mergedSinceRead), and on a scratch copy of
//     that holding what the other processes' rooms have not stored yet (refuseLostWrite): the
//     version records the fork itself, which takes nothing in after that read, but the write still
//     has to survive the room it is published into. A loss there refuses the whole batch
//     (ErrEditLost), and the transaction's rollback leaves no version, durable update, room update
//     or broadcast behind.
//   - After the committed write is published, on the document at its stored head once every
//     process has stored its rooms' updates (recordPublishedLoss), where a deletion that landed
//     between the version render and the publish shows up. Nothing can be undone by then, so the
//     write reports the loss on its 200 instead (Ledger.LostOps).
type lossCheck struct {
	// client authors every item the write's transaction inserts (liveWrite.clientID), and since
	// is the clock it had reached before this batch, so its own earlier writes are not read as
	// this batch's insertions.
	client crdt.ClientID
	since  uint64
	// blocks is, per operation index, the blocks whose own inline content that operation wrote.
	blocks []map[string]struct{}
	// inserted is the text this write's update inserted and left live, by the block holding it,
	// restricted to the blocks some operation claims.
	inserted pmdoc.AuthoredText
	// suggestion names the accepted comment when the write is a suggestion accept rather than a
	// batch of operations, which has one implicit operation and reports no index.
	suggestion string
}

// newLossCheck records what a write inserted. inserted is every run the write's update added, by
// the block holding it; blocks says which operation wrote each of those blocks, so every run left
// is one a lost verdict can name.
func newLossCheck(client crdt.ClientID, since uint64, blocks []map[string]struct{}, inserted pmdoc.AuthoredText) *lossCheck {
	claimed := pmdoc.AuthoredText{}
	for _, written := range blocks {
		for block := range written {
			if runs, wrote := inserted[block]; wrote {
				claimed[block] = runs
			}
		}
	}
	if len(claimed) == 0 {
		return nil
	}
	return &lossCheck{client: client, since: since, blocks: blocks, inserted: claimed}
}

// authoredClock is the clock the calling transaction's write to artifactID has reached on doc,
// which is the line between the text its next update inserts and everything it wrote before.
// It reads the document's state vector, which takes the document lock, so callers take it before
// they open their Yjs transaction.
func authoredClock(ctx context.Context, artifactID string, doc *crdt.Doc) uint64 {
	live := joinedLiveWrite(ctx, artifactID)
	if live == nil || doc == nil {
		return 0
	}
	return doc.StateVector()[live.clientID]
}

// recordInsertedText runs write, the Yjs update one batch of operations makes, and records on the
// calling transaction's live write what that update inserted and where. since is the clock that
// write had reached beforehand (authoredClock, taken outside the Yjs transaction), and suggestion
// names the accepted comment when the write is an accept rather than a batch, which has one
// implicit operation. Outside a transaction there is no fork and no window: the mutation reaches
// the room inside its own apply, with no later merge to survive, so there is nothing to record.
//
// The Yjs update decides which blocks are in play, and only then does blocks say which operation
// wrote each of them - a batch that inserted nothing asks nothing of the tree at all. The walk is
// lock-free, so the conditional edit path can call this from inside the Yjs transaction it holds
// for the whole batch.
func recordInsertedText(
	ctx context.Context,
	artifactID, suggestion string,
	fragment *crdt.YXmlFragment,
	since uint64,
	only map[string]struct{},
	blocks func(candidates map[string]struct{}) []map[string]struct{},
	write func() error,
) error {
	live := joinedLiveWrite(ctx, artifactID)
	if live == nil {
		return write()
	}
	if err := write(); err != nil {
		return err
	}
	inserted, err := pmdoc.AuthoredTextRuns(fragment, live.clientID, since, only)
	if err != nil {
		return documentSchemaError(err)
	}
	if len(inserted) == 0 {
		return nil
	}
	candidates := make(map[string]struct{}, len(inserted))
	for block := range inserted {
		candidates[block] = struct{}{}
	}
	if check := newLossCheck(live.clientID, since, blocks(candidates), inserted); check != nil {
		check.suggestion = suggestion
		live.loss = check
	}
	return nil
}

// refuseLostWrite refuses write, the calling transaction's write to room, when the room's
// concurrent changes have already removed the text it inserted, before any version records it:
// the lost write's first window. It reads a scratch merge of the write's fork with what the room
// committed after the transaction read it (mergedSinceRead), and only when the room committed
// something since: otherwise there is nothing the write could have lost here. A write that
// inserted nothing has nothing to lose.
//
// A person on another envoy-dispatch process can make that change too, in a room this process
// never holds, and while the write holds the document's advisory lock - from its fork read to its
// end - that change cannot reach the store: its append waits for the lock. So every other process
// is asked to share what its room holds that the store does not (a share query, room_query.go; the
// member takes no lock to answer, so it cannot wait on this one), and the loss is judged again on
// a scratch copy with those updates merged in. The copy serves the judgement alone, never the
// version or the commit: those updates are not durable, and their credits live on the process that
// holds them. A member's unstored updates depend only on stored rows and its own earlier updates,
// and the write's fork stands at the stored head (readFork), so the copy is a state the document
// held plus the write. The refusal names everyone connected to the document on every process who
// answered, but the writer (lostWriteParticipants).
func (s *Service) refuseLostWrite(ctx context.Context, room string, write *liveWrite, actor *model.Actor) error {
	if write.loss == nil {
		return nil
	}
	lost, err := s.lostSinceTheRead(write)
	if err != nil {
		return err
	}
	answers, _, err := s.roomQueries.ask(ctx, s.queryFrom(ctx), room, roomQueryShare)
	if err != nil {
		return err
	}
	if len(lost) == 0 && sharedAnyUpdates(answers) {
		// The write holds no document of its own, so the state its operations left is built
		// here, and only where another process shared updates to judge it against: with none,
		// nothing of the kind is built (the recorder's `loaded`, tagged loss).
		judged, err := s.lossJudgementDocument(write)
		if err != nil {
			return err
		}
		if lost, err = lostWithSharedUpdates(s.logger, room, write.loss, judged, answers); err != nil {
			return err
		}
	}
	if len(lost) == 0 {
		return nil
	}
	refusal := &ErrEditLost{Suggestion: write.loss.suggestion, Participants: s.lostWriteParticipants(room, actor, answers)}
	if refusal.Suggestion == "" {
		refusal.Ops = lost
	}
	return refusal
}

// lostWithSharedUpdates is check's lost operations on base, a document holding the state the
// write left, with the updates the other processes shared applied over it, and nil when none
// shared any. The updates are the priors of one speculation on base, which restores it, so the
// judgement copies no document: it reads the blocks the write inserted into and nothing else.
//
// An update that does not apply leaves the speculation refused and the state restored, so the
// updates are then tried one at a time, in the order they were answered: each is kept where the
// speculation with the ones kept before it and it applies, and each one left out is logged, to
// logger, the judging service's (logTo). That is the answer the base reaches by applying them
// one at a time to a copy and skipping the ones that do not apply, at a cost of one speculation
// for each update another process shared where any of them is refused, and one in all where
// none is.
func lostWithSharedUpdates(logger *slog.Logger, room string, check *lossCheck, base *crdt.Doc, answers []roomAnswer) ([]int, error) {
	if check == nil || base == nil {
		return nil, nil
	}
	shared := make([][]byte, 0, len(answers))
	for _, answer := range answers {
		if len(answer.updates) > 0 {
			shared = append(shared, answer.updates)
		}
	}
	if len(shared) == 0 {
		return nil, nil
	}
	lost, applyErr, readErr := lostInState(check, base, shared)
	if applyErr == nil {
		return lost, readErr
	}
	kept := shared[:0:0]
	for _, answer := range answers {
		if len(answer.updates) == 0 {
			continue
		}
		next, applyErr, readErr := lostInState(check, base, append(kept, answer.updates))
		if applyErr != nil {
			logTo(logger).Warn("dispatch: apply another process's not-yet-stored updates to judge a write's loss; judging without them",
				"room", room, "process", answer.process, "error", applyErr)
			continue
		}
		if readErr != nil {
			return nil, readErr
		}
		kept = append(kept, answer.updates)
		lost = next
	}
	if len(kept) == 0 {
		return nil, nil
	}
	return lost, nil
}

// lostSinceTheRead is check's lost operations on the room document resident for write's document
// as it stands now - the document the room holds once the write is published, as far as the room
// has gone, with the write's own state over it - and nil where no room holds the document or the
// room has committed nothing since the write read it (committedSince): the room is then the
// state the write left already, and the base judges nothing there either.
//
// The judgement is one speculation on the room's own document, which restores it, with the
// updates that bring it to the state the write left as its priors: the write's own updates, and
// for a write made on a document read from the store, whatever that document holds this room
// never took. The base copied the room and merged the write into the copy; this copies nothing
// and reads the blocks the write inserted into alone.
func (s *Service) lostSinceTheRead(write *liveWrite) ([]int, error) {
	live := s.srv.GetDoc(write.artifactID)
	if live == nil || !s.committedSince(write.artifactID, live, write.point) {
		return nil, nil
	}
	lost, applyErr, readErr := lostInState(write.loss, live, s.statePastTheRoom(live, write))
	if applyErr != nil {
		return nil, applyErr
	}
	return lost, readErr
}

// statePastTheRoom is what the write holds that live, the room document resident for its
// document, does not: for a write made on a document read from the store, whatever that document
// holds the room never took, and then the write's own updates, in the order they were made. It
// is the priors of the speculation that judges the write against the room (lostSinceTheRead).
func (s *Service) statePastTheRoom(live *crdt.Doc, write *liveWrite) [][]byte {
	priors := write.priors()
	if write.private == nil {
		return priors
	}
	held := crdt.EncodeStateAsUpdateV1(write.private, live.StateVector())
	return append([][]byte{held}, priors...)
}

// lossJudgementDocument is the one document this check builds: the state the write left as the
// document now standing holds it, which the updates the other processes shared are judged over
// (lostWithSharedUpdates). It is reached only where one of them shared something, so an
// uncontended write never pays for it.
//
// It is the write's own state (writeStateDocument, the recorder's `loaded` tagged loss) with,
// for a write made on a document read from the store while a room of it stands here, whatever
// that room holds the write's document does not: the state the base judged, which merged the
// room with the write's fork (the merge mergedSinceRead built). A warm write's own state is the
// room's document with its updates over it already, so nothing is merged into it.
func (s *Service) lossJudgementDocument(write *liveWrite) (*crdt.Doc, error) {
	state, err := s.writeStateDocument(write)
	if err != nil || state == nil {
		return nil, err
	}
	live := s.srv.GetDoc(write.artifactID)
	if live == nil || !write.cold {
		return state, nil
	}
	if err := crdt.ApplyUpdateV1(state, crdt.EncodeStateAsUpdateV1(live, state.StateVector()), nil); err != nil {
		return nil, fmt.Errorf("merge the room into the state judging a write's loss: %w", err)
	}
	return state, nil
}

// lostInState is check's lost operations on the state doc holds once priors are applied, read
// inside one speculation on doc: the priors go in, the blocks the write inserted into are read
// (lostInFragment, which takes no lock of its own and so runs inside the transaction), and the
// speculation restores doc byte for byte, whatever it read. Nothing of doc is copied and nothing
// of it is left changed.
//
// The priors are applied as the document the base judged on applied them: with no format
// cleanup, which no copy of a room does (newDocumentCopy), and with the pending retry every
// apply makes, so a change the document holds parked and the priors complete is drained here as
// it is drained there - a browser's delete waiting on the write's own items among them.
// The first error is a prior's apply error; the second is the block reader's error. Keeping them
// separate prevents a schema refusal from being mistaken for a shared update to skip.
func lostInState(check *lossCheck, doc *crdt.Doc, priors [][]byte) (lost []int, applyErr, readErr error) {
	if check == nil || doc == nil {
		return nil, nil, nil
	}
	_, applyErr = doc.Speculate(check.client, priors, func(txn *crdt.Transaction) error {
		lost, readErr = check.lostInFragment(txn.GetXmlFragment(fragmentName))
		return nil
	}, crdt.WithoutFormatCleanup())
	return lost, applyErr, readErr
}

// lost names the operations whose inserted text doc no longer holds in the block it was written
// into: deleted, left under a deleted ancestor, or moved into a different block by a concurrent
// browser move. It reads only the blocks the write inserted into, so an uncontended edit on a
// large document pays for its own paragraph rather than for every one. A doc holding a tree past
// the schema's depth bound is ErrDocSchema: what it holds cannot be read.
func (c *lossCheck) lost(doc *crdt.Doc) ([]int, error) {
	if c == nil || doc == nil {
		return nil, nil
	}
	return c.lostInFragment(doc.GetXmlFragment(fragmentName))
}

// lostInFragment is lost over a fragment the caller already holds, taking no document lock so it
// runs inside crdt.Doc.View (lostAtStoredHead).
func (c *lossCheck) lostInFragment(fragment *crdt.YXmlFragment) ([]int, error) {
	if c == nil || fragment == nil {
		return nil, nil
	}
	written := make(map[string]struct{}, len(c.inserted))
	for block := range c.inserted {
		written[block] = struct{}{}
	}
	held, err := pmdoc.AuthoredTextRuns(fragment, c.client, c.since, written)
	if err != nil {
		return nil, documentSchemaError(err)
	}
	missing := c.inserted.Missing(held)
	if len(missing) == 0 {
		return nil, nil
	}
	var lost []int
	for index, blocks := range c.blocks {
		for block := range blocks {
			if _, gone := missing[block]; gone {
				lost = append(lost, index)
				break
			}
		}
	}
	sort.Ints(lost)
	return lost, nil
}

// ErrEditLost refuses a write whose text a concurrent change removed before the write's version
// was rendered. The document outcome stands - the other change wins - so the refusal is the whole
// batch: nothing of it is written, and the caller re-reads the document and decides again.
type ErrEditLost struct {
	// Ops are the operations whose text did not survive, by index in the request's batch.
	Ops []int
	// Suggestion names the accepted comment when the refused write is an accept, which has no
	// operation index.
	Suggestion string
	// Participants are the document's other connected actors at the moment of the check, on
	// this process and on every other one that answered (lostWriteParticipants). Rooms track a
	// set, so a loss names everyone who could have caused it rather than a culprit.
	Participants []model.Actor
}

func (e *ErrEditLost) Error() string {
	subject := "the accepted suggestion's text"
	if e.Suggestion == "" {
		subject = fmt.Sprintf("the text %s wrote", operationList(e.Ops))
	}
	return fmt.Sprintf(
		"%s was removed by a concurrent change to the document before this write could be versioned, so nothing was written%s; re-read the document and decide again",
		subject, participantList(e.Participants),
	)
}

func operationList(ops []int) string {
	if len(ops) == 1 {
		return fmt.Sprintf("operation %d", ops[0])
	}
	names := make([]string, 0, len(ops))
	for _, op := range ops {
		names = append(names, fmt.Sprint(op))
	}
	return "operations " + strings.Join(names, ", ")
}

func participantList(participants []model.Actor) string {
	if len(participants) == 0 {
		return ""
	}
	names := make([]string, 0, len(participants))
	for _, participant := range participants {
		names = append(names, participant.Kind+":"+participant.ID)
	}
	sort.Strings(names)
	return " (the document's other participants: " + strings.Join(names, ", ") + ")"
}

// lostWriteParticipants is whom a lost write names: the union of the actors connected to room on
// this process and those every other process answered with, each once, but the writer, actor (nil
// for none).
func (s *Service) lostWriteParticipants(room string, actor *model.Actor, answers []roomAnswer) []model.Actor {
	participants := make(map[string]model.Actor)
	for _, connected := range s.connectedActors(room) {
		participants[actorKey(connected)] = connected
	}
	for _, answer := range answers {
		for _, connected := range answer.actors {
			participants[actorKey(connected)] = connected
		}
	}
	if actor != nil {
		delete(participants, actorKey(*actor))
	}
	return actorSlice(participants)
}
