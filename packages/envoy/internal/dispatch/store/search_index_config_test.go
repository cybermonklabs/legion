package store

import (
	"context"
	"slices"
	"testing"
)

// The index builder must obtain its text configuration from search_items_bm25_config(), the one
// SQL source of it, rather than silently retaining an old literal.
func TestBM25IndexBuildUsesTheSharedConfiguration(t *testing.T) {
	t.Parallel()
	db := withoutSearchIndexes(t)
	ctx := context.Background()
	if _, err := db.Pool.Exec(ctx, `create or replace function search_items_bm25_config() returns regconfig
		language sql immutable parallel safe as $$ select 'pg_catalog.simple'::regconfig $$`); err != nil {
		t.Fatal(err)
	}
	at := slices.IndexFunc(searchIndexes, func(index SearchIndex) bool { return index.Name == "search_items_name_bm25_issue" })
	if at < 0 {
		t.Fatal("searchIndexes holds no search_items_name_bm25_issue")
	}
	if _, err := db.buildSearchIndexes(ctx, []SearchIndex{searchIndexes[at]}); err != nil {
		t.Fatal(err)
	}
	var same, control bool
	if err := db.Pool.QueryRow(ctx, `select o.option_value::regconfig = search_items_bm25_config(),
		o.option_value::regconfig = 'pg_catalog.english'::regconfig
		from pg_class i cross join lateral pg_options_to_table(i.reloptions) o
		where i.oid = 'search_items_name_bm25_issue'::regclass and o.option_name = 'text_config'`).Scan(&same, &control); err != nil {
		t.Fatal(err)
	}
	if !same || control {
		t.Fatalf("index matches shared configuration=%v, wrong control=%v", same, control)
	}
	t.Logf("control: with the configuration function naming pg_catalog.simple, the index did not take the migration's pg_catalog.english")
	if _, err := db.Pool.Exec(ctx, `create or replace function search_items_bm25_config() returns regconfig
		language plpgsql immutable as $$ begin raise exception 'configuration unavailable'; end $$`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.BuildSearchIndexes(ctx); err == nil {
		t.Fatal("index build accepted a failed configuration read")
	}
	t.Logf("control: index builder rejected an unavailable configuration")
}
