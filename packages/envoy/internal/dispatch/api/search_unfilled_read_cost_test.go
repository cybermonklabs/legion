package api

import (
	"context"
	"encoding/json"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// The settings of TestUnfilledExactReadsCostOnTheSeed: the seeded database it reads, and how many
// timed runs each arm's read takes after one untimed warm run.
const (
	unfilledReadCostURLEnv  = "DISPATCH_UNFILLED_READ_COST_URL"
	unfilledReadCostRunsEnv = "DISPATCH_UNFILLED_READ_COST_RUNS"
	// unfilledReadCostTotalsEnv, where set, also explains one meaning search's statement over
	// every project on the seed (unfilledTotalsPlan), for the totals' probe of search_items.
	unfilledReadCostTotalsEnv = "DISPATCH_UNFILLED_READ_COST_TOTALS"
)

// unfilledExactRead is one arm's exact read of embeddings for one project while the meaning vector
// fill is not done: the windows of its kind in the project, each joined to its owner by the
// owner's key, passed only where the owner is still in the project and its reader may read it,
// scored by the full vector and sorted exactly (`+ 0` keeps every graph out), under the arm's
// candidate limit: the shape of the arms' exact read before the fill (meaningVectorParams.beforeFill)
// with each kind's owner joined by its key. The arguments are $1 the project, $2 the viewer, $3 the
// query vector, $4 the embedder's identity and $5 the acting credential.
func unfilledExactRead(kind, selection, owners, live string) string {
	return `with q as materialized (select $1::text as project, $2::jsonb as viewer)
select ` + selection + `, e.embedding <=> $3::vector as distance
  from embeddings e` + owners + `, q
 where e.kind = '` + kind + `' and e.project_key = q.project and e.embedding is not null and e.model = $4
   and ` + live + `
   and ` + searchReadable("e.project_key") + `
 order by (e.embedding <=> $3::vector) + 0
 ` + searchWindowLimit
}

// unfilledExactReads are the issue, ask and message arms' reads (unfilledExactRead).
var unfilledExactReads = []struct{ arm, kind, sql string }{
	{"issue", "issue", unfilledExactRead("issue", "i.key as id",
		`
  join lateral (select * from issues i where i.key = e.id limit 1) i on true`,
		`i.project_key = e.project_key and `+refs.VisibleKind("issue", "i.key", "$5"))},
	{"ask", "ask_part", unfilledExactRead("ask_part", "k.id::text as id",
		meaningVectorAskOwners(windowItemUUID),
		`coalesce(i.project_key, a.project_key) = e.project_key and `+refs.VisibleKind("ask", "k.id::text", "$5"))},
	{"message", "message_block", unfilledExactRead("message_block", "m.id::text as id",
		`
  join lateral (select * from messages m where m.id = `+windowItemUUID+` limit 1) m on true
  join issues i on i.key = m.issue_key`,
		`i.project_key = e.project_key and m.deleted_at is null and `+refs.VisibleKind("message", "m.id::text", "$5"))},
}

// TestUnfilledExactReadsCostOnTheSeed times each of the issue, ask and message arms' exact read
// of embeddings (unfilledExactReads) in the seeded database's largest project, the one with the
// most windows of the three kinds, as an arm reads it while the meaning vector fill has not
// recorded itself done. Each run takes the vector of another window of the arm's kind in the
// project as its query; the read runs once untimed, then DISPATCH_UNFILLED_READ_COST_RUNS times
// (default 50), in a read-only REPEATABLE READ transaction under the meaning scan's settings, and
// the test prints its p50, p95, p99 and maximum, the rows each run answered, its plan (EXPLAIN
// ANALYZE, BUFFERS) and the counts it read over.
//
// It is an opt-in measurement: DISPATCH_UNFILLED_READ_COST_URL names a copy of a database
// dispatch-seed filled, which the test migrates to this tree's schema and whose fill record it
// sets not done where it reads done. CI never sets it, and it fails no bound.
func TestUnfilledExactReadsCostOnTheSeed(t *testing.T) {
	// Not parallel: it times reads with a wall clock, and the cores and Postgres's shared buffers are
	// the whole process's and server's, which the package's parallel tests would share.
	databaseURL := os.Getenv(unfilledReadCostURLEnv)
	if databaseURL == "" {
		t.Skip(unfilledReadCostURLEnv + " is unset")
	}
	runs := asOfSyntheticSetting(t, unfilledReadCostRunsEnv, 50, strconv.Atoi)
	ctx := context.Background()
	database, err := store.Open(ctx, databaseURL)
	if err != nil {
		t.Fatalf("open %s: %v", unfilledReadCostURLEnv, err)
	}
	defer database.Pool.Close()
	started := time.Now()
	if err := database.Migrate(ctx); err != nil {
		t.Fatalf("migrate the seeded database: %v", err)
	}
	t.Logf("migrated the seeded database in %v", time.Since(started).Round(time.Second))
	pool := database.Pool
	var found string
	if err := pool.QueryRow(ctx, `select row_to_json(f)::text from meaning_vectors_fill f`).Scan(&found); err != nil {
		t.Fatalf("read the meaning vector fill's record: %v", err)
	}
	if _, err := pool.Exec(ctx, `update meaning_vectors_fill set done = false, paused = true where done`); err != nil {
		t.Fatalf("set the meaning vector fill's record not done: %v", err)
	}
	var fill string
	if err := pool.QueryRow(ctx, `select row_to_json(f)::text from meaning_vectors_fill f`).Scan(&fill); err != nil {
		t.Fatalf("read the meaning vector fill's record: %v", err)
	}
	t.Logf("meaning_vectors_fill as restored and migrated: %s; as timed: %s", found, fill)

	var project string
	var windows map[string]int
	if err := pool.QueryRow(ctx, `select project_key, jsonb_object_agg(kind, n) from (
		select project_key, kind, count(*) as n, sum(count(*)) over (partition by project_key) as total
		  from embeddings
		 where kind in ('issue', 'ask_part', 'message_block') and project_key is not null and embedding is not null
		 group by project_key, kind) c
		group by project_key, total order by total desc limit 1`).Scan(&project, &windows); err != nil {
		t.Fatalf("find the seed's largest project: %v", err)
	}
	var identity string
	if err := pool.QueryRow(ctx, `select model from embeddings where project_key = $1 and embedding is not null
		group by model order by count(*) desc limit 1`, project).Scan(&identity); err != nil {
		t.Fatalf("read the seed's embedder identity: %v", err)
	}
	var everyWindow string
	var unlabelled int
	if err := pool.QueryRow(ctx, `select (select jsonb_object_agg(kind, n)::text from (select kind, count(*) as n from embeddings
		where kind in ('issue', 'ask_part', 'message_block') and embedding is not null group by kind) k),
		(select count(*) from embeddings where kind in ('issue', 'ask_part', 'message_block') and embedding is not null and project_key is null)`).Scan(&everyWindow, &unlabelled); err != nil {
		t.Fatalf("read the seed's counts: %v", err)
	}
	t.Logf("largest project %s: windows %v; every project's windows %s, %d of them with no project label; embedder %s",
		project, windows, everyWindow, unlabelled, identity)

	viewer := access.VisibilityArgument(everyProjectViewer)
	credential := refs.VisibilityArg(model.Actor{Kind: "user", ID: "alice"})
	settings := searchScanSettings(searchMeaningScan, time.Minute)
	for _, read := range unfilledExactReads {
		queries := unfilledReadQueries(t, ctx, pool, project, read.kind, runs+1)
		if len(queries) == 0 {
			t.Logf("%s arm: %s holds no %s window", read.arm, project, read.kind)
			continue
		}
		arguments := func(run int) []any {
			return []any{project, viewer, queries[run%len(queries)], identity, credential}
		}
		timed := make([]time.Duration, 0, runs)
		answered := map[int]int{}
		for run := 0; run <= runs; run++ {
			elapsed, rows := unfilledReadRun(t, ctx, pool, settings, read.sql, arguments(run))
			if run > 0 {
				timed = append(timed, elapsed)
				answered[rows]++
			}
		}
		slices.Sort(timed)
		at := func(p float64) time.Duration {
			return timed[min(len(timed)-1, int(p*float64(len(timed))+0.999999)-1)].Round(time.Millisecond)
		}
		t.Logf("%s arm in %s (%d windows of %s): p50 %v, p95 %v, p99 %v, max %v over %d runs; rows answered %v",
			read.arm, project, windows[read.kind], read.kind, at(0.50), at(0.95), at(0.99), timed[len(timed)-1].Round(time.Millisecond), len(timed), answered)
		t.Logf("%s arm's plan:\n%s", read.arm, unfilledReadPlan(t, ctx, pool, settings, read.sql, arguments(0)))
	}
	if os.Getenv(unfilledReadCostTotalsEnv) != "" {
		unfilledTotalsPlan(t, ctx, database, project, identity)
	}
}

// unfilledTotalsPlan explains, with analyze and buffers, a meaning search of every project on the
// seed, by a word of the project's newest issue's title and the vector of one of its windows, in
// the statements of before the fill the seed is timed under, and logs each node of the plan that
// reads search_items with its index condition and filter: the totals' probe of each fused hit
// (searchBM25Totals) must bind both kind and id in its index condition, never test id as a filter.
func unfilledTotalsPlan(t *testing.T, ctx context.Context, database *store.Store, project, identity string) {
	t.Helper()
	var word, vector string
	if err := database.Pool.QueryRow(ctx, `select (regexp_match(lower(i.title), '[a-z]{5,}'))[1], e.embedding::text
		from issues i join embeddings e on e.kind = 'issue' and e.id = i.key and e.embedding is not null
		where i.project_key = $1 and i.title ~* '[a-z]{5,}' order by i.updated_at desc limit 1`, project).Scan(&word, &vector); err != nil {
		t.Fatalf("read a word and a vector of %s: %v", project, err)
	}
	var parsed []float32
	for _, field := range strings.Split(strings.Trim(vector, "[]"), ",") {
		value, err := strconv.ParseFloat(field, 32)
		if err != nil {
			t.Fatalf("parse the query vector: %v", err)
		}
		parsed = append(parsed, float32(value))
	}
	parameters := searchParameters{text: word, limit: searchDefaultLimit, viewer: everyProjectViewer, meaningVectorsBeforeFill: true}
	statement := parameters.statements().meaningEvery
	arguments := presentMeaningArguments(t, ctx, database, parameters, parsed, identity)
	tx, err := database.Pool.BeginTx(ctx, presentSearchTx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	for _, setting := range searchScanSettings(searchMeaningScan, time.Minute) {
		if _, err := tx.Exec(ctx, setting); err != nil {
			t.Fatal(err)
		}
	}
	rows, err := tx.Query(ctx, "explain (analyze, buffers) "+statement, arguments...)
	if err != nil {
		t.Fatalf("explain the meaning search of %q: %v", word, err)
	}
	var lines []string
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			t.Fatal(err)
		}
		lines = append(lines, line)
	}
	rows.Close()
	t.Logf("totals' probe: the meaning search of %q over every project, its reads of search_items:", word)
	for at, line := range lines {
		if !strings.Contains(line, "on search_items") {
			continue
		}
		t.Logf("  %s", strings.TrimSpace(line))
		for _, next := range lines[at+1 : min(at+5, len(lines))] {
			if trimmed := strings.TrimSpace(next); strings.HasPrefix(trimmed, "Index Cond") || strings.HasPrefix(trimmed, "Filter") || strings.HasPrefix(trimmed, "Rows Removed") || strings.HasPrefix(trimmed, "Buffers") {
				t.Logf("    %s", trimmed)
			}
		}
	}
	t.Logf("totals' probe: %s", lines[len(lines)-1])
}

