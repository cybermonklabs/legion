//go:build testhooks

package store

import (
	"context"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
)

const missingSourceProject = "SEEDB"

var storeMissingSource = map[string]string{
	"artifacts": `insert into artifacts (id, project_key, slug, name, kind, created_by)
		values ($1, 'SEEDB', 'stored-later', 'Stored later', 'doc', '{"kind":"user","id":"carol"}')`,
	"comments": `insert into comments (id, issue_key, author, body) values ($1, 'KEYCASE-2', '{"kind":"user","id":"carol"}', 'stored later')`,
	"issues": `insert into issues (key, project_key, number, title, rank, created_by)
		values ($1, 'SEEDB', 900, 'Stored later', 'V', '{"kind":"user","id":"carol"}')`,
	"messages": `insert into messages (id, issue_key, author, body) values ($1, 'KEYCASE-2', '{"kind":"user","id":"carol"}', 'stored later')`,
}

func TestContentOptionalIssueParentsMayBeAbsent(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedContentProjects(t, database)
	contentExec(t, database, `insert into issue_facts (project_key, issue_key, root_key)
		values ('ALPHA', 'KEYCASE-1', 'MISSING-ROOT')`)
	contentExec(t, database, `insert into issue_filings (project_key, issue_key, filed_at, filer_role, class, filer_issue, root_key)
		values ('ALPHA', 'KEYCASE-1', now(), 'implementer', 'out_of_tree', 'MISSING-FILER', 'MISSING-ROOT')`)
	for _, table := range []string{"issue_facts", "issue_filings"} {
		relation := pgx.Identifier{"public", table}.Sanitize()
		contentWant(t, database, "select target_project_keys::text from "+relation, "{SEEDA}")
		contentExec(t, database, "update "+relation+" set root_key = 'KEYCASE-2'")
		contentWant(t, database, "select target_project_keys::text from "+relation, "{SEEDA,SEEDB}")
		contentExec(t, database, "update "+relation+" set root_key = 'MISSING-OTHER-ROOT'")
		contentWant(t, database, "select target_project_keys::text from "+relation, "{SEEDA}")
		contentExec(t, database, "update "+relation+" set root_key = ''")
		contentWant(t, database, "select target_project_keys::text from "+relation, "{SEEDA}")
		contentRequiredParentVisible(t, database, table, "ALPHA,SEEDA", 1)
	}
	contentExec(t, database, `update issue_filings set filer_issue = 'KEYCASE-2'`)
	contentWant(t, database, `select target_project_keys::text from issue_filings`, "{SEEDA,SEEDB}")
	contentExec(t, database, `update issue_filings set filer_issue = 'MISSING-OTHER-FILER'`)
	contentWant(t, database, `select target_project_keys::text from issue_filings`, "{SEEDA}")
	contentExec(t, database, `update issue_filings set filer_issue = ''`)
	contentWant(t, database, `select target_project_keys::text from issue_filings`, "{SEEDA}")
}

func foreignKeyHolds(t *testing.T, database *Store, table, column string) bool {
	t.Helper()
	var held bool
	if err := database.Pool.QueryRow(t.Context(), `select exists (select from pg_constraint key join pg_attribute named
		on named.attrelid = key.conrelid and key.conkey = array[named.attnum] where key.contype = 'f' and key.conrelid = $1::regclass and named.attname = $2)`,
		pgx.Identifier{"public", table}.Sanitize(), column).Scan(&held); err != nil {
		t.Fatal(err)
	}
	return held
}

func contentRequiredParentRefused(t *testing.T, database *Store, statement string, args ...any) {
	t.Helper()
	if _, err := database.Pool.Exec(t.Context(), statement, args...); !ReadSQLState(err).Is(pgerrcode.ForeignKeyViolation) {
		t.Errorf("a write that a foreign key refuses returned %v, want SQLSTATE %s: %s", err, pgerrcode.ForeignKeyViolation, statement)
	}
}

func contentRequiredParentVisible(t *testing.T, database *Store, table, projects string, want int) {
	t.Helper()
	var count int
	err := contentIssueRequest(context.Background(), database, projects, func(tx pgx.Tx) error {
		return tx.QueryRow(t.Context(), "select count(*) from "+pgx.Identifier{"public", table}.Sanitize()).Scan(&count)
	})
	if err != nil || count != want {
		t.Errorf("authorized reader of %s sees %d rows (%v), want %d", table, count, err, want)
	}
}
