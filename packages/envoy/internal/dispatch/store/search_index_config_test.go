package store

import (
	"context"
	"testing"
)

// The index builder must obtain its text configuration from the same SQL source
// that labels the stored counts, rather than silently retaining an old literal.
func TestBM25IndexBuildUsesStoredCountsConfiguration(t *testing.T) {
	t.Parallel()
	db := withoutSearchIndexes(t)
	ctx := context.Background()
	if _, err := db.Pool.Exec(ctx, `create or replace function search_items_bm25_config() returns regconfig
		language sql immutable parallel safe as $$ select 'pg_catalog.simple'::regconfig $$`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.buildSearchIndexes(ctx, []SearchIndex{searchIndexes[1]}); err != nil {
		t.Fatal(err)
	}
	var same, control, guard bool
	if err := db.Pool.QueryRow(ctx, `select o.option_value::regconfig = search_items_bm25_config(),
		o.option_value::regconfig = 'pg_catalog.english'::regconfig,
		search_items_bm25_index_matches('search_items_name_bm25_issue')
		from pg_class i cross join lateral pg_options_to_table(i.reloptions) o
		where i.oid = 'search_items_name_bm25_issue'::regclass and o.option_name = 'text_config'`).Scan(&same, &control, &guard); err != nil {
		t.Fatal(err)
	}
	if !same || control || !guard {
		t.Fatalf("index matches shared configuration=%v, wrong control=%v, scorer guard=%v", same, control, guard)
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
