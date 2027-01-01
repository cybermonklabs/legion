package embedqueue

import (
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/kepttriggers"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/upkeep"
)

func requireSettledRow(t *testing.T, db *store.Store, before map[string][2]string, item, text string, wantWrites int) {
	t.Helper()
	var writes, queued int
	var holds bool
	if err := db.Pool.QueryRow(t.Context(), `select
		(select count(*) from vector_writes where kind || '/' || id = $1),
		(select count(*) from embedding_queue where kind || '/' || id = $1),
		coalesce((select embedding is not null and text_snapshot = $2 and content_hash = `+contentHash("$2::text")+`
			and embedded_hash = content_hash from embeddings where kind || '/' || id = $1), false)`,
		item, text).Scan(&writes, &queued, &holds); err != nil {
		t.Fatal(err)
	}
	if queued != 0 || !holds {
		t.Errorf("%s has %d queue rows and holds its current text and hash: %t; want it settled", item, queued, holds)
	}
	if writes != wantWrites {
		t.Errorf("the vector row of %s was written %d times, want %d", item, writes, wantWrites)
	}
	if after := vectorVersions(t, db)[item]; (before[item] == after) != (wantWrites == 0) {
		t.Errorf("the version of the vector row of %s was %v and is %v, want it kept only where nothing is written", item, before[item], after)
	}
}

func TestARepairedIssueThatIsStoredWritesItsVectorRowOnlyWhereItDiffers(t *testing.T) {
	t.Parallel()
	for _, schema := range []string{"expand", "contract"} {
		t.Run(schema, func(t *testing.T) {
			t.Parallel()
			db := storetest.Open(t)
			for _, key := range []string{"SAME-1", "SAME-2"} {
				seedIssue(t, db, "SAME", key, "The title of "+key)
				embedRowAs(t, db.Pool, issueKind, key, foreignIdentity)
			}
			mustExec(t, db.Pool, `insert into embedding_queue (kind, id, text_snapshot, content_hash, project_key)
				select kind, id, 'The title between', `+contentHash("'The title between'")+`, project_key from embeddings where kind = 'issue'`)
			mustExec(t, db.Pool, `update embeddings set text_snapshot = 'The title between', content_hash = `+
				contentHash("'The title between'")+` where kind = 'issue' and id = 'SAME-2'`)
			if schema == "contract" {
				mustExec(t, db.Pool, kepttriggers.DropSQL)
			}
			activateTestQueue(t, db)
			clearFixtureIssueMarks(t, db)
			model := newPlaceEmbedder(foreignIdentity)
			deps, _ := takeTestQueue(t, Deps{Store: db, Embedder: model})
			storetest.WitnessVectorWrites(t, db)
			before := vectorVersions(t, db)
			if err := Cover(t.Context(), deps); err != nil {
				t.Fatal(err)
			}
			if settled, failed, _, _, err := ProcessBatch(t.Context(), deps); err != nil || settled != 2 || failed != 0 || len(model.calls) != 0 {
				t.Fatalf("after the repair the queue settled %d and failed %d in %d model calls: %v; want both issues settled in none", settled, failed, len(model.calls), err)
			}
			requireSettledRow(t, db, before, "issue/SAME-1", "The title of SAME-1", 0)
			requireSettledRow(t, db, before, "issue/SAME-2", "The title of SAME-2", 1)
		})
	}
}

