//go:build testhooks

package readiness_test

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/readiness"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	attemptKeysDDLVersion = 20261229120045
	attemptKeysDDL        = "20261229120045_workflow_task_attempt_keys"
	attemptKeysPass       = "pass workflow-task-attempt-keys-fill"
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
	rekeyOldAttempt = `update public.workflow_task_attempts set issue_key = $3, id = $4::text::uuid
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
		PlanID: fmt.Sprintf("00000000-0000-4000-8000-%012d", n+1000), TeamProject: fmt.Sprintf("TEAM-%d", n),
	}
}

func (r attemptKeyRow) args() []any {
	return []any{r.IssueKey, r.ID, r.TaskID, r.TaskKey, r.StartedAt, r.PlanID, r.TeamProject}
}

func TestNativeAttemptKeysUpgrade(t *testing.T) {
	t.Parallel()
	t.Run("upgrade replica restore and rollback", func(t *testing.T) {
		t.Parallel()
		admin, old, migrator := openAttemptKeysUpgrade(t)
		ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
		defer cancel()

		var longKey string
		if err := old.Pool.QueryRow(ctx, `select left('generated/retro/1/' || string_agg(md5(n::text), '' order by n), 2630)
			from generate_series(1, 100) as n`).Scan(&longKey); err != nil || len(longKey) != 2630 {
			t.Fatalf("generate long attempt key: %d bytes, %v", len(longKey), err)
		}
		first := newAttemptKeyRow(1, "original-task", "original-key")
		historical := newAttemptKeyRow(2, "historical-"+longKey, longKey)
		later := newAttemptKeyRow(3, "later-task", "later-key")
		live := newAttemptKeyRow(4, "live-"+longKey, longKey)
		seedAttemptKeySlots(t, ctx, admin, "SYN-1", first.TaskKey, historical.TaskKey, later.TaskKey, "replica-key", "updated-replica-key")
		seedAttemptKeySlots(t, ctx, admin, "SYN-2", live.TaskKey, "updated-replica-key")
		for _, row := range []attemptKeyRow{first, historical, later} {
			attemptKeyWrite(t, ctx, old.Pool, insertOldAttempt, row.args()...)
		}
		requireAttemptKeyRows(t, ctx, old.Pool, attemptKeysSource, first, historical, later)
		_, upgrade := attemptKeysMigrations(t)
		requireAttemptKeyReadiness(t, ctx, old, append(upgrade, attemptKeysPass)...)
		migrateAttemptKeysDDL(t, ctx, migrator)
		requireAttemptKeyProgress(t, ctx, old, "", "", "", "", false)
		requireAttemptKeyReadiness(t, ctx, old, attemptKeysPass)
		attemptKeyWrite(t, ctx, old.Pool, insertOldAttempt, live.args()...)
		requireAttemptKeyRows(t, ctx, old.Pool, attemptKeysProjection, live)
		first.TaskID, first.StartedAt = "updated-first-task", first.StartedAt.Add(time.Hour)
		attemptKeyWrite(t, ctx, old.Pool, updateOldAttempt, first.args()...)

		fillAttemptKeys(t, ctx, migrator)
		requireAttemptKeyProgress(t, ctx, old, live.IssueKey, live.ID, live.IssueKey, live.ID, true)
		requireAttemptKeyReadiness(t, ctx, old)
		for _, planID := range []string{"00000000-0000-4000-8000-000000000103", ""} {
			later.PlanID = planID
			attemptKeyWrite(t, ctx, old.Pool, `update public.workflow_task_attempts set plan_id = $3
				where issue_key = $1 and id = $2::text::uuid`, later.IssueKey, later.ID, later.PlanID)
			requireAttemptKeyParity(t, ctx, old, first, historical, later, live)
		}

		replica := newAttemptKeyRow(7, "replica-task", "replica-key")
		replicaAttemptKeyWrite(t, ctx, admin, old, insertOldAttempt, replica.args()...)
		requireAttemptKeyParity(t, ctx, old, first, historical, later, live, replica)
		replica.TaskID, replica.TaskKey, replica.TeamProject = "updated-replica-task", "updated-replica-key", "UPDATED"
		replica.StartedAt = replica.StartedAt.Add(time.Hour)
		replica.PlanID = "00000000-0000-4000-8000-000000000707"
		replicaAttemptKeyWrite(t, ctx, admin, old, updateOldAttempt, replica.args()...)
		t.Log("replica metadata UPDATE committed")
		requireAttemptKeyParity(t, ctx, old, first, historical, later, live, replica)
		original := replica
		replica.IssueKey, replica.ID = "SYN-2", "00000000-0000-4000-8000-000000000107"
		replicaAttemptKeyWrite(t, ctx, admin, old, rekeyOldAttempt, original.IssueKey, original.ID, replica.IssueKey, replica.ID)
		t.Log("replica composite rekey committed")
		requireAttemptKeyParity(t, ctx, old, first, historical, later, live, replica)
		replicaAttemptKeyWrite(t, ctx, admin, old, deleteOldAttempt, replica.IssueKey, replica.ID)
		requireAttemptKeyParity(t, ctx, old, first, historical, later, live)

		exec(t, old, `alter table public.workflow_task_attempts
			enable trigger workflow_task_attempt_keys_insert,
			enable trigger workflow_task_attempt_keys_update,
			enable trigger workflow_task_attempt_keys_delete`)
		stale := first
		first.TeamProject = "RESTORED"
		replicaAttemptKeyWrite(t, ctx, admin, old, updateOldAttempt, first.args()...)
		replicaAttemptKeyWrite(t, ctx, admin, old, deleteOldAttempt, later.IssueKey, later.ID)
		replicaAttemptKeyWrite(t, ctx, admin, old, insertOldAttempt, replica.args()...)
		requireAttemptKeyRows(t, ctx, old.Pool, attemptKeysSource, first, historical, live, replica)
		requireAttemptKeyRows(t, ctx, old.Pool, attemptKeysProjection, stale, historical, later, live)
		requireAttemptKeyReadiness(t, ctx, old, attemptKeysPass)
		if err := migrator.FillWorkflowTaskAttemptKeys(ctx); err == nil || !strings.Contains(err.Error(), "ENABLE ALWAYS") {
			t.Fatalf("fill with origin-only triggers = %v, want ENABLE ALWAYS refusal", err)
		}

		if err := storetest.RunScript(ctx, old.Pool, `begin;
			set local lock_timeout = '500ms';
			alter table public.workflow_task_attempts enable always trigger workflow_task_attempt_keys_insert;
			alter table public.workflow_task_attempts enable always trigger workflow_task_attempt_keys_update;
			alter table public.workflow_task_attempts enable always trigger workflow_task_attempt_keys_delete;
			truncate public.workflow_task_attempt_keys, public.workflow_task_attempt_keys_fill;
			insert into public.workflow_task_attempt_keys_fill default values;
			commit;`); err != nil {
			t.Fatalf("enable the triggers and empty the projection: %v", err)
		}
		requireAttemptKeyProgress(t, ctx, old, "", "", "", "", false)
		requireAttemptKeyRows(t, ctx, old.Pool, attemptKeysProjection)
		requireAttemptKeyReadiness(t, ctx, old, attemptKeysPass)
		fillAttemptKeys(t, ctx, migrator)
		requireAttemptKeyParity(t, ctx, old, first, historical, live, replica)
		requireAttemptKeyReadiness(t, ctx, old)
		first.TeamProject = "AFTER-REFILL"
		replicaAttemptKeyWrite(t, ctx, admin, old, updateOldAttempt, first.args()...)
		requireAttemptKeyParity(t, ctx, old, first, historical, live, replica)

		rollBackAttemptKeyMigration(t, ctx, old, attemptKeysDDL)
		requireAttemptKeyReadiness(t, ctx, old, "migration "+attemptKeysDDL, attemptKeysPass)
		var removed bool
		if err := old.Pool.QueryRow(ctx, `select to_regclass('public.workflow_task_attempt_keys') is null
			and to_regclass('public.workflow_task_attempt_keys_fill') is null
			and to_regprocedure('public.workflow_task_attempt_keys_write()') is null`).Scan(&removed); err != nil || !removed {
			t.Fatalf("projection objects removed after rollback: %t, %v", removed, err)
		}
		requireAttemptKeyRows(t, ctx, old.Pool, attemptKeysSource, first, historical, live, replica)
		attemptKeyWrite(t, ctx, old.Pool, insertOldAttempt, later.args()...)
		live.TeamProject = "AFTER-ROLLBACK"
		attemptKeyWrite(t, ctx, old.Pool, updateOldAttempt, live.args()...)
		attemptKeyWrite(t, ctx, old.Pool, deleteOldAttempt, later.IssueKey, later.ID)
		requireAttemptKeyRows(t, ctx, old.Pool, attemptKeysSource, first, historical, live, replica)
	})

	for _, test := range []struct {
		name, busyWrite string
		remaining       bool
	}{
		{name: "writer deletes B then A", busyWrite: deleteOldAttempt},
		{name: "busy metadata row survives the retry", busyWrite: `update public.workflow_task_attempts
			set task = '{"note":"busy"}' where issue_key = $1 and id = $2::text::uuid`, remaining: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			admin, old, migrator := openAttemptKeysUpgrade(t)
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			a := newAttemptKeyRow(1, "a", "slot")
			b := newAttemptKeyRow(2, "b", "slot")
			seedAttemptKeySlots(t, ctx, admin, a.IssueKey, a.TaskKey)
			attemptKeyWrite(t, ctx, old.Pool, insertOldAttempt, a.args()...)
			attemptKeyWrite(t, ctx, old.Pool, insertOldAttempt, b.args()...)
			migrateAttemptKeysDDL(t, ctx, migrator)
			writer := beginAttemptKeyTx(t, ctx, old)
			attemptKeyWrite(t, ctx, writer, test.busyWrite, b.IssueKey, b.ID)

			insertStarted := make(chan struct{}, 1)
			trace := &attemptKeyRefusals{
				rolledBack: make(chan *pgconn.PgError, 1),
				beforeQuery: func(_ *pgx.Conn, data pgx.TraceQueryStartData) {
					if strings.HasPrefix(strings.TrimSpace(data.SQL), "insert into public.workflow_task_attempt_keys") {
						select {
						case insertStarted <- struct{}{}:
						default:
						}
					}
				},
			}
			traced := storetest.Reopened(t, migrator, func(config *pgxpool.Config) {
				config.ConnConfig.Tracer = trace
			})
			filled := startAttemptKeyCall(t, ctx, traced.FillWorkflowTaskAttemptKeys)
			writerPID := store.BackendPID(writer)
			refusal := testwait.UntilBeforeAnswer(t, "the busy batch to roll back", "the fill", filled, func() (*pgconn.PgError, bool) {
				var blocked bool
				if err := old.Pool.QueryRow(ctx, `select exists (select from pg_stat_activity
					where datname = current_database() and application_name = $1
					and $2::integer = any(pg_blocking_pids(pid)))`, attemptKeysMigrator, writerPID).Scan(&blocked); err != nil || blocked {
					t.Fatalf("fill must refuse without waiting behind writer %d: blocked=%t, err=%v", writerPID, blocked, err)
				}
				select {
				case <-insertStarted:
					t.Fatal("fill started a projection insert while the writer still held B")
				default:
				}
				select {
				case refusal := <-trace.rolledBack:
					return refusal, true
				default:
					return nil, false
				}
			})
			if !store.ReadSQLState(refusal).Is(pgerrcode.LockNotAvailable) || !strings.HasPrefix(refusal.Message, "could not obtain lock") {
				t.Fatalf("the batch rolled back after %s: %s, want immediate 55P03 refusal", refusal.Code, refusal.Message)
			}
			t.Logf("fill rolled back after %s: %s", refusal.Code, refusal.Message)
			requireAttemptKeyProgress(t, ctx, old, "", "", b.IssueKey, b.ID, false)
			requireAttemptKeyRows(t, ctx, old.Pool, attemptKeysProjection)
			requireAttemptKeyReadiness(t, ctx, old, attemptKeysPass)
			attemptKeyWrite(t, ctx, writer, deleteOldAttempt, a.IssueKey, a.ID)
			commitAttemptKeyTx(t, ctx, writer)
			t.Logf("legacy writer %d committed", writerPID)
			awaitAttemptKeyCall(t, ctx, "backfill", filled)
			if slices.Contains(trace.states, pgerrcode.DeadlockDetected) {
				t.Fatalf("unexpected 40P01 from the fill: SQLSTATEs %v", trace.states)
			}
			if test.remaining {
				requireAttemptKeyParity(t, ctx, old, b)
				requireAttemptKeyProgress(t, ctx, old, b.IssueKey, b.ID, b.IssueKey, b.ID, true)
			} else {
				requireAttemptKeyParity(t, ctx, old)
				requireAttemptKeyProgress(t, ctx, old, "", "", b.IssueKey, b.ID, true)
			}
			requireAttemptKeyReadiness(t, ctx, old)
		})
	}

	t.Run("retries a rekey across its snapshot and a deadlock error", func(t *testing.T) {
		t.Parallel()
		admin, old, migrator := openAttemptKeysUpgrade(t)
		ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
		defer cancel()
		a := newAttemptKeyRow(1, "stable", "slot")
		b := newAttemptKeyRow(2, "rekeyed", "slot")
		seedAttemptKeySlots(t, ctx, admin, a.IssueKey, a.TaskKey)
		seedAttemptKeySlots(t, ctx, admin, "SYN-2", b.TaskKey)
		attemptKeyWrite(t, ctx, old.Pool, insertOldAttempt, a.args()...)
		attemptKeyWrite(t, ctx, old.Pool, insertOldAttempt, b.args()...)
		migrateAttemptKeysDDL(t, ctx, migrator)
		exec(t, old, `create sequence public.attempt_keys_injected_deadlocks;
			create function public.reject_one_attempt_key_batch() returns trigger language plpgsql as $$
			begin
				if current_setting('application_name') <> '`+attemptKeysMigrator+`' then
					return null;
				end if;
				if nextval('public.attempt_keys_injected_deadlocks') = 1 then
					raise exception 'fixture rejected the first projection write' using errcode = 'deadlock_detected';
				end if;
				return null;
			end $$;
			create trigger reject_one_attempt_key_batch before insert on public.workflow_task_attempt_keys
				for each statement execute function public.reject_one_attempt_key_batch()`)
		moved := b
		moved.IssueKey, moved.ID = "SYN-2", "00000000-0000-4000-8000-000000000102"
		rekeyed := false
		trace := &attemptKeyRefusals{beforeQuery: func(_ *pgx.Conn, data pgx.TraceQueryStartData) {
			if !rekeyed && strings.Contains(data.SQL, "from public.workflow_task_attempts where (issue_key, id)") {
				attemptKeyWrite(t, ctx, old.Pool, rekeyOldAttempt, b.IssueKey, b.ID, moved.IssueKey, moved.ID)
				rekeyed = true
			}
		}}
		traced := storetest.Reopened(t, migrator, func(config *pgxpool.Config) {
			config.ConnConfig.Tracer = trace
		})
		fillAttemptKeys(t, ctx, traced)
		if !rekeyed || !slices.Equal(trace.states, []string{pgerrcode.SerializationFailure, pgerrcode.DeadlockDetected}) {
			t.Fatalf("rekeyed=%t, fill SQLSTATEs=%v, want the snapshot retry followed by the injected deadlock retry", rekeyed, trace.states)
		}
		t.Logf("fill retried after SQLSTATEs %v", trace.states)
		requireAttemptKeyProgress(t, ctx, old, a.IssueKey, a.ID, b.IssueKey, b.ID, true)
		requireAttemptKeyParity(t, ctx, old, a, moved)
		requireAttemptKeyReadiness(t, ctx, old)
	})

	t.Run("later batch locks both keys before insert and releases earlier keys", func(t *testing.T) {
		t.Parallel()
		admin, old, migrator := openAttemptKeysUpgrade(t)
		ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
		defer cancel()
		const batchSize = 256
		seedAttemptKeySlots(t, ctx, admin, "SYN-1", "slot")
		seedAttemptKeySlots(t, ctx, admin, "SYN-2", "slot")
		rows := make([]attemptKeyRow, 0, batchSize+2)
		for n := 1; n <= batchSize+1; n++ {
			rows = append(rows, newAttemptKeyRow(n, fmt.Sprintf("task-%d", n), "slot"))
		}
		last := newAttemptKeyRow(1, "other-issue-task", "slot")
		last.IssueKey = "SYN-2"
		rows = append(rows, last)
		for _, row := range rows {
			attemptKeyWrite(t, ctx, old.Pool, insertOldAttempt, row.args()...)
		}
		migrateAttemptKeysDDL(t, ctx, migrator)
		exec(t, old, attemptKeyGateFunction+fmt.Sprintf(`
			create trigger attempt_keys_before_second_batch before insert on public.workflow_task_attempt_keys
				for each row when (new.issue_key = 'SYN-1' and new.id = '%s')
				execute function public.hold_attempt_keys_fill('1');
			create trigger attempt_keys_before_done before update of done on public.workflow_task_attempt_keys_fill
				for each row when (new.done) execute function public.hold_attempt_keys_fill('2')`, rows[batchSize].ID))
		beforeSecond := holdAttemptKeyGate(t, ctx, old, 1)
		beforeDone := holdAttemptKeyGate(t, ctx, old, 2)
		filled := startAttemptKeyCall(t, ctx, migrator.FillWorkflowTaskAttemptKeys)
		pid := waitForAttemptKeyFill(t, ctx, old, beforeSecond, filled)
		boundary := rows[batchSize-1]
		requireAttemptKeyProgress(t, ctx, old, boundary.IssueKey, boundary.ID, last.IssueKey, last.ID, false)
		requireAttemptKeyRows(t, ctx, old.Pool, attemptKeysProjection, rows[:batchSize]...)
		requireAttemptKeyReadiness(t, ctx, old, attemptKeysPass)
		requireAttemptKeyLeaseWait(t, ctx, old, migrator)

		attemptKeyWrite(t, ctx, old.Pool, deleteOldAttempt, rows[0].IssueKey, rows[0].ID)
		t.Log("old writer deleted an earlier key while the later batch was held")
		requireAttemptKeyRows(t, ctx, old.Pool, attemptKeysProjection, rows[1:batchSize]...)
		deletePID, deleted := startAttemptKeyWrite(t, ctx, old, deleteOldAttempt, rows[batchSize].IssueKey, rows[batchSize].ID)
		moved := last
		moved.IssueKey, moved.ID = "SYN-1", "00000000-0000-4000-8000-000000001000"
		rekeyPID, rekeyed := startAttemptKeyWrite(t, ctx, old, rekeyOldAttempt, last.IssueKey, last.ID, moved.IssueKey, moved.ID)
		for _, writer := range []struct {
			name string
			pid  uint32
			done <-chan error
		}{{"delete", deletePID, deleted}, {"rekey", rekeyPID, rekeyed}} {
			if err, early := storetest.WaitForQueuedBehindBackend(t, old, pid, writer.pid, writer.done); early {
				t.Errorf("old %s finished before queuing on the BEFORE ROW gate: %v", writer.name, err)
			}
		}
		if t.Failed() {
			t.FailNow()
		}
		commitAttemptKeyTx(t, ctx, beforeSecond)
		requireAttemptKeyWait(t, beforeDone, pid, filled)
		awaitAttemptKeyCall(t, ctx, "old delete", deleted)
		awaitAttemptKeyCall(t, ctx, "old rekey", rekeyed)
		requireAttemptKeyProgress(t, ctx, old, last.IssueKey, last.ID, last.IssueKey, last.ID, false)
		want := append(rows[1:batchSize:batchSize], moved)
		requireAttemptKeyParity(t, ctx, old, want...)
		requireAttemptKeyReadiness(t, ctx, old, attemptKeysPass)
		commitAttemptKeyTx(t, ctx, beforeDone)
		awaitAttemptKeyCall(t, ctx, "backfill", filled)
		fillAttemptKeys(t, ctx, migrator)
		requireAttemptKeyProgress(t, ctx, old, last.IssueKey, last.ID, last.IssueKey, last.ID, true)
		requireAttemptKeyReadiness(t, ctx, old)
		requireAttemptKeyParity(t, ctx, old, want...)
	})
}

func requireAttemptKeyLeaseWait(t *testing.T, ctx context.Context, observer, migrator *store.Store) {
	t.Helper()
	type poll struct {
		pid       uint32
		txStatus  byte
		statement string
		key       any
	}
	polls := make(chan poll, 2)
	trace := &attemptKeyRefusals{beforeQuery: func(conn *pgx.Conn, data pgx.TraceQueryStartData) {
		if len(data.Args) > 0 && data.Args[len(data.Args)-1] == advisorystore.WorkflowTaskAttemptKeysFillKey {
			select {
			case polls <- poll{conn.PgConn().PID(), conn.PgConn().TxStatus(), data.SQL, advisorystore.WorkflowTaskAttemptKeysFillKey}:
			default:
			}
		}
	}}
	contender := storetest.Reopened(t, migrator, func(config *pgxpool.Config) {
		config.ConnConfig.Tracer = trace
		config.ConnConfig.RuntimeParams["application_name"] = "attempt-keys-contender"
	})
	waitCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	done := startAttemptKeyCall(t, waitCtx, contender.FillWorkflowTaskAttemptKeys)
	var pid uint32
	for range 2 {
		select {
		case p := <-polls:
			if p.txStatus != 'I' {
				t.Fatalf("fill lease query %q for %v ran inside a transaction: status %q", p.statement, p.key, p.txStatus)
			}
			pid = p.pid
		case err := <-done:
			t.Fatalf("fill contender answered before the active runner released its lease: %v", err)
		case <-ctx.Done():
			t.Fatalf("the fill contender did not retry the same advisory key: %v", ctx.Err())
		}
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled fill contender = %v, want context cancellation", err)
		}
	case <-ctx.Done():
		t.Fatalf("waiting for the canceled fill contender: %v", ctx.Err())
	}
	testwait.Eventually(t, "the canceled contender's backend to close", func() bool {
		var closed bool
		if err := observer.Pool.QueryRow(ctx, `select not exists (select from pg_stat_activity
			where datname = current_database() and pid = $1)`, pid).Scan(&closed); err != nil {
			t.Fatal(err)
		}
		return closed
	})
	t.Logf("fill contender retried outside a transaction and closed backend %d after cancellation", pid)
}

const attemptKeyGateFunction = `
	create function public.hold_attempt_keys_fill() returns trigger language plpgsql as $$
	declare previous_timeout text;
	begin
		if current_setting('application_name') = '` + attemptKeysMigrator + `' then
			previous_timeout := current_setting('lock_timeout');
			perform set_config('lock_timeout', '0', true);
			perform pg_advisory_xact_lock(tg_argv[0]::bigint);
			perform set_config('lock_timeout', previous_timeout, true);
		end if;
		if tg_level = 'ROW' then
			return new;
		end if;
		return null;
	end $$;`

type attemptKeyRefusals struct {
	states      []string
	rolledBack  chan *pgconn.PgError
	last        *pgconn.PgError
	beforeQuery func(*pgx.Conn, pgx.TraceQueryStartData)
}

func (r *attemptKeyRefusals) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if r.beforeQuery != nil {
		r.beforeQuery(conn, data)
	}
	return ctx
}

func (r *attemptKeyRefusals) TraceQueryEnd(_ context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	if pgErr := store.ReadSQLState(data.Err).PgError(); pgErr != nil {
		r.states = append(r.states, pgErr.Code)
		r.last = pgErr
	}
	if r.last != nil && data.CommandTag.String() == "ROLLBACK" {
		select {
		case r.rolledBack <- r.last:
		default:
		}
		r.last = nil
	}
}

func attemptKeysMigrations(t *testing.T) (before []int, upgrade []string) {
	t.Helper()
	migrations, err := store.EmbeddedVersions()
	if err != nil {
		t.Fatal(err)
	}
	for _, migration := range migrations {
		if migration.Version == attemptKeysDDLVersion || migration.Baseline != nil && slices.ContainsFunc(migration.Baseline.Covers, func(covered pgmigrate.Covered) bool { return covered.Version == attemptKeysDDLVersion }) {
			upgrade = append(upgrade, "migration "+strings.TrimSuffix(migration.Name, ".up.sql"))
		} else {
			before = append(before, migration.Version)
		}
	}
	return before, upgrade
}

func openAttemptKeysUpgrade(t *testing.T) (admin, old, migrator *store.Store) {
	t.Helper()
	otherVersions, _ := attemptKeysMigrations(t)
	admin = storetest.OpenFrom(t, "before native attempt keys", func(dsn string) error {
		ctx, cancel := context.WithTimeout(t.Context(), 40*time.Second)
		defer cancel()
		database, err := store.Open(ctx, dsn)
		if err != nil {
			return err
		}
		defer database.Pool.Close()
		_, err = storetest.MigrateVersions(ctx, database, otherVersions)
		return err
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
	exec(t, admin, "grant "+role+" to current_user with inherit true, set true")
	exec(t, admin, fmt.Sprintf(`
		alter schema public owner to %[1]s;
		alter table public.schema_migrations owner to %[1]s;
		alter table public.workflow_task_attempts owner to %[1]s;
		grant select on public.projects, public.release_pass_receipts, public.workflow_step_fill, public.key_fills to %[1]s;
		grant execute on function public.dispatch_equal_request_roles(), public.dispatch_rule_is_false(pg_node_tree, boolean) to %[1]s`, role))
	exec(t, admin, `
		insert into public.projects (key, name, default_assignee) values ('SYN', 'Synthetic', 'owner');
		insert into public.issues (key, project_key, number, title, created_by, rank)
			values ('SYN-1', 'SYN', 1, 'First issue', '{"kind":"session","id":"older"}', 'U'),
			       ('SYN-2', 'SYN', 2, 'Second issue', '{"kind":"session","id":"older"}', 'V')`)
	if err := readiness.RecordPassReceipt(t.Context(), admin.Pool, readiness.PassMovedPostWritersCopy, attemptKeysRelease); err != nil {
		t.Fatal(err)
	}
	if err := readiness.RecordPassReceipt(t.Context(), admin.Pool, readiness.PassPersonNodesFill, attemptKeysRelease); err != nil {
		t.Fatal(err)
	}
	if err := admin.FillWorkflowStepOrder(t.Context()); err != nil {
		t.Fatal(err)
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
	if err := old.Pool.QueryRow(t.Context(), `select current_user = $1::text and session_user = $1::text`, login).Scan(&usingLogin); err != nil || !usingLogin {
		t.Fatalf("open the upgrade fixture as its owner %s: connected as requested = %t, %v", role, usingLogin, err)
	}
	return admin, old, migrator
}

func replicaAttemptKeyWrite(t *testing.T, ctx context.Context, admin, owner *store.Store, statement string, args ...any) {
	t.Helper()
	tx := beginAttemptKeyTx(t, ctx, admin)
	var canSet bool
	if err := tx.QueryRow(ctx, `select has_parameter_privilege('session_replication_role', 'SET')`).Scan(&canSet); err != nil || !canSet {
		t.Fatalf("fixture administrator can set session_replication_role: %t, %v", canSet, err)
	}
	if _, err := tx.Exec(ctx, `set local session_replication_role = replica`); err != nil {
		t.Fatal(err)
	}
	login := owner.Pool.Config().ConnConfig.User
	if _, err := tx.Exec(ctx, `set local role `+pgx.Identifier{login}.Sanitize()); err != nil {
		t.Fatal(err)
	}
	var mode, role string
	if err := tx.QueryRow(ctx, `select current_setting('session_replication_role'), current_user`).Scan(&mode, &role); err != nil || mode != "replica" || role != login {
		t.Fatalf("replica transaction runs in mode %q as %q, want replica as %q: %v", mode, role, login, err)
	}
	attemptKeyWrite(t, ctx, tx, statement, args...)
	commitAttemptKeyTx(t, ctx, tx)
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
	if err := migrator.Migrate(ctx); err != nil {
		t.Fatalf("install attempt key projection: %v", err)
	}
}

func fillAttemptKeys(t *testing.T, ctx context.Context, migrator *store.Store) {
	t.Helper()
	if err := migrator.FillWorkflowTaskAttemptKeys(ctx); err != nil {
		t.Fatal(err)
	}
}

func requireAttemptKeyProgress(t *testing.T, ctx context.Context, database *store.Store, afterIssue, afterID, ceilingIssue, ceilingID string, done bool) {
	t.Helper()
	var got [4]string
	var complete bool
	err := database.Pool.QueryRow(ctx, `select coalesce(after_issue_key, '<null>'), coalesce(after_id::text, '<null>'),
		coalesce(ceiling_issue_key, '<null>'), coalesce(ceiling_id::text, '<null>'), done
		from public.workflow_task_attempt_keys_fill where singleton`).Scan(&got[0], &got[1], &got[2], &got[3], &complete)
	want := [4]string{afterIssue, afterID, ceilingIssue, ceilingID}
	for i, key := range want {
		if key == "" {
			want[i] = "<null>"
		}
	}
	if err != nil || got != want || complete != done {
		t.Fatalf("fill cursor and ceiling = %q, done=%t, want %q, done=%t: %v", got, complete, want, done, err)
	}
}

func requireAttemptKeyParity(t *testing.T, ctx context.Context, database *store.Store, want ...attemptKeyRow) {
	t.Helper()
	for _, table := range []string{attemptKeysSource, attemptKeysProjection} {
		requireAttemptKeyRows(t, ctx, database.Pool, table, want...)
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
			attemptKeysMigrator, store.BackendPID(holder)).Scan(&pid); err != nil {
			t.Fatalf("read the backfill's blocker: %v", err)
		}
		return pid, pid != 0
	})
}

func requireAttemptKeyWait(t *testing.T, holder pgx.Tx, migratorPID uint32, filled <-chan error) {
	t.Helper()
	if err, early := storetest.WaitForQueuedBehind(t, holder, migratorPID, filled); early {
		t.Fatalf("backfill finished before waiting for backend %d: %v", store.BackendPID(holder), err)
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
