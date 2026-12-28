package docs

import (
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

const workerApplication = "task progress worker"

const taskTransactionBound = 5 * time.Second

type postgresFacts struct {
	version, fsync, synchronousCommit string
}

func (f postgresFacts) record(t *testing.T, format string, args ...any) {
	t.Helper()
	t.Logf("PostgreSQL %s, fsync %s, synchronous_commit %s: "+format,
		append([]any{f.version, f.fsync, f.synchronousCommit}, args...)...)
}

type lifetimeRig struct {
	facts   postgresFacts
	service *Service
	test    *taskProgressTest
	logs    *storetest.LockedLog

	mu      sync.Mutex
	records []*taskProgressTransaction
	parked  *parkedTaskProgressPublish
	sampled []*workerTransaction
	stop    func() []*workerTransaction
}

type parkedTaskProgressPublish struct {
	pid               uint32
	started           time.Time
	index             int
	transaction, idle time.Duration
	setupErr, ended   error
}

func (r *lifetimeRig) requireEndedInTime(t *testing.T, what string) []*taskProgressTransaction {
	t.Helper()
	sampled := r.stop()
	r.mu.Lock()
	records := slices.Clone(r.records)
	parked := r.parked
	r.sampled = sampled
	r.mu.Unlock()
	if len(records) == 0 {
		t.Fatalf("%s: the worker recorded no transaction", what)
	}
	var ownLongest, sampledLongest time.Duration
	var ownCount, sampledCount int
	for i, record := range records {
		if parked != nil && i == parked.index && record.pid == parked.pid && record.phase == "publish" {
			continue
		}
		ownCount++
		lasted := record.ended.Sub(record.began)
		ownLongest = max(ownLongest, lasted)
		if lasted >= taskTransactionBound {
			t.Errorf("%s: the worker's %s of %d issues on backend %d lasted %s by its own clock, want under %s",
				what, record.phase, record.page, record.pid, lasted, taskTransactionBound)
		}
	}
	for _, transaction := range sampled {
		if parked != nil && transaction.pid == int64(parked.pid) && transaction.xactStart.Equal(parked.started) && !transaction.ended.IsZero() {
			continue
		}
		sampledCount++
		if transaction.ended.IsZero() {
			t.Errorf("%s: the worker's transaction on backend %d from %s was still open when the sampler stopped", what, transaction.pid, transaction.xactStart)
			continue
		}
		lasted := transaction.ended.Sub(transaction.xactStart)
		sampledLongest = max(sampledLongest, lasted)
		if lasted >= taskTransactionBound {
			t.Errorf("%s: pg_stat_activity showed the worker's transaction on backend %d from %s for %s, want under %s",
				what, transaction.pid, transaction.xactStart, lasted, taskTransactionBound)
		}
	}
	r.facts.record(t, "%s: %d transactions by the worker's own clock, the longest %s; %d seen in pg_stat_activity, the longest %s",
		what, ownCount, ownLongest.Round(time.Millisecond), sampledCount, sampledLongest.Round(time.Millisecond))
	return records
}

type workerTransaction struct {
	pid       int64
	xactStart time.Time
	ended     time.Time
	waits     map[string]bool
}

type parkOnce struct {
	parked chan uint32
	freed  chan struct{}
	taken  atomic.Bool
	free   func()
}

func newParkOnce(t *testing.T) *parkOnce {
	t.Helper()
	p := &parkOnce{parked: make(chan uint32, 1), freed: make(chan struct{})}
	var freeOnce sync.Once
	p.free = func() { freeOnce.Do(func() { close(p.freed) }) }
	testcleanup.Add(t, p.free)
	return p
}

func (p *parkOnce) park(pid uint32) {
	if !p.taken.CompareAndSwap(false, true) {
		return
	}
	p.parked <- pid
	<-p.freed
}
