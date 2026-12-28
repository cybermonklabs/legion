package store

import (
	"errors"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

func TestGitHubRepositoryObservationSchemaKeepsEvidenceSeparateFromGrants(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	ctx := t.Context()
	var cycle int64
	var after string
	if err := database.Pool.QueryRow(ctx, `select cycle,after_repository from github_repository_identity_cursor where singleton`).Scan(&cycle, &after); err != nil {
		t.Fatal(err)
	}
	if cycle != 0 || after != "" {
		t.Fatalf("new identity cursor = %d %q, want zero and empty", cycle, after)
	}
	githubAuthorityExec(t, database, `insert into github_repository_observations
		(source,source_key,repository_id,repository,previous_repository,queried_repository,action,visibility,observed_at,last_observed_at)
		values ('github_delivery','guid',3130,'CanonicalOrg/New-Name','CanonicalOrg/Old-Name','','renamed','',
		'2026-12-26T00:00:00Z','2026-12-26T00:00:00Z'),
		('repository_authority_rest','rest-fact',44,'','','stored/query','','PUBLIC','2026-12-26T00:00:00Z','2026-12-26T00:00:00Z')`)
	for _, relation := range []string{"github_repository_observations", "github_repository_identity_cursor"} {
		if entry := RowSecurityClasses[relation]; entry.Class != RowSecurityServer || entry.Requests {
			t.Fatalf("%s class=%+v, want server-only with no request consumer", relation, entry)
		}
		var enabled, granted bool
		if err := database.Pool.QueryRow(ctx, `select c.relrowsecurity,
			has_table_privilege('dispatch_app', c.oid, 'SELECT,INSERT,UPDATE,DELETE')
			from pg_class c where c.oid = $1::regclass`, relation).Scan(&enabled, &granted); err != nil {
			t.Fatal(err)
		}
		if !enabled || granted {
			t.Fatalf("%s row_security=%t request privileges=%t, want row security and no privilege", relation, enabled, granted)
		}
		for _, viewer := range []relationshipPolicyCase{
			{name: "full", person: "reader", open: true},
			{name: "limited", person: "party"},
			{name: "unset", unset: true},
		} {
			tx := relationshipProbeTransaction(t, database)
			relationshipSetViewer(t, tx, viewer)
			for _, statement := range []string{`select count(*) from ` + relation, `delete from ` + relation, `insert into ` + relation + ` default values`} {
				err := pgx.BeginFunc(ctx, tx, func(attempt pgx.Tx) error {
					_, err := attempt.Exec(ctx, statement)
					return err
				})
				if !ReadSQLState(err).Is(pgerrcode.InsufficientPrivilege) {
					t.Fatalf("a %s request's %q answered %v, want SQLSTATE 42501", viewer.name, statement, err)
				}
			}
		}
	}
	var grants int
	if err := database.Pool.QueryRow(ctx, `select (select count(*) from github_repository_visibility) +
		(select count(*) from github_reader_proofs)`).Scan(&grants); err != nil || grants != 0 {
		t.Fatalf("observation storage created %d grants: %v", grants, err)
	}
}

func TestGitHubRepositoryObservationSchemaRefusesInventedOrIncompleteIdentity(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	for _, values := range []string{
		`'github_delivery','missing-prior',3130,'owner/new','','','renamed',''`,
		`'github_delivery','missing-current',3130,'','owner/old','','renamed',''`,
		`'github_delivery','unrelated-action',3130,'owner/new','owner/old','','privatized',''`,
		`'repository_authority_rest','canonical-guess',3130,'guessed/current','','stored/query','','PUBLIC'`,
		`'repository_authority_rest','unknown-id',0,'','','stored/query','','PUBLIC'`,
		`'repository_authority_rest','missing-query',3130,'','','','','PUBLIC'`,
	} {
		_, err := database.Pool.Exec(t.Context(), `insert into github_repository_observations
			(source,source_key,repository_id,repository,previous_repository,queried_repository,action,visibility,observed_at,last_observed_at)
			values (`+values+`,'2026-12-26T00:00:00Z','2026-12-26T00:00:00Z')`)
		var constraint *pgconn.PgError
		if !errors.As(err, &constraint) || constraint.Code != "23514" {
			t.Errorf("incomplete/invented observation %s returned %v, want check violation", values, err)
		}
	}
}

func TestARenamedRepositoryIsKnownByItsLastStoredName(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	ctx := t.Context()
	day := func(n int) time.Time { return time.Date(2026, 12, n, 0, 0, 0, 0, time.UTC) }
	for index, seen := range []GitHubRepositoryObservation{
		{RepositoryID: 1, PreviousRepository: "Acme/One", Repository: "Acme/Two", ObservedAt: day(1)},
		{RepositoryID: 1, PreviousRepository: "Acme/Two", Repository: "Acme/Three", ObservedAt: day(2)},
		{RepositoryID: 1, QueriedRepository: "acme/one", ObservedAt: day(3)},
		{RepositoryID: 2, PreviousRepository: "acme/back", Repository: "acme/away", ObservedAt: day(1)},
		{RepositoryID: 2, PreviousRepository: "acme/away", Repository: "acme/back", ObservedAt: day(2)},
		{RepositoryID: 3, QueriedRepository: "acme/remade", ObservedAt: day(1)},
		{RepositoryID: 3, PreviousRepository: "acme/remade", Repository: "acme/left", ObservedAt: day(2)},
		{RepositoryID: 4, QueriedRepository: "acme/remade", ObservedAt: day(3)},
		{RepositoryID: 5, PreviousRepository: "acme/given", Repository: "acme/gone", ObservedAt: day(1)},
		{RepositoryID: 6, PreviousRepository: "acme/other", Repository: "acme/given", ObservedAt: day(2)},
		{RepositoryID: 7, PreviousRepository: "acme/first", Repository: "acme/second", ObservedAt: day(1)},
		{RepositoryID: 7, QueriedRepository: "acme/third", ObservedAt: day(2)},
	} {
		seen.Source, seen.SourceKey = GitHubRepositoryObservationREST, strconv.Itoa(index)
		if seen.QueriedRepository == "" {
			seen.Source, seen.Action = GitHubRepositoryObservationDelivery, "renamed"
		}
		if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
			_, err := RecordGitHubRepositoryObservation(ctx, tx, seen)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	for _, want := range []struct{ why, name, now string }{
		{"two renames away", "acme/one", "Acme/Three"},
		{"one rename away", "acme/two", "Acme/Three"},
		{"the present name", "acme/three", ""},
		{"renamed back", "acme/back", ""},
		{"left for the first name", "acme/away", "acme/back"},
		{"another repository answers under it since", "acme/remade", ""},
		{"another repository was renamed to it since", "acme/given", ""},
		{"GitHub answered under a name that no rename gives", "acme/first", ""},
		{"never renamed", "acme/web", ""},
	} {
		now, renamed, err := RenamedRepository(ctx, database.Pool, want.name)
		if err != nil || renamed != (want.now != "") || renamed && now != want.now {
			t.Errorf("%s: RenamedRepository(%s) = %q, %t, %v; want %q", want.why, want.name, now, renamed, err, want.now)
		}
	}
	for id, want := range map[int64]string{1: "Acme/Three", 2: "acme/back", 3: "acme/left", 4: "", 7: "", 8: ""} {
		if name, known, err := RepositoryNameNow(ctx, database.Pool, id); err != nil || name != want || known != (want != "") {
			t.Errorf("RepositoryNameNow(%d) = %q, %t, %v; want %q", id, name, known, err, want)
		}
	}
}
