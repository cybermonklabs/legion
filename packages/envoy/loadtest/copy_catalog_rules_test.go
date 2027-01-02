package main

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"os/exec"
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

// TestTheSeedsRulesAreCheckedOnlyOnTheServersNewestSchema gives the campaign's check a seed database. An
// empty one has no table without a rule, and one that an earlier build migrated lacks the newest tables,
// so either would pass while the paid restore still brings a table that no rule covers. On the newest schema
// a table of copyNewTables passes, and one that no rule names is refused.
func TestTheSeedsRulesAreCheckedOnlyOnTheServersNewestSchema(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := t.Context()
	var newest int64
	if err := database.Pool.QueryRow(ctx, `select max(version) from schema_migrations`).Scan(&newest); err != nil {
		t.Fatal(err)
	}
	repository := func(versions ...int64) string {
		repo := t.TempDir()
		if err := os.MkdirAll(filepath.Join(repo, campaignMigrations), 0o755); err != nil {
			t.Fatal(err)
		}
		for _, version := range versions {
			for _, way := range []string{"up", "down"} {
				if err := os.WriteFile(filepath.Join(repo, campaignMigrations, fmt.Sprintf("%d_example.%s.sql", version, way)), []byte("select 1;\n"), 0o644); err != nil {
					t.Fatal(err)
				}
			}
		}
		for _, args := range [][]string{{"init", "-q"}, {"add", "."}, {"commit", "-q", "--allow-empty", "-m", "migrations"}} {
			cmd := exec.Command("git", append([]string{"-c", "user.name=loadgen test", "-c", "user.email=loadgen@example.com", "-c", "init.defaultBranch=main"}, args...)...)
			cmd.Dir = repo
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("git %v: %v: %s", args, err, out)
			}
		}
		return repo
	}
	check := func(repo string) ([]string, error) {
		dsn := filepath.Join(t.TempDir(), "seed.dsn")
		if err := os.WriteFile(dsn, []byte(database.Pool.Config().ConnString()+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		return podCampaignTools{}.UnruledTables(ctx, dsn, repo, "HEAD")
	}
	if unruled, err := check(repository(newest-1, newest)); err != nil || len(unruled) != 0 {
		t.Errorf("the seed with the server's newest migration %d gave %v and %v, want every table ruled", newest, unruled, err)
	}
	openWordChanges(t, database)
	if unruled, err := check(repository(newest)); err != nil || len(unruled) != 0 {
		t.Errorf("the seed with the table search_word_changes gave %v and %v, want every table ruled", unruled, err)
	}
	if _, err := database.Pool.Exec(ctx, `create table seed_unruled_widgets (id bigint primary key)`); err != nil {
		t.Fatal(err)
	}
	if unruled, err := check(repository(newest)); err != nil || len(unruled) != 1 || !strings.Contains(unruled[0], "seed_unruled_widgets") {
		t.Errorf("the seed with a table of no rule gave %v and %v, want that table alone", unruled, err)
	}
	if _, err := check(repository(newest, newest+1)); err == nil || !strings.Contains(err.Error(), fmt.Sprint(newest+1)) {
		t.Errorf("the seed without the server's newest migration %d ended with %v, want its refusal by name", newest+1, err)
	}
	if _, err := check(repository()); err == nil || !strings.Contains(err.Error(), campaignMigrations) {
		t.Errorf("a commit with no migration ended with %v, want its refusal", err)
	}
	if _, err := database.Pool.Exec(ctx, `drop schema public cascade; create schema public`); err != nil {
		t.Fatal(err)
	}
	if _, err := check(repository(newest)); err == nil || !strings.Contains(err.Error(), fmt.Sprint(newest)) {
		t.Errorf("an empty seed ended with %v, want its refusal by the missing migration %d", err, newest)
	}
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

// TestCopyRuleInventoryHoldsAnOrderBoundaryToItsType gives the inventory the column that a rule names
// as an order boundary (EventBoundaryCols) in each type a server could hold it. The multiply maps a
// bigint alone. A schema without the column fails only where it is the newest, since an earlier
// server has none.
func TestCopyRuleInventoryHoldsAnOrderBoundaryToItsType(t *testing.T) {
	t.Parallel()
	const table, column = "workflow_run_launches", "team_lifecycle_event_id"
	for _, c := range []struct {
		name, dataType, udt string
		newest              bool
		want                string
	}{
		{"a bigint", "bigint", "int8", true, ""},
		{"an integer", "integer", "int4", false, `EventBoundaryCols column "team_lifecycle_event_id" is integer`},
		{"a text", "text", "text", false, `EventBoundaryCols column "team_lifecycle_event_id" is text`},
		{"no column, on an earlier server", "", "", false, ""},
		{"no column, on the newest", "", "", true, `EventBoundaryCols names unknown column "team_lifecycle_event_id"`},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			columns := []schemaColumn{{Table: table, Name: "issue_key", DataType: "text", UDTName: "text"}}
			if c.dataType != "" {
				columns = append(columns, schemaColumn{Table: table, Name: column, DataType: c.dataType, UDTName: c.udt})
			}
			failures := slices.DeleteFunc(copyRuleInventoryFailures([]string{table}, map[string][]schemaColumn{table: columns}, nil, c.newest),
				func(failure string) bool { return !strings.Contains(failure, column) })
			if c.want == "" && len(failures) == 0 {
				return
			}
			if c.want == "" || len(failures) != 1 || !strings.Contains(failures[0], c.want) {
				t.Errorf("the inventory's failures of the boundary are %q, want one that says %q, or none where that is empty", failures, c.want)
			}
		})
	}
}

// TestARecordedCatalogNamesEachNumberThatCanBeAnEvent reads a server's recorded catalog, as the
// server step does. It names each bigint column that can be an event's id, and none that its table
// numbers itself or that a key of another table explains.
func TestARecordedCatalogNamesEachNumberThatCanBeAnEvent(t *testing.T) {
	t.Parallel()
	var catalog serverCatalog
	if err := json.Unmarshal([]byte(`{"tables": {"issues": {}}, "columns": {
		"issues.a_count": {"type": "integer"}, "issues.an_event": {"type": "bigint"}, "issues.some_events": {"type": "bigint[]"},
		"issues.next_event": {"type": "bigint", "default": "nextval('events_id_seq'::regclass)"}, "issues.source_event": {"type": "bigint"},
		"issues.own_identity": {"type": "bigint", "identity": "a"}, "issues.own_serial": {"type": "bigint", "default": "nextval('issues_own_serial_seq'::regclass)"},
		"issues.numbered_id": {"type": "bigint"}}, "constraints": {
		"issues.numbered": {"definition": "FOREIGN KEY (a_count, numbered_id) REFERENCES numbered(a_count, id)"},
		"issues.source": {"definition": "FOREIGN KEY (source_event) REFERENCES events(id)"}}}`), &catalog); err != nil {
		t.Fatal(err)
	}
	var named []string
	for _, failure := range catalog.ruleFailures(false) {
		if _, rest, found := strings.Cut(failure, `int8 column "`); found {
			name, _, _ := strings.Cut(rest, `"`)
			named = append(named, name)
		}
	}
	if want := []string{"an_event", "next_event", "some_events", "source_event"}; !slices.Equal(named, want) {
		t.Errorf("the recorded catalog names the numbers %v, want %v", named, want)
	}
}
