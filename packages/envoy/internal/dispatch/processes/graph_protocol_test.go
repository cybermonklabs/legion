package processes

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestLiveReadsTheGraphProtocolAndEarlierRowsReadZero(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	ctx := context.Background()
	var id string
	if err := db.Pool.QueryRow(ctx, `insert into server_processes (instance, commit, dashboard_build, signing_keys, owner_lock_protocol) values (gen_random_uuid(), 'old', '', '{key}', $1) returning instance::text`, store.OwnerLockProtocol).Scan(&id); err != nil {
		t.Fatal(err)
	}
	read := func(want int) {
		t.Helper()
		if got := liveProcess(t, db, id).GraphTransactionProtocol; got != want {
			t.Fatalf("Live read graph protocol %d; want %d", got, want)
		}
	}
	read(0)
	if _, err := db.Pool.Exec(ctx, `update server_processes set graph_transaction_protocol = 1 where instance = $1`, id); err != nil {
		t.Fatal(err)
	}
	read(1)
}

func TestALapsedEarlierProcessThatReturnsIsAnArrival(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := storetest.Open(t)
	registration := mustRegister(t, db, "graph-protocol-zero", "K0")
	registration.stop()
	<-registration.stopped
	arrival := func() int64 {
		t.Helper()
		var mark int64
		if err := db.Pool.QueryRow(ctx, `select arrival_id from graph_legacy_arrivals where kind = 'process' and id = $1`, registration.ID).Scan(&mark); err != nil {
			t.Fatal(err)
		}
		return mark
	}
	first := arrival()
	if refusal, err := registration.renew(ctx); refusal != nil || err != nil {
		t.Fatalf("plain heartbeat: refusal=%v error=%v", refusal, err)
	}
	if got := arrival(); got != first {
		t.Fatalf("plain heartbeat changed arrival %d to %d", first, got)
	}
	underRegistryLock(t, db, func(tx pgx.Tx) { lapse(t, tx, registration.ID) })
	if _, err := db.Pool.Exec(ctx, `update graph_head_state set phase = 'complete' where singleton`); err != nil {
		t.Fatal(err)
	}
	if refusal, err := registration.renew(ctx); refusal != nil || err != nil {
		t.Fatalf("lapsed heartbeat readmission: refusal=%v error=%v", refusal, err)
	}
	if got := arrival(); got <= first {
		t.Fatalf("readmission arrival=%d; want newer than %d", got, first)
	}
	var phase string
	if err := db.Pool.QueryRow(ctx, `select phase from graph_head_state where singleton`).Scan(&phase); err != nil || phase != "reconciling" {
		t.Fatalf("phase after arrival=%s: %v", phase, err)
	}
	underRegistryLock(t, db, func(tx pgx.Tx) { prunedRow(t, tx, registration.ID) })
	if refusal, err := registration.renew(ctx); refusal != nil || err != nil {
		t.Fatalf("pruned heartbeat readmission: refusal=%v error=%v", refusal, err)
	}
	if got := arrival(); got <= first {
		t.Fatalf("pruned readmission did not record arrival: %d", got)
	}
}

// graphArrivalTrace watches the pool handed only to Register: it signals each registration insert
// (admit's) as it starts, while its transaction holds registryLock, and records each failed
// statement as PostgreSQL replied to it, before tryRegister classifies it. Every insert after the
// first of each Register waits for the test to move the fake clock, so the buffers cannot fill.
type graphArrivalTrace struct {
	inserts chan struct{}
	failed  chan error
}

func (r *graphArrivalTrace) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, "insert into server_processes (") {
		r.inserts <- struct{}{}
	}
	return ctx
}

func (r *graphArrivalTrace) TraceQueryEnd(_ context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	if data.Err != nil {
		r.failed <- data.Err
	}
}

