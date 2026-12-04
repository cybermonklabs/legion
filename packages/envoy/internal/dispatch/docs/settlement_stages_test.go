package docs

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// A settlement's stages are tested one at a time, each over a live service and its PostgreSQL:
// a stage reads the room's live instance and writes through a transaction holding the document's
// owner row, so none of them can be called without the stages before it having run
// (settleRoomWithin). Each test here runs the stages before the one it tests exactly as
// settleRoomWithin runs them, so the sequence itself is under test too:
// TestSettlementStagesSettleTheDocumentInOrder fails when two of them are swapped.

// stageSettlement is the settlement settleRoomWithin builds for the room's current generation,
// before any stage has run: the room's state, the generation the room stands at, and how the
// settlement reports a stop short.
func stageSettlement(t *testing.T, service *Service, artifactID string) *settlement {
	t.Helper()
	state := service.room(artifactID)
	state.mu.Lock()
	generation := state.roomGeneration
	state.mu.Unlock()
	settle := &settlement{service: service, room: artifactID, state: state, generation: generation}
	settle.stoppedShort = func(err error) settleOutcome {
		return settleOutcome{next: settleRetry, err: err, generation: settle.generation}
	}
	return settle
}

// openStageTransaction opens what settleRoomWithin opens between take and readLocked: the
// settlement's ledger and the cursor of the instance it holds, a transaction holding the
// document's owner row, the issue's state as that row reads (issueClosed), and the context the
// stages after take read and write through. The transaction is rolled back when the test ends,
// and what the settlement wrote into the room is discarded with it, as abandon discards it, so a
// settlement left half-run holds neither the document's advisory lock nor the room's persistence
// worker. A settlement whose own stage committed the transaction finished its writes itself.
func openStageTransaction(t *testing.T, settle *settlement, parent context.Context) context.Context {
	t.Helper()
	service, artifactID := settle.service, settle.room
	ledger := &Ledger{service: service, ownTx: true}
	settle.cursor = service.cursorOf(settle.doc)
	ctx := withRoomCursor(store.WithTransactionTracking(withLedger(parent, ledger)), settle.cursor)
	tx, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the settlement's transaction: %v", err)
	}
	testcleanup.Add(t, func() {
		if err := tx.Rollback(context.Background()); errors.Is(err, pgx.ErrTxClosed) {
			return
		}
		service.discardSuppressedPersistence(artifactID, settle.slots...)
	})
	settle.ledger, settle.tx = ledger, tx
	owner, open, err := lockArtifactOwner(ctx, tx, artifactID)
	if err != nil {
		t.Fatalf("lock the document's owner row: %v", err)
	}
	settle.owner, settle.issueClosed = owner, !open
	return withOwnerVerified(ctx)
}

// requireStageGoesOn requires the stage named to have left the settlement going on, rather than
// ending it with an outcome of its own.
func requireStageGoesOn(t *testing.T, stage string, step settleStep, outcome settleOutcome) {
	t.Helper()
	if step != settleOn {
		t.Fatalf("%s ended the settlement with outcome %+v", stage, outcome)
	}
}

// seedAnsweredAskBlock registers a live process of another build (serveTwoBuilds), seeds a
// document holding one ask block, settles it so the block is indexed, and answers that ask on its
// node and row alone, so the block disagrees with its row until a settlement repairs it: while
// another build serves, settlement writes the answer into the block for that build's pages
// (rollWindowAskAttributes), and on a fleet of one build it would write the ones a version keeps,
// the answer's state, answerer and time (keptAskState). It returns the markdown the repaired
// document reads as.
func seedAnsweredAskBlock(t *testing.T, service *Service, artifactID string) string {
	t.Helper()
	serveTwoBuilds(t, service.store)
	seedServiceText(t, service, artifactID, ":::ask{#ask-block urgency=\"med\" multiple=\"false\" state=\"open\"}\nShip it?\n:::\n\nContext.\n")
	service.settleRoom(artifactID, 0)
	answer := answerBlockAsk(t, service, artifactID)
	return ":::ask{#ask-block urgency=\"med\" multiple=\"false\" state=\"answered\" answered_by=\"alice\" answered_at=\"" +
		answer.At.Format(time.RFC3339Nano) + "\" selected=\"[]\"}\nShip it?\n:::\n\nContext.\n"
}

