package main

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestCopyRulesCoverTheTargetCatalog holds the copy's refusals of the target server's schema to
// refusals.txt beside its catalog: it fails when a rule arrives for a finding the file still names,
// and when a table or column the file does not name has no rule.
func TestCopyRulesCoverTheTargetCatalog(t *testing.T) {
	t.Parallel()
	catalogs, err := filepath.Glob(filepath.Join("testdata", "fillcompat", "*", "catalog.json"))
	if err != nil || len(catalogs) == 0 {
		t.Fatalf("find target catalogs: %v, %v", catalogs, err)
	}
	for _, file := range catalogs {
		t.Run(filepath.Base(filepath.Dir(file)), func(t *testing.T) {
			t.Parallel()
			catalog, err := readServerCatalog(file, filepath.Base(filepath.Dir(file)))
			if err != nil {
				t.Fatal(err)
			}
			failures := catalog.ruleFailures(false)
			raw, err := os.ReadFile(filepath.Join(filepath.Dir(file), "refusals.txt"))
			if err != nil {
				t.Fatal(err)
			}
			want := strings.FieldsFunc(string(raw), func(r rune) bool { return r == '\n' })
			if !slices.Equal(failures, want) {
				t.Fatalf("server %s copy rule refusals changed:\ngot (%d):\n%s\nwant (%d):\n%s", catalog.ServerCommit,
					len(failures), strings.Join(failures, "\n"), len(want), strings.Join(want, "\n"))
			}
		})
	}
}

func TestCopyRulesCoverTheCurrentCatalog(t *testing.T) {
	t.Parallel()
	requireCopyRulesFitTheSchema(t, storetest.Open(t), false)
}

// TestTheLiveInventoryNamesEachKindOfColumnThatCanHoldWordsOrAnEvent adds columns to a table that
// each replica repeats, comments, and to one kept once, merge_bot_stagings. The inventory names each
// that can hold words, whatever its type is called, and each number that can be an event's id. It
// names no other number, no time, flag or enum, and no number that a key of another table explains.
func TestTheLiveInventoryNamesEachKindOfColumnThatCanHoldWordsOrAnEvent(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := t.Context()
	if _, err := database.Pool.Exec(ctx, `create domain words as text; create domain near_words as words;
		create type word_pair as (first text, second text); create type mood as enum ('calm', 'cross'); create domain near_mood as mood;
		create table numbered (id bigint primary key);
		alter table comments add column a_domain words, add column a_nested_domain near_words, add column some_domains words[], add column a_pair word_pair,
			add column a_name name, add column a_query tsquery, add column an_event bigint, add column some_events bigint[], add column own_serial bigserial,
			add column numbered_id bigint references numbered (id), add column a_count integer, add column a_time timestamptz, add column a_flag boolean,
			add column a_mood mood, add column some_moods mood[], add column a_near_mood near_mood;
		alter table merge_bot_stagings add column some_bytes bytea, add column a_vector tsvector, add column a_char char(4), add column some_notes jsonb[],
			add column a_nested_domain near_words, add column a_run bigint, add column a_group uuid, add column a_mood mood`); err != nil {
		t.Fatal(err)
	}
	failures, err := copyCatalogRuleFailures(ctx, database.Pool, false)
	if err != nil {
		t.Fatal(err)
	}
	named := map[string]bool{}
	for _, failure := range failures {
		if parts := strings.Split(failure, `"`); len(parts) > 3 {
			named[parts[1]+"."+parts[3]] = true
		}
	}
	want := []string{
		"comments.a_domain", "comments.a_name", "comments.a_nested_domain", "comments.a_pair", "comments.a_query", "comments.an_event", "comments.some_domains",
		"comments.some_events", "merge_bot_stagings.a_char", "merge_bot_stagings.a_nested_domain", "merge_bot_stagings.a_vector", "merge_bot_stagings.some_bytes",
		"merge_bot_stagings.some_notes",
	}
	if got := slices.Sorted(maps.Keys(named)); !slices.Equal(got, want) {
		t.Errorf("the inventory names the added columns %v, want %v:\n%s", got, want, strings.Join(failures, "\n"))
	}
}

func TestCopyRuleInventoryNamesUnclassifiedColumns(t *testing.T) {
	t.Parallel()
	columns := []schemaColumn{
		{Table: "issues", Name: "unclassified_prose", DataType: "text", UDTName: "text"},
		{Table: "issues", Name: "unclassified_id", DataType: "uuid", UDTName: "uuid"},
		{Table: "issues", Name: "unclassified_key", DataType: "integer", UDTName: "int4"},
		{Table: "issues", Name: "unclassified_vector", DataType: "halfvec(1024)", UDTName: "halfvec"},
	}
	failures := copyRuleInventoryFailures([]string{"issues", "unclassified_table"}, map[string][]schemaColumn{"issues": columns}, nil, false)
	for _, want := range []string{"unclassified_prose", "unclassified_id", "unclassified_key", "unclassified_vector", `table "unclassified_table" has no copy rule`} {
		if !strings.Contains(strings.Join(failures, "\n"), want) {
			t.Errorf("inventory failures %v do not name %s", failures, want)
		}
	}
}
