package store

import (
	"context"
	"maps"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
)

// baseKeywordTriggers are the 18 triggers of the base that keep a keyword structure, by the
// migration that created each one.
var baseKeywordTriggers = []string{
	// 0057-0061: each table's BEFORE trigger that fills its search column (0087, 0088,
	// 20261105145242 and 20261121060636 rewrote their functions).
	"issues_search", "artifact_versions_search", "comments_search", "asks_search", "messages_search",
	// 20261101182454: a version's vector into document_search.
	"artifact_versions_document_search",
	// 20261105145243 (its function rewritten by 20261124034909): a version of an issue's primary
	// document writes the issue's search column.
	"artifact_versions_issues_search",
	// 20261101182522: the related-terms refresh's queue.
	"asks_search_term_queue", "comments_search_term_queue", "issues_search_term_queue",
	"messages_search_term_queue", "document_search_term_queue",
	// 20261201082432: search_items' queue.
	"artifacts_search_items_queue", "asks_search_items_queue", "comments_search_items_queue",
	"issues_search_items_queue", "messages_search_items_queue", "document_search_items_queue",
}

// keywordWrites are the forms of a function's source, lowercased, that compute a keyword vector
// or write a keyword structure: a call of to_tsvector or of one of its json, jsonb and array
// forms; a BEFORE trigger's assignment to its row's search or title_lexemes; an update that sets
// either column; and a write of document_search, of a table of the related-terms refresh
// (search_term_queue and its statistics) or of search_items or a table of its own.
var keywordWrites = []*regexp.Regexp{
	regexp.MustCompile(`\b\w*to_tsvector\s*\(`),
	regexp.MustCompile(`\bnew\.(search|title_lexemes)\s*:=`),
	regexp.MustCompile(`\bupdate\s+[\w."]+(\s+(as\s+)?\w+)?\s+set\b[^;]*\b(search|title_lexemes)\s*=`),
	regexp.MustCompile(`\b(insert\s+into|update|delete\s+from|truncate(\s+table)?|merge\s+into)\s+(only\s+)?(public\.)?(document_search|search_term|search_items)\w*\b`),
}