// take holds the room's live instance for the whole settlement and reads the generation that
// instance stands at, which is the generation every later stage compares the room against.
func TestSettlementTakeHoldsTheRoomsLiveInstance(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "Context.\n")
	settleCurrentGeneration(t, service, artifactID)

	settle := stageSettlement(t, service, artifactID)
	step, outcome := settle.take(context.Background(), false)
	requireStageGoesOn(t, "take", step, outcome)
	if settle.doc == nil || settle.doc != service.srv.GetDoc(artifactID) {
		t.Fatalf("take held %p, want the room's live instance %p", settle.doc, service.srv.GetDoc(artifactID))
	}
	state := service.room(artifactID)
	state.mu.Lock()
	generation := state.roomGeneration
	state.mu.Unlock()
	if settle.generation != generation {
		t.Fatalf("take stands at generation %d, want the room's %d", settle.generation, generation)
	}
}

// readLocked reads the tree the settlement reconciles, at an exact commit position, with the
// rendering its version reuses, the latest version it compares that rendering against, and whom
// that version would credit.
func TestSettlementReadLockedReadsTheTreeTheSettlementReconciles(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "Context.\n")
	settleCurrentGeneration(t, service, artifactID)

	settle := stageSettlement(t, service, artifactID)
	parent := context.Background()
	step, outcome := settle.take(parent, false)
	requireStageGoesOn(t, "take", step, outcome)
	ctx := openStageTransaction(t, settle, parent)
	step, outcome = settle.readLocked(ctx, parent)
	requireStageGoesOn(t, "readLocked", step, outcome)

	if settle.read == nil || settle.read != settle.first.tree {
		t.Fatalf("readLocked read %p, want the tree of its read at an exact commit position %p", settle.read, settle.first.tree)
	}
	if settle.markdown != "Context.\n" || settle.renderErr != nil {
		t.Fatalf("readLocked rendered %q (%v), want the seeded text", settle.markdown, settle.renderErr)
	}
	if settle.latest.markdown != "Context.\n" {
		t.Fatalf("readLocked read the latest version as %q, want the settled text", settle.latest.markdown)
	}
	if settle.credit.state != settle.state {
		t.Fatalf("readLocked credited room state %p, want the settlement's %p", settle.credit.state, settle.state)
	}
}

// applyStamp stamps into the room the block ids the document lacks, holding the stamp's update
// from the room's persistence until the settlement stores it.
func TestSettlementApplyStampStampsTheBlockIdsTheDocumentLacks(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	owedStamp(t, service, artifactID)

	settle := stageSettlement(t, service, artifactID)
	parent := context.Background()
	step, outcome := settle.take(parent, false)
	requireStageGoesOn(t, "take", step, outcome)
	ctx := openStageTransaction(t, settle, parent)
	step, outcome = settle.readLocked(ctx, parent)
	requireStageGoesOn(t, "readLocked", step, outcome)
	if repairs := pmdoc.BlockIDRepairCount(settle.read); repairs != 1 {
		t.Fatalf("the document the settlement read needs %d block ids, want the one the test left it", repairs)
	}
	step, outcome = settle.applyStamp(ctx)
	// settleOn and not settleStampOnly: nothing moved this room, so the settlement goes on to
	// its repairs rather than ending on the stamp it just wrote.
	requireStageGoesOn(t, "applyStamp", step, outcome)

	if settle.stamp == nil || len(settle.slots) != 1 {
		t.Fatalf("applyStamp wrote %d updates into the room with stamp %v, want the one stamp", len(settle.slots), settle.stamp != nil)
	}
	if repairs := pmdoc.BlockIDRepairCount(settle.reconciled); repairs != 0 {
		t.Fatalf("the stamped tree still needs %d block ids", repairs)
	}
}

