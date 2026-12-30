package store

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

const (
	rankScalarsSQL = `select
		(select coalesce(string_agg(key || ':' || revision, ' ' order by place), '')
			from (select key, place, public.dispatch_issue_rank_revision(key) as revision
				from unnest(array['PUB-1', 'PUB-2', 'PRIV-1', 'GONE-1', 'NONE-1']) with ordinality asked (key, place)) read),
		(select coalesce(string_agg(key || ':' || revision, ' ' order by place), '')
			from (select key, place, public.dispatch_project_rank_revision(key) as revision
				from unnest(array['PUB', 'ZERO', 'PRIV', 'GONE', 'NONE']) with ordinality asked (key, place)) read)`
	rankListSQL = `select coalesce(string_agg(issue_key || ':' || revision, ' ' order by array_position(array['PUB-1', 'PUB-2', 'PRIV-1'], issue_key)), '')
		from public.dispatch_issue_rank_revisions(array['PUB-1', 'PUB-2', 'PRIV-1', 'GONE-1', 'NONE-1'])`
)

var rankOwnerReaders = map[string]string{
	"dispatch_read_issue_rank_revision(text)":    `select public.dispatch_read_issue_rank_revision('PUB-1')`,
	"dispatch_read_project_rank_revision(text)":  `select public.dispatch_read_project_rank_revision('PUB')`,
	"dispatch_read_issue_rank_revisions(text[])": `select revision from public.dispatch_read_issue_rank_revisions(array['PUB-1'])`,
}

type rankReader struct {
	role string
	sees string
	open bool
}

func openRankReaderStore(t *testing.T) *Store {
	t.Helper()
	database := openTestStore(t)
	execFixture(t, t.Context(), database, "store rank revisions that no request may read from their tables", `
		insert into projects (key, name, default_assignee, visibility) values
			('PUB', 'Public', 'alice', 'public'), ('ZERO', 'Never changed', 'alice', 'public'), ('PRIV', 'Private', 'alice', 'private');
		insert into issues (key, project_key, number, title, created_by, rank) values
			('PUB-1', 'PUB', 1, 'Changed', '{"kind":"user","id":"alice"}', 'a'),
			('PUB-2', 'PUB', 2, 'Never changed', '{"kind":"user","id":"alice"}', 'b'),
			('PRIV-1', 'PRIV', 1, 'Hidden', '{"kind":"user","id":"alice"}', 'c');
		insert into delivery_rank_issue_revisions (issue_key, revision) values ('PUB-1', 41), ('PRIV-1', 97), ('GONE-1', 89);
		insert into delivery_rank_project_revisions (project_key, revision) values ('PUB', 43), ('PRIV', 99), ('GONE', 91);
		alter table delivery_rank_issue_revisions enable row level security;
		alter table delivery_rank_project_revisions enable row level security`)
	return database
}

func rankReadersTx(t *testing.T, database *Store) pgx.Tx {
	t.Helper()
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.WithoutCancel(t.Context())) })
	return tx
}

func rankReadersExec(t *testing.T, tx pgx.Tx, statement string) {
	t.Helper()
	if _, err := tx.Exec(t.Context(), statement); err != nil {
		t.Fatalf("%s: %v", statement, err)
	}
}

func (reader rankReader) read(t *testing.T, tx pgx.Tx, query string, into ...any) error {
	t.Helper()
	nested, err := tx.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = nested.Rollback(context.WithoutCancel(t.Context())) }()
	if _, err := nested.Exec(t.Context(), `select set_config('dispatch.viewer_sees', $1, true),
		set_config('dispatch.viewer_open', case when $2 then 'true' else '' end, true)`, reader.sees, reader.open); err != nil {
		t.Fatal(err)
	}
	if reader.role != "" {
		rankReadersExec(t, nested, "set local role "+pgx.Identifier{reader.role}.Sanitize())
	}
	return nested.QueryRow(t.Context(), query).Scan(into...)
}

func (reader rankReader) wantRevisions(t *testing.T, tx pgx.Tx, name, issues, projects string) {
	t.Helper()
	var gotIssues, gotProjects, listed string
	if err := reader.read(t, tx, rankScalarsSQL, &gotIssues, &gotProjects); err != nil {
		t.Errorf("%s, one at a time: %v", name, err)
	} else if gotIssues != issues || gotProjects != projects {
		t.Errorf("%s reads one at a time %q and %q, want %q and %q", name, gotIssues, gotProjects, issues, projects)
	}
	if err := reader.read(t, tx, rankListSQL, &listed); err != nil {
		t.Errorf("%s, in a list: %v", name, err)
	} else if listed != issues {
		t.Errorf("%s reads in a list %q, want %q", name, listed, issues)
	}
}