func TestTheRecountWritesASettledWindowsVectorRowOnlyWhereItDiffers(t *testing.T) {
	t.Parallel()
	for _, schema := range []string{"expand", "contract"} {
		t.Run(schema, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			db := storetest.Open(t)
			activateTestQueue(t, db)
			seedIssue(t, db, "RSAM", "RSAM-1", "An issue whose document the recount repairs")
			document := seedSpec(t, db.Pool, "RSAM", "RSAM-1", "## Summary\n\nThe repaired document.\n")
			same, changed := document+"#b1", document+"#b2"
			for _, window := range []string{same, changed} {
				mustExec(t, db.Pool, `select embeddings_enqueue_window('document_block', $1, $2, array['b1'])`, window, "The text of "+window)
				embedRowAs(t, db.Pool, "document_block", window, configuredIdentity)
				mustExec(t, db.Pool, `insert into embedding_queue (kind, id, text_snapshot, content_hash, covers, project_key)
					select kind, id, text_snapshot, content_hash, covers, project_key from embeddings where kind = 'document_block' and id = $1
					on conflict (kind, id) do update set text_snapshot = excluded.text_snapshot, content_hash = excluded.content_hash,
						covers = excluded.covers`, window)
			}
			mustExec(t, db.Pool, `update embeddings set text_snapshot = 'The text between', content_hash = `+
				contentHash("'The text between'")+` where kind = 'document_block' and id = $1`, changed)
			if schema == "contract" {
				mustExec(t, db.Pool, kepttriggers.DropSQL)
			}
			var activated time.Time
			if err := db.Pool.QueryRow(ctx, `select activated_at from search_upkeep_state where id`).Scan(&activated); err != nil {
				t.Fatal(err)
			}
			storetest.WitnessVectorWrites(t, db)
			before := vectorVersions(t, db)
			tx, err := db.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(ctx) }()
			if err := settleQueuedWindows(ctx, tx, []upkeep.WindowKey{{Kind: "document_block", ID: same}, {Kind: "document_block", ID: changed}}, activated); err != nil {
				t.Fatal(err)
			}
			if err := tx.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			requireSettledRow(t, db, before, "document_block/"+same, "The text of "+same, 0)
			requireSettledRow(t, db, before, "document_block/"+changed, "The text of "+changed, 1)
		})
	}
}

// TestTheRecountsAgeListLeavesAWindowThatWasQueuedAfterTheMeasurement: the list of wrong ages goes 500 at a time,
// so it restores no vector row, which a transaction does for at most three.
func TestTheRecountsAgeListLeavesAWindowThatWasQueuedAfterTheMeasurement(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db := storetest.Open(t)
	mustExec(t, db.Pool, kepttriggers.DropSQL)
	activateTestQueue(t, db)
	const queued, aged = "queued-later#b1", "aged#b1"
	for _, window := range []string{queued, aged} {
		headWindowVector(t, db.Pool, window, configuredIdentity, "The stored text", "2025-01-01")
	}
	mustExec(t, db.Pool, `insert into search_upkeep_window_ages (kind, id, model, written_at) values ('document_block', $1, 'another model', now())
		on conflict (kind, id) do update set model = excluded.model`, queued)
	mustExec(t, db.Pool, `insert into embedding_queue (kind, id, text_snapshot, content_hash, covers)
		values ('document_block', $1, 'The stored text', `+contentHash("'The stored text'")+`, array['new-block'])`, queued)
	storetest.WitnessVectorWrites(t, db)
	var activated time.Time
	if err := db.Pool.QueryRow(ctx, `select activated_at from search_upkeep_state where id`).Scan(&activated); err != nil {
		t.Fatal(err)
	}
	if err := pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error {
		return refreshWindowAges(ctx, tx, []upkeep.WindowKey{{Kind: "document_block", ID: queued}, {Kind: "document_block", ID: aged}}, activated)
	}); err != nil {
		t.Fatal(err)
	}
	var writes int
	var waits bool
	var ages []string
	if err := db.Pool.QueryRow(ctx, `select (select count(*) from vector_writes),
		exists (select from embedding_queue where id = $1), array(select id from search_upkeep_window_ages order by id)`,
		queued).Scan(&writes, &waits, &ages); err != nil {
		t.Fatal(err)
	}
	if writes != 0 || !waits || !slices.Equal(ages, []string{aged}) {
		t.Fatalf("the age list wrote %d vector rows, left the queued window waiting %t and the ages of %v; want none, true and [%s]", writes, waits, ages, aged)
	}
}