// commitStamp commits the stamp of a settlement the document moved under: the stamp is in the
// room and its browsers, so it is stored and committed on its own, and the settlement writes no
// version.
func TestSettlementCommitStampCommitsTheStampAlone(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	owedStamp(t, service, artifactID)
	versions := latestVersionNumber(t, service, artifactID)

	settle := stageSettlement(t, service, artifactID)
	parent := context.Background()
	step, outcome := settle.take(parent, false)
	requireStageGoesOn(t, "take", step, outcome)
	ctx := openStageTransaction(t, settle, parent)
	step, outcome = settle.readLocked(ctx, parent)
	requireStageGoesOn(t, "readLocked", step, outcome)
	// The document moves under the settlement's read, as a live write's slot moves it
	// (openLiveWrite): what moved it owns the settlement from here, and the stamp already in the
	// room is all this one commits.
	state := service.room(artifactID)
	state.mu.Lock()
	state.roomGeneration = service.nextRoomGeneration()
	state.mu.Unlock()
	step, outcome = settle.applyStamp(ctx)
	if step != settleStampOnly || outcome != (settleOutcome{}) {
		t.Fatalf("applyStamp ended at step %d with outcome %+v, want the stamp alone left to commit", step, outcome)
	}

	step, outcome = settle.commitStamp(ctx)
	if step != settleDone || outcome != (settleOutcome{}) {
		t.Fatalf("commitStamp ended at step %d with outcome %+v, want the settlement ended", step, outcome)
	}
	requireNoSuppressedSlots(t, service, artifactID, "after the stamp committed alone")
	if repairs := pmdoc.BlockIDRepairCount(persistedProofTree(t, service.store, artifactID)); repairs != 0 {
		t.Fatalf("the stored document still needs %d block ids after its stamp committed", repairs)
	}
	if number := latestVersionNumber(t, service, artifactID); number != versions {
		t.Fatalf("the stamp that committed alone wrote version %d, want the document left at %d", number, versions)
	}
}

// planRepairs reconciles the document's ask blocks against their rows, which says what the
// document owes each block.
func TestSettlementPlanRepairsReconcilesTheAnsweredAskBlock(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedAnsweredAskBlock(t, service, artifactID)

	settle := stageSettlement(t, service, artifactID)
	parent := context.Background()
	step, outcome := settle.take(parent, false)
	requireStageGoesOn(t, "take", step, outcome)
	ctx := openStageTransaction(t, settle, parent)
	step, outcome = settle.readLocked(ctx, parent)
	requireStageGoesOn(t, "readLocked", step, outcome)
	step, outcome = settle.applyStamp(ctx)
	requireStageGoesOn(t, "applyStamp", step, outcome)
	step, outcome = settle.planRepairs(ctx)
	requireStageGoesOn(t, "planRepairs", step, outcome)

	if len(settle.reconciliation.repairs) != 1 {
		t.Fatalf("planRepairs planned %d repairs, want the answered ask block's one", len(settle.reconciliation.repairs))
	}
	if blockID := settle.reconciliation.repairs[0].blockID; blockID != "ask-block" {
		t.Fatalf("planRepairs planned a repair of block %q, want the document's ask block", blockID)
	}
}

// commitRepairs writes the planned repairs into the room and reads the document again: the
// version is rendered from that later read, which holds the repairs, and the head it records is
// read once every update through it is stored.
func TestSettlementCommitRepairsWritesTheRepairIntoTheRoom(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedAnsweredAskBlock(t, service, artifactID)

	settle := stageSettlement(t, service, artifactID)
	parent := context.Background()
	step, outcome := settle.take(parent, false)
	requireStageGoesOn(t, "take", step, outcome)
	ctx := openStageTransaction(t, settle, parent)
	step, outcome = settle.readLocked(ctx, parent)
	requireStageGoesOn(t, "readLocked", step, outcome)
	step, outcome = settle.applyStamp(ctx)
	requireStageGoesOn(t, "applyStamp", step, outcome)
	step, outcome = settle.planRepairs(ctx)
	requireStageGoesOn(t, "planRepairs", step, outcome)
	step, outcome = settle.commitRepairs(ctx)
	requireStageGoesOn(t, "commitRepairs", step, outcome)

	if len(settle.slots) != 1 {
		t.Fatalf("commitRepairs wrote %d updates into the room, want the one repair", len(settle.slots))
	}
	if settle.versioned == nil || settle.versioned == settle.read {
		t.Fatal("commitRepairs left the version to be rendered from the tree read before the repairs")
	}
	if settle.snapshotCursor <= 0 {
		t.Fatalf("commitRepairs recorded head %d for the version, want the document's", settle.snapshotCursor)
	}
}

