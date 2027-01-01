package embedqueue

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestTheQueueAsksOnceASecondWhetherItMayRun(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	activateTestQueue(t, database)
	const batches = 20
	for i := range batches {
		queueTestWindow(t, database, fmt.Sprintf("asked-%d#1", i), fmt.Sprintf("text %d", i))
	}
	watch, work := &storetest.StatementRecorder{}, &storetest.StatementRecorder{}
	var embedded atomic.Int32
	embedder := &oneTextEmbedder{call: func(string) ([][]float32, error) {
		embedded.Add(1)
		return fakeVectors(1), nil
	}}
	runQueue(t, Deps{
		Store:    storetest.TracedStore(t, database, work),
		Leases:   storetest.RawLeases(t, storetest.TracedStore(t, database, watch).Pool),
		Embedder: embedder,
	})
	testwait.Eventually(t, "the first text to be embedded", func() bool { return embedded.Load() > 0 })
	started := time.Now()
	watchBefore, workBefore := gateReads(watch), gateReads(work)
	testwait.Eventually(t, "every text to be stored", func() bool { return pendingCount(t, database) == 0 })
	byWatch, seconds := gateReads(watch)-watchBefore, int(time.Since(started)/time.Second)
	byWork := gateReads(work) - workBefore
	t.Logf("%d batches in %d s: the watch asked %d times, the batches and the coverage pass %d times", batches, seconds, byWatch, byWork)
	if byWatch == 0 || byWatch > seconds+1 {
		t.Errorf("the watch asked %d times in %d s whether the queue may run, want about once a second", byWatch, seconds)
	}
	const byCoverage = 2
	if byWork > byCoverage {
		t.Errorf("%d batches and the coverage pass asked %d times whether the queue may run, want %d of the coverage pass alone", batches, byWork, byCoverage)
	}
}

func gateReads(statements *storetest.StatementRecorder) int {
	asked := 0
	for _, sql := range statements.Statements() {
		if strings.Contains(sql, "older_seen_at is null or") {
			asked++
		}
	}
	return asked
}

func TestTheQueueStoresNothingOnceItMayNoLonger(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		open func(*testing.T) *store.Store
		end  string
	}{
		"an older process registered": {
			open: openBeforeUpkeepSwitch,
			end:  `insert into server_processes (instance, commit, owner_lock_protocol) values ($1, 'earlier', 1)`,
		},
		"another holder took the hold": {
			open: func(t *testing.T) *store.Store { return storetest.Open(t) },
			end:  `update duty_holds set holder = $1, expires_at = now() + interval '1 hour' where name = '` + HoldName + `'`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			database := tc.open(t)
			activateTestQueue(t, database)
			const batches = 40
			for i := range batches {
				queueTestWindow(t, database, fmt.Sprintf("ended-%d#1", i), fmt.Sprintf("text %d", i))
			}
			statements := &storetest.StatementRecorder{}
			var embedded atomic.Int32
			held, release := make(chan struct{}), make(chan struct{})
			free := sync.OnceFunc(func() { close(release) })
			embedder := &oneTextEmbedder{call: func(string) ([][]float32, error) {
				switch n := embedded.Add(1); {
				case n == 6:
					close(held)
					fallthrough
				case n > 6:
					<-release
				}
				return fakeVectors(1), nil
			}}
			runQueue(t, Deps{Store: storetest.TracedStore(t, database, statements), Embedder: embedder})
			t.Cleanup(free)
			testwait.Receive(t, "the sixth text to be embedded", held)

			tx, err := database.Pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(context.Background())
			if _, err := tx.Exec(t.Context(), tc.end, uuid.New()); err != nil {
				t.Fatalf("end the queue's right to run: %v", err)
			}
			var left int
			if err := tx.QueryRow(t.Context(), `select count(*) from embedding_queue`).Scan(&left); err != nil {
				t.Fatal(err)
			}
			if err := tx.Commit(t.Context()); err != nil {
				t.Fatal(err)
			}
			free()
			asked := gateReads(statements)
			testwait.Eventually(t, "the queue to stop and ask anew", func() bool { return gateReads(statements) >= asked+3 })

			var after int
			if err := database.Pool.QueryRow(t.Context(), `select count(*) from embedding_queue`).Scan(&after); err != nil {
				t.Fatal(err)
			}
			if left == 0 || after != left {
				t.Errorf("%d texts were left when the right ended and %d later, want the same and some", left, after)
			}
		})
	}
}
