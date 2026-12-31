package refs

import (
	"context"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/text"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/versions"
)

func TestTwoValuesOfOneBaseAttributeUnderOneEventAreBothHeld(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := parentDatabase(t)
	writer := model.Actor{Kind: "user", ID: "alice"}
	document := newParentDocument(t, database, "BASE", "base-attribute-md")

	whole := blockDoc{markdown: "aa\nbb\n", blocks: []pmdoc.BlockOffset{
		{ID: "a", Type: "paragraph", From: 0, To: 3},
		{ID: "b", Type: "paragraph", From: 3, To: 6},
	}}
	without := blockDoc{markdown: "aa\n", blocks: []pmdoc.BlockOffset{
		{ID: "a", Type: "paragraph", From: 0, To: 3},
	}}

	first := document.writeVersion(t, 1, whole.markdown, writer)
	if won, _ := document.indexVersion(t, 1, whole, first); !won {
		t.Fatalf("the document's first index did not become the version its blocks stand at")
	}
	dropping := document.writeVersion(t, 2, without.markdown, writer)
	restoring := document.writeVersion(t, 3, whole.markdown, writer)

	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the two passes: %v", err)
	}
	defer tx.Rollback(ctx)
	_, _, dropped, err := IndexBlocks(ctx, tx, versions.HeadForm, document.artifact, 2, dropping.at, without.markdown, without.blocks, nil, nil, text.Origins{}, TypedFacts{})
	if err != nil {
		t.Fatalf("index the version that drops the block: %v", err)
	}
	if err := graphstore.Caused(ctx, tx, dropped, dropping.event); err != nil {
		t.Fatalf("append what the version that drops the block stated: %v", err)
	}
	_, _, restored, err := IndexBlocks(ctx, tx, versions.HeadForm, document.artifact, 3, restoring.at, whole.markdown, whole.blocks, nil, nil, text.Origins{}, TypedFacts{})
	if err != nil {
		t.Fatalf("index the version that restores the block: %v", err)
	}
	if err := graphstore.Caused(ctx, tx, restored, dropping.event); err != nil {
		t.Fatalf("append what the version that restores the block stated: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the two passes: %v", err)
	}

	address := document.address("b")
	history, err := graphstore.History(ctx, database.Pool, BlockNodeKind, address, "state")
	if err != nil {
		t.Fatalf("read the block's state history: %v", err)
	}
	stated := make([]string, 0, len(history))
	for _, tuple := range history {
		stated = append(stated, tuple.ToID)
	}
	want := []string{graphstore.StateLive, graphstore.StateGone, graphstore.StateLive}
	if len(stated) != len(want) {
		t.Fatalf("the log holds %v for the block's state, want %v: a value a write stated is missing from it",
			stated, want)
	}
	for index, value := range want {
		if stated[index] != value {
			t.Fatalf("the log holds %v for the block's state, want %v", stated, want)
		}
	}
	if history[1].SourceEvent != dropping.event || history[2].SourceEvent != dropping.event {
		t.Errorf("the two values stated under one event carry causes %d and %d, want %d for both",
			history[1].SourceEvent, history[2].SourceEvent, dropping.event)
	}

	node, held, err := graphstore.ReadNode[graphstore.NoAttributes](ctx, database.Pool, BlockNodeKind, address)
	if err != nil || !held {
		t.Fatalf("read the block's node: held=%t err=%v", held, err)
	}
	if node.State != stated[len(stated)-1] {
		t.Errorf("the node row reads state %q while the log's newest value is %q", node.State, stated[len(stated)-1])
	}
}