// The stages settle a document in the order settleRoomWithin runs them, and the last of them,
// commitVersion, is the stage this test calls directly: the repair the reconciliation plans
// reaches the room, the store and the document's version. Swap two of the stages below and the
// test fails - with the repair planned after the stage that writes it, the settlement writes
// nothing into the room and versions the document unrepaired.
func TestSettlementStagesSettleTheDocumentInOrder(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	want := seedAnsweredAskBlock(t, service, artifactID)

	settle := stageSettlement(t, service, artifactID)
	parent := context.Background()
	step, outcome := settle.take(parent, false)
	requireStageGoesOn(t, "take", step, outcome)
	ctx := openStageTransaction(t, settle, parent)
	step, outcome = settle.readLocked(ctx, parent)
	requireStageGoesOn(t, "readLocked", step, outcome)
	step, outcome = settle.applyStamp(ctx)
	requireStageGoesOn(t, "applyStamp", step, outcome)
	step, outcome = settle.planRepairs(ctx)
	requireStageGoesOn(t, "planRepairs", step, outcome)
	// What each of the two repair stages leaves, asserted between them rather than after both,
	// because that is what holds their order: planRepairs reconciles and writes nothing, and
	// commitRepairs is what puts the repair it planned into the room. Asserted only at the end,
	// the pair passes in either order - run the other way round, commitRepairs finds no
	// reconciliation and writes nothing, and planRepairs then fills the field it no longer reads.
	if len(settle.reconciliation.repairs) != 1 {
		t.Fatalf("planRepairs reconciled %d repairs, want the one the answered ask block needs", len(settle.reconciliation.repairs))
	}
	if len(settle.slots) != 0 {
		t.Fatalf("planRepairs wrote %d updates into the room, want none: commitRepairs writes them", len(settle.slots))
	}
	step, outcome = settle.commitRepairs(ctx)
	requireStageGoesOn(t, "commitRepairs", step, outcome)
	if len(settle.slots) != 1 {
		t.Fatalf("the settlement wrote %d updates into the room, want the one repair its reconciliation planned", len(settle.slots))
	}
	step, outcome = settle.commitVersion(ctx)
	if step != settleDone || outcome != (settleOutcome{}) {
		t.Fatalf("commitVersion ended at step %d with outcome %+v, want the settlement ended", step, outcome)
	}

	requireNoSuppressedSlots(t, service, artifactID, "after the settlement's stages ran")
	waitForDocumentText(t, service, artifactID, want)
	waitForPersistedProofText(t, service.store, artifactID, want)
	requireLatestVersionMarkdown(t, service, artifactID, want)
}

// anchoredStageComment is the comment each row of TestTheStampOnlySettlementRefreshesItsAnchors
// and TestTheBlockIDBackfillAndASettlementBothFinish anchors in its document. One id serves them
// all: each row runs on a database of its own (newTestService).
const anchoredStageComment = "00000000-0000-4000-8000-0000000000e1"

// anchorCommentOn marks quote in the document with the comment anchoredStageComment and inserts
// that comment's row holding the anchor the mark left, as a comment made through the API holds
// it. It answers the block id the anchor names, the block the mark lies in.
func anchorCommentOn(t *testing.T, service *Service, artifactID, quote string) string {
	t.Helper()
	anchored, err := joinedMarkQuote(service, artifactID, MarkSpec{
		Kind: MarkComment, ID: anchoredStageComment, By: model.Actor{Kind: "user", ID: "alice"},
	}, quote, nil)
	if err != nil {
		t.Fatalf("mark the comment's quote: %v", err)
	}
	held := anchored.BlockID
	if held == "" {
		t.Fatal("the mark's create recorded no block id")
	}
	anchor, err := json.Marshal(model.Anchor{
		ArtifactID: artifactID, MarkID: anchoredStageComment, Version: 1, Quote: quote, BlockID: &held,
	})
	if err != nil {
		t.Fatalf("encode the comment's anchor: %v", err)
	}
	if _, err := service.store.Pool.Exec(context.Background(), `
		insert into comments (id, issue_key, author, body, anchor)
		values ($1, 'DOC-1', '{"kind":"user","id":"alice"}', 'Anchored comment', $2)
	`, anchoredStageComment, anchor); err != nil {
		t.Fatalf("insert the anchored comment: %v", err)
	}
	return held
}

