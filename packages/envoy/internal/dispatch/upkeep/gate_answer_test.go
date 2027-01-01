package upkeep_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/duty"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/upkeep"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

type wokenWorker struct {
	*fixture
	statements *storetest.StatementRecorder
	wake       chan struct{}
	ended      <-chan error
}

func openWokenWorker(t *testing.T, f *fixture) *wokenWorker {
	t.Helper()
	w := &wokenWorker{fixture: f, statements: &storetest.StatementRecorder{}, wake: make(chan struct{})}
	worker, hold := (&fixture{Store: storetest.TracedStore(t, f.Store, w.statements)}).worker(t)
	must(t, worker.Activate(t.Context()))
	drain(t, worker, f)
	ctx, cancel := context.WithCancel(t.Context())
	ended := async(func() error { return worker.UnderHoldWithNoTick(ctx, hold, w.wake) })
	w.ended = ended
	t.Cleanup(cancel)
	w.look(t)
	w.look(t)
	return w
}

func (w *wokenWorker) look(t *testing.T) {
	t.Helper()
	testwait.Returns(t, "the worker to rest and take a wake", func() { w.wake <- struct{}{} })
}

type silentDatabase struct{}

func (silentDatabase) BeginTx(ctx context.Context, _ pgx.TxOptions) (pgx.Tx, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

func TestTheReadOfTheGateEndsWithoutAnAnswer(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		asking, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()
		started := time.Now()
		_, err := upkeep.ReadGate(asking, silentDatabase{})
		if waited := time.Since(started); !errors.Is(err, context.DeadlineExceeded) || waited != 5*time.Second {
			t.Errorf("the read of a gate that never answers ended after %s with %v, want %v after 5 s", waited, err, context.DeadlineExceeded)
		}
	})
}

func TestTheUpkeepAsksOnceASecondWhetherItMayRun(t *testing.T) {
	t.Parallel()
	w := openWokenWorker(t, openFixture(t, false))
	before, started := len(w.statements.Statements()), time.Now()
	looks := 0
	for ; looks < 20 || time.Since(started) < 2*time.Second; looks++ {
		w.look(t)
	}
	w.look(t)
	sent, seconds := w.statements.Statements()[before:], int(time.Since(started)/time.Second)
	asked, read := 0, 0
	for _, sql := range sent {
		switch {
		case strings.Contains(sql, "older_seen_at is null or"):
			asked++
		case strings.Contains(sql, "from search_upkeep_marks") && strings.HasPrefix(strings.TrimSpace(sql), "select"):
			read++
		}
	}
	if read < looks {
		t.Fatalf("the worker looked at its marks %d times for %d wakes:\n%s", read, looks, strings.Join(sent, "\n"))
	}
	if asked == 0 || asked > seconds+1 {
		t.Errorf("%d looks in %d s asked %d times whether search upkeep may run, want about once a second; %d statements in all", read, seconds, asked, len(sent))
	}
}

func TestTheUpkeepWritesNothingAfterItMayNoLonger(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		open       func(*testing.T) *fixture
		endAndMark func(*testing.T, *wokenWorker)
		settle     func(*testing.T, *wokenWorker)
	}{
		"another holder took the hold": {
			open: func(t *testing.T) *fixture { return openFixture(t, false) },
			endAndMark: func(t *testing.T, w *wokenWorker) {
				exec(t, w.Pool, `with taken as (update duty_holds set holder = $2 where name = $1)
					insert into search_upkeep_marks(source, kind, items) select 'count', 'result', 1 from generate_series(1, 3)`, upkeep.HoldName, uuid.New())
			},
			settle: func(t *testing.T, w *wokenWorker) {
				var err error
				testwait.Returns(t, "the worker to end", func() {
					select {
					case w.wake <- struct{}{}:
						err = <-w.ended
					case err = <-w.ended:
					}
				})
				if !errors.Is(err, duty.ErrHoldLost) {
					t.Fatalf("the worker ended with %v, want %v", err, duty.ErrHoldLost)
				}
			},
		},
		"an older process registered": {
			open: openBeforeUpkeepSwitch,
			endAndMark: func(t *testing.T, w *wokenWorker) {
				registerOlder(t, w.fixture)
				addMarks(t, w.fixture, 3)
			},
			settle: func(t *testing.T, w *wokenWorker) {
				w.look(t)
				w.look(t)
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := openWokenWorker(t, tc.open(t))
			tc.endAndMark(t, w)
			tc.settle(t, w)
			if left := number(t, w.fixture, ownMarks, upkeep.OwnSources); left != 3 {
				t.Errorf("%d of 3 marks are left, want all: the worker applied marks when it could no longer", left)
			}
		})
	}
}

func TestAnEmptyLookDeletesNothingOnceAnOlderProcessRegistered(t *testing.T) {
	t.Parallel()
	const old = `select count(*) from search_upkeep_enqueues where written_at < now() - interval '7 days'`
	expired := func(w *wokenWorker) {
		exec(t, w.Pool, `insert into search_upkeep_enqueues (write_xid, written_at, kind, id, content_hash, outcome)
			values (pg_current_xact_id(), now() - interval '8 days', 'issue', 'an old record', '', 'queued')`)
	}
	serving := openWokenWorker(t, openBeforeUpkeepSwitch(t))
	expired(serving)
	serving.look(t)
	serving.look(t)
	if left := number(t, serving.fixture, old); left != 0 {
		t.Fatalf("with no older process, an empty look left %d old enqueue records, want none", left)
	}

	deletes := func(w *wokenWorker) int {
		sent := 0
		for _, sql := range w.statements.Statements() {
			if strings.HasPrefix(sql, "delete from search_upkeep_enqueues where written_at") {
				sent++
			}
		}
		return sent
	}
	for range 5 {
		w := openWokenWorker(t, openBeforeUpkeepSwitch(t))
		registerOlder(t, w.fixture)
		expired(w)
		before := deletes(w)
		w.look(t)
		w.look(t)
		if number(t, w.fixture, old) == 0 {
			t.Fatal("an empty look deleted an old enqueue record after an older process registered")
		}
		if deletes(w) > before {
			return
		}
	}
	t.Error("no look came as far as its delete before it asked anew whether it may run")
}
