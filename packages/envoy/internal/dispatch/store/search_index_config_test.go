package store

import (
	"context"
	"slices"
	"testing"
)

func TestABuiltSearchIndexIsKnownWhateverItsCompactionOption(t *testing.T) {
	t.Parallel()
	store := openTestStore(t)
	ctx := context.Background()
	const (
		name     = "search_items_bm25_message"
		english  = `text_config = 'pg_catalog.english'`
		messages = `kind = 'message'`
		asks     = `kind = 'ask'`
	)
	for _, row := range []struct {
		name, options, where, set string
		known                     bool
	}{
		{name: "not set", options: english, where: messages, known: true},
		{name: "manual after text_config", options: english + `, compaction = 'manual'`, where: messages, known: true},
		{name: "inline after text_config", options: english + `, compaction = 'inline'`, where: messages, known: true},
		{name: "manual before text_config", options: `compaction = 'manual', ` + english, where: messages, known: true},
		{name: "inline before text_config", options: `compaction = 'inline', ` + english, where: messages, known: true},
		{name: "manual set on the built index", options: english, where: messages, set: `compaction = 'manual'`, known: true},
		{name: "a value that PostgreSQL quotes", options: english + `, compaction = 'MANUAL'`, where: messages, known: true},
		{name: "manual beside text_config=english", options: `text_config = 'english', compaction = 'manual'`, where: messages, known: true},

		{name: "another option", options: english + `, k1 = 1.5`, where: messages},
		{name: "another option after manual", options: english + `, compaction = 'manual', k1 = 1.5`, where: messages},
		{name: "another option before manual", options: `k1 = 1.5, ` + english + `, compaction = 'manual'`, where: messages},
		{name: "another option between manual and text_config", options: `compaction = 'manual', k1 = 1.5, ` + english, where: messages},
		{name: "compaction_schedule", options: english + `, compaction_schedule = '0 * * * *'`, where: messages},
		{name: "another configuration with manual", options: `text_config = 'pg_catalog.simple', compaction = 'manual'`, where: messages},
		{name: "another predicate", options: english, where: asks},
		{name: "another predicate with manual", options: english + `, compaction = 'manual'`, where: asks},
		{name: "a predicate that holds the option's text", options: english, where: `kind = 'compaction=x, message'`},
	} {
		t.Run(row.name, func(t *testing.T) {
			seedSearchItemsExec(t, store, "the drop of the index", `drop index `+name)
			seedSearchItemsExec(t, store, "the index", `create index `+name+` on search_items using bm25 (text) with (`+row.options+`) where (`+row.where+`)`)
			if row.set != "" {
				seedSearchItemsExec(t, store, "the option", `alter index `+name+` set (`+row.set+`)`)
			}
			read := func() (options []string, definition string) {
				t.Helper()
				if err := store.Pool.QueryRow(ctx, `select c.reloptions, pg_get_indexdef(c.oid) from pg_class c where c.oid = $1::text::regclass`, name).Scan(&options, &definition); err != nil {
					t.Fatal(err)
				}
				return options, definition
			}
			options, definition := read()
			oid := searchIndexesOnTable(t, store)[name]
			requireSearchIndexesReady(t, store, row.known, definition)
			built, err := store.BuildSearchIndexes(ctx)
			if err != nil {
				t.Fatalf("the build over %s: %v", definition, err)
			}
			var want []SearchIndexBuildResult
			if !row.known {
				want = []SearchIndexBuildResult{{Name: name, Outcome: SearchIndexBuilt}}
				options = []string{"text_config=pg_catalog.english"}
			}
			if !slices.Equal(built, want) || (searchIndexesOnTable(t, store)[name] == oid) != row.known {
				t.Fatalf("the build over %s returned %+v; want %+v", definition, built, want)
			}
			if after, now := read(); !slices.Equal(after, options) {
				t.Errorf("after the build over %s the index is %s; want the options %q", definition, now, options)
			}
			requireSearchIndexesReady(t, store, true, "after the build over "+definition)
		})
	}
}

func TestBM25IndexBuildUsesTheSharedConfiguration(t *testing.T) {
	t.Parallel()
	db := withoutSearchIndexes(t)
	ctx := context.Background()
	if _, err := db.Pool.Exec(ctx, `create or replace function search_items_bm25_config() returns regconfig
		language sql immutable parallel safe as $$ select 'pg_catalog.simple'::regconfig $$`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.buildSearchIndexes(ctx, []SearchIndex{searchIndexNamed(t, "search_items_name_bm25_issue")}); err != nil {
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
