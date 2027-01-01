package storetest

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
)

// LetSitIdle lets tx sit idle until it ends, for a test that holds it open longer than store.IdleTransactionTimeout. It
// stands for a session that Dispatch did not open, such as a pg_dump's.
func LetSitIdle(ctx context.Context, tx pgx.Tx) error {
	if _, err := tx.Exec(ctx, `set local idle_in_transaction_session_timeout = 0`); err != nil {
		return fmt.Errorf("let the held transaction sit idle: %w", err)
	}
	return nil
}

// HoldUpkeepSlot takes in tx the search upkeep slot of owner's items of kind, as a write of one of them does, and holds
// it until tx ends.
func HoldUpkeepSlot(t testing.TB, tx pgx.Tx, kind, owner string) {
	t.Helper()
	if _, err := tx.Exec(context.Background(), `select public.search_upkeep_touch_slots(array[public.search_upkeep_slot($1, $2)])`, kind, owner); err != nil {
		t.Fatalf("take the search upkeep slot of %s %s: %v", kind, owner, err)
	}
}

var storesSitIdle bool

// LetStoresSitIdle takes store.IdleTransactionTimeout off the sessions of each store that this package gives a test, for a
// package whose tests hold a transaction open while a server starts. Its TestMain calls it before the tests. Product code
// that runs on such a store has no limit either, so a test that passes there does not show that a transaction ends in time.
// A server started from the store's connection string keeps the limit.
func LetStoresSitIdle() { storesSitIdle = true }

func idleLimit() time.Duration {
	switch {
	case storesSitIdle:
		return 0
	case raceEnabled:
		return 4 * store.IdleTransactionTimeout
	default:
		return store.IdleTransactionTimeout
	}
}

type AdvisoryHold struct {
	PID         uint32
	XactStart   time.Time
	First, Last time.Time
	Samples     int
	Query       string
	parts       map[HoldPart]time.Duration
}

// HoldPart is a statement that the holder ran, or, where Between is true, the time that it spent outside the
// database after that statement.
type HoldPart struct {
	Statement string
	Between   bool
}

// LargestParts are the parts that took most of the hold, the longest first, to the precision of one sample.
func (h AdvisoryHold) LargestParts(most int) []HoldPart {
	parts := slices.SortedFunc(maps.Keys(h.parts), func(a, b HoldPart) int {
		return cmp.Or(cmp.Compare(h.parts[b], h.parts[a]), cmp.Compare(a.Statement, b.Statement))
	})
	return parts[:min(most, len(parts))]
}

func (h AdvisoryHold) Took(part HoldPart) time.Duration { return h.parts[part] }

func (h AdvisoryHold) Held() time.Duration { return h.Last.Sub(h.First) }

func (h AdvisoryHold) String() string {
	return fmt.Sprintf("backend %d held it %s over %d samples, running %q", h.PID, h.Held().Round(time.Microsecond), h.Samples, h.Query)
}

const sampleEvery = time.Millisecond

func SampleAdvisoryHolds(t testing.TB, pool *store.Pool, key1, key2 int32) (stop func() []AdvisoryHold) {
	t.Helper()
	return SampleAdvisoryHoldsEvery(t, pool, sampleEvery, key1, key2)
}

// SampleAdvisoryHoldsEvery is SampleAdvisoryHolds for a test that times its holds: each read of pg_locks takes every
// partition of the lock table, so a short interval slows the holder.
func SampleAdvisoryHoldsEvery(t testing.TB, pool *store.Pool, every time.Duration, key1, key2 int32) (stop func() []AdvisoryHold) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	conn, err := pgx.ConnectConfig(ctx, pool.Config().ConnConfig.Copy())
	if err != nil {
		cancel()
		t.Fatalf("connect the lock sampler: %v", err)
	}
	query := fmt.Sprintf(`
		select l.pid, a.xact_start, coalesce(a.query, ''), coalesce(a.state like 'idle%%', false)
		from pg_locks l join pg_stat_activity a on a.pid = l.pid
		where l.locktype = 'advisory' and l.classid = %d and l.objid = %d and l.objsubid = 2 and l.granted
		  and l.database = (select oid from pg_database where datname = current_database())
		  and a.xact_start is not null
	`, key1, key2)
	type holder struct {
		pid   uint32
		start time.Time
	}
	done := make(chan struct{})
	var holds []AdvisoryHold
	var failure error
	go func() {
		defer close(done)
		index := map[holder]int{}
		var last HoldPart
		ticker := time.NewTicker(every)
		defer ticker.Stop()
		for {
			var pid uint32
			var start time.Time
			var part HoldPart
			err := conn.QueryRow(ctx, query).Scan(&pid, &start, &part.Statement, &part.Between)
			at := time.Now()
			switch {
			case err == nil:
				key := holder{pid: pid, start: start}
				if i, seen := index[key]; seen {
					holds[i].parts[last] += at.Sub(holds[i].Last)
					holds[i].Last, holds[i].Query = at, part.Statement
					holds[i].Samples++
				} else {
					index[key] = len(holds)
					holds = append(holds, AdvisoryHold{
						PID: pid, XactStart: start, First: at, Last: at, Samples: 1, Query: part.Statement, parts: map[HoldPart]time.Duration{},
					})
				}
				last = part
			case errors.Is(err, pgx.ErrNoRows):
			case ctx.Err() != nil:
				return
			default:
				failure = err
				return
			}
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
	var once sync.Once
	end := func() {
		cancel()
		<-done
		_ = conn.Close(context.Background())
	}
	testcleanup.Add(t, func() { once.Do(end) })
	return func() []AdvisoryHold {
		t.Helper()
		once.Do(end)
		if failure != nil {
			t.Fatalf("sample the holders of the advisory lock (%d, %d): %v", key1, key2, failure)
		}
		return holds
	}
}
