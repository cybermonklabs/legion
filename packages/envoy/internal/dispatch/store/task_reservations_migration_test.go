package store

import (
	"errors"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

func TestTaskReservationsMigrationKeepsOneHolderPerSourceBlock(t *testing.T) {
	t.Parallel()
	const version = 20261222041003
	ctx := t.Context()
	st := openMigratedTestStore(t, version-1)
	if _, err := st.Pool.Exec(ctx, `
		insert into projects (key, name, default_assignee) values ('TSK', 'Tasks', 'alice@example.test');
		insert into issues (key, project_key, number, title, created_by, rank)
		values ('TSK-1', 'TSK', 1, 'Original tasks', '{"kind":"user","id":"alice"}', 'U'),
		       ('TSK-2', 'TSK', 2, 'Other tasks', '{"kind":"user","id":"alice"}', 'V');
	`); err != nil {
		t.Fatal(err)
	}
	migrateThrough(t, st, version)
	const operation = "b0b9c33b-5a5b-462e-b785-6a4225da2ee0"
	const otherOperation = "d668413b-1dcd-4ff4-b571-ce7c186428b3"
	const nextOperation = "96528b49-8daf-4a2c-98b9-e45fc827b89e"
	const competingOperation = "39b4c28e-fe19-4bc1-be4f-863223b31ad2"
	const register = `insert into task_reservation_operations (operation, issue_key, generation, tree, session, block_ids)
		values ($1, $2, $3, 'TSK-3', 'ses-architect', $4)`
	for _, row := range []struct {
		operation, issue string
		generation       int
		blocks           []string
	}{
		{operation, "TSK-1", 1, []string{"b-build", "b-test"}},
		{otherOperation, "TSK-2", 1, []string{"b-build"}},
		{nextOperation, "TSK-1", 2, []string{"b-build"}},
		{competingOperation, "TSK-1", 1, []string{"b-build"}},
	} {
		if _, err := st.Pool.Exec(ctx, register, row.operation, row.issue, row.generation, row.blocks); err != nil {
			t.Fatalf("register operation %s: %v", row.operation, err)
		}
	}
	const insert = `insert into task_reservations (issue_key, block_id, operation, generation, tree, session)
		values ($1, $2, $3, $4, 'TSK-3', 'ses-architect')`
	for _, row := range []struct {
		issue, block, operation string
		generation              int
	}{
		{"TSK-1", "b-build", operation, 1},
		{"TSK-1", "b-test", operation, 1},
		{"TSK-2", "b-build", otherOperation, 1},
		{"TSK-1", "b-build", nextOperation, 2},
	} {
		if _, err := st.Pool.Exec(ctx, insert, row.issue, row.block, row.operation, row.generation); err != nil {
			t.Fatalf("reserve %s#%s: %v", row.issue, row.block, err)
		}
	}
	_, err := st.Pool.Exec(ctx, insert, "TSK-1", "b-build", competingOperation, 1)
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "23505" {
		t.Fatalf("another operation on the same block and generation returned %v, want a unique constraint violation", err)
	}
}
