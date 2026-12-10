package storetest

import (
	"fmt"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
)

func TestRegisteredLockFunctionsCountAsStatementTakes(t *testing.T) {
	t.Parallel()
	for name := range advisorystore.SQLFunctions {
		for _, prefix := range []string{"", "public."} {
			sql := "select " + prefix + name + "()"
			if got := ClassifyStatement(TracedStatement{SQL: sql}); got.Class != AdvisoryLock || len(got.Keys) == 0 {
				t.Errorf("%s classified as %+v, want an advisory take", sql, got)
			}
		}
	}
	for _, sql := range []string{
		"select 'public.priority_members_lock()'",
		"select 1 -- public.priority_members_lock()",
		"select 1 /* public.priority_members_lock() */",
	} {
		if got := ClassifyStatement(TracedStatement{SQL: sql}); got.Class != PlainRead {
			t.Errorf("%s classified as %+v, want a plain read", sql, got)
		}
	}
	if got := ClassifyStatement(TracedStatement{SQL: "commit"}); got.Class != TransactionSQL {
		t.Errorf("COMMIT classified as %+v; its deferred triggers are not statement takes", got)
	}
}

// A statement that writes rows or locks them and also calls an advisory builtin keeps the class and
// the tables of its write or row lock, and names the builtin's take as its one key, in the form an
// AdvisoryLock statement names it. A lock-order check then reads that key, as it reads every key a
// statement takes (api's assertRankStatementOrder, rule f), and still holds the statement to the
// rules of a write or a row lock, which an AdvisoryLock class would escape.
func TestWritingAndRowLockingStatementsKeepTheirAdvisoryTakes(t *testing.T) {
	t.Parallel()
	fragment, tieArgs := advisorystore.TieSession("ses_token", "carol@example.com").SQL()
	for _, row := range []struct {
		name, sql string
		args      []any
		class     StatementClass
		tables    []string
	}{
		{
			// access.TieSession's statement: the shared take in a writable CTE, then the insert
			// into session_owners that the take orders.
			name: "a session's tie",
			sql: `
				with locked as (
					` + fragment + `
				), written as (
					insert into session_owners (session_id, login)
					select $1, $2 from locked
					where not exists (
						select 1 from session_owners recorded where recorded.session_id = $1 and recorded.login = $2)
					returning 1
				)
				select count(*) from written`,
			args:   tieArgs,
			class:  RowWrite,
			tables: []string{"session_owners"},
		},
		{
			name:  "a row lock that takes an advisory lock",
			sql:   `select id, pg_advisory_xact_lock(hashtext(key)) from issues where key = $1 for update`,
			args:  []any{"CORE-1"},
			class: RowLock,
		},
	} {
		got := ClassifyStatement(TracedStatement{SQL: row.sql, Args: row.args})
		wantKeys := []string{fmt.Sprintf("advisory:%s:%v", normalizedSQL(row.sql), row.args)}
		if got.Class != row.class || !slices.Equal(got.Tables, row.tables) || !slices.Equal(got.Keys, wantKeys) {
			t.Errorf("%s classified as %+v, want class %q, tables %v and keys %v", row.name, got, row.class, row.tables, wantKeys)
		}
	}
}