// splitKeepingTheBlockID splits the top-level block holding word in two, right before word, with
// both halves under the block's own id and the run holding word, which carries the comment's
// mark, wholly in the second: the repeat peers' merged edits can leave on two blocks until a
// settlement repairs it, with the mark in the half the repair renames.
func splitKeepingTheBlockID(t *testing.T, word string) func(*pmdoc.Node) *pmdoc.Node {
	t.Helper()
	return func(tree *pmdoc.Node) *pmdoc.Node {
		for index, block := range tree.Children {
			var before, after []*pmdoc.Node
			cut := false
			for _, run := range block.Children {
				at := strings.Index(run.Text, word)
				if cut || run.Type != "text" || at < 0 {
					if cut {
						after = append(after, run)
					} else {
						before = append(before, run)
					}
					continue
				}
				cut = true
				if at > 0 {
					before = append(before, &pmdoc.Node{Type: run.Type, Text: run.Text[:at], Marks: run.Marks})
				}
				after = append(after, &pmdoc.Node{Type: run.Type, Text: run.Text[at:], Marks: run.Marks})
			}
			if !cut || len(before) == 0 {
				continue
			}
			halves := make([]*pmdoc.Node, 0, 2)
			for _, children := range [][]*pmdoc.Node{before, after} {
				attrs := pmdoc.Attrs{}
				for key, value := range block.Attrs {
					attrs[key] = value
				}
				halves = append(halves, &pmdoc.Node{Type: block.Type, Attrs: attrs, Children: children})
			}
			// The space the split leaves at the end of the first half, which the browser's split
			// keeps and the renderer would not.
			if last := before[len(before)-1]; last.Type == "text" {
				last.Text = strings.TrimRight(last.Text, " ")
			}
			children := append([]*pmdoc.Node{}, tree.Children[:index]...)
			children = append(children, halves...)
			tree.Children = append(children, tree.Children[index+1:]...)
			return tree
		}
		t.Fatalf("no top-level block holds %q in a run with text before it", word)
		return tree
	}
}

// repeatTheBlockID gives the top-level block holding word the id of the block holding other, so
// the document holds one id on two blocks, which is the repair a stamp makes.
func repeatTheBlockID(t *testing.T, word, other string) func(*pmdoc.Node) *pmdoc.Node {
	t.Helper()
	return func(tree *pmdoc.Node) *pmdoc.Node {
		var repeated string
		for _, block := range tree.Children {
			if id, _ := block.Attrs[pmdoc.BlockIDAttr].(string); strings.Contains(blockRunText(block), other) {
				repeated = id
			}
		}
		if repeated == "" {
			t.Fatalf("no top-level block holding %q carries a block id", other)
		}
		for _, block := range tree.Children {
			if strings.Contains(blockRunText(block), word) {
				block.Attrs[pmdoc.BlockIDAttr] = repeated
				return tree
			}
		}
		t.Fatalf("no top-level block holds %q", word)
		return tree
	}
}

// blockRunText is the text of block's own runs.
func blockRunText(block *pmdoc.Node) string {
	var text strings.Builder
	for _, run := range block.Children {
		text.WriteString(run.Text)
	}
	return text.String()
}

// awaitDurableRoomUpdates waits until every update the room has taken has reached its
// persistence and landed, as settleCurrentGeneration waits before it settles.
func awaitDurableRoomUpdates(t *testing.T, service *Service, artifactID string) {
	t.Helper()
	awaitRoomAppends(t, service, artifactID, "reach persistence", service.waitForPendingUpdates)
	awaitRoomAppends(t, service, artifactID, "become durable", service.waitForDurableAppends)
}

// uploadCommittedNotPublished writes markdown over the whole document in a transaction of its
// own and commits it without publishing it: the store holds the upload, and the room still holds
// the document as it stood, with the marks the upload took out of it
// (TestSettlementBetweenCommitAndPublishWaitsForTheWrite). The write is published when the test
// ends, before the service is shut down.
func uploadCommittedNotPublished(t *testing.T, service *Service, artifactID, markdown string) {
	t.Helper()
	precondition := liveDocumentToken(t, service, artifactID)
	ctx := context.Background()
	tx, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the upload's transaction: %v", err)
	}
	joined, ledger := service.Join(ctx, tx)
	if _, err := service.ReplaceText(joined, artifactID, markdown, model.Actor{Kind: "user", ID: "alice"}, precondition); err != nil {
		tx.Rollback(ctx)
		ledger.Discard()
		t.Fatalf("upload the document: %v", err)
	}
	if err := ledger.commit(ctx); err != nil {
		t.Fatalf("commit the upload: %v", err)
	}
	testcleanup.Add(t, ledger.publish)
}

