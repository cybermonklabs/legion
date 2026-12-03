package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	dispatchapi "github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/textversions"
	"github.com/sjawhar/envoy/internal/testwait"
)

// schemaColumn describes one column from information_schema.columns.
type schemaColumn struct {
	Table    string
	Name     string
	DataType string
	UDTName  string
}

// isTextBearingType reports whether a Postgres column type can carry text as defined in Part B
// step 3: text, varchar, char, citext, json, jsonb, bytea, tsvector, or an array of any of them.
func isTextBearingType(dataType, udtName string) bool {
	switch strings.ToLower(dataType) {
	case "text", "character varying", "character", "json", "jsonb", "bytea", "tsvector":
		return true
	}
	u := strings.ToLower(udtName)
	u = strings.TrimPrefix(u, "_")
	switch u {
	case "text", "varchar", "bpchar", "char", "citext", "json", "jsonb", "bytea", "tsvector":
		return true
	}
	return false
}

// isUUIDType reports whether a Postgres column is uuid or uuid[].
func isUUIDType(dataType, udtName string) bool {
	if strings.EqualFold(dataType, "uuid") {
		return true
	}
	u := strings.TrimPrefix(strings.ToLower(udtName), "_")
	return u == "uuid"
}

// isKeyNamedColumn reports whether a column's name indicates an issue/project/entity key.
func isKeyNamedColumn(name string) bool {
	n := strings.ToLower(name)
	return n == "key" || strings.HasSuffix(n, "_key") || strings.HasSuffix(n, "_keys")
}

// TestEveryTableOfTheSchemaHasACopyRule is the inventory test of Part B step 5: every base table
// of the migrated public schema has a rule in copyRules; every rule names an existing table;
// every omit rule states why; every replicate table with TextCols lets scrubWhereClause select its
// private rows (it has PrivateScrubWhere, ProjectKeyCol, or IssueKeyCol); and every text-bearing
// column, uuid column, and key-named
// column of a replicate table is classified by its rule.
func TestEveryTableOfTheSchemaHasACopyRule(t *testing.T) {
	database := storetest.Open(t)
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
		select table_name, column_name, data_type, udt_name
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
		if err := colRows.Scan(&c.Table, &c.Name, &c.DataType, &c.UDTName); err != nil {
			t.Fatalf("scan column: %v", err)
		}
		colsByTable[c.Table] = append(colsByTable[c.Table], c)
	}
	if err := colRows.Err(); err != nil {
		t.Fatalf("iterate public columns: %v", err)
	}

	var failures []string
	tableSet := map[string]bool{}
	for _, table := range tables {
		tableSet[table] = true
		rule, ok := copyRules[table]
		if !ok {
			failures = append(failures, fmt.Sprintf("table %q has no copy rule", table))
			continue
		}
		cols := colsByTable[table]
		colSet := map[string]bool{}
		for _, c := range cols {
			colSet[c.Name] = true
		}

		switch rule.Table {
		case copyRuleReplicate:
			classified := map[string]bool{}
			addList := func(kind string, names []string) {
				for _, n := range names {
					if !colSet[n] {
						failures = append(failures, fmt.Sprintf("table %q %s names unknown column %q", table, kind, n))
					}
					classified[n] = true
				}
			}
			if rule.ProjectKeyCol != "" {
				addList("ProjectKeyCol", []string{rule.ProjectKeyCol})
			}
			if rule.IssueKeyCol != "" {
				addList("IssueKeyCol", []string{rule.IssueKeyCol})
			}
			addList("KeyCols", rule.KeyCols)
			addList("UUIDCols", rule.UUIDCols)
			addList("IDCols", rule.IDCols)
			addList("EventIDCols", rule.EventIDCols)
			addList("TextCols", rule.TextCols)
			addList("MetaTextCols", rule.MetaTextCols)
			addList("PKCols", rule.PKCols)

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
			}
			if len(rule.TextCols) > 0 {
				if _, err := scrubWhereClause(rule); err != nil {
					failures = append(failures, fmt.Sprintf("replicate table %q holds TextCols but scrubWhereClause selects none (needs PrivateScrubWhere, ProjectKeyCol, or IssueKeyCol): %v", table, err))
				}
			}
		case copyRuleGlobal, copyRuleCache:
			// Valid.
		case copyRuleOmit:
			if strings.TrimSpace(rule.Why) == "" {
				failures = append(failures, fmt.Sprintf("omit table %q has empty Why", table))
			}
		default:
			failures = append(failures, fmt.Sprintf("table %q has unknown rule kind %q", table, rule.Table))
		}
	}

	var extra []string
	for table := range copyRules {
		if !tableSet[table] {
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

// newCopyTestServer registers an in-process Dispatch API server over database with trusted header
// identity, shutting down background workers and docs.Service on test cleanup.
func newCopyTestServer(t *testing.T, database *store.Store) http.Handler {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	broker := events.NewBroker()
	ident := identity.HeaderIdentity{People: store.NewPgPeopleStore(database.Pool, auth.SingleSigningKey("copy-test-signing-key"), nil)}
	docSvc := docs.New(docs.Deps{
		Store:    database,
		Events:   broker,
		Identity: ident,
	})
	deps, err := dispatchapi.NewDeps(dispatchapi.DepsInput{
		Store:    database,
		Identity: ident,
		Docs:     docSvc,
		Events:   broker,
	})
	if err != nil {
		cancel()
		t.Fatalf("api.NewDeps: %v", err)
	}
	mux := http.NewServeMux()
	bg := dispatchapi.Register(mux, ctx, deps)
	t.Cleanup(func() {
		cancel()
		bg.Wait()
		if err := docSvc.Shutdown(context.Background()); err != nil {
			t.Errorf("shutdown docs service: %v", err)
		}
	})
	return mux
}

// TestCacheTablesRebuildOnRead proves that every table classified as copyRuleCache in copyRules
// has a rebuild-on-read test and that the server rebuilds its rows on read after the copy empties
// the table.
func TestCacheTablesRebuildOnRead(t *testing.T) {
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
			// Empty text_trees as the copy does for cache tables.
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

			// Read the version with Dispatch-Trees: 1; the server must rebuild text_trees on read.
			req = httptest.NewRequest(http.MethodGet, "/api/v1/artifacts/"+artID+"/versions/1", nil)
			req.Header.Set("X-Dispatch-User", "alice")
			req.Header.Set("Dispatch-Trees", "1")
			rec = httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("get version with Dispatch-Trees: %d %s", rec.Code, rec.Body.String())
			}
			// The server stores rebuilt display trees on its background goroutine (api/text_trees.go).
			testwait.Until(t, "text_trees to be rebuilt on read", func() (int, bool) {
				var countAfter int
				if err := database.Pool.QueryRow(ctx, `select count(*) from text_trees`).Scan(&countAfter); err != nil {
					t.Fatalf("count text_trees after read: %v", err)
				}
				return countAfter, countAfter >= 1
			})
		},
		"search_term_stats":  func(t *testing.T) { testRelatedCheckRebuildsTermCounts(t, "search_term_stats") },
		"search_term_totals": func(t *testing.T) { testRelatedCheckRebuildsTermCounts(t, "search_term_totals") },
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

// copyTestPost sends body to path as alice and returns the answer, failing on any but 200 or 201.
func copyTestPost(t *testing.T, handler http.Handler, path, body string) []byte {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Dispatch-User", "alice")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated && rec.Code != http.StatusOK {
		t.Fatalf("POST %s -> %d: %s", path, rec.Code, rec.Body.String())
	}
	return rec.Body.Bytes()
}

