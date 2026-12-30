package store

import (
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
)

func createSessionOrigins(t *testing.T, database *Store, classes RowSecurityList, tables string) {
	t.Helper()
	changeRow(t, database, tables)
	for name := range classes {
		function, err := classes.sessionOriginsSQL(name)
		if err != nil {
			t.Fatal(err)
		}
		changeRow(t, database, function)
	}
}

func requireSessionOrigins(t *testing.T, database *Store, table string, id int, path []string, want ...string) {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `select coalesce(found.session, 'unnamed') || ' ' || found.kind || ' ' || found.writer || ' ' ||
		coalesce(to_char(found.written_at at time zone 'UTC', 'HH24:MI'), 'no time') as line
		from public.`+table+` t cross join lateral public.`+table+`_session_origins(to_jsonb(t), $2) found where t.id = $1 order by line`, id, path)
	if err != nil {
		t.Fatal(err)
	}
	got, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got, want) {
		t.Errorf("row %d of %s below %q has the origins %q, want %q", id, table, path, got, want)
	}
}

func TestARowHasTheSessionsOfItsConversationAndNotOfItsIssue(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	const writer = "'session:' || t.writer"
	file := secondProjectOf(rowOf("origin_files", "p.id = t.file_id"))
	createSessionOrigins(t, database, RowSecurityList{
		"origin_files": {Class: RowSecurityOwned, Undecided: true, EachTarget: true, SessionOrigins: []RowSecuritySessionOrigin{
			{Session: "t.session_id", WrittenAt: "t.made_at", When: "t.session_id is not null", Kind: RowSecuritySessionConversation, Writer: writer},
			{Session: "t.writer", When: "t.writer is not null", Kind: RowSecuritySessionWriter, Writer: writer},
		}},
		"origin_issues": {Class: RowSecurityProject, Undecided: true, EachTarget: true, SessionOrigins: []RowSecuritySessionOrigin{
			{Session: "t.writer", WrittenAt: "t.made_at", Kind: RowSecuritySessionWriter, Writer: writer},
		}},
		"origin_copies": {Class: RowSecurityOwned, Undecided: true, EachTarget: true,
			Parents: from{rowOf("origin_issues", "p.id = t.issue_id")}, Targets: from{copiedRowOf(file)}},
		"origin_notes": {Class: RowSecurityOwned, Undecided: true, EachTarget: true, Targets: from{file}},
	}, `
		create table public.origin_files (id int, session_id text, writer text, made_at timestamptz);
		create table public.origin_issues (id int, writer text, made_at timestamptz);
		create table public.origin_copies (id int, file_id int, issue_id int);
		create table public.origin_notes (id int, file_id int);
		insert into public.origin_files values (1, 'talk', 'author', '2026-12-29T08:00:00Z');
		insert into public.origin_issues values (1, 'issue-writer', '2026-12-29T08:00:00Z');
		insert into public.origin_copies values (1, 1, null), (3, null, 1);
		insert into public.origin_notes values (1, 1)`)

	of1 := []string{"author writer session:author no time", "talk conversation session:author 08:00"}
	requireSessionOrigins(t, database, "origin_files", 1, []string{}, of1...)
	requireSessionOrigins(t, database, "origin_copies", 1, []string{}, of1...)
	requireSessionOrigins(t, database, "origin_copies", 3, []string{})
	requireSessionOrigins(t, database, "origin_notes", 1, []string{})
	requireSessionOrigins(t, database, "origin_notes", 1, []string{"origin_readers:1"}, of1...)
	requireSessionOrigins(t, database, "origin_copies", 1, []string{`origin_files:{"id": 1}`})
}

func TestAnUnknownSessionOriginIsNotAnAbsentOrigin(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	createSessionOrigins(t, database, RowSecurityList{
		"origin_unknown": {Class: RowSecurityOwned, Undecided: true, EachTarget: true, SessionOrigins: []RowSecuritySessionOrigin{
			{Session: "null::text", When: "t.said", Kind: RowSecuritySessionWriter, Writer: "'system'"},
			{Session: "''", When: "not t.said", Kind: RowSecuritySessionWriter, Writer: "'system'"},
		}},
	}, `create table public.origin_unknown (id int, said boolean); insert into public.origin_unknown values (1, true), (2, false)`)
	requireSessionOrigins(t, database, "origin_unknown", 1, []string{}, "unnamed writer system no time")
	requireSessionOrigins(t, database, "origin_unknown", 2, []string{})
}

func TestATableWithoutAClassHasNoSessionOrigins(t *testing.T) {
	t.Parallel()
	if _, err := (RowSecurityList{}).sessionOriginsSQL("absent"); err == nil {
		t.Error("a table without a class answered origins")
	}
}
