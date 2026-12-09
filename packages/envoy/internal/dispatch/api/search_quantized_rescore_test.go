package api

import (
	"context"
	"strconv"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// binaryCandidatesOf is a window arm's candidates over the binary graph of kind, as the arm's
// candidate CTEs give them (searchMeaningBinaryCandidates), over the windows of model alone and
// the query's vector at $1: a walk of pool windows, of which it keeps depth, answered as their
// ids in the order the arm reads them. TestMeaningFullBinaryWalkRescoresByExactCosine and
// TestMeaningRecallOnFixedRealModelVectors both measure it.
func binaryCandidatesOf(kind, model string, pool, depth int) string {
	source := ` from embeddings e where e.kind='` + kind + `' and e.embedding is not null and e.model='` + model + `'`
	return "with " + searchMeaningBinaryCandidates("measured", "e.id", source, source, pool, depth, "$1::vector") +
		"last as (select 1) select id from measured_candidates order by distance, id"
}

// exactCosineOrder is the ids of the limit windows of kind and model nearest literal by exact
// cosine, `+ 0` keeping every index from serving the order: the oracle the binary candidates are
// held to.
func exactCosineOrder(t *testing.T, database *store.Store, kind, model, literal string, limit int) []string {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `select id from embeddings where kind = $2 and model = $3
		order by (embedding <=> $1::vector) + 0, id limit $4`, literal, kind, model, limit)
	if err != nil {
		t.Fatal(err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return ids
}

// binaryWalkRead is what the plan of a binary candidates statement read (readBinaryWalk): whether
// its walk took every window of its pool (full), read the binary graph (walked), rescored a window
// by its tuple address, a Tid Scan (rescored), and read embeddings outside the graph and the
// rescore, the exact fallback (fallback).
type binaryWalkRead struct {
	full, walked, rescored, fallback bool
}

// readBinaryWalk explains statement, a binary candidates statement named measured
// (binaryCandidatesOf), analyzed with literal at $1 under settings, and answers what its plan read
// of index, the binary graph its walk is to read, for a walk of pool windows, and the plan.
func readBinaryWalk(t *testing.T, database *store.Store, statement, literal string, settings []string, index string, pool int) (binaryWalkRead, []byte) {
	t.Helper()
	var raw []byte
	runSearchStatement(t, t.Context(), database, "explain (analyze,format json) "+statement, []any{literal}, settings,
		func(r pgx.CollectableRow) error { return r.Scan(&raw) })
	var read binaryWalkRead
	for _, node := range explaintest.Nodes(t, explaintest.OnePlan(t, raw)) {
		switch {
		case node.SubplanName == "CTE measured_walk" && node.Rows == float64(pool) && node.Loops == 1:
			read.full = true
		case node.Index == index && node.Loops > 0:
			read.walked = true
		case node.Type == "Tid Scan" && node.Loops > 0:
			read.rescored = true
		case node.Relation == "embeddings" && node.Index != index && node.Loops > 0:
			read.fallback = true
		}
	}
	return read, raw
}

// A window nearest by Hamming distance between binary keys need not be nearest by cosine, and the
// binary candidates answer the cosine order. The fixture holds both in a comment_block walk of
// rescorePool windows over the comment windows' binary graph, of which the candidates keep
// rescoreDepth: hamming-nearest, whose bits all match the query's, and cosine-nearest, one bit
// off. The production candidate builder (searchMeaningBinaryCandidates) must put the exact-cosine
// winner first, from a full walk of the binary graph and with no whole-kind fallback read; random
// background vectors only fill the walk, and the oracle is the exact cosine sort. The negative
// control is the binary order itself, which puts hamming-nearest first. A second statement over
// fewer windows than the pool holds the short walk to the exact fallback: it answers every window
// in exact cosine order, and its plan reads the kind's windows outside the walk.
func TestMeaningFullBinaryWalkRescoresByExactCosine(t *testing.T) {
	t.Parallel()
	const rescoreDepth, rescorePool = 100, 200
	database := storetest.Open(t)
	ctx := context.Background()
	query, nearest, misleading := make([]float32, embed.Dimension), make([]float32, embed.Dimension), make([]float32, embed.Dimension)
	for n := range query {
		query[n] = 1
		nearest[n] = 1
		misleading[n] = 0.0001
	}
	nearest[0] = -0.001
	misleading[0] = 1
	insert := func(t *testing.T, model string, background int) {
		t.Helper()
		ids := []string{"cosine-nearest", "hamming-nearest"}
		literals := []string{embed.Literal(nearest), embed.Literal(misleading)}
		for n := range background {
			id := "rescore-background-" + strconv.Itoa(n)
			ids = append(ids, id)
			literals = append(literals, embed.Literal(asOfSyntheticQueryVector(id)))
		}
		if _, err := database.Pool.Exec(ctx, `insert into embeddings(kind,id,text_snapshot,content_hash,model,embedding)
 select 'comment_block',$3 || '/' || id,'test','test',$3,vector::vector from unnest($1::text[],$2::text[]) v(id,vector)`, ids, literals, model); err != nil {
			t.Fatal(err)
		}
	}
	insert(t, "quantized-full", 5*rescoreDepth)
	insert(t, "quantized-short", rescoreDepth/2)
	var binaryFirst string
	if err := database.Pool.QueryRow(ctx, `select id from embeddings where kind='comment_block' and embedding is not null and model='quantized-full' order by binary_quantize(embedding)::bit(1536) <~> binary_quantize($1::vector)::bit(1536) limit 1`, embed.Literal(query)).Scan(&binaryFirst); err != nil {
		t.Fatal(err)
	}
	if binaryFirst != "quantized-full/hamming-nearest" {
		t.Fatalf("the negative control's binary winner is %q, want quantized-full/hamming-nearest", binaryFirst)
	}
	settings := append(searchScanSettings(searchMeaningScans[meaningWalkBinary], searchStatementBound), searchPlanSettings...)
	for _, row := range []struct {
		model string
		full  bool
		rows  int
	}{
		{"quantized-full", true, rescoreDepth},
		{"quantized-short", false, rescoreDepth/2 + 2},
	} {
		t.Run(row.model, func(t *testing.T) {
			statement := binaryCandidatesOf("comment_block", row.model, rescorePool, rescoreDepth)
			var got []string
			runSearchStatement(t, ctx, database, statement, []any{embed.Literal(query)}, settings, func(r pgx.CollectableRow) error {
				var id string
				if err := r.Scan(&id); err != nil {
					return err
				}
				got = append(got, id)
				return nil
			})
			exact := exactCosineOrder(t, database, "comment_block", row.model, embed.Literal(query), rescoreDepth)
			if len(got) != row.rows || len(exact) == 0 || got[0] != exact[0] || exact[0] != row.model+"/cosine-nearest" {
				t.Fatalf("the candidates are %d rows, the first %q; the exact sort's first is %q; want %d rows led by %s/cosine-nearest",
					len(got), got[:min(1, len(got))], exact[:min(1, len(exact))], row.rows, row.model)
			}
			if !row.full {
				for at := range got {
					if got[at] != exact[at] {
						t.Fatalf("the short walk's fallback answers %q at %d; the exact sort answers %q", got[at], at, exact[at])
					}
				}
			}
			read, raw := readBinaryWalk(t, database, statement, embed.Literal(query), settings, searchMeaningArmIndexes["comment"], rescorePool)
			if !read.walked || read.full != row.full || read.rescored != row.full || read.fallback == row.full {
				t.Fatalf("the walk read the binary graph %t, was full %t, rescored a window by its address %t and the fallback read embeddings %t; want true, %t, %t and %t:\n%s",
					read.walked, read.full, read.rescored, read.fallback, row.full, row.full, !row.full, raw)
			}
		})
	}
}
