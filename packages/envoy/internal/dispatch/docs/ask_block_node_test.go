package docs

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/graphcensus"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// If this test fails because it is brittle, delete it.
func TestAnAnsweredAskBlockIndexesAsALiveNodeAndTheCensusAgrees(t *testing.T) {
	t.Parallel()
	service, document := newTestService(t)
	service.settle = time.Hour
	database := service.store
	ctx := context.Background()
	seedServiceText(t, service, document, ":::ask{#decision urgency=\"med\" multiple=\"false\" state=\"open\"}\n"+
		"Ship on Monday?\n\n- Yes: Monday.\n- No: Later.\n:::\n\nContext after.\n")
	service.settleRoom(document, 0)
	answerBlockAsk(t, service, document)
	settleCurrentGeneration(t, service, document)
	drainBlockIndex(t, service, "the answered ask")

	var nodeKind, address, blockType string
	if err := database.Pool.QueryRow(ctx, `
		select coalesce(node_kind, ''), coalesce(node_address, ''), type
		from document_blocks where artifact_id = $1 and block_id = 'decision'
	`, document).Scan(&nodeKind, &address, &blockType); err != nil {
		t.Fatalf("read the ask block's row: %v", err)
	}
	if blockType != "ask" || nodeKind != refs.BlockNodeKind || address == "" {
		t.Fatalf("the ask block's row is type %q naming node (%q, %q), want an ask naming a %s node", blockType, nodeKind, address, refs.BlockNodeKind)
	}
	var indexed string
	if err := database.Pool.QueryRow(ctx, `
		select text from document_block_texts
		where artifact_id = $1 and block_id = 'decision' and text is not null
		order by version desc limit 1
	`, document).Scan(&indexed); err != nil {
		t.Fatalf("read the ask block's indexed text: %v", err)
	}
	if !strings.Contains(indexed, `state="answered"`) {
		t.Fatalf("the block index holds the ask block's text %q, want the answered block", indexed)
	}

	node, held, err := graphstore.ReadNode[graphstore.NoAttributes](ctx, database.Pool, nodeKind, address)
	if err != nil {
		t.Fatalf("read the ask block's node: %v", err)
	}
	if !held || node.State != graphstore.StateLive {
		t.Fatalf("the ask block's node is held %t with state %q, want a %s node", held, node.State, graphstore.StateLive)
	}
	history := storetest.StatedValues(t, database, nodeKind, address, graphstore.AttributeState)
	for _, value := range history {
		if value != graphstore.StateLive {
			t.Errorf("the ask block's state history holds %s, want %s alone", value, graphstore.StateLive)
		}
	}
	if len(history) == 0 {
		t.Errorf("the ask block's node states no base state at all")
	}

	census := takeStoreCensus(t, database)
	for _, kind := range census.Kinds {
		for _, difference := range append(append([]graphcensus.Difference{}, kind.ReportedRows...), kind.ReportedNodes...) {
			t.Errorf("the census reads a difference of kind %s at %s: %s", kind.Kind, difference.At, difference.Cause)
		}
	}
	blocks := censusOfBlocks(t, census)
	if census.Differences() != 0 || blocks.RowDifferences != 0 || blocks.NodeDifferences != 0 || blocks.Rows == 0 || blocks.Nodes == 0 {
		t.Fatalf("the census read %d difference(s), %d and %d of them of blocks, over %d block row(s) and %d block node(s), want zero differences over the ask's blocks",
			census.Differences(), blocks.RowDifferences, blocks.NodeDifferences, blocks.Rows, blocks.Nodes)
	}
	t.Logf("the ask block's node %s is %s with %d state(s) stated, and the census reads zero differences over %d row(s), %d of them block rows against %d block node(s)",
		address, node.State, len(history), census.Rows(), blocks.Rows, blocks.Nodes)
}

func TestASettlementThatOpensAnAskAndWritesAVersionStatesItsShapedTie(t *testing.T) {
	t.Parallel()
	database, service := blockIndexService(t)
	ctx := context.Background()
	const slug = "opened-ties"
	document := writeDocumentThroughTheRequestPath(t, service, database, slug, "# Ties\n\n:::requirement{#r1}\nThe store holds the corpus.\n:::\n")
	settleCurrentGeneration(t, service, document)
	rig := &docsWriterRig{database: database, service: service}
	before := rig.versionCount(t, document)
	service.addConnection(document, 1, model.Actor{Kind: "user", ID: "alice"})
	shaped := refs.BlockRef(refs.ArtifactRef(&coreIssue, "CORE", nil, slug, "doc", false), "r1")
	editLiveTree(t, service, document, appendBlocks(t, ":::ask{#q-tie urgency=\"med\" multiple=\"false\" shaped=\""+shaped+"\"}\n"+
		"Which store holds the corpus?\n:::\n"))
	settleCurrentGeneration(t, service, document)
	if after := rig.versionCount(t, document); after != before+1 {
		t.Fatalf("the settlement left %d versions of the document, want %d: it is the settlement that writes a version", after, before+1)
	}

	ask := blockAskOn(t, service, document, "q-tie")
	target := graphstore.ArtifactRefKey("CORE-1", "CORE", "", slug) + "#r1"
	requireTheShapedLinkOfTheAsk(t, database, document, "q-tie", ask.ID, target)
	if err := rig.tiesCaused(ctx, document, "q-tie"); err != nil {
		t.Error(err)
	}
}

