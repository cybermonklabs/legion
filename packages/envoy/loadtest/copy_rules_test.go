package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/clock"
	dispatchapi "github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/graphcensus"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/textversions"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/internal/testwait"
)

type schemaColumn struct {
	Table     string
	Name      string
	DataType  string
	UDTName   string
	Generated bool
}

func isUUIDType(dataType, udtName string) bool {
	if strings.EqualFold(dataType, "uuid") {
		return true
	}
	u := strings.TrimPrefix(strings.ToLower(udtName), "_")
	return u == "uuid"
}

func isKeyNamedColumn(name string) bool {
	n := strings.ToLower(name)
	return n == "key" || strings.HasSuffix(n, "_key") || strings.HasSuffix(n, "_keys")
}

func isVectorType(udtName string) bool {
	switch strings.ToLower(udtName) {
	case "vector", "halfvec", "sparsevec":
		return true
	}
	return false
}

func isGlobalTextType(udtName string) bool {
	switch strings.ToLower(udtName) {
	case "text", "varchar", "json", "jsonb", "_text", "_varchar":
		return true
	}
	return false
}

// TestEveryTableOfTheSchemaHasACopyRule is the inventory test of Part B step 5: every base table
// of the migrated public schema has a rule in copyRules; every omit rule states why; every replicate table with TextCols
// lets scrubWhereClause select its private rows (it has PrivateScrubWhere, ProjectKeyCol, or
// IssueKeyCol); every text-bearing column, uuid column, and key-named column of a replicate table
// is classified by its rule, PKCols aside, which names the key the scrub updates by and no class;
// every text, varchar, json, jsonb and text array column of a global table, copied once, is
// classified by its rule in the same way; and every pgvector column of a replicate table the copy
// writes is in VectorCols, a generated one aside, whose value follows the columns it is made from.
// It holds each of copySchemas to that, and every rule names a table and columns that the newest
// one holds.
func TestEveryTableOfTheSchemaHasACopyRule(t *testing.T) {
	t.Parallel()
	for _, schema := range copySchemas {
		t.Run(schema.name, func(t *testing.T) {
			t.Parallel()
			requireCopyRulesFitTheSchema(t, schema.open(t), schema.newest)
		})
	}
}

func requireCopyRulesFitTheSchema(t *testing.T, database *store.Store, newest bool) {
	t.Helper()
	ctx := context.Background()

	tableRows, err := database.Pool.Query(ctx, `
		select table_name
		from information_schema.tables
		where table_schema = 'public' and table_type = 'BASE TABLE'
		order by table_name
	`)
	if err != nil {
		t.Fatalf("list public base tables: %v", err)
	}
	defer tableRows.Close()
	var tables []string
	for tableRows.Next() {
		var name string
		if err := tableRows.Scan(&name); err != nil {
			t.Fatalf("scan table_name: %v", err)
		}
		tables = append(tables, name)
	}
	if err := tableRows.Err(); err != nil {
		t.Fatalf("iterate public base tables: %v", err)
	}

	colRows, err := database.Pool.Query(ctx, `
		select table_name, column_name, data_type, udt_name, is_generated = 'ALWAYS'
		from information_schema.columns
		where table_schema = 'public'
		order by table_name, ordinal_position
	`)
	if err != nil {
		t.Fatalf("list public columns: %v", err)
	}
	defer colRows.Close()
	colsByTable := map[string][]schemaColumn{}
	for colRows.Next() {
		var c schemaColumn
		if err := colRows.Scan(&c.Table, &c.Name, &c.DataType, &c.UDTName, &c.Generated); err != nil {
			t.Fatalf("scan column: %v", err)
		}
		colsByTable[c.Table] = append(colsByTable[c.Table], c)
	}
	if err := colRows.Err(); err != nil {
		t.Fatalf("iterate public columns: %v", err)
	}

	rootOf := map[string]string{}
	rootRows, err := database.Pool.Query(ctx, `
		select c.relname::text, root.relname::text
		from pg_class c
		join pg_class root on root.oid = pg_partition_root(c.oid)
		where c.relnamespace = 'public'::regnamespace and c.relispartition
	`)
	if err != nil {
		t.Fatalf("list public partitions: %v", err)
	}
	var partition, root string
	if _, err := pgx.ForEachRow(rootRows, []any{&partition, &root}, func() error {
		rootOf[partition] = root
		return nil
	}); err != nil {
		t.Fatalf("list public partitions: %v", err)
	}

	var failures []string
	tableSet := map[string]bool{}
	for _, table := range tables {
		tableSet[table] = true
		rule, ok := copyRules[table]
		if !ok {
			if _, inherited := copyRules[rootOf[table]]; !inherited {
				failures = append(failures, fmt.Sprintf("table %q has no copy rule", table))
			}
			continue
		}
		cols := colsByTable[table]
		colSet := map[string]bool{}
		for _, c := range cols {
			colSet[c.Name] = true
		}
		classified := map[string]bool{}
		addList := func(kind string, names []string, classes bool) {
			for _, n := range names {
				if newest && !colSet[n] {
					failures = append(failures, fmt.Sprintf("table %q %s names unknown column %q", table, kind, n))
				}
				if classes {
					classified[n] = true
				}
			}
		}
		for _, one := range []struct {
			kind string
			col  string
		}{{"ProjectKeyCol", rule.ProjectKeyCol}, {"IssueKeyCol", rule.IssueKeyCol}} {
			if one.col != "" {
				addList(one.kind, []string{one.col}, true)
			}
		}
		addList("KeyCols", rule.KeyCols, true)
		addList("UUIDCols", rule.UUIDCols, true)
		addList("IDCols", rule.IDCols, true)
		addList("ActorCols", rule.ActorCols, true)
		addList("TopicCols", rule.TopicCols, true)
		addList("TargetCols", rule.TargetCols, true)
		addList("EventIDCols", rule.EventIDCols, true)
		addList("TextCols", rule.TextCols, true)
		addList("MetaTextCols", rule.MetaTextCols, true)
		addList("KeptCols", slices.Sorted(maps.Keys(rule.KeptCols)), true)
		addList("RepoCols", rule.RepoCols, true)
		addList("VectorCols", rule.VectorCols, true)
		addList("PKCols", rule.PKCols, false)

		switch rule.Table {
		case copyRuleReplicate:
			for _, c := range cols {
				if isTextBearingType(c.DataType, c.UDTName) && !classified[c.Name] {
					failures = append(failures, fmt.Sprintf("replicate table %q text-bearing column %q (%s/%s) is not classified", table, c.Name, c.DataType, c.UDTName))
				}
				if isUUIDType(c.DataType, c.UDTName) && !classified[c.Name] {
					failures = append(failures, fmt.Sprintf("replicate table %q uuid column %q (%s/%s) is not classified", table, c.Name, c.DataType, c.UDTName))
				}
				if isKeyNamedColumn(c.Name) && !classified[c.Name] {
					failures = append(failures, fmt.Sprintf("replicate table %q key-named column %q (%s/%s) is not classified", table, c.Name, c.DataType, c.UDTName))
				}
				if rule.KeptBy == "" && !c.Generated && isVectorType(c.UDTName) && !slices.Contains(rule.VectorCols, c.Name) {
					failures = append(failures, fmt.Sprintf("replicate table %q vector column %q (%s) is not in VectorCols: each replica would repeat its source's vector", table, c.Name, c.UDTName))
				}
			}
			if len(rule.TextCols) > 0 {
				if _, err := scrubWhereClause(rule); err != nil {
					failures = append(failures, fmt.Sprintf("replicate table %q holds TextCols but scrubWhereClause selects none (needs PrivateScrubWhere, ProjectKeyCol, or IssueKeyCol): %v", table, err))
				}
			}
		case copyRuleGlobal:
			for _, c := range cols {
				if isGlobalTextType(c.UDTName) && !classified[c.Name] {
					failures = append(failures, fmt.Sprintf("global table %q text column %q (%s/%s) is not classified", table, c.Name, c.DataType, c.UDTName))
				}
			}
		case copyRuleCache:
		case copyRuleOmit:
			if strings.TrimSpace(rule.Why) == "" {
				failures = append(failures, fmt.Sprintf("omit table %q has empty Why", table))
			}
		case copyRuleOwed:
			var names []string
			for _, c := range cols {
				names = append(names, c.Name)
			}
			if !slices.Equal(slices.Sorted(slices.Values(names)), []string{"enqueued_at", "id", "kind"}) {
				failures = append(failures, fmt.Sprintf("owed table %q holds columns %v, and the copy saves and writes back an owed queue's kind, id and enqueued_at alone", table, names))
			}
		default:
			failures = append(failures, fmt.Sprintf("table %q has unknown rule kind %q", table, rule.Table))
		}
	}

	var extra []string
	for table := range copyRules {
		if newest && !tableSet[table] {
			extra = append(extra, table)
		}
	}
	slices.Sort(extra)
	for _, table := range extra {
		failures = append(failures, fmt.Sprintf("copyRules names %q which is not a base table in public", table))
	}

	if len(failures) > 0 {
		t.Fatalf("copy rule inventory failures (%d):\n%s", len(failures), strings.Join(failures, "\n"))
	}
}

