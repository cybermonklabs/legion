//go:build testhooks

package store

import (
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
)

const insertCheckInForRowSecurity = `insert into check_ins
	(issue_key, thread_id, owner_login, session_id, prompt, interval_hours, state, anchor_at, created_at, updated_at)
	select issue_key, id, 'dave', 'check-in-session', 'Report here', 1, 'active', now(), now(), now()
	from comments where issue_key = 'KEYCASE-2'`

func openCheckInRowSecurityStore(t *testing.T) *Store {
	t.Helper()
	database := openTestStore(t)
	facts.LoadHandWrittenRows(t, database.Pool)
	seedContentProjects(t, database)
	changeRow(t, database, `update projects set visibility = 'private', owner = 'dave' where key = 'SEEDB'`)
	changeRow(t, database, `insert into comments (issue_key, author, body)
		values ('KEYCASE-2', '{"kind":"user","id":"dave"}', 'A check-in thread')`)
	return database
}

func TestCheckInRowSecurityHidesTheIssueFromAnOutsider(t *testing.T) {
	t.Parallel()
	database := openCheckInRowSecurityStore(t)
	contentExec(t, database, insertCheckInForRowSecurity)
	for _, test := range []struct {
		name   string
		viewer Viewer
		want   int
	}{
		{"limited outsider", Viewer{Person: "carol", Sees: []string{"SEEDA"}}, 0},
		{"member", Viewer{Person: "dave", Sees: []string{"SEEDB"}, Open: true}, 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			readAsTextSearcher(t, database, test.viewer, func(tx pgx.Tx) {
				var got int
				if err := tx.QueryRow(t.Context(), `select count(*) from check_ins where issue_key = 'KEYCASE-2'`).Scan(&got); err != nil {
					t.Fatal(err)
				}
				if got != test.want {
					t.Errorf("dispatch_app reads %d check-ins for KEYCASE-2, want %d", got, test.want)
				}
			})
		})
	}
}

func TestCheckInRowSecurityStampsInsertsFromBothRequestRoles(t *testing.T) {
	t.Parallel()
	database := openCheckInRowSecurityStore(t)
	for _, role := range []string{RequestRole, OpenRole} {
		t.Run(role, func(t *testing.T) {
			ctx := t.Context()
			tx, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			if err := SetViewer(ctx, tx, Viewer{Person: "dave", Sees: []string{"SEEDB"}, Open: true}); err != nil {
				t.Fatal(err)
			}
			if _, err := tx.Exec(ctx, "set local role "+role); err != nil {
				t.Fatal(err)
			}
			var project string
			if err := tx.QueryRow(ctx, insertCheckInForRowSecurity+` returning project_key`).Scan(&project); err != nil || project != "SEEDB" {
				t.Fatalf("%s inserts a check-in with project %q (%v), want SEEDB", role, project, err)
			}
		})
	}
}
