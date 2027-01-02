package upkeep_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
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
					f := openFixture(t)
					f.api(t)
					w, _ := f.worker(t)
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
					var report model.SearchCoverage
					must(t, json.Unmarshal(f.request(t, http.MethodGet, coveragePath, nil, http.StatusOK), &report))
					if n := report.Kinds.DocumentBlock.Items; n != int64(want) {
						t.Errorf("%s counted %d windows before the worker ran; want %d", coveragePath, n, want)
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

func tryLockSlot(t *testing.T, f *fixture, slot upkeep.Slot) error {
	t.Helper()
	tx := begin(t, f, pgx.ReadCommitted)
	exec(t, tx, `set local lock_timeout = '50ms'`)
	_, err := tx.Exec(t.Context(), `select search_upkeep_touch_slots(array[search_upkeep_slot($1, $2)])`, slot.Kind, slot.Owner)
	must(t, tx.Rollback(t.Context()))
	return err
}

func TestAnAsksWindowBelongsToTheOwnerOfItsAsk(t *testing.T) {
	f := openFixture(t)
	exec(t, f.Pool, requestWriterSeed)
	const (
		document   = "d0000000-0000-4000-8000-000000000003"
		onIssue    = "a0000000-0000-4000-8000-000000000001"
		onDocument = "a0000000-0000-4000-8000-000000000002"
		gone       = "a0000000-0000-4000-8000-000000000003"
	)
	exec(t, f.Pool, `insert into artifacts (id, project_key, slug, name, kind, created_by)
		values ($1, 'SEEN', 'notes', 'Notes', 'doc', '{"kind":"user","id":"owner@example.com"}')`, document)
	exec(t, f.Pool, `insert into asks (id, issue_key, artifact_id, author, question) values
		($1, 'SEEN-1', null, '{"kind":"user","id":"owner@example.com"}', 'On an issue?'),
		($2, null, $3, '{"kind":"user","id":"owner@example.com"}', 'On a document?')`, onIssue, onDocument, document)
	windows := []string{"ask/" + onIssue + "#b1", "ask/" + onDocument + "#b1", "ask/" + gone + "#b1"}
	owners, err := upkeep.ItemOwners(t.Context(), f.Pool, []string{"ask_part", "ask_part", "ask_part"}, windows)
	must(t, err)
	if want := []store.Owner{store.IssueOwner("SEEN-1"), store.ArtifactOwner(document), {}}; !slices.Equal(owners, want) {
		t.Fatalf("the windows %v belong to %v, want %v", windows, owners, want)
	}
}

func TestTheEmbeddingTriggerLocksOnlyChangedInputs(t *testing.T) {
	for _, table := range []string{"embeddings", "embedding_queue"} {
		t.Run(table, func(t *testing.T) {
			f := openFixture(t)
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
				{"text presence", "text_snapshot = ' '", true},
				{"hash", "content_hash = 'changed'", true},
				{"age", "pending_since = pending_since + interval '1 hour'", true},
				{"key", "id = id || '-moved'", true},
				{"ignored new kind", "kind = 'document'", true},
			}
			if table == "embeddings" {
				cases = append(cases,
					updateCase{"time of the vector", "embedded_at = now()", false},
					updateCase{"vector absence", "embedding = null", true},
					updateCase{"embedded hash", "embedded_hash = 'changed'", true},
					updateCase{"model", "model = 'another-model'", true})
			} else {
				cases = append(cases,
					updateCase{"retry", "attempt_count = attempt_count + 1, confirmed_failures = confirmed_failures + 1, next_attempt_at = now() + interval '1 minute'", false},
					updateCase{"dead model", "dead_model = 'another-model'", false},
					updateCase{"dead", "dead = true", true})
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

func TestAMixedEmbeddingUpdateTouchesOnlyChangedKeys(t *testing.T) {
	for _, table := range []string{"embeddings", "embedding_queue"} {
		t.Run(table, func(t *testing.T) {
			f := openFixture(t)
			exec(t, f.Pool, `update search_upkeep_state set activated_at = now() where id`)
			const kind = "document_block"
			const changed = "abbbd8bd-aed7-41e1-9c4c-8e098012643a#b1"
			const unchanged = "53cc19b4-269c-44a7-8bdf-5a21908c1db5#b1"
			ids := []string{changed, unchanged}
			exec(t, f.Pool, `insert into embeddings
				(kind, id, text_snapshot, content_hash, embedded_hash, model, embedding, pending_since)
				select $1, id, 'Stored text', $3, $3, 'test-model', $4::text::vector, '2025-01-01'
				from unnest($2::text[]) as k(id)`, kind, ids, hash("Stored text"), vector)
			set := "embedded_at = now(), model = case when id = $1 then 'another-model' else model end"
			if table == "embedding_queue" {
				exec(t, f.Pool, `insert into embedding_queue (kind, id, text_snapshot, content_hash)
					select kind, id, text_snapshot, content_hash from embeddings`)
				set = "next_attempt_at = now() + interval '2 minutes', dead = (id = $1)"
			}
			exec(t, f.Pool, `create table test_age_writes (id text);
				create function test_record_age_write() returns trigger language plpgsql as $$
				begin insert into test_age_writes values (new.id); return new; end $$;
				create trigger test_record_age_write before insert on search_upkeep_window_ages
				for each row execute function test_record_age_write()`)
			tx := begin(t, f, pgx.ReadCommitted)
			exec(t, tx, `update `+table+` set `+set+`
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
