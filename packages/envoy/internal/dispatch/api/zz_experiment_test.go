package api

// Temporary experiment, not for commit: repeat the measurement of main's statement that
// cutControlReadsMainAsHead compares and log, for each counted run, each arm's blocks and walk and
// the transaction's per-relation block fetches the run added.

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/explaintest"
)

func TestZZCutReadsRepeat(t *testing.T) {
	built := newCutReadsCorpus(t, cutReadsCounts, false)
	database, cut := built.database, built.cut
	args := searchMeaningQueryArguments(asof.WithCut(t.Context(), cut), searchParameters{text: searchAtCutQuery, project: built.project, limit: searchDefaultLimit,
		who: model.Actor{Kind: "user", ID: "alice"}, viewer: everyProjectViewer}, queryVector(), (&fakeEmbedder{}).Identity())
	mainSQL, err := asof.Bind(cutMainMeaningQuery(store.TextVersions{Cut: cut.Time()}, true, meaningOneProject), cut)
	if err != nil {
		t.Fatal(err)
	}
	main := explaintest.Statement{SQL: mainSQL, Args: args}
	dir := os.Getenv("ZZ_DIR")
	iterations := 10
	if n, err := strconv.Atoi(os.Getenv("ZZ_N")); err == nil {
		iterations = n
	}
	readers, _ := strconv.Atoi(os.Getenv("ZZ_READERS"))
	stop := make(chan struct{})
	var wg sync.WaitGroup
	for range readers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				zzExplain(t, database, main)
			}
		}()
	}
	if os.Getenv("ZZ_EVICT") != "" {
		if _, err := database.Pool.Exec(t.Context(), "create extension if not exists pg_buffercache"); err != nil {
			t.Fatal(err)
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				_, _ = database.Pool.Exec(t.Context(), "select pg_buffercache_evict_relation('public.embeddings'::regclass)")
				time.Sleep(2 * time.Millisecond)
			}
		}()
	}
	if scanners, _ := strconv.Atoi(os.Getenv("ZZ_SCANNERS")); scanners > 0 {
		if _, err := database.Pool.Exec(t.Context(), "create extension if not exists pg_buffercache"); err != nil {
			t.Fatal(err)
		}
		config := database.Pool.Config().Copy()
		config.MaxConns = int32(scanners)
		pool, err := pgxpool.NewWithConfig(t.Context(), config)
		if err != nil {
			t.Fatal(err)
		}
		defer pool.Close()
		for range scanners {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for {
					select {
					case <-stop:
						return
					default:
					}
					_, _ = pool.Exec(t.Context(), "begin; set local max_parallel_workers_per_gather = 0; select pg_buffercache_evict_relation('public.embeddings'::regclass); select count(*) from public.embeddings; commit")
				}
			}()
		}
	}
	for iteration := range iterations {
		plans, deltas := zzExplain(t, database, main)
		for run, plan := range plans {
			if dir != "" {
				if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("plan-%02d-%d.json", iteration, run)), plan, 0o644); err != nil {
					t.Fatal(err)
				}
			}
			t.Logf("ZZ iter=%d run=%d %s rels=%s", iteration, run, zzArms(t, database, plan), deltas[run])
		}
	}
	close(stop)
	wg.Wait()
}

func zzArms(t *testing.T, database *store.Store, plan json.RawMessage) string {
	tree := newSearchPlanTree(t, plan)
	catalog := newPlanIndexCatalog(database)
	arms, _ := tree.meaningArms(t, catalog)
	var out []string
	for _, kind := range searchIndexedKinds {
		nodes := arms[searchMeaningArmKinds[kind]]
		root := tree.nodes[nodes[0]]
		var walk float64
		for _, at := range nodes {
			if tree.relationOf(t, at, catalog) == "embeddings" && !tree.underRelation(t, at, "embeddings", catalog) {
				walk += tree.nodes[at].SharedHitBlocks + tree.nodes[at].SharedReadBlocks
			}
		}
		out = append(out, fmt.Sprintf("%s=%.0f/%.0f(h%.0f,r%.0f)", kind, root.SharedHitBlocks+root.SharedReadBlocks, walk, root.SharedHitBlocks, root.SharedReadBlocks))
	}
	return strings.Join(out, " ")
}

const zzRelStats = `select coalesce(jsonb_object_agg(c.oid::regclass::text, jsonb_build_array(pg_stat_get_xact_blocks_fetched(c.oid), pg_stat_get_xact_blocks_hit(c.oid))), '{}')::text
  from pg_class c where c.oid >= 16384 and pg_stat_get_xact_blocks_fetched(c.oid) > 0`

func zzExplain(t *testing.T, database *store.Store, statement explaintest.Statement) ([]json.RawMessage, []string) {
	t.Helper()
	ctx := t.Context()
	connection, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer connection.Release()
	types, literals := statementLiterals(t, connection, statement.SQL, statement.Args)
	tx, err := connection.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = tx.Rollback(ctx)
		_ = connection.Conn().Deallocate(ctx, explainSearchStatement)
	}()
	settings := append(searchScanSettings(searchMeaningScan, time.Minute), "set local jit = off", "set local plan_cache_mode = force_custom_plan")
	if os.Getenv("ZZ_COMBINE1") != "" {
		settings = append(settings, "set local io_combine_limit = 1")
	}
	for _, setting := range settings {
		if _, err := tx.Exec(ctx, setting); err != nil {
			t.Fatal(err)
		}
	}
	explainHoldPlannerInputs(t, tx, "zz")
	fence := newExplainFence(t, tx, "zz")
	prepare, execute := "prepare "+explainSearchStatement, "execute "+explainSearchStatement
	if len(types) > 0 {
		prepare += "(" + strings.Join(types, ", ") + ")"
		execute += "(" + strings.Join(literals, ", ") + ")"
	}
	if _, err := tx.Exec(ctx, prepare+" as "+statement.SQL); err != nil {
		t.Fatal(err)
	}
	explain := "explain (analyze, buffers, timing off, format json) " + execute
	message := []string{fence.lock, fence.check, explain, zzRelStats, explain, zzRelStats, explain, zzRelStats}
	results, err := tx.Conn().PgConn().Exec(ctx, strings.Join(message, ";\n")).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	stats := func(at int) map[string][2]int64 {
		var raw map[string][2]int64
		if err := json.Unmarshal(results[at].Rows[0][0], &raw); err != nil {
			t.Fatal(err)
		}
		return raw
	}
	before := stats(3)
	var plans []json.RawMessage
	var deltas []string
	for _, at := range []int{4, 6} {
		plans = append(plans, explaintest.OnePlan(t, results[at].Rows[0][0]))
		after := stats(at + 1)
		var names []string
		for name := range after {
			names = append(names, name)
		}
		sort.Strings(names)
		var parts []string
		var total int64
		for _, name := range names {
			fetched := after[name][0] - before[name][0]
			hit := after[name][1] - before[name][1]
			total += fetched
			if fetched != 0 && (strings.Contains(name, "embedding") || strings.Contains(name, "pg_toast")) {
				parts = append(parts, fmt.Sprintf("%s:%d/%d", name, fetched, hit))
			}
		}
		deltas = append(deltas, fmt.Sprintf("total:%d,%s", total, strings.Join(parts, ",")))
		before = after
	}
	return plans, deltas
}
