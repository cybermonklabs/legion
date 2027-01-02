package embedqueue

import (
	"os"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"

	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/kepttriggers"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestOneVersionOfAVectorRowForEachChangeOfText(t *testing.T) {
	for _, schema := range []string{"expand", "contract"} {
		t.Run(schema, func(t *testing.T) {
			db := storetest.Open(t)
			if schema == "contract" {
				mustExec(t, db.Pool, kepttriggers.DropSQL)
			}
			activateTestQueue(t, db)
			deps, _ := takeTestQueue(t, Deps{Store: db, Embedder: newPlaceEmbedder(foreignIdentity)})
			const id = "versions#1"
			queueTestWindow(t, db, id, "First text")
			storeOne := func() {
				t.Helper()
				if n, failed, blocked, _, err := ProcessBatch(t.Context(), deps); err != nil || n != 1 || failed != 0 || blocked {
					t.Fatalf("batch stored %d vectors, failed %d, blocked %t: %v", n, failed, blocked, err)
				}
			}
			storeOne()
			var before [2]string
			var updates int64
			assertChanges := func(stage string, want int64) {
				t.Helper()
				after := vectorVersions(t, db)["document_block/"+id]
				if after[1] == "" || before[1] != "" && (after[1] != before[1]) != (want != 0) {
					t.Fatalf("%s: row version %v to %v, want %d updates", stage, before, after, want)
				}
				mustExec(t, db.Pool, `select pg_stat_force_next_flush()`)
				expected := updates + want
				got := testwait.Until(t, stage+" to appear in the vector-row update count", func() (int64, bool) {
					var got int64
					if err := db.Pool.QueryRow(t.Context(), `select n_tup_upd from pg_stat_user_tables where relname='embeddings'`).Scan(&got); err != nil {
						t.Fatal(err)
					}
					return got, got >= expected
				})
				if got != expected {
					t.Fatalf("%s: found %d vector updates, want %d", stage, got, expected)
				}
				before, updates = after, got
			}
			assertChanges("the first store", 0)
			queueTestWindow(t, db, id, "Another text")
			assertChanges("changing the current text", 0)
			storeOne()
			assertChanges("storing the changed text", 1)

			deps.Embedder = newPlaceEmbedder(configuredIdentity)
			if err := Cover(t.Context(), deps); err != nil {
				t.Fatal(err)
			}
			assertChanges("clearing a foreign vector", 1)
			if err := Cover(t.Context(), deps); err != nil {
				t.Fatal(err)
			}
			assertChanges("clearing it a second time", 0)
			queueTestWindow(t, db, id, " \t")
			assertChanges("writing blank text", 0)
			storeOne()
			assertChanges("settling blank text", 1)
			var blank bool
			if err := db.Pool.QueryRow(t.Context(), `select num_nonnulls(embedded_hash, model, embedded_at, embedding) = 0 from embeddings where id=$1`, id).Scan(&blank); err != nil || !blank {
				t.Fatalf("blank settlement: %t, %v", blank, err)
			}
			// A server of the release before the vector functions gives a blank text a hash and a model.
			mustExec(t, db.Pool, `update embeddings set embedded_hash = content_hash, model = $2, embedded_at = now() where id = $1`, id, foreignIdentity)
			assertChanges("a blank text of another model from the release before", 1)
			if err := Cover(t.Context(), deps); err != nil {
				t.Fatal(err)
			}
			assertChanges("clearing it", 1)
			if err := Cover(t.Context(), deps); err != nil {
				t.Fatal(err)
			}
			assertChanges("clearing that one a second time", 0)
			storeOne()
			assertChanges("settling the cleared blank text", 1)
			for _, text := range []string{"After the blank", "Final text"} {
				queueTestWindow(t, db, id, text)
				assertChanges("editing to "+text, 0)
				storeOne()
				assertChanges("storing "+text, 1)
			}
		})
	}
}

func TestTheRecountRepairsAnAgeRowAWriteWithTriggersOffLeft(t *testing.T) {
	for _, tc := range []struct {
		name                       string
		replica, preserveWriteTime bool
	}{
		{"replica role stores pending_since", true, true},
		{"replica role control omits pending_since", true, false},
		{"user triggers off stores pending_since", false, true},
		{"user triggers off control omits pending_since", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := openHeadCoverage(t)
			ctx := t.Context()
			written := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
			queueTestWindow(t, db, "replica#1", "Already written text")
			mustExec(t, db.Pool, `update embedding_queue set pending_since=$1 where id='replica#1'`, written)
			deps, _ := takeTestQueue(t, Deps{Store: db, Embedder: newPlaceEmbedder(configuredIdentity)})
			rows, _, err := scanPending(ctx, deps, nil, scanStart)
			if err != nil || len(rows) != 1 {
				t.Fatalf("read pending result: %v, %v", rows, err)
			}
			kinds, ids, hashes := itemKeys(rows)
			write := func(q querier) {
				mustExec(t, q, storeQueuedVector, kinds, ids, hashes, []string{embed.Literal(oneVector())}, configuredIdentity, false)
				if !tc.preserveWriteTime {
					mustExec(t, q, `update embeddings set pending_since = now() where kind = any($1) and id = any($2)`, kinds, ids)
				}
				mustExec(t, q, deleteStoredQueueRows, kinds, ids, hashes)
			}
			if !tc.replica {
				withTablesTriggersOff(t, db, []string{"embeddings", "embedding_queue"}, write)
			} else {
				tx, err := db.Pool.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer tx.Rollback(ctx)
				if _, err := tx.Exec(ctx, `set local session_replication_role = replica`); err != nil {
					if store.ReadSQLState(err).Is(pgerrcode.InsufficientPrivilege) && os.Getenv("GITHUB_ACTIONS") == "" {
						t.Skipf("the pod role cannot set session_replication_role: %v", err)
					}
					t.Fatal(err)
				}
				write(tx)
				if err := tx.Commit(ctx); err != nil {
					t.Fatal(err)
				}
			}
			if n := pendingCount(t, db); n != 0 {
				t.Fatalf("store left %d queue rows", n)
			}
			var ages int
			if err := db.Pool.QueryRow(ctx, `select count(*) from search_upkeep_window_ages`).Scan(&ages); err != nil || ages != 0 {
				t.Fatalf("triggers-off write left %d ages: %v", ages, err)
			}
			active, err := (CountsDeps{Store: db}).recountUpkeep(ctx)
			if err != nil || !active {
				t.Fatalf("recount: active %t, %v", active, err)
			}
			for _, identity := range []string{foreignIdentity, ""} {
				counts := func(r model.SearchCoverage) model.SearchCoverageCounts { return r.Kinds.DocumentBlock }
				if tc.preserveWriteTime {
					requireHeadAge(t, db, written, identity, counts)
				} else {
					age := counts(readHeadCoverage(t, db, identity)).OldestLackingSeconds
					if age == nil || time.Duration(*age)*time.Second > time.Since(written)-time.Hour {
						t.Fatalf("control did not lose the original wait: %v", age)
					}
				}
			}
			requireHeadAnswer(t, db, "after trigger-free store and recount")
		})
	}
}