// registerBehindGraphArrivalGate holds the real arrival gate on another connection of database
// and starts registrants Registers, each for a process of its own holding K0, with their timers on
// one fake. Cancellation joins every Register before either pool closes, including when an
// assertion fails while one is waiting for its next try.
func registerBehindGraphArrivalGate(t *testing.T, database *store.Store, registrants int) (pgx.Tx, *clocktest.Fake, <-chan registered, *graphArrivalTrace) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	fake := clocktest.New(time.Now())
	instance := instanceHolding(t, "graph-arrival-retry", "K0", fake)
	// Register stamps this published build after admission. Seed it before taking the gate,
	// since publishing a protocol-zero build takes the same gate.
	seedEarlierDashboard(t, database, instance.DashboardBuild)
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
	if _, err := holder.Exec(ctx, `select pg_advisory_xact_lock($1, $2)`, store.GraphArrivalGateNamespace, store.GraphArrivalGateKey); err != nil {
		t.Fatalf("hold the graph arrival gate: %v", err)
	}
	trace := &graphArrivalTrace{inserts: make(chan struct{}, 16), failed: make(chan error, 16)}
	pool := storetest.Traced(t, database.Pool, trace, nil)
	results := make(chan registered, registrants)
	var running sync.WaitGroup
	for range registrants {
		running.Go(func() {
			registration, err := Register(ctx, pool, instance, nil)
			if err == nil {
				t.Cleanup(func() { _ = registration.Deregister(context.Background()) })
			}
			results <- registered{registration, err}
		})
	}
	done := make(chan struct{})
	go func() {
		running.Wait()
		close(done)
	}()
	t.Cleanup(func() {
		cancel()
		testwait.Receive(t, "every Register behind the graph arrival gate to finish after cancellation", done)
	})
	return holder, fake, results, trace
}

func requireGraphArrivalRefusal(t *testing.T, err error) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), "SQLSTATE GX012") || !strings.Contains(err.Error(), "graph arrival gate") {
		t.Fatalf("registration returned %v; want GX012 naming the graph arrival gate", err)
	}
}

