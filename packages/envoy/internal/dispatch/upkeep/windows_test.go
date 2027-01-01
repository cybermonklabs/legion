package upkeep_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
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
					firstLevel, secondLevel := pgx.ReadCommitted, level
					if firstKind == "queued" {
						firstWrite, secondWrite = queueWrite, vectorWrite
						firstLevel, secondLevel = level, pgx.ReadCommitted
					}
					first, second := begin(t, f, firstLevel), begin(t, f, secondLevel)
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
						if secondLevel == pgx.RepeatableRead {
							sqlState(t, err, pgerrcode.SerializationFailure)
							must(t, second.Rollback(t.Context()))
							second = begin(t, f, secondLevel)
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
		if err := refs.WriteDocumentWindows(t.Context(), tx, artifact, md, []pmdoc.BlockOffset{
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

const releaseBeforeEmbeddingScan = `
	with head as (
		select kind, id, (text_snapshot !~ '[^[:space:]]') as nothing from embeddings
		where embedded_hash is distinct from content_hash
		  and next_attempt_at <= now() and not dead
		order by next_attempt_at, kind, id limit $1 for update skip locked
	), settled as (
		update embeddings e
		set embedding = null, embedded_hash = e.content_hash, model = $2::text, embedded_at = now(),
		    attempt_count = 0, confirmed_failures = 0, dead = false, dead_model = null, next_attempt_at = now()
		from head where head.nothing and e.kind = head.kind and e.id = head.id
		returning e.kind, e.id
	), claimed as (
		update embeddings e set next_attempt_at = now() + interval '2 minutes'
		from head where not head.nothing and e.kind = head.kind and e.id = head.id
		returning e.kind, e.id, e.text_snapshot, e.content_hash, e.attempt_count, e.confirmed_failures
	)
	select (select count(*) from claimed), (select count(*) from settled)`

func tryLockSlot(t *testing.T, f *fixture, slot upkeep.Slot) error {
	t.Helper()
	tx := begin(t, f, pgx.ReadCommitted)
	exec(t, tx, `set local lock_timeout = '50ms'`)
	_, err := tx.Exec(t.Context(), `select search_upkeep_touch_slots(array[search_upkeep_slot($1, $2)])`, slot.Kind, slot.Owner)
	must(t, tx.Rollback(t.Context()))
	return err
}

func TestAClaimOfTheOldShapeTakesNoUpkeepSlot(t *testing.T) {
	f := openFixture(t, false)
	exec(t, f.Pool, `update search_upkeep_state set activated_at = now() where id`)
	const kind, id = "document_block", "abbbd8bd-aed7-41e1-9c4c-8e098012643a#b1"
	exec(t, f.Pool, `insert into embeddings
		(kind, id, text_snapshot, content_hash, embedded_hash, model, embedding, pending_since)
		values ($1, $2, 'Pending text', $3, 'an older hash', 'test-model', $4::text::vector, '2025-01-02'),
		       ($1, $2 || '-stored', 'Stored text', $5, $5, 'test-model', $4::text::vector, '2025-01-01')`,
		kind, id, hash("Pending text"), vector, hash("Stored text"))
	exec(t, f.Pool, `delete from search_upkeep_marks`)
	if n := number(t, f, `select count(*) from search_upkeep_window_ages`); n != 1 {
		t.Fatalf("seed left %d stored ages, want 1", n)
	}
	state := func(q store.Queryer) string {
		t.Helper()
		var snapshot string
		must(t, q.QueryRow(t.Context(), `select jsonb_build_object(
			'marks', (select jsonb_agg(m order by id) from search_upkeep_marks m),
			'ages', (select jsonb_agg(to_jsonb(a) || jsonb_build_object('xmin', a.xmin::text)
				order by kind, id) from search_upkeep_window_ages a))::text`).Scan(&snapshot))
		return snapshot
	}
	before := state(f.Pool)
	claim := begin(t, f, pgx.ReadCommitted)
	var claimed, settled int
	must(t, claim.QueryRow(t.Context(), releaseBeforeEmbeddingScan, 10, "test-model").Scan(&claimed, &settled))
	if claimed != 1 || settled != 0 {
		t.Fatalf("scan claimed %d rows and settled %d; want 1 and 0", claimed, settled)
	}
	if after := state(claim); after != before {
		t.Fatalf("claim changed marks or stored ages:\nbefore %s\nafter  %s", before, after)
	}
	slot := upkeep.ItemSlot(kind, id)
	must(t, tryLockSlot(t, f, slot))
	must(t, claim.Rollback(t.Context()))

	write := begin(t, f, pgx.ReadCommitted)
	exec(t, write, `update embeddings set content_hash = 'a different hash' where kind = $1 and id = $2`, kind, id)
	sqlState(t, tryLockSlot(t, f, slot), pgerrcode.LockNotAvailable)
}

func TestTheEmbeddingTriggerLocksOnlyChangedInputs(t *testing.T) {
	for _, table := range []string{"embeddings", "embedding_queue"} {
		t.Run(table, func(t *testing.T) {
			f := openFixture(t, false)
			exec(t, f.Pool, `update search_upkeep_state set holder = '53cc19b4-269c-44a7-8bdf-5a21908c1db5' where id`)
			const kind, id = "document_block", "abbbd8bd-aed7-41e1-9c4c-8e098012643a#b1"
			exec(t, f.Pool, `insert into embeddings
				(kind, id, text_snapshot, content_hash, embedded_hash, model, embedding, pending_since)
				values ($1, $2, 'Stored text', $3, $3, 'test-model', $4::text::vector, '2025-01-01')`,
				kind, id, hash("Stored text"), vector)
			if table == "embedding_queue" {
				exec(t, f.Pool, `insert into embedding_queue (kind, id, text_snapshot, content_hash, pending_since)
					values ($1, $2, 'Queued text', $3, '2025-01-02')`, kind, id, hash("Queued text"))
			}
			type updateCase struct {
				name, set string
				locks     bool
			}
			cases := []updateCase{
				{"claim or renewal", "next_attempt_at = now() + interval '2 minutes'", false},
				{"retry", "attempt_count = attempt_count + 1, confirmed_failures = confirmed_failures + 1, next_attempt_at = now() + interval '1 minute'", false},
				{"dead model", "dead_model = 'another-model'", false},
				{"text presence", "text_snapshot = ' '", true},
				{"hash", "content_hash = 'changed'", true},
				{"age", "pending_since = pending_since + interval '1 hour'", true},
				{"key", "id = id || '-moved'", true},
				{"ignored new kind", "kind = 'document'", true},
			}
			if table == "embeddings" {
				cases = append(cases,
					updateCase{"dead old shape", "dead = true", false},
					updateCase{"vector absence", "embedding = null", true},
					updateCase{"embedded hash", "embedded_hash = 'changed'", true},
					updateCase{"model", "model = 'another-model'", true})
			} else {
				cases = append(cases, updateCase{"dead", "dead = true", true})
			}
			for _, tc := range cases {
				t.Run(tc.name, func(t *testing.T) {
					tx := begin(t, f, pgx.ReadCommitted)
					exec(t, tx, `update `+table+` set `+tc.set+` where kind = $1 and id = $2`, kind, id)
					err := tryLockSlot(t, f, upkeep.ItemSlot(kind, id))
					if tc.locks {
						sqlState(t, err, pgerrcode.LockNotAvailable)
					} else {
						must(t, err)
					}
				})
			}
		})
	}
}

// The older shape is seeded before the activation, because embedding_windows_enqueue does not write
// it once upkeep is active.
func TestTheOldScanSettlesBlankTextWithoutASlotWhileTheGateIsOff(t *testing.T) {
	for _, marking := range []bool{false, true} {
		t.Run(fmt.Sprintf("marking=%t", marking), func(t *testing.T) {
			f := openFixture(t, false)
			if !marking {
				registerOlder(t, f)
			}
			const kind, id = "document_block", "abbbd8bd-aed7-41e1-9c4c-8e098012643a#b1"
			slot := upkeep.ItemSlot(kind, id)
			exec(t, f.Pool, `select embedding_windows_enqueue($1, $2,
				'[{"suffix":"b1","text":"Queued text","covers":["b1"]},
				  {"suffix":"b2","text":"Pending sibling","covers":["b2"]}]')`, slot.Kind, slot.Owner)
			exec(t, f.Pool, `update embeddings set embedding = $3::text::vector,
				embedded_hash = content_hash, model = 'test-model'
				where kind = $1 and id = $2`, kind, id, vector)
			exec(t, f.Pool, `select embeddings_enqueue_window($1, $2, ' ', array['b1'])`, kind, id)
			var reachable bool
			must(t, f.Pool.QueryRow(t.Context(), `select e.text_snapshot !~ '[^[:space:]]'
				and q.text_snapshot ~ '[^[:space:]]' and e.embedding is not null
				and e.embedded_hash = q.content_hash and e.embedded_hash is distinct from e.content_hash
				from embeddings e join embedding_queue q using (kind, id)
				where e.kind = $1 and e.id = $2`, kind, id).Scan(&reachable))
			if !reachable {
				t.Fatal("the two writers did not leave the blank old shape with a matched queued text")
			}
			if marking {
				exec(t, f.Pool, `update search_upkeep_state set activated_at = now() where id`)
			}
			exec(t, f.Pool, `delete from search_upkeep_marks`)
			tx := begin(t, f, pgx.ReadCommitted)
			var claimed, settled int
			must(t, tx.QueryRow(t.Context(), releaseBeforeEmbeddingScan, 10, "test-model").Scan(&claimed, &settled))
			if claimed != 1 || settled != 1 {
				t.Fatalf("scan claimed %d rows and settled %d; want 1 and 1", claimed, settled)
			}
			var marks, matched, unmatched, ages int
			must(t, tx.QueryRow(t.Context(), `select count(*),
				coalesce(sum(items) filter (where (key::jsonb->>1)::boolean), 0),
				coalesce(sum(items) filter (where not (key::jsonb->>1)::boolean), 0),
				(select count(*) from search_upkeep_window_ages)
				from search_upkeep_marks where source = 'window' and kind = $1`, kind).
				Scan(&marks, &matched, &unmatched, &ages))
			if marking && (marks != 2 || matched != -1 || unmatched != 1) {
				t.Fatalf("settling left %d marks, matched delta %d and unmatched delta %d; want 2, -1 and 1",
					marks, matched, unmatched)
			}
			if (!marking && marks != 0) || ages != 0 {
				t.Fatalf("settling left %d marks and %d ages; want no marks while the gate is off and no ages", marks, ages)
			}
			err := tryLockSlot(t, f, slot)
			if marking {
				sqlState(t, err, pgerrcode.LockNotAvailable)
			} else {
				must(t, err)
			}
		})
	}
}

func TestAnOldVectorStoreAndAWindowWriteDoNotDeadlock(t *testing.T) {
	oldEmbeddingWriteBesideAWindowWrite(t, false)
}

func TestAnOldBlankSettlementAndAWindowWriteDoNotDeadlock(t *testing.T) {
	oldEmbeddingWriteBesideAWindowWrite(t, true)
}

func oldEmbeddingWriteBesideAWindowWrite(t *testing.T, blank bool) {
	t.Helper()
	for _, older := range []bool{false, true} {
		t.Run(fmt.Sprintf("older registered=%t", older), func(t *testing.T) {
			f := openFixture(t, false)
			if older {
				registerOlder(t, f)
			}
			const kind, id = "document_block", "abbbd8bd-aed7-41e1-9c4c-8e098012643a#b1"
			slot := upkeep.ItemSlot(kind, id)
			const windows = `[{"suffix":"b1","text":"Queued text","covers":["b1"]}]`
			exec(t, f.Pool, `select embedding_windows_enqueue($1, $2, $3::jsonb)`, slot.Kind, slot.Owner, windows)
			const storeVector = `update embeddings e
				set embedding = $3::text::vector, embedded_hash = e.content_hash, model = 'test-model',
				    embedded_at = now(), attempt_count = 0, confirmed_failures = 0, next_attempt_at = now()
				where kind = $1 and id = $2`
			if blank {
				exec(t, f.Pool, storeVector, kind, id, vector)
				exec(t, f.Pool, `select embeddings_enqueue_window($1, $2, ' ', array['b1'])`, kind, id)
			}
			old, head := begin(t, f, pgx.ReadCommitted), begin(t, f, pgx.ReadCommitted)
			exec(t, old, `select from embeddings where kind = $1 and id = $2 for update`, kind, id)
			storetest.HoldUpkeepSlot(t, head, slot.Kind, slot.Owner)
			stored := async(func() error {
				if blank {
					var claimed, settled int
					if err := old.QueryRow(t.Context(), releaseBeforeEmbeddingScan, 10, "test-model").Scan(&claimed, &settled); err != nil {
						return err
					}
					if claimed != 0 || settled != 1 {
						return fmt.Errorf("scan claimed %d and settled %d; want 0 and 1", claimed, settled)
					}
				} else if _, err := old.Exec(t.Context(), storeVector, kind, id, vector); err != nil {
					return err
				}
				return old.Commit(t.Context())
			})
			written := async(func() error {
				if _, err := head.Exec(t.Context(), `select embedding_windows_enqueue($1, $2, $3::jsonb)`,
					slot.Kind, slot.Owner, windows); err != nil {
					return err
				}
				return head.Commit(t.Context())
			})
			must(t, testwait.Receive(t, "the old embedding write to commit", stored))
			must(t, testwait.Receive(t, "the head window write to commit", written))
			if n := number(t, f, `with source as (
				select kind, id, model, pending_since as written_at from embeddings e
				where embedding is not null and embedded_hash = content_hash and text_snapshot ~ '[^[:space:]]'
				  and not exists (select from embedding_queue q where (q.kind, q.id) = (e.kind, e.id))
			)
			select count(*) from source s full join search_upkeep_window_ages a using (kind, id)
			where s.id is null or a.id is null or (s.model, s.written_at) is distinct from (a.model, a.written_at)`); n != 0 {
				t.Fatalf("stored ages differ from source in %d rows", n)
			}
		})
	}
}

func TestAMixedEmbeddingUpdateTouchesOnlyChangedKeys(t *testing.T) {
	for _, table := range []string{"embeddings", "embedding_queue"} {
		t.Run(table, func(t *testing.T) {
			f := openFixture(t, false)
			exec(t, f.Pool, `update search_upkeep_state set activated_at = now() where id`)
			const kind = "document_block"
			const changed = "abbbd8bd-aed7-41e1-9c4c-8e098012643a#b1"
			const unchanged = "53cc19b4-269c-44a7-8bdf-5a21908c1db5#b1"
			ids := []string{changed, unchanged}
			exec(t, f.Pool, `insert into embeddings
				(kind, id, text_snapshot, content_hash, embedded_hash, model, embedding, pending_since)
				select $1, id, 'Stored text', $3, $3, 'test-model', $4::text::vector, '2025-01-01'
				from unnest($2::text[]) as k(id)`, kind, ids, hash("Stored text"), vector)
			set := "model = case when id = $1 then 'another-model' else model end"
			if table == "embedding_queue" {
				exec(t, f.Pool, `insert into embedding_queue (kind, id, text_snapshot, content_hash)
					select kind, id, text_snapshot, content_hash from embeddings`)
				set = "dead = (id = $1)"
			}
			exec(t, f.Pool, `create table test_age_writes (id text);
				create function test_record_age_write() returns trigger language plpgsql as $$
				begin insert into test_age_writes values (new.id); return new; end $$;
				create trigger test_record_age_write before insert on search_upkeep_window_ages
				for each row execute function test_record_age_write()`)
			tx := begin(t, f, pgx.ReadCommitted)
			exec(t, tx, `update `+table+` set next_attempt_at = now() + interval '2 minutes', `+set+`
				where kind = 'document_block' and id = any($2::text[])`, changed, ids)
			for _, id := range ids {
				err := tryLockSlot(t, f, upkeep.ItemSlot(kind, id))
				if id == changed {
					sqlState(t, err, pgerrcode.LockNotAvailable)
				} else {
					must(t, err)
				}
			}
			var recomputed int
			must(t, tx.QueryRow(t.Context(), `select count(*) from test_age_writes where id = $1`, unchanged).Scan(&recomputed))
			if recomputed != 0 {
				t.Fatalf("the mixed update recomputed the unchanged window's age %d times", recomputed)
			}
			if table == "embeddings" {
				must(t, tx.QueryRow(t.Context(), `select count(*) from test_age_writes where id = $1`, changed).Scan(&recomputed))
				if recomputed != 1 {
					t.Fatalf("the mixed update recomputed the changed window's age %d times; want 1", recomputed)
				}
			}
		})
	}
}

// Activation's age fill waits for no window's owner lock and for no upkeep slot, so it never holds
// one window while it waits for another behind a write. It fills the ages of the windows it took and
// leaves a held one to the recount, which repairs every window whose age is missing.
func TestTheAgeFillLeavesAHeldWindow(t *testing.T) {
	t.Parallel()
	began := time.Now()
	for lane := range 12 {
		t.Run(fmt.Sprintf("lane %d", lane), func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			f := openFixture(t, false)
			f.api(t)
			w, _ := f.worker(t)
			rounds, failed := 0, 0
			for time.Since(began) < 30*time.Second {
				rounds++
				free := f.create(t, "An issue whose window the age fill fills", "A paragraph of the free document.")
				held := f.create(t, "An issue whose document a pass windows", "A paragraph of the held document.")
				freeWindow, heldWindow := free.PrimaryArtifactID+"#b1", held.PrimaryArtifactID+"#b1"
				exec(t, f.Pool, `delete from embeddings`)
				for _, window := range []string{freeWindow, heldWindow} {
					exec(t, f.Pool, `select embeddings_enqueue_window('document_block', $1, $2, array['b1'])`, window, "The text of "+window)
				}
				exec(t, f.Pool, `update embeddings set embedding = $1::text::vector, embedded_hash = content_hash, model = 'test-model'
					where embedded_hash is distinct from content_hash`, vector)
				exec(t, f.Pool, `delete from embedding_queue`)
				exec(t, f.Pool, `delete from search_upkeep_window_ages`)
				exec(t, f.Pool, `update search_upkeep_state set marking = false, activated_at = null, ages_filled_at = null, ages_cursor = null, holder = null where id`)
				before := number(t, f, `select count(*) from search_upkeep_window_slots where slot = search_upkeep_slot('document_block', $1)`, free.PrimaryArtifactID)
				pass, err := f.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
				must(t, err)
				storetest.HoldUpkeepSlot(t, pass, "document_block", held.PrimaryArtifactID)
				treatAsAutovacuum(t, w, pass)
				must(t, w.Activate(ctx))
				aged := number(t, f, `select count(*) from search_upkeep_window_ages where kind = 'document_block' and id = $1`, freeWindow)
				if aged != 1 {
					failed++
					fmt.Printf("PROBE FAILED lane=%d round=%d free=%s held=%s slot_before=%d rows=%d matched=%d queued=%d slots=%d ages=%d\n", lane, rounds, freeWindow, heldWindow, before,
						number(t, f, `select count(*) from embeddings where id = $1`, freeWindow),
						number(t, f, `select count(*) from embeddings where id = $1 and embedding is not null and embedded_hash = content_hash`, freeWindow),
						number(t, f, `select count(*) from embedding_queue where id = $1`, freeWindow),
						number(t, f, `select count(*) from search_upkeep_window_slots where slot = search_upkeep_slot('document_block', $1)`, free.PrimaryArtifactID),
						number(t, f, `select count(*) from search_upkeep_window_ages`))
				}
				must(t, pass.Rollback(ctx))
			}
			t.Errorf("PROBE DONE lane=%d rounds=%d failed=%d", lane, rounds, failed)
		})
	}
}

func TestProbeUnusedAgeFill(t *testing.T) { t.Skip(); ageFillBesideAHeldWindow(t, false) }

func ageFillBesideAHeldWindow(t *testing.T, owner bool) {
	t.Helper()
	ctx := t.Context()
	f := openFixture(t, false)
	f.api(t)
	free := f.create(t, "An issue whose window the age fill fills", "A paragraph of the free document.")
	held := f.create(t, "An issue whose document a pass windows", "A paragraph of the held document.")
	freeWindow, heldWindow := free.PrimaryArtifactID+"#b1", held.PrimaryArtifactID+"#b1"
	for _, window := range []string{freeWindow, heldWindow} {
		exec(t, f.Pool, `select embeddings_enqueue_window('document_block', $1, $2, array['b1'])`, window, "The text of "+window)
	}
	exec(t, f.Pool, `update embeddings set embedding = $1::text::vector, embedded_hash = content_hash, model = 'test-model'
		where embedded_hash is distinct from content_hash`, vector)
	exec(t, f.Pool, `delete from embedding_queue`)
	exec(t, f.Pool, `delete from search_upkeep_window_ages`)

	pass := begin(t, f, pgx.ReadCommitted)
	if owner {
		must(t, store.LockOwners(ctx, pass, store.IssueOwner(held.Key)))
	} else {
		storetest.HoldUpkeepSlot(t, pass, "document_block", held.PrimaryArtifactID)
	}
	w, _ := f.worker(t)
	treatAsAutovacuum(t, w, pass)
	must(t, testwait.Receive(t, "the activation to finish while "+held.Key+"'s pass holds its document",
		async(func() error { return w.Activate(ctx) })))
	aged := func(window string) int {
		return number(t, f, `select count(*) from search_upkeep_window_ages where kind = 'document_block' and id = $1`, window)
	}
	if aged(freeWindow) != 1 || aged(heldWindow) != 0 {
		t.Fatalf("after the activation the free window has %d age rows and the held one %d, want 1 and 0: the fill leaves the held window",
			aged(freeWindow), aged(heldWindow))
	}
}
