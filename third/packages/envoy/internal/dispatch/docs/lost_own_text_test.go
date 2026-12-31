package docs

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

func ownTextFixture(t *testing.T) (*liveWrite, *crdt.YXmlFragment, func() error) {
	t.Helper()
	doc := documentOf(t, "First.\n\nSecond.\n")
	fragment := doc.GetXmlFragment(fragmentName)
	tree, err := pmdoc.Read(fragment)
	if err != nil {
		t.Fatal(err)
	}
	block := tree.Children[0].ID()
	inserted, err := pmdoc.AuthoredTextRuns(fragment, doc.ClientID(), 0, map[string]struct{}{block: {}})
	if err != nil {
		t.Fatal(err)
	}
	if len(inserted[block]) == 0 {
		t.Fatal("the fixture holds no authored text to remove")
	}
	write := &liveWrite{artifactID: "document", clientID: doc.ClientID(), loss: newLossCheck(doc.ClientID(), 0, []map[string]struct{}{{block: {}}}, inserted)}
	change := func() error {
		after := *tree
		after.Children = tree.Children[1:]
		return doc.TransactE(func(txn *crdt.Transaction) error { return pmdoc.Update(txn, fragment, &after) })
	}
	return write, fragment, change
}

func TestAnOwnDeletionRemovesOnlyItsAuthoredLossClaim(t *testing.T) {
	t.Parallel()
	write, fragment, change := ownTextFixture(t)
	if err := keepOwnDeletionsOut(context.Background(), write, fragment, change); err != nil {
		t.Fatal(err)
	}
	if write.loss != nil {
		t.Fatalf("an intentional deletion retained the loss claim: %+v", write.loss)
	}
}

func TestAnOwnDeletionStagesItsLossClaimUntilTheSchemaCheck(t *testing.T) {
	t.Parallel()
	write, fragment, change := ownTextFixture(t)
	before := write.loss
	ledger := &Ledger{stepping: true, live: map[string]*liveWrite{write.artifactID: write}}
	ctx := withLedger(t.Context(), ledger)
	if err := keepOwnDeletionsOut(ctx, write, fragment, change); err != nil {
		t.Fatal(err)
	}
	if write.loss != before {
		t.Fatal("the operation changed shared loss state before the schema check")
	}
	staged, held := ledger.staged.losses[write.artifactID]
	if !held || staged != nil {
		t.Fatalf("staged loss=%+v present=%t; want the intentional deletion staged", staged, held)
	}
	ledger.applyStaged(true)
	if write.loss != nil {
		t.Fatal("the successful schema check retained the deleted text's claim")
	}
}

func TestAFailedOwnDeletionKeepsItsAuthoredLossClaim(t *testing.T) {
	t.Parallel()
	write, fragment, _ := ownTextFixture(t)
	before := write.loss
	refusal := errors.New("mutation refused")
	if err := keepOwnDeletionsOut(t.Context(), write, fragment, func() error { return refusal }); !errors.Is(err, refusal) {
		t.Fatalf("refusal=%v, want %v", err, refusal)
	}
	if write.loss != before {
		t.Fatal("a refused operation dropped the prior operation's loss claim")
	}
	if lost, err := write.loss.lostInFragment(fragment); err != nil || len(lost) != 0 {
		t.Fatalf("the unchanged document lost operations %v: %v", lost, err)
	}
}

func TestAnEarlierLossIsNotExcusedAsAnOwnDeletion(t *testing.T) {
	t.Parallel()
	write, fragment, remove := ownTextFixture(t)
	before := write.loss
	if err := remove(); err != nil {
		t.Fatal(err)
	}
	if err := keepOwnDeletionsOut(t.Context(), write, fragment, func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	if write.loss != before {
		t.Fatal("text absent before the operation was excused as its deletion")
	}
	lost, err := write.loss.lostInFragment(fragment)
	if err != nil || len(lost) != 1 || lost[0] != 0 {
		t.Fatalf("lost=%v error=%v; want the earlier loss still attributed to operation zero", lost, err)
	}
}

func TestAWriteThatDeletesItsOwnTextInALaterOperationLosesNothing(t *testing.T) {
	t.Parallel()
	for _, byBlock := range []bool{false, true} {
		for _, keystroke := range []bool{false, true} {
			name := "delete by text"
			if byBlock {
				name = "delete by block"
			}
			if keystroke {
				name += " beside a browser keystroke"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				service, artifactID := lostEditService(t)
				later := model.EditOp{Op: "delete", Find: "Bravo paragraph edited."}
				if byBlock {
					markdown, blocks, err := service.TextWithBlocks(t.Context(), artifactID)
					if err != nil {
						t.Fatal(err)
					}
					for _, block := range blocks {
						if block.From >= 0 && block.To <= len(markdown) && strings.Contains(markdown[block.From:block.To], "Bravo paragraph.") {
							later = model.EditOp{Op: "delete", Block: block.ID}
							break
						}
					}
					if later.Block == "" {
						t.Fatal("the fixture names no Bravo block")
					}
				}
				edit := startEditInFlight(t, service, artifactID, model.EditOp{
					Op: "replace", Find: "Bravo paragraph.", With: "Bravo paragraph edited.",
				})
				if keystroke {
					edit.browserWrites(t, rewritingTopLevelBlock("Alpha paragraph.", "Alpha paragraph.!"))
				}
				if _, err := service.ApplyOps(edit.ctx, artifactID, []model.EditOp{later}, lostEditAgent, nil); err != nil {
					t.Fatalf("delete the first operation's paragraph: %v", err)
				}
				result, err := service.SnapshotVersion(edit.ctx, artifactID, lostEditAgent)
				if err != nil || !result.Wrote {
					t.Fatalf("version=%+v error=%v; want the intentional deletion versioned", result, err)
				}
				if err := edit.ledger.writes.Commit(context.Background()); err != nil {
					t.Fatal(err)
				}
				edit.ledger.publish()
				if lost, known := edit.ledger.LostOps(artifactID); !known || len(lost) != 0 {
					t.Fatalf("published loss=%v known=%t; want no intentional deletion reported lost", lost, known)
				}
				form, err := versions.ReadForm(t.Context(), service.store.Pool)
				if err != nil {
					t.Fatal(err)
				}
				stored, err := form.Texts(t.Context(), service.store.Pool, artifactID, []int{result.Version.Number})
				if err != nil {
					t.Fatal(err)
				}
				if version, held := stored[result.Version.Number]; !held || version.Text != "Alpha paragraph.\n" {
					t.Fatalf("stored version=%+v present=%t; want only the read point's Alpha paragraph", version, held)
				}
				live := documentText(t, service, artifactID)
				if strings.Contains(live, "Bravo") {
					t.Fatalf("the room retained the deleted paragraph: %q", live)
				}
				if keystroke && !strings.Contains(live, "Alpha paragraph.!") {
					t.Fatalf("the room lost the browser's disjoint keystroke: %q", live)
				}
			})
		}
	}
}
