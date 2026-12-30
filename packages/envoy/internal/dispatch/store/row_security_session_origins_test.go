package store

import (
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
)

func TestARowHasTheSessionsOfItsConversationAndNotOfItsIssue(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	classes := RowSecurityList{
		"origin_files": {Class: RowSecurityOwned, Owner: "'session:' || t.session_id", SessionOrigins: []RowSecuritySessionOrigin{
			{Session: "t.session_id", WrittenAt: "t.made_at", Kind: RowSecuritySessionConversation},
			{Session: "t.writer", WrittenAt: "null", When: "t.writer is not null", Kind: RowSecuritySessionWriter},
		}},
		"origin_copies": {Class: RowSecurityOwned, Parents: from{rowOf("origin_files", "p.id = t.file_id"), rowOf("origin_issues", "p.id = t.issue_id")}},
		"origin_issues": {Class: RowSecurityProject, SessionOrigins: []RowSecuritySessionOrigin{
			{Session: "t.writer", WrittenAt: "t.made_at", Kind: RowSecuritySessionWriter},
		}},
	}
	query, err := classes.SessionOriginsSQL("origin_copies")
	if err != nil {
		t.Fatal(err)
	}
	if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(t.Context(), `
			create table public.origin_files (id int, session_id text, writer text, made_at timestamptz);
			create table public.origin_issues (id int, writer text, made_at timestamptz);
			create table public.origin_copies (id int, file_id int, issue_id int);
			insert into public.origin_files values (1, 'talk', 'author', '2026-12-29T08:00:00Z'), (2, 'other', null, '2026-12-29T08:00:00Z');
			insert into public.origin_issues values (1, 'issue-writer', '2026-12-29T08:00:00Z');
			insert into public.origin_copies values (1, 1, null), (2, 2, null), (3, null, 1)`); err != nil {
			return err
		}
		for id, want := range map[int][]string{
			1: {"author writer null", "talk conversation 08:00"},
			2: {"other conversation 08:00"},
			3: nil,
		} {
			rows, err := tx.Query(t.Context(), `select found.session || ' ' || found.kind || ' ' ||
				coalesce(to_char(found.written_at at time zone 'UTC', 'HH24:MI'), 'null') as line
				from public.origin_copies t cross join lateral (`+query+`) found where t.id = $1 order by line`, id)
			if err != nil {
				return err
			}
			got, err := pgx.CollectRows(rows, pgx.RowTo[string])
			if err != nil {
				return err
			}
			if !slices.Equal(got, want) {
				t.Errorf("copy %d has the origins %q, want %q", id, got, want)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := classes.SessionOriginsSQL("absent"); err == nil {
		t.Error("a table without a class answered origins")
	}
}

func TestAnUnknownSessionOriginIsNotAnAbsentOrigin(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	classes := RowSecurityList{
		"unknown": {Class: RowSecurityOwned, SessionOrigins: []RowSecuritySessionOrigin{
			{Session: "null::text", WrittenAt: "null::timestamptz", Kind: RowSecuritySessionWriter},
		}},
	}
	query, err := classes.SessionOriginsSQL("unknown")
	if err != nil {
		t.Fatal(err)
	}
	var count int
	if err := database.Pool.QueryRow(t.Context(), "select count(*) from ("+query+") origin where origin.session is null").Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("unknown source has %d rows, want one unresolved identity", count)
	}
}
