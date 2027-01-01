package embedqueue

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/upkeep"
	"github.com/sjawhar/envoy/internal/testwait"
)

func probeUpkeep(t *testing.T, db *store.Store) (stop func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); upkeep.Run(ctx, upkeep.Config{Leases: storetest.RawLeases(t, db.Pool)}) }()
	stop = sync.OnceFunc(func() { cancel(); testwait.ReceiveInCleanup(t, "the upkeep to stop", done) })
	t.Cleanup(stop)
	return stop
}

func probeQueued(t *testing.T, db *store.Store) (text string) {
	t.Helper()
	if err := db.Pool.QueryRow(context.Background(), `select coalesce((select text_snapshot from embedding_queue where id = 'KEEP-1'), '')`).Scan(&text); err != nil {
		t.Fatal(err)
	}
	return text
}

func probeStored(t *testing.T, db *store.Store) (text string) {
	t.Helper()
	if err := db.Pool.QueryRow(context.Background(), `select coalesce((select text_snapshot from embeddings where id = 'KEEP-1' and embedding is not null and embedded_hash = content_hash), '')`).Scan(&text); err != nil {
		t.Fatal(err)
	}
	return text
}

func TestProbeATextThatUpkeepBringsBackIsNotCharged(t *testing.T) {
	t.Parallel()
	for _, way := range []string{"over a text that has its vector", "in one batch"} {
		t.Run(way, func(t *testing.T) {
			t.Parallel()
			db := storetest.Open(t)
			activateTestQueue(t, db)
			seedIssue(t, db, "KEEP", "KEEP-1", "text V")
			probeHistory(t, db)
			title := func(text string) { mustExec(t, db.Pool, `update issues set title = $1 where key = 'KEEP-1'`, text) }
			writer, err := db.Pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = writer.Rollback(context.Background()) }()
			failed := make(chan struct{}, 9)
			first := true
			model := &probeModel{call: func(n int, text string) ([][]float32, error) {
				if text != "text A" || !first {
					return probeVector(float32(n)), nil
				}
				first = false
				if err := store.LockOwners(t.Context(), writer, store.IssueOwner("KEEP-1")); err != nil {
					t.Errorf("hold the owner lock: %v", err)
				}
				defer func() { failed <- struct{}{} }()
				return probeBad("throttled")
			}}
			wake := make(chan struct{}, 1)
			poke := func() {
				select {
				case wake <- struct{}{}:
				default:
				}
			}
			stop := probeUpkeep(t, db)
			probeRun(t, Deps{Store: db, Embedder: model, Leases: storetest.RawLeases(t, db.Pool), Wake: wake})
			probeUntil(t, "text V to be stored", 40*time.Second, func() bool { poke(); return probeStored(t, db) == "text V" })
			title("text A")
			probeUntil(t, "the failed call", 40*time.Second, func() bool { poke(); return len(failed) == 1 })
			time.Sleep(500 * time.Millisecond)
			calls := model.n.Load()
			if way == "in one batch" {
				stop()
				mustExec(t, writer, `update issues set title = 'text B' where key = 'KEEP-1'`)
				if err := writer.Commit(t.Context()); err != nil {
					t.Fatal(err)
				}
				title("text A")
				probeUpkeep(t, db)
			} else {
				mustExec(t, writer, `update issues set title = 'text V' where key = 'KEEP-1'`)
				if err := writer.Commit(t.Context()); err != nil {
					t.Fatal(err)
				}
				probeUntil(t, "upkeep to drop the queued text A", 30*time.Second, func() bool { return probeQueued(t, db) == "" })
				title("text A")
			}
			took := probeUntil(t, "text A to be stored", 60*time.Second, func() bool { poke(); return probeStored(t, db) == "text A" && probeQueued(t, db) == "" })
			attempts := probeAttempts(t, db)
			t.Logf("PROBE %s: calls before %d, after %d, attempts=%v, stored after %s", way, calls, model.n.Load(), attempts, took.Round(100*time.Millisecond))
			if len(attempts) != 0 || model.n.Load() != calls+1 {
				t.Errorf("text A is charged with %v, want no attempt and one further call", attempts)
			}
		})
	}
}
