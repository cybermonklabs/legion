package docs

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

const lostEditDocument = "Alpha paragraph.\n\nBravo paragraph.\n"

var lostEditAgent = model.Actor{Kind: "session", ID: "agent"}

type editInFlight struct {
	service    *Service
	artifactID string
	ctx        context.Context
	tx         pgx.Tx
	ledger     *Ledger
}

func startEditInFlight(t *testing.T, service *Service, artifactID string, ops ...model.EditOp) *editInFlight {
	t.Helper()
	edit := joinEditInFlight(t, service, artifactID)
	if _, err := service.ApplyOps(edit.ctx, artifactID, ops, lostEditAgent, nil); err != nil {
		t.Fatalf("apply agent operations: %v", err)
	}
	return edit
}

func joinEditInFlight(t *testing.T, service *Service, artifactID string) *editInFlight {
	t.Helper()
	ctx := context.Background()
	tx, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin edit transaction: %v", err)
	}
	testcleanup.Add(t, func() { _ = tx.Rollback(context.Background()) })
	if _, _, err := lockArtifactOwner(ctx, tx, artifactID); err != nil {
		t.Fatalf("lock document owner: %v", err)
	}
	joined, ledger := service.Join(ctx, tx)
	testcleanup.Add(t, ledger.Discard)
	return &editInFlight{service: service, artifactID: artifactID, ctx: joined, tx: tx, ledger: ledger}
}

func (e *editInFlight) browserWrites(t *testing.T, edit func(*pmdoc.Node) *pmdoc.Node) {
	t.Helper()
	if err := browserStyleWrite(e.service, e.artifactID, edit, make(chan struct{})); err != nil {
		t.Fatalf("browser write: %v", err)
	}
}

func lostEditService(t *testing.T) (*Service, string) {
	t.Helper()
	return lostEditServiceWith(t, lostEditDocument)
}

func lostEditServiceWith(t *testing.T, markdown string) (*Service, string) {
	t.Helper()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, markdown)
	if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
		t.Fatalf("load the document's room: %v", err)
	}
	return service, artifactID
}

func blockOwnText(node *pmdoc.Node) string {
	own := ""
	for _, child := range node.Children {
		if child.Type == "text" {
			own += child.Text
		}
	}
	return own
}

func withoutTopLevelBlock(text string) func(*pmdoc.Node) *pmdoc.Node {
	return func(tree *pmdoc.Node) *pmdoc.Node {
		out := &pmdoc.Node{Type: tree.Type, Attrs: tree.Attrs}
		for _, child := range tree.Children {
			if blockOwnText(child) == text {
				continue
			}
			out.Children = append(out.Children, child)
		}
		return out
	}
}

func movingTopLevelBlockLast(text string) func(*pmdoc.Node) *pmdoc.Node {
	return func(tree *pmdoc.Node) *pmdoc.Node {
		out := &pmdoc.Node{Type: tree.Type, Attrs: tree.Attrs}
		var moved *pmdoc.Node
		for _, child := range tree.Children {
			if blockOwnText(child) == text {
				moved = child
				continue
			}
			out.Children = append(out.Children, child)
		}
		if moved != nil {
			out.Children = append(out.Children, moved)
		}
		return out
	}
}

func rewritingTopLevelBlock(text, want string) func(*pmdoc.Node) *pmdoc.Node {
	return func(tree *pmdoc.Node) *pmdoc.Node {
		out := &pmdoc.Node{Type: tree.Type, Attrs: tree.Attrs}
		for _, child := range tree.Children {
			if blockOwnText(child) != text {
				out.Children = append(out.Children, child)
				continue
			}
			rewritten := &pmdoc.Node{
				Type:     child.Type,
				Attrs:    child.Attrs,
				Children: []*pmdoc.Node{{Type: "text", Text: want}},
			}
			out.Children = append(out.Children, rewritten)
		}
		return out
	}
}