func TestAModelChangeEmbedsASettledWindowsCurrentText(t *testing.T) {
	t.Parallel()
	const current, between = "The text the window went back to", "The text between"
	for _, schema := range []string{"expand", "contract"} {
		for _, settledBy := range []string{"the take", "the recount"} {
			t.Run(schema+"/"+settledBy, func(t *testing.T) {
				t.Parallel()
				ctx := t.Context()
				db := storetest.Open(t)
				activateTestQueue(t, db)
				seedIssue(t, db, "NEXT", "NEXT-1", "An issue whose document is embedded again")
				window := seedSpec(t, db.Pool, "NEXT", "NEXT-1", "## Summary\n\nThe document.\n") + "#b1"
				if schema == "contract" {
					mustExec(t, db.Pool, kepttriggers.DropSQL)
				}
				clearFixtureIssueMarks(t, db)
				headWindowVector(t, db.Pool, window, foreignIdentity, current, "2025-01-01")
				mustExec(t, db.Pool, `update embeddings set text_snapshot = $2::text, content_hash = `+contentHash("$2::text")+`, covers = array['old-block']
					where kind = 'document_block' and id = $1`, window, between)
				mustExec(t, db.Pool, `insert into embedding_queue (kind, id, text_snapshot, content_hash, covers)
					values ('document_block', $1, $2::text, `+contentHash("$2::text")+`, array['new-block'])
					on conflict (kind, id) do update set text_snapshot = excluded.text_snapshot, content_hash = excluded.content_hash,
						covers = excluded.covers, dead = false, next_attempt_at = now()`, window, current)
				first := newPlaceEmbedder(foreignIdentity)
				deps, _ := takeTestQueue(t, Deps{Store: db, Embedder: first})
				take := func() {
					t.Helper()
					for range 5 {
						if _, failed, blocked, _, err := ProcessBatch(ctx, deps); err != nil || failed != 0 || blocked {
							t.Fatalf("a take failed %d, blocked %t: %v", failed, blocked, err)
						}
						if pendingCount(t, db) == 0 {
							return
						}
					}
					t.Fatalf("%d rows wait after five takes", pendingCount(t, db))
				}
				if settledBy == "the take" {
					take()
				} else {
					var activated time.Time
					if err := db.Pool.QueryRow(ctx, `select activated_at from search_upkeep_state where id`).Scan(&activated); err != nil {
						t.Fatal(err)
					}
					tx, err := db.Pool.Begin(ctx)
					if err != nil {
						t.Fatal(err)
					}
					defer func() { _ = tx.Rollback(ctx) }()
					if err := settleQueuedWindows(ctx, tx, []upkeep.WindowKey{{Kind: "document_block", ID: window}}, activated); err != nil {
						t.Fatal(err)
					}
					if err := tx.Commit(ctx); err != nil {
						t.Fatal(err)
					}
				}
				var settled bool
				if err := db.Pool.QueryRow(ctx, `select not exists (select from embedding_queue where kind = 'document_block' and id = $1)
					and exists (select from embeddings where kind = 'document_block' and id = $1 and model = $2 and embedded_hash = `+contentHash("$3::text")+`)`,
					window, foreignIdentity, current).Scan(&settled); err != nil || !settled {
					t.Fatalf("the window was not settled with its first vector: %v", err)
				}
				if len(first.calls) != 0 {
					t.Fatalf("settling the window embedded %v with the first model, want no call", embeddedTexts(first))
				}

				next := newPlaceEmbedder(configuredIdentity)
				deps.Embedder = next
				if _, err := recheckCoverage(ctx, deps); err != nil {
					t.Fatal(err)
				}
				take()
				if texts := embeddedTexts(next); !texts[current] || texts[between] {
					t.Fatalf("the next model embedded %v, want the window's current text %q", texts, current)
				}
				var holds bool
				if err := db.Pool.QueryRow(ctx, `select coalesce(model = $2 and embedded_hash = `+contentHash("$3::text")+` and text_snapshot = $3::text and covers = array['new-block'], false)
					from embeddings where kind = 'document_block' and id = $1`, window, configuredIdentity, current).Scan(&holds); err != nil || !holds {
					t.Fatalf("the window's row does not hold the next model's vector of its current text and its new block: %v", err)
				}
			})
		}
	}
}
