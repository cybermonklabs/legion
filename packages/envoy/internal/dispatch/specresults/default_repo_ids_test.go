package specresults

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestAFillNeverReplacesTheIdsASetRecordsMeanwhile: a set of a project's default repository from A
// to B records B's ids in a transaction that holds the project's owner lock, as package api's
// writeProjectDefaultRepository does. A fill for A that starts before the set commits waits on that
// lock, and once the set commits it finds the project no longer defaults to A: it answers nil and
// writes nothing, so the project keeps B's ids. Without the lock, the fill read A as the default,
// waited on the set's uncommitted row, and then replaced B's ids with A's.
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
		ids *githubapp.RepositoryIDs
		err error
	}
	filled := make(chan answer, 1)
	go func() {
		ids, err := FillDefaultRepositoryIDs(ctx, db.Pool, project, first, githubapp.RepositoryIDs{ID: 101, OwnerID: 10})
		filled <- answer{ids, err}
	}()
	// The fill waits on a lock the set holds: on the owner lock, or, without it, on the set's
	// uncommitted row. Either way a backend of this database waits on a lock before the set commits.
	deadline := time.Now().Add(30 * time.Second)
	for {
		var waiting int
		if err := db.Pool.QueryRow(ctx, `select count(*) from pg_stat_activity where datname = current_database() and wait_event_type = 'Lock'`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting > 0 {
			break
		}
		select {
		case got := <-filled:
			t.Fatalf("the fill answered %+v before the set committed, without waiting on it", got)
		default:
		}
		if time.Now().After(deadline) {
			t.Fatal("the fill never waited on the set within 30s")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err := set.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	got := <-filled
	if got.err != nil {
		t.Fatalf("the fill for %s: %v", first, got.err)
	}
	if got.ids != nil {
		t.Errorf("the fill for %s answered %+v, want nil: the project defaults to %s now", first, *got.ids, second)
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
