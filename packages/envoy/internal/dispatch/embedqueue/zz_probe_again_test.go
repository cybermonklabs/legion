package embedqueue

import (
	"bytes"
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/upkeep"
)

func probeSoon(ok func() bool) bool {
	for end := time.Now().Add(30 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		if ok() {
			return true
		}
	}
	return false
}

func TestProbeATextQueuedAgainDuringItsOwnCallIsNotCharged(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"throttled", "bad vector"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			db := storetest.Open(t)
			activateTestQueue(t, db)
			seedIssue(t, db, "KEEP", "KEEP-1", "text V")
			probeHistory(t, db)
			title := func(text string) { mustExec(t, db.Pool, `update issues set title = $1 where key = 'KEEP-1'`, text) }
			queued := func() (text, at string) {
				if err := db.Pool.QueryRow(context.Background(), `select coalesce(max(text_snapshot), ''), coalesce(max(pending_since)::text, '') from embedding_queue where id = 'KEEP-1'`).Scan(&text, &at); err != nil {
					t.Error(err)
				}
				return text, at
			}
			var calls atomic.Int32
			var first, second string
			second2, read := make(chan struct{}, 9), make(chan struct{})
			wake := make(chan struct{}, 1)
			poke := func() {
				select {
				case wake <- struct{}{}:
				default:
				}
			}
			model := &probeModel{call: func(n int, text string) ([][]float32, error) {
				if text != "text A" {
					return probeVector(float32(n)), nil
				}
				if calls.Add(1) > 1 {
					second2 <- struct{}{}
					<-read
					return probeVector(float32(n)), nil
				}
				_, first = queued()
				title("text V")
				if !probeSoon(func() bool { text, _ := queued(); return text == "" }) {
					t.Error("upkeep did not drop the queued text A")
				}
				title("text A")
				if !probeSoon(func() bool { text, _ := queued(); return text == "text A" }) {
					t.Error("upkeep did not queue text A again")
				}
				_, second = queued()
				return probeBad(kind)
			}}
			probeUpkeep(t, db)
			probeRun(t, Deps{Store: db, Embedder: model, Leases: storetest.RawLeases(t, db.Pool), Wake: wake})
			probeUntil(t, "text V to be stored", 40*time.Second, func() bool { poke(); return probeStored(t, db) == "text V" })
			title("text A")
			took := probeUntil(t, "the second call for text A", 120*time.Second, func() bool { poke(); return len(second2) > 0 })
			attempts := probeAttempts(t, db)
			close(read)
			t.Logf("PROBE %s: queued first %s, again %s, second call after %s, attempts=%v", kind, first, second, took.Round(100*time.Millisecond), attempts)
			if first == second {
				t.Fatal("text A never left the queue during its call, so the case shows nothing")
			}
			if len(attempts) != 0 {
				t.Errorf("text A, queued again during its call, is charged with %v, want no attempt", attempts)
			}
			probeUntil(t, "text A to be stored", 40*time.Second, func() bool { return probeStored(t, db) == "text A" && probeQueued(t, db) == "" })
		})
	}
}

type probeHang struct {
	upkeep.Leases
	left, hung atomic.Int32
}

func (h *probeHang) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if bytes.Contains([]byte(sql), []byte("from embedder_active")) && h.left.Add(-1) >= 0 {
		h.hung.Add(1)
		<-ctx.Done()
		return probeRow{}
	}
	return h.Leases.QueryRow(ctx, sql, args...)
}

func TestProbeTwoFirstQuestionsWithoutAnAnswerDelayTheQueueOnly(t *testing.T) {
	t.Parallel()
	db := probeIssue(t)
	model := &probeModel{call: func(n int, _ string) ([][]float32, error) { return probeVector(float32(n)), nil }}
	hang := &probeHang{Leases: storetest.RawLeases(t, db.Pool)}
	hang.left.Store(2)
	probeRun(t, Deps{Store: db, Embedder: model, Leases: hang})
	took := probeUntil(t, "text A to be stored after two questions that hang", 75*time.Second, func() bool { return pendingCount(t, db) == 0 })
	t.Logf("PROBE %d questions hung, text A stored after %s", hang.hung.Load(), took.Round(100*time.Millisecond))
	if hang.hung.Load() != 2 {
		t.Errorf("%d questions hung, want 2", hang.hung.Load())
	}
}
