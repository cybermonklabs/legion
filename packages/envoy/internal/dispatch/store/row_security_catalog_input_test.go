package store

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
)

func TestRowSecurityCatalogChecksKeepRetainedSourceDiagnostics(t *testing.T) {
	tx, _ := readerFixture(t)
	readerExec(t, tx, `create table public.comment_list_marks (issue_key text, artifact_id uuid, comment_id uuid)`)
	for _, column := range RowSecurityColumns(RowSecurityClasses, "comment_list_marks") {
		readerExec(t, tx, "alter table public.comment_list_marks add column "+pgx.Identifier{column.Name}.Sanitize()+" "+column.Type)
	}
	readerExec(t, tx, `create table public.comment_list_mark_sources (like public.comment_list_marks);
		update public.search_records set filter_project_keys = '{}';
		insert into public.issues (key, project_key, number, title, created_by, rank)
		values ('PUB-1', 'PUB', 1, 'catalog check', '{"kind":"user","id":"owner"}', 'a');
		insert into public.comment_list_marks
			(issue_key, comment_id, project_key, target_project_keys, target_owner_required, target_parties)
		values ('PUB-1', 'b1000000-0000-4000-8000-000000000001', 'PUB', '{}', false, '{}')`)
	var retained rowSecurityCatalogInput
	for _, name := range []string{"comment_list_marks", "issues", "search_records"} {
		input, err := rowSecurityCatalogInputFor(RowSecurityClasses, name)
		if err != nil {
			t.Fatal(err)
		}
		readerExec(t, tx, "alter table public."+pgx.Identifier{name}.Sanitize()+" add constraint "+pgx.Identifier{input.CheckName}.Sanitize()+" check ("+input.CheckSource+")")
		if name == "comment_list_marks" {
			retained = input
		}
	}
	for _, test := range []struct {
		name, table, assignment string
	}{
		{"null home", "comment_list_marks", "project_key = null"},
		{"empty home", "comment_list_marks", "project_key = ''"},
		{"two homes", "comment_list_marks", "owner = 'person:reader'"},
		{"null targets", "comment_list_marks", "target_project_keys = null"},
		{"null target member", "comment_list_marks", "target_project_keys = array[null]::text[]"},
		{"null target guard", "comment_list_marks", "target_owner_required = null"},
		{"null target parties", "comment_list_marks", "target_parties = null"},
		{"ordinary empty home", "issues", "project_key = ''"},
		{"specialized null filters", "search_records", "filter_project_keys = null"},
		{"specialized empty maker", "search_records", "maker_key = ''"},
	} {
		t.Run(test.name, func(t *testing.T) {
			readerExec(t, tx, `savepoint malformed_key`)
			_, err := tx.Exec(t.Context(), "update public."+pgx.Identifier{test.table}.Sanitize()+" set "+test.assignment)
			if !ReadSQLState(err).Is(pgerrcode.CheckViolation) {
				t.Errorf("malformed protection returned %v, want SQLSTATE %s", err, pgerrcode.CheckViolation)
			}
			readerExec(t, tx, `rollback to savepoint malformed_key; release savepoint malformed_key`)
		})
	}
	query := "select ((" + retained.Metadata.Complete + ") is true)::text from public.comment_list_marks t"
	readerWantStrings(t, tx, query, []string{"false"})
	readerExec(t, tx, `insert into public.comment_list_mark_sources
		(issue_key, comment_id, project_key, target_project_keys, target_owner_required, target_parties)
		values ('PUB-1', 'b1000000-0000-4000-8000-000000000001', 'PUB', '{}', false, '{}')`)
	readerWantStrings(t, tx, query, []string{"true"})
}

func TestRowSecurityCatalogCaptureFillsRequireInstalledSourcesAndKeyedCoverage(t *testing.T) {
	classes := RowSecurityList{
		"comments":                  RowSecurityClasses["comments"],
		"comment_list_mark_sources": RowSecurityClasses["comment_list_mark_sources"],
	}
	capture := keyFill{
		table: "comment_list_mark_sources", over: "comments",
		progress: "comment_list_mark_sources", run: fillRetainedCommentSources,
	}
	fills, err := rowSecurityCatalogFills(classes, []keyFill{{table: "comments"}, capture})
	if err != nil {
		t.Fatal(err)
	}
	database := openEmptyTestStore(t)
	if _, err := database.Pool.Exec(t.Context(), `create table public.key_fills (table_name text primary key, done_at timestamptz);
		create table public.live_undelivered_marks_owed (message_id uuid);
		insert into public.key_fills values ('comments', now())`); err != nil {
		t.Fatal(err)
	}
	if err := checkRequiredKeyFills(t.Context(), database.Pool, fills); !errors.Is(err, ErrKeysNotHeld) {
		t.Fatalf("uncaptured retained sources returned %v, want ErrKeysNotHeld", err)
	}
	if _, err := database.Pool.Exec(t.Context(), `insert into public.key_fills values ('comment_list_mark_sources', now())`); err != nil {
		t.Fatal(err)
	}
	if err := checkRequiredKeyFills(t.Context(), database.Pool, fills); err != nil {
		t.Fatal(err)
	}
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	if err := checkRequiredKeyFills(canceled, database.Pool, fills); !errors.Is(err, ErrKeysNotHeld) || !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled fill read returned %v, want readiness and context cancellation identities", err)
	}
	for _, test := range []struct {
		name   string
		change func(RowSecurityList, *[]keyFill)
	}{
		{"missing keyed output", func(_ RowSecurityList, fills *[]keyFill) { *fills = (*fills)[1:] }},
		{"missing capture progress", func(_ RowSecurityList, fills *[]keyFill) { (*fills)[1].progress = "" }},
		{"missing capture work", func(_ RowSecurityList, fills *[]keyFill) { (*fills)[1].run = nil }},
		{"missing scan relation", func(_ RowSecurityList, fills *[]keyFill) { (*fills)[1].over = "absent" }},
		{"non-keyed scan relation", func(_ RowSecurityList, fills *[]keyFill) { (*fills)[1].over = "comment_list_mark_sources" }},
		{"inactive scan relation", func(classes RowSecurityList, _ *[]keyFill) {
			table := classes["comments"]
			table.Activated = false
			classes["comments"] = table
		}},
		{"uninstalled scan relation", func(classes RowSecurityList, _ *[]keyFill) {
			table := classes["comments"]
			table.Unkeyed = true
			classes["comments"] = table
		}},
		{"inactive capture relation", func(classes RowSecurityList, _ *[]keyFill) {
			table := classes["comment_list_mark_sources"]
			table.Activated = false
			classes["comment_list_mark_sources"] = table
		}},
		{"non-server capture relation", func(classes RowSecurityList, _ *[]keyFill) {
			table := classes["comment_list_mark_sources"]
			table.Class = RowSecurityNone
			classes["comment_list_mark_sources"] = table
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			changedClasses := RowSecurityList{
				"comments":                  classes["comments"],
				"comment_list_mark_sources": classes["comment_list_mark_sources"],
			}
			changedFills := []keyFill{{table: "comments"}, capture}
			test.change(changedClasses, &changedFills)
			if _, err := rowSecurityCatalogFills(changedClasses, changedFills); !errors.Is(err, ErrKeysNotHeld) {
				t.Fatalf("invalid capture inventory returned %v, want ErrKeysNotHeld", err)
			}
		})
	}
}
