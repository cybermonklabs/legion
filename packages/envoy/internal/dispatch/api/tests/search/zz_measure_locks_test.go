//go:build testhooks

package search_test

import (
	"context"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestMeasureCandidateLocks(t *testing.T) {
	w := newArmsWorld(t, "MLKA", testserver.TestServerOptions{})
	ctx := t.Context()
	apitest.SeedExec(t, w.database, "277 more projects", `insert into projects (key, name, default_assignee)
		select 'MZ' || chr(65 + g / 26) || chr(65 + g % 26), 'P' || g, 'alice' from generate_series(1, 277) g`)
	graphs(t, w.database)
	var parts int
	if err := w.database.Pool.QueryRow(ctx, `select count(*) from pg_inherits where inhparent = 'public.meaning_vectors'::regclass`).Scan(&parts); err != nil {
		t.Fatal(err)
	}
	t.Logf("MEASURE partitions %d", parts)
	testserver.EndSearchStatementsAt(t, w.served, 12*time.Hour)

	arm := vectorPartsProbeArm("measure")
	statement := func(projects []string) (string, []any) {
		item := vectorPartsItem(t, arm, searchkit.MeaningCandidatesItemForTest, w.embedder.Identity(), []string{}, []string{}, []string{}, projects,
			[]string{"MLKA"}, []string{"none"}, []string{"none"}, []float64{0.1})
		return item.SQL, item.Args
	}
	for round := range 4 {
		for _, row := range []struct {
			name     string
			projects []string
			reader   bool
		}{{"empty list", []string{}, false}, {"null", nil, false}, {"empty list after the reader's locks", []string{}, true}, {"null after the reader's locks", nil, true}} {
			tx := vectorPartsTx(t, w.database)
			before := 0
			if row.reader {
				if _, err := tx.Exec(ctx, searchkit.MeaningVectorLocksSQLForTest, []string(nil)); err != nil {
					t.Fatal(err)
				}
				before = len(vectorPartsLocked(t, tx))
			}
			sql, args := statement(row.projects)
			rows, err := tx.Query(ctx, "explain (analyze, summary on) "+sql, args...)
			if err != nil {
				t.Fatal(err)
			}
			times := ""
			for rows.Next() {
				var line string
				if err := rows.Scan(&line); err != nil {
					t.Fatal(err)
				}
				if strings.HasPrefix(line, "Planning Time") || strings.HasPrefix(line, "Execution Time") {
					times += line + "; "
				}
			}
			if err := rows.Err(); err != nil {
				t.Fatal(err)
			}
			t.Logf("MEASURE statement round %d, %s: locks before %d, after %d; %s", round, row.name, before, len(vectorPartsLocked(t, tx)), times)
			_ = tx.Rollback(ctx)
		}
	}

	w.served.Hooks.MeaningItemRewrite = func(sql string) string {
		if !strings.HasPrefix(sql, "/* meaning candidates ") {
			return sql
		}
		return strings.Replace(sql, "select true, coalesce((select jsonb_agg", "select (select true from pg_sleep(1)), coalesce((select jsonb_agg", 1)
	}
	for _, query := range []url.Values{{"q": {searchAtCutQuery}}, {"q": {searchAtCutQuery}, "project": {"MLKA"}}} {
		for round := range 2 {
			var mu sync.Mutex
			ran := map[string][]string{}
			w.served.Hooks.BeforeMeaningItem = func(_ context.Context, seen core.MeaningItemSeen) []string {
				name := fmt.Sprintf("m_%s_%d", core.MeaningItemSeenRoleForTest(&seen), core.MeaningItemSeenConnForTest(&seen))
				mu.Lock()
				ran[name] = append(ran[name], searchkit.MeaningItemMarkerForTest[core.MeaningItemSeenKindForTest(&seen)]+" "+core.MeaningItemSeenGraphForTest(&seen))
				mu.Unlock()
				return []string{"set local application_name = '" + name + "'"}
			}
			most, stop, done := map[string]string{}, make(chan struct{}), make(chan struct{})
			watch := ownConnection(t, w.database)
			go func() {
				defer close(done)
				for {
					rows, err := watch.Query(context.Background(), `select a.application_name, a.query like '/* meaning candidates %' or true,
						count(*) filter (where c.relkind = 'r'), count(*) filter (where c.relkind = 'i')
						from pg_stat_activity a left join pg_locks l on l.pid = a.pid and l.locktype = 'relation'
						left join pg_class c on c.oid = l.relation and starts_with(c.relname, 'meaning_vectors_p_')
						where a.datname = current_database() and starts_with(a.application_name, 'm_') group by 1, 2`)
					if err != nil {
						t.Error(err)
						return
					}
					for rows.Next() {
						var name string
						var ignored bool
						var tables, indexes int
						if err := rows.Scan(&name, &ignored, &tables, &indexes); err != nil {
							t.Error(err)
						}
						if got := fmt.Sprintf("%5d parts and %5d indexes", tables, indexes); got > most[name] {
							most[name] = got
						}
					}
					rows.Close()
					select {
					case <-stop:
						return
					case <-time.After(20 * time.Millisecond):
					}
				}
			}()
			w.search(t, armsTarget("/api/v1/search", query))
			close(stop)
			<-done
			names := []string{}
			for name := range ran {
				names = append(names, name)
			}
			slices.Sort(names)
			for _, name := range names {
				t.Logf("MEASURE search project=%q round %d, connection %s ran %v and locked at most %s", query.Get("project"), round, name, ran[name], most[name])
			}
		}
	}
	w.served.Hooks.BeforeMeaningItem, w.served.Hooks.MeaningItemRewrite = nil, nil
	for name, viewer := range map[string]model.Viewer{"no project": {}, "every project": apitest.EveryProjectViewer, "MLKA alone": {Sees: []string{"MLKA"}}} {
		answer := twinRead(t, w.database, w.vectorArmWorld, viewer, "", nil)
		t.Logf("MEASURE a reader of %s is answered %d items: %v", name, len(answer.Items), answer.Items)
	}
}
