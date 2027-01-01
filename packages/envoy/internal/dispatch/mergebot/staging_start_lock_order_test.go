package mergebot_test

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

// A staging's start locks the window's repository row before the members' facts rows, in the order
// a push of the default branch and a ruleset wake lock them (the row, then the facts rows). Here a
// transaction holds the row as such a write does, the start waits for it, and the write then locks
// the members' facts rows for update: that lock is free at once, and the start goes on once the
// write commits.
//
// Fails where the start locks the facts rows first: the write then waits for the start's share lock
// on the facts while the start waits for the write's lock on the row, and PostgreSQL ends one of
// them as a deadlock, so either the write's lock fails or no staging starts.
func TestAStagingStartLocksTheRepositoryRowBeforeTheMembersFacts(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	ctx := t.Context()
	for _, p := range r.readiness.Snapshot.PullRequests {
		if _, err := r.p.Exec(ctx, `insert into pull_request_window_facts (repo, number, head_sha, github_readiness)
			values ($1, $2, $3, $4) on conflict (repo, number) do update set github_readiness = excluded.github_readiness`,
			stagingRepo, p.Number, p.Head, p.GitHubReadiness); err != nil {
			t.Fatal(err)
		}
	}
	r.evaluate(t, r.b)

	write, err := r.p.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = write.Rollback(context.Background()) }()
	if _, err := write.Exec(ctx, `set local lock_timeout = '20s'`); err != nil {
		t.Fatal(err)
	}
	if _, err := write.Exec(ctx, `select from merge_window_repositories where repo = $1 for no key update`, stagingRepo); err != nil {
		t.Fatal(err)
	}

	started := make(chan struct{})
	go func() {
		defer close(started)
		mergebot.StagingStepForTest(ctx, r.b, stagingRepo)
	}()
	deadline := time.Now().Add(20 * time.Second)
	for {
		var waiting bool
		if err := r.p.QueryRow(ctx, `select exists(select from pg_stat_activity
			where datname = current_database() and wait_event_type = 'Lock' and query like '%merge_window_repositories%for share%')`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting {
			break
		}
		select {
		case <-started:
			t.Fatalf("the staging step ended without waiting for the repository row the write holds: %s", r.logs.String())
		default:
		}
		if time.Now().After(deadline) {
			t.Fatalf("the staging start never waited for the repository row the write holds: %s", r.logs.String())
		}
		time.Sleep(20 * time.Millisecond)
	}

	if _, err := write.Exec(ctx, `select from pull_request_window_facts where repo = $1 order by number for update`, stagingRepo); err != nil {
		t.Fatalf("the write could not lock the members' facts rows while the start waited for the repository row: %v", err)
	}
	if err := write.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case <-started:
	case <-time.After(30 * time.Second):
		t.Fatal("the staging step did not end after the write committed")
	}
	var stagings int
	if err := r.p.QueryRow(ctx, `select count(*) from merge_bot_stagings where repo = $1`, stagingRepo).Scan(&stagings); err != nil {
		t.Fatal(err)
	}
	if stagings != 1 {
		t.Fatalf("after the write committed, %d stagings started; want one: %s", stagings, r.logs.String())
	}
}
