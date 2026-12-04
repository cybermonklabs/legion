package upkeep_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/upkeep"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestTwoWritersOfOneWindowCountItOnce(t *testing.T) {
	for _, level := range []pgx.TxIsoLevel{pgx.ReadCommitted, pgx.RepeatableRead} {
		for _, firstKind := range []string{"stored", "queued"} {
			for _, control := range []bool{false, true} {
				name := fmt.Sprintf("%s/%s first/control=%t", level, firstKind, control)
				t.Run(name, func(t *testing.T) {
					f := openFixture(t, true)
					f.api(t)
					w, _ := f.worker(t)
					must(t, w.Activate(t.Context()))
					if control {
						exec(t, f.Pool, `create or replace function public.search_upkeep_touch_slots(p_slots int[])
						returns void language plpgsql as $$ begin return; end $$`)
					}
					const id = "abbbd8bd-aed7-41e1-9c4c-8e098012643a#b1"
					vectorWrite := func(tx pgx.Tx) error {
						_, err := tx.Exec(t.Context(), `insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, model, embedding)
						values ('document_block', $1, 'A stored text', 'old', 'old', 'test-model', $2::text::vector)`, id, vector)
						return err
					}
					queueWrite := func(tx pgx.Tx) error {
						_, err := tx.Exec(t.Context(), `insert into embedding_queue (kind, id, text_snapshot, content_hash)
						values ('document_block', $1, 'A queued text', 'new')`, id)
						return err
					}
					firstWrite, secondWrite := vectorWrite, queueWrite
					if firstKind == "queued" {
						firstWrite, secondWrite = queueWrite, vectorWrite
					}
					first, second := begin(t, f, level), begin(t, f, level)
					exec(t, second, `select pg_current_snapshot()`)
					must(t, firstWrite(first))
					secondPID := txPID(t, second)
					finished := async(func() error { return secondWrite(second) })
					if control {
						must(t, testwait.Receive(t, "the unfenced write to see only its own table", finished))
						must(t, first.Commit(t.Context()))
						must(t, second.Commit(t.Context()))
					} else {
						waitForLocked(t, f, secondPID)
						must(t, first.Commit(t.Context()))
						err := testwait.Receive(t, "the second window writer to acquire its slot", finished)
						if level == pgx.RepeatableRead {
							sqlState(t, err, "40001")
							must(t, second.Rollback(t.Context()))
							second = begin(t, f, level)
							must(t, secondWrite(second))
						} else {
							must(t, err)
						}
						must(t, second.Commit(t.Context()))
					}
					want := 1
					if control {
						want = 2
					}
					if got := number(t, f, `select coalesce(sum(items), 0)::bigint from search_upkeep_marks
						where source = any($1) and source = 'window' and kind = 'document_block'`, upkeep.OwnSources); got != want {
						t.Fatalf("before the worker ran the marks counted %d windows; want %d", got, want)
					}
					for _, path := range coveragePaths {
						var report model.SearchCoverage
						must(t, json.Unmarshal(f.request(t, http.MethodGet, path, nil, http.StatusOK), &report))
						if n := report.Kinds.DocumentBlock.Items; n != int64(want) {
							t.Errorf("%s counted %d windows before the worker ran; want %d", path, n, want)
						}
					}
					drain(t, w, f)
					if got := number(t, f, `select coalesce(sum(items), 0)::bigint from search_upkeep_counts where kind = 'document_block'`); got != want {
						t.Fatalf("counted %d windows; want %d", got, want)
					}
					if n := number(t, f, `select count(*) from search_upkeep_window_ages where id = $1`, id); !control && n != 0 {
						t.Fatal("a window with a newer queued text was left in the stored age table")
					}
				})
			}
		}
	}
}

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
