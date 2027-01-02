package refs

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/explaintest"
)

func TestScratchTimeOfTheCheck(t *testing.T) {
	fixture := newReferencedByArmsFixture(t)
	ctx, pool := context.Background(), fixture.database.Pool
	for _, statement := range []string{
		`insert into refs (from_kind, from_id, to_kind, to_id, kind) select 'artifact', gen_random_uuid()::text, 'issue', 'OTHER-' || (1 + n % 60000), 'mentions' from generate_series(1, 600000) n`,
		`insert into refs (from_kind, from_id, to_kind, to_id, kind) select 'comment', gen_random_uuid()::text, 'issue', 'OTHER-' || (1 + n % 60000), 'mentions' from generate_series(1, 200000) n`,
		`insert into refs (from_kind, from_id, to_kind, to_id, kind) select case when n % 2 = 0 then 'artifact' else 'comment' end, gen_random_uuid()::text, 'issue', 'ACME-1', 'mentions' from generate_series(1, 400) n`,
		`analyze refs`,
	} {
		began := time.Now()
		if _, err := pool.Exec(ctx, statement); err != nil {
			t.Fatal(err)
		}
		t.Logf("TIMES seed %v", time.Since(began))
	}
	query := referencedByQueryFor(fixture.issue, ReferencedByDetails, referencedByBob)
	who := referencedByBob.actor()
	for range 5 {
		began := time.Now()
		page, err := ReferencedByRows(ctx, pool, who, query, 0, 50)
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("TIMES page %v, %d rows", time.Since(began), len(page.Edges))
	}
	candidates, err := readReferencedByCandidates(ctx, pool, candidatesStatement(), fixture.issue)
	if err != nil {
		t.Fatal(err)
	}
	argument, err := readerAccess(who)
	if err != nil {
		t.Fatal(err)
	}
	for _, size := range []int{32, 64, 128, len(candidates)} {
		keys := make([]inEdgeKey, size)
		for index := range keys {
			keys[index] = candidates[index].key
		}
		sql, args, err := edgeRowsStatement(who, argument, Query{Direction: "in", Kind: "issue", ID: fixture.issue, list: checkRead(keys)})
		if err != nil {
			t.Fatal(err)
		}
		for _, mode := range explaintest.PlanCacheModes {
			plan := explaintest.ExplainBuffered(t, ctx, pool, explaintest.Statement{SQL: sql + edgeRowsOrder, Args: args}, mode, "json")
			for _, node := range explaintest.Nodes(t, plan) {
				if node.Relation == "refs" || len(node.Index) > 5 && node.Index[:5] == "refs_" {
					cond := node.IndexCond
					if len(cond) > 400 {
						cond = cond[:200] + " ... " + cond[len(cond)-160:]
					}
					t.Logf("TIMES batch %d under %s: %s index %s, %.0f pages, %.0f rows, by %s", size, mode, node.Type, node.Index, node.SharedHitBlocks+node.SharedReadBlocks, node.Rows, cond)
				}
			}
		}
	}
}