// unfilledReadQueries answers up to n vectors of project's windows of kind, as query vectors.
func unfilledReadQueries(t *testing.T, ctx context.Context, pool *store.Pool, project, kind string, n int) []string {
	t.Helper()
	rows, err := pool.Query(ctx, `select embedding::text from embeddings
		where project_key = $1 and kind = $2 and embedding is not null order by md5(id) limit $3`, project, kind, n)
	if err != nil {
		t.Fatalf("read the query vectors of %s: %v", kind, err)
	}
	queries, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the query vectors of %s: %v", kind, err)
	}
	return queries
}

// unfilledReadRun runs statement once in a transaction as a meaning statement runs, and answers
// how long the statement took and how many rows it answered.
func unfilledReadRun(t *testing.T, ctx context.Context, pool *store.Pool, settings []string, statement string, arguments []any) (time.Duration, int) {
	t.Helper()
	tx, err := pool.BeginTx(ctx, presentSearchTx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	for _, setting := range settings {
		if _, err := tx.Exec(ctx, setting); err != nil {
			t.Fatalf("%s: %v", setting, err)
		}
	}
	started := time.Now()
	rows, err := tx.Query(ctx, statement, arguments...)
	if err != nil {
		t.Fatalf("run the exact read: %v", err)
	}
	n := 0
	for rows.Next() {
		n++
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("run the exact read: %v", err)
	}
	return time.Since(started), n
}

// unfilledReadPlan is the outline of statement's analyzed plan, with its buffers.
func unfilledReadPlan(t *testing.T, ctx context.Context, pool *store.Pool, settings []string, statement string, arguments []any) string {
	t.Helper()
	tx, err := pool.BeginTx(ctx, presentSearchTx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	for _, setting := range settings {
		if _, err := tx.Exec(ctx, setting); err != nil {
			t.Fatalf("%s: %v", setting, err)
		}
	}
	var plan json.RawMessage
	if err := tx.QueryRow(ctx, "explain (analyze, buffers, format json) "+statement, arguments...).Scan(&plan); err != nil {
		t.Fatalf("explain the exact read: %v", err)
	}
	return explaintest.Outline(t, explaintest.OnePlan(t, plan))
}
