package main

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

var copyTriggerSQLNoise = regexp.MustCompile(`(?s)--[^\n]*|/\*.*?\*/|'(?:[^']|'')*'`)

var copyTriggerWord = regexp.MustCompile(`[a-z0-9_]+`)

var copyTriggerCall = regexp.MustCompile(`(?i)(?:^|[^a-z0-9_])([a-z_][a-z0-9_]*)\s*\(`)

// copyKeyTouch matches an update that sets one column to itself, which has the row's own triggers fill it again.
var copyKeyTouch = regexp.MustCompile(`(?i)update\s+(?:public\.)?([a-z0-9_]+)\s+(?:[a-z]+\s+)?set\s+"?([a-z0-9_]+)"?\s*=\s*(?:[a-z]+\.)?"?([a-z0-9_]+)"?\s+(?:from|where)\s`)

// withoutKeyTouches takes out of a function's source each update that touches a column of
// copyEmptyColumns alone, since the copy keeps that column empty.
func withoutKeyTouches(source string) string {
	return copyKeyTouch.ReplaceAllStringFunc(source, func(update string) string {
		if m := copyKeyTouch.FindStringSubmatch(update); m[2] == m[3] && slices.Contains(copyEmptyOf(m[1]), m[2]) {
			return " "
		}
		return update
	})
}

// These match where a function sets columns: of the row that it runs for, by an assignment or a query's
// into, and of another row, by an update or an insert.
var (
	copyRowAssigned = regexp.MustCompile(`(?i)\bnew\."?([a-z0-9_]+)"?\s*:?=`)
	copyRowSelected = regexp.MustCompile(`(?is)\binto\s+(?:strict\s+)?(new\..*?)(?:\sfrom\s|;)`)
	copyRowColumn   = regexp.MustCompile(`(?i)\bnew\."?([a-z0-9_]+)`)
	copyUpdated     = regexp.MustCompile(`(?is)\bupdate\s+(?:only\s+)?(?:public\.)?"?([a-z0-9_]+)"?\s+(?:(?:as\s+)?[a-z]+\s+)?set\s+(.*?)(?:\sfrom\s|\swhere\s|;)`)
	copyUpdatedSet  = regexp.MustCompile(`(?i)"?([a-z0-9_]+)"?\s*=`)
	copyInserted    = regexp.MustCompile(`(?is)\binsert\s+into\s+(?:public\.)?"?([a-z0-9_]+)"?(?:\s+as\s+[a-z]+)?\s*\(([^()]*)\)`)
	copyInsertedSet = regexp.MustCompile(`(?i)([a-z0-9_]+)`)
)

// storedKeysSetBy names each column of copyEmptyColumns that a trigger's function sets for a row of
// table or of another table. An update that sets one to itself has only the row's own triggers fill it.
func storedKeysSetBy(table, source string) []string {
	source = withoutKeyTouches(copyTriggerSQLNoise.ReplaceAllString(source, " "))
	var set []string
	add := func(table string, columns [][]string) {
		for _, column := range columns {
			if name := strings.ToLower(column[1]); slices.Contains(copyEmptyOf(strings.ToLower(table)), name) {
				set = append(set, strings.ToLower(table)+"."+name)
			}
		}
	}
	add(table, copyRowAssigned.FindAllStringSubmatch(source, -1))
	for _, into := range copyRowSelected.FindAllStringSubmatch(source, -1) {
		add(table, copyRowColumn.FindAllStringSubmatch(into[1], -1))
	}
	for _, update := range copyUpdated.FindAllStringSubmatch(source, -1) {
		add(update[1], copyUpdatedSet.FindAllStringSubmatch(update[2], -1))
	}
	for _, insert := range copyInserted.FindAllStringSubmatch(source, -1) {
		add(insert[1], copyInsertedSet.FindAllStringSubmatch(insert[2], -1))
	}
	slices.Sort(set)
	return slices.Compact(set)
}

