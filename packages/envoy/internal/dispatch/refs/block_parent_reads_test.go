package refs

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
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
	edit := func(t *testing.T) (tuplesRead float64) {
		t.Helper()
		var statements []recordedStatement
		document.inTransaction(t, "plan the edit", func(ctx context.Context, tx pgx.Tx) error {
			recorder := &statementRecorder{Queryer: tx}
			index, err := ReadBlockIndex(ctx, recorder, document.artifact)
			if err != nil {
				return err
			}
			indexing, err := PlanBlocks(ctx, recorder, versions.HeadForm, index, BlockIndexMarkingRule, time.Now(), VersionBlocks{
				ArtifactID: document.artifact, Record: IndexedVersion{RefKey: document.refKey, Writer: stored.writer, Issue: document.issue},
				Number: 2, At: stored.at, Markdown: after.markdown, Blocks: after.blocks,
			})
			if err != nil {
				return err
			}
			var parents []string
			for _, tuple := range indexing.Stated().Tuples {
				if tuple.Kind != graphstore.TuplePartOf {
					continue
				}
				verb := "leaves"
				if tuple.Asserted {
					verb = "joins"
				}
				parents = append(parents, strings.TrimPrefix(tuple.FromID, document.address(""))+" "+verb+" "+tuple.ToKind+" "+tuple.ToID)
			}
			if !slices.Equal(parents, wantParents) {
				t.Errorf("the edit states the parents %q, want %q", parents, wantParents)
			}
			statements = recorder.statements
			return nil
		})
		for _, statement := range statements {
			plan := explaintest.AnalyzedPlanUnder(t, ctx, database.Pool, statement.sql, []string{"set local enable_seqscan = off"}, statement.args...)
			for _, scan := range explaintest.ScanReads(t, plan) {
				if scan.Relation == "graph_tuples" {
					tuplesRead += scan.RowsRead
				}
			}
		}
		return tuplesRead
	}

	if read := edit(t); read > few {
		t.Errorf("an edit of 3 of the document's %d blocks reads %g tuples, want at most %d", len(after.blocks), read, few)
	}
	if _, err := database.Pool.Exec(ctx, `update document_block_versions set version = null where artifact_id = $1::uuid`, document.artifact); err != nil {
		t.Fatalf("owe the document its index: %v", err)
	}
	if read := edit(t); read < paragraphs {
		t.Errorf("an edit of a document that is owed its index reads %g tuples, want the parent of each of its %d paragraphs", read, paragraphs)
	}
}