// If this test fails because it is brittle, delete it.
func TestAnEditIsRefusedWhenAConcurrentChangeRemovesItsTextBeforeTheVersion(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name string
		edit func(*pmdoc.Node) *pmdoc.Node
	}{
		{name: "the browser deletes the paragraph", edit: withoutTopLevelBlock("Alpha paragraph.")},
		{name: "the browser moves the paragraph", edit: movingTopLevelBlockLast("Alpha paragraph.")},
	} {
		t.Run(test.name, func(t *testing.T) {
			service, artifactID := lostEditService(t)
			browser := model.Actor{Kind: "user", ID: "alice"}
			service.addConnection(artifactID, service.nextConnection.Add(1), browser)

			edit := startEditInFlight(t, service, artifactID, model.EditOp{
				Op: "replace", Find: "Alpha paragraph.", With: "Alpha paragraph edited.",
			})
			edit.browserWrites(t, test.edit)

			_, err := service.SnapshotVersion(edit.ctx, artifactID, lostEditAgent)
			var lost *ErrEditLost
			if !errors.As(err, &lost) {
				t.Fatalf("snapshot after the concurrent change = %v, want the edit refused as lost", err)
			}
			if want := []int{0}; !reflect.DeepEqual(lost.Ops, want) {
				t.Fatalf("lost operations = %v, want %v", lost.Ops, want)
			}
			if !reflect.DeepEqual(lost.Participants, []model.Actor{browser}) {
				t.Fatalf("participants = %#v, want the connected browser %v", lost.Participants, browser)
			}
			if !strings.Contains(lost.Error(), "operation 0") {
				t.Fatalf("refusal = %q, want it to name operation 0", lost.Error())
			}

			edit.ledger.Discard()
			if err := edit.tx.Rollback(context.Background()); err != nil {
				t.Fatalf("roll back the refused edit: %v", err)
			}
			var versions int
			if err := service.store.Pool.QueryRow(context.Background(),
				`select count(*) from artifact_versions where artifact_id = $1`, artifactID,
			).Scan(&versions); err != nil {
				t.Fatalf("count versions: %v", err)
			}
			if versions != 1 {
				t.Fatalf("versions = %d, want only the seeded one: a refused edit writes none", versions)
			}
			live, err := service.Text(context.Background(), artifactID)
			if err != nil {
				t.Fatalf("read live document: %v", err)
			}
			if strings.Contains(live, "Alpha paragraph edited.") {
				t.Fatalf("live document = %q, want the refused edit absent from it", live)
			}
		})
	}
}

func TestAnEditThatSurvivesAConcurrentChangeStillReportsSuccess(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name string
		edit func(*pmdoc.Node) *pmdoc.Node
	}{
		{
			name: "a keystroke in the same paragraph",
			edit: rewritingTopLevelBlock("Alpha paragraph.", "Alpha paragraph.!"),
		},
		{
			name: "text removed around the agent's insertion",
			edit: rewritingTopLevelBlock("Alpha paragraph.", "Alpha."),
		},
		{
			name: "a paragraph deleted elsewhere",
			edit: withoutTopLevelBlock("Bravo paragraph."),
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			service, artifactID := lostEditService(t)
			edit := startEditInFlight(t, service, artifactID, model.EditOp{
				Op: "replace", Find: "Alpha paragraph.", With: "Alpha paragraph edited.",
			})
			edit.browserWrites(t, test.edit)

			if _, err := service.SnapshotVersion(edit.ctx, artifactID, lostEditAgent); err != nil {
				t.Fatalf("snapshot a surviving edit: %v", err)
			}
			if err := edit.ledger.writes.Commit(context.Background()); err != nil {
				t.Fatalf("commit a surviving edit: %v", err)
			}
			edit.ledger.publish()
			lost, known := edit.ledger.LostOps(artifactID)
			if !known || len(lost) != 0 {
				t.Fatalf("published verdict = %v (known %t), want no operation lost", lost, known)
			}
			live, err := service.Text(context.Background(), artifactID)
			if err != nil {
				t.Fatalf("read live document: %v", err)
			}
			if !strings.Contains(live, "edited") {
				t.Fatalf("live document = %q, want the agent's insertion in it", live)
			}
		})
	}
}