// commitTheStampAlone runs the stages settleRoomWithin runs before commitStamp and then commits
// the stamp, on the settlement's own ledger with its transaction as the writer, as
// settleRoomWithin sets it: openStageTransaction leaves the writer unset, which would run the
// repair's append at once rather than in the write phase, and the refresh of commitStamp reads
// the store between the two. moved, where the test gives one, moves the document under the
// settlement's read, as a live write's slot does; a test whose document is already moved gives
// none.
func commitTheStampAlone(t *testing.T, service *Service, artifactID string, moved func()) {
	t.Helper()
	settle := stageSettlement(t, service, artifactID)
	parent := context.Background()
	step, outcome := settle.take(parent, false)
	requireStageGoesOn(t, "take", step, outcome)
	ctx := openStageTransaction(t, settle, parent)
	settle.ledger.writer = settle.tx
	step, outcome = settle.readLocked(ctx, parent)
	requireStageGoesOn(t, "readLocked", step, outcome)
	if repairs := pmdoc.BlockIDRepairCount(settle.read); repairs != 1 {
		t.Fatalf("the document the settlement read needs %d block ids repaired, want the one repeat the test left it", repairs)
	}
	if moved != nil {
		moved()
	}
	step, outcome = settle.applyStamp(ctx)
	if step != settleStampOnly || outcome != (settleOutcome{}) {
		t.Fatalf("applyStamp ended at step %d with outcome %+v, want the stamp alone left to commit", step, outcome)
	}
	step, outcome = settle.commitStamp(ctx)
	if step != settleDone || outcome != (settleOutcome{}) {
		t.Fatalf("commitStamp ended at step %d with outcome %+v, want the settlement ended", step, outcome)
	}
	requireNoSuppressedSlots(t, service, artifactID, "after the stamp committed alone")
}

