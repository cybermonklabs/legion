package docs

import (
	"runtime"
	"sync"
	"sync/atomic"
	"time"
	"weak"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// The clock sample of a live write's commit (dispatch://INFRA-7453, the plan's sections 6 and
// 13). A live write's appended rows are stamped with clock_timestamp() by the last statement of
// the write phase's one batch (Ledger.stampAppendedRows), so they are as young as the commit and
// not as young as the transaction's start. What says the stamp is read there, and not at the
// rows' insert before the batch's other statements, is a clock read taken on the same batch
// immediately before it: docs/commit_stamp_test.go requires every row of its write to be stamped
// at or after that read, which a stamp placed earlier cannot be.
//
// The hook is kept here, per service and keyed weakly, as the block-work recorder is
// (blockWorkServices): a test sets it on the service it drives alone, so a test running beside it
// on another service measures its own writes and no write of a server queues a statement of it.

// commitClockSamples is the sample function of each service a test set one on, keyed weakly so a
// service a test built and let go is collected with its hook.
var commitClockSamples sync.Map // weak.Pointer[Service] -> func(time.Time)

// commitClockSamplesHeld is how many services hold a sample, so a commit on a service with none -
// every commit of a server - reads one atomic value and never the map.
var commitClockSamplesHeld atomic.Int64

// SetCommitClockSampleForTest makes every live write of this service queue `select
// clock_timestamp()` in its write phase's one batch, after the statements its commit adds of its
// own (the settlement credit and the append announcement, Ledger.commitWrites) and immediately
// before the statement that stamps the write's rows, and call sample with the time that statement
// read. sample runs as the batch's results are read, on the goroutine that committed. A nil
// function takes the hook off.
func (s *Service) SetCommitClockSampleForTest(sample func(time.Time)) {
	key := weak.Make(s)
	if sample == nil {
		forgetCommitClockSample(key)
		return
	}
	if _, held := commitClockSamples.Swap(key, sample); held {
		return
	}
	commitClockSamplesHeld.Add(1)
	// The entry goes when the service is collected, through a cleanup holding the key alone, so
	// no service is kept alive by holding a sample (the leak check at the end of this package's
	// tests reports a service nothing shut down).
	runtime.AddCleanup(s, forgetCommitClockSample, key)
}

// forgetCommitClockSample takes off the sample of the service key names, where it holds one.
func forgetCommitClockSample(key weak.Pointer[Service]) {
	if _, held := commitClockSamples.LoadAndDelete(key); held {
		commitClockSamplesHeld.Add(-1)
	}
}

// queueCommitClockSample queues the clock read on b, the write phase's batch, where a test set a
// sample on this ledger's service (SetCommitClockSampleForTest). Its caller queues the stamp of
// the write's rows right after it, so the two run back to back and the sample is the latest
// moment before the stamp. A ledger whose service holds no sample queues nothing.
func (l *Ledger) queueCommitClockSample(b *store.WriteBatch) {
	if commitClockSamplesHeld.Load() == 0 || l.service == nil {
		return
	}
	held, found := commitClockSamples.Load(weak.Make(l.service))
	if !found {
		return
	}
	sample := held.(func(time.Time))
	b.Queue("sample the commit clock", `select clock_timestamp()`).QueryRow(func(row pgx.Row) error {
		var at time.Time
		if err := row.Scan(&at); err != nil {
			return err
		}
		sample(at)
		return nil
	})
}
