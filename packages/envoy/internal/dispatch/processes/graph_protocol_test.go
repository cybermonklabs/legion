package processes

import (
	"context"
	"slices"
	"strings"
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
	if err := db.Pool.QueryRow(ctx, `insert into server_processes (instance, commit, dashboard_build, signing_keys) values (gen_random_uuid(), 'old', '', '{key}') returning instance::text`).Scan(&id); err != nil {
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

// graphArrivalQueryErrors records failed statements on the pool handed only to Register. Its
// first error is the first insert's actual PostgreSQL reply, before tryRegister classifies it.
type graphArrivalQueryErrors struct{ failed chan error }

func (r *graphArrivalQueryErrors) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	return ctx
}

func (r *graphArrivalQueryErrors) TraceQueryEnd(_ context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	if data.Err != nil {
		r.failed <- data.Err
	}
}

// registerBehindGraphArrivalGate holds the real arrival gate on another connection and starts
// Register with its timers on a fake. Cancellation joins Register before either pool closes,
// including when an assertion fails while Register is waiting for its next try.
func registerBehindGraphArrivalGate(t *testing.T) (*store.Store, pgx.Tx, *clocktest.Fake, <-chan registered, <-chan error) {
	t.Helper()
	database := storetest.Open(t)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
	if _, err := holder.Exec(ctx, `select pg_advisory_xact_lock($1, $2)`, store.GraphArrivalGateNamespace, store.GraphArrivalGateKey); err != nil {
		t.Fatalf("hold the graph arrival gate: %v", err)
	}
	fake := clocktest.New(time.Now())
	trace := &graphArrivalQueryErrors{failed: make(chan error, 8)}
	pool := storetest.Traced(t, database.Pool, trace, nil)
	instance := instanceHolding(t, "graph-arrival-retry", "K0", fake)
	results := make(chan registered, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		registration, err := Register(ctx, pool, instance)
		if err == nil {
			t.Cleanup(func() { _ = registration.Deregister(context.Background()) })
		}
		results <- registered{registration, err}
	}()
	t.Cleanup(func() {
		cancel()
		testwait.Receive(t, "Register behind the graph arrival gate to finish after cancellation", done)
	})
	return database, holder, fake, results, trace.failed
}

func requireGraphArrivalRefusal(t *testing.T, err error) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), "SQLSTATE GX012") || !strings.Contains(err.Error(), "graph arrival gate") {
		t.Fatalf("registration returned %v; want GX012 naming the graph arrival gate", err)
	}
}

// The gate stays held through the function's real five-second lock_timeout. Register receives
// GX012, records nothing, and waits for another try instead of stopping boot. Once the holder
// commits, one HeartbeatInterval on Instance.Clock admits the process and records its arrival.
func TestRegisterRetriesAGraphArrivalGateRefusalAndIsAdmittedOnceTheGateIsFree(t *testing.T) {
	t.Parallel()
	database, holder, fake, results, failed := registerBehindGraphArrivalGate(t)
	requireGraphArrivalRefusal(t, testwait.Receive(t, "the first registration insert to time out on the graph arrival gate", failed))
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
// refusal. The fake advances only between attempts, not PostgreSQL's five-second lock_timeout.
func TestRegisterReturnsTheGraphArrivalGateRefusalAtItsAdmissionBound(t *testing.T) {
	t.Parallel()
	database, _, fake, results, failed := registerBehindGraphArrivalGate(t)
	requireGraphArrivalRefusal(t, testwait.Receive(t, "the first registration insert to time out on the held graph arrival gate", failed))
	if got, returned := awaitTry(t, fake, 0, results); returned {
		t.Fatalf("Register stopped on its first graph arrival gate refusal: %v; want it to retry within its admission bound", got.err)
	}
	firstRefusedAt := fake.Now()
	fake.Advance(LiveWindow)
	requireGraphArrivalRefusal(t, testwait.Receive(t, "the registration's next insert to time out while the graph arrival gate stays held", failed))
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
	if !strings.Contains(got.err.Error(), "refused 3 tries") {
		t.Errorf("the final refusal %q does not count all three refused tries", got.err)
	}
	if live := liveIDs(t, database); len(live) != 0 {
		t.Errorf("live=%v after the held gate exhausted the admission bound; want none", live)
	}
}
