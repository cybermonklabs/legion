package embedqueue

import (
	"context"
	"errors"
	"maps"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/duty"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/embed"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/embed/embedtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/retry"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/kepttriggers"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func queueTestWindow(t *testing.T, db *store.Store, id, text string) {
	t.Helper()
	mustExec(t, db.Pool, `select embedding_windows_enqueue('document_block', split_part($1, '#', 1),
		jsonb_build_array(jsonb_build_object('suffix', split_part($1, '#', 2), 'text', $2::text, 'covers', array['b1'])))`, id, text)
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
			testwait.Eventually(t, "the held model result to be stored", func() bool { return pendingCount(t, db) == 0 })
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

func TestATakeoverWhileABatchIsOutstandingStoresEachResultOnce(t *testing.T) {
	for _, schema := range []string{"expand", "contract"} {
		t.Run(schema, func(t *testing.T) {
			for _, successorFirst := range []bool{false, true} {
				name := "former finishes first"
				if successorFirst {
					name = "successor stores first"
				}
				t.Run(name, func(t *testing.T) {
					takeoverStoresEachResultOnce(t, schema, successorFirst)
				})
			}
		})
	}
}

func takeoverStoresEachResultOnce(t *testing.T, schema string, successorFirst bool) {
	db := storetest.Open(t)
	if schema == "contract" {
		mustExec(t, db.Pool, kepttriggers.DropSQL)
	}
	activateTestQueue(t, db)
	queueTestWindow(t, db, "takeover#1", "late success")
	queueTestWindow(t, db, "takeover#2", "late failure")
	queueTestWindow(t, db, "takeover#3", "not yet taken")
	witnessEmbedStores(t, db)
	started := make(chan string, 3)
	finish := make(chan struct{})
	former := &oneTextEmbedder{call: func(text string) ([][]float32, error) {
		started <- text
		<-finish
		if text == "late failure" {
			return nil, embedtest.FakeThrottleError{Code: "ThrottlingException"}
		}
		return fakeVectors(1), nil
	}}
	deps, first := takeTestQueue(t, Deps{Store: db, Embedder: former})
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	var formerErr error
	go func() {
		defer close(done)
		formerErr = scan(ctx, deps)
	}()
	defer func() {
		select {
		case <-finish:
		default:
			close(finish)
		}
		cancel()
		testwait.ReceiveInCleanup(t, "the former holder's outstanding batches to stop", done)
	}()
	a := testwait.Receive(t, "one outstanding call", started)
	b := testwait.Receive(t, "another outstanding call", started)
	if a == b || a == "not yet taken" || b == "not yet taken" {
		t.Fatalf("the two batches called for %q and %q", a, b)
	}
	if err := first.Lapse(t.Context()); err != nil {
		t.Fatal(err)
	}
	second, _ := takeTestQueue(t, Deps{Store: db, Embedder: &fakeEmbedder{}})
	storeSuccessor := func() {
		t.Helper()
		if n, failed, _, _, err := ProcessBatch(t.Context(), second); err != nil || n != 3 || failed != 0 {
			t.Fatalf("successor stored %d, failed %d, %v", n, failed, err)
		}
	}
	requireSingleStores := func() {
		t.Helper()
		var stores, repeated int
		var repeatedItems []string
		if err := db.Pool.QueryRow(t.Context(), `select count(*), count(*)-count(distinct id),
			array(select id from embed_stores group by id having count(*) > 1 order by id) from embed_stores`).
			Scan(&stores, &repeated, &repeatedItems); err != nil {
			t.Fatal(err)
		}
		if stores != 3 || repeated != 0 {
			t.Fatalf("want one store per item, got %d stores, %d repeats of %v", stores, repeated, repeatedItems)
		}
	}
	if successorFirst {
		storeSuccessor()
		requireSingleStores()
		t.Log("successor committed one store of each item while both former calls remain blocked")
	}
	close(finish)
	testwait.Receive(t, "the former holder's outstanding batches to finish", done)
	if successorFirst {
		requireSingleStores()
	}
	if !errors.Is(formerErr, duty.ErrHoldLost) {
		t.Fatalf("former holder accepted a late result: %v", formerErr)
	}
	if !successorFirst {
		var stores, attempts int
		if err := db.Pool.QueryRow(t.Context(), `select (select count(*) from embed_stores),
			(select coalesce(sum(attempt_count),0) from embedding_queue)`).Scan(&stores, &attempts); err != nil || stores != 0 || attempts != 0 || pendingCount(t, db) != 3 {
			t.Fatalf("former holder left %d stores and %d attempts: %v", stores, attempts, err)
		}
		storeSuccessor()
	}
	requireSingleStores()
	var attempts int
	if err := db.Pool.QueryRow(t.Context(), `select coalesce(sum(attempt_count),0) from embedding_queue`).Scan(&attempts); err != nil || attempts != 0 || pendingCount(t, db) != 0 {
		t.Fatalf("takeover left %d attempts and %d still queued: %v", attempts, pendingCount(t, db), err)
	}
}

func witnessEmbedStores(t *testing.T, db *store.Store) {
	t.Helper()
	mustExec(t, db.Pool, `create table embed_stores(id text);
		create function witness_embed_store() returns trigger language plpgsql as $$
		begin insert into embed_stores values (new.id); return new; end $$;
		create trigger witness_embed_store after insert or update on embeddings
		for each row when (new.embedding is not null) execute function witness_embed_store()`)
}

func TestAQueuedTextAlreadyStoredIsSettledWithoutAModelCall(t *testing.T) {
	for _, schema := range []string{"expand", "contract"} {
		for _, state := range []struct {
			name                     string
			held, oldText, oldCovers bool
		}{
			{name: "the vector holds the queued text", held: true},
			{name: "the vector's row names another text", held: true, oldText: true},
			{name: "the vector's row names other blocks", held: true, oldCovers: true},
			{name: "control: a newer text is queued"},
		} {
			t.Run(schema+"/"+state.name, func(t *testing.T) {
				db := storetest.Open(t)
				if schema == "contract" {
					mustExec(t, db.Pool, kepttriggers.DropSQL)
				}
				stop := headCoverageWorker(t, db, nil)()
				waitForHeadCoverage(t, db)
				stop()
				const window, storedText = "settled#1", "A window its vector already holds"
				seedIssue(t, db, "SETL", "SETL-1", "An issue its vector already holds")
				saveHeadIssueVector(t, db.Pool, "SETL-1", configuredIdentity)
				headWindowVector(t, db.Pool, window, configuredIdentity, storedText, "2025-01-01")
				if state.oldText {
					mustExec(t, db.Pool, `update embeddings set text_snapshot = 'Another text', content_hash = `+contentHash("'Another text'")+`
						where (kind, id) in (('issue', 'SETL-1'), ('document_block', $1))`, window)
				}
				if state.oldCovers {
					mustExec(t, db.Pool, `update embeddings set covers = array['old-block']
						where kind = 'document_block' and id = $1`, window)
				}
				queuedText := storedText
				if !state.held {
					mustExec(t, db.Pool, `update issues set title = 'A newer title' where key = 'SETL-1'`)
					queuedText = "A newer window text"
				}
				mustExec(t, db.Pool, `insert into embedding_queue (kind, id, text_snapshot, content_hash, project_key)
					select 'issue', i.key, t.text, `+contentHash("t.text")+`, i.project_key
					from issues i cross join lateral (select `+issueText+` as text) t where i.key = 'SETL-1'`)
				mustExec(t, db.Pool, `insert into embedding_queue (kind, id, text_snapshot, content_hash)
					values ('document_block', $1, $2, $2)`, window, queuedText)
				if state.oldCovers {
					mustExec(t, db.Pool, `update embedding_queue set covers = array['new-block']
						where kind = 'document_block' and id = $1`, window)
				}
				witnessEmbedStores(t, db)
				before := vectorVersions(t, db)
				model := newPlaceEmbedder(configuredIdentity)
				deps, _ := takeTestQueue(t, Deps{Store: db, Embedder: model})
				if n, failed, blocked, _, err := ProcessBatch(t.Context(), deps); err != nil || n != 2 || failed != 0 || blocked {
					t.Fatalf("the take settled or stored %d, failed %d, blocked %t: %v; want 2, 0", n, failed, blocked, err)
				}
				if queued := pendingCount(t, db); queued != 0 {
					t.Fatalf("the take left %d queue rows, want none", queued)
				}
				var stores, items, current int
				if err := db.Pool.QueryRow(t.Context(), `select (select count(*) from embed_stores),
					(select count(distinct id) from embed_stores),
					(select count(*) from embeddings e where e.embedding is not null and e.model = $1
						and e.embedded_hash = e.content_hash and (e.kind = 'issue' and e.id = 'SETL-1'
							and e.embedded_hash = (select `+issueTextHash+` from issues i where i.key = e.id)
							and e.text_snapshot = (select `+issueText+` from issues i where i.key = e.id)
						or e.kind = 'document_block' and e.id = $2 and e.embedded_hash = $3 and e.text_snapshot = $3))`,
					configuredIdentity, window, queuedText).Scan(&stores, &items, &current); err != nil {
					t.Fatal(err)
				}
				if current != 2 {
					t.Fatalf("%d of the 2 items hold a vector of their queued text after the take", current)
				}
				if state.held {
					wantStores := 0
					if state.oldText {
						wantStores = 2
					} else if state.oldCovers {
						wantStores = 1
					}
					if after := vectorVersions(t, db); len(model.calls) != 0 || stores != wantStores || maps.Equal(before, after) != (wantStores == 0) {
						t.Fatalf("settling called the model %d times and wrote %d vector rows, want 0 and %d; vector rows before %v, after %v",
							len(model.calls), stores, wantStores, before, after)
					}
				} else if len(model.calls) != 1 || stores != 2 || items != 2 {
					t.Fatalf("the newer texts took %d model calls and %d stores of %d items, want 1 call and one store of each of 2",
						len(model.calls), stores, items)
				}
				if state.oldCovers {
					var currentCovers bool
					if err := db.Pool.QueryRow(t.Context(), `select covers = array['new-block'] from embeddings
						where kind = 'document_block' and id = $1`, window).Scan(&currentCovers); err != nil || !currentCovers {
						t.Fatalf("the window's covers are not those of its queued text: %v", err)
					}
					after := vectorVersions(t, db)
					if before["issue/SETL-1"] != after["issue/SETL-1"] {
						t.Fatal("restoring the window's covers wrote the unchanged issue's vector row")
					}
				}
				requireHeadAnswer(t, db, "after the take")
			})
		}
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
			assertUnchanged("a failed call")
			forceEligible(t, db, "issue", "NOWR-2")
			if n, failed, blocked, throttled, err := ProcessBatch(t.Context(), deps); err != nil || n != 0 || failed != 1 || blocked || !throttled {
				t.Fatalf("retry: %d stored, %d failed, blocked %t, throttled %t, %v", n, failed, blocked, throttled, err)
			}
			assertUnchanged("the retry of a failed call")
			mustExec(t, db.Pool, `insert into search_upkeep_counts (kind, model, matched, dead, items)
				select 'component', '', false, false, count(*) + 17 from components
				on conflict (kind, model, matched, dead) do update set items = excluded.items`)
			coverageDrift := func() int64 {
				t.Helper()
				var drift int64
				if err := db.Pool.QueryRow(t.Context(), `select
					(select items from search_upkeep_counts where kind = 'component' and model = '' and not matched and not dead)
					- (select count(*) from components)`).Scan(&drift); err != nil {
					t.Fatal(err)
				}
				return drift
			}
			if drift := coverageDrift(); drift != 17 {
				t.Fatalf("coverage repair fixture has drift %d, want 17", drift)
			}
			active, err := (CountsDeps{Store: db}).recountUpkeep(t.Context())
			if err != nil || !active {
				t.Fatalf("coverage repair returned active=%t, %v", active, err)
			}
			if drift := coverageDrift(); drift != 0 {
				t.Fatalf("coverage repair left count drift %d", drift)
			}
			assertUnchanged("repairing coverage count drift without changing text")
			clearFixtureIssueMarks(t, db)
			waitsAtItsText := func() bool {
				t.Helper()
				var waits bool
				if err := db.Pool.QueryRow(t.Context(), `select exists (
					select from embedding_queue q join issues i on i.key = q.id
					where q.kind = 'issue' and q.id = 'NOWR-2' and not q.dead
					  and q.text_snapshot = issue_embedding_text(i.title, issue_embedding_spec(i.key))
					  and q.content_hash = `+contentHash("q.text_snapshot")+`)`).Scan(&waits); err != nil {
					t.Fatal(err)
				}
				return waits
			}
			for _, spoiled := range []struct{ state, by string }{
				{"stale", `update embedding_queue set text_snapshot = 'A text the issue no longer has',
					content_hash = ` + contentHash("'A text the issue no longer has'") + ` where kind = 'issue' and id = 'NOWR-2'`},
				{"missing", `delete from embedding_queue where kind = 'issue' and id = 'NOWR-2'`},
			} {
				mustExec(t, db.Pool, spoiled.by)
				if waitsAtItsText() {
					t.Fatalf("the %s queue row still holds the issue's text before the coverage pass", spoiled.state)
				}
				if err := Cover(t.Context(), deps); err != nil {
					t.Fatalf("the coverage pass over a %s queue row: %v", spoiled.state, err)
				}
				if !waitsAtItsText() {
					t.Fatalf("the coverage pass did not repair the %s queue row", spoiled.state)
				}
				assertUnchanged("the coverage pass's repair of a " + spoiled.state + " queue row")
			}
			mustExec(t, db.Pool, `create table vector_row_updates(kind text, id text);
				create function witness_vector_row_update() returns trigger language plpgsql as $$
				begin insert into vector_row_updates values (new.kind, new.id); return new; end $$;
				create trigger witness_vector_row_update after update on embeddings
				for each row execute function witness_vector_row_update()`)
			mustExec(t, db.Pool, `update embedding_queue set confirmed_failures=$1,next_attempt_at=now() where id='NOWR-2'`, retry.DeadLetterAttempts-1)
			rows, _, err := scanPending(t.Context(), deps, nil, scanStart)
			if err != nil || len(rows) != 1 {
				t.Fatalf("dead mark: %d rows, %v", len(rows), err)
			}
			written, failed := retryRows(t.Context(), deps, rows, true)
			if failed || len(written) != 1 || !written[rows[0].key()] {
				t.Fatalf("dead mark: written %v, failed %t", written, failed)
			}
			var queuedDead bool
			var queuedModel string
			if err := db.Pool.QueryRow(t.Context(),
				`select dead, coalesce(dead_model, '') from embedding_queue where kind = 'issue' and id = 'NOWR-2'`).Scan(&queuedDead, &queuedModel); err != nil {
				t.Fatal(err)
			}
			if !queuedDead || queuedModel != deps.Embedder.Identity() {
				t.Fatalf("queue dead mark: dead=%t dead_model=%q, want true and %q", queuedDead, queuedModel, deps.Embedder.Identity())
			}
			wantUpdates := 0
			if schema == "expand" {
				wantUpdates = 1
			}
			var updates, targetUpdates int
			if err := db.Pool.QueryRow(t.Context(), `select count(*),
				count(*) filter (where kind = 'issue' and id = 'NOWR-2') from vector_row_updates`).Scan(&updates, &targetUpdates); err != nil {
				t.Fatal(err)
			}
			if updates != wantUpdates || targetUpdates != wantUpdates {
				t.Fatalf("dead mark wrote %d vector-row versions, %d for its item; want %d for its item only",
					updates, targetUpdates, wantUpdates)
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

func TestTheQueuesReleaseBoundIsTwoSecondsUnlessShorter(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		timeout time.Duration
		want    time.Duration
	}{
		{name: "zero", timeout: 0, want: 2 * time.Second},
		{name: "above two seconds", timeout: 5 * time.Second, want: 2 * time.Second},
		{name: "below two seconds", timeout: 90 * time.Millisecond, want: 90 * time.Millisecond},
	} {
		if got := (Deps{ReleaseTimeout: row.timeout}).releaseBound(); got != row.want {
			t.Errorf("%s: Deps{ReleaseTimeout: %v}.releaseBound() = %v, want %v", row.name, row.timeout, got, row.want)
		}
	}
}