// The gate stays held through the first try. Register receives GX012 at once, records nothing,
// and waits for another try instead of stopping boot. Once the holder commits, one
// HeartbeatInterval on Instance.Clock admits the process and records its arrival.
func TestRegisterRetriesAGraphArrivalGateRefusalAndIsAdmittedOnceTheGateIsFree(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	holder, fake, results, trace := registerBehindGraphArrivalGate(t, database, 1)
	requireGraphArrivalRefusal(t, testwait.Receive(t, "the first registration insert to be refused by the held graph arrival gate", trace.failed))
	if got, returned := awaitTry(t, fake, 0, results); returned {
		t.Fatalf("Register stopped on its first graph arrival gate refusal: %v; want it to arm a retry", got.err)
	}
	var processes, arrivals int
	if err := database.Pool.QueryRow(context.Background(), `
		select (select count(*) from server_processes),
		       (select count(*) from graph_legacy_arrivals where kind = 'process')`).Scan(&processes, &arrivals); err != nil {
		t.Fatal(err)
	}
	if processes != 0 || arrivals != 0 {
		t.Fatalf("a refused registration left processes=%d arrivals=%d; want neither", processes, arrivals)
	}
	if err := holder.Commit(context.Background()); err != nil {
		t.Fatalf("release the graph arrival gate: %v", err)
	}
	fake.Advance(HeartbeatInterval)
	got := testwait.Receive(t, "Register to be admitted after the graph arrival gate holder committed", results)
	if got.err != nil || got.registration == nil {
		t.Fatalf("Register after the graph arrival gate holder committed: registration=%v error=%v; want admission", got.registration, got.err)
	}
	if live := liveIDs(t, database); !slices.Equal(live, []string{got.registration.ID}) {
		t.Errorf("live=%v; want the admitted process %s alone", live, got.registration.ID)
	}
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*) from graph_legacy_arrivals where kind = 'process' and id = $1`, got.registration.ID).Scan(&arrivals); err != nil || arrivals != 1 {
		t.Fatalf("admitted process's arrivals=%d: %v; want one", arrivals, err)
	}
}

// Keeping the gate held past the whole admission bound must still stop boot with its named
// refusal. The fake advances only between tries, each of which the gate refuses at once.
func TestRegisterReturnsTheGraphArrivalGateRefusalAtItsAdmissionBound(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	_, fake, results, trace := registerBehindGraphArrivalGate(t, database, 1)
	requireGraphArrivalRefusal(t, testwait.Receive(t, "the first registration insert to be refused by the held graph arrival gate", trace.failed))
	if got, returned := awaitTry(t, fake, 0, results); returned {
		t.Fatalf("Register stopped on its first graph arrival gate refusal: %v; want it to retry within its admission bound", got.err)
	}
	firstRefusedAt := fake.Now()
	fake.Advance(LiveWindow)
	requireGraphArrivalRefusal(t, testwait.Receive(t, "the registration's next insert to be refused while the graph arrival gate stays held", trace.failed))
	if got, returned := awaitTry(t, fake, 0, results); returned {
		t.Fatalf("Register returned %v at LiveWindow; want it to allow the final HeartbeatInterval", got.err)
	}
	fake.Advance(HeartbeatInterval)
	got := testwait.Receive(t, "Register to end at its admission bound while the graph arrival gate stays held", results)
	requireGraphArrivalRefusal(t, got.err)
	if got.registration != nil {
		t.Fatalf("Register returned a registration while the graph arrival gate stayed held: %s", got.registration.ID)
	}
	if elapsed := fake.Now().Sub(firstRefusedAt); elapsed != LiveWindow+HeartbeatInterval {
		t.Errorf("admission wait=%s; want LiveWindow+HeartbeatInterval (%s)", elapsed, LiveWindow+HeartbeatInterval)
	}
	if !strings.Contains(got.err.Error(), "3 refused tries within the admission bound") {
		t.Errorf("the final refusal %q does not report all three refused tries", got.err)
	}
	if live := liveIDs(t, database); len(live) != 0 {
		t.Errorf("live=%v after the held gate exhausted the admission bound; want none", live)
	}
}

func TestRegisterCountsKeySetRefusalsWhenTheGraphGateRefusesTheFinalTry(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	peer := mustRegisterHolding(t, database, "graph-arrival-incompatible-peer", "K1", clocktest.New(time.Now()))
	_, fake, results, trace := registerBehindGraphArrivalGate(t, database, 1)
	if got, returned := awaitTry(t, fake, 0, results); returned {
		t.Fatalf("Register stopped on the incompatible peer: %v; want another try", got.err)
	}
	select {
	case <-trace.inserts:
		t.Fatal("registration reached the graph gate while the incompatible peer was live")
	default:
	}
	ageHeartbeat(t, database, peer.ID, LiveWindow+HeartbeatInterval)

	fake.Advance(LiveWindow + HeartbeatInterval)
	requireGraphArrivalRefusal(t, testwait.Receive(t, "the final registration insert to hit the held gate", trace.failed))
	got := testwait.Receive(t, "Register to end at its admission bound", results)
	requireGraphArrivalRefusal(t, got.err)
	if got.registration != nil || !strings.Contains(got.err.Error(), "2 refused tries within the admission bound") {
		t.Fatalf("registration=%v error=%v; want no registration and two refused tries (one key-set, one graph)", got.registration, got.err)
	}
}

// While a publish holds the graph arrival gate, a registration that retries behind it must not
// wait for the gate under registryLock, which every heartbeat takes: a live process's heartbeat
// still stamps its row within heartbeatTimeout. Two Registers are each refused once and then
// retry. The heartbeat starts once a retry's insert has started, while that try holds
// registryLock, so a registration that waited there for the gate would hold the heartbeat past
// its bound.
func TestAHeartbeatIsStampedWhileRegistrationsRetryBehindTheGraphArrivalGate(t *testing.T) {
	// Not parallel: its heartbeat must end within heartbeatTimeout, 2 s on the wall clock, which
	// the parallel tests' load must not decide on a correct product, as for
	// TestDeregisterJoinsAHeartbeatCancelledBeforeRollback.
	database := storetest.Open(t)
	// Its timers are on a fake of its own that never moves, so it beats only when the test renews.
	live := mustRegisterHolding(t, database, "graph-arrival-live", "K0", clocktest.New(time.Now()))
	_, fake, results, trace := registerBehindGraphArrivalGate(t, database, 2)
	for range 2 {
		testwait.Receive(t, "a registration's first insert to start behind the held graph arrival gate", trace.inserts)
		requireGraphArrivalRefusal(t, testwait.Receive(t, "a registration's first insert to be refused by the held graph arrival gate", trace.failed))
	}
	// Each Register arms one timer for its next try; beside the other's, both have armed theirs.
	if got, returned := awaitTry(t, fake, 1, results); returned {
		t.Fatalf("a Register stopped on its first graph arrival gate refusal: %v; want both to arm a retry", got.err)
	}
	fake.Advance(HeartbeatInterval)
	testwait.Receive(t, "a registration's retry insert to start under the registry lock", trace.inserts)
	ctx, cancel := context.WithTimeout(context.Background(), heartbeatTimeout)
	defer cancel()
	started := time.Now()
	if refusal, err := live.renew(ctx); refusal != nil || err != nil {
		t.Fatalf("heartbeat while two registrations retried behind the held graph arrival gate: refusal=%v error=%v after %s; want its row stamped within heartbeatTimeout (%s)",
			refusal, err, time.Since(started).Round(time.Millisecond), heartbeatTimeout)
	}
	for range 2 {
		requireGraphArrivalRefusal(t, testwait.Receive(t, "a registration's retry to be refused by the held graph arrival gate", trace.failed))
	}
	if got, returned := awaitTry(t, fake, 1, results); returned {
		t.Fatalf("a Register stopped on its retried graph arrival gate refusal: %v; want both to arm another retry", got.err)
	}
	if ids := liveIDs(t, database); !slices.Equal(ids, []string{live.ID}) {
		t.Errorf("live=%v; want the heartbeating process %s alone", ids, live.ID)
	}
}