// testRelatedCheckRebuildsTermCounts empties table, as the copy empties a cache table, and finds
// its rows again once GET /api/v1/projects/{key}/related, the related-item check an issue create
// runs, has read the project.
func testRelatedCheckRebuildsTermCounts(t *testing.T, table string) {
	database := storetest.Open(t)
	ctx := context.Background()
	handler := newCopyTestServer(t, database)
	copyTestPost(t, handler, "/api/v1/projects", `{"key":"TRM","name":"Term counts"}`)
	copyTestPost(t, handler, "/api/v1/issues", `{"project":"TRM","title":"Calibrate the harbour crane","spec":"# Spec\n\nThe harbour crane needs calibration.\n"}`)
	if _, err := database.Pool.Exec(ctx, `truncate table search_term_stats, search_term_totals`); err != nil {
		t.Fatalf("empty the term counts: %v", err)
	}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/projects/TRM/related?title=harbour+crane+calibration&keywords_only=true", nil)
	req.Header.Set("X-Dispatch-User", "alice")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET related: %d %s", rec.Code, rec.Body.String())
	}
	testwait.Until(t, table+" to be rebuilt by the related check", func() (int, bool) {
		var n int
		if err := database.Pool.QueryRow(ctx, `select count(*) from `+quoteIdent(table)+` where project_key = 'TRM'`).Scan(&n); err != nil {
			t.Fatalf("count %s: %v", table, err)
		}
		return n, n >= 1
	})
}

