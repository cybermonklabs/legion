package readiness_test

import (
	"context"
	"crypto/rand"
	"fmt"
	"io/fs"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/readiness"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	attemptKeysDDLVersion = 20261229120045
	attemptKeysDDL        = "20261229120045_workflow_task_attempt_keys"
	attemptKeysFill       = "20261229120112_workflow_task_attempt_keys_backfill"
	attemptKeysMigrator   = "attempt-keys-backfill"
	attemptKeysSource     = "public.workflow_task_attempts"
	attemptKeysProjection = "public.workflow_task_attempt_keys"
	attemptKeysRelease    = "attempt-keys-upgrade"
)

const (
	insertOldAttempt = `insert into public.workflow_task_attempts
		(issue_key, id, task_id, task_key, started_at, plan_id, team_project, team_run, plan_version, task)
		values ($1, $2::text::uuid, $3, $4, $5, $6, $7, gen_random_uuid(), 1, '{}'::jsonb)`
	updateOldAttempt = `update public.workflow_task_attempts
		set task_id = $3, task_key = $4, started_at = $5, plan_id = $6, team_project = $7
		where issue_key = $1 and id = $2::text::uuid`
	deleteOldAttempt = `delete from public.workflow_task_attempts where issue_key = $1 and id = $2::text::uuid`
)

type attemptKeyRow struct {
	IssueKey, ID, TaskID, TaskKey string
	StartedAt                     time.Time
	PlanID, TeamProject           string
}

func newAttemptKeyRow(n int, taskID, taskKey string) attemptKeyRow {
	return attemptKeyRow{
		IssueKey: "SYN-1", ID: fmt.Sprintf("00000000-0000-4000-8000-%012d", n),
		TaskID: taskID, TaskKey: taskKey, StartedAt: time.Date(2026, 1, 1, 0, 0, n, 0, time.UTC),
		PlanID: "00000000-0000-4000-8000-000000000101", TeamProject: "TEAM",
	}
}

func (r attemptKeyRow) args() []any {
	return []any{r.IssueKey, r.ID, r.TaskID, r.TaskKey, r.StartedAt, r.PlanID, r.TeamProject}
}

