//go:build testhooks

package docs

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAStoppingServerLetsItsBrowsersAndItsIssuesGoThoughASettlementIsStuck(t *testing.T) {
	t.Parallel()
	timer := func(l *limitedSettlement) { settleNow(l.service, l.document) }
	for _, test := range []struct {
		name    string
		settle  func(l *limitedSettlement)
		stuckAt string
		holds   func(t *testing.T, l *limitedSettlement, silent pgx.Tx)
		commits bool
	}{
		{name: "before its last write", settle: timer, stuckAt: "%doc_updates%", holds: silentAfterReconcile},
		{name: "under a request", settle: func(l *limitedSettlement) {
			_ = l.service.SettleIssueDocuments(context.Background(), "DOC-1")
		}, stuckAt: "%doc_updates%", holds: silentAfterReconcile},
		{name: "in its commit", settle: timer, stuckAt: "commit", holds: silentAtCommit, commits: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			l := newSettledDocument(t)
			l.settlesOnlyWhenTold()
			server := newTestServer(t, l.service)
			alice := connectWriter(t, server.URL, l.document, "alice")
			if err := alice.AwaitText(t, peerMarkdown, roomMarkdown(t, l.service, l.document)); err != nil {
				t.Fatalf("the browser never held the document: %v", err)
			}
			l.edit(t, appendUnidentifiedBlocks(t, "edited"))
			other := storetest.SecondProcess(t, l.database)
			silent, err := other.Pool.Begin(context.Background())
			if err != nil {
				t.Fatalf("open the transaction that keeps the database from answering: %v", err)
			}
			testcleanup.Add(t, func() { _ = silent.Rollback(context.Background()) })
			test.holds(t, l, silent)
			settled, stopped := make(chan struct{}), make(chan error, 1)
			go func() {
				defer close(settled)
				test.settle(l)
			}()
			testwait.Until(t, "the settlement to wait for the database", func() (int, bool) {
				waiting := lockWaits(t, context.Background(), l.database, test.stuckAt)
				return waiting, waiting > 0
			})
			stopping := testwait.Context(t)
			go func() { stopped <- l.service.Shutdown(stopping) }()
			if !test.commits {
				testwait.Receive(t, "the browser to be let go", alice.Ended)
			}
			l.fake.AwaitArmedAt(t, "the time that the documents have at a stop", l.fake.Now().Add(ShutdownDrainBudget))
			l.fake.Advance(ShutdownDrainBudget)
			testwait.Receive(t, "the settlement to end", settled)
			if test.commits {
				testwait.Receive(t, "the browser to be let go", alice.Ended)
			}
			takes, err := other.Pool.Begin(context.Background())
			if err != nil {
				t.Fatalf("open another server's write: %v", err)
			}
			testcleanup.Add(t, func() { _ = takes.Rollback(context.Background()) })
			if err := store.LockOwner(testwait.Context(t), takes, store.ArtifactOwner(l.document)); err != nil {
				t.Fatalf("another server's write of the document: %v", err)
			}
			if err := silent.Rollback(context.Background()); err != nil {
				t.Fatalf("let the database answer again: %v", err)
			}
			if err := testwait.Receive(t, "the server to stop", stopped); err != nil {
				t.Errorf("the stop ended with %v", err)
			}
			if row := l.row(t); !row.owed {
				t.Error("the document owes no settlement after one that did not end")
			}
		})
	}
}

func silentAfterReconcile(t *testing.T, l *limitedSettlement, silent pgx.Tx) {
	t.Helper()
	l.service.afterSettleReconcile = func(string) {
		if _, err := silent.Exec(context.Background(), `lock table doc_updates in share mode`); err != nil {
			t.Errorf("keep the database from answering: %v", err)
		}
	}
}

func silentAtCommit(t *testing.T, l *limitedSettlement, silent pgx.Tx) {
	t.Helper()
	if _, err := l.database.Pool.Exec(context.Background(), `
		create table commit_gate ();
		create function wait_at_commit() returns trigger language plpgsql security definer as $$
		begin lock table commit_gate in share mode; return null; end $$;
		create constraint trigger wait_at_commit after insert on artifact_versions
			deferrable initially deferred for each row execute function wait_at_commit()`); err != nil {
		t.Fatalf("let the commit of a version wait: %v", err)
	}
	if _, err := silent.Exec(context.Background(), `lock table commit_gate in access exclusive mode`); err != nil {
		t.Fatalf("keep the database from answering a commit: %v", err)
	}
}
