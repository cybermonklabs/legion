package refs

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore/graphstoretest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func TestAReindexLeavesAProposedRequirementProposed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := parentDatabase(t)
	writer := model.Actor{Kind: "user", ID: "alice"}
	document := newParentDocument(t, database, "PROP", "proposed-md")
	const requirement = "r-ship"

	withRequirement := func(words string) blockDoc {
		text := words + "\n"
		return blockDoc{markdown: text + "bb\n", blocks: []pmdoc.BlockOffset{
			{ID: requirement, Type: "requirement", From: 0, To: len(text)},
			{ID: "b", Type: "paragraph", From: len(text), To: len(text) + len("bb\n")},
		}}
	}
	without := blockDoc{markdown: "bb\n", blocks: []pmdoc.BlockOffset{
		{ID: "b", Type: "paragraph", From: 0, To: len("bb\n")},
	}}
	index := func(number int, doc blockDoc) versionRecord {
		t.Helper()
		record := document.writeVersion(t, number, doc.markdown, writer)
		if won, _ := document.indexVersion(t, number, doc, record); !won {
			t.Fatalf("version %d did not become the version the document's blocks stand at", number)
		}
		return record
	}

	first := index(1, withRequirement("We ship it."))
	requireBlockState(t, document, requirement, graphstore.StateLive, graphstore.VisibilityProject, []string{graphstore.StateLive})

	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		return graphstore.Write(ctx, tx, []graphstore.Node{{
			Type: graphstore.TypeBlock, ID: document.address(requirement),
			Visibility: graphstore.VisibilityProject, State: graphstore.StateProposed,
			MadeAt: first.at.Add(time.Second), MadeBy: writer, SourceEvent: graphstore.NoEvent,
		}}, nil)
	}); err != nil {
		t.Fatalf("mark the requirement proposed: %v", err)
	}
	requireBlockState(t, document, requirement, graphstore.StateProposed, graphstore.VisibilityProject,
		[]string{graphstore.StateLive, graphstore.StateProposed})

	index(2, withRequirement("We ship it today."))
	if changed := document.changes(t)[requirement]; changed.version != 2 {
		t.Fatalf("the requirement's text last changed in version %d, want 2: the pass did not write its node again", changed.version)
	}
	requireBlockState(t, document, requirement, graphstore.StateProposed, graphstore.VisibilityProject,
		[]string{graphstore.StateLive, graphstore.StateProposed})

	index(3, without)
	requireBlockState(t, document, requirement, graphstore.StateGone, graphstore.VisibilityProject,
		[]string{graphstore.StateLive, graphstore.StateProposed, graphstore.StateGone})

	index(4, withRequirement("We ship it today."))
	requireBlockState(t, document, requirement, graphstore.StateLive, graphstore.VisibilityProject,
		[]string{graphstore.StateLive, graphstore.StateProposed, graphstore.StateGone, graphstore.StateLive})
}

const laterBlockState = graphstore.StateProposed

func TestAWriteOfANodeAgainKeepsTheValuesItDoesNotOwn(t *testing.T) {
	t.Parallel()
	database := parentDatabase(t)
	writer := model.Actor{Kind: "user", ID: "alice"}
	document := newParentDocument(t, database, "KEEP", "kept-md")
	const requirement, other = "r-ship", "b"

	withRequirement := func(words, otherWords string) blockDoc {
		text, rest := words+"\n", otherWords+"\n"
		return blockDoc{markdown: text + rest, blocks: []pmdoc.BlockOffset{
			{ID: requirement, Type: "requirement", From: 0, To: len(text)},
			{ID: other, Type: "paragraph", From: len(text), To: len(text) + len(rest)},
		}}
	}
	without := func(otherWords string) blockDoc {
		rest := otherWords + "\n"
		return blockDoc{markdown: rest, blocks: []pmdoc.BlockOffset{
			{ID: other, Type: "paragraph", From: 0, To: len(rest)},
		}}
	}
	index := func(number int, doc blockDoc) versionRecord {
		t.Helper()
		record := document.writeVersion(t, number, doc.markdown, writer)
		if won, _ := document.indexVersion(t, number, doc, record); !won {
			t.Fatalf("version %d did not become the version the document's blocks stand at", number)
		}
		return record
	}
	changedIn := func(blockID string, number int) {
		t.Helper()
		if changed := document.changes(t)[blockID]; changed.version != number {
			t.Fatalf("block %s's text last changed in version %d, want %d: the pass did not write it again", blockID, changed.version, number)
		}
	}

	first := index(1, withRequirement("We ship it.", "bb"))
	visibility := requireBlockState(t, document, requirement, graphstore.StateLive, "", []string{graphstore.StateLive})

	markBlockState(t, document, requirement, laterBlockState, model.Actor{Kind: "user", ID: "bob"}, first.at.Add(time.Second))
	states := []string{graphstore.StateLive, laterBlockState}
	requireBlockState(t, document, requirement, laterBlockState, visibility, states)

	index(2, withRequirement("We ship it.", "bb changed"))
	changedIn(other, 2)
	requireBlockState(t, document, requirement, laterBlockState, visibility, states)

	index(3, withRequirement("We ship it today.", "bb changed"))
	changedIn(requirement, 3)
	requireBlockState(t, document, requirement, laterBlockState, visibility, states)

	index(4, without("bb changed"))
	states = append(states, graphstore.StateGone)
	requireBlockState(t, document, requirement, graphstore.StateGone, visibility, states)

	index(5, withRequirement("We ship it today.", "bb changed"))
	states = append(states, graphstore.StateLive)
	requireBlockState(t, document, requirement, graphstore.StateLive, visibility, states)
}

