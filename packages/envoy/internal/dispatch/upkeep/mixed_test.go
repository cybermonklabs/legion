package upkeep_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/embedqueue"
	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/retry"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/kepttriggers"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/upkeep"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAMixedRunKeepsEveryItemAndCount(t *testing.T) {
	for _, dropped := range []bool{false, true} {
		t.Run(fmt.Sprintf("dropped=%t", dropped), func(t *testing.T) {
			f := openFixture(t, dropped)
			reimport := serveArchitecture(t, f)
			w, _ := f.worker(t)
			must(t, w.Activate(t.Context()))
			windows := f.mixedWrites(t, f.countedWrites(t, reimport))
			f.requireMixedRunKept(t, w, windows)
		})
	}
}

// The mixed run loses no item and no count when the work stops before one batch's commit and again
// after another batch's commit. The stopped batch holds every mark the run has written by then; the
// embedder's results and its dead mark, which requireMixedRunKept writes afterwards, cross no stop.
// No later write touches the issue created first, so only the stopped batch's mark can queue it.
func TestAMixedRunAcrossAStoppedWorkerKeepsEveryItemAndCount(t *testing.T) {
	for _, dropped := range []bool{false, true} {
		t.Run(fmt.Sprintf("dropped=%t", dropped), func(t *testing.T) {
			f := openFixture(t, dropped)
			reimport := serveArchitecture(t, f)
			w, hold := f.worker(t)
			must(t, w.Activate(t.Context()))
			f.create(t, "Unique across the stop", "Only the stopped batch carries this issue's text.")
			windows := f.mixedWrites(t, f.countedWrites(t, reimport))
			const ownMarks = `select count(*) from search_upkeep_marks where source = any($1)`
			marks := number(t, f, ownMarks, upkeep.OwnSources)
			enqueues := number(t, f, `select count(*) from search_upkeep_enqueues`)
			if marks == 0 || marks >= upkeep.BatchSize {
				t.Fatalf("the run left %d marks; want some, and fewer than one batch's %d so the stopped batch holds every one of them", marks, upkeep.BatchSize)
			}

			entered := make(chan struct{})
			w.BeforeBatchCommit(func(ctx context.Context) error {
				close(entered)
				<-ctx.Done()
				return ctx.Err()
			})
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			stopped := async(func() error { _, err := w.Batch(ctx); return err })
			testwait.Receive(t, "the first worker to apply the run's batch without committing it", entered)
			cancel()
			if err := testwait.Receive(t, "the stopped batch to return", stopped); !errors.Is(err, context.Canceled) {
				t.Fatalf("stopped batch: %v", err)
			}
			if got, queued := number(t, f, ownMarks, upkeep.OwnSources), number(t, f, `select count(*) from search_upkeep_enqueues`); got != marks || queued != enqueues {
				t.Fatalf("the stopped batch left %d marks and %d enqueues; want its %d and %d, nothing of it committed", got, queued, marks, enqueues)
			}
			must(t, hold.Release(t.Context()))

			next, nextHold := f.worker(t)
			if _, err := w.Batch(t.Context()); !errors.Is(err, duty.ErrHoldLost) {
				t.Fatalf("the former holder applied a batch or returned another error: %v", err)
			}
			next.MarkBatchSize(2)
			if progressed, err := next.Batch(t.Context()); err != nil || !progressed {
				t.Fatalf("the restarted worker's first batch = %t, %v; want a committed batch", progressed, err)
			}
			if left := number(t, f, ownMarks, upkeep.OwnSources); left == 0 || left >= marks {
				t.Fatalf("one committed batch of the restarted worker left %d of %d marks; want some applied and some left", left, marks)
			}
			must(t, nextHold.Release(t.Context()))

			last, _ := f.worker(t)
			f.requireMixedRunKept(t, last, windows)
		})
	}
}

