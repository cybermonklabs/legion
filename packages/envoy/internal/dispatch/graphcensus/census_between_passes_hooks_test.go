//go:build testhooks

package graphcensus_test

import (
	"context"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphcensus"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const largeVersionItems = 2001

const storedPlacements = `
	select from_id, string_agg(case kind when 'state' then to_id else kind end, ' ' order by seq)
	from graph_tuples
	where from_kind = 'block' and from_id = any($1) and kind in ('state', 'in_document', 'part_of')
	group by from_id`

type blockReaders struct {
	edges  []string
	count  int
	placed map[string]string
}

func readOfBlocks(t *testing.T, database *store.Store, statement string, blocks []string) map[string]string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), statement, blocks)
	if err != nil {
		t.Fatalf("read the blocks %v: %v", blocks, err)
	}
	read := map[string]string{}
	var block, answer string
	if _, err := pgx.ForEachRow(rows, []any{&block, &answer}, func() error {
		read[block] = answer
		return nil
	}); err != nil {
		t.Fatalf("read the blocks %v: %v", blocks, err)
	}
	return read
}

func readPlacements(t *testing.T, database *store.Store, refKey string, blocks []string) blockReaders {
	t.Helper()
	ctx := context.Background()
	rows, err := database.Pool.Query(ctx, `
		select from_id from graph_edges
		where from_kind = 'block' and kind = 'part_of' and to_kind = 'artifact' and to_id = $1
	`, refKey)
	if err != nil {
		t.Fatalf("read the blocks graph_edges places in %s: %v", refKey, err)
	}
	edges, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the blocks graph_edges places in %s: %v", refKey, err)
	}
	slices.Sort(edges)
	counts, err := refs.BacklinkCounts(ctx, database.Pool, model.Actor{Kind: "user", ID: "alice"}, graphstore.KindArtifact, []string{refKey}, nil)
	if err != nil {
		t.Fatalf("count the backlinks of %s: %v", refKey, err)
	}
	return blockReaders{edges: edges, count: counts[refKey], placed: readOfBlocks(t, database, graphcensus.BlockPlacements, blocks)}
}

func requirePlacements(t *testing.T, database *store.Store, moment, refKey string, stored map[string]string, want blockReaders) {
	t.Helper()
	blocks := slices.Sorted(maps.Keys(stored))
	if held := readOfBlocks(t, database, storedPlacements, blocks); !maps.Equal(held, stored) {
		t.Fatalf("%s the store holds the rows %v, want %v", moment, held, stored)
	}
	among := func(edges []string) []string {
		return slices.DeleteFunc(slices.Clone(edges), func(block string) bool { return !slices.Contains(blocks, block) })
	}
	got := readPlacements(t, database, refKey, blocks)
	t.Logf("%s: rows %v; graph_edges places %d blocks, %v among them; the count is %d; the census reads %v",
		moment, stored, len(got.edges), among(got.edges), got.count, got.placed)
	if !slices.Equal(got.edges, want.edges) {
		t.Errorf("%s graph_edges places %d blocks in the document, %v among them, want %d and %v",
			moment, len(got.edges), among(got.edges), len(want.edges), among(want.edges))
	}
	if got.count != want.count {
		t.Errorf("%s the document's backlink count is %d, want %d", moment, got.count, want.count)
	}
	if !maps.Equal(got.placed, want.placed) {
		t.Errorf("%s the census reads the placements %v, want %v", moment, got.placed, want.placed)
	}
	report, err := graphcensus.StoreCensus(context.Background(), database.Pool.Config().ConnString(), false, nil)
	if err != nil {
		t.Fatalf("%s take the store census: %v", moment, err)
	}
	for _, kind := range report.Kinds {
		if kind.Kind == refs.BlockNodeKind && (kind.Rows == 0 || kind.RowDifferences+kind.NodeDifferences != 0) {
			t.Errorf("%s the census of %d block rows reads the differences %+v and %+v, want rows and no difference",
				moment, kind.Rows, kind.ReportedRows, kind.ReportedNodes)
		}
	}
}