func TestNativeAttemptKeysUpgrade(t *testing.T) {
	t.Parallel()
	t.Run("upgrade and rollback beside old writes", func(t *testing.T) {
		t.Parallel()
		admin, old, migrator, canReplicate := openAttemptKeysUpgrade(t)
		ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
		defer cancel()

		var longKey string
		if err := old.Pool.QueryRow(ctx, `select left('generated/retro/1/' || string_agg(md5(n::text), '' order by n), 2630)
			from generate_series(1, 100) as n`).Scan(&longKey); err != nil || len(longKey) != 2630 {
			t.Fatalf("generate long attempt key: %d bytes, %v", len(longKey), err)
		}
		first := newAttemptKeyRow(1, "original-task", "original-key")
		historical := newAttemptKeyRow(2, longKey, longKey)
		later := newAttemptKeyRow(3, "later-task", "later-key")
		deleteFirst := newAttemptKeyRow(4, "delete-first", "original-key")
		deleteLater := newAttemptKeyRow(5, "delete-later", "later-key")
		live := newAttemptKeyRow(6, longKey, longKey)
		seedAttemptKeySlots(t, ctx, admin, "SYN-1", first.TaskKey, historical.TaskKey, later.TaskKey, "updated-key")
		seedAttemptKeySlots(t, ctx, admin, "SYN-2", live.TaskKey)
		for _, row := range []attemptKeyRow{first, historical, later, deleteFirst, deleteLater} {
			attemptKeyWrite(t, ctx, old.Pool, insertOldAttempt, row.args()...)
		}
		requireAttemptKeyRows(t, ctx, old.Pool, attemptKeysSource, first, historical, later, deleteFirst, deleteLater)
		requireAttemptKeyReadiness(t, ctx, old, "migration "+attemptKeysDDL, "migration "+attemptKeysFill)
		migrateAttemptKeysDDL(t, ctx, migrator)
		attemptKeyWrite(t, ctx, old.Pool, insertOldAttempt, live.args()...)
		requireAttemptKeyRows(t, ctx, old.Pool, attemptKeysProjection, live)
		requireAttemptKeyReadiness(t, ctx, old, "migration "+attemptKeysFill)

		exec(t, old, attemptKeyGateFunction+fmt.Sprintf(`
			create trigger attempt_keys_before_scan before insert on public.workflow_task_attempt_keys
				for each statement execute function public.hold_attempt_keys_fill('1');
			create trigger attempt_keys_before_first before insert on public.workflow_task_attempt_keys
				for each row when (new.id = '%s') execute function public.hold_attempt_keys_fill('2');
			create trigger attempt_keys_after_insert after insert on public.workflow_task_attempt_keys
				for each statement execute function public.hold_attempt_keys_fill('3')`, first.ID))
		beforeScan := holdAttemptKeyGate(t, ctx, old, 1)
		beforeFirst := holdAttemptKeyGate(t, ctx, old, 2)
		afterInsert := holdAttemptKeyGate(t, ctx, old, 3)
		filled := startAttemptKeyCall(t, ctx, migrator.MigrateForServing)
		migratorPID := waitForAttemptKeyFill(t, ctx, old, beforeScan, filled)
		attemptKeyWrite(t, ctx, old.Pool, deleteOldAttempt, deleteFirst.IssueKey, deleteFirst.ID)
		commitAttemptKeyTx(t, ctx, beforeScan)

		requireAttemptKeyWait(t, beforeFirst, migratorPID, filled)
		first.TaskID, first.TaskKey, first.TeamProject = "updated-task", "updated-key", "OTHER"
		first.StartedAt = first.StartedAt.Add(time.Hour)
		first.PlanID = "00000000-0000-4000-8000-000000000102"
		attemptKeyWrite(t, ctx, old.Pool, updateOldAttempt, first.args()...)
		requireAttemptKeyRows(t, ctx, old.Pool, attemptKeysProjection, first, live)
		commitAttemptKeyTx(t, ctx, beforeFirst)

		requireAttemptKeyWait(t, afterInsert, migratorPID, filled)
		requireAttemptKeyReadiness(t, ctx, old, "migration "+attemptKeysFill)
		requireAttemptKeyRows(t, ctx, old.Pool, attemptKeysProjection, first, live)
		later.PlanID = ""
		updatePID, updated := startAttemptKeyWrite(t, ctx, old, updateOldAttempt, later.args()...)
		deletePID, deleted := startAttemptKeyWrite(t, ctx, old, deleteOldAttempt, deleteLater.IssueKey, deleteLater.ID)
		for _, waiter := range []struct {
			pid  uint32
			done <-chan error
		}{{updatePID, updated}, {deletePID, deleted}} {
			if err, early := storetest.WaitForQueuedBehindBackend(t, old, migratorPID, waiter.pid, waiter.done); early {
				t.Fatalf("old writer %d finished before waiting for the backfill: %v", waiter.pid, err)
			}
		}
		commitAttemptKeyTx(t, ctx, afterInsert)
		awaitAttemptKeyCall(t, ctx, "backfill", filled)
		awaitAttemptKeyCall(t, ctx, "old update", updated)
		awaitAttemptKeyCall(t, ctx, "old delete", deleted)
		requireAttemptKeyReadiness(t, ctx, old)
		for _, table := range []string{attemptKeysSource, attemptKeysProjection} {
			requireAttemptKeyRows(t, ctx, old.Pool, table, first, historical, later, live)
		}

		for _, planID := range []string{"00000000-0000-4000-8000-000000000103", ""} {
			later.PlanID = planID
			attemptKeyWrite(t, ctx, old.Pool, `update public.workflow_task_attempts set plan_id = $3
				where issue_key = $1 and id = $2::text::uuid`, later.IssueKey, later.ID, later.PlanID)
			requireAttemptKeyRows(t, ctx, old.Pool, attemptKeysProjection, first, historical, later, live)
		}
		if canReplicate {
			replica := newAttemptKeyRow(7, "replica-task", "original-key")
			tx := beginAttemptKeyTx(t, ctx, old)
			if _, err := tx.Exec(ctx, `set local session_replication_role = replica`); err != nil {
				t.Fatal(err)
			}
			attemptKeyWrite(t, ctx, tx, insertOldAttempt, replica.args()...)
			commitAttemptKeyTx(t, ctx, tx)
			requireAttemptKeyRows(t, ctx, old.Pool, attemptKeysProjection, first, historical, later, live, replica)
			tx = beginAttemptKeyTx(t, ctx, old)
			if _, err := tx.Exec(ctx, `set local session_replication_role = replica`); err != nil {
				t.Fatal(err)
			}
			attemptKeyWrite(t, ctx, tx, deleteOldAttempt, replica.IssueKey, replica.ID)
			commitAttemptKeyTx(t, ctx, tx)
			requireAttemptKeyRows(t, ctx, old.Pool, attemptKeysProjection, first, historical, later, live)
		} else {
			t.Log("fixture login cannot set session_replication_role")
		}
		oldIssue, oldID := live.IssueKey, live.ID
		live.IssueKey, live.ID = "SYN-2", "00000000-0000-4000-8000-000000000106"
		attemptKeyWrite(t, ctx, old.Pool, `update public.workflow_task_attempts set issue_key = $3, id = $4::text::uuid
			where issue_key = $1 and id = $2::text::uuid`, oldIssue, oldID, live.IssueKey, live.ID)
		requireAttemptKeyRows(t, ctx, old.Pool, attemptKeysProjection, first, historical, later, live)

		rollBackAttemptKeyMigration(t, ctx, old, attemptKeysFill)
		requireAttemptKeyReadiness(t, ctx, old, "migration "+attemptKeysFill)
		requireAttemptKeyRows(t, ctx, old.Pool, attemptKeysProjection, first, historical, later, live)
		rollBackAttemptKeyMigration(t, ctx, old, attemptKeysDDL)
		requireAttemptKeyReadiness(t, ctx, old, "migration "+attemptKeysDDL, "migration "+attemptKeysFill)
		var removed bool
		if err := old.Pool.QueryRow(ctx, `select to_regclass('public.workflow_task_attempt_keys') is null
			and to_regprocedure('public.workflow_task_attempt_keys_write()') is null`).Scan(&removed); err != nil || !removed {
			t.Fatalf("projection objects removed after rollback: %t, %v", removed, err)
		}
		requireAttemptKeyRows(t, ctx, old.Pool, attemptKeysSource, first, historical, later, live)
		attemptKeyWrite(t, ctx, old.Pool, insertOldAttempt, deleteFirst.args()...)
		live.TeamProject = "OTHER"
		attemptKeyWrite(t, ctx, old.Pool, updateOldAttempt, live.args()...)
		attemptKeyWrite(t, ctx, old.Pool, deleteOldAttempt, deleteFirst.IssueKey, deleteFirst.ID)
		requireAttemptKeyRows(t, ctx, old.Pool, attemptKeysSource, first, historical, later, live)
	})

	t.Run("fill waits for an open writer on the same key", func(t *testing.T) {
		t.Parallel()
		admin, old, migrator, _ := openAttemptKeysUpgrade(t)
		ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
		defer cancel()
		row := newAttemptKeyRow(1, "old-task", "slot-key")
		seedAttemptKeySlots(t, ctx, admin, "SYN-1", row.TaskKey)
		attemptKeyWrite(t, ctx, old.Pool, insertOldAttempt, row.args()...)
		migrateAttemptKeysDDL(t, ctx, migrator)
		exec(t, old, attemptKeyGateFunction+`
			create trigger attempt_keys_before_insert before insert on public.workflow_task_attempt_keys
				for each row execute function public.hold_attempt_keys_fill('1')`)
		beforeInsert := holdAttemptKeyGate(t, ctx, old, 1)
		filled := startAttemptKeyCall(t, ctx, migrator.MigrateForServing)
		migratorPID := waitForAttemptKeyFill(t, ctx, old, beforeInsert, filled)
		writer := beginAttemptKeyTx(t, ctx, old)
		row.TaskID, row.TeamProject = "new-task", "OTHER"
		attemptKeyWrite(t, ctx, writer, updateOldAttempt, row.args()...)
		commitAttemptKeyTx(t, ctx, beforeInsert)
		requireAttemptKeyWait(t, writer, migratorPID, filled)
		commitAttemptKeyTx(t, ctx, writer)
		awaitAttemptKeyCall(t, ctx, "backfill", filled)
		requireAttemptKeyRows(t, ctx, old.Pool, attemptKeysSource, row)
		requireAttemptKeyRows(t, ctx, old.Pool, attemptKeysProjection, row)
	})
}