// mixedWrites makes the writes of the mixed run that follow countedWrites, through the API, through
// SQL fixtures and through the paths that append no event, and returns the windows of the issue's
// primary document that the source then wants.
func (f *fixture) mixedWrites(t *testing.T, issue model.Issue) map[itemID]itemState {
	t.Helper()
	doc := "/api/v1/artifacts/" + issue.PrimaryArtifactID
	f.request(t, http.MethodPost, doc+"/edits", map[string]any{"ops": []map[string]string{
		{"op": "replace", "find": "An updated primary document.", "with": "A revised primary document."},
	}}, http.StatusOK)
	f.request(t, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{"body": "A comment on the issue."}, http.StatusCreated)
	f.request(t, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{"question": "Which strategy should ship?"}, http.StatusCreated)
	f.agentUpload(t, "/api/v1/agents/01a1058e-f14f-7684-87eb-3dc885955551/artifacts")
	f.makeDocumentUnloadable(t, issue.PrimaryArtifactID)
	f.request(t, http.MethodPost, doc+"/rebuild", map[string]string{"markdown": "The rescued primary document."}, http.StatusOK)
	pending := f.insertedComment(t, "/api/v1", issue, "rescued ")
	before := number(t, f, `select count(*) from artifact_versions where artifact_id=$1`, issue.PrimaryArtifactID)
	f.request(t, http.MethodDelete, "/api/v1/comments/"+pending, nil, http.StatusOK)
	if got := number(t, f, `select count(*) from artifact_versions where artifact_id=$1`, issue.PrimaryArtifactID); got != before+1 {
		t.Fatalf("the comment delete left %d versions; want %d after settling the pending insert", got, before+1)
	}

	md, blocks, err := f.documents.TextWithBlocks(t.Context(), issue.PrimaryArtifactID)
	must(t, err)
	tx := begin(t, f, pgx.ReadCommitted)
	must(t, store.LockOwners(t.Context(), tx, store.IssueOwner(issue.Key)))
	must(t, refs.WriteDocumentWindows(t.Context(), tx, issue.PrimaryArtifactID, md, blocks))
	must(t, tx.Commit(t.Context()))
	name := textAt(t, f, `select name from artifacts where id=$1`, issue.PrimaryArtifactID)
	var input []itemblocks.WindowBlock
	for _, block := range blocks {
		input = append(input, itemblocks.WindowBlock{ID: block.ID, Type: block.Type, Text: md[block.From:block.To]})
	}
	windows := map[itemID]itemState{}
	for _, win := range itemblocks.DocumentWindows(name, input) {
		windows[itemID{"document_block", issue.PrimaryArtifactID + "#" + win.IDSuffix}] = itemState{hash(win.Text), "UP"}
	}

	comment := f.createComment(t, issue.Key)
	tx = begin(t, f, pgx.ReadCommitted)
	written, err := refs.WriteItemWindows(t.Context(), tx, refs.ItemComment, comment.ID)
	must(t, err)
	if !written {
		t.Fatal("the block index did not write the comment's windows")
	}
	must(t, tx.Commit(t.Context()))
	if n := number(t, f, `select count(*) from embedding_queue where kind='comment_block' and id like $1`, "comment/"+comment.ID+"#%"); n == 0 {
		t.Fatal("the comment's windows were never queued")
	}
	f.request(t, http.MethodDelete, "/api/v1/comments/"+comment.ID, nil, http.StatusOK)

	destination := f.create(t, "Move the document here", "A specification the move displaces.")
	exec(t, f.Pool, `update artifacts set is_primary=false, slug='displaced-md' where id=$1`, destination.PrimaryArtifactID)
	exec(t, f.Pool, `update artifacts set issue_key=$2 where id=$1`, issue.PrimaryArtifactID, destination.Key)
	exec(t, f.Pool, `update artifacts set is_primary=false where id=$1`, issue.PrimaryArtifactID)
	exec(t, f.Pool, `update artifacts set is_primary=true where id=$1`, issue.PrimaryArtifactID)
	return windows
}

