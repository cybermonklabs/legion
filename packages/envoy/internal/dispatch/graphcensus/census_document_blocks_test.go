package graphcensus

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestTheCensusHoldsADocumentsBlocksToWhatTheLogSaysOfThem(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	at := time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC)
	alice := model.Actor{Kind: "user", ID: "alice"}
	block := func(id, project string, parties ...string) graphstore.Node {
		return graphstore.Node{
			Kind: refs.BlockNodeKind, ID: id, Supertag: refs.BlockNodeKind,
			Visibility: graphstore.VisibilityProject, State: graphstore.StateLive, Project: project, Parties: parties,
			MadeAt: at, MadeBy: alice, SourceEvent: graphstore.NoEvent,
		}
	}
	gone := block("CDB-1/spec#gone", "CDB")
	gone.State = graphstore.StateGone
	for _, nodes := range [][]graphstore.Node{{
		graphstore.ArtifactNode("CDB-1/spec", "CDB", "", alice, at),
		graphstore.ArtifactNode("CDB-1/silent", "CDB", "", alice, at),
		graphstore.ArtifactNode("agent/ses-1/notes-md", "", "ses-1", alice, at),
	}, {
		block("CDB-1/spec#agrees", "CDB"),
		block("CDB-1/spec#project", "CDB"),
		block("CDB-1/spec#visibility", "CDB"),
		block("CDB-1/spec#own", "OTHER"),
		block("CDB-1/silent#b1", "CDB"),
		block("agent/ses-1/notes-md#b1", "", graphstore.PartySession("ses-1")),
		gone,
		block("CDB-1/spec-2#unresolved", "CDB"),
		block(graphstore.FindingID("00000000-0000-4000-8000-0000000002c1", "f1"), "CDB"),
	}} {
		if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
			return graphstore.Write(ctx, tx, nodes, nil)
		}); err != nil {
			t.Fatalf("write the documents and their blocks: %v", err)
		}
	}

	const kind = "block_visibility_project"
	if held := censusKind(t, storeCensusOf(t, database), kind); held.Rows != 6 || held.Nodes != 6 || held.RowDifferences+held.NodeDifferences != 0 {
		t.Fatalf("the census of blocks that agree with the log reads %d rows, %d nodes, %+v and %+v, want the 6 blocks of a document that are not gone and no difference",
			held.Rows, held.Nodes, held.ReportedRows, held.ReportedNodes)
	}

	for _, broken := range []struct {
		what, statement, at string
	}{
		{"another project in the row of a block with no project row of its own",
			`update graph_nodes set project_key = 'OTHER' where kind = 'block' and id = 'CDB-1/spec#project'`, "CDB-1/spec#project"},
		{"another visibility in the row of a block with no visibility row of its own",
			`update graph_nodes set visibility = 'author' where kind = 'block' and id = 'CDB-1/spec#visibility'`, "CDB-1/spec#visibility"},
		{"the document's project in the row of a block that states its own",
			`update graph_nodes set project_key = 'CDB' where kind = 'block' and id = 'CDB-1/spec#own'`, "CDB-1/spec#own"},
		{"a document that states no project",
			`delete from graph_tuples where from_kind = 'artifact' and from_id = 'CDB-1/silent' and kind = 'project'`, "CDB-1/silent#b1"},
	} {
		if tag, err := database.Pool.Exec(ctx, broken.statement); err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("write %s: %d rows (%v), want one", broken.what, tag.RowsAffected(), err)
		}
	}
	held := censusKind(t, storeCensusOf(t, database), kind)
	for _, at := range []string{"CDB-1/spec#project", "CDB-1/spec#visibility", "CDB-1/spec#own", "CDB-1/silent#b1"} {
		if !hasDifference(held.ReportedRows, "block "+at, "the row and its node disagree") {
			t.Errorf("the census does not name %s: it reads %+v and %+v", at, held.ReportedRows, held.ReportedNodes)
		}
	}
	if held.RowDifferences != 4 || held.NodeDifferences != 0 {
		t.Errorf("the census names %d rows and %d nodes, want the four broken blocks alone: %+v and %+v",
			held.RowDifferences, held.NodeDifferences, held.ReportedRows, held.ReportedNodes)
	}
}

func TestTheCensusRefusesAStoreWhoseBlocksAllMissTheirDocuments(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	const kind = "block_visibility_project"
	refuses := func() bool {
		t.Helper()
		return slices.Contains(storeCensusOf(t, database).Unpopulated(), kind)
	}
	if refuses() {
		t.Error("the census refuses a store that holds no block for the blocks it lacks")
	}
	if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		return graphstore.Write(t.Context(), tx, []graphstore.Node{{
			Kind: refs.BlockNodeKind, ID: "CDB-1/spec#b1", Supertag: refs.BlockNodeKind,
			Visibility: graphstore.VisibilityProject, State: graphstore.StateLive, Project: "CDB",
			MadeAt: time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC), MadeBy: model.Actor{Kind: "user", ID: "alice"},
			SourceEvent: graphstore.NoEvent,
		}}, nil)
	}); err != nil {
		t.Fatalf("write a block without its document: %v", err)
	}
	if !refuses() {
		t.Error("the census refuses nothing where the store's one block names a document that it does not hold")
	}
}
