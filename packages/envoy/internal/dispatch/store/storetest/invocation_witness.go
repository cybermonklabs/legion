package storetest

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// An invocation witness is the evidence Verification v27 asks of a moved wait that only a Go test
// drives (a merge bot site, which production's merge-bot modes leave off): a holder takes the
// site's lock in a session of its own and keeps it InvocationHoldSpan; from before the call until
// its protected writes have committed, two samplers, each on a connection of its own, read
// pg_stat_activity and pg_locks of every backend of the call (its pool's application_name, as
// InvocationStore names it) at most InvocationSampleEvery apart; and a statement trigger on each
// protected table (RecordInvocationWrites) records, in the writer's own transaction, the backend,
// the virtualtransaction and the start of each transaction that writes it, a row that is there
// only once that transaction commits. It uses only what the store package has at commit
// 8a83649a4a96cfc62b37c0ec9ba92ed31b9b771a, whose merge bot writers wait inside their transactions,
// so a test built on it runs there as its baseline.

// InvocationHoldSpan is how long a holder keeps the site's lock: past the five seconds no
// transaction of Dispatch may stay open, so a call that waits for it inside a transaction shows
// one older.
const InvocationHoldSpan = 6 * time.Second

// InvocationSampleEvery is how often each sampler reads the call's backends, inside Verification
// v27's 100 ms.
const InvocationSampleEvery = 20 * time.Millisecond

// invocationGapBound and invocationPauseBound are Verification v12's rule for a gap between two
// samples of one sampler: past 100 ms it is a coverage failure, unless it is a pause of at most
// 500 ms in which the other sampler stopped too.
const (
	invocationGapBound   = 100 * time.Millisecond
	invocationPauseBound = 500 * time.Millisecond
)

// InvocationStore is database's store over a pool of its own whose every connection shows
// application as its application_name, closed when t ends: the backends a witness follows.
func InvocationStore(t testing.TB, database *store.Store, application string) *store.Store {
	t.Helper()
	config := database.Pool.Config()
	config.ConnConfig.RuntimeParams["application_name"] = application
	pool, err := pgxpool.NewWithConfig(context.Background(), config)
	if err != nil {
		t.Fatalf("open the pool named %s: %v", application, err)
	}
	testcleanup.Add(t, pool.Close)
	return &store.Store{Pool: store.NewPool(pool)}
}

// RecordInvocationWrites gives each of tables a statement trigger that records, in the writing
// transaction itself, its backend, its virtualtransaction, its application_name, its start and the
// table, into invocation_writes, which it makes once.
func RecordInvocationWrites(t testing.TB, database *store.Store, tables ...string) {
	t.Helper()
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, `
		create table if not exists invocation_writes (pid int, vxid text, application text, started timestamptz, tbl text);
		create or replace function record_invocation_write() returns trigger language plpgsql as $$
		begin
			insert into invocation_writes
			select pg_backend_pid(), l.virtualtransaction, current_setting('application_name'), now(), tg_table_name
			  from pg_locks l where l.pid = pg_backend_pid() and l.locktype = 'virtualxid' and l.granted limit 1;
			return null;
		end $$`); err != nil {
		t.Fatalf("make the invocation writes' record: %v", err)
	}
	for _, table := range tables {
		if _, err := database.Pool.Exec(ctx, `create trigger record_invocation_write after insert or update or delete on `+table+`
			for each statement execute function record_invocation_write()`); err != nil {
			t.Fatalf("record the writes of %s: %v", table, err)
		}
	}
}

// InvocationHold is the lock a holder takes against a call: Hold runs on the holder's connection,
// and Release, a statement, lets the lock go on it.
type InvocationHold struct {
	Hold    func(ctx context.Context, conn *pgx.Conn) error
	Release string
}

// InvocationKey holds the advisory lock that lock, the arguments of a pg_advisory_lock call,
// names at session level, as a writer of this build holds it, with args.
func InvocationKey(lock string, args ...any) InvocationHold {
	return InvocationHold{
		Hold: func(ctx context.Context, conn *pgx.Conn) error {
			_, err := conn.Exec(ctx, `select pg_advisory_lock(`+lock+`)`, args...)
			return err
		},
		Release: `select pg_advisory_unlock_all()`,
	}
}