// TestDerivedTablesRebuildAfterTheCopy proves the keyword-search tables hold rows again after the
// copy has written them: search_text_versions is replicated with each replica's keys and search
// vectors (textversions.FillToHorizon over the copied event log) for the source issue and for its
// replica, and the single search_text_versions_fill cursor row survives the copy.
func TestDerivedTablesRebuildAfterTheCopy(t *testing.T) {
	database := storetest.Open(t)
	ctx := context.Background()
	t.Run("write", func(t *testing.T) {
		handler := newCopyTestServer(t, database)
		copyTestPost(t, handler, "/api/v1/projects", `{"key":"DRV","name":"Derived"}`)
		copyTestPost(t, handler, "/api/v1/issues", `{"project":"DRV","title":"Rebuild the keyword rows","spec":"# Spec\n\nKeyword rows come back.\n"}`)
		copyTestPost(t, handler, "/api/v1/issues/DRV-1/comments", `{"body":"A comment the keyword fill reads."}`)
	})
	// Populate search_text_versions (and its fill cursor) from the server writes, as the running
	// server would, so the copy has source rows to replicate.
	if err := textversions.FillToHorizon(ctx, database, events.NewHorizon(database.Pool)); err != nil {
		t.Fatalf("FillToHorizon before copy: %v", err)
	}
	if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), copyOptions{
		Multiple:        2,
		PrivateProjects: []string{},
		SkipMigrate:     true,
	}); err != nil {
		t.Fatalf("copyDatabase: %v", err)
	}
	// search_text_versions is replicated per key, so it holds keyword rows for the source issue and
	// its replica after the copy; this fails if the keyword rows are not rebuilt.
	for _, key := range []string{"DRV-1", "DRV-2"} {
		var n int
		if err := database.Pool.QueryRow(ctx, `select count(*) from search_text_versions where issue_key = $1`, key).Scan(&n); err != nil {
			t.Fatalf("count search_text_versions for %s: %v", key, err)
		}
		if n == 0 {
			t.Errorf("search_text_versions holds no row for %s after the copy", key)
		}
	}
	// search_text_versions_fill is the fill's single cursor row with no key column, so check it once,
	// outside the per-key loop: the copy keeps it and moves it to the copy's newest event.
	var fill int
	if err := database.Pool.QueryRow(ctx, `select count(*) from search_text_versions_fill`).Scan(&fill); err != nil {
		t.Fatalf("count search_text_versions_fill: %v", err)
	}
	if fill == 0 {
		t.Error("search_text_versions_fill holds no cursor row after the copy")
	}
}

// TestCopyResetsTheSearchItemsFillSoTheServerRebuildsIt proves the copy leaves search_items for the
// server to rebuild over the multiplied items. A source holding search_items for every item with its
// fill recorded done - as a production clone is - is copied; the copy empties search_items (its omit
// rule) and resets its fill cursor (copy_multiply.go's numbers step), so the server's fill
// (store.FillSearchItems) then writes one row per item of the copy, replicas included, and
// seed-finish's wait (waitSearchItems) returns once that pass is done and the queue is drained.
// Without the cursor reset the clone's done survives the copy, the fill does nothing and search_items
// stays empty, which the per-kind counts below catch.
func TestCopyResetsTheSearchItemsFillSoTheServerRebuildsIt(t *testing.T) {
	database := storetest.Open(t)
	ctx := context.Background()
	writeResumeCopySource(t, database)
	// Fill search_items for the source as the running server does: its triggers queued every item as
	// it was written, and the worker drains the queue into search_items. The migration recorded the
	// fill done on the empty database, so a production clone holds search_items full with done true.
	for {
		n, err := database.DrainSearchItemsQueue(ctx)
		if err != nil {
			t.Fatalf("drain search_items_queue for the source: %v", err)
		}
		if n == 0 {
			break
		}
	}
	if done, err := database.SearchItemsFillDone(ctx); err != nil {
		t.Fatalf("read the source fill's done: %v", err)
	} else if !done {
		t.Fatal("the source's search-items fill is not recorded done")
	}
	searchKinds := []string{"issue", "document", "comment", "ask", "message"}
	before := searchItemsByKind(t, ctx, database.Pool)
	for _, kind := range searchKinds {
		if before[kind] == 0 {
			t.Fatalf("the source holds no searchable %s before the copy: %v", kind, before)
		}
	}
	if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), copyOptions{
		CopyID: "search-items-rebuild", Multiple: copyTestMultiple, PrivateProjects: []string{}, SkipMigrate: true,
	}); err != nil {
		t.Fatalf("copyDatabase: %v", err)
	}
	if emptied := countTable(t, ctx, database.Pool, "search_items"); emptied != 0 {
		t.Fatalf("search_items holds %d rows after the copy, want 0 until the server's fill reruns", emptied)
	}
	// The server boots on the copy and fills again over the multiplied items.
	if _, err := database.FillSearchItems(ctx); err != nil {
		t.Fatalf("fill search_items over the copy: %v", err)
	}
	// seed-finish's wait returns once the fill is done and the queue is drained.
	fin, _ := fakeFinisher(15*time.Minute, &bytes.Buffer{})
	if err := fin.waitSearchItems(ctx, database.Pool); err != nil {
		t.Fatalf("seed-finish's search-items wait: %v", err)
	}
	after := searchItemsByKind(t, ctx, database.Pool)
	for _, kind := range searchKinds {
		if after[kind] != copyTestMultiple*before[kind] {
			t.Errorf("search_items holds %d %s rows after the copy's rebuild, want %d (%d * %d)",
				after[kind], kind, copyTestMultiple*before[kind], copyTestMultiple, before[kind])
		}
	}
}

// searchItemsByKind counts search_items rows by kind.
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
