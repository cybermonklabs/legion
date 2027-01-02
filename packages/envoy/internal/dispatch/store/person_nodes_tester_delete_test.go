package store

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testwait"
)

const testerDelete = `update comments set body = '', deleted_at = now(), deleted_by = '{"kind":"user","id":"alice"}' where id = $1`

func testerKeylessPast(t *testing.T, n int) (*Store, []string) {
	t.Helper()
	ctx := t.Context()
	s := openMigratedTestStore(t, migrationBefore(t, reachedAtVersion))
	seedPersonNodeOwners(t, s)
	execFixture(t, ctx, s, "the session of alice", tieOf("session", "ses_a", "alias_of", "alice", true))
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	for _, statement := range []string{
		`set local session_replication_role = replica`,
		`insert into comments (id, issue_key, author, body, created_at)
			select md5('keyless-' || n)::uuid, 'PNODE-1', '{"kind":"user","id":"bob"}', 'Past ' || n, '2026-12-01T10:30:00Z' from generate_series(1, $1::int) n`,
		`insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state, created_at)
			select md5('keyless-' || n)::uuid, 'session:ses_a', 1, 'btw', 'ses_a', 'sent', '2026-12-01T10:30:00Z' from generate_series(1, $1::int) n`,
	} {
		var args []any
		if statement[:3] == "ins" {
			args = []any{n}
		}
		if _, err := tx.Exec(ctx, statement, args...); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	migrateAbove(t, s, migrationBefore(t, reachedAtVersion), noDeliveryNotesVersion)
	beginFillsOf(t, s, "comments", "comment_deliveries")
	var comments, attempts int
	if err := s.Pool.QueryRow(ctx, `select (select count(*) from comments where body like 'Past %' and project_key is null),
		(select count(*) from comment_deliveries where project_key is null and reached_at is null)`).Scan(&comments, &attempts); err != nil {
		t.Fatal(err)
	}
	if comments != n || attempts != n {
		t.Fatalf("%d comments and %d attempts have no keys and no mark, want %d of each", comments, attempts, n)
	}
	rows, err := s.Pool.Query(ctx, `select comment_id::text from comment_deliveries order by comment_id`)
	if err != nil {
		t.Fatal(err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return s, ids
}

func testerAfter(t *testing.T, s *Store, n, deleted int) {
	t.Helper()
	var unmarked, gone, kept int
	if err := s.Pool.QueryRow(t.Context(), `select (select count(*) from comment_deliveries where reached_at is null),
		(select count(*) from comments where deleted_at is not null), (select count(*) from person_nodes where login = 'alice' and received)`).
		Scan(&unmarked, &gone, &kept); err != nil {
		t.Fatal(err)
	}
	t.Logf("tester count=attempts value=%d unmarked=%d deleted=%d on_the_list=%d", n, unmarked, gone, kept)
	if unmarked != 0 || gone != deleted {
		t.Errorf("%d attempts have no mark, want 0; %d comments are deleted, want %d", unmarked, gone, deleted)
	}
	requirePersonNodesKept(t, s, "after the pass", kept)
	if kept != n {
		t.Errorf("the list holds %d comments, want %d", kept, n)
	}
}

func testerDeadlocks(t *testing.T, s *Store) int64 {
	t.Helper()
	var n int64
	if err := s.Pool.QueryRow(t.Context(), `select deadlocks from pg_stat_database where datname = current_database()`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestTesterADeletionThatMeetsThePass(t *testing.T) {
	t.Parallel()
	const n = 50
	s, ids := testerKeylessPast(t, n)
	victim := ids[n/2]
	deletion, pid := beginSave(t, s, "a person's deletion", `select 1 from comments where id = '`+victim+`' for update`)
	ended := make(chan error, 1)
	go func() {
		_, err := FillPersonNodes(t.Context(), s.Pool)
		ended <- err
	}()
	testwait.Eventually(t, "the pass to wait for the deletion", func() bool {
		var waits bool
		if err := s.Pool.QueryRow(t.Context(), `select exists (select from pg_stat_activity a where $1::int = any(pg_blocking_pids(a.pid)))`, pid).Scan(&waits); err != nil {
			t.Fatal(err)
		}
		return waits
	})
	_, deletionErr := deletion.Exec(t.Context(), testerDelete, victim)
	t.Logf("tester deletion error: %v", deletionErr)
	if deletionErr == nil {
		deletionErr = deletion.Commit(t.Context())
	}
	passErr := testwait.Receive(t, "the pass", ended)
	t.Logf("tester pass error: %v", passErr)
	if deletionErr != nil || passErr != nil {
		t.Fatalf("the deletion ended with %v and the pass with %v, want neither", deletionErr, passErr)
	}
	testwait.Eventually(t, "PostgreSQL to count the deadlock", func() bool { return testerDeadlocks(t, s) > 0 })
	t.Logf("tester count=deadlocks value=%d", testerDeadlocks(t, s))
	testerAfter(t, s, n, 1)
}

func TestTesterDeletionsWhileThePassRuns(t *testing.T) {
	t.Parallel()
	const n, deleters, each = 3000, 4, 100
	s, ids := testerKeylessPast(t, n)
	var all sync.WaitGroup
	var lock sync.Mutex
	var refused int
	var failed []error
	start := make(chan struct{})
	remove := func(id string) error {
		return pgx.BeginFunc(t.Context(), s.Pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(t.Context(), `select 1 from comments where id = $1 for update`, id); err != nil {
				return err
			}
			if _, err := tx.Exec(t.Context(), `select pg_sleep(0.005)`); err != nil {
				return err
			}
			_, err := tx.Exec(t.Context(), testerDelete, id)
			return err
		})
	}
	for w := range deleters {
		all.Go(func() {
			<-start
			for i := range each {
				id := ids[n-1-(i*deleters+w)*(n/(deleters*each))]
				for try := 0; ; try++ {
					err := remove(id)
					if err == nil {
						break
					}
					lock.Lock()
					if ReadSQLState(err).Is(pgerrcode.DeadlockDetected) && try < 20 {
						refused++
						lock.Unlock()
						continue
					}
					failed = append(failed, err)
					lock.Unlock()
					break
				}
			}
		})
	}
	ended := make(chan error, 1)
	go func() {
		<-start
		_, err := FillPersonNodes(t.Context(), s.Pool)
		ended <- err
	}()
	close(start)
	passErr := testwait.Receive(t, "the pass", ended)
	all.Wait()
	t.Logf("tester pass error: %v; deletions that PostgreSQL ended as a deadlock: %d; deletions lost: %v; deadlocks: %d", passErr, refused, errors.Join(failed...), testerDeadlocks(t, s))
	if passErr != nil || len(failed) > 0 {
		t.Fatalf("the pass ended with %v, and %d deletions failed, want neither", passErr, len(failed))
	}
	testerAfter(t, s, n, deleters*each)
}