// keywordTriggers answers each trigger of the store's schema whose function keeps a keyword
// structure, with the table it is on. A function keeps one where its source has a form of
// keywordWrites, or calls a function that does, at any depth: search_vector computes a vector by
// to_tsvector, so issue_search_vector and title_lexemes, which call it, compute one too, and so
// does a trigger function that calls any of the three. Internal triggers, the ones a foreign key
// makes, are left out.
func keywordTriggers(t *testing.T, store *Store) map[string]string {
	t.Helper()
	ctx := context.Background()
	rows, err := store.Pool.Query(ctx, `
		select p.proname, p.prosrc from pg_proc p where p.pronamespace = current_schema()::regnamespace`)
	if err != nil {
		t.Fatalf("read the schema's functions: %v", err)
	}
	sources := map[string][]string{}
	for rows.Next() {
		var name, source string
		if err := rows.Scan(&name, &source); err != nil {
			t.Fatalf("read a function: %v", err)
		}
		sources[name] = append(sources[name], strings.ToLower(source))
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatalf("read the schema's functions: %v", err)
	}
	keeps := map[string]bool{}
	for name, bodies := range sources {
		for _, body := range bodies {
			if slices.ContainsFunc(keywordWrites, func(form *regexp.Regexp) bool { return form.MatchString(body) }) {
				keeps[name] = true
			}
		}
	}
	for grown := true; grown; {
		grown = false
		for name, bodies := range sources {
			if keeps[name] {
				continue
			}
			for called := range keeps {
				call := regexp.MustCompile(`\b` + regexp.QuoteMeta(called) + `\s*\(`)
				if slices.ContainsFunc(bodies, call.MatchString) {
					keeps[name], grown = true, true
					break
				}
			}
		}
	}

	rows, err = store.Pool.Query(ctx, `
		select t.tgname, c.relname, p.proname
		  from pg_trigger t
		  join pg_class c on c.oid = t.tgrelid
		  join pg_proc p on p.oid = t.tgfoid
		 where not t.tgisinternal and c.relnamespace = current_schema()::regnamespace`)
	if err != nil {
		t.Fatalf("read the schema's triggers: %v", err)
	}
	defer rows.Close()
	found := map[string]string{}
	for rows.Next() {
		var trigger, table, function string
		if err := rows.Scan(&trigger, &table, &function); err != nil {
			t.Fatalf("read a trigger: %v", err)
		}
		if keeps[function] {
			found[trigger] = table
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the schema's triggers: %v", err)
	}
	return found
}

// requireKeywordTriggers holds the triggers keywordTriggers finds to want, naming each one want
// has and the schema lacks, and each one the schema has and want lacks.
func requireKeywordTriggers(t *testing.T, found map[string]string, want []string) {
	t.Helper()
	for _, trigger := range want {
		if _, held := found[trigger]; !held {
			t.Errorf("the schema holds no keyword trigger %s", trigger)
		}
	}
	for _, trigger := range slices.Sorted(maps.Keys(found)) {
		if !slices.Contains(want, trigger) {
			t.Errorf("the schema holds keyword trigger %s on %s, which the base does not", trigger, found[trigger])
		}
	}
}

// The migrations leave exactly the base's 18 keyword triggers: the five BEFORE triggers that fill
// the per-table search columns and issues.title_lexemes, the two on artifact_versions that write
// document_search and an issue's vector, the five that fill search_term_queue and the six that
// fill search_items_queue. This head is the expand step of the store README's rule ("A migration
// must leave the release before it able to read and write the schema"): it moves the keyword
// readers onto search_items and keeps every trigger and every structure a trigger keeps, written
// as today, for the release before to read during a roll and after a rollback, so it drops and
// adds no keyword trigger. A later contract release can remove them and this test once the
// release before no longer needs them.
//
// A trigger belongs to the set by what its function does, read from its source in pg_proc
// (keywordTriggers), not by its name: one whose function, or a function it calls, computes a
// keyword vector or writes a search column, title_lexemes, document_search, search_term_queue,
// search_items_queue or search_items.
//
// Control, run on the test's own database after the check: a trigger dropped, and a trigger
// added whose function writes search_items_queue only through a function it calls, each change
// the set keywordTriggers finds.
func TestTheKeywordTriggersAreTheBases(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, latestVersion)
	found := keywordTriggers(t, store)
	for _, trigger := range slices.Sorted(maps.Keys(found)) {
		t.Logf("keyword trigger %s on %s", trigger, found[trigger])
	}
	requireKeywordTriggers(t, found, baseKeywordTriggers)

	if _, err := store.Pool.Exec(ctx, `
		drop trigger messages_search on messages;
		create function control_search_items_owed(p_key text) returns void language sql as $$
		  insert into search_items_queue (kind, item_id) values ('issue', p_key)
		$$;
		create function control_issues_owed() returns trigger language plpgsql as $$
		begin
		  perform control_search_items_owed(new.key);
		  return null;
		end $$;
		create trigger control_issues_owed after update of status on issues
		  for each row execute function control_issues_owed();`); err != nil {
		t.Fatalf("drop a keyword trigger and add one: %v", err)
	}
	changed := keywordTriggers(t, store)
	if _, held := changed["messages_search"]; held {
		t.Errorf("after messages_search is dropped keywordTriggers still finds it")
	}
	if table := changed["control_issues_owed"]; table != "issues" {
		t.Errorf("keywordTriggers does not find control_issues_owed on issues, whose function writes search_items_queue through the one it calls")
	}
	if len(changed) != len(baseKeywordTriggers) {
		t.Errorf("after one trigger dropped and one added keywordTriggers finds %d, want %d: %v",
			len(changed), len(baseKeywordTriggers), slices.Sorted(maps.Keys(changed)))
	}
}

