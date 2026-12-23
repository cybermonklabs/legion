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
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/poolguard"
)

// A settlement's stages run one at a time here, each over a live service and its PostgreSQL: a
// stage reads the room's live instance and writes through a transaction holding the document's
// owner row, so none of them can be called without the stages before it having run
// (settleRoomWithin). The helpers below run the stages before the one a test drives exactly as
// settleRoomWithin runs them.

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
	ctx := withRoomCursor(poolguard.WithTransactionTracking(withLedger(parent, ledger)), settle.cursor)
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
				halves = append(halves, &pmdoc.Node{Type: block.Type, Attrs: block.Attrs, Children: children})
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
			if id := block.ID(); strings.Contains(blockRunText(block), other) {
				repeated = id
			}
		}
		if repeated == "" {
			t.Fatalf("no top-level block holding %q carries a block id", other)
		}
		for _, block := range tree.Children {
			if strings.Contains(blockRunText(block), word) {
				block.SetID(repeated)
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
		_ = tx.Rollback(ctx)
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
		first := stamped.Children[0].ID()
		later := stamped.Children[1].ID()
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
