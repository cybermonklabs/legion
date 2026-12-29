package store

import (
	"errors"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

func TestTaskStopAttemptRollbackGuardsPendingIntentAndReapplies(t *testing.T) {
	t.Parallel()
	const version = 20261229102102
	through := migrationsThrough(t, version)
	var migration pgmigrate.Migration
	for _, candidate := range shippedMigrations(t) {
		if candidate.Version == version {
			migration = candidate
			break
		}
	}
	if migration.Version != version || migration.Down == "" {
		t.Fatalf("missing down file for migration %d", version)
	}
	for _, tc := range []struct {
		name    string
		ended   bool
		retired bool
	}{
		{name: "pending-live"},
		{name: "pending-stored-end", ended: true},
		{name: "settled-reapplies", ended: true, retired: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			db := openMigratedTestStore(t, version)
			execFixture(t, ctx, db, "seed a direct stop slot", `
				insert into projects (key, name, default_assignee) values ('STOP', 'Stopped', 'alice@example.com');
				insert into issues (key, project_key, number, title, created_by, rank)
				values ('STOP-1', 'STOP', 1, 'Stopped task', '{"kind":"user","id":"alice"}', 'V');
				insert into workflow_task_slots (issue_key, task_key, task_id, attempt, stopped_attempt, closed_at, release_id)
				values ('STOP-1', 'work', 'work', '00000000-0000-4000-8000-0000000000a1',
					'00000000-0000-4000-8000-0000000000a1', now(), gen_random_uuid());
				insert into workflow_task_attempts (issue_key, id, task_key, task_id, team_run, team_project, plan_id, plan_version, task)
				values ('STOP-1', '00000000-0000-4000-8000-0000000000a1', 'work', 'work', gen_random_uuid(), 'STOP', 'plan', 1, '{}');`)
			execFixture(t, ctx, db, "seed the exact launch", `
				insert into workflow_run_launches (issue_key, run_id, launch, task, kind, place, start_no, session, binding_id, ended_at, retired, end_result)
				values ('STOP-1', '00000000-0000-4000-8000-0000000000a1', 1, 'work', 'task', 0, 1,
					'session-stop-rollback', gen_random_uuid(), case when $1::boolean then now() end, $2::boolean,
					case when $2::boolean then 'stopped' end)`, tc.ended, tc.retired)
			read := func(stage string, want bool) {
				t.Helper()
				var column, versionRecorded bool
				if err := db.Pool.QueryRow(ctx, `select
					exists (select 1 from information_schema.columns where table_schema = 'public' and table_name = 'workflow_task_slots' and column_name = 'stopped_attempt'),
					exists (select 1 from schema_migrations where version = $1)`, version).Scan(&column, &versionRecorded); err != nil {
					t.Fatalf("%s: read schema and migration identity: %v", stage, err)
				}
				if column != want || versionRecorded != want {
					t.Fatalf("%s: marker column = %t, migration identity = %t, want both %t", stage, column, versionRecorded, want)
				}
			}
			read("before rollback", true)
			_, downErr := db.Pool.Exec(ctx, migration.Down)
			if !tc.retired {
				var pgErr *pgconn.PgError
				if !errors.As(downErr, &pgErr) || pgErr.Code != pgerrcode.ObjectNotInPrerequisiteState {
					t.Fatalf("rollback with unresolved intent = %v, want a prerequisite-state refusal", downErr)
				}
				read("after refused rollback", true)
				var stillMarked bool
				if err := db.Pool.QueryRow(ctx, `select coalesce(stopped_attempt = attempt, false)
					from workflow_task_slots where issue_key = 'STOP-1' and task_key = 'work'`).Scan(&stillMarked); err != nil || !stillMarked {
					t.Fatalf("refused rollback lost the pending stop marker: %t, %v", stillMarked, err)
				}
				return
			}
			if downErr != nil {
				t.Fatalf("rollback after retirement: %v", downErr)
			}
			read("after successful rollback", false)
			if err := db.migrate(ctx, through); err != nil {
				t.Fatalf("reapply stop migration through the runner: %v", err)
			}
			read("after reapply", true)
			var keptResult, markerCleared bool
			if err := db.Pool.QueryRow(ctx, `select l.retired and l.end_result = 'stopped' and l.ended_at is not null, s.stopped_attempt is null
				from workflow_task_slots s join workflow_run_launches l on l.issue_key = s.issue_key and l.run_id = s.attempt
				where s.issue_key = 'STOP-1' and s.task_key = 'work' and l.launch = 1`).Scan(&keptResult, &markerCleared); err != nil || !keptResult || !markerCleared {
				t.Fatalf("reapply: original stopped result = %t, new marker clear = %t, error = %v", keptResult, markerCleared, err)
			}
		})
	}
}