// A settlement that commits its block-id stamp alone, the document having moved under its read,
// refreshes the document's anchors too: no version write of that settlement will, and the spec
// has the settlement refresh once for its burst. It refreshes over the document as the store
// will hold it once its transaction commits - the committed log, the room's updates and the
// repair this transaction queued (committedTree) - and never over the room, which can still hold
// a mark a committed write removed.
func TestTheStampOnlySettlementRefreshesItsAnchors(t *testing.T) {
	t.Parallel()

	t.Run("the repair of a repeat with the mark in the second half", func(t *testing.T) {
		t.Parallel()
		service, artifactID := newTestService(t)
		service.settle = time.Hour
		seedServiceText(t, service, artifactID, "Alpha beta.\n\nOutro.\n")
		settleCurrentGeneration(t, service, artifactID)
		held := anchorCommentOn(t, service, artifactID, "beta")

		// A peer splits the anchored paragraph before the marked words and leaves the
		// paragraph's id on both halves.
		editAsPeer(t, service, artifactID, splitKeepingTheBlockID(t, "beta"))
		awaitDurableRoomUpdates(t, service, artifactID)

		commitTheStampAlone(t, service, artifactID, func() {
			// The document moves under the settlement's read, as a live write's slot moves it
			// (openLiveWrite): the stamp already in the room is all this settlement commits.
			state := service.room(artifactID)
			state.mu.Lock()
			state.roomGeneration = service.nextRoomGeneration()
			state.mu.Unlock()
		})

		stamped := persistedProofTree(t, service.store, artifactID)
		if len(stamped.Children) != 3 {
			t.Fatalf("the stored document holds %d blocks, want the two halves of the split and the paragraph after them", len(stamped.Children))
		}
		first, _ := stamped.Children[0].Attrs[pmdoc.BlockIDAttr].(string)
		later, _ := stamped.Children[1].Attrs[pmdoc.BlockIDAttr].(string)
		if first != held {
			t.Fatalf("the repair left the first half holding %q, want the paragraph's own id %q", first, held)
		}
		if later == "" || later == held {
			t.Fatalf("the repair left the marked half holding %q, want an id of its own", later)
		}
		switch block, cleared := anchorBlockAndClear(t, service, "comments", anchoredStageComment); {
		case block != later:
			t.Errorf("after the stamp committed alone the comment names the block %q, want %q, the half its mark lies in", block, later)
		case cleared != "":
			t.Errorf("after the stamp committed alone the comment records cleared_block_id %q, want none: its mark was found", cleared)
		}
	})

	t.Run("an upload's clear committed and not published while a repeat waits", func(t *testing.T) {
		t.Parallel()
		service, artifactID := newTestService(t)
		service.settle = time.Hour
		seedServiceText(t, service, artifactID, "Alpha beta.\n\nOther.\n\nTail.\n")
		settleCurrentGeneration(t, service, artifactID)
		held := anchorCommentOn(t, service, artifactID, "beta")

		// The repeat the settlement below repairs, on two blocks the upload leaves standing.
		editAsPeer(t, service, artifactID, repeatTheBlockID(t, "Tail.", "Other."))
		awaitDurableRoomUpdates(t, service, artifactID)
		// The upload takes the comment's mark and the block it lay in out of the document, and
		// its refresh clears the anchor's block id.
		uploadCommittedNotPublished(t, service, artifactID, "Other.\n\nTail.\n")
		switch block, cleared := anchorBlockAndClear(t, service, "comments", anchoredStageComment); {
		case block != "":
			t.Fatalf("the upload left the comment naming the block %q, want none", block)
		case cleared != held:
			t.Fatalf("the upload recorded cleared_block_id %q, want %q, the block it took off", cleared, held)
		}

		// The document has moved under the settlement's read already: the upload's write is open
		// until it is published (liveWriter).
		commitTheStampAlone(t, service, artifactID, nil)

		switch block, cleared := anchorBlockAndClear(t, service, "comments", anchoredStageComment); {
		case block != "":
			t.Errorf("after the stamp committed alone the comment names the block %q, want none: the committed upload took its mark out", block)
		case cleared != held:
			t.Errorf("after the stamp committed alone the comment records cleared_block_id %q, want %q", cleared, held)
		}
	})

	t.Run("the block-id backfill in that interval", func(t *testing.T) {
		t.Parallel()
		service, artifactID := newTestService(t)
		service.settle = time.Hour
		seedServiceText(t, service, artifactID, "Alpha beta.\n\nOther.\n\nTail.\n")
		settleCurrentGeneration(t, service, artifactID)
		held := anchorCommentOn(t, service, artifactID, "beta")

		editAsPeer(t, service, artifactID, repeatTheBlockID(t, "Tail.", "Other."))
		awaitDurableRoomUpdates(t, service, artifactID)
		uploadCommittedNotPublished(t, service, artifactID, "Other.\n\nTail.\n")

		requireBackfilledBlockIDs(t, service, artifactID, 1)

		switch block, cleared := anchorBlockAndClear(t, service, "comments", anchoredStageComment); {
		case block != "":
			t.Errorf("after the backfill repaired the repeat the comment names the block %q, want none: the committed upload took its mark out", block)
		case cleared != held:
			t.Errorf("after the backfill repaired the repeat the comment records cleared_block_id %q, want %q", cleared, held)
		}
	})
}

// requireBackfilledBlockIDs runs the block-id backfill over every document and requires it to
// have stamped the document the test names, with no failure of its own.
func requireBackfilledBlockIDs(t *testing.T, service *Service, artifactID string, want int) {
	t.Helper()
	reports, err := service.BackfillBlockIDs(context.Background())
	if err != nil {
		t.Fatalf("run the block id backfill: %v", err)
	}
	for _, report := range reports {
		if report.ArtifactID != artifactID {
			continue
		}
		if report.Err != nil {
			t.Fatalf("the block id backfill reported %v for the document", report.Err)
		}
		if report.Stamped != want {
			t.Fatalf("the block id backfill stamped %d blocks of the document, want %d", report.Stamped, want)
		}
		return
	}
	t.Fatalf("the block id backfill reported nothing for the document")
}
