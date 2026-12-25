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

func requireStageGoesOn(t *testing.T, stage string, step settleStep, outcome settleOutcome) {
	t.Helper()
	if step != settleOn {
		t.Fatalf("%s ended the settlement with outcome %+v", stage, outcome)
	}
}

const anchoredStageComment = "00000000-0000-4000-8000-0000000000e1"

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

func blockRunText(block *pmdoc.Node) string {
	var text strings.Builder
	for _, run := range block.Children {
		text.WriteString(run.Text)
	}
	return text.String()
}

func awaitDurableRoomUpdates(t *testing.T, service *Service, artifactID string) {
	t.Helper()
	awaitRoomAppends(t, service, artifactID, "reach persistence", service.waitForPendingUpdates)
	awaitRoomAppends(t, service, artifactID, "become durable", service.waitForDurableAppends)
}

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

func TestTheStampOnlySettlementRefreshesItsAnchors(t *testing.T) {
	t.Parallel()

	t.Run("the repair of a repeat with the mark in the second half", func(t *testing.T) {
		t.Parallel()
		service, artifactID := newTestService(t)
		service.settle = time.Hour
		seedServiceText(t, service, artifactID, "Alpha beta.\n\nOutro.\n")
		settleCurrentGeneration(t, service, artifactID)
		held := anchorCommentOn(t, service, artifactID, "beta")

		editAsPeer(t, service, artifactID, splitKeepingTheBlockID(t, "beta"))
		awaitDurableRoomUpdates(t, service, artifactID)

		commitTheStampAlone(t, service, artifactID, func() {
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

		editAsPeer(t, service, artifactID, repeatTheBlockID(t, "Tail.", "Other."))
		awaitDurableRoomUpdates(t, service, artifactID)
		uploadCommittedNotPublished(t, service, artifactID, "Other.\n\nTail.\n")
		switch block, cleared := anchorBlockAndClear(t, service, "comments", anchoredStageComment); {
		case block != "":
			t.Fatalf("the upload left the comment naming the block %q, want none", block)
		case cleared != held:
			t.Fatalf("the upload recorded cleared_block_id %q, want %q, the block it took off", cleared, held)
		}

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
