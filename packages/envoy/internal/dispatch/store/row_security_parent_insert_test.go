package store

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/testwait"
)

func TestParentProtectionUpdateAndChildInsertFinishWithCurrentProtection(t *testing.T) {
	t.Parallel()
	for _, order := range []struct {
		name        string
		insertFirst bool
	}{
		{name: "child_acquires_and_commits_first", insertFirst: true},
		{name: "parent_acquires_and_commits_first"},
	} {
		t.Run(order.name, func(t *testing.T) {
			database := openTestStore(t)
			ctx, cancel := context.WithCancel(testwait.Context(t))
			t.Cleanup(cancel)
			seedContentProjects(t, database)
			const askID = "81910021-0000-4000-8000-000000000001"
			const follower = "parent-insert-crossing-follower"
			changeRow(t, database, `insert into asks (id, issue_key, author, question)
				values ($1, 'KEYCASE-1', '{"kind":"user","id":"carol"}', 'Move the public owner?')`, askID)
			var fixtureReady bool
			if err := database.Pool.QueryRow(ctx, `select
					not exists (select from projects where visibility <> 'public')
					and a.issue_key = 'KEYCASE-1' and a.project_key = 'SEEDA'
					and a.owner is null and a.parties is null and a.reader_person is null
					and not exists (select from ask_followers where ask_id = a.id)
				from asks a where a.id = $1`, askID).Scan(&fixtureReady); err != nil || !fixtureReady {
				t.Fatalf("fixture must have a SEEDA ask, no followers, and only public projects: ready=%t error=%v", fixtureReady, err)
			}

			begin := func() pgx.Tx {
				t.Helper()
				tx, err := database.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
				if err != nil {
					t.Fatalf("begin a READ COMMITTED writer: %v", err)
				}
				t.Cleanup(func() {
					cleanupCtx, stop := context.WithTimeout(context.Background(), testwait.CleanupShare())
					defer stop()
					_ = tx.Rollback(cleanupCtx)
				})
				var isolation string
				if err := tx.QueryRow(ctx, `select current_setting('transaction_isolation')`).Scan(&isolation); err != nil || isolation != "read committed" {
					t.Fatalf("writer isolation=%q error=%v, want read committed", isolation, err)
				}
				return tx
			}
			first, second := begin(), begin()
			firstPID, secondPID := first.Conn().PgConn().PID(), second.Conn().PgConn().PID()
			const parentSQL = `update asks set issue_key = 'KEYCASE-2' where id = $1`
			const insertSQL = `insert into ask_followers (ask_id, session_id) values ($1, 'parent-insert-crossing-follower')`
			firstName, firstSQL := "parent update", parentSQL
			secondName, secondSQL := "child INSERT", insertSQL
			if order.insertFirst {
				firstName, firstSQL = "child INSERT", insertSQL
				secondName, secondSQL = "parent update", parentSQL
			}
			t.Logf("first backend=%d operation=%s SQL=%s args=[%s]; second backend=%d operation=%s SQL=%s args=[%s]; COMMIT order=[%d %d]",
				firstPID, firstName, firstSQL, askID, secondPID, secondName, secondSQL, askID, firstPID, secondPID)
			logResult := func(operation string, pid uint32, rows int64, err error) {
				t.Helper()
				var server *pgconn.PgError
				errors.As(err, &server)
				t.Logf("%s backend=%d rows=%d error=%v PostgreSQL=%#v", operation, pid, rows, err, server)
			}
			logLocks := func(stage string) {
				t.Helper()
				diagnosticCtx, stop := context.WithTimeout(context.Background(), testwait.CleanupShare())
				defer stop()
				var snapshot string
				err := database.Pool.QueryRow(diagnosticCtx, `select coalesce(jsonb_agg(jsonb_build_object(
					'pid', a.pid, 'state', a.state, 'blockers', pg_blocking_pids(a.pid),
					'query', a.query, 'wait_type', a.wait_event_type, 'wait_event', a.wait_event,
					'locks', (select jsonb_agg(jsonb_build_object('type', l.locktype, 'mode', l.mode,
						'granted', l.granted, 'relation', l.relation::regclass::text,
						'page', l.page, 'tuple', l.tuple, 'transaction', l.transactionid::text))
						from pg_locks l where l.pid = a.pid)) order by a.pid), '[]'::jsonb)::text
					from pg_stat_activity a where a.pid = any($1::int[])`,
					[]int32{int32(firstPID), int32(secondPID)}).Scan(&snapshot)
				t.Logf("%s: %s (diagnostic error: %v)", stage, snapshot, err)
			}
			var completed chan struct{}
			var secondTag pgconn.CommandTag
			var secondErr error
			countRows := func(tx pgx.Tx) (int64, error) {
				t.Helper()
				tag, err := tx.Exec(ctx, firstSQL, askID)
				return tag.RowsAffected(), err
			}
			t.Cleanup(func() {
				if t.Failed() {
					logLocks("failure before canceling the writers")
				}
				cancel()
				if completed != nil {
					testwait.ReceiveInCleanup(t, "the second writer statement to stop", completed)
				}
			})

			firstRows, firstErr := countRows(first)
			logResult(firstName, firstPID, firstRows, firstErr)
			if firstErr != nil || firstRows != 1 {
				t.Fatalf("first writer must change one row: rows=%d error=%v", firstRows, firstErr)
			}
			const probeSQL = `select exists (select from asks where id = $1 for update skip locked)`
			var available bool
			if err := database.Pool.QueryRow(ctx, probeSQL, askID).Scan(&available); err != nil || available {
				t.Fatalf("first writer must hold the ask before the second starts: available=%t error=%v; probe SQL=%s args=[%s]", available, err, probeSQL, askID)
			}
			logLocks("first writer holds the ask before the second statement starts")
			completed = make(chan struct{})
			go func() {
				defer close(completed)
				secondTag, secondErr = second.Exec(ctx, secondSQL, askID)
			}()
			_, answered := awaitBlockedBy(t, database, firstPID, secondPID, completed)
			t.Logf("second statement completed before first COMMIT=%t; otherwise backend %d is queued behind backend %d", answered, secondPID, firstPID)
			logLocks("second statement completed or waits behind the first writer")
			firstErr = first.Commit(ctx)
			logResult(firstName+" COMMIT", firstPID, firstRows, firstErr)
			testwait.Receive(t, "the second writer statement to finish after the first COMMIT", completed)
			logResult(secondName, secondPID, secondTag.RowsAffected(), secondErr)
			if firstErr != nil || secondErr != nil || secondTag.RowsAffected() != 1 {
				t.Fatalf("both READ COMMITTED writers must succeed: first COMMIT=%v second statement=%v second rows=%d",
					firstErr, secondErr, secondTag.RowsAffected())
			}
			secondErr = second.Commit(ctx)
			logResult(secondName+" COMMIT", secondPID, secondTag.RowsAffected(), secondErr)
			if secondErr != nil {
				t.Fatalf("second READ COMMITTED writer must commit: %v", secondErr)
			}

			var current bool
			var protection string
			if err := database.Pool.QueryRow(ctx, `select
					a.issue_key = 'KEYCASE-2' and a.project_key = 'SEEDB'
					and a.owner is null and a.parties is null and a.reader_person is null
					and f.project_key = 'SEEDB'
					and f.project_key is not distinct from a.project_key
					and f.owner is not distinct from a.owner
					and f.parties is not distinct from a.parties
					and f.reader_person is not distinct from a.reader_person,
					jsonb_build_object('ask', jsonb_build_object('issue_key', a.issue_key,
						'project_key', a.project_key, 'owner', a.owner, 'parties', a.parties, 'reader_person', a.reader_person),
						'follower', jsonb_build_object('session_id', f.session_id, 'project_key', f.project_key,
							'owner', f.owner, 'parties', f.parties, 'reader_person', f.reader_person))::text
				from asks a join ask_followers f on f.ask_id = a.id
				where a.id = $1 and f.session_id = $2`, askID, follower).Scan(&current, &protection); err != nil {
				t.Fatalf("read the committed parent and child protection: %v", err)
			}
			t.Logf("committed protection: %s", protection)
			if !current {
				t.Fatalf("child protection must equal the current parent's SEEDB protection: %s", protection)
			}
		})
	}
}

