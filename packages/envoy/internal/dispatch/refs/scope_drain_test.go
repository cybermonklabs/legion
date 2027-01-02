package refs

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestTheScopeDrainReadsASourceBeforeItLocksIt(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	seedRefsIssue(t, database)
	write := func(body string) string {
		t.Helper()
		var id string
		if err := database.Pool.QueryRow(ctx, `
			insert into comments (issue_key, author, body)
			values ('CORE-1', '{"kind":"user","id":"alice"}', $1)
			returning id::text
		`, body).Scan(&id); err != nil {
			t.Fatalf("write the comment %q: %v", body, err)
		}
		return id
	}
	quiet, citing := write("Blocked on CORE-1."), write("See #q1.")
	edit, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the edit: %v", err)
	}
	defer edit.Rollback(ctx)
	if err := store.LockOwner(ctx, edit, store.IssueOwner("CORE-1")); err != nil {
		t.Fatalf("hold the comment's owner lock as an edit does: %v", err)
	}

	drain := storetest.NewRunningStatements(ownerLockCall)
	drained := scopeDrainInBackground(ctx, storetest.TracedStore(t, database, drain), quiet)
	pid, answer, early := storetest.WaitForRunningQueuedBehind(t, edit, drain, drained)
	if !early {
		t.Fatalf("the scope drain of a comment an edit holds waited on the comment's owner lock on backend %d, want it passed over without waiting: it locks a source before it reads it", pid)
	}
	if answer.err != nil || answer.indexed {
		t.Fatalf("the scope drain of a comment an edit holds = %v (%v), want it passed over without waiting", answer.indexed, answer.err)
	}
	if err := edit.Rollback(ctx); err != nil {
		t.Fatalf("release the owner lock: %v", err)
	}
	if indexed, err := ReindexScopeSource(ctx, database.Pool, database.Pool.Begin, "comment", citing, testOrigins, ScopeChange{WholeBecause: "a test"}); err != nil || !indexed {
		t.Fatalf("the scope drain of a comment that writes a `#id` = %v (%v), want it re-indexed", indexed, err)
	}
}

func TestTheScopeDrainReadsACitingSourceAgainUnderItsOwnerLock(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	seedRefsIssue(t, database)
	var comment string
	if err := database.Pool.QueryRow(ctx, `
		insert into comments (issue_key, author, body)
		values ('CORE-1', '{"kind":"user","id":"alice"}', 'See #q1.')
		returning id::text
	`).Scan(&comment); err != nil {
		t.Fatalf("write the comment: %v", err)
	}
	edit, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the edit: %v", err)
	}
	defer edit.Rollback(ctx)
	if err := store.LockOwner(ctx, edit, store.IssueOwner("CORE-1")); err != nil {
		t.Fatalf("take the comment's owner lock as an edit does: %v", err)
	}

	drain := storetest.NewRunningStatements(ownerLockCall)
	drained := scopeDrainInBackground(ctx, storetest.TracedStore(t, database, drain), comment)
	pid, answer, early := storetest.WaitForRunningQueuedBehind(t, edit, drain, drained)
	if early {
		t.Fatalf("the scope drain answered (indexed %v, error %v) without waiting for the comment's owner lock, which the edit holds",
			answer.indexed, answer.err)
	}
	holdingXid, err := storetest.HoldsTransactionID(ctx, database, pid)
	if err != nil {
		t.Fatal(err)
	}
	if holdingXid {
		t.Fatalf("the scope drain's backend %d waits on the owner lock holding a transaction id, want none: the drain reads and plans before its first write", pid)
	}
	if _, err := edit.Exec(ctx, `update comments set body = 'No question cited.' where id = $1`, comment); err != nil {
		t.Fatalf("edit the comment: %v", err)
	}
	if err := edit.Commit(ctx); err != nil {
		t.Fatalf("commit the edit: %v", err)
	}
	if answer := testwait.Receive(t, "the scope drain to finish after the edit released the owner lock", drained); answer.err != nil || answer.indexed {
		t.Fatalf("the scope drain after the edit = indexed %v (%v), want nothing indexed: the edited text writes no `#id`, "+
			"so a drain that indexed it read the text before its owner lock", answer.indexed, answer.err)
	}
}

func scopeDrainInBackground(ctx context.Context, database *store.Store, id string) <-chan drainAnswer {
	drained := make(chan drainAnswer, 1)
	go func() {
		indexed, err := ReindexScopeSource(ctx, database.Pool, database.Pool.Begin, "comment", id, testOrigins, ScopeChange{WholeBecause: "a test"})
		drained <- drainAnswer{indexed: indexed, err: err}
	}()
	return drained
}