// InvocationRows holds what statements lock, run in order in one transaction of the holder's, as
// a writer of an earlier build holds its rows, and lets them go by rolling it back.
func InvocationRows(statements ...string) InvocationHold {
	return InvocationHold{
		Hold: func(ctx context.Context, conn *pgx.Conn) error {
			for _, statement := range append([]string{"begin"}, statements...) {
				if _, err := conn.Exec(ctx, statement); err != nil {
					return fmt.Errorf("%s: %w", statement, err)
				}
			}
			return nil
		},
		Release: `rollback`,
	}
}

// InvocationWrite is one transaction of the call that wrote a protected table and committed.
type InvocationWrite struct {
	PID     int32
	VXID    string
	Started time.Time
	Table   string
}

// Invocation is what a witness saw of one call (WitnessInvocation).
type Invocation struct {
	Application string
	// Samples is how many samples the two samplers took, and Longest the oldest transaction of a
	// backend of the call any of them saw, by the server's clock.
	Samples int
	Longest time.Duration
	// Waiting is each pid/virtualtransaction a sample saw wait for a lock, and LastWait the
	// server's time of the last sample that saw one.
	Waiting  []string
	LastWait time.Time
	// Released is the server's time just before the holder let its lock go, and Answered whether
	// the call had answered by then.
	Released time.Time
	Answered bool
	// Writes is each committed transaction of the call that wrote a protected table.
	Writes []InvocationWrite
	// Pause is the longest gap past invocationGapBound that both samplers shared, which v12's rule
	// excuses, and Problem a gap only one had, a pause past invocationPauseBound, or a failed read.
	Pause   time.Duration
	Problem string
}

func (i Invocation) String() string {
	return fmt.Sprintf("backends named %s: %d samples, oldest transaction %v, waited in %v (last %s), holder released %s (answered before: %t), wrote %+v, shared pause %v, problem %q",
		i.Application, i.Samples, i.Longest, i.Waiting, i.LastWait.Format(time.RFC3339Nano), i.Released.Format(time.RFC3339Nano), i.Answered, i.Writes, i.Pause, i.Problem)
}

// fiveSeconds is the bound no transaction of Dispatch may reach.
const fiveSeconds = 5 * time.Second

// covered is nil where the samples cover the call, and every transaction they saw, counted open
// for the longest shared pause past its last sight (v12's addition 1), ended within 5 s.
func (i Invocation) covered() error {
	switch {
	case i.Problem != "":
		return fmt.Errorf("the samples of %s do not cover the call: %s", i.Application, i.Problem)
	case i.Samples == 0:
		return fmt.Errorf("no sample of %s was taken", i.Application)
	case i.Longest+i.Pause >= fiveSeconds:
		return fmt.Errorf("a transaction of %s was open %v (and %v of a shared pause), want under %v", i.Application, i.Longest, i.Pause, fiveSeconds)
	}
	return nil
}

// MovedWait is Verification v27's proof of a wait moved out of its transaction: every
// transaction of the call ended within 5 s, the bounded tries included; the call was seen
// waiting; it wrote, and every transaction that wrote committed; no transaction that waited is
// one that wrote (errWaitedInTheWrite); and each that wrote began after the holder let the lock go
// and after the last sample that saw the call wait (errWroteBeforeRelease). It answers every check
// that fails, joined.
func (i Invocation) MovedWait() error {
	var faults []error
	if err := i.covered(); err != nil {
		faults = append(faults, err)
	}
	if len(i.Waiting) == 0 {
		faults = append(faults, fmt.Errorf("no sample saw a backend of %s wait for the held lock", i.Application))
	}
	if len(i.Writes) == 0 {
		faults = append(faults, fmt.Errorf("%s committed no write of a protected table", i.Application))
	}
	for _, write := range i.Writes {
		key := fmt.Sprintf("%d/%s", write.PID, write.VXID)
		if slices.Contains(i.Waiting, key) {
			faults = append(faults, fmt.Errorf("%w: backend %d waited for the lock and wrote %s in one transaction, %s", errWaitedInTheWrite, write.PID, write.Table, write.VXID))
		}
		if !write.Started.After(i.Released) || !write.Started.After(i.LastWait) {
			faults = append(faults, fmt.Errorf("%w: the transaction %s that wrote %s began at %s, before the holder let go at %s or the last wait seen at %s",
				errWroteBeforeRelease, key, write.Table, write.Started.Format(time.RFC3339Nano), i.Released.Format(time.RFC3339Nano), i.LastWait.Format(time.RFC3339Nano)))
		}
	}
	return errors.Join(faults...)
}