// TestEachTriggerThatFillsAStoredKeyIsAKeyTrigger reads the function of each trigger of the schema. One
// that sets a column of copyEmptyColumns is a trigger that the copy turns off (copyKeyTriggers), or the
// copy's rows would hold what it writes. Each key trigger that runs before a write sets such a column
// where its table has one, so the reading finds what it looks for.
func TestEachTriggerThatFillsAStoredKeyIsAKeyTrigger(t *testing.T) {
	t.Parallel()
	rows, err := storetest.Open(t).Pool.Query(t.Context(), `select c.relname::text, t.tgname::text, p.prosrc, `+copyKeyTriggers+`, t.tgtype & 2 <> 0
		from pg_trigger t join pg_class c on c.oid = t.tgrelid join pg_proc p on p.oid = t.tgfoid
		where c.relnamespace = 'public'::regnamespace and not t.tgisinternal order by 1, 2`)
	if err != nil {
		t.Fatal(err)
	}
	var table, trigger, source string
	var key, before bool
	found := 0
	if _, err := pgx.ForEachRow(rows, []any{&table, &trigger, &source, &key, &before}, func() error {
		set := storedKeysSetBy(table, source)
		switch {
		case !key && len(set) > 0:
			t.Errorf("the trigger %s of %s sets the stored keys %v, and copyKeyTriggers does not match it", trigger, table, set)
		case key && before && copyEmptyOf(table) != nil:
			found++
			if len(set) == 0 {
				t.Errorf("the trigger %s of %s fills stored keys, and its function was read as one that sets none", trigger, table)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if found == 0 {
		t.Fatal("the schema holds no trigger that fills stored keys, so the test reads nothing")
	}
}

type copyTriggerUse struct {
	Owner, Trigger, Table string
	Inserts, Changes      bool
}

func copyTriggerUses(t *testing.T, ctx context.Context, pool *store.Pool) []copyTriggerUse {
	t.Helper()
	sources, writes := map[string][]string{}, map[string][]string{}
	rows, err := pool.Query(ctx, `select proname, prosrc from pg_proc where pronamespace = 'public'::regnamespace`)
	if err != nil {
		t.Fatalf("read public's functions: %v", err)
	}
	for rows.Next() {
		var name, src string
		if err := rows.Scan(&name, &src); err != nil {
			t.Fatal(err)
		}
		src = copyTriggerSQLNoise.ReplaceAllString(src, " ")
		sources[name] = append(sources[name], src)
		writes[name] = append(writes[name], withoutKeyTouches(src))
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	type tableNames struct {
		name                string
		use, insert, change *regexp.Regexp
	}
	var tables []tableNames
	rows, err = pool.Query(ctx, `select table_name from information_schema.tables where table_schema = 'public' and table_type = 'BASE TABLE'`)
	if err != nil {
		t.Fatalf("list public base tables: %v", err)
	}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		quoted := regexp.QuoteMeta(name)
		tables = append(tables, tableNames{
			name:   name,
			use:    regexp.MustCompile(`(?i)(?:^|[^a-z0-9_.])(?:public\.)?` + quoted + `(?:[^a-z0-9_]|$)`),
			insert: regexp.MustCompile(`(?i)insert\s+into\s+(?:public\.)?` + quoted + `(?:[^a-z0-9_]|$)`),
			change: regexp.MustCompile(`(?i)(?:update|delete\s+from)\s+(?:only\s+)?(?:public\.)?` + quoted + `(?:[^a-z0-9_]|$)`),
		})
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	// A function names few of the tables, so its words choose whose patterns read it, and it is read once
	// for all the triggers that reach it.
	named, calls := map[string][]copyTriggerUse{}, map[string][]string{}
	for function := range sources {
		for i, src := range sources[function] {
			lower := strings.ToLower(src)
			for _, m := range copyTriggerCall.FindAllStringSubmatch(lower, -1) {
				if sources[m[1]] != nil {
					calls[function] = append(calls[function], m[1])
				}
			}
			words := map[string]bool{}
			for _, word := range copyTriggerWord.FindAllString(lower, -1) {
				words[word] = true
			}
			for _, table := range tables {
				if words[table.name] && table.use.MatchString(src) {
					named[function] = append(named[function], copyTriggerUse{Table: table.name,
						Inserts: table.insert.MatchString(src), Changes: table.change.MatchString(writes[function][i])})
				}
			}
		}
	}
	rows, err = pool.Query(ctx, `
		select c.relname, t.tgname, p.proname
		from pg_trigger t
		join pg_class c on c.oid = t.tgrelid
		join pg_proc p on p.oid = t.tgfoid
		where c.relnamespace = 'public'::regnamespace and not t.tgisinternal
		  and t.tgenabled in ('O', 'A') and t.tgtype & (4 | 16) <> 0
		order by 1, 2`)
	if err != nil {
		t.Fatalf("read the triggers: %v", err)
	}
	type trigger struct{ owner, name, function string }
	var triggers []trigger
	for rows.Next() {
		var tg trigger
		if err := rows.Scan(&tg.owner, &tg.name, &tg.function); err != nil {
			t.Fatal(err)
		}
		triggers = append(triggers, tg)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	var uses []copyTriggerUse
	for _, tg := range triggers {
		reached := map[string]bool{tg.function: true}
		for queue := []string{tg.function}; len(queue) > 0; queue = queue[1:] {
			for _, name := range calls[queue[0]] {
				if !reached[name] {
					reached[name] = true
					queue = append(queue, name)
				}
			}
		}
		used := map[string]copyTriggerUse{}
		for function := range reached {
			for _, use := range named[function] {
				held := used[use.Table]
				used[use.Table] = copyTriggerUse{Owner: tg.owner, Trigger: tg.name, Table: use.Table,
					Inserts: held.Inserts || use.Inserts, Changes: held.Changes || use.Changes}
			}
		}
		for _, table := range tables {
			if use, ok := used[table.name]; ok && table.name != tg.owner {
				uses = append(uses, use)
			}
		}
	}
	return uses
}

var (
	copyKeptWhole = map[string]string{
		"priority_members": "priority_members_recompute writes an issue's membership from its chain and its priority tuples, whether issues' or priority_tuples' trigger calls it",
		"issue_resolved":   "issue_resolved_recompute writes what an issue resolves from its chain and its component, whether issues' or issue_components' trigger calls it",
	}
	copyWrittenForPaused = map[string]string{
		"document_search":        "copyBulkWrites writes each document's row from its newest version",
		"issues":                 "copyBulkWrites computes each issue's search vector over its newest spec",
		"search_coverage_issues": "rebuild recomputes each issue's row, whatever its triggers wrote",

		"meaning_vectors":             "the trigger clears a vector whose embedding changed, and the copy changes an embedding's times alone",
		"search_upkeep_window_slots":  "the trigger counts up the rows it locks for its transaction, and no reader takes the count",
		"user_agent_thread_dismissed": "the trigger clears a mark at a later message, and the source's marks already follow all its messages",
	}
)

// TestEveryTriggerOwnerIsWrittenInOrder reads from pg_trigger, and from the source of each
// trigger's function and of each function it calls, the tables a trigger of a table the copy
// writes names. The copy writes tables in the order its foreign keys and copyWrittenAfter give
// (copyReplicatedTables), and the test fails naming each of these the order does not hold:
//   - a trigger that inserts rows of a table the copy writes too has that table written after its
//     own, so a replica keeps the copy's row rather than the trigger's;
//   - a trigger that keeps a table the copy leaves to triggers (KeptBy), and reads a table the copy
//     writes, has that table written before its own, so the row it writes for a replica reads the
//     replica's rows; where each writer computes the kept rows whole (copyKeptWhole), the writer
//     written last follows every table the writers read.
//
// A trigger the multiply pauses writes nothing, so it takes no part. It holds each of
// copySchemas to that.
func TestEveryTriggerOwnerIsWrittenInOrder(t *testing.T) {
	t.Parallel()
	for _, schema := range copySchemas {
		t.Run(schema.name, func(t *testing.T) {
			t.Parallel()
			requireTriggerOwnersInOrder(t, schema.open(t))
		})
	}
}

func requireTriggerOwnersInOrder(t *testing.T, database *store.Store) {
	t.Helper()
	ctx := context.Background()
	meta, err := loadCopyTableMeta(ctx, database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	order, _ := copyReplicatedTables(meta)
	written := map[string]bool{}
	for _, table := range order {
		written[table] = true
	}
	after := map[string]map[string]bool{}
	for _, table := range order {
		seen := map[string]bool{}
		for queue := []string{table}; len(queue) > 0; queue = queue[1:] {
			next := append(slices.Collect(maps.Keys(meta[queue[0]].ParentCols)), copyWrittenAfter[queue[0]]...)
			for _, p := range next {
				if written[p] && !seen[p] {
					seen[p] = true
					queue = append(queue, p)
				}
			}
		}
		after[table] = seen
	}
	kept := func(table string) bool {
		rule, ok := copyRules[table]
		return ok && rule.Table == copyRuleReplicate && !rule.replicated()
	}
	paused := copyPausedNames(t, ctx, database.Pool)

	uses := copyTriggerUses(t, ctx, database.Pool)
	keeps := map[string][]copyTriggerUse{}
	reads := map[[2]string][]string{}
	for _, use := range uses {
		if !written[use.Owner] || paused[[2]string{use.Owner, use.Trigger}] {
			continue
		}
		switch {
		case use.Inserts && written[use.Table]:
			if !after[use.Table][use.Owner] {
				t.Errorf("%s: the trigger %s of %s inserts its rows, so the copy writes %s after %s (copyWrittenAfter)", use.Table, use.Trigger, use.Owner, use.Table, use.Owner)
			}
		case use.Inserts && kept(use.Table):
			keeps[use.Table] = append(keeps[use.Table], use)
		case !use.Inserts && written[use.Table]:
			key := [2]string{use.Owner, use.Trigger}
			reads[key] = append(reads[key], use.Table)
		}
	}
	if len(keeps) == 0 {
		t.Fatal("no trigger of a table the copy writes keeps a table the copy leaves to triggers, so the test reads nothing")
	}
	for _, target := range slices.Sorted(maps.Keys(keeps)) {
		if _, ok := copyWrittenForPaused[target]; ok {
			continue
		}
		if _, ok := copyKeptWhole[target]; ok {
			writers, inputs := map[string]bool{}, map[string]bool{}
			for _, use := range keeps[target] {
				writers[use.Owner], inputs[use.Owner] = true, true
				for _, table := range reads[[2]string{use.Owner, use.Trigger}] {
					inputs[table] = true
				}
			}
			last := ""
			for _, table := range order {
				if writers[table] {
					last = table
				}
			}
			for _, input := range slices.Sorted(maps.Keys(inputs)) {
				if input != last && !after[last][input] {
					t.Errorf("%s: each writer's trigger computes its rows whole, and %s, the writer the copy writes last, is not written after %s, which a writer reads or is (copyWrittenAfter)", target, last, input)
				}
			}
			continue
		}
		for _, use := range keeps[target] {
			for _, table := range reads[[2]string{use.Owner, use.Trigger}] {
				if !after[use.Owner][table] {
					t.Errorf("%s: the trigger %s of %s that keeps it reads %s, so the copy writes %s after %s (copyWrittenAfter), or names %s in copyKeptWhole with its reason", target, use.Trigger, use.Owner, table, use.Owner, table, target)
				}
			}
		}
	}
}

func TestCopiedCommentListsKeepTheirScopeMarks(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	writeSmallCopySource(t, database, "WMCP", 1)
	if _, err := database.Pool.Exec(ctx, `update projects set visibility = 'private' where key = 'WMCP'`); err != nil {
		t.Fatal(err)
	}
	rec, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), copyOptions{
		Multiple: 2, PrivateProjects: []string{}, SkipMigrate: true, RecoveryPoint: time.Now().Add(-72 * time.Hour).UTC(),
	})
	if err != nil {
		t.Fatalf("copyDatabase: %v", err)
	}
	if len(rec.PrivateProjects) != 1 || rec.PrivateProjects[0] == "WMCP" {
		t.Fatalf("the copy names the private projects %v, want the renamed source project", rec.PrivateProjects)
	}
	project := rec.PrivateProjects[0]
	if _, err := database.Pool.Exec(ctx, `insert into project_access (project_key, principal_kind, principal, added_by)
		values ($1, 'person', 'alice', '{"kind":"user","id":"alice"}') on conflict do nothing`, project); err != nil {
		t.Fatalf("give alice access to the copied project: %v", err)
	}
	handler := newCopyTestServer(t, database)
	read := func(key, etag string, status int, document *string) string {
		t.Helper()
		target := "/api/v1/issues/" + key + "/comments"
		request := httptest.NewRequest(http.MethodGet, target, nil)
		request.Header.Set("X-Dispatch-User", "alice")
		request.Header.Set("Dispatch-Trees", "1")
		request.Header.Set("If-None-Match", etag)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if response.Code != status {
			t.Fatalf("GET %s with validator %q: status=%d body=%s, want %d", target, etag, response.Code, response.Body.String(), status)
		}
		if status == http.StatusNotModified {
			return etag
		}
		next := response.Header().Get("ETag")
		if next == "" || next == etag {
			t.Fatalf("GET %s answered validator %q, want a new nonempty validator after %q", target, next, etag)
		}
		var comments []struct {
			QuestionDocument json.RawMessage `json:"question_document"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &comments); err != nil {
			t.Fatalf("decode %s: %v", target, err)
		}
		if len(comments) != 1 || len(comments[0].QuestionDocument) == 0 {
			t.Fatalf("GET %s answered %s, want one comment with its question_document", target, response.Body.String())
		}
		var got *string
		if err := json.Unmarshal(comments[0].QuestionDocument, &got); err != nil {
			t.Fatal(err)
		}
		if (got == nil) != (document == nil) || got != nil && *got != *document {
			t.Fatalf("GET %s answered question_document %s, want %v", target, comments[0].QuestionDocument, document)
		}
		return next
	}
	type listState struct {
		key, document, commentXID, etag string
		watermark                       int64
	}
	history := func(key string, serverWrite bool) (int64, string) {
		t.Helper()
		var watermark, mark int64
		var paired bool
		var commentXID string
		if err := database.Pool.QueryRow(ctx, `
			select w.seq, m.seq, w.xmin = m.xmin, c.xmin::text
			from comments c
			join comment_watermarks w on w.issue_key = c.issue_key
			join comment_list_marks m on m.issue_key = c.issue_key and m.comment_id = c.id
			where c.issue_key = $1`, key).Scan(&watermark, &mark, &paired, &commentXID); err != nil {
			t.Fatalf("read %s's copied comment history: %v", key, err)
		}
		if watermark <= 0 || mark <= 0 || mark > watermark || serverWrite && (mark != watermark || !paired) {
			t.Fatalf("%s: watermark=%d mark=%d same transaction=%t server write=%t; want a positive watermark covering the mark, and a server write stamped together",
				key, watermark, mark, paired, serverWrite)
		}
		return watermark, commentXID
	}
	lists := []listState{{key: project + "-1"}, {key: project + "-2"}}
	for index := range lists {
		list := &lists[index]
		if err := database.Pool.QueryRow(ctx, `select id::text from artifacts where issue_key = $1 and is_primary`, list.key).Scan(&list.document); err != nil {
			t.Fatalf("read %s's copied spec: %v", list.key, err)
		}
		list.watermark, list.commentXID = history(list.key, false)
		list.etag = read(list.key, "", http.StatusOK, &list.document)
		read(list.key, list.etag, http.StatusNotModified, nil)
	}
	if lists[0].document == lists[1].document {
		t.Fatal("the replica's comment resolves against its source's spec")
	}
	var eventsBefore int64
	if err := database.Pool.QueryRow(ctx, `select count(*) from events`).Scan(&eventsBefore); err != nil {
		t.Fatal(err)
	}
	for index := range lists {
		list := &lists[index]
		if _, err := database.Pool.Exec(ctx, `update artifacts set is_primary = false where id = $1`, list.document); err != nil {
			t.Fatalf("remove %s's spec: %v", list.key, err)
		}
		watermark, commentXID := history(list.key, true)
		if watermark <= list.watermark || commentXID != list.commentXID {
			t.Fatalf("%s's scope-only write moved watermark %d to %d and comment transaction %s to %s, want a raised watermark without rewriting the comment",
				list.key, list.watermark, watermark, list.commentXID, commentXID)
		}
		list.etag = read(list.key, list.etag, http.StatusOK, nil)
		read(list.key, list.etag, http.StatusNotModified, nil)
		other := &lists[1-index]
		read(other.key, other.etag, http.StatusNotModified, nil)
	}
	var eventsAfter int64
	if err := database.Pool.QueryRow(ctx, `select count(*) from events`).Scan(&eventsAfter); err != nil {
		t.Fatal(err)
	}
	if eventsAfter != eventsBefore {
		t.Fatalf("the scope-only writes changed the event count from %d to %d", eventsBefore, eventsAfter)
	}
}

func copyPausedNames(t *testing.T, ctx context.Context, pool *store.Pool) map[[2]string]bool {
	t.Helper()
	rows, err := pool.Query(ctx, copyQuietTriggersSQL, copyQuietTables, slices.Concat(copyVectorTriggers(), copyOwedTriggers, copyReviewPinTriggers, copyStepOrderTriggers, copyUpkeepTriggers, copyWrittenVersionTriggers))
	if err != nil {
		t.Fatalf("read the triggers the multiply pauses: %v", err)
	}
	paused := map[[2]string]bool{}
	var table, name, enabled string
	if _, err := pgx.ForEachRow(rows, []any{&table, &name, &enabled}, func() error {
		paused[[2]string{table, name}] = true
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return paused
}

// TestEachPausedTriggerWritesRowsTheCopyWritesItself reads what each trigger that the multiply
// pauses writes. Each table is one the copy empties or keeps as the source's, one it writes from its
// source's rows, or one with its own statement (copyWrittenForPaused): the copy lacks no row for a
// pause. An update that only has a stored key filled again counts as no write (withoutKeyTouches). No
// trigger that counts rows for search coverage is paused. It holds each of copySchemas to that.
func TestEachPausedTriggerWritesRowsTheCopyWritesItself(t *testing.T) {
	t.Parallel()
	for _, schema := range copySchemas {
		t.Run(schema.name, func(t *testing.T) {
			t.Parallel()
			requirePausedTriggersCovered(t, schema.open(t))
		})
	}
}

func requirePausedTriggersCovered(t *testing.T, database *store.Store) {
	t.Helper()
	ctx := context.Background()
	paused := copyPausedNames(t, ctx, database.Pool)
	read := map[string]bool{}
	for _, use := range copyTriggerUses(t, ctx, database.Pool) {
		if !paused[[2]string{use.Owner, use.Trigger}] || !use.Inserts && !use.Changes {
			continue
		}
		read[use.Table] = true
		rule := copyRules[use.Table]
		_, named := copyWrittenForPaused[use.Table]
		switch {
		case named, rule.Table == copyRuleOmit, rule.Table == copyRuleCache, rule.Table == copyRuleOwed:
		case use.Table == "search_coverage_deltas":
			t.Errorf("the multiply pauses the trigger %s of %s, which counts its rows for search coverage", use.Trigger, use.Owner)
		case !rule.replicated():
			t.Errorf("the multiply pauses the trigger %s of %s, which writes %s, and the copy writes no row of it itself", use.Trigger, use.Owner, use.Table)
		case !use.Inserts:
			t.Errorf("the multiply pauses the trigger %s of %s, which changes rows of %s that the copy takes from its source: name the statement that changes them in copyWrittenForPaused", use.Trigger, use.Owner, use.Table)
		}
	}
	for table := range copyWrittenForPaused {
		if !read[table] {
			t.Errorf("copyWrittenForPaused names %s, which no paused trigger writes", table)
		}
	}
}

// TestTheMultiplyPausesTheTriggersOfTheStepOrder holds the multiply to pausing the two triggers that
// index a run as its node and its link are inserted. Each locks its run's node and writes a row that
// the copy writes itself after the multiply (settleNewerTables).
func TestTheMultiplyPausesTheTriggersOfTheStepOrder(t *testing.T) {
	t.Parallel()
	paused := copyPausedNames(t, t.Context(), storetest.Open(t).Pool)
	for table, name := range map[string]string{"workflow_nodes": "workflow_step_node_insert", "workflow_tuples": "workflow_step_link_insert"} {
		if !paused[[2]string{table, name}] {
			t.Errorf("the multiply leaves the trigger %s of %s on", name, table)
		}
	}
}

// TestTheMultiplyPausesTheTriggersOfTheSessionPairs holds the multiply to pausing the two triggers that
// write session_projects. The copy writes a replica's pair from its source's, with the source's time, and
// no key of the table refuses a second one.
func TestTheMultiplyPausesTheTriggersOfTheSessionPairs(t *testing.T) {
	t.Parallel()
	paused := copyPausedNames(t, t.Context(), storetest.Open(t).Pool)
	for table, name := range map[string]string{"events": "events_session_projects_inserted", "issue_sessions": "issue_sessions_session_projects_inserted"} {
		if !paused[[2]string{table, name}] {
			t.Errorf("the multiply leaves the trigger %s of %s on", name, table)
		}
	}
}

// TestThePairsOfAPrivateProjectNameItsMadeUpKey has one session work on an issue of a private project
// and one on the project itself, so that the server's triggers write both pairs on the real key and the
// real ids. The copy holds each pair once for the source and once for each replica of its session, on the
// project's made-up key, and neither real id, though the scrub's change of the first event's actor has the
// server write that session's row of issue_sessions again.
func TestThePairsOfAPrivateProjectNameItsMadeUpKey(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := t.Context()
	writeSmallCopySource(t, database, "PAIR", 1)
	for _, statement := range []string{
		`update projects set visibility = 'private' where key = 'PAIR'`,
		`insert into events (issue_key, seq, type, actor, payload, notify) values ('PAIR-1', 900, 'issue.updated', '{"kind":"session","id":"ses-quokkaissue"}', '{}', false)`,
		`insert into events (project_key, seq, type, actor, payload, notify) values ('PAIR', 901, 'project.updated', '{"kind":"session","id":"ses-quokkaproject"}', '{}', false)`,
	} {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	const pairs = `select count(*)::text || ' pairs of ' || count(distinct session_id) || ' sessions at ' || count(distinct first_at) || ' times in ' || coalesce(string_agg(distinct project_key, ' '), 'none') from session_projects`
	read := func(query string) (held string) {
		t.Helper()
		if err := database.Pool.QueryRow(ctx, query).Scan(&held); err != nil {
			t.Fatalf("%s: %v", query, err)
		}
		return held
	}
	if got, want := read(pairs), "2 pairs of 2 sessions at 2 times in PAIR"; got != want {
		t.Fatalf("the source holds %s, want %s", got, want)
	}
	record, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), copyOptions{Multiple: 2, SkipMigrate: true, RecoveryPoint: time.Now().UTC()})
	if err != nil {
		t.Fatal(err)
	}
	if len(record.PrivateProjects) != 1 || record.PrivateProjects[0] == "PAIR" {
		t.Fatalf("the copy names the private projects %v, want one made-up key", record.PrivateProjects)
	}
	if got, want := read(pairs), "4 pairs of 4 sessions at 2 times in "+record.PrivateProjects[0]; got != want {
		t.Errorf("the copy holds %s, want %s", got, want)
	}
	if got := read(`select coalesce(string_agg(session_id, ' '), 'none') from session_projects where session_id like '%quokka%'`); got != "none" {
		t.Errorf("the copy's pairs name the private sessions %s", got)
	}
}

// TestEachReplicaHoldsItsMeaningVectors writes issues with comments, gives each issue and each
// comment's block an embedding, so the embeddings triggers write the clone's meaning vectors,
// deletes one issue's vector, since production holds a vector for only some of its embeddings, and
// copies at multiple 3: meaning_vectors holds three times the clone's rows, as the copy's record
// counts them, no replica of that issue holds a vector, and each vector is its own embedding's,
// the halfvec's rounding apart.
func TestEachReplicaHoldsItsMeaningVectors(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	writeSmallCopySource(t, database, "MVC", 3)
	if _, err := database.Pool.Exec(ctx, `
		insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, model, embedding, project_key, embedded_at)
		select 'issue', i.key, 'text', 'h', 'h', 'm', $1::vector, i.project_key, now() from issues i where i.project_key = 'MVC'
		union all
		select 'comment_block', 'comment/' || c.id || '#b1', 'text', 'h', 'h', 'm', $1::vector, 'MVC', now()
		from comments c join issues i on i.key = c.issue_key where i.project_key = 'MVC'
		on conflict (kind, id) do update set embedded_hash = embeddings.content_hash, model = 'm', embedding = excluded.embedding, embedded_at = now()`,
		copyTestVector(1)); err != nil {
		t.Fatalf("embed the source: %v", err)
	}
	unvectored := func() (n int64) {
		t.Helper()
		if err := database.Pool.QueryRow(ctx, `select count(*) from embeddings e where e.kind = 'issue'
			and not exists (select from meaning_vectors m where m.kind = e.kind and m.id = e.id)`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if _, err := database.Pool.Exec(ctx, `delete from meaning_vectors
		where kind = 'issue' and id = (select min(id) from meaning_vectors where kind = 'issue')`); err != nil {
		t.Fatalf("delete an issue's meaning vector: %v", err)
	}
	clone := countTable(t, ctx, database.Pool, "meaning_vectors")
	if clone == 0 || unvectored() != 1 {
		t.Fatalf("the source holds %d meaning vectors and %d issue embeddings without one, want some and 1, so the test reads nothing", clone, unvectored())
	}
	rec, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), copyOptions{
		Multiple: 3, PrivateProjects: []string{}, SkipMigrate: true, RecoveryPoint: time.Now().UTC(),
	})
	if err != nil {
		t.Fatalf("copyDatabase: %v", err)
	}
	copied := countTable(t, ctx, database.Pool, "meaning_vectors")
	if copied != 3*clone {
		t.Errorf("meaning_vectors holds %d rows after the copy, want 3 times the clone's %d", copied, clone)
	}
	if i := slices.IndexFunc(rec.Kinds, func(k copyKindCount) bool { return k.Kind == copyKindMeaningVectors }); i < 0 ||
		rec.Kinds[i].Clone != clone || rec.Kinds[i].Copy != copied {
		t.Errorf("the copy's record counts the kinds %+v, want meaning_vectors at clone %d and copy %d", rec.Kinds, clone, copied)
	}
	if n := unvectored(); n != 3 {
		t.Errorf("%d issue embeddings have no meaning vector after the copy, want the issue's and its 2 replicas'", n)
	}
	var stray int64
	var far float64
	if err := database.Pool.QueryRow(ctx, `select count(*) filter (where e.id is null), coalesce(max(m.embedding <=> e.embedding::halfvec), 0)
		from meaning_vectors m left join embeddings e on e.kind = m.kind and e.id = m.id`).Scan(&stray, &far); err != nil {
		t.Fatal(err)
	}
	if stray != 0 || far > 1e-4 {
		t.Errorf("%d meaning vectors name no embedding, and the farthest stands %g from its embedding's, want none and at most 1e-4", stray, far)
	}
}
