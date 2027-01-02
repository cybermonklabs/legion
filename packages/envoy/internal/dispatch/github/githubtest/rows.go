package githubtest

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/github"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Links is the stored connections, reader proofs and pending links: the columns of each row by the
// row's subject, without the time of a connection's last change.
type Links struct {
	Connections, Proofs, PendingLinks map[string]map[string]any
}

// StoredLinks reads every row of Links, and fails on a second row of one subject in a table.
func StoredLinks(t testing.TB, pool *store.Pool) Links {
	t.Helper()
	return Links{
		Connections:  rowsBySubject(t, pool, "github_connections"),
		Proofs:       rowsBySubject(t, pool, "github_reader_proofs"),
		PendingLinks: rowsBySubject(t, pool, "github_pending_links"),
	}
}

// StoredConnection is the state of the account that issuer's subject linked, and its stored access
// token where it keeps one.
func StoredConnection(t testing.TB, pool *store.Pool, issuer, subject string) string {
	t.Helper()
	return read[string](t, pool, `select state || coalesce(' with ' || access_token, '') from github_connections
		where issuer = $1 and subject = $2`, issuer, subject)
}

// Generation is repository's invalidation generation.
func Generation(t testing.TB, pool *store.Pool, repository string) int64 {
	t.Helper()
	return read[int64](t, pool, `select generation from github_repository_generations where repository = $1`, repository)
}

// CountGrants is how many of GitHub's answers are stored, of any repository's visibility and of any
// reader's access.
func CountGrants(t testing.TB, pool *store.Pool) int {
	t.Helper()
	return read[int](t, pool, `select (select count(*) from github_repository_generations where visibility is not null) + (select count(*) from github_reader_proofs)`)
}

// CountReadClaims is how many claims on reads of GitHub stand, those that have lapsed included.
func CountReadClaims(t testing.TB, pool *store.Pool) int {
	t.Helper()
	return read[int](t, pool, `select count(*) from duty_holds where name like $1`, github.SnippetClaimPrefix+"%")
}

// StoredAuthority is repository's stored visibility and then, in the order of the subjects, each
// subject with whether GitHub let it read repository.
func StoredAuthority(t testing.TB, pool *store.Pool, repository string) string {
	t.Helper()
	return read[string](t, pool, `select concat_ws(', ',
		(select visibility from github_repository_generations where repository = $1),
		(select string_agg(subject || ' ' || granted, ', ' order by subject) from github_reader_proofs where repository = $1))`, repository)
}

func rowsBySubject(t testing.TB, pool *store.Pool, table string) map[string]map[string]any {
	t.Helper()
	rows, err := pool.Query(context.Background(), `select subject, to_jsonb(c) - 'updated_at' from `+table+` c`)
	if err != nil {
		t.Fatalf("read %s: %v", table, err)
	}
	defer rows.Close()
	held := map[string]map[string]any{}
	for rows.Next() {
		var subject string
		var row map[string]any
		if err := rows.Scan(&subject, &row); err != nil {
			t.Fatalf("read a row of %s: %v", table, err)
		}
		if _, second := held[subject]; second {
			t.Fatalf("%s holds a second row of %s", table, subject)
		}
		held[subject] = row
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read %s: %v", table, err)
	}
	return held
}

func read[T any](t testing.TB, pool *store.Pool, statement string, args ...any) T {
	t.Helper()
	var value T
	if err := pool.QueryRow(context.Background(), statement, args...).Scan(&value); err != nil {
		t.Fatalf("read GitHub's stored state: %v\n%s", err, statement)
	}
	return value
}