// errWaitedInTheWrite and errWroteBeforeRelease are MovedWait's two checks of the writes, which
// each of their faults wraps.
var (
	errWaitedInTheWrite   = errors.New("it waited inside the transaction that writes")
	errWroteBeforeRelease = errors.New("it wrote in a transaction that began before the holder let go")
)

// NoWait is the proof of a call that meets the held lock and answers at once rather than wait:
// it answered before the holder let go, every transaction of it ended within 5 s, and it
// committed no write of a protected table.
func (i Invocation) NoWait() error {
	if err := i.covered(); err != nil {
		return err
	}
	switch {
	case !i.Answered:
		return fmt.Errorf("%s answered only after the holder let go at %s: it waited", i.Application, i.Released.Format(time.RFC3339Nano))
	case len(i.Writes) > 0:
		return fmt.Errorf("%s committed %+v while the lock was held", i.Application, i.Writes)
	}
	return nil
}

// WaitedOutside is the proof of a moved wait of a call that keeps no write, as one that rolls its
// write back to read what it would leave: every transaction of the call ended within 5 s, the
// bounded tries included; the call was seen waiting; it answered only after the holder let go;
// and it committed no write of a protected table. It answers every check that fails, joined.
func (i Invocation) WaitedOutside() error {
	var faults []error
	if err := i.covered(); err != nil {
		faults = append(faults, err)
	}
	if len(i.Waiting) == 0 {
		faults = append(faults, fmt.Errorf("no sample saw a backend of %s wait for the held lock", i.Application))
	}
	if i.Answered {
		faults = append(faults, fmt.Errorf("%s answered before the holder let go at %s: it waited for nothing", i.Application, i.Released.Format(time.RFC3339Nano)))
	}
	if len(i.Writes) > 0 {
		faults = append(faults, fmt.Errorf("%s committed %+v, want no write kept", i.Application, i.Writes))
	}
	return errors.Join(faults...)
}

// RequireMovedWait logs what the witness saw and fails t unless MovedWait holds.
func (i Invocation) RequireMovedWait(t testing.TB) {
	t.Helper()
	t.Logf("%s", i)
	if err := i.MovedWait(); err != nil {
		t.Error(err)
	}
}

// RequireNoWait logs what the witness saw and fails t unless NoWait holds.
func (i Invocation) RequireNoWait(t testing.TB) {
	t.Helper()
	t.Logf("%s", i)
	if err := i.NoWait(); err != nil {
		t.Error(err)
	}
}

// invocationSampler is one of a witness's two samplers.
type invocationSampler struct {
	conn  *pgx.Conn
	times []time.Time
	err   error
}

// invocationSamples is what the two samplers saw together.
type invocationSamples struct {
	mu       sync.Mutex
	samples  int
	longest  time.Duration
	waiting  []string
	lastWait time.Time
	seen     atomic.Bool
}

// sample reads every backend named application once into seen. The sample's time is read first,
// so a wait it records was seen at that time or later.
func (s *invocationSampler) sample(ctx context.Context, application string, seen *invocationSamples) error {
	rows, err := s.conn.Query(ctx, `
		with sampled as materialized (select clock_timestamp() as at)
		select a.pid, extract(epoch from clock_timestamp() - a.xact_start)::float8,
		       (select string_agg(distinct w.virtualtransaction, ',') from pg_locks w where w.pid = a.pid and not w.granted),
		       sampled.at
		  from sampled, pg_stat_activity a
		 where a.datname = current_database() and a.application_name = $1`, application)
	if err != nil {
		return err
	}
	defer rows.Close()
	seen.mu.Lock()
	defer seen.mu.Unlock()
	for rows.Next() {
		var pid int32
		var age *float64
		var waiting *string
		var at time.Time
		if err := rows.Scan(&pid, &age, &waiting, &at); err != nil {
			return err
		}
		if age != nil {
			seen.longest = max(seen.longest, time.Duration(*age*float64(time.Second)))
		}
		if waiting != nil {
			for vxid := range strings.SplitSeq(*waiting, ",") {
				if key := fmt.Sprintf("%d/%s", pid, vxid); !slices.Contains(seen.waiting, key) {
					seen.waiting = append(seen.waiting, key)
				}
			}
			seen.lastWait = at
			seen.seen.Store(true)
		}
	}
	seen.samples++
	return rows.Err()
}