func markBlockState(t *testing.T, document parentDocument, blockID, state string, who model.Actor, at time.Time) {
	t.Helper()
	ctx := context.Background()
	recorded, err := json.Marshal(who.Recorded())
	if err != nil {
		t.Fatalf("encode the writer of block %s's state: %v", blockID, err)
	}
	if err := pgx.BeginFunc(ctx, document.database.Pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `update graph_nodes set state = $3 where kind = $1 and id = $2`,
			BlockNodeKind, document.address(blockID), state)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return fmt.Errorf("the store holds no node of block %s to mark", blockID)
		}
		_, err = tx.Exec(ctx, `
			insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
			values ($1, $2, $3, $4, $5, $6, $7, $8, null, true)
		`, BlockNodeKind, document.address(blockID), graphstore.AttributeState, graphstore.KindValue, state,
			at, recorded, graphstore.NoEvent)
		return err
	}); err != nil {
		t.Fatalf("mark block %s %s: %v", blockID, state, err)
	}
}

func requireBlockState(t *testing.T, document parentDocument, blockID, state, visibility string, states []string) string {
	t.Helper()
	ctx := context.Background()
	address := document.address(blockID)
	node, held, err := graphstore.ReadNode[graphstore.NoAttributes](ctx, document.database.Pool, BlockNodeKind, address)
	if err != nil || !held {
		t.Fatalf("read block %s's node: held %t, %v", blockID, held, err)
	}
	if node.State != state {
		t.Errorf("block %s's node reads state %q, want %q", blockID, node.State, state)
	}
	if visibility != "" && node.Visibility != visibility {
		t.Errorf("block %s's node reads visibility %q, want %q, the visibility it held before", blockID, node.Visibility, visibility)
	}
	for _, attribute := range []struct {
		name, row string
		want      []string
	}{
		{graphstore.AttributeState, node.State, states},
		{graphstore.AttributeVisibility, node.Visibility, []string{node.Visibility}},
	} {
		current, held, err := graphstoretest.CurrentValue(ctx, document.database.Pool, BlockNodeKind, address, attribute.name)
		if err != nil || !held || current != attribute.row {
			t.Errorf("block %s's row reads %s %q and the log's newest is %q (held %t, %v)",
				blockID, attribute.name, attribute.row, current, held, err)
		}
		history, err := graphstore.History(ctx, document.database.Pool, BlockNodeKind, address, attribute.name)
		if err != nil {
			t.Fatalf("read block %s's %s history: %v", blockID, attribute.name, err)
		}
		stated := make([]string, len(history))
		for position, tuple := range history {
			stated[position] = tuple.ToID
		}
		if !slices.Equal(stated, attribute.want) {
			t.Errorf("block %s's log states %s %v, want %v: one value for each write that moved it, none for one that kept it",
				blockID, attribute.name, stated, attribute.want)
		}
	}
	return node.Visibility
}

func TestAGoneBlockKeepsTheTypeThatANewerBuildStored(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := parentDatabase(t)
	writer := model.Actor{Kind: "user", ID: "alice"}
	document := newParentDocument(t, database, "NEWER", "newer-md")
	const typed, other, newerType = "n-typed", "b", "invented_newer_type"

	index := func(number int, doc blockDoc) {
		t.Helper()
		record := document.writeVersion(t, number, doc.markdown, writer)
		if won, _ := document.indexVersion(t, number, doc, record); !won {
			t.Fatalf("version %d did not become the version the document's blocks stand at", number)
		}
	}
	index(1, blockDoc{markdown: "aa\nbb\n", blocks: []pmdoc.BlockOffset{
		{ID: typed, Type: "paragraph", From: 0, To: 3}, {ID: other, Type: "paragraph", From: 3, To: 6},
	}})
	if _, declared := graphstore.DeclaredType(BlockNodeKind, newerType); declared {
		t.Fatalf("graphstore declares the type %q, which stands for one of a newer build", newerType)
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
		values ('supertag', $1, 'supertag', $2, $3, '{}', now(), '{"kind":"system","id":"newer-build"}', 0)
	`, newerType, graphstore.VisibilityProject, graphstore.StateLive); err != nil {
		t.Fatalf("store the type of a newer build: %v", err)
	}
	if stored, err := database.Pool.Exec(ctx, `update graph_nodes set supertag = $3 where kind = $1 and id = $2`,
		BlockNodeKind, document.address(typed), newerType); err != nil || stored.RowsAffected() != 1 {
		t.Fatalf("store the block's node as a newer build does: %v, %v", stored, err)
	}

	index(2, blockDoc{markdown: "bb\n", blocks: []pmdoc.BlockOffset{{ID: other, Type: "paragraph", From: 0, To: 3}}})
	var state, storedType string
	if err := database.Pool.QueryRow(ctx, `select state, supertag from graph_nodes where kind = $1 and id = $2`,
		BlockNodeKind, document.address(typed)).Scan(&state, &storedType); err != nil {
		t.Fatalf("read the gone block's node: %v", err)
	}
	if state != graphstore.StateGone || storedType != newerType {
		t.Errorf("the block that version 2 lost stands as %q with the type %q, want %q with %q",
			state, storedType, graphstore.StateGone, newerType)
	}
}