const attemptKeyGateFunction = `
	create function public.hold_attempt_keys_fill() returns trigger language plpgsql as $$
	begin
		if current_setting('application_name') = '` + attemptKeysMigrator + `' then
			perform pg_advisory_xact_lock(tg_argv[0]::bigint);
		end if;
		if tg_level = 'ROW' then
			return new;
		end if;
		return null;
	end $$;`

func openAttemptKeysUpgrade(t *testing.T) (admin, old, migrator *store.Store, canReplicate bool) {
	t.Helper()
	versions, err := store.EmbeddedVersions()
	if err != nil {
		t.Fatal(err)
	}
	var before int
	for _, migration := range versions {
		if migration.Version < attemptKeysDDLVersion {
			before = max(before, migration.Version)
		}
	}
	admin = storetest.OpenFrom(t, "before native attempt keys", func(dsn string) error {
		ctx, cancel := context.WithTimeout(t.Context(), 40*time.Second)
		defer cancel()
		database, err := store.Open(ctx, dsn)
		if err != nil {
			return err
		}
		defer database.Pool.Close()
		return database.MigrateThrough(ctx, before)
	})
	login := admin.Pool.Config().ConnConfig.Database
	role := pgx.Identifier{login}.Sanitize()
	password := rand.Text()
	exec(t, admin, "create role "+role+" login nosuperuser nocreaterole password '"+password+"'")
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), 5*time.Second)
		defer cancel()
		if _, err := admin.Pool.Exec(ctx, "alter schema public owner to current_user; drop owned by "+role+" cascade; drop role "+role); err != nil {
			t.Errorf("drop fixture login %s: %v", role, err)
		}
	})
	exec(t, admin, fmt.Sprintf(`
		alter schema public owner to %[1]s;
		alter table public.schema_migrations owner to %[1]s;
		alter table public.workflow_task_attempts owner to %[1]s;
		grant select on public.projects, public.release_pass_receipts, public.workflow_step_fill to %[1]s`, role))
	exec(t, admin, `
		insert into public.projects (key, name, default_assignee) values ('SYN', 'Synthetic', 'owner');
		insert into public.issues (key, project_key, number, title, created_by, rank)
			values ('SYN-1', 'SYN', 1, 'First issue', '{"kind":"session","id":"older"}', 'U'),
			       ('SYN-2', 'SYN', 2, 'Second issue', '{"kind":"session","id":"older"}', 'V')`)
	for _, pass := range []string{readiness.PassIssueLastEventFill, readiness.PassVersionCountsFill, readiness.PassDecisionsPhase1} {
		if err := readiness.RecordPassReceipt(t.Context(), admin.Pool, pass, attemptKeysRelease); err != nil {
			t.Fatal(err)
		}
	}
	if err := admin.FillWorkflowStepOrder(t.Context()); err != nil {
		t.Fatal(err)
	}
	var canGrantReplica bool
	if err := admin.Pool.QueryRow(t.Context(), `select has_parameter_privilege('session_replication_role', 'SET WITH GRANT OPTION')`).Scan(&canGrantReplica); err != nil {
		t.Fatal(err)
	}
	if canGrantReplica {
		exec(t, admin, "grant set on parameter session_replication_role to "+role)
	}
	open := func(application string) *store.Store {
		return storetest.Reopened(t, admin, func(config *pgxpool.Config) {
			config.ConnConfig.User = login
			config.ConnConfig.Password = password
			config.ConnConfig.RuntimeParams["application_name"] = application
		})
	}
	old, migrator = open("attempt-keys-old-writer"), open(attemptKeysMigrator)
	var usingLogin bool
	if err := old.Pool.QueryRow(t.Context(), `select current_user = $1::text and session_user = $1::text,
		has_parameter_privilege('session_replication_role', 'SET')`, login).Scan(&usingLogin, &canReplicate); err != nil || !usingLogin {
		t.Fatalf("open the upgrade fixture as its owner %s: connected as requested = %t, %v", role, usingLogin, err)
	}
	return admin, old, migrator, canReplicate
}

