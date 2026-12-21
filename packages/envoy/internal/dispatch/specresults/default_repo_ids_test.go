package specresults

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestAFillNeverReplacesTheIdsASetRecordsMeanwhile: a set of a project's default repository from A
// to B records B's ids in a transaction that holds the project's owner lock, as package api's
// writeProjectDefaultRepository does. A fill for A that starts before the set commits queues
// behind that lock, and once the set commits it finds the project no longer defaults to A: it
// writes nothing, so the project keeps B's ids. Without the lock, the fill read A as the default,
// queued behind the set's uncommitted row, and then replaced B's ids with A's.
func TestAFillNeverReplacesTheIdsASetRecordsMeanwhile(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	ctx := t.Context()
	const project, first, second = "IDS", "acme/first", "acme/second"
	if _, err := db.Pool.Exec(ctx, `insert into projects (key, name, default_assignee, default_repo) values ($1, $1, 'alice', $2)`, project, first); err != nil {
		t.Fatalf("seed the project: %v", err)
	}
	secondIDs := githubapp.RepositoryIDs{ID: 202, OwnerID: 20}

	set, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer set.Rollback(ctx)
	if err := store.LockOwner(ctx, set, store.ProjectOwner(project)); err != nil {
		t.Fatal(err)
	}
	if _, err := set.Exec(ctx, `update projects set default_repo = $2 where key = $1`, project, second); err != nil {
		t.Fatal(err)
	}
	if err := RecordDefaultRepositoryIDs(ctx, set, project, second, secondIDs); err != nil {
		t.Fatal(err)
	}

	type answer struct {
		written bool
		err     error
	}
	// The fill runs on a connection of its own, so the test watches that one backend queue behind
	// the set's transaction (on the owner lock, or, without it, on the set's uncommitted row),
	// never a count of whatever else waits.
	conn, err := db.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	fillPID := conn.Conn().PgConn().PID()
	filled := make(chan answer, 1)
	go func() {
		written, err := FillDefaultRepositoryIDs(ctx, conn, project, first, &githubapp.RepositoryIDs{ID: 101, OwnerID: 10}, "")
		filled <- answer{written, err}
	}()
	if got, early := storetest.WaitForQueuedBehind(t, set, fillPID, filled); early {
		t.Fatalf("the fill for %s answered %+v before it queued behind the set's transaction", first, got)
	}
	if err := set.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	got := testwait.Receive(t, "the fill's answer once the set commits", filled)
	if got.err != nil {
		t.Fatalf("the fill for %s: %v", first, got.err)
	}
	if got.written {
		t.Errorf("the fill for %s wrote its row, want none: the project defaults to %s now", first, second)
	}
	var repo string
	var held githubapp.RepositoryIDs
	if err := db.Pool.QueryRow(ctx, `select repo, repo_id, owner_id from project_default_repo_ids where project = $1`, project).Scan(&repo, &held.ID, &held.OwnerID); err != nil {
		t.Fatal(err)
	}
	if repo != second || held != secondIDs {
		t.Fatalf("the project holds the ids %+v of %s, want %+v of %s, which the set recorded", held, repo, secondIDs, second)
	}
}