func TestADeletingOperationIsNeverReportedLost(t *testing.T) {
	t.Parallel()
	service, artifactID := lostEditService(t)
	edit := startEditInFlight(t, service, artifactID, model.EditOp{
		Op: "delete", Find: "Alpha paragraph.",
	})
	edit.browserWrites(t, withoutTopLevelBlock("Alpha paragraph."))

	if _, err := service.SnapshotVersion(edit.ctx, artifactID, lostEditAgent); err != nil {
		t.Fatalf("snapshot a deleting edit met by the same deletion: %v", err)
	}
	if err := edit.ledger.writes.Commit(context.Background()); err != nil {
		t.Fatalf("commit: %v", err)
	}
	edit.ledger.publish()
	if lost, known := edit.ledger.LostOps(artifactID); known && len(lost) > 0 {
		t.Fatalf("published verdict = %v, want a removal never reported lost", lost)
	}
}

func TestAnEditReportsTextTheRoomLostBetweenTheVersionAndThePublish(t *testing.T) {
	t.Parallel()
	service, artifactID := lostEditService(t)
	edit := startEditInFlight(t, service, artifactID, model.EditOp{
		Op: "replace", Find: "Alpha paragraph.", With: "Alpha paragraph edited.",
	})
	version, err := service.SnapshotVersion(edit.ctx, artifactID, lostEditAgent)
	if err != nil {
		t.Fatalf("snapshot the uncontended edit: %v", err)
	}
	if !version.Wrote {
		t.Fatal("snapshot wrote no version, so there is no second window to test")
	}
	if err := edit.ledger.writes.Commit(context.Background()); err != nil {
		t.Fatalf("commit the edit: %v", err)
	}
	edit.browserWrites(t, withoutTopLevelBlock("Alpha paragraph."))
	edit.ledger.publish()

	lost, known := edit.ledger.LostOps(artifactID)
	if !known {
		t.Fatal("no published verdict, want the check to have run")
	}
	if want := []int{0}; !reflect.DeepEqual(lost, want) {
		t.Fatalf("published verdict = %v, want %v: the version carries text the live document no longer has", lost, want)
	}
	live, err := service.Text(context.Background(), artifactID)
	if err != nil {
		t.Fatalf("read live document: %v", err)
	}
	if strings.Contains(live, "Alpha paragraph edited.") {
		t.Fatalf("live document = %q, want the agent's text absent, which is what the verdict reports", live)
	}
}

func TestAnUncontendedEditPublishesAnEmptyLossVerdict(t *testing.T) {
	t.Parallel()
	service, artifactID := lostEditService(t)
	edit := startEditInFlight(t, service, artifactID, model.EditOp{
		Op: "replace", Find: "Alpha paragraph.", With: "Alpha paragraph edited.",
	})
	if _, err := service.SnapshotVersion(edit.ctx, artifactID, lostEditAgent); err != nil {
		t.Fatalf("snapshot: %v", err)
	}
	if err := edit.ledger.writes.Commit(context.Background()); err != nil {
		t.Fatalf("commit: %v", err)
	}
	edit.ledger.publish()
	lost, known := edit.ledger.LostOps(artifactID)
	if !known || len(lost) != 0 {
		t.Fatalf("published verdict = %v (known %t), want an empty verdict", lost, known)
	}
}