// TestCacheTablesRebuildOnRead proves that every table classified as copyRuleCache in copyRules
// has a rebuild test and that the server rebuilds its rows after the copy empties the table: on
// read, or at one pass of the server's loop that keeps it.
func TestCacheTablesRebuildOnRead(t *testing.T) {
	t.Parallel()
	termDB := storetest.Open(t)
	termCtx := context.Background()
	termHandler := newCopyTestServer(t, termDB)
	copyTestPost(t, termHandler, "/api/v1/projects", `{"key":"TRM","name":"Term counts"}`)
	copyTestPost(t, termHandler, "/api/v1/issues", `{"project":"TRM","title":"Calibrate the harbour crane","spec":"# Spec\n\nThe harbour crane needs calibration.\n"}`)
	if _, err := termDB.Pool.Exec(termCtx, `truncate table search_term_totals, search_term_stats`); err != nil {
		t.Fatalf("empty the term counts: %v", err)
	}
	refreshCtx, cancelRefresh := context.WithTimeout(termCtx, time.Minute)
	defer cancelRefresh()
	refreshed, err := dispatchapi.RefreshEverySearchTermStats(refreshCtx, termDB.Pool)
	if err != nil || refreshed.MissingInputs != "" {
		t.Fatalf("one pass of the term statistics refresh (api.RunSearchTermStatsRefresh) answered %+v, %v", refreshed, err)
	}
	checkTermCount := func(table string) func(*testing.T) {
		return func(t *testing.T) {
			var n int
			if err := termDB.Pool.QueryRow(termCtx, `select count(*) from `+quoteIdent(table)+` where project_key = 'TRM'`).Scan(&n); err != nil {
				t.Fatalf("count %s: %v", table, err)
			}
			if n == 0 {
				t.Errorf("%s holds no row of TRM after one pass of the term statistics refresh", table)
			}
		}
	}
	rebuilders := map[string]func(t *testing.T){
		"text_trees": func(t *testing.T) {
			database := storetest.Open(t)
			ctx := context.Background()
			handler := newCopyTestServer(t, database)

			req := httptest.NewRequest(http.MethodPost, "/api/v1/projects", strings.NewReader(`{"key":"CCH","name":"Cache Test"}`))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("X-Dispatch-User", "alice")
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if rec.Code != http.StatusCreated {
				t.Fatalf("create project: %d %s", rec.Code, rec.Body.String())
			}

			req = httptest.NewRequest(http.MethodPost, "/api/v1/issues", strings.NewReader(`{"project":"CCH","title":"Cache rebuild test","spec":"# Spec\n\nRebuilt tree text.\n"}`))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("X-Dispatch-User", "alice")
			rec = httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if rec.Code != http.StatusCreated {
				t.Fatalf("create issue: %d %s", rec.Code, rec.Body.String())
			}
			var created struct {
				Key string `json:"key"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
				t.Fatalf("decode created issue: %v", err)
			}
			var artID string
			if err := database.Pool.QueryRow(ctx, `select id::text from artifacts where issue_key = $1 and is_primary`, created.Key).Scan(&artID); err != nil {
				t.Fatalf("find primary artifact for %s: %v", created.Key, err)
			}
			if _, err := database.Pool.Exec(ctx, `truncate table text_trees`); err != nil {
				t.Fatalf("truncate text_trees: %v", err)
			}
			var countBefore int
			if err := database.Pool.QueryRow(ctx, `select count(*) from text_trees`).Scan(&countBefore); err != nil {
				t.Fatalf("count text_trees before read: %v", err)
			}
			if countBefore != 0 {
				t.Fatalf("text_trees count after truncate = %d, want 0", countBefore)
			}

			req = httptest.NewRequest(http.MethodGet, "/api/v1/artifacts/"+artID+"/versions/1", nil)
			req.Header.Set("X-Dispatch-User", "alice")
			req.Header.Set("Dispatch-Trees", "1")
			rec = httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("get version with Dispatch-Trees: %d %s", rec.Code, rec.Body.String())
			}
			testwait.Until(t, "text_trees to be rebuilt on read", func() (int, bool) {
				var countAfter int
				if err := database.Pool.QueryRow(ctx, `select count(*) from text_trees`).Scan(&countAfter); err != nil {
					t.Fatalf("count text_trees after read: %v", err)
				}
				return countAfter, countAfter >= 1
			})
		},
		"search_term_stats":  checkTermCount("search_term_stats"),
		"search_term_totals": checkTermCount("search_term_totals"),
	}

	var cacheTables []string
	for table, rule := range copyRules {
		if rule.Table == copyRuleCache {
			cacheTables = append(cacheTables, table)
		}
	}
	slices.Sort(cacheTables)
	if len(cacheTables) == 0 {
		t.Fatal("copyRules has no cache tables")
	}
	for _, table := range cacheTables {
		fn, ok := rebuilders[table]
		if !ok {
			t.Fatalf("cache table %q has no rebuild-on-read test", table)
		}
		t.Run(table, fn)
	}
}

// TestDerivedTablesRebuildAfterTheCopy proves the keyword-search tables hold rows again after the
// copy has written them: search_text_versions is replicated with each replica's keys and search
// vectors (textversions.FillToHorizon over the copied event log) for the source issue and for its
// replica, and the single search_text_versions_fill cursor row survives the copy.
func TestDerivedTablesRebuildAfterTheCopy(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	t.Run("write", func(t *testing.T) {
		handler := newCopyTestServer(t, database)
		copyTestPost(t, handler, "/api/v1/projects", `{"key":"DRV","name":"Derived"}`)
		copyTestPost(t, handler, "/api/v1/issues", `{"project":"DRV","title":"Rebuild the keyword rows","spec":"# Spec\n\nKeyword rows come back.\n"}`)
		copyTestPost(t, handler, "/api/v1/issues/DRV-1/comments", `{"body":"A comment the keyword fill reads."}`)
	})
	if err := textversions.FillToHorizon(ctx, database, events.NewHorizon(database.Pool), versions.HeadForm); err != nil {
		t.Fatalf("FillToHorizon before copy: %v", err)
	}
	if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), copyOptions{
		Multiple:        2,
		PrivateProjects: []string{},
		SkipMigrate:     true,
		RecoveryPoint:   time.Now().UTC(),
	}); err != nil {
		t.Fatalf("copyDatabase: %v", err)
	}
	for _, key := range []string{"DRV-1", "DRV-2"} {
		var n int
		if err := database.Pool.QueryRow(ctx, `select count(*) from search_text_versions where issue_key = $1`, key).Scan(&n); err != nil {
			t.Fatalf("count search_text_versions for %s: %v", key, err)
		}
		if n == 0 {
			t.Errorf("search_text_versions holds no row for %s after the copy", key)
		}
	}
	var fill int
	if err := database.Pool.QueryRow(ctx, `select count(*) from search_text_versions_fill`).Scan(&fill); err != nil {
		t.Fatalf("count search_text_versions_fill: %v", err)
	}
	if fill == 0 {
		t.Error("search_text_versions_fill holds no cursor row after the copy")
	}
}

func searchItemRows(t *testing.T, ctx context.Context, pool *store.Pool) map[string]string {
	t.Helper()
	rows, err := pool.Query(ctx, `select s.kind || ' ' || s.id, row(s.*)::text || coalesce((select string_agg(to_jsonb(b)::text, ' ' order by to_jsonb(b)::text) from search_items_bm25_terms b where b.kind = s.kind and b.id = s.id), '') from search_items s`)
	if err != nil {
		t.Fatal(err)
	}
	found := map[string]string{}
	var id, row string
	if _, err := pgx.ForEachRow(rows, []any{&id, &row}, func() error {
		found[id] = row
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return found
}

func searchTermRows(t *testing.T, ctx context.Context, pool *store.Pool) string {
	t.Helper()
	var found string
	if err := pool.QueryRow(ctx, `select concat_ws(e'\n',
		(select string_agg(project_key || ' ' || lexeme || ' ' || ndoc, e'\n' order by project_key, lexeme) from search_term_stats),
		(select string_agg(project_key || ' ' || items || ' ' || (snapshot is not null and refreshed_at = snapshot_at), e'\n' order by project_key) from search_term_totals))`).Scan(&found); err != nil {
		t.Fatal(err)
	}
	return found
}

func requireServersSearchTerms(t *testing.T, ctx context.Context, database *store.Store) {
	t.Helper()
	wrote := searchTermRows(t, ctx, database.Pool)
	dispatchapi.RefreshEverySearchTermStats(ctx, database.Pool)
	if next := searchTermRows(t, ctx, database.Pool); next != wrote {
		t.Errorf("the server's refresh changed the copy's term statistics from\n%.2000s\nto\n%.2000s", wrote, next)
	}
	if _, err := database.Pool.Exec(ctx, `truncate search_term_stats, search_term_totals`); err != nil {
		t.Fatal(err)
	}
	dispatchapi.RefreshEverySearchTermStats(ctx, database.Pool)
	if server := searchTermRows(t, ctx, database.Pool); server != wrote {
		t.Errorf("the copy wrote the term statistics\n%.2000s\nthe server's rebuild writes\n%.2000s", wrote, server)
	}
}

// searchWordRows are the word counts of search_items, empty where the schema keeps none.
func searchWordRows(t *testing.T, ctx context.Context, pool *store.Pool, kept bool) string {
	t.Helper()
	if !kept {
		return ""
	}
	var found string
	if err := pool.QueryRow(ctx, `select concat_ws(e'\n',
		(select string_agg(project_key || ' ' || word || ' ' || items, e'\n' order by project_key, word) from search_word_counts),
		(select string_agg(concat_ws(' ', project_key, items, listed, cursor_kind || cursor_id, relists), e'\n' order by project_key) from search_word_projects))`).Scan(&found); err != nil {
		t.Fatal(err)
	}
	if found == "" {
		t.Error("the database keeps the word counts of search_items and holds none")
	}
	return found
}

func emptySearchTables(t *testing.T, ctx context.Context, pool *store.Pool, wordsKept bool) {
	t.Helper()
	tables := "search_term_stats, search_term_totals, search_items"
	if wordsKept {
		tables += ", search_word_counts, search_word_projects"
	}
	if _, err := pool.Exec(ctx, "truncate "+tables+" cascade"); err != nil {
		t.Fatal(err)
	}
}

func requireServersSearchItems(t *testing.T, ctx context.Context, database *store.Store, wrote map[string]string) {
	t.Helper()
	if _, err := database.Pool.Exec(ctx, `truncate search_items cascade`); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(ctx, `update search_items_fill set kind = '', id = '', done = false, completed_at = null`); err != nil {
		t.Fatal(err)
	}
	if _, err := database.FillSearchItems(ctx); err != nil {
		t.Fatalf("fill search_items as the server does: %v", err)
	}
	server := searchItemRows(t, ctx, database.Pool)
	for id, row := range server {
		if wrote[id] != row {
			t.Errorf("the copy wrote the item %s as\n%.600s\nthe server's fill writes it as\n%.600s", id, wrote[id], row)
		}
	}
	for id := range wrote {
		if _, ok := server[id]; !ok {
			t.Errorf("the copy wrote the item %s, which the server's fill does not", id)
		}
	}
}

// TestTheCopyWritesTheSearchItemsTheServersFillWrites: production's build no longer runs the
// one-time fill of search_items, and its worker writes what the queue names one batch at a time
// under one lock, too slow for a tenfold copy. So the copy writes every item's row itself, with
// several workers and shard by shard. A stopped copy goes on at the shards left, with the table's
// indexes still dropped, and writes them side by side: while another transaction holds an item of
// one shard, the copy writes every other. At its end the rows are those the server's fill writes
// over the same copy, the BM25 counts of a long item among them, the indexes are the ones the clone
// held, and the fill is recorded done. The term statistics are those the server's refresh writes,
// and, on the newer ones, the word counts those that its triggers count as the server's fill
// writes the rows, with no project left to walk.
func TestTheCopyWritesTheSearchItemsTheServersFillWrites(t *testing.T) {
	t.Parallel()
	for _, schema := range copySchemas {
		t.Run(schema.name, func(t *testing.T) {
			t.Parallel()
			requireCopyWritesServersSearch(t, schema.open(t), schema.newer)
		})
	}
}

func requireCopyWritesServersSearch(t *testing.T, database *store.Store, wordsKept bool) {
	t.Helper()
	ctx := context.Background()
	writeResumeCopySource(t, database)
	for _, change := range []string{
		`update comments set body = repeat('a long comment of many words ', 400), edited_at = created_at + interval '1 minute' where id = (select id from comments order by id limit 1)`,
		`update asks set edited_at = created_at + interval '1 minute' where id = (select id from asks order by id limit 1)`,
		`update messages set edited_at = created_at + interval '1 minute' where id = (select id from messages order by id limit 1)`,
	} {
		if tag, err := database.Pool.Exec(ctx, change); err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("%s: %d rows, %v", change, tag.RowsAffected(), err)
		}
	}
	for {
		n, err := database.DrainSearchItemsQueue(ctx, versions.HeadForm)
		if err != nil {
			t.Fatalf("drain search_items_queue for the source: %v", err)
		}
		if n == 0 {
			break
		}
	}
	if done, err := store.SearchItemsFillDone(ctx, database.Pool); err != nil {
		t.Fatalf("read the source fill's done: %v", err)
	} else if !done {
		t.Fatal("the source's search-items fill is not recorded done")
	}
	if diff := searchWordCountDiff(t, ctx, database.Pool); len(diff) > 0 {
		t.Fatalf("the source's search word counts do not hold its search_items (%d):\n%s", len(diff), strings.Join(diff[:min(len(diff), 20)], "\n"))
	}
	sourceItems := searchWordProjectItems(t, ctx, database.Pool, "RES")
	if sourceItems == 0 {
		t.Fatal("the source's search word counts hold no item of RES, so the test reads nothing")
	}
	searchKinds := []string{"issue", "document", "comment", "ask", "message"}
	before := searchItemsByKind(t, ctx, database.Pool)
	for _, kind := range searchKinds {
		if before[kind] == 0 {
			t.Fatalf("the source holds no searchable %s before the copy: %v", kind, before)
		}
	}
	indexes := func() (found string) {
		if err := database.Pool.QueryRow(ctx, `select string_agg(indexdef, e'\n' order by indexdef) from pg_indexes where schemaname = 'public' and tablename = 'search_items'`).Scan(&found); err != nil {
			t.Fatal(err)
		}
		return found
	}
	indexesBefore := indexes()
	opts := copyOptions{
		CopyID: "search-items", Multiple: copyTestMultiple, PrivateProjects: []string{}, SkipMigrate: true, RecoveryPoint: time.Now().UTC(), SearchShardRows: 2,
	}
	requireWritten := func(when string) {
		t.Helper()
		if done, err := store.SearchItemsFillDone(ctx, database.Pool); err != nil || !done {
			t.Errorf("%s the search items fill is done %t, %v", when, done, err)
		}
		if got := indexes(); got != indexesBefore {
			t.Errorf("%s search_items has the indexes\n%s\nwant\n%s", when, got, indexesBefore)
		}
		after := searchItemsByKind(t, ctx, database.Pool)
		for _, kind := range searchKinds {
			if after[kind] != copyTestMultiple*before[kind] {
				t.Errorf("%s search_items holds %d %s rows, want %d (%d * %d)", when, after[kind], kind, copyTestMultiple*before[kind], copyTestMultiple, before[kind])
			}
		}
		if err := checkCopyComplete(ctx, database, opts.CopyID, nil); err != nil {
			t.Errorf("%s: %v", when, err)
		}
		steps, err := readCopySteps(ctx, database.Pool, opts.CopyID)
		if err != nil {
			t.Fatal(err)
		}
		shards := 0
		for _, step := range steps.Steps {
			if step.Step == copyStepSearch && step.Table != "" {
				shards++
			}
		}
		if shards != len(searchKinds) {
			t.Errorf("%s the steps record holds %d rows of the shards, want one for each of the %d kinds", when, shards, len(searchKinds))
		}
	}
	requireServers := func(when string) {
		t.Helper()
		items, words := searchItemRows(t, ctx, database.Pool), searchWordRows(t, ctx, database.Pool, wordsKept)
		requireServersSearchTerms(t, ctx, database)
		emptySearchTables(t, ctx, database.Pool, wordsKept)
		requireServersSearchItems(t, ctx, database, items)
		if server := searchWordRows(t, ctx, database.Pool, wordsKept); server != words {
			t.Errorf("%s the copy holds the word counts\n%.2000s\nthe server's triggers count\n%.2000s", when, words, server)
		}
	}
	if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), opts); err != nil {
		t.Fatalf("copyDatabase: %v", err)
	}
	requireWritten("after the copy")
	requireServers("after the copy")

	emptySearchTables(t, ctx, database.Pool, wordsKept)
	if _, err := database.Pool.Exec(ctx, `delete from public.loadtest_copy_progress where step like 'search-items%' or step like '%index search_items%'`); err != nil {
		t.Fatal(err)
	}
	stopped := opts
	stopped.StopAfterSteps = 3
	if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), stopped); !errors.Is(err, errCopyStopped) {
		t.Fatalf("copyDatabase stopped after 3 shards: %v", err)
	}
	if n := countTable(t, ctx, database.Pool, "search_items"); n == 0 || int64(n) >= copyTestMultiple*before["comment"]*5 {
		t.Errorf("the stopped copy wrote %d search items, want some and not all", n)
	}
	if got := indexes(); strings.Contains(got, "search_items_bm25") {
		t.Errorf("the stopped copy left search_items the indexes\n%s", got)
	}
	if err := checkCopyComplete(ctx, database, opts.CopyID, nil); err == nil || !strings.Contains(err.Error(), copyStepSearch) {
		t.Errorf("checkCopyComplete of the stopped copy = %v, want it to name the step %s", err, copyStepSearch)
	}
	const shardsLeft = ` from loadtest_copy.search_items_shards k where not exists (select from public.loadtest_copy_progress p
		where p.copy_id = $1 and p.step = $2 and p.table_name = k.kind and p.replica = k.number)`
	var kind, id string
	if err := database.Pool.QueryRow(ctx, `select k.kind, k.upto`+shardsLeft+` and k.upto is not null order by array_position($3::text[], k.kind), k.number limit 1`,
		opts.CopyID, copyStepSearch, searchKinds).Scan(&kind, &id); err != nil {
		t.Fatalf("find the first shard the stopped copy left: %v", err)
	}
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(ctx) }()
	if _, err := holder.Exec(ctx, `insert into search_items (kind, id, project_key, written_at, node_kind, node_id, text, search) values ($1, $2, 'RES', now(), $1, $2, '', '')`, kind, id); err != nil {
		t.Fatalf("hold the %s %s: %v", kind, id, err)
	}
	copyCtx, stopCopy := context.WithCancel(ctx)
	defer stopCopy()
	target, resumed := newStoreTestCopyTarget(t, database), make(chan error, 1)
	go func() {
		_, err := copyDatabase(copyCtx, target, opts)
		resumed <- err
	}()
	testwait.Until(t, "the copy to write every shard but the one whose "+kind+" "+id+" another transaction holds", func() (int, bool) {
		var left int
		if err := database.Pool.QueryRow(ctx, `select count(*)`+shardsLeft, opts.CopyID, copyStepSearch).Scan(&left); err != nil {
			t.Fatal(err)
		}
		return left, left == 1
	})
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the copy to end after the stop", resumed); err != nil {
		t.Fatalf("copyDatabase after the stop: %v", err)
	}
	requireWritten("after the stop and the rest")
	requireServers("after the stop and the rest")
}

// TestTheCopyTakesASourceOfEachSchema copies a public and a private project from this branch's
// schema, which lacks the tables and columns a newer release makes, and from the newer ones, which
// this branch's migrations leave as they are. The copy replaces the private repository's tree SHAs,
// the one whose notes the importer refused among them, and keeps the public one's; the time of
// that refusal still equals the time of the sync that found it. The copy holds none of production's
// lease generations or event recipients, and each trigger fires as the source's does.
func TestTheCopyTakesASourceOfEachSchema(t *testing.T) {
	t.Parallel()
	for _, schema := range copySchemas {
		t.Run(schema.name, func(t *testing.T) {
			t.Parallel()
			database := schema.open(t)
			ctx := context.Background()
			exec := func(sql string, args ...any) {
				t.Helper()
				if _, err := database.Pool.Exec(ctx, sql, args...); err != nil {
					t.Fatalf("%s: %v", firstLine(sql), err)
				}
			}
			read := func(sql string) string {
				t.Helper()
				var found string
				if err := database.Pool.QueryRow(ctx, sql).Scan(&found); err != nil {
					t.Fatalf("%s: %v", firstLine(sql), err)
				}
				return found
			}
			writeSmallCopySource(t, database, "OPEN", 1)
			writeSmallCopySource(t, database, "SHUT", 1)
			const (
				lastTree   = "1a2b3c4d5e6f708192a3b4c5d6e7f8091a2b3c4d"
				failedTree = "9f8e7d6c5b4a39281706f5e4d3c2b1a09f8e7d6c"
				build      = "0123456789abcdef0123456789abcdef01234567"
			)
			exec(`insert into architecture_sources (id, project_key, repo, branch, installation_id, created_by, last_sync_at, last_tree_sha) values
				(1, 'OPEN', 'octo/open', 'main', 1, '{"kind":"user","id":"alice"}', now() - interval '5 days', $1),
				(2, 'SHUT', 'octo/shut', 'main', 1, '{"kind":"user","id":"alice"}', now() - interval '5 days', $1)`, lastTree)
			shas := `select string_agg(last_tree_sha, e'\n' order by id) from architecture_sources`
			want := lastTree
			omitted := []string{"duty_lease_generations", "event_recipients", "event_recipients_written", "event_recipients_catch_up"}
			if schema.newer {
				exec(`update architecture_sources set failed_tree_sha = $1, failed_tree_kind = 'parse', failed_tree_build = $2, failed_tree_at = last_sync_at, succeeded_at = '-infinity'`, failedTree, build)
				exec(`insert into duty_lease_generations (name, generation) values ('merge-window', 41)`)
				exec(`insert into event_recipients (event_id, addressee_kind, addressee, reason, place, person_words, at_commit, event_at)
					select id, 'role', 'OPEN.controller', 'controller', 1, false, true, created_at from events`)
				exec(`insert into event_recipients_written (event_id) select id from events`)
				exec(`insert into event_recipients_catch_up (published_at, event_id) select now(), max(id) from events`)
				shas = `select string_agg(concat_ws('|', last_tree_sha, failed_tree_sha), e'\n' order by id) from architecture_sources`
				want += "|" + failedTree
			}
			const triggers = `select string_agg(concat_ws(' ', tgrelid::regclass, tgname, tgenabled), e'\n' order by tgrelid::regclass::text, tgname) from pg_trigger where not tgisinternal`
			fired := read(triggers)
			if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), copyOptions{
				Multiple: 2, PrivateProjects: []string{"SHUT"}, RecoveryPoint: time.Now().Add(-72*time.Hour - 25*time.Minute).UTC(),
			}); err != nil {
				t.Fatalf("copyDatabase: %v", err)
			}
			open, shut, _ := strings.Cut(read(shas), "\n")
			if open != want {
				t.Errorf("the public source holds the tree SHAs %q, want them kept, %q", open, want)
			}
			if strings.Count(shut, "|") != strings.Count(want, "|") || strings.Contains(shut, lastTree) || strings.Contains(shut, failedTree) {
				t.Errorf("the private source holds %q, want each of its tree SHAs replaced", shut)
			}
			if after := read(triggers); after != fired {
				t.Errorf("the copy's triggers are\n%s\nwant the source's\n%s", after, fired)
			}
			for _, table := range omitted {
				held := read(`select (to_regclass('public.` + table + `') is not null)::text`)
				if held != fmt.Sprint(schema.newer) {
					t.Errorf("the copy holds the table %s: %s, want %t as in its source", table, held, schema.newer)
				}
				if schema.newer && countTable(t, ctx, database.Pool, table) != 0 {
					t.Errorf("%s holds %d of production's rows, want none", table, countTable(t, ctx, database.Pool, table))
				}
			}
			if schema.newer {
				if got, want := read(`select string_agg(concat_ws(' ', failed_tree_kind, failed_tree_build, failed_tree_at = last_sync_at, succeeded_at), ', ' order by id) from architecture_sources`),
					"parse "+build+" t -infinity"; got != want+", "+want {
					t.Errorf("the refused trees' kind, build, time and success are %q, want %q for each source", got, want)
				}
			}
		})
	}
}

// TestTheCopyKeepsThePersonAnswersOfTheServersPass copies at multiple 3 a public and a private
// project of the schema that holds the table. In each a person answered an ask of the issue, whose
// answer the log holds a second time, as it does a restored one, and an ask of the issue's document,
// and replied to the first through a personal token. The source lacks the public reply's row, as a
// dump older than the end of the server's pass does. The copy's person_answers holds the rows that
// pass writes over an empty table, so the pass finds none to write, and each row names its own
// replica's ask, event or reply, issue, document and project. Two people stand in no public row, one
// who answered the private document's ask and one whose capitals only a private ask's own answer
// holds, since user_threads keeps a login in lower case: the copy holds neither login, and the first
// one's ask, event and row name one made-up login, since the pass keeps an answer only where its
// event's payload names the event's actor. No row holds the token's name. The triggers keep a reply
// written to a replica's ask after the copy.
func TestTheCopyKeepsThePersonAnswersOfTheServersPass(t *testing.T) {
	t.Parallel()
	database := openPersonAnswersSchema(t)
	ctx := context.Background()
	read := func(sql string, args ...any) string {
		t.Helper()
		var found string
		if err := database.Pool.QueryRow(ctx, sql, args...).Scan(&found); err != nil {
			t.Fatalf("%s: %v", firstLine(sql), err)
		}
		return found
	}
	exec := func(sql string, args ...any) {
		t.Helper()
		if tag, err := database.Pool.Exec(ctx, sql, args...); err != nil || tag.RowsAffected() == 0 {
			t.Fatalf("%s: %d rows, %v", firstLine(sql), tag.RowsAffected(), err)
		}
	}
	const ofIssue, ofDocument = "Which lane runs last?", "Which page comes first?"
	for _, project := range []string{"OPEN", "SHUT"} {
		writeSmallCopySource(t, database, project, 1)
		t.Run("answer in "+project, func(t *testing.T) {
			handler := newCopyTestServer(t, database)
			issue := "/api/v1/issues/" + project + "-1"
			for _, question := range []string{ofIssue, ofDocument} {
				copyTestPost(t, handler, issue+"/asks", `{"question":"`+question+`","urgency":"low","options":[{"label":"Yes","description":"Go on"}]}`)
				ask := read(`select id::text from asks where issue_key = $1 and question = $2`, project+"-1", question)
				copyTestPost(t, handler, "/api/v1/asks/"+ask+"/answer", `{"expected_edited_at":null,"selected":["Yes"]}`)
				if question == ofIssue {
					copyTestPost(t, handler, issue+"/comments", `{"body":"Go on with it.","ask_id":"`+ask+`"}`)
				}
			}
		})
	}
	exec(`insert into events (issue_key, seq, type, actor, payload, notify, created_at)
		select e.issue_key, e.seq + 1000, e.type, e.actor, e.payload, e.notify, e.created_at + interval '1 minute'
		from events e join asks a on a.id::text = e.payload->>'id' where e.type = 'ask.answered' and a.question = $1`, ofIssue)
	exec(`update asks a set issue_key = null, artifact_id = d.id from artifacts d where d.issue_key = a.issue_key and d.is_primary and a.question = $1`, ofDocument)
	exec(`update comments set author = author || jsonb_build_object('act', jsonb_build_object('token_id', id, 'token_name', 'laptop')) where ask_id is not null`)
	exec(`with answered as (
			update asks a set answer = jsonb_set(a.answer, '{user}', '"quillon"') from artifacts d where d.id = a.artifact_id and d.issue_key = 'SHUT-1' returning a.id)
		update events e set actor = jsonb_set(e.actor, '{id}', '"quillon"'), payload = jsonb_set(e.payload, '{answer,user}', '"quillon"')
		from answered where e.type = 'ask.answered' and e.payload->>'id' = answered.id::text`)
	exec(`insert into asks (issue_key, author, question, state, answer)
		values ('SHUT-1', '{"kind":"user","id":"alice"}', 'Which door is open?', 'answered', '{"user": "Vexley", "selected": [], "text": "The left one.", "at": "2026-12-01T00:00:00Z"}')`)
	if kept := read(`select count(*)::text from person_answers`); kept != "6" {
		t.Fatalf("the source keeps %s answers and replies, want 2 answers and a reply in each project", kept)
	}
	exec(`delete from person_answers where reply_id is not null and project_key = 'OPEN'`)

	if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), copyOptions{
		Multiple: copyTestMultiple, PrivateProjects: []string{"SHUT"}, SkipMigrate: true, RecoveryPoint: time.Now().Add(-72 * time.Hour).UTC(),
	}); err != nil {
		t.Fatalf("copyDatabase: %v", err)
	}
	const rows = `select coalesce(string_agg(to_jsonb(k)::text, e'\n' order by k.ask_id, k.login, k.item), '') from person_answers k`
	pass := func() string {
		t.Helper()
		return read(`select (person_answers_keep_events(array(
				select e.id from events e where e.type = 'ask.answered' and e.actor->>'kind' = 'user'
				and not exists (select from person_answers kept where kept.event_id = e.id) order by e.id))
			+ person_answers_keep_replies(array(
				select c.id from comments c where c.ask_id is not null and c.author->>'kind' = 'user'
				and not exists (select from person_answers kept where kept.reply_id = c.id) order by c.ask_id, c.id)))::text`)
	}
	if got := read(`select concat_ws(' ', count(*), count(distinct k.ask_id), count(*) filter (where
			coalesce(e.payload->>'id', c.ask_id::text) = k.ask_id::text and coalesce(e.issue_key, c.issue_key) = coalesce(k.issue_key, k.document_issue_key)
			and k.issue_key is not distinct from a.issue_key and k.document_issue_key is not distinct from d.issue_key
			and k.project_key = coalesce(i.project_key, d.project_key)))
		from person_answers k join asks a on a.id = k.ask_id left join issues i on i.key = a.issue_key left join artifacts d on d.id = a.artifact_id
		left join events e on e.id = k.event_id left join comments c on c.id = k.reply_id`); got != "18 12 18" {
		t.Errorf("the copy's answers and replies, their asks, and those that name their own replica's rows count %q, want 6 rows on 4 asks in the source and in each of 2 replicas, %q", got, "18 12 18")
	}
	if got := read(`select concat_ws(' ', count(*), count(*) filter (where e.actor->>'id' = a.answer->>'user'), count(*) filter (where e.actor->>'id' = 'alice'))
		from events e join asks a on a.id::text = e.payload->>'id' where e.type = 'ask.answered'`); got != "18 18 15" {
		t.Errorf("the copy's ask.answered events, those whose actor their ask's answer names, and those of alice count %q, want %q", got, "18 18 15")
	}
	for _, word := range []string{"quillon", "Vexley", "laptop"} {
		if got := read(`select concat_ws(' ', (select count(*) from asks t where strpos(t::text, $1) > 0), (select count(*) from events t where strpos(t::text, $1) > 0),
			(select count(*) from comments t where strpos(t::text, $1) > 0), (select count(*) from person_answers t where strpos(t::text, $1) > 0))`, word); got != "0 0 0 0" {
			t.Errorf("the copy's asks, events, comments and person_answers that hold %q count %s, want none", word, got)
		}
	}
	if got := read(`select concat_ws(' ', count(*), count(*) filter (where act_recorded and token_name = 'xxxxxx')) from person_answers where reply_id is not null`); got != "6 6" {
		t.Errorf("the copy's replies, and those whose token's name is masked at its length, count %q, want %q", got, "6 6")
	}
	copied := read(rows)
	if owed := pass(); owed != "0" {
		t.Errorf("the server's pass writes %s rows over the copy, want none", owed)
	}
	exec(`delete from person_answers`)
	pass()
	if filled := read(rows); copied != filled {
		t.Errorf("the copy keeps the answers and replies\n%s\nthe server's pass writes\n%s", copied, filled)
	}
	exec(`insert into comments (issue_key, author, body, ask_id) select issue_key, '{"kind":"user","id":"alice"}', 'Once more.', id from asks
		where id = (select md5(id::text || ':2')::uuid from asks where issue_key = 'OPEN-1' and question = $1)`, ofIssue)
	if kept := read(`select count(*)::text from person_answers`); kept != "19" {
		t.Errorf("person_answers holds %s rows after a reply to a replica's ask, want 19", kept)
	}
}

// TestCopyMultipliesRowsThatAConstraintWouldRefuse: production adds some checks NOT VALID over rows
// that break them, and Postgres refuses each later update of such a row and each insert of its
// replicas. And a comment may answer one that another connection writes: here each comment of a pair
// names the other, 500 rows away, in shards of one block. The copy shifts and multiplies the rows,
// and ends with every check and foreign key as the clone held it.
func TestCopyMultipliesRowsThatAConstraintWouldRefuse(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	writeResumeCopySource(t, database)
	const refused = "a body from before the check"
	if tag, err := database.Pool.Exec(ctx, `update comments set body = $1 where id = (select id from comments order by id limit 1)`, refused); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("write the old row: %d rows, %v", tag.RowsAffected(), err)
	}
	if _, err := database.Pool.Exec(ctx, `alter table comments add constraint loadtest_refuses check (body not like '%before the check') not valid`); err != nil {
		t.Fatal(err)
	}
	const pairs = 500
	if _, err := database.Pool.Exec(ctx, `
		insert into comments (id, issue_key, author, body, reply_to, answers)
		select md5('pair ' || n)::uuid, 'RES-1', '{"kind":"user","id":"alice"}', 'Item ' || n || ' of a pair.',
			case when n >= $1 then md5('pair ' || n - $1)::uuid end, case when n < $1 then md5('pair ' || n + $1)::uuid end
		from generate_series(0, 2 * $1::integer - 1) n order by n`, pairs); err != nil {
		t.Fatalf("write the comments that name each other: %v", err)
	}
	checks := func() (found string) {
		if err := database.Pool.QueryRow(ctx, `select string_agg(conrelid::regclass || ' ' || conname || ' ' || pg_get_constraintdef(oid) || ' ' || convalidated, e'\n' order by conrelid::regclass::text, conname)
			from pg_constraint where contype in ('c', 'f') and connamespace = 'public'::regnamespace and conrelid <> coalesce(to_regclass('public.loadtest_copy_progress'), 0)`).Scan(&found); err != nil {
			t.Fatal(err)
		}
		return found
	}
	before := checks()
	if !strings.Contains(before, "comments loadtest_refuses CHECK") || !strings.Contains(before, "NOT VALID") {
		t.Fatalf("the source holds no unvalidated check:\n%s", before)
	}
	if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), copyOptions{
		CopyID: "refused", Multiple: copyTestMultiple, PrivateProjects: []string{}, SkipMigrate: true, RecoveryPoint: time.Now().UTC(), RowShardBlocks: 1,
	}); err != nil {
		t.Fatalf("copyDatabase: %v", err)
	}
	if after := checks(); after != before {
		t.Errorf("the copy holds the constraints\n%s\nwant\n%s", after, before)
	}
	var rows int
	if err := database.Pool.QueryRow(ctx, `select count(*) from comments where body = $1`, refused).Scan(&rows); err != nil || rows != copyTestMultiple {
		t.Errorf("the copy holds the refused row %d times, %v, want %d", rows, err, copyTestMultiple)
	}
	if err := database.Pool.QueryRow(ctx, `select count(*) from comments c join comments o on o.id = coalesce(c.reply_to, c.answers) and coalesce(o.reply_to, o.answers) = c.id and o.issue_key = c.issue_key
		where c.body like '% of a pair.'`).Scan(&rows); err != nil || rows != copyTestMultiple*2*pairs {
		t.Errorf("%d comments of the copy name the one that names them, on their own issue, %v, want %d", rows, err, copyTestMultiple*2*pairs)
	}
	if diff := searchWordCountDiff(t, ctx, database.Pool); len(diff) > 0 {
		t.Errorf("the search word counts after the copy's rebuild do not hold its search_items (%d):\n%s", len(diff), strings.Join(diff[:min(len(diff), 20)], "\n"))
	}
	if items := searchWordProjectItems(t, ctx, database.Pool, "RES"); items != copyTestMultiple*sourceItems {
		t.Errorf("search_word_projects counts %d items of RES after the copy's rebuild, want %d (%d * %d)",
			items, copyTestMultiple*sourceItems, copyTestMultiple, sourceItems)
	}
}

// TestCopyKeepsPriorityMembersAcrossReplicas proves that copying a source with a priority, an
// advancing root issue (with no parent), its child and grandchild, and an unrelated issue at
// multiple 3 leaves priority_members equal to the recursive walk (graphcensus.CensusPriorityMembers)
// and gives each replica of the root its own row (own true) and each replica of the child and
// grandchild its inherited row (inherited true), matching the source's counts times 3, while
// keeping the priority_members_fill singleton row intact.
func TestCopyKeepsPriorityMembersAcrossReplicas(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()

	const priorityID = "ship-copy-rules"
	var rootKey, childKey, grandchildKey, unrelatedKey string
	decodeKey := func(t *testing.T, raw []byte) string {
		t.Helper()
		var resp struct {
			Key string `json:"key"`
		}
		if err := json.Unmarshal(raw, &resp); err != nil {
			t.Fatalf("decode issue response: %v", err)
		}
		return resp.Key
	}

	t.Run("write", func(t *testing.T) {
		handler := newCopyTestServer(t, database)
		copyTestPost(t, handler, "/api/v1/projects", `{"key":"PRM","name":"Priority Members"}`)
		copyTestPost(t, handler, "/api/v1/priorities", fmt.Sprintf(
			`{"id":%q,"title":"Ship copy rules","description":"Keep priority membership across copies.","owner":"alice"}`,
			priorityID,
		))
		rootKey = decodeKey(t, copyTestPost(t, handler, "/api/v1/issues", fmt.Sprintf(
			`{"project":"PRM","title":"Harbour crane calibration","advances":[%q],"force":true}`,
			priorityID,
		)))
		childKey = decodeKey(t, copyTestPost(t, handler, "/api/v1/issues", fmt.Sprintf(
			`{"project":"PRM","title":"Glacier survey logistics","parent":%q,"force":true}`,
			rootKey,
		)))
		grandchildKey = decodeKey(t, copyTestPost(t, handler, "/api/v1/issues", fmt.Sprintf(
			`{"project":"PRM","title":"Violin bridge repair","parent":%q,"force":true}`,
			childKey,
		)))
		unrelatedKey = decodeKey(t, copyTestPost(t, handler, "/api/v1/issues",
			`{"project":"PRM","title":"Orchard pruning schedule","force":true}`,
		))
	})

	countMembers := func() (total, own, inherited int64) {
		if err := database.Pool.QueryRow(ctx, `
			select count(*),
			       count(*) filter (where own),
			       count(*) filter (where inherited)
			from priority_members
			where priority_id = $1
		`, priorityID).Scan(&total, &own, &inherited); err != nil {
			t.Fatalf("count priority_members: %v", err)
		}
		return total, own, inherited
	}

	srcTotal, srcOwn, srcInherited := countMembers()
	if srcTotal != 3 || srcOwn != 1 || srcInherited != 2 {
		t.Fatalf("source priority_members counts = (total=%d, own=%d, inherited=%d), want (3, 1, 2)",
			srcTotal, srcOwn, srcInherited)
	}

	const multiple = 3
	if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), copyOptions{
		CopyID:          "priority-members",
		Multiple:        multiple,
		PrivateProjects: []string{},
		SkipMigrate:     true,
		RecoveryPoint:   time.Now().UTC(),
	}); err != nil {
		t.Fatalf("copyDatabase: %v", err)
	}

	report, err := graphcensus.CensusPriorityMembers(ctx, database)
	if err != nil {
		t.Fatalf("CensusPriorityMembers: %v", err)
	}
	if !report.Equal() {
		var buf bytes.Buffer
		report.Write(&buf)
		t.Errorf("priority_members disagrees with the walk after copy:\n%s", buf.String())
	}

	gotTotal, gotOwn, gotInherited := countMembers()
	if gotTotal != multiple*srcTotal || gotOwn != multiple*srcOwn || gotInherited != multiple*srcInherited {
		t.Errorf("copied priority_members counts = (total=%d, own=%d, inherited=%d), want (%d, %d, %d)",
			gotTotal, gotOwn, gotInherited, multiple*srcTotal, multiple*srcOwn, multiple*srcInherited)
	}

	readRow := func(issueKey string) (present, own, inherited bool) {
		err := database.Pool.QueryRow(ctx, `
			select own, inherited
			from priority_members
			where priority_id = $1 and issue_key = $2
		`, priorityID, issueKey).Scan(&own, &inherited)
		if err != nil {
			return false, false, false
		}
		return true, own, inherited
	}

	const sourceIssues = 4
	for r := range multiple {
		rRoot := replicaKey(t, rootKey, sourceIssues, r)
		if present, own, inherited := readRow(rRoot); !present || !own || inherited {
			t.Errorf("replica %d root %s: priority_members = (present=%v, own=%v, inherited=%v), want (true, true, false)",
				r, rRoot, present, own, inherited)
		}
		for _, tc := range []struct {
			role string
			key  string
		}{
			{"child", replicaKey(t, childKey, sourceIssues, r)},
			{"grandchild", replicaKey(t, grandchildKey, sourceIssues, r)},
		} {
			if present, own, inherited := readRow(tc.key); !present || own || !inherited {
				t.Errorf("replica %d %s %s: priority_members = (present=%v, own=%v, inherited=%v), want (true, false, true)",
					r, tc.role, tc.key, present, own, inherited)
			}
		}
		rUnrelated := replicaKey(t, unrelatedKey, sourceIssues, r)
		if present, own, inherited := readRow(rUnrelated); present {
			t.Errorf("replica %d unrelated %s: unexpected priority_members row (own=%v, inherited=%v)",
				r, rUnrelated, own, inherited)
		}
	}

	if fillRows := countTable(t, ctx, database.Pool, "priority_members_fill"); fillRows != 1 {
		t.Errorf("priority_members_fill holds %d rows after the copy, want 1", fillRows)
	}
	if _, err := database.FillPriorityMembers(ctx); err != nil {
		t.Fatalf("FillPriorityMembers after copy: %v", err)
	}
	requireBootWorkSettled(t, ctx, database.Pool, "priority_members_fill")
}

// TestTheCopyLeavesTheOneSourceWorkOwed copies a source whose one source seed committed its owed
// texts and moved its cursor before the forms duty drained them, with a text of the live queue
// owed as well. Each queue's row stays owed, beside one for its source's replica at multiple 2, by
// the replica's id, and names a comment the copy holds. With the seed finished, its cursor stays
// finished. With the seed stopped inside the comments, past a comment whose bootstrap row the live
// drain then settled, the copy at multiple 1 keeps the cursor where the clone holds it, and the
// copy at multiple 2 finishes the comments over the clone's sources before the first replica. Run
// to its end on the copy, the seed owes what the clone's whole seed owed but the settled comment,
// with replicas: the replica of a comment past the cursor that sorts behind it is owed, and the
// settled comment's replica, which sorts past the cursor, is not; and that is what a seed of the
// whole copy owes but the settled comment's rows. The copy.json the copy writes records where the
// seed stood and how many sources of the comments' tail the copy read itself: none where the seed
// had finished, and none at multiple 1, whose run reads the tail.
func TestTheCopyLeavesTheOneSourceWorkOwed(t *testing.T) {
	t.Parallel()
	const (
		late    = "ffffffff-ffff-4fff-bfff-fffffffffffe"
		settled = "00000000-0000-4000-8000-000000000010"
	)
	for _, tc := range []struct {
		name     string
		multiple int
		finished bool
	}{
		{"seed finished", 2, true},
		{"seed inside the comments at multiple 1", 1, false},
		{"seed inside the comments at multiple 2", 2, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			ctx := context.Background()
			writeSmallCopySource(t, database, "OSRC", 2)
			exec := func(sql string, args ...any) {
				t.Helper()
				if _, err := database.Pool.Exec(ctx, sql, args...); err != nil {
					t.Fatalf("%s: %v", sql, err)
				}
			}
			replicaID := func(id string) string {
				t.Helper()
				var replica string
				if err := database.Pool.QueryRow(ctx, `select md5($1::uuid::text || ':' || 1)::uuid::text`, id).Scan(&replica); err != nil {
					t.Fatal(err)
				}
				return replica
			}
			owed := func(table string) []string {
				t.Helper()
				rows, err := database.Pool.Query(ctx, `select kind || ' ' || id::text from `+quoteIdent(table)+` order by 1`)
				if err != nil {
					t.Fatalf("read %s: %v", table, err)
				}
				out, err := pgx.CollectRows(rows, pgx.RowTo[string])
				if err != nil {
					t.Fatalf("read %s: %v", table, err)
				}
				return out
			}
			withReplicas := func(rows []string) []string {
				t.Helper()
				out := slices.Clone(rows)
				if tc.multiple > 1 {
					for _, row := range rows {
						kind, id, _ := strings.Cut(row, " ")
						out = append(out, kind+" "+replicaID(id))
					}
				}
				slices.Sort(out)
				return out
			}
			seed := func() {
				t.Helper()
				for {
					batch, err := refs.SeedOneSourceBatch(ctx, database.Pool, 1000, text.Origins{}, clock.Real())
					if err != nil {
						t.Fatalf("a batch of the one source seed: %v", err)
					}
					if batch.Done {
						return
					}
				}
			}
			exec(`insert into comments (id, issue_key, author, body) values ($1, 'OSRC-1', '{"kind":"user","id":"alice"}', 'Run `+"`OSRC-2`"+` again.')`, late)
			exec(`insert into comments (issue_key, author, body) values ('OSRC-2', '{"kind":"user","id":"alice"}', 'See ` + "`OSRC-1`" + ` first.')`)
			exec(`insert into comments (id, issue_key, author, body) values ($1, 'OSRC-2', '{"kind":"user","id":"alice"}', 'Close `+"`OSRC-1`"+` too.')`, settled)
			seed()
			whole := owed("refs_one_source_seed_owed")
			if len(whole) != 3 || !slices.Contains(whole, "comment "+late) || !slices.Contains(whole, "comment "+settled) {
				t.Fatalf("the source's seed owes %v, want the three comments that write a key in code, %s and %s among them", whole, late, settled)
			}
			cursor := replicaID(late)
			if !tc.finished {
				if settledReplica := replicaID(settled); settled >= cursor || cursor >= late || settledReplica <= cursor {
					t.Fatalf("the cursor %s, %s's replica, does not stand past the settled %s and behind both %s and the settled comment's replica %s", cursor, late, settled, late, settledReplica)
				}
				exec(`update refs_one_source_seed_cursor set after_id = case when kind = 'comment' then $1::uuid end, done_at = null where kind <> 'ask'`, cursor)
				exec(`delete from refs_one_source_seed_owed where (kind = 'comment' and id > $1::uuid) or kind in ('message', 'artifact')`, cursor)
				exec(`insert into refs_one_source_owed (kind, id) values ('comment', $1)`, settled)
				drain, err := refs.ListOwed(ctx, database.Pool, refs.RefsOneSourceOwed, 10)
				if err != nil || len(drain) != 1 {
					t.Fatalf("the live queue holds %v (%v), want the settled comment alone", drain, err)
				}
				if indexed, err := refs.ReindexOwed(ctx, database.Pool, drain[0], text.Origins{}); err != nil || !indexed {
					t.Fatalf("the live drain's index of %s: indexed %v, %v", settled, indexed, err)
				}
				if got := owed("refs_one_source_seed_owed"); slices.Contains(got, "comment "+settled) {
					t.Fatalf("the live drain's index of %s leaves its bootstrap row: %v", settled, got)
				}
			}
			exec(`insert into refs_one_source_owed (kind, id) select 'comment', min(id::text)::uuid from comments where issue_key = 'OSRC-1' and id <> $1`, late)
			live := owed("refs_one_source_owed")
			source := owed("refs_one_source_seed_owed")
			want := copyOneSourceSeed{Multiple: tc.multiple}
			if !tc.finished {
				want.Inside, want.Kind = true, "comment"
				if tc.multiple > 1 {
					if err := database.Pool.QueryRow(ctx, `select (select count(*) from comments where id > $1::uuid) + (select count(*) from messages) + (select count(*) from artifacts)`, cursor).Scan(&want.TailRead); err != nil {
						t.Fatal(err)
					}
				}
			}
			outDir := t.TempDir()

			if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), copyOptions{
				Multiple: tc.multiple, PrivateProjects: []string{}, SkipMigrate: true, RecoveryPoint: time.Now().UTC(), OutDir: outDir,
			}); err != nil {
				t.Fatalf("copyDatabase: %v", err)
			}
			facts, err := readStepCopyFacts(outDir)
			var recorded *copyOneSourceSeed
			if facts != nil {
				recorded = facts.OneSourceSeed
			}
			if err != nil || recorded == nil || *recorded != want {
				t.Errorf("the copy's %s reads the one-source seed %+v (%v), want %+v", copyRecordFile, recorded, err, want)
			}
			for _, table := range []string{"refs_one_source_owed", "refs_one_source_seed_owed"} {
				var gone int
				if err := database.Pool.QueryRow(ctx, `select count(*) from `+quoteIdent(table)+` o where not exists (select 1 from comments c where c.id = o.id)`).Scan(&gone); err != nil || gone != 0 {
					t.Errorf("%s holds %d rows that name no comment of the copy (%v), want none", table, gone, err)
				}
			}
			if got, want := owed("refs_one_source_owed"), withReplicas(live); !slices.Equal(got, want) {
				t.Errorf("the copy's live one source queue holds %v, want the clone's rows and their replicas' %v", got, want)
			}
			if tc.finished {
				if got, want := owed("refs_one_source_seed_owed"), withReplicas(source); !slices.Equal(got, want) {
					t.Errorf("the copy's seed queue holds %v, want the clone's rows and their replicas' %v", got, want)
				}
				var left int
				if err := database.Pool.QueryRow(ctx, `select count(*) from refs_one_source_seed_cursor where done_at is null`).Scan(&left); err != nil || left != 0 {
					t.Errorf("the copy's seed cursor holds %d kinds not finished (%v), want the clone's finished seed", left, err)
				}
				return
			}
			var after string
			var finished bool
			if err := database.Pool.QueryRow(ctx, `select coalesce(after_id::text, ''), done_at is not null from refs_one_source_seed_cursor where kind = 'comment'`).Scan(&after, &finished); err != nil {
				t.Fatal(err)
			}
			if tc.multiple == 1 {
				if after != cursor || finished {
					t.Errorf("the copy's seed cursor stands at comment %q, finished %v, want the clone's %s, unfinished", after, finished, cursor)
				}
				if got := owed("refs_one_source_seed_owed"); !slices.Equal(got, source) {
					t.Errorf("the copy's seed queue holds %v, want the clone's rows %v", got, source)
				}
			} else {
				var left int
				if err := database.Pool.QueryRow(ctx, `select count(*) from refs_one_source_seed_cursor where done_at is null`).Scan(&left); err != nil || left != 0 {
					t.Errorf("the copy's seed cursor holds %d kinds not finished (%v), want the seed run to its end over the clone's sources", left, err)
				}
			}
			seed()
			settledRows := withReplicas([]string{"comment " + settled})
			finishedOnTheCopy := owed("refs_one_source_seed_owed")
			if want := withReplicas(slices.DeleteFunc(slices.Clone(whole), func(row string) bool { return row == "comment "+settled })); !slices.Equal(finishedOnTheCopy, want) {
				t.Errorf("the seed finished on the copy owes %v, want what the clone's whole seed owed but the settled %s, with replicas: %v", finishedOnTheCopy, settled, want)
			}
			exec(`truncate refs_one_source_seed_owed`)
			exec(`update refs_one_source_seed_cursor set after_id = null, done_at = null`)
			seed()
			wholeCopy := slices.DeleteFunc(owed("refs_one_source_seed_owed"), func(row string) bool { return slices.Contains(settledRows, row) })
			if !slices.Equal(finishedOnTheCopy, wholeCopy) {
				t.Errorf("the seed finished on the copy owes %v, and a seed of the whole copy, but the settled comment's rows %v, owes %v", finishedOnTheCopy, settledRows, wholeCopy)
			}
		})
	}
}

// TestTheCopyOwesEachOwedQueueAtTheMultiple copies, at multiple 2, a snapshot in which every owed
// queue holds one row, a comment of a public project, beside a private project whose comment the
// scrub rewrites. Each queue of the copy holds exactly the snapshot's row and the row of its
// source's replica, by the replica's id: none of the rows the scrub's rewrite and the replicas'
// inserts owe through the triggers.
func TestTheCopyOwesEachOwedQueueAtTheMultiple(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	writeSmallCopySource(t, database, "OWED", 2)
	writeSmallCopySource(t, database, "OWEDP", 1)
	queues := copyOwedTables()
	if len(queues) != 9 {
		t.Fatalf("copyRules names %d owed queues, %v, want the 9 the copy owes production's backlog of", len(queues), queues)
	}
	var owedComment, privateComment string
	if err := database.Pool.QueryRow(ctx, `select (select id::text from comments where issue_key = 'OWED-1'), (select id::text from comments where issue_key = 'OWEDP-1')`).Scan(&owedComment, &privateComment); err != nil {
		t.Fatal(err)
	}
	for _, queue := range queues {
		if _, err := database.Pool.Exec(ctx, `truncate `+quoteIdent(queue)); err != nil {
			t.Fatal(err)
		}
		if _, err := database.Pool.Exec(ctx, `insert into `+quoteIdent(queue)+` (kind, id) values ('comment', $1)`, owedComment); err != nil {
			t.Fatalf("plant a row of %s: %v", queue, err)
		}
	}
	var replica string
	if err := database.Pool.QueryRow(ctx, `select md5($1::uuid::text || ':' || 1)::uuid::text`, owedComment).Scan(&replica); err != nil {
		t.Fatal(err)
	}
	if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), copyOptions{
		Multiple: 2, PrivateProjects: []string{"OWEDP"}, SkipMigrate: true, RecoveryPoint: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("copyDatabase: %v", err)
	}
	var scrubbed bool
	if err := database.Pool.QueryRow(ctx, `select body <> 'A comment on the copied issue.' from comments where id = $1`, privateComment).Scan(&scrubbed); err != nil || !scrubbed {
		t.Fatalf("the private project's comment %s is not rewritten by the scrub (%v), so the copy's scrub owed nothing", privateComment, err)
	}
	want := slices.Sorted(slices.Values([]string{"comment " + owedComment, "comment " + replica}))
	for _, queue := range queues {
		rows, err := database.Pool.Query(ctx, `select kind || ' ' || id::text from `+quoteIdent(queue)+` order by 1`)
		if err != nil {
			t.Fatal(err)
		}
		got, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(got, want) {
			t.Errorf("the copy's %s holds %v, want the snapshot's row and its replica's, %v", queue, got, want)
		}
	}
}

// TestTheCopySavesItsOwedQueuesOnce: the save of the owed queues is a step of the copy's progress,
// so a second run of it after a restart keeps the rows the first saved and saves no row written
// since; and a copy whose scrub ran before the save refuses, since the scrub's own rows can no
// longer be told from the snapshot's.
func TestTheCopySavesItsOwedQueuesOnce(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	exec := func(sql string) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	exec(`truncate refs_forms_owed`)
	exec(`insert into refs_forms_owed (kind, id) values ('comment', gen_random_uuid())`)
	progress := copyProgress{pool: database.Pool, copyID: "owed-once"}
	if err := progress.ensure(ctx); err != nil {
		t.Fatal(err)
	}
	if err := saveOwedQueues(ctx, database.Pool, copyProgress{pool: database.Pool, copyID: "owed-after-scrub"}, true); err == nil {
		t.Error("the save after a scrub answered no error, want a refusal")
	}
	for range 2 {
		if err := saveOwedQueues(ctx, database.Pool, progress, false); err != nil {
			t.Fatalf("save the owed queues: %v", err)
		}
		exec(`insert into refs_forms_owed (kind, id) values ('comment', gen_random_uuid())`)
	}
	var saved int
	if err := database.Pool.QueryRow(ctx, `select count(*) from `+copyOwedSchema+`.refs_forms_owed`).Scan(&saved); err != nil || saved != 1 {
		t.Errorf("the owed queues saved twice hold %d rows of refs_forms_owed (%v), want the 1 the first save read", saved, err)
	}
}

func searchItemsByKind(t *testing.T, ctx context.Context, pool *store.Pool) map[string]int64 {
	t.Helper()
	rows, err := pool.Query(ctx, `select kind, count(*) from search_items group by kind`)
	if err != nil {
		t.Fatalf("count search_items by kind: %v", err)
	}
	defer rows.Close()
	out := map[string]int64{}
	for rows.Next() {
		var kind string
		var n int64
		if err := rows.Scan(&kind, &n); err != nil {
			t.Fatalf("scan search_items count: %v", err)
		}
		out[kind] = n
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate search_items counts: %v", err)
	}
	return out
}

func searchWordCountDiff(t *testing.T, ctx context.Context, pool *store.Pool) []string {
	t.Helper()
	rows, err := pool.Query(ctx, `
		with held as (
		  select s.project_key, w.word, count(*)::int as items
		    from search_items s cross join lateral unnest(tsvector_to_array(s.search)) as w (word)
		   where s.project_key is not null
		   group by 1, 2
		), items as (
		  select s.project_key, count(*)::int as items
		    from search_items s
		   where s.project_key is not null and length(s.search) > 0
		   group by 1
		)
		select format('word %s %s: counted %s, held by %s rows', coalesce(c.project_key, h.project_key), coalesce(c.word, h.word),
		              coalesce(c.items, 0), coalesce(h.items, 0))
		  from search_word_counts c full join held h on h.project_key = c.project_key and h.word = c.word
		 where c.items is distinct from h.items
		union all
		select format('project %s: counted %s items, listed %s, held by %s rows', coalesce(p.project_key, i.project_key),
		              coalesce(p.items, 0), coalesce(p.listed, false), coalesce(i.items, 0))
		  from search_word_projects p full join items i on i.project_key = p.project_key
		 where coalesce(p.items, 0) <> coalesce(i.items, 0) or coalesce(p.listed, false)
		 order by 1`)
	if err != nil {
		t.Fatalf("compare the search word counts with search_items: %v", err)
	}
	diff, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("compare the search word counts with search_items: %v", err)
	}
	return diff
}

func searchWordProjectItems(t *testing.T, ctx context.Context, pool *store.Pool, project string) int64 {
	t.Helper()
	var items int64
	if err := pool.QueryRow(ctx, `select coalesce((select items from search_word_projects where project_key = $1), 0)`, project).Scan(&items); err != nil {
		t.Fatalf("read %s's item count in search_word_projects: %v", project, err)
	}
	return items
}
