package embedqueue

import (
	"context"
	"fmt"
	"math"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const uploadDocuments, uploadTexts = 25, 5000

func queueUpload(t *testing.T, db *store.Store, texts int) {
	t.Helper()
	seedIssue(t, db, "TURN", "TURN-1", "An issue with a large upload")
	mustExec(t, db.Pool, `insert into artifacts (id, issue_key, project_key, slug, name, kind, created_by)
		select md5('upload ' || d)::uuid, 'TURN-1', 'TURN', 'upload-' || d, 'upload-' || d || '.md', 'doc', '{"kind":"user","id":"alice"}'
		from generate_series(1, $1::int) d`, uploadDocuments)
	mustExec(t, db.Pool, `select embedding_windows_enqueue('document_block', md5('upload ' || d)::uuid::text, (
		select jsonb_agg(jsonb_build_object('suffix', 'b' || n, 'text', 'Upload text ' || n, 'covers', array['b' || n]))
		from generate_series(d, $2::int, $1::int) n)) from generate_series(1, $1::int) d`, uploadDocuments, texts)
}

func queueComment(t *testing.T, db *store.Store, issueKey string, texts ...string) (owner string) {
	t.Helper()
	if err := db.Pool.QueryRow(t.Context(), `insert into comments (id, issue_key, author, body)
		values (md5($2)::uuid, $1, '{"kind":"user","id":"alice"}', $2) returning 'comment/' || id`, issueKey, texts[0]).Scan(&owner); err != nil {
		t.Fatalf("insert the comment: %v", err)
	}
	mustExec(t, db.Pool, `select embedding_windows_enqueue('comment_block', $1, (
		select jsonb_agg(jsonb_build_object('suffix', 'b' || n, 'text', text, 'covers', array['b' || n]))
		from unnest($2::text[]) with ordinality w(text, n)))`, owner, texts)
	return owner
}

type turnEmbedder struct {
	bedrockShaped
	maxTexts int
	answers  int
	waiting  chan struct{}
	mu       sync.Mutex
	calls    [][]string
}

func (e *turnEmbedder) Limits() embed.Limits {
	limits := e.bedrockShaped.Limits()
	limits.MaxBatchTexts = e.maxTexts
	return limits
}

func (e *turnEmbedder) Embed(ctx context.Context, texts []string, _ embed.InputType) ([][]float32, error) {
	e.mu.Lock()
	e.calls = append(e.calls, slices.Clone(texts))
	answered := len(e.calls) <= e.answers
	e.mu.Unlock()
	if answered {
		return fakeVectors(len(texts)), nil
	}
	select {
	case e.waiting <- struct{}{}:
	case <-ctx.Done():
	}
	<-ctx.Done()
	return nil, ctx.Err()
}

func requireVectorsAfterTwoBatches(t *testing.T, db *store.Store, texts ...string) {
	t.Helper()
	model := &turnEmbedder{maxTexts: embed.BedrockMaxBatchTexts, answers: 2, waiting: make(chan struct{}, 2)}
	deps, _ := takeTestQueue(t, Deps{Store: db, Embedder: model})
	ctx, cancel := context.WithCancel(t.Context())
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		defer close(model.waiting)
		_ = scan(ctx, deps)
	}()
	stop := func() {
		cancel()
		testwait.ReceiveInCleanup(t, "the scan to return once its context ended", ended)
	}
	defer stop()
	for range 2 {
		testwait.Receive(t, "a later batch to wait at the model in the place of each of the first two, or the scan to end", model.waiting)
	}
	var stored []string
	if err := db.Pool.QueryRow(t.Context(), `select coalesce(array_agg(text_snapshot order by text_snapshot), '{}') from embeddings
		where text_snapshot = any($1) and embedding is not null and embedded_hash = content_hash`, texts).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if len(stored) != len(texts) {
		var first []string
		for _, batch := range model.calls[:min(2, len(model.calls))] {
			first = append(first, batch[0])
		}
		t.Fatalf("after two batches %d of the %d texts %q have their vector, want all: the batches began with %q", len(stored), len(texts), texts, first)
	}
}

func TestACommentWrittenAfterAnUploadIsEmbeddedWithinTwoBatches(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	queueUpload(t, db, uploadTexts)
	queueComment(t, db, "TURN-1", "A comment written after the upload")
	requireVectorsAfterTwoBatches(t, db, "A comment written after the upload")
}

func TestACommentInTheMiddleOfAnUploadIsEmbeddedWithinTwoBatches(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	queueUpload(t, db, uploadTexts)
	texts := []string{"The first block of a comment", "Its second block", "Its third block"}
	queueComment(t, db, "TURN-1", texts...)
	mustExec(t, db.Pool, `with placed as (
			select kind, id, now() - interval '2 hours' + interval '1 second' *
				case kind when 'comment_block' then $1::int else row_number() over (partition by kind order by id) end as due
			from embedding_queue
		)
		update embedding_queue q set next_attempt_at = p.due, pending_since = p.due
		from placed p where (q.kind, q.id) = (p.kind, p.id)`, uploadTexts/2)
	requireVectorsAfterTwoBatches(t, db, texts...)
}