// If this test fails because it is brittle, delete it.
func TestAnAcceptedSuggestionIsRefusedWhenAConcurrentChangeRemovesItsText(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name     string
		lateEdit bool
	}{
		{name: "before the version is rendered"},
		{name: "between the version and the publish", lateEdit: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			service, artifactID := lostEditService(t)
			ctx := context.Background()
			if _, err := joinedMarkQuote(service, artifactID, MarkSpec{
				Kind: MarkSuggestion, ID: "s1", By: lostEditAgent,
			}, "Alpha", nil); err != nil {
				t.Fatalf("mark the suggestion: %v", err)
			}

			tx, err := service.store.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin: %v", err)
			}
			defer tx.Rollback(context.Background())
			if _, _, err := lockArtifactOwner(ctx, tx, artifactID); err != nil {
				t.Fatalf("lock owner: %v", err)
			}
			joined, ledger := service.Join(ctx, tx)
			defer ledger.Discard()
			human := model.Actor{Kind: "user", ID: "alice"}
			if _, err := service.AcceptSuggestion(joined, artifactID, "", "s1", "Omega", human); err != nil {
				t.Fatalf("accept the suggestion: %v", err)
			}
			deleteTheParagraph := func() {
				if err := browserStyleWrite(service, artifactID, withoutTopLevelBlock("Alpha paragraph."), make(chan struct{})); err != nil {
					t.Fatalf("browser write: %v", err)
				}
			}

			if !test.lateEdit {
				deleteTheParagraph()
				_, err := service.NamedVersion(joined, artifactID, "Accepted suggestion", human)
				var lost *ErrEditLost
				if !errors.As(err, &lost) {
					t.Fatalf("named version after the concurrent change = %v, want the accept refused", err)
				}
				if lost.Suggestion != "s1" {
					t.Fatalf("refusal names suggestion %q, want %q", lost.Suggestion, "s1")
				}
				if len(lost.Ops) != 0 {
					t.Fatalf("refusal names operations %v, want none: an accept has no operation index", lost.Ops)
				}
				if lost.Rejected || !strings.Contains(lost.Error(), "the accepted suggestion's text") {
					t.Fatalf("refusal says %q (rejected %t), want the accept named and no reject", lost.Error(), lost.Rejected)
				}
				return
			}
			if _, err := service.NamedVersion(joined, artifactID, "Accepted suggestion", human); err != nil {
				t.Fatalf("named version: %v", err)
			}
			if err := ledger.writes.Commit(context.Background()); err != nil {
				t.Fatalf("commit: %v", err)
			}
			deleteTheParagraph()
			ledger.publish()
			lost, known := ledger.LostOps(artifactID)
			if !known || len(lost) == 0 {
				t.Fatalf("published verdict = %v (known %t), want the accept reported lost", lost, known)
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestARejectThatJoinsBlocksAnswersForTheTextItWroteAgain(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name    string
		deletes string
		refused bool
	}{
		{name: "the block that holds the moved text", deletes: "HelloQQ", refused: true},
		{name: "the block the join dropped", deletes: "ZZ world."},
	} {
		t.Run(test.name, func(t *testing.T) {
			service, artifactID := lostEditServiceWith(t, "Intro paragraph.\n\nHelloQQ\n\nZZ world.\n")
			for _, run := range []string{"QQ", "ZZ"} {
				browserMarkWithAttrs(t, service, artifactID, "proofSuggestion", run, testInsertMarkAttrs("ins", "user:bob"))
			}
			browser := model.Actor{Kind: "user", ID: "alice"}
			service.addConnection(artifactID, service.nextConnection.Add(1), browser)

			ctx := context.Background()
			tx, err := service.store.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the reject's transaction: %v", err)
			}
			testcleanup.Add(t, func() { _ = tx.Rollback(context.Background()) })
			if _, _, err := lockArtifactOwner(ctx, tx, artifactID); err != nil {
				t.Fatalf("lock document owner: %v", err)
			}
			joined, ledger := service.Join(ctx, tx)
			testcleanup.Add(t, ledger.Discard)
			if _, err := service.RejectSuggestion(joined, artifactID, "", "ins", lostEditAgent, nil); err != nil {
				t.Fatalf("reject the suggestion: %v", err)
			}
			if text, err := service.Text(joined, artifactID); err != nil || text != "Intro paragraph.\n\nHello world.\n" {
				t.Fatalf("the reject's document = %q, %v; want the two paragraphs joined again", text, err)
			}
			if err := browserStyleWrite(service, artifactID, withoutTopLevelBlock(test.deletes), make(chan struct{})); err != nil {
				t.Fatalf("browser write: %v", err)
			}

			_, err = service.SnapshotVersion(joined, artifactID, lostEditAgent)
			if !test.refused {
				if err != nil {
					t.Fatalf("snapshot after the browser deleted %q = %v, want the reject's version taken: that block holds nothing the reject wrote", test.deletes, err)
				}
				return
			}
			var lost *ErrEditLost
			if !errors.As(err, &lost) {
				t.Fatalf("snapshot after the browser deleted %q = %v, want the reject refused as lost: that block holds the text the reject wrote again", test.deletes, err)
			}
			if !lost.Rejected || lost.Suggestion != "ins" {
				t.Fatalf("refusal names suggestion %q (rejected %t), want the reject of %q", lost.Suggestion, lost.Rejected, "ins")
			}
			if message := lost.Error(); !strings.Contains(message, "rejecting the suggestion") || strings.Contains(message, "accepted") {
				t.Fatalf("refusal says %q, want it to name the reject and no accept", message)
			}
		})
	}
}

