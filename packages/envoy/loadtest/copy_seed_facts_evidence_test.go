package main

import (
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestTheSeedsTwoFactsChangeTheTitlesKeysAlone compares the private keys of every kept table, by
// ownership and by the table's own rule, with the seed's fill mark and session owner and without
// them.
func TestTheSeedsTwoFactsChangeTheTitlesKeysAlone(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := t.Context()
	seedCopyRecursiveOwnership(t, ctx, database)
	read := func(query string, args ...any) []string {
		t.Helper()
		rows, err := database.Pool.Query(ctx, query, args...)
		if err != nil {
			t.Fatalf("%s: %v", query, err)
		}
		texts, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatalf("%s: %v", query, err)
		}
		slices.Sort(texts)
		return texts
	}
	schema, err := readCopyIDSchema(ctx, database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	present := read("select c.relname::text from pg_class c where c.relnamespace = 'public'::regnamespace and c.relkind in ('r', 'p') and not c.relispartition")
	keys := func() map[string][]string {
		sets := map[string][]string{}
		for _, table := range present {
			rule, ok := copyRules[table]
			if !ok || rule.Table != copyRuleReplicate && rule.Table != copyRuleGlobal {
				continue
			}
			from := "select to_jsonb(t)::text from " + quoteIdent(table) + " t where ($1::text[] is null or true) and "
			sets[table+" by ownership"] = read(from+schema.private(table, "t", 0, nil), []string{"RPRIV"})
			if where, err := scrubWhereClause(rule); err == nil {
				sets[table+" by its own rule"] = read(from+where, []string{"RPRIV"})
			}
		}
		return sets
	}
	with := keys()
	for _, stmt := range []string{`delete from session_owners where session_id = 'gullsession'`, `delete from session_projects_filled`} {
		if tag, err := database.Pool.Exec(ctx, stmt); err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("%s: %v, %v", stmt, tag, err)
		}
	}
	without := keys()
	t.Logf("%d key sets compared", len(with))
	var differ []string
	for name, rows := range with {
		if !slices.Equal(rows, without[name]) {
			differ = append(differ, name)
			t.Logf("%s: with the facts %q, without them %q", name, rows, without[name])
		}
	}
	slices.Sort(differ)
	if want := []string{"session_titles by its own rule", "session_titles by ownership"}; !slices.Equal(differ, want) {
		t.Errorf("the facts change the private keys of %q, want %q", differ, want)
	}
}
