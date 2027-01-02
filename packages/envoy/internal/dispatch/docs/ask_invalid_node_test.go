package docs

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore/graphstoretest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func askInvalidValues(t *testing.T, service *Service, ask string) []graphstore.Tuple {
	t.Helper()
	tuples, err := graphstore.History(context.Background(), service.store.Pool, graphstore.KindAsk, ask, "invalid")
	if err != nil {
		t.Fatalf("read the invalid values of ask %s: %v", ask, err)
	}
	return tuples
}

func withAskQuestion(t *testing.T, blockID, question string) func(*pmdoc.Node) *pmdoc.Node {
	return func(tree *pmdoc.Node) *pmdoc.Node {
		block := blockByID(tree, blockID)
		if block == nil || len(block.Children) == 0 || block.Children[0].Type != "paragraph" {
			t.Fatalf("no ask block %q opening with a paragraph in %#v", blockID, tree)
		}
		block.Children[0].Children = nil
		if question != "" {
			block.Children[0].Children = []*pmdoc.Node{{Type: "text", Text: question}}
		}
		return tree
	}
}

// If this test fails because it is brittle, delete it.
func TestTheInvalidReasonIsWrittenAndClearedOnTheAskNode(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, ":::ask{#ship urgency=\"med\" multiple=\"false\"}\nShould we ship?\n\n- Ship: Release it\n- Hold: Wait for review\n:::\n")
	settleCurrentGeneration(t, service, artifactID)
	ask := blockAskOn(t, service, artifactID, "ship")
	const reason = `ask block "ship" has an empty question`

	editLiveTree(t, service, artifactID, withAskQuestion(t, "ship", ""))
	settleCurrentGeneration(t, service, artifactID)
	if got := blockByID(liveTree(t, service, artifactID), "ship").Attrs.Block["invalid"]; got != reason {
		t.Fatalf("the live tree's invalid on the block that fails the strict read = %#v, want %q", got, reason)
	}
	if value, held, err := graphstoretest.CurrentValue(context.Background(), service.store.Pool, graphstore.KindAsk, ask.ID, "invalid"); err != nil || !held || value != reason {
		t.Fatalf("the ask node's invalid = %q, held %v (%v), want %q", value, held, err, reason)
	}

	editLiveTree(t, service, artifactID, withAskQuestion(t, "ship", "Should we ship?"))
	settleCurrentGeneration(t, service, artifactID)
	if got, held := blockByID(liveTree(t, service, artifactID), "ship").Attrs.Block["invalid"]; held {
		t.Fatalf("the repaired block still shows invalid %#v in the live tree, want the old reason gone", got)
	}
	if value, held, err := graphstoretest.CurrentValue(context.Background(), service.store.Pool, graphstore.KindAsk, ask.ID, "invalid"); err != nil || held {
		t.Fatalf("the repaired ask's node holds invalid %q, held %v (%v), want it retracted", value, held, err)
	}
	if values := askInvalidValues(t, service, ask.ID); len(values) != 2 || !values[0].Asserted || values[1].Asserted || values[1].ToID != reason {
		t.Fatalf("the ask node's invalid values = %+v, want the reason asserted and then retracted", values)
	}

	editLiveTree(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
		tree.Children = append(tree.Children, &pmdoc.Node{
			Type:     "ask",
			Attrs:    pmdoc.Attrs{BlockID: pmdoc.Some("never-read"), Block: pmdoc.BlockValues{"urgency": "low", "multiple": false}},
			Children: []*pmdoc.Node{{Type: "paragraph"}},
		})
		return tree
	})
	settleCurrentGeneration(t, service, artifactID)
	if got := blockByID(liveTree(t, service, artifactID), "never-read").Attrs.Block["invalid"]; got != `ask block "never-read" has an empty question` {
		t.Fatalf("the live tree's invalid on the block no ask row backs = %#v, want its reason", got)
	}
	var rows, values int
	if err := service.store.Pool.QueryRow(context.Background(), `
		select (select count(*) from asks where block_artifact_id = $1 and block_id = 'never-read'),
		       (select count(*) from graph_tuples where from_kind = $2 and kind = 'invalid')
	`, artifactID, graphstore.KindAsk).Scan(&rows, &values); err != nil {
		t.Fatalf("count the never-read block's rows and the ask nodes' invalid values: %v", err)
	}
	if rows != 0 || values != 2 {
		t.Fatalf("the block no ask row backs has %d rows and the ask nodes hold %d invalid values, want no row and ship's two values alone", rows, values)
	}

	editLiveTree(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
		tree = withAskQuestion(t, "ship", "")(tree)
		block := blockByID(tree, "ship")
		block.Attrs.Block["state"], block.Attrs.Block["answered_by"] = "answered", "mallory"
		return tree
	})
	settleCurrentGeneration(t, service, artifactID)
	block := blockByID(liveTree(t, service, artifactID), "ship")
	if got := block.Attrs.Block["invalid"]; got != reason {
		t.Fatalf("the forged block's invalid = %#v, want %q", got, reason)
	}
	for _, name := range pmdoc.ServerAttributesInMarkdown(block.Type) {
		if value, held := block.Attrs.Block[name]; held {
			t.Errorf("on a fleet of one build the block that fails the strict read keeps %s=%v in the live tree, want none of the seven", name, value)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestABlockThatFailsTheStrictReadKeepsOnlyWhatItsAsksNodeHolds(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, ":::ask{#ship urgency=\"med\" multiple=\"false\"}\nShould we ship?\n\n- Ship: Release it\n- Hold: Wait for review\n:::\n")
	settleCurrentGeneration(t, service, artifactID)
	ask := blockAskOn(t, service, artifactID, "ship")
	answerAskOnItsNode(t, service, ask.ID, model.AskAnswer{User: "alice", Selected: []string{"Ship"}, At: time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC)})
	settleCurrentGeneration(t, service, artifactID)

	editLiveTree(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
		tree = withAskQuestion(t, "ship", "")(tree)
		block := blockByID(tree, "ship")
		block.Attrs.Block["answered_by"], block.Attrs.Block["selected"] = "mallory", []string{"Hold"}
		tree.Children = append(tree.Children, &pmdoc.Node{
			Type: "ask",
			Attrs: pmdoc.Attrs{BlockID: pmdoc.Some("rowless"), Block: pmdoc.BlockValues{
				"urgency": "low", "multiple": false, "state": "answered", "answered_by": "mallory", "answered_at": "2026-11-20T09:00:00Z"}},
			Children: []*pmdoc.Node{{Type: "paragraph"}},
		})
		return tree
	})
	settleCurrentGeneration(t, service, artifactID)
	live := liveTree(t, service, artifactID)
	block := blockByID(live, "ship")
	if got := block.Attrs.Block["invalid"]; got != `ask block "ship" has an empty question` {
		t.Fatalf("the emptied block's invalid = %#v, want its reason", got)
	}
	for _, flagged := range []*pmdoc.Node{block, blockByID(live, "rowless")} {
		for _, name := range pmdoc.ServerAttributesInMarkdown(flagged.Type) {
			if value, held := flagged.Attrs.Block[name]; held {
				t.Errorf("block %s keeps %s=%v in the document, want none of the seven", flagged.ID(), name, value)
			}
		}
	}
	text, err := service.TextWithAsks(context.Background(), artifactID, false)
	if err != nil {
		t.Fatalf("read the document as an agent reads it: %v", err)
	}
	const want = `#ship state="answered" answered_by="alice" answered_at="2026-11-20T09:00:00Z" selected=["Ship"]` + "\n#rowless\n"
	if got := askLines(text.Asks); got != want {
		t.Errorf("the document shows an agent the asks\n%s\nwant the emptied block as its ask's node holds it, and no state on the block no ask row backs\n%s", got, want)
	}
}