func TestARejectHeldToItsBlocksTokenIsJudgedOnTheTreeItWritesAndSettlesAnswerable(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name  string
		stale bool
	}{
		{name: "a block a browser changed after the read", stale: true},
		{name: "a block as the caller read it"},
	} {
		t.Run(test.name, func(t *testing.T) {
			service, artifactID := lostEditServiceWith(t, "Intro paragraph.\n\nHelloQQ\n\nZZ world.\n")
			for _, run := range []string{"QQ", "ZZ"} {
				browserMarkWithAttrs(t, service, artifactID, "proofSuggestion", run, testInsertMarkAttrs("ins", "user:bob"))
			}
			browser := model.Actor{Kind: "user", ID: "alice"}
			service.addConnection(artifactID, service.nextConnection.Add(1), browser)
			var held []model.EditBlockPrecondition
			var hello string
			for _, block := range liveTree(t, service, artifactID).Children {
				own := blockOwnText(block)
				if own != "HelloQQ" && own != "ZZ world." {
					continue
				}
				token, err := nodeToken(block)
				if err != nil || block.ID() == "" {
					t.Fatalf("the block %q: id %q, token error %v; want an id and a token to hold the reject to", own, block.ID(), err)
				}
				held = append(held, model.EditBlockPrecondition{ID: block.ID(), Token: token})
				if own == "HelloQQ" {
					hello = block.ID()
				}
			}
			if len(held) != 2 || hello == "" {
				t.Fatalf("the blocks the suggestion spans = %#v, want HelloQQ and ZZ world.", held)
			}
			if test.stale {
				if err := browserStyleWrite(service, artifactID, replaceRun("Hello", "Howdy"), make(chan struct{})); err != nil {
					t.Fatalf("browser write: %v", err)
				}
			}
			precondition := &model.EditPrecondition{Blocks: held}

			ctx := context.Background()
			tx, err := service.store.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the reject's transaction: %v", err)
			}
			testcleanup.Add(t, func() { _ = tx.Rollback(context.Background()) })
			if _, _, err := lockArtifactOwner(ctx, tx, artifactID); err != nil {
				t.Fatalf("lock document owner: %v", err)
			}
			joined, ledger := service.Join(ctx, tx)
			testcleanup.Add(t, ledger.Discard)
			_, err = service.RejectSuggestion(joined, artifactID, "", "ins", lostEditAgent, precondition)
			if test.stale {
				var failed *ErrPreconditionFailed
				if !errors.As(err, &failed) || len(failed.Mismatches) != 1 || failed.Mismatches[0].BlockID != hello ||
					failed.Mismatches[0].Current == nil || *failed.Mismatches[0].Current == held[0].Token {
					t.Fatalf("the reject held to the blocks' tokens before the browser changed one = %v (%#v), want the reject refused naming block %q at the token it carries now", err, failed, hello)
				}
				if text, err := service.Text(joined, artifactID); err != nil || text != "Intro paragraph.\n\nHowdyQQ\n\nZZ world.\n" {
					t.Fatalf("the document after the refused reject = %q, %v; want the suggestion's words kept in the browser's text", text, err)
				}
				if kind, err := service.SuggestionKind(joined, artifactID, "ins"); err != nil || kind != "insert" {
					t.Fatalf("the suggestion's mark after the refused reject = %q, %v; want the insert's mark kept", kind, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("the reject held to the tokens the blocks carry = %v, want it written", err)
			}
			if err := browserStyleWrite(service, artifactID, withoutTopLevelBlock("HelloQQ"), make(chan struct{})); err != nil {
				t.Fatalf("browser write: %v", err)
			}
			_, err = service.SettleVersion(joined, artifactID, lostEditAgent)
			var lost *ErrEditLost
			if !errors.As(err, &lost) || !lost.Rejected || lost.Suggestion != "ins" {
				t.Fatalf("the settled version after the browser deleted the block holding the reject's text = %v, want the reject's settled version refused as lost, naming the reject of %q", err, "ins")
			}
		})
	}
}