// TestEveryEventTypeIsSortedForTheSearchTable holds the search table's worker to every event type
// there is: each member of contracts.DispatchEventTypes, the DispatchEvent union of
// packages/contracts, either names the items of search_items it changes (searchItemsEventRules) or
// changes none, with its reason (searchItemsUnchangingTypes), and is in exactly one of the two;
// neither names a type the union lacks, and every reason says something. So a type added to the
// union fails here until someone decides what it changes of the table, and the worker never meets
// an event whose change it would pass over unread.
//
// Negative control: with comment.edited taken out of searchItemsEventRules the type is in neither
// list, and with project.access_changed added to it the type is in both; each seen failing so.
func TestEveryEventTypeIsSortedForTheSearchTable(t *testing.T) {
	t.Parallel()
	members := make(map[string]bool, len(contracts.DispatchEventTypes))
	var neither, both []string
	for _, typ := range contracts.DispatchEventTypes {
		members[typ] = true
		_, changes := searchItemsEventRules[typ]
		_, unchanging := searchItemsUnchangingTypes[typ]
		switch {
		case changes && unchanging:
			both = append(both, typ)
		case !changes && !unchanging:
			neither = append(neither, typ)
		}
	}
	var strays []string
	for _, typ := range slices.Sorted(maps.Keys(searchItemsEventRules)) {
		if !members[typ] {
			strays = append(strays, typ)
		}
	}
	var unreasoned []string
	for _, typ := range slices.Sorted(maps.Keys(searchItemsUnchangingTypes)) {
		if !members[typ] {
			strays = append(strays, typ)
		}
		if strings.TrimSpace(searchItemsUnchangingTypes[typ]) == "" {
			unreasoned = append(unreasoned, typ)
		}
	}
	for typ, rule := range searchItemsEventRules {
		if rule.id == nil || !slices.Contains([]string{"issue", "document", "comment", "ask", "message"}, rule.kind) {
			t.Errorf("the rule of %s names kind %q and an id reader %v, want one of search_items' five kinds and a reader", typ, rule.kind, rule.id != nil)
		}
	}
	if len(neither) > 0 {
		t.Errorf("%d of the %d event types are in neither searchItemsEventRules nor searchItemsUnchangingTypes: %s",
			len(neither), len(contracts.DispatchEventTypes), strings.Join(neither, ", "))
	}
	if len(both) > 0 {
		t.Errorf("%d event types are in both searchItemsEventRules and searchItemsUnchangingTypes: %s",
			len(both), strings.Join(both, ", "))
	}
	if len(strays) > 0 {
		t.Errorf("the lists name %d types that are no member of contracts.DispatchEventTypes: %s",
			len(strays), strings.Join(strays, ", "))
	}
	if len(unreasoned) > 0 {
		t.Errorf("%d types change no item with no reason given: %s", len(unreasoned), strings.Join(unreasoned, ", "))
	}
	if !slices.Equal(searchItemsEventTypes, slices.Sorted(maps.Keys(searchItemsEventRules))) {
		t.Errorf("searchItemsEventTypes %v is not the sorted types of searchItemsEventRules", searchItemsEventTypes)
	}
}

// searchItemsStatistics reads the three tables of the search table's term statistics, each row
// as text by its key.
func searchItemsStatistics(t *testing.T, store *Store) [3]map[string]string {
	t.Helper()
	var tables [3]map[string]string
	for at, query := range []string{
		`select project_key || ' ' || lexeme, ndoc::text from search_items_terms`,
		`select project_key, items || ' ' || lexemes from search_items_term_totals`,
		`select kind || ' ' || id, project_key || ' ' || lexemes::text from search_items_counted`,
	} {
		rows, err := store.Pool.Query(context.Background(), query)
		if err != nil {
			t.Fatalf("read the statistics: %v", err)
		}
		tables[at] = map[string]string{}
		for rows.Next() {
			var key, value string
			if err := rows.Scan(&key, &value); err != nil {
				t.Fatalf("read the statistics: %v", err)
			}
			tables[at][key] = value
		}
		rows.Close()
	}
	return tables
}