func TestTheRankReadersAnswerWhatTheReaderSees(t *testing.T) {
	t.Parallel()
	tx := rankReadersTx(t, openRankReaderStore(t))
	member := rankReader{role: "dispatch_app", sees: "PUB,ZERO", open: true}
	var stored int
	if err := member.read(t, tx, `select (select count(*) from delivery_rank_issue_revisions) + (select count(*) from delivery_rank_project_revisions)`, &stored); err != nil || stored != 0 {
		t.Fatalf("a request reads %d stored revisions itself: %v, want none", stored, err)
	}
	for _, reader := range []struct {
		name string
		rankReader
		issues, projects string
	}{
		{"a member off the private project", member, "PUB-1:41 PUB-2:0", "PUB:43 ZERO:0"},
		{"a member of the private project", rankReader{"dispatch_app", "PRIV,PUB,ZERO", true}, "PUB-1:41 PUB-2:0 PRIV-1:97", "PUB:43 ZERO:0 PRIV:99"},
		{"a member limited to one project", rankReader{"dispatch_app", "PUB", false}, "PUB-1:41 PUB-2:0", "PUB:43"},
		{"a request without a viewer", rankReader{role: "dispatch_app"}, "", ""},
		{"the server's own login", rankReader{}, "PUB-1:41 PUB-2:0 PRIV-1:97", "PUB:43 ZERO:0 PRIV:99"},
	} {
		reader.wantRevisions(t, tx, reader.name, reader.issues, reader.projects)
	}
	for asked, want := range map[string]string{
		`array['PUB-1', 'PRIV-1', 'PUB-1', null]`: "PUB-1:41 PUB-1:41",
		`array[]::text[]`:                         "",
		`null`:                                    "",
	} {
		var listed string
		if err := member.read(t, tx, `select coalesce(string_agg(issue_key || ':' || revision, ' '), '') from public.dispatch_issue_rank_revisions(`+asked+`)`, &listed); err != nil || listed != want {
			t.Errorf("a member reads the list %s as %q: %v, want %q", asked, listed, err, want)
		}
	}
	rankReadersExec(t, tx, `update projects set visibility = 'public' where key = 'PRIV'`)
	rankReadersExec(t, tx, `update delivery_rank_project_revisions set revision = 99 where project_key = 'PRIV'`)
	member.wantRevisions(t, tx, "a member while nothing is private", "PUB-1:41 PUB-2:0 PRIV-1:97", "PUB:43 ZERO:0 PRIV:99")
	rankReader{"dispatch_app", "PUB", false}.wantRevisions(t, tx, "a limited member while nothing is private", "PUB-1:41 PUB-2:0", "PUB:43")
}

func TestTheRankReadersReadPastTheTablesOnlyAsTheirOwner(t *testing.T) {
	t.Parallel()
	database := openRankReaderStore(t)
	member := rankReader{role: "dispatch_app", sees: "PUB", open: true}
	for signature, call := range rankOwnerReaders {
		t.Run(signature, func(t *testing.T) {
			tx := rankReadersTx(t, database)
			var revision int64
			if err := member.read(t, tx, call, &revision); err != nil || revision == 0 {
				t.Fatalf("a request reads revision %d: %v, want the stored one", revision, err)
			}
			rankReadersExec(t, tx, `alter function public.`+signature+` security invoker`)
			if err := member.read(t, tx, call, &revision); err != nil || revision != 0 {
				t.Fatalf("with its caller's rights it reads revision %d: %v, want 0, since the table is closed", revision, err)
			}
		})
	}
}

func TestTheRankReadersOfTheOwnerAreClosedToOtherLogins(t *testing.T) {
	t.Parallel()
	tx := rankReadersTx(t, openRankReaderStore(t))
	login, judgedByNoPolicy := "rank_login_"+randomDatabaseSuffix(t), "rank_other_"+randomDatabaseSuffix(t)
	rankReadersExec(t, tx, `create role `+login+` nologin; create role `+judgedByNoPolicy+` nologin;
		grant dispatch_reader, dispatch_row_limited to `+login+`;
		grant usage on schema public to `+login+`, `+judgedByNoPolicy+`;
		grant `+login+`, `+judgedByNoPolicy+` to current_user with set true, inherit false`)
	for signature, call := range rankOwnerReaders {
		var revision int64
		err := rankReader{role: login}.read(t, tx, call, &revision)
		var refused *pgconn.PgError
		if !errors.As(err, &refused) || refused.Code != pgerrcode.InsufficientPrivilege {
			t.Errorf("a read login calls %s: %v, want SQLSTATE %s", signature, err, pgerrcode.InsufficientPrivilege)
		}
		rankReadersExec(t, tx, `grant execute on function public.`+signature+` to `+judgedByNoPolicy)
	}
	rankReader{role: login}.wantRevisions(t, tx, "a read login", "", "")
	rankReader{role: judgedByNoPolicy}.wantRevisions(t, tx, "a login that holds the right and that no policy judges",
		"PUB-1:41 PUB-2:0 PRIV-1:97", "PUB:43 ZERO:0 PRIV:99")
}

func TestTheRankReadersReadTheirStatementsSnapshot(t *testing.T) {
	t.Parallel()
	database := openRankReaderStore(t)
	held, err := database.Pool.BeginTx(t.Context(), pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = held.Rollback(context.WithoutCancel(t.Context())) }()
	member := rankReader{role: "dispatch_app", sees: "PUB,ZERO", open: true}
	member.wantRevisions(t, held, "a member", "PUB-1:41 PUB-2:0", "PUB:43 ZERO:0")
	execFixture(t, t.Context(), database, "count one more change", `
		update delivery_rank_issue_revisions set revision = 42 where issue_key = 'PUB-1';
		update delivery_rank_project_revisions set revision = 44 where project_key = 'PUB'`)
	member.wantRevisions(t, held, "the held snapshot", "PUB-1:41 PUB-2:0", "PUB:43 ZERO:0")
	member.wantRevisions(t, rankReadersTx(t, database), "a later snapshot", "PUB-1:42 PUB-2:0", "PUB:44 ZERO:0")
}