// requireMixedRunKept creates one more issue, drains through w, has the embedder store results and
// mark that issue dead, drains again, and compares every item's embedding state and every coverage
// count with a read of the source.
func (f *fixture) requireMixedRunKept(t *testing.T, w *upkeep.TestWorker, windows map[itemID]itemState) {
	t.Helper()
	failed := f.create(t, "Fixture rejected vector", "Only this issue will fail to embed.")
	drain(t, w, f)
	requireItemState(t, f, windows)

	dev := badVectorEmbedder{Embedder: embed.NewDev()}
	leases := storetest.RawLeases(t, f.Pool)
	id := uuid.New()
	hold, err := duty.TryHold(t.Context(), leases, embedqueue.HoldName, id, duty.HoldOptions{
		TTL: time.Minute, Renew: 5 * time.Second, Margin: 2 * time.Second,
	})
	must(t, err)
	if hold == nil {
		t.Fatal("the embedding hold was not available")
	}
	t.Cleanup(func() { _ = hold.Release(context.Background()) })
	for range retry.DeadLetterAttempts {
		_, _, _, _, err := embedqueue.ProcessBatch(t.Context(), embedqueue.Deps{Store: f.Store, Embedder: dev, Holder: id, Leases: leases})
		must(t, err)
		exec(t, f.Pool, `update embedding_queue set next_attempt_at=now() where not dead`)
	}
	if n := number(t, f, `select count(*) from embedding_queue where dead and kind='issue' and id=$1 and dead_model=$2`, failed.Key, dev.Identity()); n != 1 {
		t.Fatal("the rejected item was not marked dead by the embedder")
	}
	if n := number(t, f, `select count(*) from embedding_queue where not dead`); n != 0 {
		t.Fatalf("the embedder left %d successful items waiting", n)
	}
	drain(t, w, f)
	requireItemState(t, f, windows)
	requireHeadCounts(t, f)
	report, err := embedqueue.Coverage(t.Context(), f.Store, dev.Identity())
	must(t, err)
	compareCoverage(t, "after the mixed run", report, sourceCoverage(t, f, dev.Identity()))
	requireNoMarkLeft(t, f)
}

func TestTheKeptTriggersDroppedBetweenTwoWritesLoseNothing(t *testing.T) {
	f := openFixture(t, false)
	f.api(t)
	database := storetest.SecondProcess(t, f.Store)
	second := &fixture{Store: database}
	second.registerAPI(t)
	w, _ := f.worker(t)
	must(t, w.Activate(t.Context()))
	first := f.create(t, "Written before the drop", "The previous stored specification.")
	other := second.create(t, "Written by another caller", "A second specification.")
	f.title(t, first.Key, "Edited before the drop")

	drop := begin(t, f, pgx.ReadCommitted)
	exec(t, drop, kepttriggers.DropSQL)
	during := second.asyncRequest(t, http.MethodPatch, "/api/v1/issues/"+other.Key, map[string]any{"title": "Edited across the drop"})
	storetest.WaitForLockWaiters(t, drop, 1)
	must(t, drop.Commit(t.Context()))
	answered(t, testwait.Receive(t, "the in-flight API write to commit after the drop", during), http.StatusOK)
	f.title(t, first.Key, "Edited after the drop")
	f.upload(t, other.Key, "spec.md", "Version written after the drop.")
	drain(t, w, f)
	requireItemState(t, f, nil)
	requireHeadCounts(t, f)
	requireCoverageRoutes(t, f, "")
	requireNoMarkLeft(t, f)
}

func (f *fixture) makeDocumentUnloadable(t *testing.T, artifact string) {
	t.Helper()
	must(t, f.documents.Evict(t.Context(), artifact))
	tag, err := f.Pool.Exec(t.Context(), `update doc_updates set update='\xff'::bytea where artifact_id=$1`, artifact)
	must(t, err)
	if tag.RowsAffected() == 0 {
		t.Fatal("there is no document history to make unloadable")
	}
}