func TestABatchNamesOnlyTheOperationsWhoseTextWentMissing(t *testing.T) {
	t.Parallel()
	service, artifactID := lostEditService(t)
	edit := startEditInFlight(t, service, artifactID,
		model.EditOp{Op: "replace", Find: "Alpha paragraph.", With: "Alpha paragraph edited."},
		model.EditOp{Op: "replace", Find: "Bravo paragraph.", With: "Bravo paragraph edited."},
	)
	edit.browserWrites(t, withoutTopLevelBlock("Bravo paragraph."))

	_, err := service.SnapshotVersion(edit.ctx, artifactID, lostEditAgent)
	var lost *ErrEditLost
	if !errors.As(err, &lost) {
		t.Fatalf("snapshot = %v, want the batch refused", err)
	}
	if want := []int{1}; !reflect.DeepEqual(lost.Ops, want) {
		t.Fatalf("lost operations = %v, want %v: only the second operation's paragraph went", lost.Ops, want)
	}
}

func TestAnEditAfterItsForkIsRebuiltIsRefusedWhenItsTextIsLost(t *testing.T) {
	t.Parallel()
	service, artifactID := lostEditService(t)
	browser := model.Actor{Kind: "user", ID: "alice"}
	service.addConnection(artifactID, service.nextConnection.Add(1), browser)
	edit := startEditInFlight(t, service, artifactID, model.EditOp{
		Op: "replace", Find: "Alpha paragraph.", With: "Alpha paragraph edited.",
	})
	heavy := model.Actor{Kind: "user", ID: "s" + strings.Repeat("a", maxAnchorBytes)}
	if _, err := service.MarkQuote(edit.ctx, artifactID, MarkSpec{Kind: MarkComment, ID: "c-heavy", By: heavy}, "Bravo", nil); !errors.Is(err, ErrDocumentTooLarge) {
		t.Fatalf("the heavy mark answered %v, want the growth refusal that abandons the fork", err)
	}
	write := joinedLiveWrite(edit.ctx, artifactID)
	if write == nil || write.fork != nil || len(write.updates) == 0 {
		t.Fatal("the refused mark left the transaction a fork, or no update of its own, so nothing here is rebuilt")
	}
	if _, err := service.ApplyOps(edit.ctx, artifactID, []model.EditOp{{
		Op: "replace", Find: "Bravo paragraph.", With: "Bravo paragraph edited.",
	}}, lostEditAgent, nil); err != nil {
		t.Fatalf("the edit after the rebuild: %v", err)
	}
	if write.fork == nil || write.fork.ClientID() != write.clientID {
		t.Fatal("the write does not name the client ID its rebuilt fork authors items under")
	}
	edit.browserWrites(t, withoutTopLevelBlock("Bravo paragraph."))

	_, err := service.SnapshotVersion(edit.ctx, artifactID, lostEditAgent)
	var lost *ErrEditLost
	if !errors.As(err, &lost) {
		t.Fatalf("snapshot = %v, want the edit made after the rebuild refused as lost", err)
	}
}

