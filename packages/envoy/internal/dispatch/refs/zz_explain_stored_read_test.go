package refs

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// Throwaway measurement (not for the branch): the stored read of 13c28ed0 against this change's,
// on a miss and on a hit, by EXPLAIN ANALYZE and by 300 timed executions each.
var explainOldStoredSQL = `
	select (select c.count from public.issue_backlink_counts c
			where c.issue_key = $1 and c.definition_id = d.id and c.part = '')
		+ coalesce((select c.count from public.issue_backlink_counts c
			where c.issue_key = $1 and c.definition_id = d.id and c.part = (` + graphstore.BoundAuthorSQL("$3") + `)::text), 0)
	from public.backlink_count_definitions d
	where d.id = $2 and case when d.catalog_rows = (` + backlinkCatalogRowsSQL("$4", "$5", "$6") + `) then true
		else d.catalog_fingerprint = public.backlink_count_fingerprint_of($4, $5, $6) end`

func TestZZExplainStoredRead(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	newBacklinkSeed(t, database)
	process := newBacklinkProcess(t, database, "explain-stored-read", thisBacklinkBuild())
	definition := process.current(t)
	_, args := storedBacklinkCountStatement("ACME-2", definition.ID, thisBacklinkBuild(), model.Actor{})
	run := func(when string) {
		for _, s := range []struct{ name, sql string }{{"old", explainOldStoredSQL}, {"new", backlinkStoredSQL}} {
			rows, err := database.Pool.Query(ctx, "explain (analyze, buffers, timing) "+s.sql, args...)
			if err != nil {
				t.Fatal(err)
			}
			plan := ""
			for rows.Next() {
				var line string
				if err := rows.Scan(&line); err != nil {
					t.Fatal(err)
				}
				plan += line + "\n"
			}
			rows.Close()
			fmt.Printf("EXPLAIN-STORED-READ %s %s\n%s\n", when, s.name, plan)
			for range 50 {
				if _, err := database.Pool.Exec(ctx, s.sql, args...); err != nil {
					t.Fatal(err)
				}
			}
			started := time.Now()
			for range 300 {
				if _, err := database.Pool.Exec(ctx, s.sql, args...); err != nil {
					t.Fatal(err)
				}
			}
			fmt.Printf("TIMED-STORED-READ %s %s mean_ms=%.3f (300 executions, each a round trip)\n", when, s.name,
				float64(time.Since(started).Microseconds())/300/1000)
		}
	}
	run("miss-before-fill")
	process.fill(t, database)
	run("hit-after-fill")
}