func (f *fixture) insertedComment(t *testing.T, prefix string, issue model.Issue, words string) string {
	t.Helper()
	tx := begin(t, f, pgx.ReadCommitted)
	ctx, ledger := f.documents.Join(t.Context(), tx)
	defer ledger.Discard()
	const markID = "inventory-insert"
	_, err := f.documents.MarkQuote(ctx, issue.PrimaryArtifactID, docs.MarkSpec{
		Kind: docs.MarkSuggestion, ID: markID,
		Attrs: &pmdoc.MarkAttrs{Core: pmdoc.SuggestionMarkAttrs{
			ID: pmdoc.Some(markID), By: pmdoc.Some("user:alice"), Kind: pmdoc.Some("insert"),
		}},
	}, words, nil)
	must(t, err)
	must(t, ledger.Commit(t.Context()))
	data := f.request(t, http.MethodPost, prefix+"/issues/"+issue.Key+"/comments", map[string]any{
		"body":       "Propose the inserted words.",
		"anchor":     map[string]string{"artifact": "spec", "mark_id": markID},
		"suggestion": map[string]string{"replace_with": words},
	}, http.StatusCreated)
	var comment model.Comment
	must(t, json.Unmarshal(data, &comment))
	return comment.ID
}

func (f *fixture) agentUpload(t *testing.T, path string) {
	t.Helper()
	body, contentType, err := apitest.MultipartUpload(map[string]string{"name": "notes.txt"},
		"notes.txt", "application/octet-stream", []byte("A file uploaded to an agent's conversation."))
	must(t, err)
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, path, body)
	req.Header.Set("Content-Type", contentType)
	req.Header.Set("X-Dispatch-User", "alice")
	res := httptest.NewRecorder()
	f.handler.ServeHTTP(res, req)
	answered(t, res, http.StatusCreated)
}

type badVectorEmbedder struct{ embed.Embedder }

func (b badVectorEmbedder) Embed(ctx context.Context, texts []string, input embed.InputType) ([][]float32, error) {
	vectors, err := b.Embedder.Embed(ctx, texts, input)
	if err == nil {
		for i, body := range texts {
			if strings.Contains(body, "Fixture rejected vector") {
				vectors[i][0] = float32(math.NaN())
			}
		}
	}
	return vectors, err
}

type itemID struct{ kind, id string }
type itemState struct{ hash, project string }

func requireItemState(t *testing.T, f *fixture, windows map[itemID]itemState) {
	t.Helper()
	ctx := t.Context()
	tx, err := f.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	must(t, err)
	defer tx.Rollback(ctx)
	want := make(map[itemID]itemState, len(windows))
	maps.Copy(want, windows)
	rows, err := tx.Query(ctx, `select key, issue_embedding_text(title, issue_embedding_spec(key)), project_key from issues`)
	must(t, err)
	for rows.Next() {
		var key, body, project string
		must(t, rows.Scan(&key, &body, &project))
		want[itemID{"issue", key}] = itemState{hash(body), project}
	}
	must(t, rows.Err())
	rows, err = tx.Query(ctx, `select coalesce(e.kind,q.kind), coalesce(e.id,q.id),
		coalesce(q.content_hash, e.embedded_hash, ''), coalesce(q.project_key, e.project_key, ''),
		coalesce(q.text_snapshot, e.text_snapshot, '')
		from embeddings e full join embedding_queue q using (kind,id)`)
	must(t, err)
	got := map[itemID]itemState{}
	for rows.Next() {
		var k itemID
		var v itemState
		var body string
		must(t, rows.Scan(&k.kind, &k.id, &v.hash, &v.project, &body))
		if v.hash != "" && v.hash != hash(body) {
			t.Errorf("%+v holds a hash that does not describe its text", k)
		}
		got[k] = v
	}
	must(t, rows.Err())
	keys := map[itemID]bool{}
	for k := range got {
		keys[k] = true
	}
	for k := range want {
		keys[k] = true
	}
	for k := range keys {
		g, inGot := got[k]
		w, inWant := want[k]
		if inGot != inWant || g != w {
			t.Errorf("%s %s holds or waits for %q in project %q (present %t); the source wants %q in project %q (present %t)",
				k.kind, k.id, g.hash, g.project, inGot, w.hash, w.project, inWant)
		}
	}
	if t.Failed() {
		t.FailNow()
	}
}