// invocationConnection is a connection of database's of its own, named what.
func invocationConnection(t testing.TB, database *store.Store, what string) *pgx.Conn {
	t.Helper()
	config := database.Pool.Config().ConnConfig.Copy()
	config.RuntimeParams["application_name"] = what
	conn, err := pgx.ConnectConfig(context.Background(), config)
	if err != nil {
		t.Fatalf("open the witness's %s connection: %v", what, err)
	}
	testcleanup.Add(t, func() { _ = conn.Close(context.Background()) })
	return conn
}

// startInvocationSamplers starts the two samplers of the backends named application, and answers
// the stop that ends them and what they saw.
func startInvocationSamplers(t testing.TB, database *store.Store, application string) (*invocationSamples, func() Invocation) {
	t.Helper()
	seen := &invocationSamples{}
	samplers := []*invocationSampler{
		{conn: invocationConnection(t, database, "dispatch-invocation-sampler-1")},
		{conn: invocationConnection(t, database, "dispatch-invocation-sampler-2")},
	}
	stop := make(chan struct{})
	var wg sync.WaitGroup
	for _, sampler := range samplers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			tick := time.NewTicker(InvocationSampleEvery)
			defer tick.Stop()
			for {
				sampler.times = append(sampler.times, time.Now())
				if err := sampler.sample(context.Background(), application, seen); err != nil && sampler.err == nil {
					sampler.err = err
				}
				select {
				case <-stop:
					return
				case <-tick.C:
				}
			}
		}()
	}
	var once sync.Once
	var answer Invocation
	finish := func() Invocation {
		once.Do(func() {
			close(stop)
			wg.Wait()
			answer = Invocation{Application: application, Samples: seen.samples, Longest: seen.longest, Waiting: seen.waiting, LastWait: seen.lastWait}
			var problems []string
			for index, sampler := range samplers {
				if sampler.err != nil {
					problems = append(problems, fmt.Sprintf("sampler %d: %v", index+1, sampler.err))
				}
				other := samplers[1-index]
				for k := 1; k < len(sampler.times); k++ {
					from, to := sampler.times[k-1], sampler.times[k]
					gap := to.Sub(from)
					if gap <= invocationGapBound {
						continue
					}
					shared := !slices.ContainsFunc(other.times, func(at time.Time) bool {
						return at.After(from.Add(InvocationSampleEvery)) && at.Before(to.Add(-InvocationSampleEvery))
					})
					if gap > invocationPauseBound || !shared {
						problems = append(problems, fmt.Sprintf("sampler %d had a gap of %v at %s (shared by the other sampler: %t)", index+1, gap, from.Format(time.RFC3339Nano), shared))
						continue
					}
					answer.Pause = max(answer.Pause, gap)
				}
			}
			answer.Problem = strings.Join(problems, "; ")
		})
		return answer
	}
	testcleanup.Add(t, func() { finish() })
	return seen, finish
}

// invocationWrites is each committed write of a protected table by a backend named application.
func invocationWrites(t testing.TB, database *store.Store, application string) []InvocationWrite {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `select pid, vxid, started, tbl from invocation_writes where application = $1 order by started`, application)
	if err != nil {
		t.Fatalf("read the invocation's writes: %v", err)
	}
	writes, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (InvocationWrite, error) {
		var w InvocationWrite
		err := row.Scan(&w.PID, &w.VXID, &w.Started, &w.Table)
		return w, err
	})
	if err != nil {
		t.Fatalf("read the invocation's writes: %v", err)
	}
	return writes
}