func TestABatchAnswersForTheBlocksItsUpdateRewroteInPassing(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name    string
		ops     []model.EditOp
		deletes string
		gone    string
	}{
		{
			name: "an insert above the edited paragraph",
			ops: []model.EditOp{
				{Op: "insert", Before: "start", Markdown: "Zero paragraph.\n"},
				{Op: "replace", Find: "Charlie paragraph.", With: "Charlie paragraph edited."},
			},
			deletes: "Bravo paragraph.",
			gone:    "Alpha paragraph.",
		},
		{
			name: "a delete above the edited paragraph",
			ops: []model.EditOp{
				{Op: "delete", Find: "Alpha paragraph."},
				{Op: "replace", Find: "Charlie paragraph.", With: "Charlie paragraph edited."},
			},
			deletes: "Alpha paragraph.",
			gone:    "Bravo paragraph.",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			service, artifactID := newTestService(t)
			service.settle = time.Hour
			seedServiceText(t, service, artifactID, "Alpha paragraph.\n\nBravo paragraph.\n\nCharlie paragraph.\n")
			if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
				t.Fatalf("load the document's room: %v", err)
			}
			edit := startEditInFlight(t, service, artifactID, test.ops...)
			edit.browserWrites(t, withoutTopLevelBlock(test.deletes))

			_, err := service.SnapshotVersion(edit.ctx, artifactID, lostEditAgent)
			var lost *ErrEditLost
			if !errors.As(err, &lost) {
				t.Fatalf("snapshot = %v, want the batch refused: its own update rewrote %q, and the browser's deletion took it", err, test.gone)
			}
			if len(lost.Ops) == 0 {
				t.Fatalf("refusal names no operation: %v", lost)
			}

			edit.ledger.Discard()
			if err := edit.tx.Rollback(context.Background()); err != nil {
				t.Fatalf("roll back: %v", err)
			}
			live, err := service.Text(context.Background(), artifactID)
			if err != nil {
				t.Fatalf("read live document: %v", err)
			}
			if !strings.Contains(live, test.gone) {
				t.Fatalf("live document = %q, want %q still in it", live, test.gone)
			}
		})
	}
}

func TestAnEditThatInsertsNothingStillReachesAVerdict(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name string
		op   model.EditOp
	}{
		{name: "a delete", op: model.EditOp{Op: "delete", Find: "Alpha paragraph."}},
		{name: "a shortening replace", op: model.EditOp{Op: "replace", Find: "Alpha paragraph.", With: "Alpha"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			service, artifactID := lostEditService(t)
			edit := startEditInFlight(t, service, artifactID, test.op)
			if _, err := service.SnapshotVersion(edit.ctx, artifactID, lostEditAgent); err != nil {
				t.Fatalf("snapshot: %v", err)
			}
			if err := edit.ledger.writes.Commit(context.Background()); err != nil {
				t.Fatalf("commit: %v", err)
			}
			edit.ledger.publish()
			lost, known := edit.ledger.LostOps(artifactID)
			if !known {
				t.Fatalf("no verdict for %s, want the empty one: it inserted nothing to lose", test.name)
			}
			if len(lost) != 0 {
				t.Fatalf("verdict = %v, want nothing lost", lost)
			}
		})
	}
}