func TestADocumentEditedAfterAnUploadIsEmbeddedWithinTwoBatches(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	seedIssue(t, db, "TURN", "TURN-2", "An issue with a short document")
	document := seedSpec(t, db.Pool, "TURN", "TURN-2", "A short document")
	enqueueWindow(t, db.Pool, "document_block", document, "b1", "A paragraph before its edit", "b1")
	embedRowAs(t, db.Pool, "document_block", document+"#b1", embed.BedrockModel)
	queueUpload(t, db, uploadTexts)
	enqueueWindow(t, db.Pool, "document_block", document, "b1", "A paragraph after its edit", "b1")
	requireVectorsAfterTwoBatches(t, db, "A paragraph after its edit")
}

func TestACommentBehindMoreHeldTextsThanABatchIsEmbeddedWithinTwoBatches(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	queueUpload(t, db, uploadTexts)
	for _, key := range []string{"TURN-2", "TURN-3", "TURN-4"} {
		seedIssue(t, db, "TURN", key, "An issue with comments")
	}
	const heldTexts = 2 * embed.BedrockMaxBatchTexts
	mustExec(t, db.Pool, `insert into comments (issue_key, author, body)
		select 'TURN-' || (2 + n % 2), '{"kind":"user","id":"alice"}', 'Held comment ' || n from generate_series(1, $1::int) n`, heldTexts)
	mustExec(t, db.Pool, `select embedding_windows_enqueue('comment_block', 'comment/' || id,
		jsonb_build_array(jsonb_build_object('suffix', 'b1', 'text', body, 'covers', array['b1']))) from comments`)
	queueComment(t, db, "TURN-4", "A comment of an issue that nobody holds")
	writer, err := db.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = writer.Rollback(context.WithoutCancel(t.Context())) }()
	if err := storetest.LetSitIdle(t.Context(), writer); err != nil {
		t.Fatal(err)
	}
	if err := store.LockOwners(t.Context(), writer, store.IssueOwner("TURN-2"), store.IssueOwner("TURN-3")); err != nil {
		t.Fatalf("hold the owners of %d texts: %v", heldTexts, err)
	}
	requireVectorsAfterTwoBatches(t, db, "A comment of an issue that nobody holds")
	var left int
	if err := db.Pool.QueryRow(t.Context(), `select count(*) from embedding_queue where kind = 'comment_block'`).Scan(&left); err != nil {
		t.Fatal(err)
	}
	if left != heldTexts {
		t.Errorf("%d texts of the held owners wait after the two batches, want all %d", left, heldTexts)
	}
}

func TestAnUploadEndsWithNoTextEmbeddedTwiceWhileOtherTextsTakeTurns(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	const texts = 300
	queueUpload(t, db, texts)
	const free, unwritable = "A comment that nobody holds", "A comment whose vector cannot be written during the scan"
	queueComment(t, db, "TURN-1", free)
	held := queueComment(t, db, "TURN-1", unwritable)
	writer, err := db.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = writer.Rollback(context.WithoutCancel(t.Context())) }()
	if err := storetest.LetSitIdle(t.Context(), writer); err != nil {
		t.Fatal(err)
	}
	storetest.HoldUpkeepSlot(t, writer, "comment_block", held)

	model := &turnEmbedder{maxTexts: texts / 10, answers: math.MaxInt}
	queueClock := newQueueClock(t, db)
	deps, _ := takeTestQueue(t, Deps{Store: db, Embedder: model, Clock: queueClock})
	ended := make(chan error, 1)
	go func() { ended <- scan(t.Context(), deps) }()
	testwait.Until(t, "the scan to end, moved through its pauses on the queue's clock", func() (string, bool) {
		select {
		case err := <-ended:
			if err != nil {
				t.Fatalf("the scan: %v", err)
			}
			return "ended", true
		default:
		}
		armed, moved := queueClock.SetWhen(func(now time.Time, armed []time.Time) (time.Time, bool) {
			if len(armed) == 0 || armed[0].Sub(now) > batchPause {
				return time.Time{}, false
			}
			return armed[0], true
		})
		return fmt.Sprintf("armed %v, moved %t", armed, moved), false
	})
	sent := map[string]int{}
	var turn int
	for call, batch := range model.calls {
		for _, text := range batch {
			sent[text]++
			if text == free {
				turn = call + 1
			}
		}
	}
	if turn > 2 {
		t.Errorf("the comment went to the model in call %d of %d, want one of the first two: the upload's texts left it no turn", turn, len(model.calls))
	}
	for text, times := range sent {
		if times != 1 {
			t.Errorf("%q went to the model %d times in one scan, want once", text, times)
		}
	}
	var stored int
	if err := db.Pool.QueryRow(t.Context(), `select count(*) from embeddings where embedding is not null and embedded_hash = content_hash`).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if left := pendingCount(t, db); stored != texts+1 || left != 1 || len(sent) != texts+2 {
		t.Errorf("the scan sent %d texts, stored %d vectors and left %d texts in the queue, want %d, %d and the one text that it could not write",
			len(sent), stored, left, texts+2, texts+1)
	}
}
