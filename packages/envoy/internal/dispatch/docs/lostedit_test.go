package docs

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

const lostEditDocument = "Alpha paragraph.\n\nBravo paragraph.\n"

var lostEditAgent = model.Actor{Kind: "session", ID: "agent"}

// editInFlight is one agent edit held open between the operations and the version render, the
// window a browser's concurrent change merges into (LEGION-269's first window). The browser write
// is driven explicitly rather than raced: the version's capture checks the transaction's fork
// against everything the room committed since the fork's read, so a write made at any point before
// that lands in the same check.
type editInFlight struct {
	service    *Service
	artifactID string
	ctx        context.Context
	tx         pgx.Tx
	ledger     *Ledger
}

func startEditInFlight(t *testing.T, service *Service, artifactID string, ops ...model.EditOp) *editInFlight {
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
	if _, err := service.ApplyOps(joined, artifactID, ops, lostEditAgent, nil); err != nil {
		t.Fatalf("apply agent operations: %v", err)
	}
	return &editInFlight{service: service, artifactID: artifactID, ctx: joined, tx: tx, ledger: ledger}
}

// browserWrites applies edit to the room exactly as a connected browser's update does, while the
// agent's transaction is open.
func (e *editInFlight) browserWrites(t *testing.T, edit func(*pmdoc.Node) *pmdoc.Node) {
	t.Helper()
	if err := browserStyleWrite(e.service, e.artifactID, edit, make(chan struct{})); err != nil {
		t.Fatalf("browser write: %v", err)
	}
}

// lostEditService is a document a browser has open: its room is loaded, which is where a
// browser's edits land while an agent's write is in flight.
func lostEditService(t *testing.T) (*Service, string) {
	t.Helper()
	return lostEditServiceWith(t, lostEditDocument)
}

// lostEditServiceWith is lostEditService holding markdown.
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

// withoutTopLevelBlock removes the top-level block whose own text is text, which is what a
// browser's paragraph deletion writes.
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

// movingTopLevelBlockLast relocates the top-level block whose own text is text to the document's
// end, which pmdoc.Update writes as an in-place rewrite of the elements it passes.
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

// rewritingTopLevelBlock replaces the own text of the top-level block whose text is text, which is
// what a keystroke in that paragraph writes.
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

// An edit whose text a concurrent browser change removes before the edit's version is rendered is
// refused rather than reported applied: the merge annihilates the change, the version would record
// the browser's document while naming the agent as its author, and the agent would move on
// believing its edit landed (LEGION-269).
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

			// The refused transaction leaves nothing: no version, and the document the browser
			// wrote stands.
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

// A concurrent change the merge does not annihilate leaves the edit reported exactly as before:
// text typed into the same paragraph, text removed around the agent's own insertion, and a
// deletion elsewhere in the document all merge with it.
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
			if err := edit.ledger.commit(context.Background()); err != nil {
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

// An operation whose only change is a removal inserts nothing a concurrent deletion could undo, so
// a browser deleting the same paragraph never refuses it.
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
	if err := edit.ledger.commit(context.Background()); err != nil {
		t.Fatalf("commit: %v", err)
	}
	edit.ledger.publish()
	if lost, known := edit.ledger.LostOps(artifactID); known && len(lost) > 0 {
		t.Fatalf("published verdict = %v, want a removal never reported lost", lost)
	}
}

