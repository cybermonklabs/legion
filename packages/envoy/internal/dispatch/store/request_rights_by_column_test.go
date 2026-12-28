package store

import (
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
)

const columnsWithTokensBesideThem = `
	from pg_catalog.pg_class c join pg_catalog.pg_attribute a on a.attrelid = c.oid and a.attnum > 0 and not a.attisdropped
	where c.oid in ('public.people'::regclass, 'public.github_connections'::regclass)`

// columnsThatRoleReads runs one select of each column.
func columnsThatRoleReads(t *testing.T, database *Store, role string) []string {
	t.Helper()
	read := []string{}
	for _, column := range readNames(t, database.Pool, `select c.relname || '.' || a.attname`+columnsWithTokensBesideThem) {
		table, name, _ := strings.Cut(column, ".")
		err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(t.Context(), "set local role "+role); err != nil {
				t.Fatalf("work as %s: %v", role, err)
			}
			_, err := tx.Exec(t.Context(), "select "+pgx.Identifier{name}.Sanitize()+" from "+pgx.Identifier{"public", table}.Sanitize())
			return err
		})
		if err == nil {
			read = append(read, column)
		} else if !ReadSQLState(err).Is(pgerrcode.InsufficientPrivilege) {
			t.Fatalf("read %s as %s: %v", column, role, err)
		}
	}
	return read
}

// TestARequestReadsNoTokenOfAPersonsSignInOrGitHubAccount: both tables hold sealed tokens beside columns that requests need, so
// a request has rights on those columns alone. A column that a request reads needs a grant of its own, and here a route.
func TestARequestReadsNoTokenOfAPersonsSignInOrGitHubAccount(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	const snippet = "GET /api/v2/repositories/{owner}/{repo}/snippet"
	readBy := map[string]string{
		"github_connections.access_expires_at":     snippet,
		"github_connections.connection_generation": snippet,
		"github_connections.github_user_id":        snippet,
		"github_connections.issuer":                snippet,
		"github_connections.state":                 snippet,
		"github_connections.subject":               snippet,
		"github_connections.token_generation":      snippet,
		"people.email":                             "GET /api/v1/users",
		"people.member_kind":                       "GET /api/v2/members",
		"people.name":                              "GET /api/v1/people",
	}
	reads := slices.Sorted(maps.Keys(readBy))
	writes := []string{"github_connections.updated_at/UPDATE", "people.member_kind/UPDATE"}
	for _, role := range requestRoles {
		if got := columnsThatRoleReads(t, database, role); !slices.Equal(got, reads) {
			t.Errorf("%s reads %q, want %q", role, got, reads)
		}
		if got := readNames(t, database.Pool, `select c.relname || '.' || a.attname || '/' || asked.privilege`+
			strings.Replace(columnsWithTokensBesideThem, "where", `cross join unnest(array['INSERT', 'UPDATE', 'REFERENCES']) asked(privilege)
			where has_column_privilege('`+role+`', c.oid, a.attnum, asked.privilege) and`, 1)); !slices.Equal(got, writes) {
			t.Errorf("%s writes %q, want %q", role, got, writes)
		}
		for _, table := range []string{"people", "github_connections"} {
			if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
				if _, err := tx.Exec(t.Context(), "set local role "+role); err != nil {
					return err
				}
				_, err := tx.Exec(t.Context(), "select from public."+table+" for share")
				return err
			}); err != nil {
				t.Errorf("%s locks a row of %s: %v", role, table, err)
			}
		}
	}
	changeRow(t, database, `grant select on public.people, public.github_connections to dispatch_app`)
	if got := columnsThatRoleReads(t, database, RequestRole); slices.Equal(got, reads) {
		t.Error("control: with a right on both whole tables a request reads the same columns, so this test proves nothing")
	}
}