func TestEachReaderPlacesTheBlocksOfALargeVersionBetweenItsTwoPasses(t *testing.T) {
	ctx := context.Background()
	rig := newWritersRig(t)
	issue := decoded[struct {
		Key string `json:"key"`
	}](t, rig.request(t, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "SIZE", "title": "A large document", "spec": "# Spec\n\nA large document.\n",
	}, "alice", http.StatusCreated)).Key
	upload := func(body map[string]any) model.Artifact {
		t.Helper()
		body["name"] = "large.md"
		return decoded[struct {
			Artifact model.Artifact `json:"artifact"`
		}](t, rig.request(t, http.MethodPost, "/api/v1/issues/"+issue+"/artifacts", body, "alice", http.StatusCreated)).Artifact
	}
	decision := func(id, words string) string { return ":::decision{#" + id + "}\n" + words + "\n:::\n\n" }

	small := decision("kept", "We keep one store.")
	document := upload(map[string]any{"content": small + decision("removed", "We keep a cache.")})
	kept, removed, added := document.RefKey+"#kept", document.RefKey+"#removed", document.RefKey+"#added"
	before := readPlacements(t, rig.database, document.RefKey, []string{kept, removed, added})
	if !slices.Contains(before.edges, kept) || !slices.Contains(before.edges, removed) || before.count != len(before.edges) {
		t.Fatalf("graph_edges places %v in the small version and the count is %d, want both decisions and one count for each block",
			before.edges, before.count)
	}
	upload(map[string]any{
		"content":      small + decision("added", "We add a queue.") + strings.Repeat("- item\n", largeVersionItems),
		"precondition": rig.uploadBase(t, document.ID),
	})

	placement := graphstore.TuplePartOf + ">artifact:" + document.RefKey
	joined := refs.TupleInDocument + ">artifact:" + document.RefKey + "," + placement
	between := blockReaders{
		edges:  slices.DeleteFunc(slices.Clone(before.edges), func(block string) bool { return block == removed }),
		count:  len(before.edges) - 1,
		placed: map[string]string{kept: joined, removed: joined, added: placement},
	}
	requirePlacements(t, rig.database, "between the passes, with the rows whole,", document.RefKey, map[string]string{
		kept: "in_document part_of live", removed: "in_document part_of live gone", added: "part_of live",
	}, between)
	storetest.LeaveFirstRowsToPlacements(t, rig.database)
	requirePlacements(t, rig.database, "between the passes, with the rows short,", document.RefKey, map[string]string{
		kept: "part_of", removed: "part_of gone", added: "part_of live",
	}, between)

	if tick, err := rig.documents.ReconcileBlockIndex(ctx, docs.BlockIndexCursors{}, nil); err != nil || tick.Documents != 1 {
		t.Fatalf("the second pass indexed %d documents, %v, want the large one", tick.Documents, err)
	}
	rows, err := rig.database.Pool.Query(ctx, `select node_address from document_blocks where artifact_id = $1`, document.ID)
	if err != nil {
		t.Fatalf("read the blocks of the large version: %v", err)
	}
	indexed, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the blocks of the large version: %v", err)
	}
	slices.Sort(indexed)
	if len(indexed) <= largeVersionItems || !slices.Contains(indexed, added) || slices.Contains(indexed, removed) {
		t.Fatalf("the second pass left %d block rows, want more than %d, the added decision's among them and not the removed one's",
			len(indexed), largeVersionItems)
	}
	requirePlacements(t, rig.database, "after the second pass", document.RefKey, map[string]string{
		kept: "part_of", removed: "part_of gone", added: "part_of live in_document",
	}, blockReaders{
		edges: indexed, count: len(indexed), placed: map[string]string{kept: joined, removed: joined, added: joined},
	})
}