// WitnessInvocation holds hold's lock on a connection of its own, runs call on another goroutine,
// waits until a backend named application waits for a lock or call answers, keeps the lock
// InvocationHoldSpan from the moment it took it, lets it go and waits for call's answer, sampling
// the call's backends from before call until it answers. It answers call's answer and what it saw;
// the caller judges it (Invocation.MovedWait, Invocation.NoWait) and reads back its writes.
func WitnessInvocation[T any](t testing.TB, database *store.Store, application string, hold InvocationHold, call func(context.Context) T) (T, Invocation) {
	t.Helper()
	ctx := context.Background()
	holder := invocationConnection(t, database, "dispatch-invocation-holder")
	seen, stop := startInvocationSamplers(t, database, application)
	if err := hold.Hold(ctx, holder); err != nil {
		t.Fatalf("take the held lock: %v", err)
	}
	held := time.Now()
	answered := make(chan T, 1)
	go func() { answered <- call(ctx) }()
	var answer T
	early := false
	testwait.Until(t, "a backend named "+application+" to wait for the held lock, or the call to answer", func() (bool, bool) {
		select {
		case answer = <-answered:
			early = true
			return true, true
		default:
		}
		return true, seen.seen.Load()
	})
	testwait.Span(t, time.Until(held.Add(InvocationHoldSpan)), "the holder keeps its lock this long from the moment it took it, the stimulus the call's transactions are sampled against; nothing of the call shows the hold has lasted it")
	var released time.Time
	if err := holder.QueryRow(ctx, `select clock_timestamp()`).Scan(&released); err != nil {
		t.Fatalf("read the server's time before the release: %v", err)
	}
	if !early {
		select {
		case answer = <-answered:
			early = true
		default:
		}
	}
	if _, err := holder.Exec(ctx, hold.Release); err != nil {
		t.Fatalf("let the held lock go: %v", err)
	}
	if !early {
		answer = testwait.Receive(t, "the call once the holder let go", answered)
	}
	invocation := stop()
	invocation.Released, invocation.Answered = released, early
	invocation.Writes = invocationWrites(t, database, application)
	return answer, invocation
}

// CancelledInvocation holds hold's lock, runs call on another goroutine under a context it cancels
// once a backend named application waits for the lock, and requires that call answers the
// cancellation, that every transaction the samples saw ended within 5 s, and that no backend so
// named is left in a transaction or holding a lock, while the holder still holds its own. It then
// lets the lock go.
func CancelledInvocation(t testing.TB, database *store.Store, application string, hold InvocationHold, call func(context.Context) error) Invocation {
	t.Helper()
	ctx := context.Background()
	holder := invocationConnection(t, database, "dispatch-invocation-holder")
	seen, stop := startInvocationSamplers(t, database, application)
	if err := hold.Hold(ctx, holder); err != nil {
		t.Fatalf("take the held lock: %v", err)
	}
	waiting, cancel := context.WithCancel(ctx)
	defer cancel()
	answered := make(chan error, 1)
	go func() { answered <- call(waiting) }()
	testwait.Until(t, "a backend named "+application+" to wait for the held lock", func() (bool, bool) {
		select {
		case err := <-answered:
			t.Fatalf("the call answered %v before it waited for the held lock", err)
		default:
		}
		return true, seen.seen.Load()
	})
	cancel()
	if err := testwait.Receive(t, "the cancelled call", answered); !errors.Is(err, context.Canceled) {
		t.Errorf("the cancelled call answered %v, want its context's end", err)
	}
	testwait.Eventually(t, "no backend named "+application+" in a transaction or holding a lock", func() bool {
		var open int
		if err := database.Pool.QueryRow(ctx, `select count(*) from pg_stat_activity a
			where a.datname = current_database() and a.application_name = $1
			  and (a.xact_start is not null or exists (select 1 from pg_locks l where l.pid = a.pid and l.locktype <> 'virtualxid'))`,
			application).Scan(&open); err != nil {
			t.Fatal(err)
		}
		return open == 0
	})
	var holds bool
	if err := holder.QueryRow(ctx, `select exists (select 1 from pg_locks where pid = pg_backend_pid() and locktype <> 'virtualxid' and granted)`).Scan(&holds); err != nil || !holds {
		t.Errorf("the holder holds its lock after the cancel: %t, %v", holds, err)
	}
	invocation := stop()
	if _, err := holder.Exec(ctx, hold.Release); err != nil {
		t.Fatalf("let the held lock go: %v", err)
	}
	t.Logf("%s", invocation)
	if err := invocation.covered(); err != nil {
		t.Error(err)
	}
	return invocation
}
