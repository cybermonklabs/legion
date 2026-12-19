package docs

import (
	"context"
	"errors"
	"math/rand/v2"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// pgErrorCode is the SQLSTATE of the PostgreSQL error err wraps, or "" where it wraps none.
func pgErrorCode(err error) string {
	var failure *pgconn.PgError
	if errors.As(err, &failure) {
		return failure.Code
	}
	return ""
}

// requireNoLockWait fails if any transaction of the worker's that the sampler saw waited for a
// lock; requireEndedInTime has stopped the sampler.
func (r *lifetimeRig) requireNoLockWait(t *testing.T) {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, transaction := range r.sampled {
		for wait := range transaction.waits {
			if strings.HasPrefix(wait, "Lock/") {
				t.Errorf("the worker's backend %d waited for a lock (%s) in its transaction of %s", transaction.pid, wait, transaction.xactStart)
			}
		}
	}
}

// requireLockTimeoutEndedThePublish fails unless the first publish of records ended with the lock
// timeout's SQLSTATE: the 200 ms lock bound, not a later one, ended its wait.
func requireLockTimeoutEndedThePublish(t *testing.T, records []*taskProgressTransaction) {
	t.Helper()
	for _, record := range records {
		if record.phase != "publish" {
			continue
		}
		if !store.ReadSQLState(record.err).Is(pgerrcode.LockNotAvailable) {
			t.Errorf("the first publish ended with %v, want the lock timeout's SQLSTATE %s", record.err, pgerrcode.LockNotAvailable)
		}
		return
	}
	t.Error("the pass ran no publish")
}

// requireEndedByTheServer answers the publish of backend pid among records, and fails unless it
// ended with an error, which wraps want where it wraps the server's own error.
func requireEndedByTheServer(t *testing.T, records []*taskProgressTransaction, pid uint32, want string) *taskProgressTransaction {
	t.Helper()
	index := slices.IndexFunc(records, func(record *taskProgressTransaction) bool {
		return record.phase == "publish" && record.pid == pid
	})
	if index < 0 {
		t.Fatalf("the worker recorded no publish on backend %d", pid)
	}
	parked := records[index]
	if parked.err == nil {
		t.Fatal("the parked publish succeeded, want a failure")
	}
	if state := store.ReadSQLState(parked.err); state.PgError() != nil && !state.Is(want) {
		t.Errorf("the parked publish ended with %v, want SQLSTATE %s", parked.err, want)
	}
	return parked
}

// awaitSessionEnded waits until backend pid is gone from pg_stat_activity: the server ended its
// session.
func awaitSessionEnded(t *testing.T, database *store.Store, pid uint32, what string) {
	t.Helper()
	testwait.Until(t, what, func() (int, bool) {
		var sessions int
		if err := database.Pool.QueryRow(context.Background(),
			`select count(*) from pg_stat_activity where pid = $1`, int64(pid)).Scan(&sessions); err != nil {
			t.Fatalf("read whether backend %d is there: %v", pid, err)
		}
		return sessions, sessions == 0
	})
}

// largeSpec is a spec of about size bytes: three task items, two of them checked, then a fenced
// block of pseudorandom punctuation. The task reader reads the block as code, so the count phase
// parses it quickly, and the text search parser reads it as blanks, so the triggers that index a
// version write no lexeme of it, while pglz still keeps most of its bytes: the snapshot reads
// about size bytes of each such spec.
func largeSpec(seed uint64, size int) string {
	r := rand.New(rand.NewPCG(seed, 3300))
	const marks = "!$()*,;[]^{|}"
	var b strings.Builder
	b.Grow(size)
	b.WriteString("- [x] first\n- [ ] second\n- [x] third\n\n```text\n")
	for b.Len() < size-128 {
		for range 80 {
			b.WriteByte(marks[r.IntN(len(marks))])
		}
		b.WriteByte('\n')
	}
	b.WriteString("```\n")
	return b.String()
}

// workerApplication names every connection of a lifetime row's worker (newLifetimeRig), so the
// sampler and the row's reads of pg_stat_activity and pg_locks tell its backends from the test's.
const workerApplication = "task progress worker"

// taskTransactionBound is the bound every transaction of the reconciliation keeps: five seconds
// from its start to its end.
const taskTransactionBound = 5 * time.Second

// postgresFacts is the server a lifetime row ran on: its version, and the fsync and
// synchronous_commit it ran with, which the row records with its result.
type postgresFacts struct {
	version, fsync, synchronousCommit string
}

// requirePostgres18 reads the server's facts and fails a row run on a server whose major version
// is not 18: production runs PostgreSQL 18.7, and the bounds use transaction_timeout, which no
// major before 17 has.
func requirePostgres18(t *testing.T, database *store.Store) postgresFacts {
	t.Helper()
	var number int
	var facts postgresFacts
	if err := database.Pool.QueryRow(context.Background(), `
		select current_setting('server_version_num')::int, current_setting('server_version'),
		       current_setting('fsync'), current_setting('synchronous_commit')
	`).Scan(&number, &facts.version, &facts.fsync, &facts.synchronousCommit); err != nil {
		t.Fatalf("read the server's version and settings: %v", err)
	}
	if number/10000 != 18 {
		t.Fatalf("the server is PostgreSQL %s (server_version_num %d), want major 18, the major production runs", facts.version, number)
	}
	return facts
}

// record logs what a lifetime row read, with the server's facts beside it.
func (f postgresFacts) record(t *testing.T, format string, args ...any) {
	t.Helper()
	t.Logf("PostgreSQL %s, fsync %s, synchronous_commit %s: "+format,
		append([]any{f.version, f.fsync, f.synchronousCommit}, args...)...)
}

// lifetimeRig is a lifetime row's worker: a document service on a second pool of the row's
// database, each connection of which names itself workerApplication, whose batches the row drives
// through test (taskProgressTest), every transaction of which it watches by the worker's own
// records and by a sampler of pg_stat_activity.
type lifetimeRig struct {
	facts   postgresFacts
	service *Service
	test    *taskProgressTest
	logs    *storetest.LockedLog

	mu      sync.Mutex
	records []*taskProgressTransaction
	sampled []*workerTransaction
	stop    func() []*workerTransaction
}

// requireEndedInTime stops the sampler and fails unless every transaction the worker's batches
// opened ended within taskTransactionBound of its start: by the worker's own records, from just
// before its begin to just after its end, and by pg_stat_activity, from its xact_start to the
// first sample that no longer found it, on the database's clock. It records the server's facts
// with what it read, and answers the worker's records; the sampled transactions stay for the row
// to read (sampledOf, the lock waits).
func (r *lifetimeRig) requireEndedInTime(t *testing.T, what string) []*taskProgressTransaction {
	t.Helper()
	sampled := r.stop()
	r.mu.Lock()
	records := slices.Clone(r.records)
	r.sampled = sampled
	r.mu.Unlock()
	if len(records) == 0 {
		t.Fatalf("%s: the worker recorded no transaction", what)
	}
	var ownLongest, sampledLongest time.Duration
	for _, record := range records {
		lasted := record.ended.Sub(record.began)
		ownLongest = max(ownLongest, lasted)
		if lasted >= taskTransactionBound {
			t.Errorf("%s: the worker's %s of %d issues on backend %d lasted %s by its own clock, want under %s",
				what, record.phase, record.page, record.pid, lasted, taskTransactionBound)
		}
	}
	for _, transaction := range sampled {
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
		what, len(records), ownLongest.Round(time.Millisecond), len(sampled), sampledLongest.Round(time.Millisecond))
	return records
}

// sampledOf is the sampled transaction of backend pid that lasted longest, nil where the sampler
// saw none; requireEndedInTime has stopped the sampler.
func (r *lifetimeRig) sampledOf(pid uint32) *workerTransaction {
	r.mu.Lock()
	defer r.mu.Unlock()
	var longest *workerTransaction
	for _, transaction := range r.sampled {
		if transaction.pid == int64(pid) && (longest == nil || transaction.ended.Sub(transaction.xactStart) > longest.ended.Sub(longest.xactStart)) {
			longest = transaction
		}
	}
	return longest
}

// workerTransaction is one transaction of the worker's as the sampler saw it: its backend, its
// xact_start, the database's clock at the first sample that no longer found it open (zero while
// none has), and each wait event a sample found its backend in, as type/event.
type workerTransaction struct {
	pid       int64
	xactStart time.Time
	ended     time.Time
	waits     map[string]bool
}

// sampleWorkerTransactions starts reading, every millisecond on a connection of its own, the
// transactions of database's backends named workerApplication, and answers stop, which takes one
// more whole sample, ends the reading and answers each transaction seen, in the order first seen.
// Each read is a statement of its own, so each reads pg_stat_activity afresh.
func sampleWorkerTransactions(t *testing.T, database *store.Store) (stop func() []*workerTransaction) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	conn, err := pgx.ConnectConfig(ctx, database.Pool.Config().ConnConfig.Copy())
	if err != nil {
		cancel()
		t.Fatalf("connect the worker's sampler: %v", err)
	}
	// The left join answers the clock when no backend of the worker is in a transaction.
	const query = `
		select clock_timestamp(), a.pid, a.xact_start, coalesce(a.wait_event_type, ''), coalesce(a.wait_event, '')
		from (select 1) as one
		left join pg_stat_activity a
		  on a.datname = current_database() and a.application_name = $1 and a.xact_start is not null`
	type key struct {
		pid   int64
		start time.Time
	}
	var (
		seen    []*workerTransaction
		failure error
		samples atomic.Int64
	)
	done := make(chan struct{})
	go func() {
		defer close(done)
		open := map[key]*workerTransaction{}
		ticker := time.NewTicker(time.Millisecond)
		defer ticker.Stop()
		for {
			rows, err := conn.Query(ctx, query, workerApplication)
			if err != nil {
				if ctx.Err() == nil {
					failure = err
				}
				return
			}
			var at time.Time
			now := map[key]bool{}
			for rows.Next() {
				var pid *int64
				var start *time.Time
				var waitType, waitEvent string
				if err := rows.Scan(&at, &pid, &start, &waitType, &waitEvent); err != nil {
					rows.Close()
					if ctx.Err() == nil {
						failure = err
					}
					return
				}
				if pid == nil || start == nil {
					continue
				}
				k := key{pid: *pid, start: *start}
				now[k] = true
				transaction := open[k]
				if transaction == nil {
					transaction = &workerTransaction{pid: *pid, xactStart: *start, waits: map[string]bool{}}
					open[k] = transaction
					seen = append(seen, transaction)
				}
				if waitType != "" {
					transaction.waits[waitType+"/"+waitEvent] = true
				}
			}
			rows.Close()
			if err := rows.Err(); err != nil {
				if ctx.Err() == nil {
					failure = err
				}
				return
			}
			for k, transaction := range open {
				if !now[k] {
					transaction.ended = at
					delete(open, k)
				}
			}
			samples.Add(1)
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
	return func() []*workerTransaction {
		t.Helper()
		// Two more samples, so one began after this call: a transaction that ended before it is
		// found ended.
		from := samples.Load()
		select {
		case <-done:
		default:
			testwait.Until(t, "the worker's sampler to take one more whole sample", func() (int64, bool) {
				select {
				case <-done:
					return 0, true
				default:
				}
				taken := samples.Load()
				return taken, taken >= from+2
			})
		}
		once.Do(end)
		if failure != nil {
			t.Fatalf("sample the worker's transactions: %v", failure)
		}
		return seen
	}
}

// parkOnce parks the first call of a batch's hook until the test frees it: it sends the backend
// it was given (0 for the count phase) on parked, and waits. A later call passes. The test's
// cleanup frees it, so a row that fails leaves no batch parked.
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