func requireNoCensusDifference(t *testing.T, census *graphcensus.StoreReport, kinds ...string) {
	t.Helper()
	var printed strings.Builder
	census.Write(&printed)
	t.Logf("the census:\n%s", printed.String())
	for _, name := range kinds {
		held := false
		for _, kind := range census.Kinds {
			if kind.Kind != name {
				continue
			}
			held = true
			for _, difference := range append(append([]graphcensus.Difference{}, kind.ReportedRows...), kind.ReportedNodes...) {
				t.Errorf("the census reads a difference of kind %s at %s: %s", kind.Kind, difference.At, difference.Cause)
			}
			if kind.Rows == 0 {
				t.Errorf("the census checked no row of kind %s, want the fixture's", kind.Kind)
			}
		}
		if !held {
			t.Errorf("the census reports no kind %s", name)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestTheCensusHoldsTheShapedTieOfAnAskWhoseBlockIsPastTheBound(t *testing.T) {
	t.Parallel()
	database, service := blockIndexService(t)
	ctx := context.Background()
	const target = "shaped-target"
	targetDocument := writeDocumentThroughTheRequestPath(t, service, database, target, "# Ties\n\n:::requirement{#r1}\nThe store holds the corpus.\n:::\n")
	settleCurrentGeneration(t, service, targetDocument)
	slug := strings.Repeat("l", graphstore.MaxAddressBytes-4-len("CORE-1/"))
	if refKey := graphstore.ArtifactRefKey("CORE-1", "CORE", "", slug); len(refKey) != graphstore.MaxAddressBytes-4 || graphstore.AddressFits(refKey+"#q-far") {
		t.Fatalf("the document's ref_key is %d bytes and its block q-far fits %t, want %d bytes and a block past the bound",
			len(refKey), graphstore.AddressFits(refKey+"#q-far"), graphstore.MaxAddressBytes-4)
	}
	document := writeDocumentThroughTheRequestPath(t, service, database, slug, "# Far\n\nThe corpus is far away.\n")
	settleCurrentGeneration(t, service, document)
	service.addConnection(document, 1, model.Actor{Kind: "user", ID: "alice"})
	shaped := refs.BlockRef(refs.ArtifactRef(&coreIssue, "CORE", nil, target, "doc", false), "r1")
	editLiveTree(t, service, document, appendBlocks(t, ":::ask{#q-far urgency=\"med\" multiple=\"false\" shaped=\""+shaped+"\"}\n"+
		"Which store holds the corpus?\n:::\n"))
	settleCurrentGeneration(t, service, document)

	ask := blockAskOn(t, service, document, "q-far")
	if !askMarked(t, database, ask.ID) {
		t.Fatalf("ask %s names no node, want it marked: its documents are within the bound", ask.ID)
	}
	far := graphstore.ArtifactRefKey("CORE-1", "CORE", "", target) + "#r1"
	requireTheShapedLinkOfTheAsk(t, database, document, "q-far", ask.ID, far)

	requireNoCensusDifference(t, takeStoreCensus(t, database), graphstore.TupleShaped, graphstore.TupleShaped+"_edge")
}

func requireTheShapedLinkOfTheAsk(t *testing.T, database *store.Store, document, block, ask, target string) {
	t.Helper()
	var links int
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*) from text_links l
		join document_blocks b on b.artifact_id = l.from_id and b.block_id = l.block_id and b.node_kind = $6 and b.node_address = $7
		where l.from_kind = $1 and l.from_id = $2 and l.block_id = $3 and l.kind = $4 and l.to_kind = 'block' and l.to_id = $5
	`, graphstore.KindArtifact, document, block, graphstore.TupleShaped, target, graphstore.KindAsk, ask).Scan(&links); err != nil {
		t.Fatalf("read the shaped link of %s to %s: %v", block, target, err)
	}
	if links != 1 {
		t.Errorf("the block %s, whose node is the ask %s, holds %d shaped link(s) to %s, want one", block, ask, links, target)
	}
}

func askMarked(t *testing.T, database *store.Store, ask string) bool {
	t.Helper()
	var marked bool
	if err := database.Pool.QueryRow(context.Background(), `select node_kind is not null from asks where id = $1::uuid`, ask).Scan(&marked); err != nil {
		t.Fatalf("read whether ask %s names its node: %v", ask, err)
	}
	return marked
}