func seedAttemptKeySlots(t *testing.T, ctx context.Context, admin *store.Store, issue string, keys ...string) {
	t.Helper()
	if _, err := admin.Pool.Exec(ctx, `insert into public.workflow_task_slots (issue_key, task_key, task_id)
		select $1, key, key from unnest($2::text[]) as slots(key)`, issue, keys); err != nil {
		t.Fatalf("seed attempt slots: %v", err)
	}
}

func migrateAttemptKeysDDL(t *testing.T, ctx context.Context, migrator *store.Store) {
	t.Helper()
	if err := migrator.MigrateThrough(ctx, attemptKeysDDLVersion); err != nil {
		t.Fatalf("install attempt key projection: %v", err)
	}
}

func requireAttemptKeyReadiness(t *testing.T, ctx context.Context, old *store.Store, want ...string) {
	t.Helper()
	report, err := readiness.Check(ctx, old.Pool, readiness.Build{ReleaseBuild: attemptKeysRelease})
	if err != nil || !slices.Equal(report.Missing, want) || report.Ready() != (len(want) == 0) {
		t.Fatalf("readiness missing %q, want %q: %v", report.Missing, want, err)
	}
}

func requireAttemptKeyRows(t *testing.T, ctx context.Context, q store.Queryer, table string, want ...attemptKeyRow) {
	t.Helper()
	rows, err := q.Query(ctx, `select issue_key, id::text, task_id, task_key, started_at, plan_id, team_project
		from `+table+` order by issue_key, id`)
	if err != nil {
		t.Fatalf("read %s: %v", table, err)
	}
	got, err := pgx.CollectRows(rows, pgx.RowToStructByPos[attemptKeyRow])
	if err != nil {
		t.Fatalf("scan %s: %v", table, err)
	}
	for i := range got {
		got[i].StartedAt = got[i].StartedAt.UTC()
	}
	if !slices.Equal(got, want) {
		t.Fatalf("%s rows = %+v, want %+v", table, got, want)
	}
}

