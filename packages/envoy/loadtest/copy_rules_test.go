package main

import (
	"bytes"
	"context"
	"encoding/json"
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
	Table    string
	Name     string
	DataType string
	UDTName  string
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

// TestCacheTablesRebuildOnRead proves that every table classified as copyRuleCache in copyRules
// has a rebuild-on-read test and that the server rebuilds its rows on read after the copy empties
// the table.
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
	if _, err := database.FillSearchItems(ctx); err != nil {
		t.Fatalf("fill search_items over the copy: %v", err)
	}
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
					if err := database.Pool.QueryRow(ctx, `select count(*) from comments where id > $1::uuid`, cursor).Scan(&want.TailRead); err != nil {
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
			} else if !finished {
				t.Errorf("the copy leaves the comments, which the clone's seed stopped inside, unfinished at %q", after)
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

func TestTheCopyKeepsSearchUpkeepWorkAtTheMultiple(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	writeSmallCopySource(t, database, "UPKEEP", 1)
	writeSmallCopySource(t, database, "UPPRIV", 1)
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, query, args...); err != nil {
			t.Fatalf("%s: %v", query, err)
		}
	}
	number := func(query string, args ...any) int64 {
		t.Helper()
		var n int64
		if err := database.Pool.QueryRow(ctx, query, args...).Scan(&n); err != nil {
			t.Fatalf("%s: %v", query, err)
		}
		return n
	}
	const privateText = "UpkeepPrivateSentinel7159"
	exec(`update projects set visibility = 'private' where key = 'UPPRIV'`)
	exec(`update issues set title = $1 where key = 'UPPRIV-1'`, privateText)
	exec(`update search_upkeep_state set marking=false where id`)
	exec(`delete from embedding_queue`)
	exec(`delete from search_upkeep_mark_texts`)
	exec(`delete from search_upkeep_marks`)
	exec(`insert into embedding_queue
		(kind,id,text_snapshot,content_hash,project_key,attempt_count,confirmed_failures,next_attempt_at,pending_since)
		select 'issue',i.key,b.text,encode(sha256(convert_to(b.text,'UTF8')),'hex'),i.project_key,
			4,2,'2025-02-03','2025-01-02'
		from issues i cross join lateral (
			select issue_embedding_text(i.title,issue_embedding_spec(i.key)) as text) b
		where i.key = 'UPPRIV-1'`)
	var window string
	if err := database.Pool.QueryRow(ctx, `select id::text || '#waiting' from artifacts
		where issue_key = 'UPPRIV-1' and is_primary`).Scan(&window); err != nil {
		t.Fatal(err)
	}
	exec(`insert into embedding_queue
		(kind,id,text_snapshot,content_hash,covers,project_key,attempt_count,confirmed_failures,
			next_attempt_at,dead,dead_model,pending_since)
		values ('document_block',$1,$2,encode(sha256(convert_to($2,'UTF8')),'hex'),
			array['waiting'],'UPPRIV',7,6,'2025-04-05',true,'test-model','2025-03-04')`,
		window, privateText+" queue-only text")
	exec(`insert into search_upkeep_marks
		(source,kind,key,title,version_id,spec_version,written_at)
		select 'issue_text','issue',i.key,i.title,v.id,v.number,'2025-01-02'
		from issues i join artifacts a on a.issue_key=i.key and a.is_primary
		join artifact_versions v on v.artifact_id=a.id where i.key='UPPRIV-1'`)
	exec(`insert into search_upkeep_marks (source,kind,key,title,written_at)
		values ('issue_text','issue','UPPRIV-1',$1,'2024-12-01')`, privateText+" historical title")
	exec(`insert into search_upkeep_mark_texts (mark_id,markdown)
		select id,$1 from search_upkeep_marks where version_id is null`, privateText+" removed markdown")
	exec(`insert into search_upkeep_enqueues (write_xid,written_at,kind,id,content_hash,outcome)
		select pg_current_xact_id(),'2025-01-02',kind,id,content_hash,'queued'
		from embedding_queue where kind='issue'`)
	exec(`insert into search_upkeep_marks (source,kind,items)
		values ('count','document_version',1),('count','component',1)`)
	exec(`update search_upkeep_state set marking=true,activated_at='2025-01-01',
		older_seen_at='2025-01-01',holder=gen_random_uuid(),ages_filled_at='2025-01-01',
		ages_cursor=null where id`)
	exec(`insert into duty_lease_generations (name,generation) values ('copy-upkeep-test',19)`)
	queueCount := number(`select count(*) from embedding_queue`)
	markCount := number(`select count(*) from search_upkeep_marks`)
	if queueCount != 2 || markCount != 4 {
		t.Fatalf("the source holds %d queue rows and %d marks, want 2 and 4", queueCount, markCount)
	}

	rec, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), copyOptions{
		Multiple: 3, SkipMigrate: true, RecoveryPoint: time.Now().UTC().Add(-time.Hour),
	})
	if err != nil {
		t.Fatalf("copyDatabase: %v", err)
	}
	if len(rec.PrivateProjects) != 1 {
		t.Fatalf("the copy names private projects %v, want one", rec.PrivateProjects)
	}
	if got := number(`select count(*) from embedding_queue`); got != 6 {
		t.Errorf("the copy holds %d queued items, want the source's 2 at multiple 3", got)
	}
	if got := number(`select count(*) from search_upkeep_marks`); got != 10 {
		t.Errorf("the copy holds %d marks, want three copies of each of the 3 replicated marks and one component mark", got)
	}
	if got := number(`select count(*) from search_upkeep_mark_texts t
		join search_upkeep_marks m on m.id=t.mark_id
		where m.source='issue_text' and m.version_id is null`); got != 3 {
		t.Errorf("the copy holds %d joined historical markdown rows, want 3", got)
	}
	if got := number(`select count(*) from search_upkeep_marks m join issues i on i.key=m.key
		join artifact_versions v on v.id=m.version_id join artifacts a on a.id=v.artifact_id
		where m.source='issue_text' and m.title=i.title and a.issue_key=i.key`); got != 3 {
		t.Errorf("the copy holds %d current text marks joined to their own title and version, want 3", got)
	}
	if got := number(`select count(*) from embedding_queue q join issues i on i.key=q.id
		where q.kind='issue' and q.text_snapshot=issue_embedding_text(i.title,issue_embedding_spec(i.key))
		and q.content_hash=encode(sha256(convert_to(q.text_snapshot,'UTF8')),'hex')
		and q.attempt_count=4 and q.confirmed_failures=2 and not q.dead
		and q.next_attempt_at-q.pending_since=interval '32 days'`); got != 3 {
		t.Errorf("the copy holds %d joined issue queue rows with their text, hash and retry age intact, want 3", got)
	}
	if got := number(`select count(*) from embedding_queue q join artifacts a on a.id::text=split_part(q.id,'#',1)
		where q.kind='document_block' and q.dead and q.dead_model='test-model'
		and q.attempt_count=7 and q.confirmed_failures=6 and q.covers=array['waiting']
		and q.next_attempt_at-q.pending_since=interval '32 days'
		and q.content_hash=encode(sha256(convert_to(q.text_snapshot,'UTF8')),'hex')
		and not exists(select from embeddings e where (e.kind,e.id)=(q.kind,q.id))`); got != 3 {
		t.Errorf("the copy holds %d queue-only dead windows with their owner, hash, retry and age intact, want 3", got)
	}
	if got := number(`select count(*) from embeddings e join issues i on e.kind='issue' and e.id=i.key
		where i.project_key=$1 and (e.embedding is null or e.embedded_hash is distinct from e.content_hash)`,
		rec.PrivateProjects[0]); got != 3 {
		t.Errorf("the copy holds %d still-pending issue vectors, want 3", got)
	}
	if got := number(`select count(*) from search_upkeep_window_ages a join embedding_queue q using(kind,id)`); got != 0 {
		t.Errorf("the copy indexes %d queued windows as stored-window ages", got)
	}
	if got := number(`select count(*) from search_upkeep_enqueues e join embedding_queue q
		on (q.kind,q.id,q.content_hash)=(e.kind,e.id,e.content_hash)
		where e.written_at=q.pending_since`); got != 3 {
		t.Errorf("the copy holds %d enqueue records joined to their queued text and age, want 3", got)
	}
	if got := number(`select count(*) from search_upkeep_state where id and marking
		and activated_at is not null and ages_filled_at is not null
		and holder is null and older_seen_at is null`); got != 1 {
		t.Errorf("the copy holds %d active process-independent upkeep states, want 1", got)
	}
	if got := number(`select count(*) from search_upkeep_window_slots where slot between 0 and 65535`); got != 65536 {
		t.Errorf("the copy holds %d lock slots, want 65536", got)
	}
	exec(`select search_upkeep_touch_slots(array[search_upkeep_slot('issue',$1)])`, rec.PrivateProjects[0]+"-1")
	if got := number(`select count(*) from search_upkeep_window_slots
		where slot=search_upkeep_slot('issue',$1) and touched>0`, rec.PrivateProjects[0]+"-1"); got != 1 {
		t.Error("the copy's issue writer cannot touch its lock slot")
	}
	if got := number(`select generation from duty_lease_generations where name='copy-upkeep-test'`); got != 19 {
		t.Errorf("the copy's fence generation is %d, want 19", got)
	}
	if got := number(`select (select count(*) from server_processes)
		+(select count(*) from server_process_search_upkeep)`); got != 0 {
		t.Errorf("the copy retained %d live process or process capability rows", got)
	}
	if got := number(`select count(*) from (
		select text_snapshot as body from embedding_queue union all
		select title from search_upkeep_marks union all
		select markdown from search_upkeep_mark_texts
		) t where body like '%' || $1 || '%'`, privateText); got != 0 {
		t.Errorf("the copy retained private prose in %d upkeep rows", got)
	}
	if got := number(`select coalesce(sum(items),0)::bigint from (
		select items from search_upkeep_counts where kind='document_version'
		union all select items from search_upkeep_marks where source='count' and kind='document_version'
		) t`); got != number(`select count(*) from artifact_versions`) {
		t.Errorf("the upkeep base plus pending document count is %d, want the copied versions", got)
	}
	if got := number(`select coalesce(sum(items),0)::bigint from (
		select items from search_upkeep_counts where kind='component'
		union all select items from search_upkeep_marks where source='count' and kind='component'
		) t`); got != number(`select count(*) from components`) {
		t.Errorf("the upkeep base plus pending component count is %d, want the unmultiplied components", got)
	}
	exec(`insert into server_processes
		(instance,signing_keys,schema_version,schema_creatable,embedder_identity,file_store,owner_lock_protocol)
		values (gen_random_uuid(),'{copy-upkeep}',1,1,'test-model',false,1)`)
	if got := number(`select count(*) from search_upkeep_state where not marking
		and activated_at is null and older_seen_at is not null`); got != 1 {
		t.Error("an older process's registration did not gate the copied upkeep state off")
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
