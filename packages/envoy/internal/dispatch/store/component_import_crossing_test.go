package store

import (
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testwait"
)

// TestAnArchitectureImportPassesANewIssueThatLinksItsComponents crosses an import, which deletes every component of its
// source and stores it again, with an issue that links two of them. If a stamp locked the component that it names, the
// issue would hold one component and wait for the other, which the import has deleted while it waits for the first.
func TestAnArchitectureImportPassesANewIssueThatLinksItsComponents(t *testing.T) {
	t.Parallel()
	const (
		link = `insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
			values ('issue', 'BETA-1', 'touches', 'component', $1, now(), '{"kind":"user","id":"carol"}', 0)`
		importComponents = `insert into components (project_key, id, title, prose, snapshot_id, source_id)
			select 'ALPHA', named.id, named.id, '', snapshot.id, source.id
			from unnest('{api,web}'::text[]) named(id), architecture_snapshots snapshot, architecture_sources source`
	)
	for _, stamp := range []struct {
		name  string
		locks bool
	}{
		{"as the migrations install the stamp", false},
		{"with a stamp that locks the component that it names", true},
	} {
		t.Run(stamp.name, func(t *testing.T) {
			t.Parallel()
			ctx, database := testwait.Context(t), openTestStore(t)
			if stamp.locks {
				classes := graphPropagationClasses()
				components := classes["components"]
				components.FixedKeys, components.StoredAgain = "", false
				classes["components"] = components
				installPropagation(t, database, classes, "graph_tuples")
			}
			changeRow(t, database, `insert into projects (key, name, default_assignee) values ('ALPHA', 'Alpha', 'carol'), ('BETA', 'Beta', 'carol')`)
			changeRow(t, database, `insert into architecture_sources (project_key, repo, branch, installation_id, created_by)
				values ('ALPHA', 'acme/app', 'main', 1, '{"kind":"user","id":"carol"}')`)
			changeRow(t, database, `insert into architecture_snapshots (project_key, commit, files) values ('ALPHA', 'c1', '{}')`)
			changeRow(t, database, importComponents)

			issue, issuePID := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
			if _, err := issue.Exec(ctx, `insert into issues (key, project_key, number, title, created_by, rank)
				values ('BETA-1', 'BETA', 1, 'An issue', '{"kind":"user","id":"carol"}', 'U')`); err != nil {
				t.Fatal(err)
			}
			if _, err := issue.Exec(ctx, link, "ALPHA/web"); err != nil {
				t.Fatal(err)
			}
			imported, importPID := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
			deleted := startRowSecurityStatement(t, ctx, imported, `delete from components where project_key = 'ALPHA'`)
			deleteErr, passed := awaitBlockedBy(t, database, issuePID, importPID, deleted)
			linked := startRowSecurityStatement(t, ctx, issue, link, "ALPHA/api")
			linkErr := testwait.Receive(t, "the issue's second link", linked)
			if !passed {
				if linkErr == nil {
					if err := issue.Commit(ctx); err != nil {
						t.Fatal(err)
					}
				} else if err := issue.Rollback(ctx); err != nil {
					t.Fatal(err)
				}
				deleteErr = testwait.Receive(t, "the import's delete", deleted)
			}
			if stamp.locks {
				deadlock := ReadSQLState(linkErr).Is(pgerrcode.DeadlockDetected) || ReadSQLState(deleteErr).Is(pgerrcode.DeadlockDetected)
				if passed || !deadlock {
					t.Fatalf("the delete passed the issue: %t, delete=%v link=%v; want a wait and SQLSTATE %s", passed, deleteErr, linkErr, pgerrcode.DeadlockDetected)
				}
				return
			}
			if !passed || deleteErr != nil || linkErr != nil {
				t.Fatalf("the delete passed the issue: %t, delete=%v link=%v; want neither to wait or fail", passed, deleteErr, linkErr)
			}
			if err := issue.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			if _, err := imported.Exec(ctx, importComponents); err != nil {
				t.Fatal(err)
			}
			if err := imported.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			var held int
			if err := database.Pool.QueryRow(ctx, `select count(*) from graph_tuples where from_id = 'BETA-1' and target_project_keys @> '{ALPHA}'`).Scan(&held); err != nil {
				t.Fatal(err)
			}
			if held != 2 {
				t.Errorf("%d of the issue's 2 links ask for the project of their component", held)
			}
		})
	}
}
