package docs

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestABrowserCommitWhileAConditionalEditWaitsForTheDocumentLockFailsItsPrecondition: a
// conditional edit has joined its write and waits for the document's advisory lock, which another
// transaction holds, when a browser commits an edit of another paragraph. The edit reads the
// document only once it holds the lock, so it reads that commit, and its precondition - the
// document token from before the commit - refuses it, as the base's fork, taken after that lock,
// refuses it: the edit writes no version and the room holds the browser's words alone.
func TestABrowserCommitWhileAConditionalEditWaitsForTheDocumentLockFailsItsPrecondition(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	service, artifactID := readPointWarmService(t, readPointProse)
	precondition := &model.EditPrecondition{Document: readPointStoredToken(t, service, artifactID)}
	versions := latestVersionNumber(t, service, artifactID)

	holder, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction that holds the document's lock: %v", err)
	}
	defer func() { _ = holder.Rollback(ctx) }()
	if _, err := holder.Exec(ctx, `select pg_advisory_xact_lock(hashtext($1))`, artifactID); err != nil {
		t.Fatalf("take the document's lock: %v", err)
	}
	tx, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the edit's transaction: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	backend := tx.Conn().PgConn().PID()
	answered := make(chan error, 1)
	go func() {
		joined, ledger := service.Join(ctx, tx)
		_, err := service.ApplyOps(joined, artifactID, readPointReplaceOp("Alpha paragraph holds", "Alpha paragraph now holds"),
			readPointAgent, precondition)
		ledger.Discard()
		answered <- err
	}()
	if err, early := storetest.WaitForQueuedBehind(t, holder, backend, answered); early {
		t.Fatalf("the conditional edit answered %v before it waited for the document's lock", err)
	}
	editAsPeer(t, service, artifactID, replaceRun("Charlie paragraph holds", "Charlie paragraph as the browser holds"))
	if err := holder.Rollback(ctx); err != nil {
		t.Fatalf("let go of the document's lock: %v", err)
	}

	err = testwait.Receive(t, "the conditional edit once the document's lock was let go", answered)
	var stale *ErrPreconditionFailed
	if !errors.As(err, &stale) || !strings.Contains(err.Error(), "document changed") {
		t.Errorf("the edit answered %v, want the precondition's refusal (document changed): the browser's commit landed before the edit read the document", err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatalf("roll back the edit's transaction: %v", err)
	}
	if now := latestVersionNumber(t, service, artifactID); now != versions {
		t.Errorf("the refused edit left version %d, want the document still at %d", now, versions)
	}
	live := documentText(t, service, artifactID)
	if !strings.Contains(live, "Charlie paragraph as the browser holds") || strings.Contains(live, "Alpha paragraph now holds") {
		t.Errorf("the room renders\n%s\nwant the browser's words and none of the refused edit", live)
	}
}