// A concurrent change that lands after the version is rendered and before the committed write
// reaches the room cannot be rolled back: the update is durable and the version written. The edit
// reports it instead, so the agent learns the live document does not carry its change
// (LEGION-269's second window).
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
	if err := edit.ledger.commit(context.Background()); err != nil {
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

// Nothing concurrent, nothing lost: the uncontended edit reaches a verdict of its own rather than
// leaving the caller unable to tell survival from an unanswered check.
func TestAnUncontendedEditPublishesAnEmptyLossVerdict(t *testing.T) {
	t.Parallel()
	service, artifactID := lostEditService(t)
	edit := startEditInFlight(t, service, artifactID, model.EditOp{
		Op: "replace", Find: "Alpha paragraph.", With: "Alpha paragraph edited.",
	})
	if _, err := service.SnapshotVersion(edit.ctx, artifactID, lostEditAgent); err != nil {
		t.Fatalf("snapshot: %v", err)
	}
	if err := edit.ledger.commit(context.Background()); err != nil {
		t.Fatalf("commit: %v", err)
	}
	edit.ledger.publish()
	lost, known := edit.ledger.LostOps(artifactID)
	if !known || len(lost) != 0 {
		t.Fatalf("published verdict = %v (known %t), want an empty verdict", lost, known)
	}
}

// Accepting a suggestion writes the document the same way an edit does and loses its text the
// same way. It has no operation index, so its refusal names the suggestion, as an accept and not a
// reject, and a loss in the second window reports on the accept rather than on an operation.
//
// Control: the accept's write recorded as a reject's (applySuggestion passing rejected true to
// recordInsertedText) fails the first row at its "want the accept named" assertion.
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
			if err := service.AcceptSuggestion(joined, artifactID, "s1", "Omega", human); err != nil {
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
			if err := ledger.commit(context.Background()); err != nil {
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

// A reject that joins the blocks an insert split writes text again: its update keeps the left
// block's element and writes the right block's text into it under the write's client ID. A browser
// that deletes that block before the reject's version is rendered takes text the reject wrote, so
// the capture is refused, and the refusal names the suggestion as rejected. A browser that deletes
// the block the join dropped takes nothing the reject wrote, and the version is taken.
//
// Control: the reject's write recorded as an accept's (applySuggestion passing rejected false to
// recordInsertedText) still refuses the first case, but its refusal says rejected false and names
// the accepted suggestion's text, and the row fails at its "want the reject of" assertion.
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
			if err := service.RejectSuggestion(joined, artifactID, "ins", lostEditAgent); err != nil {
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

// A batch of several operations names the ones that went, not the batch: the refusal is
// all-or-nothing, but the caller has to know which of its operations the document lost.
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

// An operation that abandons its change leaves the write its earlier updates (liveOperation.
// abandon), and the operations after it speculate with those updates as priors
// (speculateOperation). The lost-write check finds what a batch inserted by the write's client
// ID (recordInsertedText), so an edit made after such an abandon must still be found under the
// ID the write authors by: a browser that removes that edit's text before the version is
// rendered has the edit refused, not reported applied.
func TestAnEditAfterItsForkIsRebuiltIsRefusedWhenItsTextIsLost(t *testing.T) {
	t.Parallel()
	service, artifactID := lostEditService(t)
	browser := model.Actor{Kind: "user", ID: "alice"}
	service.addConnection(artifactID, service.nextConnection.Add(1), browser)
	edit := startEditInFlight(t, service, artifactID, model.EditOp{
		Op: "replace", Find: "Alpha paragraph.", With: "Alpha paragraph edited.",
	})
	write := joinedLiveWrite(edit.ctx, artifactID)
	if write == nil || len(write.updates) == 0 {
		t.Fatal("the first edit recorded no update to retain through the rebuild")
	}
	priorUpdates := append([][]byte(nil), write.updates...)
	// A panic after a real speculative mark takes the production abandon path. It retains
	// the earlier update and forces the next operation to rebuild the write's stored state.
	const marker = "abandon the speculative mark after its mutation"
	mutated := false
	service.SetAfterSpeculativeMutationForTest(func() {
		mutated = true
		panic(marker)
	})
	_, panicErr := service.MarkQuote(edit.ctx, artifactID, MarkSpec{Kind: MarkComment, ID: "c-abandoned", By: lostEditAgent}, "Bravo", nil)
	service.SetAfterSpeculativeMutationForTest(nil)
	if !mutated || panicErr == nil || !strings.Contains(panicErr.Error(), marker) {
		t.Fatalf("the speculative mark answered %v after mutation=%t, want its post-mutation panic", panicErr, mutated)
	}
	if write.replayed != len(priorUpdates) || !reflect.DeepEqual(write.updates, priorUpdates) {
		t.Fatal("the abandon did not retain the prior updates at its replay boundary")
	}
	rebuilt, err := service.writeDocument(edit.ctx, write)
	if err != nil {
		t.Fatalf("rebuild the abandoned write: %v", err)
	}
	if rebuilt != write.storedState || write.storedStateCause != storedStateAbandoned {
		t.Fatal("the next operation did not take the production abandoned-state rebuild path")
	}
	prior, err := treeOfUnshared(rebuilt)
	if err != nil {
		t.Fatal(err)
	}
	markdown, err := documentMarkdownValid(prior)
	if err != nil || !strings.Contains(markdown, "Alpha paragraph edited.") {
		t.Fatalf("the rebuild lost the prior edit: markdown=%q error=%v", markdown, err)
	}
	if _, _, found := pmdoc.FindMark(prior.Node(), string(MarkComment), "c-abandoned"); found {
		t.Fatal("the rebuild kept the abandoned mark")
	}
	client := write.clientID
	since := rebuilt.StateVector()[client]
	if _, err := service.ApplyOps(edit.ctx, artifactID, []model.EditOp{{
		Op: "replace", Find: "Bravo paragraph.", With: "Bravo paragraph edited.",
	}}, lostEditAgent, nil); err != nil {
		t.Fatalf("the edit after the rebuild: %v", err)
	}
	if write.loss == nil || write.loss.client != client || write.loss.since != since {
		t.Fatal("the later edit's loss record does not use the rebuilt write's client and clock")
	}
	var authored pmdoc.AuthoredText
	if _, _, err := service.speculateOperation(write, rebuilt, func(txn *crdt.Transaction) error {
		var err error
		authored, err = pmdoc.AuthoredTextRuns(txn.GetXmlFragment(fragmentName), client, since, nil)
		return err
	}); err != nil {
		t.Fatalf("read the later edit's authored text: %v", err)
	}
	if len(authored) == 0 || !reflect.DeepEqual(authored, write.loss.inserted) {
		t.Fatalf("the loss record holds %v, want the rebuilt client's actual authored text %v", write.loss.inserted, authored)
	}
	// The browser removes, in the room, the paragraph the edit after the rebuild rewrote.
	edit.browserWrites(t, withoutTopLevelBlock("Bravo paragraph."))

	_, err = service.SnapshotVersion(edit.ctx, artifactID, lostEditAgent)
	var lost *ErrEditLost
	if !errors.As(err, &lost) {
		t.Fatalf("snapshot = %v, want the edit made after the rebuild refused as lost", err)
	}
}

// Inserting or deleting above a kept paragraph preserves its Yjs items. A concurrent browser
// deletion can then land beside the batch without removing text the batch authored: both
// operations succeed, one version is written, and the kept paragraph retains its characters.
func TestABatchKeepsShiftedItemsWhileAConcurrentDeletionLandsBesideIt(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name    string
		ops     []model.EditOp
		deletes string
		kept    string
		stored  string
	}{
		{
			name: "an insert above the edited paragraph",
			ops: []model.EditOp{
				{Op: "insert", Before: "start", Markdown: "Zero paragraph.\n"},
				{Op: "replace", Find: "Charlie paragraph.", With: "Charlie paragraph edited."},
			},
			deletes: "Bravo paragraph.",
			kept:    "Alpha paragraph.",
			stored:  "Zero paragraph.\n\nAlpha paragraph.\n\nCharlie paragraph edited.\n",
		},
		{
			name: "a delete above the edited paragraph",
			ops: []model.EditOp{
				{Op: "delete", Find: "Alpha paragraph."},
				{Op: "replace", Find: "Charlie paragraph.", With: "Charlie paragraph edited."},
			},
			deletes: "Alpha paragraph.",
			kept:    "Bravo paragraph.",
			stored:  "Bravo paragraph.\n\nCharlie paragraph edited.\n",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			service, artifactID := newTestService(t)
			service.settle = time.Hour
			seedServiceText(t, service, artifactID, "Alpha paragraph.\n\nBravo paragraph.\n\nCharlie paragraph.\n")
			if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
				t.Fatalf("load the document's room: %v", err)
			}
			if versions := specVersions(t, service.store, artifactID); versions != 1 {
				t.Fatalf("the fixture has %d versions, want only its seeded version", versions)
			}
			kept := ""
			for _, block := range liveTree(t, service, artifactID).Children {
				if blockOwnText(block) == test.kept {
					kept = block.ID()
					break
				}
			}
			if kept == "" {
				t.Fatalf("the fixture has no kept paragraph %q", test.kept)
			}
			items := lossTextItems(t, service.srv.GetDoc(artifactID), kept)
			if len(items) == 0 {
				t.Fatal("the kept paragraph has no character identities to preserve")
			}
			edit := startEditInFlight(t, service, artifactID, test.ops...)
			edit.browserWrites(t, withoutTopLevelBlock(test.deletes))
			version, err := service.SnapshotVersion(edit.ctx, artifactID, lostEditAgent)
			if err != nil || !version.Wrote {
				t.Fatalf("snapshot = %+v, error %v; want the batch to write one version", version, err)
			}
			if err := edit.ledger.Commit(context.Background()); err != nil {
				t.Fatalf("commit the batch: %v", err)
			}
			waitForLandedAppends(t, service, artifactID)
			if lost, known := edit.ledger.LostOps(artifactID); !known || len(lost) != 0 {
				t.Fatalf("lost operations = %v, known=%t; want an empty loss verdict", lost, known)
			}
			if versions := specVersions(t, service.store, artifactID); versions != 2 {
				t.Fatalf("the batch left %d versions, want exactly one new version after the seeded one", versions)
			}
			stored, err := service.storedTree(context.Background(), artifactID)
			if err != nil {
				t.Fatalf("read the stored document: %v", err)
			}
			markdown, err := documentMarkdown(stored)
			if err != nil || markdown != test.stored {
				t.Fatalf("stored document = %q, error %v; want %q", markdown, err, test.stored)
			}
			if after := lossTextItems(t, service.srv.GetDoc(artifactID), kept); !reflect.DeepEqual(after, items) {
				t.Fatalf("the batch changed kept character identities: before %v, after %v", items, after)
			}
		})
	}
}

// An edit that inserts nothing - a delete, a replace that only shortens, a retype - has nothing a
// concurrent change could remove, so it reaches the empty verdict. Only a publish that failed
// leaves none, so the caller can always tell survival from an unanswered check.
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
			if err := edit.ledger.commit(context.Background()); err != nil {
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

// lossTextItems records the live character identities of one block, from an atomic copy of the
// document. Equal words reinserted under new clocks do not satisfy this assertion.
func lossTextItems(t *testing.T, doc *crdt.Doc, blockID string) map[crdt.ClientID][]pmdoc.ClockRun {
	t.Helper()
	copy := newDocumentCopy()
	defer copy.Destroy()
	if err := crdt.ApplyUpdateV1(copy, crdt.EncodeStateAsUpdateV1(doc, nil), nil); err != nil {
		t.Fatal(err)
	}
	items := map[crdt.ClientID][]pmdoc.ClockRun{}
	for client := range copy.StateVector() {
		runs, err := pmdoc.AuthoredTextRuns(copy.GetXmlFragment(fragmentName), client, 0, map[string]struct{}{blockID: {}})
		if err != nil {
			t.Fatal(err)
		}
		if len(runs[blockID]) > 0 {
			items[client] = runs[blockID]
		}
	}
	return items
}

// Both update paths answer for text they actually author. The incremental path loses its
// replacement; the whole-update fallback can also lose text it rewrote in passing. Refusal keeps
// the protected paragraph's original Yjs characters and writes no version.
func TestABatchAnswersForTheTextItsIncrementalAndWholeUpdatesActuallyWrite(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"incremental", "whole update"} {
		for _, test := range []struct {
			name      string
			ops       []model.EditOp
			protected string
		}{
			{
				name: "an insert above the edited paragraph",
				ops: []model.EditOp{
					{Op: "insert", Before: "start", Markdown: "Zero paragraph.\n"},
					{Op: "replace", Find: "Charlie paragraph.", With: "Charlie paragraph edited."},
				},
				protected: "Alpha paragraph.",
			},
			{
				name: "a delete above the edited paragraph",
				ops: []model.EditOp{
					{Op: "delete", Find: "Alpha paragraph."},
					{Op: "replace", Find: "Charlie paragraph.", With: "Charlie paragraph edited."},
				},
				protected: "Bravo paragraph.",
			},
		} {
			t.Run(path+"/"+test.name, func(t *testing.T) {
				service, artifactID := newTestService(t)
				service.settle = time.Hour
				whole := path == "whole update"
				markdown := "Alpha paragraph.\n\nBravo paragraph.\n\nCharlie paragraph.\n"
				if whole {
					markdown += "\n```\nDiscard this block.\n```\n"
				}
				seedServiceText(t, service, artifactID, markdown)
				if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
					t.Fatal(err)
				}
				ops := append([]model.EditOp(nil), test.ops...)
				if whole {
					tail := liveTree(t, service, artifactID).Children[3].ID()
					if err := service.srv.Apply(context.Background(), artifactID, func(doc *crdt.Doc, transact func(func(*crdt.Transaction))) {
						element := doc.GetXmlFragment(fragmentName).Children()[3].(*crdt.YXmlElement)
						text := element.Children()[0].(*crdt.YXmlText)
						transact(func(txn *crdt.Transaction) { text.InsertEmbed(txn, 0, "embedded ", nil) })
					}); err != nil {
						t.Fatal(err)
					}
					// Removing the flagged code block lets the fallback write a readable tree.
					ops = append([]model.EditOp{{Op: "delete", Block: tail}}, ops...)
				}
				var protected, collateral string
				for _, block := range liveTree(t, service, artifactID).Children {
					if blockOwnText(block) == test.protected {
						protected = block.ID()
					}
					if blockOwnText(block) == "Bravo paragraph." {
						collateral = block.ID()
					}
				}
				if protected == "" || collateral == "" {
					t.Fatal("the fixture did not identify its protected and collateral paragraphs")
				}
				live := service.srv.GetDoc(artifactID)
				items := lossTextItems(t, live, protected)
				versions := specVersions(t, service.store, artifactID)
				edit := startEditInFlight(t, service, artifactID, ops...)
				write := joinedLiveWrite(edit.ctx, artifactID)
				if whole && (write.loss == nil || len(write.loss.inserted[collateral]) == 0) {
					t.Fatal("the whole-update fallback did not record the text it authored in passing")
				}
				if !whole {
					copy := newDocumentCopy()
					defer copy.Destroy()
					if err := crdt.ApplyUpdateV1(copy, crdt.EncodeStateAsUpdateV1(live, nil), nil); err != nil {
						t.Fatal(err)
					}
					for _, update := range write.updates {
						if err := crdt.ApplyUpdateV1(copy, update, nil); err != nil {
							t.Fatal(err)
						}
					}
					if after := lossTextItems(t, copy, protected); !reflect.DeepEqual(after, items) {
						t.Fatalf("the incremental update rewrote untouched characters: before %v, after %v", items, after)
					}
				}
				if whole {
					// The browser deletes its original element directly, without asking the
					// stricter transaction tree reader to read the flagged code block.
					index := 2
					if test.protected == "Bravo paragraph." {
						index = 0
					}
					fragment := live.GetXmlFragment(fragmentName)
					live.Transact(func(txn *crdt.Transaction) { fragment.Delete(txn, index, 1) })
				} else {
					edit.browserWrites(t, withoutTopLevelBlock("Charlie paragraph."))
				}
				_, err := service.SnapshotVersion(edit.ctx, artifactID, lostEditAgent)
				var lost *ErrEditLost
				if !errors.As(err, &lost) {
					t.Fatalf("snapshot = %v, want the batch's authored text refused as lost", err)
				}
				if len(lost.Ops) == 0 {
					t.Fatalf("refusal names no operation: %v", lost)
				}
				edit.ledger.Discard()
				if err := edit.tx.Rollback(context.Background()); err != nil {
					t.Fatal(err)
				}
				if after := specVersions(t, service.store, artifactID); after != versions {
					t.Fatalf("the refused batch left %d versions, want %d", after, versions)
				}
				text, err := service.Text(context.Background(), artifactID)
				if err != nil || !strings.Contains(text, test.protected) {
					t.Fatalf("live document = %q, error %v; want %q still in it", text, err, test.protected)
				}
				if after := lossTextItems(t, live, protected); !reflect.DeepEqual(after, items) {
					t.Fatalf("the refused batch changed protected characters: before %v, after %v", items, after)
				}
			})
		}
	}
}
