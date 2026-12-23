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

	"github.com/jackc/pgx/v5"
	dispatchapi "github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/graphcensus"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/textversions"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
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

// isVectorType reports whether a column is one of pgvector's vector types.
func isVectorType(udtName string) bool {
	switch strings.ToLower(udtName) {
	case "vector", "halfvec", "sparsevec":
		return true
	}
	return false
}

// TestEveryTableOfTheSchemaHasACopyRule is the inventory test of Part B step 5: every base table
// of the migrated public schema has a rule in copyRules; every rule names an existing table and
// only columns its table holds; every omit rule states why; every replicate table with TextCols
// lets scrubWhereClause select its private rows (it has PrivateScrubWhere, ProjectKeyCol, or
// IssueKeyCol); every text-bearing column, uuid column, and key-named column of a replicate table
// is classified by its rule, PKCols aside, which names the key the scrub updates by and no class;
// and every pgvector column of a replicate table the copy writes is in VectorCols.
func TestEveryTableOfTheSchemaHasACopyRule(t *testing.T) {
	t.Parallel()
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

	// A partition with no rule of its own takes its partitioned table's, as the copy's own check
	// does (copyTablesWithNoRule).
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
				if !colSet[n] {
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
		addList("EventIDCols", rule.EventIDCols, true)
		addList("TextCols", rule.TextCols, true)
		addList("MetaTextCols", rule.MetaTextCols, true)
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
				if rule.KeptBy == "" && isVectorType(c.UDTName) && !slices.Contains(rule.VectorCols, c.Name) {
					failures = append(failures, fmt.Sprintf("replicate table %q vector column %q (%s) is not in VectorCols: each replica would repeat its source's vector", table, c.Name, c.UDTName))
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
	ident := identity.HeaderIdentity{People: peoplestore.NewPgPeopleStore(database.Pool, auth.SingleSigningKey("copy-test-signing-key"), nil)}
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
	t.Parallel()
	// search_term_stats and search_term_totals are both rebuilt by one GET
	// /api/v1/projects/{key}/related, so set the related check up once and let each table's
	// subtest check its own rows.
	termDB := storetest.Open(t)
	termCtx := context.Background()
	termHandler := newCopyTestServer(t, termDB)
	copyTestPost(t, termHandler, "/api/v1/projects", `{"key":"TRM","name":"Term counts"}`)
	copyTestPost(t, termHandler, "/api/v1/issues", `{"project":"TRM","title":"Calibrate the harbour crane","spec":"# Spec\n\nThe harbour crane needs calibration.\n"}`)
	// The create's related-item check starts a term refresh in the background (ensureSearchTermStats,
	// api/related_terms.go), which may still run here. It locks the project's search_term_totals row
	// before it writes search_term_stats. TRUNCATE takes its locks in the order it names the tables,
	// so it names them in that same order: the reverse order deadlocks with the running refresh
	// (SQLSTATE 40P01).
	if _, err := termDB.Pool.Exec(termCtx, `truncate table search_term_totals, search_term_stats`); err != nil {
		t.Fatalf("empty the term counts: %v", err)
	}
	termReq := httptest.NewRequest(http.MethodGet, "/api/v1/projects/TRM/related?title=harbour+crane+calibration&keywords_only=true", nil)
	termReq.Header.Set("X-Dispatch-User", "alice")
	termRec := httptest.NewRecorder()
	termHandler.ServeHTTP(termRec, termReq)
	if termRec.Code != http.StatusOK {
		t.Fatalf("GET related: %d %s", termRec.Code, termRec.Body.String())
	}
	checkTermCount := func(table string) func(*testing.T) {
		return func(t *testing.T) {
			testwait.Until(t, table+" to be rebuilt by the related check", func() (int, bool) {
				var n int
				if err := termDB.Pool.QueryRow(termCtx, `select count(*) from `+quoteIdent(table)+` where project_key = 'TRM'`).Scan(&n); err != nil {
					t.Fatalf("count %s: %v", table, err)
				}
				return n, n >= 1
			})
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
	// Populate search_text_versions (and its fill cursor) from the server writes, as the running
	// server would, so the copy has source rows to replicate.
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
// seed-finish's boot work wait returns once that pass is done and the queue is drained.
// Without the cursor reset the clone's done survives the copy, the fill does nothing and search_items
// stays empty, which the per-kind counts below catch.
func TestCopyResetsTheSearchItemsFillSoTheServerRebuildsIt(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	writeResumeCopySource(t, database)
	// Fill search_items for the source as the running server does: its triggers queued every item as
	// it was written, and the worker drains the queue into search_items. The migration recorded the
	// fill done on the empty database, so a production clone holds search_items full with done true.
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
	searchKinds := []string{"issue", "document", "comment", "ask", "message"}
	before := searchItemsByKind(t, ctx, database.Pool)
	for _, kind := range searchKinds {
		if before[kind] == 0 {
			t.Fatalf("the source holds no searchable %s before the copy: %v", kind, before)
		}
	}
	if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), copyOptions{
		CopyID: "search-items-rebuild", Multiple: copyTestMultiple, PrivateProjects: []string{}, SkipMigrate: true, RecoveryPoint: time.Now().UTC(),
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
	// seed-finish's wait ends once the copy owes neither the fill nor the queue.
	requireBootWorkSettled(t, ctx, database.Pool, "search_items_fill", "search_items_queue")
	after := searchItemsByKind(t, ctx, database.Pool)
	for _, kind := range searchKinds {
		if after[kind] != copyTestMultiple*before[kind] {
			t.Errorf("search_items holds %d %s rows after the copy's rebuild, want %d (%d * %d)",
				after[kind], kind, copyTestMultiple*before[kind], copyTestMultiple, before[kind])
		}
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