func TestAnOperationRefusedAfterItWroteTextAnswersForThatTextInTheWritesLossVerdict(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		earlier bool
		browse  bool
	}{
		{name: "the write's one operation"},
		{name: "after an operation the version holds", earlier: true},
		{name: "after an operation the version holds, with a browser's change before the version", earlier: true, browse: true},
	} {
		for _, room := range []string{"warm", "cold"} {
			if row.browse && room == "cold" {
				continue
			}
			t.Run(row.name+" in a "+room+" room", func(t *testing.T) {
				service, id := lostEditService(t)
				if room == "cold" {
					closeDocumentRoom(t, service, id)
				}
				versions, _ := documentRowCounts(t, service, id)
				edit := joinEditInFlight(t, service, id)
				if row.earlier {
					if _, err := service.ApplyOps(edit.ctx, id, []model.EditOp{{
						Op: "replace", Find: "Alpha paragraph.", With: "Alpha paragraph edited.",
					}}, lostEditAgent, nil); err != nil {
						t.Fatalf("apply the earlier operation: %v", err)
					}
				}
				_, err := service.ApplyOps(edit.ctx, id, []model.EditOp{insertRefusedAfterItsText}, lostEditAgent, nil)
				var invalid *ErrInvalidCICheck
				if !errors.As(err, &invalid) || invalid.BlockID != "refused-check" || invalid.Attribute != "ci_check" {
					t.Fatalf("the insert of a check naming ci-ok answered %v, want the written tree's ci_check refusal", err)
				}
				if row.browse {
					edit.browserWrites(t, withoutTopLevelBlock("Bravo paragraph."))
				}
				if row.earlier {
					version, err := service.SnapshotVersion(edit.ctx, id, lostEditAgent)
					switch {
					case row.browse && (!errors.Is(err, errForkReleased) || version.Wrote):
						t.Fatalf("snapshot after the browser's change = %+v, %v; want %v and no version: the refused operation released the fork and the room moved past its point", version, err, errForkReleased)
					case !row.browse && (err != nil || !version.Wrote):
						t.Fatalf("snapshot = %+v, %v; want the earlier operation's version written", version, err)
					}
				}
				if err := edit.ledger.Commit(context.Background()); err != nil {
					t.Fatalf("commit the write: %v", err)
				}
				if lost, known := edit.ledger.LostOps(id); !known || !reflect.DeepEqual(lost, []int{0}) {
					t.Errorf("published verdict = %v (known %t), want [0]: the refused operation's text is in no stored state", lost, known)
				}
				wantVersions := versions
				if row.earlier && !row.browse {
					wantVersions++
				}
				if got, _ := documentRowCounts(t, service, id); got != wantVersions {
					t.Errorf("the write left %d versions, want %d", got, wantVersions)
				}
				live, err := service.Text(context.Background(), id)
				if err != nil || strings.Contains(live, "The refused check's text.") || strings.Contains(live, "Alpha paragraph edited.") != row.earlier || row.browse && strings.Contains(live, "Bravo paragraph.") {
					t.Errorf("document after the write = %q (%v), want the earlier operation's text alone, where there is one", live, err)
				}
			})
		}
	}
}

var insertRefusedAfterItsText = model.EditOp{
	Op: "insert", After: "end",
	Markdown: ":::check{#refused-check negative_control=\"Break the build and watch the run fail.\" ci_check=\"ci-ok\"}\nThe refused check's text.\n:::\n",
}

func documentRowCounts(t *testing.T, service *Service, id string) (versions, updates int) {
	t.Helper()
	if err := service.store.Pool.QueryRow(context.Background(), `
		select (select count(*) from artifact_versions where artifact_id = $1),
		       (select count(*) from doc_updates where artifact_id = $1)
	`, id).Scan(&versions, &updates); err != nil {
		t.Fatalf("count the document's versions and updates: %v", err)
	}
	return versions, updates
}
