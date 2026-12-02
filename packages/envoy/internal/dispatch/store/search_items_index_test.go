package store

import (
	"context"
	"maps"
	"regexp"
	"slices"
	"strings"
	"testing"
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
// adds no keyword trigger. The contract step, INFRA-7283's pull request a release later, drops
// them, and this test with them.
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