type attemptKeyExecer interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
}

func attemptKeyWrite(t *testing.T, ctx context.Context, q attemptKeyExecer, statement string, args ...any) {
	t.Helper()
	if tag, err := q.Exec(ctx, statement, args...); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("legacy write %q affected %d rows: %v", statement, tag.RowsAffected(), err)
	}
}

func beginAttemptKeyTx(t *testing.T, ctx context.Context, database *store.Store) pgx.Tx {
	t.Helper()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), 5*time.Second)
		defer cancel()
		_ = tx.Rollback(ctx)
	})
	return tx
}

func commitAttemptKeyTx(t *testing.T, ctx context.Context, tx pgx.Tx) {
	t.Helper()
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
}

func holdAttemptKeyGate(t *testing.T, ctx context.Context, database *store.Store, gate int64) pgx.Tx {
	t.Helper()
	tx := beginAttemptKeyTx(t, ctx, database)
	if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock($1)`, gate); err != nil {
		t.Fatal(err)
	}
	return tx
}

func waitForAttemptKeyFill(t *testing.T, ctx context.Context, database *store.Store, holder pgx.Tx, done <-chan error) uint32 {
	t.Helper()
	return testwait.UntilBeforeAnswer(t, "the fill to queue behind its first advisory lock", "the serving migrator", done, func() (uint32, bool) {
		var pid uint32
		if err := database.Pool.QueryRow(ctx, `select coalesce((select pid from pg_stat_activity
			where datname = current_database() and application_name = $1 and $2::integer = any(pg_blocking_pids(pid))), 0)`,
			attemptKeysMigrator, holder.Conn().PgConn().PID()).Scan(&pid); err != nil {
			t.Fatalf("read the backfill's blocker: %v", err)
		}
		return pid, pid != 0
	})
}

func requireAttemptKeyWait(t *testing.T, holder pgx.Tx, migratorPID uint32, filled <-chan error) {
	t.Helper()
	if err, early := storetest.WaitForQueuedBehind(t, holder, migratorPID, filled); early {
		t.Fatalf("backfill finished before waiting for backend %d: %v", holder.Conn().PgConn().PID(), err)
	}
}

func startAttemptKeyWrite(t *testing.T, ctx context.Context, database *store.Store, statement string, args ...any) (uint32, <-chan error) {
	t.Helper()
	conn, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	pid := conn.Conn().PgConn().PID()
	return pid, startAttemptKeyCall(t, ctx, func(ctx context.Context) error {
		defer conn.Release()
		tag, err := conn.Exec(ctx, statement, args...)
		if err == nil && tag.RowsAffected() != 1 {
			return fmt.Errorf("affected %d rows, want 1", tag.RowsAffected())
		}
		return err
	})
}

func startAttemptKeyCall(t *testing.T, ctx context.Context, call func(context.Context) error) <-chan error {
	t.Helper()
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	exited := make(chan struct{})
	t.Cleanup(func() {
		cancel()
		select {
		case <-exited:
		case <-time.After(5 * time.Second):
			t.Error("database call did not exit after cancellation")
		}
	})
	go func() {
		defer close(exited)
		done <- call(ctx)
	}()
	return done
}

func awaitAttemptKeyCall(t *testing.T, ctx context.Context, operation string, done <-chan error) {
	t.Helper()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("%s: %v", operation, err)
		}
	case <-ctx.Done():
		t.Fatalf("wait for %s: %v", operation, ctx.Err())
	}
}

func rollBackAttemptKeyMigration(t *testing.T, ctx context.Context, old *store.Store, migration string) {
	t.Helper()
	down, err := fs.ReadFile(store.Migrations(), "migrations/"+migration+".down.sql")
	if err != nil {
		t.Fatal(err)
	}
	if err := pgx.BeginFunc(ctx, old.Pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, string(down))
		return err
	}); err != nil {
		t.Fatalf("roll back %s: %v", migration, err)
	}
}
