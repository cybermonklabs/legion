package embedqueue

import (
	"context"
	"errors"
	"maps"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/embed/embedtest"
	"github.com/sjawhar/envoy/internal/dispatch/retry"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/kepttriggers"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func queueTestWindow(t *testing.T, db *store.Store, id, text string) {
	t.Helper()
	mustExec(t, db.Pool, `select embedding_window_enqueue('document_block',$1,$2,array['b1'])`, id, text)
}

func TestTheQueueEmbedsOnlyUnderItsHold(t *testing.T) {
	for _, schema := range []string{"expand", "contract"} {
		t.Run(schema, func(t *testing.T) {
			db := storetest.Open(t)
			if schema == "contract" {
				mustExec(t, db.Pool, kepttriggers.DropSQL)
			}
			queueTestWindow(t, db, "held#1", "One owed window")
			model := newPlaceEmbedder(configuredIdentity)
			deps, hold := takeTestQueue(t, Deps{Store: db, Embedder: model})
			if n, _, _, _, err := ProcessBatch(t.Context(), deps); err != nil || n != 0 || len(model.calls) != 0 {
				t.Fatalf("with the gate off: %d stored, %d model calls, %v", n, len(model.calls), err)
			}
			activateTestQueue(t, db)
			other := deps
			other.Holder = uuid.New()
			if n, _, _, _, err := ProcessBatch(t.Context(), other); !errors.Is(err, duty.ErrHoldLost) || n != 0 || len(model.calls) != 0 {
				t.Fatalf("without its own hold: %d stored, %d calls, %v", n, len(model.calls), err)
			}
			releaseTestQueue(t, hold)

			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			done := make(chan struct{})
			embedded := make(chan string, 1)
			modelCall := &oneTextEmbedder{call: func(text string) ([][]float32, error) {
				var holder uuid.UUID
				err := db.Pool.QueryRow(ctx, `select holder from duty_holds where name=$1 and expires_at > now()`, HoldName).Scan(&holder)
				if err != nil || holder == uuid.Nil {
					return nil, errors.New("model called without a live queue hold")
				}
				embedded <- text
				return fakeVectors(1), nil
			}}
			go func() {
				defer close(done)
				Run(ctx, Deps{Store: db, Embedder: modelCall, Leases: deps.Leases})
			}()
			defer func() { cancel(); testwait.Receive(t, "the holder to stop", done) }()
			if got := testwait.Receive(t, "a call made under the queue hold", embedded); got != "One owed window" {
				t.Fatalf("model received %q", got)
			}
			testwait.Eventually(t, "the held model result to be stored", func() bool { return queueLength(t, db) == 0 })
		})
	}
}

type oneTextEmbedder struct {
	bedrockShaped
	call func(string) ([][]float32, error)
}

func (m *oneTextEmbedder) Limits() embed.Limits {
	limits := m.bedrockShaped.Limits()
	limits.MaxBatchTexts = 1
	return limits
}

func (m *oneTextEmbedder) Embed(_ context.Context, texts []string, _ embed.InputType) ([][]float32, error) {
	return m.call(texts[0])
}

