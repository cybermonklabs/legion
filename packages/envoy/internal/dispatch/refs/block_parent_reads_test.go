package refs

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/text"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/versions"
	"github.com/cybermonklabs/legion/packages/envoy/internal/explaintest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testpg/testdb"
)

func logUnderTwoHeads(paragraphs int, head, last string, added bool) blockDoc {
	var markdown strings.Builder
	var blocks []pmdoc.BlockOffset
	write := func(id, body string) {
		from := markdown.Len()
		markdown.WriteString(body)
		blocks = append(blocks, pmdoc.BlockOffset{ID: id, Type: "paragraph", From: from, To: markdown.Len()})
		if id == head {
			blocks = append(blocks, pmdoc.BlockOffset{ID: "mover", Type: "paragraph", From: from, To: markdown.Len() - 1})
		}
	}
	write("left", "xy\n")
	write("right", "xy\n")
	for index := range paragraphs {
		write(fmt.Sprintf("p%d", index), fmt.Sprintf("Paragraph %d.\n", index))
	}
	write("last", last)
	if added {
		write("added", "Added.\n")
	}
	return blockDoc{markdown: markdown.String(), blocks: blocks}
}

func (d parentDocument) planEdit(t *testing.T, number int, doc blockDoc, stored versionRecord) (parents []string, statements []recordedStatement) {
	t.Helper()
	d.inTransaction(t, "plan the edit", func(ctx context.Context, tx pgx.Tx) error {
		recorder := &statementRecorder{Queryer: tx}
		index, err := ReadBlockIndex(ctx, recorder, d.artifact)
		if err != nil {
			return err
		}
		indexing, err := PlanBlocks(ctx, recorder, versions.HeadForm, index, BlockIndexMarkingRule, time.Now(), VersionBlocks{
			ArtifactID: d.artifact, Record: IndexedVersion{RefKey: d.refKey, Writer: stored.writer, Issue: d.issue},
			Number: number, At: stored.at, Markdown: doc.markdown, Blocks: doc.blocks,
		})
		if err != nil {
			return err
		}
		for _, tuple := range indexing.Stated().Tuples {
			if tuple.Kind != graphstore.TuplePartOf {
				continue
			}
			verb := "leaves"
			if tuple.Asserted {
				verb = "joins"
			}
			parents = append(parents, strings.TrimPrefix(tuple.FromID, d.address(""))+" "+verb+" "+tuple.ToKind+" "+tuple.ToID)
		}
		statements = recorder.statements
		return nil
	})
	return parents, statements
}

func TestAnEditReadsNoParentOfABlockItLeavesInPlace(t *testing.T) {
	t.Parallel()
	const paragraphs, few = 2000, 50
	ctx := context.Background()
	database := parentDatabase(t)
	document := newParentDocument(t, database, "PARENTS", "log")
	before := logUnderTwoHeads(paragraphs, "left", "Before.\n", false)
	stored := document.writeVersion(t, 1, before.markdown, model.Actor{Kind: "user", ID: "alice"})
	if won, _ := document.indexVersion(t, 1, before, stored); !won {
		t.Fatal("the document's first index did not become the version its blocks stand at")
	}
	if err := testdb.ExecSetupMaintenance(ctx, database.Pool, "analyze graph_tuples, graph_nodes, document_blocks, block_refs"); err != nil {
		t.Fatalf("analyze the tables of the index: %v", err)
	}

	after := logUnderTwoHeads(paragraphs, "right", "After.\n", true)
	wantParents := []string{
		"mover leaves block " + document.address("left"),
		"mover joins block " + document.address("right"),
		"added joins artifact " + document.refKey,
	}
	edit := func(t *testing.T) []recordedStatement {
		t.Helper()
		parents, statements := document.planEdit(t, 3, after, stored)
		if !slices.Equal(parents, wantParents) {
			t.Errorf("the edit states the parents %q, want %q", parents, wantParents)
		}
		return statements
	}

	read := 0.0
	for _, statement := range edit(t) {
		plan := explaintest.AnalyzedPlanUnder(t, ctx, database.Pool, statement.sql, []string{"set local enable_seqscan = off"}, statement.args...)
		for _, scan := range explaintest.ScanReads(t, plan) {
			if scan.Relation == "graph_tuples" {
				read += scan.RowsRead
			}
		}
	}
	if read > few {
		t.Errorf("an edit of 3 of the document's %d blocks reads %g tuples, want at most %d", len(after.blocks), read, few)
	}
	for _, owed := range []struct{ by, sql, restore string }{
		{
			"a row without a version",
			`update document_block_versions set version = null where artifact_id = $1::uuid`,
			`update document_block_versions set version = 1 where artifact_id = $1::uuid`,
		},
		{
			"a mark",
			`update document_block_versions set store_owed_at = now() where artifact_id = $1::uuid`,
			`update document_block_versions set store_owed_at = null where artifact_id = $1::uuid`,
		},
		{
			"a later version that was indexed without its row",
			`insert into document_indexed_versions (artifact_id, version) values ($1::uuid, 2)`,
			`delete from document_indexed_versions where artifact_id = $1::uuid and version = 2`,
		},
	} {
		if _, err := database.Pool.Exec(ctx, owed.sql, document.artifact); err != nil {
			t.Fatalf("owe the document its index by %s: %v", owed.by, err)
		}
		lookedUp := 0
		for _, statement := range edit(t) {
			if strings.Contains(statement.sql, "as block (id, parent, ask)") {
				lookedUp += len(statement.args[0].([]string))
			}
		}
		if lookedUp != len(after.blocks) {
			t.Errorf("an edit of a document that is owed its index by %s looks up the parents of %d blocks, want each of its %d", owed.by, lookedUp, len(after.blocks))
		}
		if _, err := database.Pool.Exec(ctx, owed.restore, document.artifact); err != nil {
			t.Fatalf("take back %s: %v", owed.by, err)
		}
	}
}

func TestAReadingWhoseAskHoldsItNoLongerMovesUnderItsBlock(t *testing.T) {
	t.Parallel()
	const ask = "7f3c1d52-6f0e-4a53-9a51-2b6f0c8d4e11"
	document := newParentDocument(t, parentDatabase(t), "READING", "log")
	doc := blockDoc{markdown: "xy\n", blocks: []pmdoc.BlockOffset{
		{ID: "holder", Type: "paragraph", From: 0, To: 3},
		{ID: "r1", Type: readingType, From: 0, To: 2},
	}}
	stored := document.writeVersion(t, 1, doc.markdown, model.Actor{Kind: "user", ID: "alice"})
	document.inTransaction(t, "index the reading under its ask", func(ctx context.Context, tx pgx.Tx) error {
		_, won, write, err := IndexBlocks(ctx, tx, versions.HeadForm, document.artifact, 1, stored.at, doc.markdown, doc.blocks, nil, nil, text.Origins{},
			TypedFacts{askParents: map[string]string{"r1": ask}})
		if err != nil {
			return err
		}
		if !won {
			t.Error("the document's first index did not become the version its blocks stand at")
		}
		return graphstore.Caused(ctx, tx, write, stored.event)
	})
	if held := document.currentParent(t, "r1"); held.ToKind != graphstore.KindAsk || held.ToID != ask {
		t.Fatalf("the reading stands under %s/%s, want its ask, so nothing here is tested", held.ToKind, held.ToID)
	}
	want := []string{"r1 leaves ask " + ask, "r1 joins block " + document.address("holder")}
	if parents, _ := document.planEdit(t, 2, doc, stored); !slices.Equal(parents, want) {
		t.Errorf("the next edit states the parents %q, want %q", parents, want)
	}
}