func TestCredentialParentProtectionUpdateAndChildInsertFinishWithCurrentProtection(t *testing.T) {
	t.Parallel()
	for _, order := range []struct {
		name        string
		insertFirst bool
	}{
		{name: "child_acquires_and_commits_first", insertFirst: true},
		{name: "parent_acquires_and_commits_first"},
	} {
		t.Run(order.name, func(t *testing.T) {
			database := openTestStore(t)
			ctx, cancel := context.WithCancel(testwait.Context(t))
			t.Cleanup(cancel)
			seedContentProjects(t, database)
			const file = "81910021-0000-4000-8000-000000000002"
			const askID = "81910021-0000-4000-8000-000000000001"
			const follower = "parent-insert-crossing-follower"
			changeRow(t, database, `insert into artifacts (id, session_id, slug, name, kind, created_by)
				values ($1, 'writer', 'file', 'File', 'file', '{"kind":"user","id":"carol","project":"SEEDA"}')`, file)
			changeRow(t, database, `insert into asks (id, artifact_id, author, question)
				values ($1, $2, '{"kind":"user","id":"carol","project":"SEEDA"}', 'Which project asks?')`, askID, file)
			var fixtureReady bool
			if err := database.Pool.QueryRow(ctx, `select
					not exists (select from projects where visibility <> 'public')
					and a.issue_key is null and a.project_key = 'SEEDA'
					and a.owner is null and a.parties is null and a.reader_person is null
					and not exists (select from ask_followers where ask_id = a.id)
				from asks a where a.id = $1`, askID).Scan(&fixtureReady); err != nil || !fixtureReady {
				t.Fatalf("fixture must have a SEEDA ask, no followers, and only public projects: ready=%t error=%v", fixtureReady, err)
			}

			begin := func() pgx.Tx {
				t.Helper()
				tx, err := database.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
				if err != nil {
					t.Fatalf("begin a READ COMMITTED writer: %v", err)
				}
				t.Cleanup(func() {
					cleanupCtx, stop := context.WithTimeout(context.Background(), testwait.CleanupShare())
					defer stop()
					_ = tx.Rollback(cleanupCtx)
				})
				var isolation string
				if err := tx.QueryRow(ctx, `select current_setting('transaction_isolation')`).Scan(&isolation); err != nil || isolation != "read committed" {
					t.Fatalf("writer isolation=%q error=%v, want read committed", isolation, err)
				}
				return tx
			}
			first, second := begin(), begin()
			firstPID, secondPID := first.Conn().PgConn().PID(), second.Conn().PgConn().PID()
			const parentSQL = `update asks set question = 'Which project asks now?', edited_at = now() where id = $1`
			const insertSQL = `insert into ask_followers (ask_id, session_id) values ($1, 'parent-insert-crossing-follower')`
			firstName, firstSQL := "parent update", parentSQL
			secondName, secondSQL := "child INSERT", insertSQL
			parent := first
			if order.insertFirst {
				firstName, firstSQL = "child INSERT", insertSQL
				secondName, secondSQL = "parent update", parentSQL
				parent = second
			}
			if err := asCredential(ctx, parent, "carol", "SEEDB"); err != nil {
				t.Fatalf("take the parent writer's credential: %v", err)
			}
			t.Logf("first backend=%d operation=%s SQL=%s args=[%s]; second backend=%d operation=%s SQL=%s args=[%s]; COMMIT order=[%d %d]",
				firstPID, firstName, firstSQL, askID, secondPID, secondName, secondSQL, askID, firstPID, secondPID)
			logResult := func(operation string, pid uint32, rows int64, err error) {
				t.Helper()
				var server *pgconn.PgError
				errors.As(err, &server)
				t.Logf("%s backend=%d rows=%d error=%v PostgreSQL=%#v", operation, pid, rows, err, server)
			}
			logLocks := func(stage string) {
				t.Helper()
				diagnosticCtx, stop := context.WithTimeout(context.Background(), testwait.CleanupShare())
				defer stop()
				var snapshot string
				err := database.Pool.QueryRow(diagnosticCtx, `select coalesce(jsonb_agg(jsonb_build_object(
					'pid', a.pid, 'state', a.state, 'blockers', pg_blocking_pids(a.pid),
					'query', a.query, 'wait_type', a.wait_event_type, 'wait_event', a.wait_event,
					'locks', (select jsonb_agg(jsonb_build_object('type', l.locktype, 'mode', l.mode,
						'granted', l.granted, 'relation', l.relation::regclass::text,
						'page', l.page, 'tuple', l.tuple, 'transaction', l.transactionid::text))
						from pg_locks l where l.pid = a.pid)) order by a.pid), '[]'::jsonb)::text
					from pg_stat_activity a where a.pid = any($1::int[])`,
					[]int32{int32(firstPID), int32(secondPID)}).Scan(&snapshot)
				t.Logf("%s: %s (diagnostic error: %v)", stage, snapshot, err)
			}
			var completed chan struct{}
			var secondTag pgconn.CommandTag
			var secondErr error
			countRows := func(tx pgx.Tx) (int64, error) {
				t.Helper()
				tag, err := tx.Exec(ctx, firstSQL, askID)
				return tag.RowsAffected(), err
			}
			t.Cleanup(func() {
				if t.Failed() {
					logLocks("failure before canceling the writers")
				}
				cancel()
				if completed != nil {
					testwait.ReceiveInCleanup(t, "the second writer statement to stop", completed)
				}
			})

			firstRows, firstErr := countRows(first)
			logResult(firstName, firstPID, firstRows, firstErr)
			if firstErr != nil || firstRows != 1 {
				t.Fatalf("first writer must change one row: rows=%d error=%v", firstRows, firstErr)
			}
			const probeSQL = `select exists (select from asks where id = $1 for update skip locked)`
			var available bool
			if err := database.Pool.QueryRow(ctx, probeSQL, askID).Scan(&available); err != nil || available {
				t.Fatalf("first writer must hold the ask before the second starts: available=%t error=%v; probe SQL=%s args=[%s]", available, err, probeSQL, askID)
			}
			logLocks("first writer holds the ask before the second statement starts")
			completed = make(chan struct{})
			go func() {
				defer close(completed)
				secondTag, secondErr = second.Exec(ctx, secondSQL, askID)
			}()
			_, answered := awaitBlockedBy(t, database, firstPID, secondPID, completed)
			t.Logf("second statement completed before first COMMIT=%t; otherwise backend %d is queued behind backend %d", answered, secondPID, firstPID)
			logLocks("second statement completed or waits behind the first writer")
			firstErr = first.Commit(ctx)
			logResult(firstName+" COMMIT", firstPID, firstRows, firstErr)
			testwait.Receive(t, "the second writer statement to finish after the first COMMIT", completed)
			logResult(secondName, secondPID, secondTag.RowsAffected(), secondErr)
			if firstErr != nil || secondErr != nil || secondTag.RowsAffected() != 1 {
				t.Fatalf("both READ COMMITTED writers must succeed: first COMMIT=%v second statement=%v second rows=%d",
					firstErr, secondErr, secondTag.RowsAffected())
			}
			secondErr = second.Commit(ctx)
			logResult(secondName+" COMMIT", secondPID, secondTag.RowsAffected(), secondErr)
			if secondErr != nil {
				t.Fatalf("second READ COMMITTED writer must commit: %v", secondErr)
			}

			var current bool
			var protection string
			if err := database.Pool.QueryRow(ctx, `select
					a.issue_key is null and a.project_key = 'SEEDB'
					and a.owner is null and a.parties is null and a.reader_person is null
					and f.project_key = 'SEEDB'
					and f.project_key is not distinct from a.project_key
					and f.owner is not distinct from a.owner
					and f.parties is not distinct from a.parties
					and f.reader_person is not distinct from a.reader_person,
					jsonb_build_object('ask', jsonb_build_object('issue_key', a.issue_key,
						'project_key', a.project_key, 'owner', a.owner, 'parties', a.parties, 'reader_person', a.reader_person),
						'follower', jsonb_build_object('session_id', f.session_id, 'project_key', f.project_key,
							'owner', f.owner, 'parties', f.parties, 'reader_person', f.reader_person))::text
				from asks a join ask_followers f on f.ask_id = a.id
				where a.id = $1 and f.session_id = $2`, askID, follower).Scan(&current, &protection); err != nil {
				t.Fatalf("read the committed parent and child protection: %v", err)
			}
			t.Logf("committed protection: %s", protection)
			if !current {
				t.Fatalf("child protection must equal the current parent's SEEDB protection: %s", protection)
			}
		})
	}
}
