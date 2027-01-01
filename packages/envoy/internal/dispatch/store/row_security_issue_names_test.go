//go:build testhooks

package store

import (
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

// TestTheIssueNamesMigrationJudgesFinishedRowsAgain: the key fill passes over a finished row, so the migration that brings
// the marker stores such a row again where a name in it is no issue. Every other row stays as it stands: one whose names
// are issues, one without a filer, and one that the fill still has to finish. Nothing is announced as changed. The control
// brings the stamps alone, and the finished rows keep no marker.
func TestTheIssueNamesMigrationJudgesFinishedRowsAgain(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedContentProjects(t, database)
	before, err := RowSecurityIssueNamesDownSQL(RowSecurityClasses)
	if err != nil {
		t.Fatal(err)
	}
	migration, err := RowSecurityIssueNamesSQL(RowSecurityClasses)
	if err != nil {
		t.Fatal(err)
	}
	stamps, updates, found := strings.Cut(migration, "\nupdate public.")
	if !found {
		t.Fatal("the migration updates no row, so the control has nothing to leave out")
	}
	changeRow(t, database, before)
	contentExec(t, database, `insert into issues (key, project_key, number, title, rank, created_by)
		select 'SEEDA-' || n, 'SEEDA', n, 'An issue', n::text, '{"kind":"user","id":"carol"}' from generate_series(9001, 9004) n`)
	contentExec(t, database, `insert into issue_facts (project_key, issue_key, root_key) values
		('ALPHA', 'SEEDA-9001', 'GONE-1'), ('ALPHA', 'SEEDA-9002', 'SEEDA-9001'), ('ALPHA', 'SEEDA-9004', 'GONE-1')`)
	contentExec(t, database, `insert into issue_filings (project_key, issue_key, filed_at, filer_role, class, filer_issue, root_key) values
		('ALPHA', 'SEEDA-9001', now(), 'implementer', 'out_of_tree', 'GONE-1', 'SEEDA-9001'),
		('ALPHA', 'SEEDA-9002', now(), 'implementer', 'out_of_tree', 'SEEDA-9001', 'GONE-1'),
		('ALPHA', 'SEEDA-9003', now(), 'implementer', 'out_of_tree', '', 'SEEDA-9003'),
		('ALPHA', 'SEEDA-9004', now(), 'implementer', 'out_of_tree', 'GONE-1', 'SEEDA-9004')`)
	if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		for _, statement := range []string{
			`set local session_replication_role = replica`,
			`update issue_facts set target_project_keys = null where issue_key = 'SEEDA-9004'`,
			`update issue_filings set target_project_keys = null where issue_key = 'SEEDA-9004'`,
		} {
			if _, err := tx.Exec(t.Context(), statement); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("take the keys of a row away: %v", err)
	}

	// The place of a row in its table tells whether it was stored again.
	rows := func() []string {
		t.Helper()
		return readNames(t, database.Pool, `select 'facts ' || issue_key || ' ' || coalesce(target_project_keys::text, 'unfinished') || ' at ' || ctid::text from issue_facts
			union all
			select 'filing ' || issue_key || ' ' || coalesce(target_project_keys::text, 'unfinished') || ' at ' || ctid::text from issue_filings
			union all
			select 'changes ' || count(*) from delivery_changes_pending`)
	}
	stood := rows()
	if slices.ContainsFunc(stood, func(row string) bool { return strings.Contains(row, NobodyTarget) }) {
		t.Fatalf("the stamps from before mark a row already: %q", stood)
	}
	changeRow(t, database, stamps)
	if held := rows(); !slices.Equal(held, stood) {
		t.Errorf("control: the stamps alone leave %q, want the rows as they stood: %q", held, stood)
	}

	changeRow(t, database, "update public."+updates)
	held := rows()
	for _, nameless := range []string{"facts SEEDA-9001", "filing SEEDA-9001", "filing SEEDA-9002"} {
		at := slices.IndexFunc(held, func(row string) bool { return strings.HasPrefix(row, nameless+" ") })
		if !strings.HasPrefix(held[at], nameless+" {"+NobodyTarget+",SEEDA} at ") {
			t.Errorf("the migration leaves %q, want it finished and marked for naming no issue", held[at])
		}
		held, stood = slices.Delete(held, at, at+1), slices.Delete(stood, at, at+1)
	}
	if !slices.Equal(held, stood) {
		t.Errorf("the migration leaves %q, want the other rows as they stood: %q", held, stood)
	}
}
