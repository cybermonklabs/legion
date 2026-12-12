//go:build testhooks

package upkeep_test

import (
	"context"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestTheActivationAndAWindowWriteDoNotDeadlock(t *testing.T) {
	f := openFixture(t, false)
	f.api(t)
	issue := f.create(t, "Windowed issue", "A long paragraph in the document.")
	artifact := issue.PrimaryArtifactID
	older := registerOlder(t, f)
	exec(t, f.Pool, `select embeddings_enqueue_window('document_block', $1, 'Text from the older release', array['b1'])`, artifact+"#b1")
	olderGone(t, f, older)
	w, _ := f.worker(t)
	entered, proceed := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(proceed) })
	t.Cleanup(release)
	w.BeforeReconcileWrite(func(ctx context.Context) error {
		select {
		case <-entered:
		default:
			close(entered)
		}
		select {
		case <-proceed:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	})
	activation := async(func() error { return w.Activate(t.Context()) })
	testwait.Receive(t, "activation to lock the old window", entered)
	tx := begin(t, f, pgx.ReadCommitted)
	pid := txPID(t, tx)
	const md = "The next window text."
	result := async(func() error {
		if err := store.LockOwners(t.Context(), tx, store.IssueOwner(issue.Key)); err != nil {
			return err
		}
		if err := refs.WriteDocumentWindows(t.Context(), tx, artifact, md, []model.ArtifactBlock{
			{ID: "b1", Type: "paragraph", From: 0, To: len(md)},
		}); err != nil {
			return err
		}
		return tx.Commit(t.Context())
	})
	waitForLocked(t, f, pid)
	release()
	must(t, testwait.Receive(t, "activation to finish", activation))
	must(t, testwait.Receive(t, "the concurrent window write to finish", result))
	drain(t, w, f)
	queued := textAt(t, f, `select text_snapshot from embedding_queue where kind = 'document_block' and id = $1`, artifact+"#b1")
	old := textAt(t, f, `select text_snapshot from embeddings where kind = 'document_block' and id = $1`, artifact+"#b1")
	if old != queued || !strings.Contains(queued, md) {
		t.Fatalf("queue %q, kept shape %q, both should contain %q", queued, old, md)
	}
}
