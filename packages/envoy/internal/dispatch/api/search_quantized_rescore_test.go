package api

import (
	"context"
	"strconv"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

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
			statement := "with " + searchMeaningBinaryCandidates("measured", "e.id",
				` from embeddings e where e.kind='comment_block' and e.embedding is not null and e.model='`+row.model+`'`, rescorePool, rescoreDepth, "$1::vector") +
				"last as (select 1) select id from measured_candidates order by distance, id"
			var got []string
			runSearchStatement(t, ctx, database, statement, []any{embed.Literal(query)}, settings, func(r pgx.CollectableRow) error {
				var id string
				if err := r.Scan(&id); err != nil {
					return err
				}
				got = append(got, id)
				return nil
			})
			exactRows, err := database.Pool.Query(ctx, `select id from embeddings where kind='comment_block' and model=$2
				order by (embedding <=> $1::vector)+0, id limit $3`, embed.Literal(query), row.model, rescoreDepth)
			if err != nil {
				t.Fatal(err)
			}
			exact, err := pgx.CollectRows(exactRows, pgx.RowTo[string])
			if err != nil {
				t.Fatal(err)
			}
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
			var raw []byte
			runSearchStatement(t, ctx, database, "explain (analyze,format json) "+statement, []any{embed.Literal(query)}, settings,
				func(r pgx.CollectableRow) error { return r.Scan(&raw) })
			full, walked, rescored, fallback := false, false, false, false
			for _, node := range explaintest.Nodes(t, explaintest.OnePlan(t, raw)) {
				if node.SubplanName == "CTE measured_walk" && node.Rows == float64(rescorePool) && node.Loops == 1 {
					full = true
				}
				if node.Index == searchMeaningArmIndexes["comment"] && node.Loops > 0 {
					walked = true
				}
				if node.Type == "Tid Scan" && node.Loops > 0 {
					rescored = true
				}
				if node.Relation == "embeddings" && node.Index != searchMeaningArmIndexes["comment"] && node.Type != "Tid Scan" && node.Loops > 0 {
					fallback = true
				}
			}
			if !walked || full != row.full || rescored != row.full || fallback == row.full {
				t.Fatalf("the walk read the binary graph %t, was full %t, rescored a window by its address %t and the fallback read embeddings %t; want true, %t, %t and %t:\n%s",
					walked, full, rescored, fallback, row.full, row.full, !row.full, raw)
			}
		})
	}
}
