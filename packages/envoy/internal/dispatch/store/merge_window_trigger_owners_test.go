//go:build testhooks

package store

import (
	"testing"

	"github.com/jackc/pgx/v5"
)

func mergeWindowChanges(t *testing.T, tx pgx.Tx) string {
	t.Helper()
	var stored string
	if err := tx.QueryRow(t.Context(), `select coalesce(string_agg(kind || ':' || issue, ' ' order by kind), '')
		from merge_window_dispatch_changes`).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	return stored
}

func TestARequestsWriteTellsTheMergeWindowOfAChangeThroughAClosedTable(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedQueueRows(t, database)
	const watched = `insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ('acme/widgets', 'main', 'base', '{}', now())`
	for _, test := range []queueWrite{
		{name: "an issue's new rank", function: "merge_window_event_rows()", stored: "rank:CORE-1",
			write: `insert into events (issue_key, seq, type, actor, payload, notify)
				values ('CORE-1', 9001, 'issue.updated', '@alice', '{"changed": ["rank"]}', false)`},
		{name: "an issue's recorded result", function: "merge_window_event_rows()", stored: "result:CORE-1",
			write: `insert into events (issue_key, seq, type, actor, payload, notify)
				values ('CORE-1', 9002, 'result.recorded', '@alice', '{"issue": "CORE-1"}', false)`},
		{name: "an issue's new link", function: "merge_window_event_rows()", stored: "issue_link:CORE-1",
			write: `insert into events (issue_key, seq, type, actor, payload, notify)
				values ('CORE-1', 9003, 'issue.updated', '@alice', '{"changed": ["external_links"]}', false)`},
		{name: "a design gate", function: "merge_window_design_gate_rows()", stored: "design_gate:CORE-1",
			write: `insert into design_gate_changes (issue) values ('CORE-1')`},
	} {
		t.Run(test.name, func(t *testing.T) {
			inQueueTx(t, database, watched, func(tx pgx.Tx) {
				queueRequest(t, tx)
				queueExec(t, tx, test.write)
				queueExec(t, tx, "reset role")
				if stored := mergeWindowChanges(t, tx); stored != test.stored {
					t.Errorf("the write notes %q for the merge window, want %q", stored, test.stored)
				}
			})
			inQueueTx(t, database, watched, func(tx pgx.Tx) {
				queueExec(t, tx, "alter function public."+test.function+" security invoker")
				queueRequest(t, tx)
				_, err := tx.Exec(t.Context(), queueSQL(test.write))
				wantInsufficientPrivilege(t, "the write while "+test.function+" has the rights of its caller", err)
			})
			if callers := readNames(t, database.Pool, `select login from unnest(array['dispatch_app', 'dispatch_row_limited', 'dispatch_reader', 'public']) login
				where has_function_privilege(login, 'public.`+test.function+`', 'execute')`); len(callers) != 0 {
				t.Errorf("%v may call %s, and only its trigger should", callers, test.function)
			}
		})
	}
}