// requireSearchItemsStatisticsRebuilt holds the statistics to what RebuildSearchItemsTerms makes
// of search_items for project SRCH, table by table.
func requireSearchItemsStatisticsRebuilt(t *testing.T, store *Store, when string) {
	t.Helper()
	held := searchItemsStatistics(t, store)
	if err := store.RebuildSearchItemsTerms(context.Background(), "SRCH"); err != nil {
		t.Fatalf("rebuild project SRCH's statistics: %v", err)
	}
	rebuilt := searchItemsStatistics(t, store)
	for at, table := range []string{"search_items_terms", "search_items_term_totals", "search_items_counted"} {
		if !maps.Equal(held[at], rebuilt[at]) {
			t.Errorf("%s, %s holds %d rows that differ from its rebuild's %d: %v, rebuilt %v",
				when, table, len(held[at]), len(rebuilt[at]), held[at], rebuilt[at])
		}
	}
	if len(rebuilt[0]) == 0 {
		t.Fatalf("%s, the rebuild counted no lexeme, so the comparison proves nothing", when)
	}
}

// The fill keeps the term statistics right by moving them through the counted rows as the
// worker's batches do (countSearchItems): a fill of a project whose statistics were built
// before it ran (here on an empty table, a totals row of nothing) leaves them equal to their
// rebuild with no rebuild between, the comment whose node is reserved for its author counted
// nowhere; and a fill of a project with no totals row writes no lexeme and leaves the project
// to its first build (RebuildUnbuiltSearchItemsTerms), after which they equal it too.
//
// Negative control: a fill batch that moves no statistics (its countSearchItems call taken out)
// leaves the built project at a totals row of nothing; seen failing so.
func TestTheSearchTableFillMovesTheTermStatisticsAsTheWorkerDoes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, built := range []bool{true, false} {
		t.Run(map[bool]string{true: "built before the fill", false: "with no totals row"}[built], func(t *testing.T) {
			t.Parallel()
			store := openMigratedTestStore(t, latestVersion)
			f := seedSearchItems(t, store)
			seedSearchItemsExec(t, store, "the author-only node of a comment", `
				insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
				values ('comment', $1, 'comment', 'author', 'live', now(), $2, 0)`, f.issueComment, searchItemsAlice)
			restartSearchItemsFill(t, store)
			if built {
				if err := store.RebuildSearchItemsTerms(ctx, "SRCH"); err != nil {
					t.Fatalf("build the empty table's statistics: %v", err)
				}
			}
			if _, err := store.FillSearchItems(ctx); err != nil {
				t.Fatalf("fill the table: %v", err)
			}
			requireSearchItems(t, storedSearchItems(t, store), expectedSearchItems(t, store))
			if !built {
				if terms := searchItemsStatistics(t, store); len(terms[0]) != 0 || len(terms[1]) != 0 {
					t.Fatalf("the fill of an unbuilt project wrote %d lexemes and %d totals rows, want none", len(terms[0]), len(terms[1]))
				}
				if n, err := store.RebuildUnbuiltSearchItemsTerms(ctx); err != nil || n != 1 {
					t.Fatalf("the build of the unbuilt projects built %d: %v; want project SRCH", n, err)
				}
			}
			if counted := searchItemsStatistics(t, store)[2]["comment "+f.issueComment]; counted != "" {
				t.Errorf("the statistics count the comment reserved for its author: %s", counted)
			}
			requireSearchItemsStatisticsRebuilt(t, store, "after the fill")
		})
	}
}