func queueLength(t *testing.T, db *store.Store) int {
	t.Helper()
	var n int
	if err := db.Pool.QueryRow(t.Context(), `select count(*) from embedding_queue`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestATakeoverWhileABatchIsOutstandingStoresEachResultOnce(t *testing.T) {
	for _, schema := range []string{"expand", "contract"} {
		t.Run(schema, func(t *testing.T) {
			db := storetest.Open(t)
			if schema == "contract" {
				mustExec(t, db.Pool, kepttriggers.DropSQL)
			}
			activateTestQueue(t, db)
			queueTestWindow(t, db, "takeover#1", "late success")
			queueTestWindow(t, db, "takeover#2", "late failure")
			queueTestWindow(t, db, "takeover#3", "not yet taken")
			mustExec(t, db.Pool, `create table embed_stores(id text);
				create function witness_embed_store() returns trigger language plpgsql as $$
				begin insert into embed_stores values (new.id); return new; end $$;
				create trigger witness_embed_store after insert or update on embeddings
				for each row when (new.embedding is not null) execute function witness_embed_store()`)
			started := make(chan string, 3)
			finish := make(chan struct{})
			defer func() {
				select {
				case <-finish:
				default:
					close(finish)
				}
			}()
			former := &oneTextEmbedder{call: func(text string) ([][]float32, error) {
				started <- text
				<-finish
				if text == "late failure" {
					return nil, embedtest.FakeThrottleError{Code: "ThrottlingException"}
				}
				return fakeVectors(1), nil
			}}
			deps, first := takeTestQueue(t, Deps{Store: db, Embedder: former})
			done := make(chan error, 1)
			go func() { done <- scan(t.Context(), deps) }()
			a := testwait.Receive(t, "one outstanding call", started)
			b := testwait.Receive(t, "another outstanding call", started)
			if a == b || a == "not yet taken" || b == "not yet taken" {
				t.Fatalf("the two batches called for %q and %q", a, b)
			}
			if err := first.Lapse(t.Context()); err != nil {
				t.Fatal(err)
			}
			second, _ := takeTestQueue(t, Deps{Store: db, Embedder: &fakeEmbedder{}})
			close(finish)
			if err := testwait.Receive(t, "the former holder's outstanding batches to finish", done); !errors.Is(err, duty.ErrHoldLost) {
				t.Fatalf("former holder accepted a late result: %v", err)
			}
			var stores, attempts int
			if err := db.Pool.QueryRow(t.Context(), `select (select count(*) from embed_stores),
				(select coalesce(sum(attempt_count),0) from embedding_queue)`).Scan(&stores, &attempts); err != nil || stores != 0 || attempts != 0 || queueLength(t, db) != 3 {
				t.Fatalf("former holder left %d stores and %d attempts: %v", stores, attempts, err)
			}
			if n, failed, _, _, err := ProcessBatch(t.Context(), second); err != nil || n != 3 || failed != 0 {
				t.Fatalf("successor stored %d, failed %d, %v", n, failed, err)
			}
			var repeated int
			if err := db.Pool.QueryRow(t.Context(), `select count(*), count(*)-count(distinct id) from embed_stores`).Scan(&stores, &repeated); err != nil || stores != 3 || repeated != 0 || queueLength(t, db) != 0 {
				t.Fatalf("want one store per item, got %d stores, %d repeats and %d still queued: %v", stores, repeated, queueLength(t, db), err)
			}
		})
	}
}

func vectorVersions(t *testing.T, db *store.Store) map[string][2]string {
	t.Helper()
	rows, err := db.Pool.Query(t.Context(), `select kind||'/'||id, ctid::text, xmin::text from embeddings`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	got := make(map[string][2]string)
	for rows.Next() {
		var key, ctid, xmin string
		if err := rows.Scan(&key, &ctid, &xmin); err != nil {
			t.Fatal(err)
		}
		got[key] = [2]string{ctid, xmin}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return got
}

func TestNoWriteOfTheQueueWritesAVectorRow(t *testing.T) {
	for _, schema := range []string{"expand", "contract"} {
		t.Run(schema, func(t *testing.T) {
			db := storetest.Open(t)
			seedIssue(t, db, "NOWR", "NOWR-1", "A labelled vector row")
			seedIssue(t, db, "NOWR", "NOWR-2", "The stored text before the edit")
			for _, key := range []string{"NOWR-1", "NOWR-2"} {
				embedRowAs(t, db.Pool, "issue", key, embed.BedrockModel)
			}
			if schema == "contract" {
				mustExec(t, db.Pool, kepttriggers.DropSQL)
			}
			activateTestQueue(t, db)
			mustExec(t, db.Pool, `update issues set title='An edit whose model call fails' where key='NOWR-2'`)
			mustExec(t, db.Pool, `insert into embedding_queue (kind,id,text_snapshot,content_hash,project_key)
				select 'issue',key,title,`+contentHash("title")+`,project_key from issues where key='NOWR-2'`)
			before := vectorVersions(t, db)
			assertUnchanged := func(stage string) {
				t.Helper()
				if got := vectorVersions(t, db); !maps.Equal(got, before) {
					t.Fatalf("%s changed embeddings: before %v, after %v", stage, before, got)
				}
			}
			deps, _ := takeTestQueue(t, Deps{Store: db, Embedder: &fakeEmbedder{err: embedtest.FakeThrottleError{Code: "ThrottlingException"}}})
			assertUnchanged("taking the hold")
			var expires time.Time
			if err := db.Pool.QueryRow(t.Context(), `select expires_at from duty_holds where name=$1`, HoldName).Scan(&expires); err != nil {
				t.Fatal(err)
			}
			testwait.Eventually(t, "the hold to renew", func() bool {
				var renewed bool
				if err := db.Pool.QueryRow(t.Context(), `select expires_at > $2 from duty_holds where name=$1`, HoldName, expires).Scan(&renewed); err != nil {
					t.Fatal(err)
				}
				return renewed
			})
			assertUnchanged("renewing the hold")
			if n, failed, blocked, throttled, err := ProcessBatch(t.Context(), deps); err != nil || n != 0 || failed != 1 || blocked || !throttled {
				t.Fatalf("failure: %d stored, %d failed, blocked %t, throttled %t, %v", n, failed, blocked, throttled, err)
			}
			assertUnchanged("a failed call and its retry")
			if _, err := (CountsDeps{Store: db}).recountHead(t.Context()); err != nil {
				t.Fatal(err)
			}
			assertUnchanged("recount")
			if _, err := db.FillEmbeddingProjectKeys(t.Context()); err != nil {
				t.Fatal(err)
			}
			assertUnchanged("project-key fill")
			mustExec(t, db.Pool, `update embedding_queue set confirmed_failures=$1,next_attempt_at=now() where id='NOWR-2'`, retry.DeadLetterAttempts-1)
			rows, err := scanPending(t.Context(), deps, nil)
			if err != nil || len(rows) != 1 || retryRows(t.Context(), deps, rows, true) {
				t.Fatalf("dead mark: %d rows, %v", len(rows), err)
			}
			if schema == "contract" {
				assertUnchanged("dead mark")
			} else {
				after := vectorVersions(t, db)
				key := "issue/NOWR-2"
				if before[key][1] == after[key][1] || len(before) != len(after) || before["issue/NOWR-1"] != after["issue/NOWR-1"] {
					t.Fatalf("dead mark changed the wrong row versions: before %v, after %v", before, after)
				}
				var marked bool
				if err := db.Pool.QueryRow(t.Context(), `select dead and dead_model=$1 from embeddings where id='NOWR-2'`, deps.Embedder.Identity()).Scan(&marked); err != nil || !marked {
					t.Fatalf("kept row dead mark: %t, %v", marked, err)
				}
			}
		})
	}
}
