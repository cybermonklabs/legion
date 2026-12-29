package outbox

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/roleresolution"
)

type countSnapshotTrace struct {
	mu         sync.Mutex
	imports    []string
	onFetch    func(context.Context)
	onImport   func(context.Context)
	onAcquire  func(context.Context)
	changed    sync.Once
	failImport atomic.Bool
	held       atomic.Int64
	peak       atomic.Int64
}

func (s *countSnapshotTrace) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	query := strings.ToLower(strings.TrimSpace(data.SQL))
	if strings.HasPrefix(query, "set transaction snapshot ") {
		s.mu.Lock()
		s.imports = append(s.imports, data.SQL)
		s.mu.Unlock()
		if s.onImport != nil {
			s.onImport(ctx)
		}
		if s.failImport.Load() {
			failed, cancel := context.WithCancel(ctx)
			cancel()
			return failed
		}
	}
	if strings.HasPrefix(query, "fetch forward") && s.onFetch != nil {
		s.changed.Do(func() { s.onFetch(ctx) })
	}
	return ctx
}

func (*countSnapshotTrace) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (s *countSnapshotTrace) TraceAcquireStart(ctx context.Context, _ *pgxpool.Pool, _ pgxpool.TraceAcquireStartData) context.Context {
	if s.onAcquire != nil {
		s.onAcquire(ctx)
	}
	return ctx
}

func (s *countSnapshotTrace) TraceAcquireEnd(_ context.Context, _ *pgxpool.Pool, data pgxpool.TraceAcquireEndData) {
	if data.Conn != nil {
		held := s.held.Add(1)
		for peak := s.peak.Load(); held > peak; peak = s.peak.Load() {
			if s.peak.CompareAndSwap(peak, held) {
				break
			}
		}
	}
}

func (s *countSnapshotTrace) TraceRelease(_ *pgxpool.Pool, _ pgxpool.TraceReleaseData) {
	s.held.Add(-1)
}

func countPool(t *testing.T, database *store.Store, size int32, tracer pgx.QueryTracer) *store.Store {
	t.Helper()
	reopened := storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.MaxConns, config.MinConns, config.MinIdleConns = size, 0, 0
		config.ConnConfig.Tracer = tracer
	})
	var held []*pgxpool.Conn
	for range min(size, 4) {
		conn, err := reopened.Pool.Acquire(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		held = append(held, conn)
	}
	for _, conn := range held {
		conn.Release()
	}
	return reopened
}

func seedCountPages(t *testing.T, database *store.Store, count int) {
	t.Helper()
	seedIssue(t, database, "T-1", new("session:s1"))
	if _, err := database.Pool.Exec(t.Context(), `insert into events (issue_key, seq, type, actor, payload, notify, created_at)
		select 'T-1', n, 'message.created', '{"kind":"user","id":"alice"}', '{"body":"count"}', true,
		       timestamptz '2026-12-01 00:00:00+00' + n * interval '1 millisecond'
		from generate_series(1, $1::int) n`, count); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(t.Context(), "update issues set last_seq = $1 where key = 'T-1'", count); err != nil {
		t.Fatal(err)
	}
}

func countDeps(t testing.TB, database *store.Store) Deps {
	t.Helper()
	return Deps{Store: database, Clock: clocktest.TimeoutsAtGiveUp(t, clock.Real())}
}

func requireCountImports(t testing.TB, trace *countSnapshotTrace, want int) {
	t.Helper()
	trace.mu.Lock()
	defer trace.mu.Unlock()
	if got := len(trace.imports); got != want {
		t.Fatalf("count imported %d snapshots, want %d", got, want)
	}
}

func TestParallelCountsUseOneSnapshotAndCountPendingRowsOnce(t *testing.T) {
	t.Parallel()
	base := storetest.Open(t)
	seedCountPages(t, base, 4001)
	oweDelivery(t, base, nil, "pending", time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC))
	if _, err := base.Pool.Exec(t.Context(), `insert into outbox_role_copy_expiries
		(event_id, role, keep_attempt, copy_sequence, dedupe_key, kept_at, dropped_at, received_at)
		select min(id), 'reviewer', 1, 1, 'key', now(), now(), now() from events`); err != nil {
		t.Fatal(err)
	}
	trace := &countSnapshotTrace{onFetch: func(context.Context) {
		if _, err := base.Pool.Exec(t.Context(), "update events set published_at = now() where id % 2 = 0"); err != nil {
			t.Errorf("concurrent write: %v", err)
		}
		for _, query := range []string{
			"update issues set route = 'session:later' where key = 'T-1'",
			"update delivery_intents set state = 'sent'",
			"update outbox_role_copy_expiries set settled_at = now(), outcome = 'skipped'",
		} {
			if _, err := base.Pool.Exec(t.Context(), query); err != nil {
				t.Errorf("concurrent snapshot change: %v", err)
			}
		}
	}}
	database := countPool(t, base, 4, trace)
	got := unsentCounts(t, countDeps(t, database))
	want := map[string]int64{sendOwnerTopic: 4001, sendSession: 4001, sendIntent: 1, sendRoleKept: 1}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("count across one snapshot = %v, want %v", got, want)
	}
	trace.mu.Lock()
	imports := append([]string(nil), trace.imports...)
	trace.mu.Unlock()
	if len(imports) != 3 || imports[0] != imports[1] || imports[0] != imports[2] {
		t.Fatalf("helpers imported %v, want three imports of the same snapshot", imports)
	}
	if held := trace.held.Load(); held != 0 {
		t.Fatalf("read returned with %d unreleased connections", held)
	}
}

//nolint:paralleltest // keeps the real helper admission window on the isolated test target.
func TestCountAdmissionFallsBackWithoutWaitingForPoolCapacity(t *testing.T) {
	for _, size := range []int32{1, 2} {
		t.Run(fmt.Sprint(size), func(t *testing.T) {
			base := storetest.Open(t)
			seedCountPages(t, base, 3001)
			trace := &countSnapshotTrace{}
			database := countPool(t, base, size, trace)
			got := unsentCounts(t, Deps{Store: database})
			if !reflect.DeepEqual(got, map[string]int64{sendOwnerTopic: 3001, sendSession: 3001}) {
				t.Fatalf("serial fallback count = %v", got)
			}
			if len(trace.imports) != 0 || trace.held.Load() != 0 {
				t.Fatalf("capacity fallback retained helper state: imports=%v held=%d", trace.imports, trace.held.Load())
			}
		})
	}
}

//nolint:paralleltest // keeps the real helper admission window on the isolated test target.
func TestCountAdmissionReturnsHelpersBeforeCountingBesideAnOccupiedSlot(t *testing.T) {
	base := storetest.Open(t)
	seedCountPages(t, base, 3001)
	trace := &countSnapshotTrace{}
	database := countPool(t, base, 4, trace)
	occupied, err := database.Pool.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer occupied.Release()
	var heldAtFetch atomic.Int64
	trace.onFetch = func(context.Context) { heldAtFetch.Store(trace.held.Load()) }
	requireUnsent(t, Deps{Store: database}, "beside an occupied helper slot", map[string]int64{sendOwnerTopic: 3001, sendSession: 3001})
	if held := heldAtFetch.Load(); held != 2 {
		t.Fatalf("serial counting began with %d connections held, want occupied slot and exporter only", held)
	}
	if len(trace.imports) != 0 || trace.held.Load() != 1 {
		t.Fatalf("capacity fallback left helpers beside the occupied slot: imports=%v held=%d", trace.imports, trace.held.Load())
	}
}

type countedSilentClaims struct {
	calls atomic.Int64
	live  atomic.Int64
	peak  atomic.Int64
}

func (c *countedSilentClaims) RoleClaim(ctx context.Context, _ string) (roleresolution.RoleClaim, error) {
	c.calls.Add(1)
	live := c.live.Add(1)
	defer c.live.Add(-1)
	for peak := c.peak.Load(); live > peak; peak = c.peak.Load() {
		if c.peak.CompareAndSwap(peak, live) {
			break
		}
	}
	<-ctx.Done()
	return roleresolution.RoleClaim{}, ctx.Err()
}

func TestCanceledParallelCountJoinsWorkersAndKeepsTheGlobalKVCap(t *testing.T) {
	t.Parallel()
	base := storetest.Open(t)
	seedCountPages(t, base, 4000)
	if _, err := base.Pool.Exec(t.Context(), "update issues set route = 'role:reviewer' where key = 'T-1'"); err != nil {
		t.Fatal(err)
	}
	if _, err := base.Pool.Exec(t.Context(), `update events set actor = '{"kind":"session","id":"writer"}'`); err != nil {
		t.Fatal(err)
	}
	trace := &countSnapshotTrace{}
	database := countPool(t, base, 4, trace)
	claims := &countedSilentClaims{}
	deps := withHeldRoles(countDeps(t, database))
	deps.RoleClaims = claims
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- readOwed(ctx, deps, ampleBudget, func(ctx context.Context, reader *owedReader) error {
			kinds, err := reader.kinds(ctx)
			if err != nil && kinds != nil {
				return fmt.Errorf("partial kinds survived cancellation: %v", kinds)
			}
			return err
		})
	}()
	testwait.Until(t, "a shared role lookup", func() (int64, bool) { got := claims.calls.Load(); return got, got > 0 })
	testwait.Until(t, "all three imported count snapshots", func() (int, bool) {
		trace.mu.Lock()
		defer trace.mu.Unlock()
		return len(trace.imports), len(trace.imports) == 3
	})
	cancel()
	if err := testwait.Receive(t, "all canceled count workers", done); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled read returned %v", err)
	}
	if claims.calls.Load() != 1 || claims.peak.Load() > 16 || claims.live.Load() != 0 || trace.held.Load() != 0 {
		t.Fatalf("workers survived or reread a role: calls=%d peak=%d live=%d held=%d", claims.calls.Load(), claims.peak.Load(), claims.live.Load(), trace.held.Load())
	}
}

func TestSharedHolderReadNeverRunsMoreThanSixteenBucketCalls(t *testing.T) {
	t.Parallel()
	claims := &countedSilentClaims{}
	deps := withHeldRoles(Deps{})
	deps.RoleClaims = claims
	holders := newHolderReads(deps)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var workers sync.WaitGroup
	for worker := range 4 {
		workers.Go(func() {
			var calls sync.WaitGroup
			for role := range 40 {
				calls.Go(func() { _, _ = holders.RoleClaim(ctx, fmt.Sprintf("role-%d-%d", worker, role)) })
			}
			calls.Wait()
		})
	}
	testwait.Until(t, "sixteen shared bucket calls", func() (int64, bool) { live := claims.live.Load(); return live, live >= 16 })
	cancel()
	workers.Wait()
	if claims.peak.Load() != 16 || claims.live.Load() != 0 {
		t.Fatalf("global peak=%d live=%d, want sixteen and none", claims.peak.Load(), claims.live.Load())
	}
}

func TestCountSnapshotImportFailureCancelsEveryWorker(t *testing.T) {
	t.Parallel()
	base := storetest.Open(t)
	seedCountPages(t, base, 4001)
	trace := &countSnapshotTrace{}
	database := countPool(t, base, 4, trace)
	trace.failImport.Store(true)
	var kinds map[string]unsentKind
	err := readOwed(t.Context(), countDeps(t, database), ampleBudget, func(ctx context.Context, reader *owedReader) error {
		var err error
		kinds, err = reader.kinds(ctx)
		return err
	})
	if !errors.Is(err, context.Canceled) || kinds != nil {
		t.Fatalf("import failure lost its cause or returned kinds: %v, %v", err, kinds)
	}
	if trace.held.Load() != 0 {
		t.Fatalf("import failure leaked %d connections", trace.held.Load())
	}
	read, registry := servedBacklog(ampleBudget)
	read.readAt(t.Context(), countDeps(t, database), time.Now())
	requireBacklogSample(t, registry, "with a failed helper snapshot import", false, 1)
}

func TestCountUsesOnlyFourConnectionsOfAProductionSizedPool(t *testing.T) {
	t.Parallel()
	base := storetest.Open(t)
	seedCountPages(t, base, 4001)
	trace := &countSnapshotTrace{}
	database := countPool(t, base, 51, trace)
	requireUnsent(t, countDeps(t, database), "with production-sized pool capacity", map[string]int64{sendOwnerTopic: 4001, sendSession: 4001})
	if len(trace.imports) != 3 || trace.held.Load() != 0 || trace.peak.Load() != 4 {
		t.Fatalf("count helper capacity=%d held=%d peak=%d, want three, none and four", len(trace.imports), trace.held.Load(), trace.peak.Load())
	}
}

type answeredCountClaims struct {
	calls atomic.Int64
}

func (c *answeredCountClaims) RoleClaim(context.Context, string) (roleresolution.RoleClaim, error) {
	c.calls.Add(1)
	return roleresolution.RoleClaim{HolderSessionID: roleHolder}, nil
}

func TestCompletedParallelCountSharesOneRoleAcrossAllPages(t *testing.T) {
	t.Parallel()
	base := storetest.Open(t)
	seedCountPages(t, base, 4001)
	for _, query := range []string{
		"update issues set route = 'role:reviewer' where key = 'T-1'",
		`update events set actor = '{"kind":"session","id":"writer"}'`,
	} {
		if _, err := base.Pool.Exec(t.Context(), query); err != nil {
			t.Fatal(err)
		}
	}
	trace := &countSnapshotTrace{}
	database := countPool(t, base, 4, trace)
	claims := &answeredCountClaims{}
	deps := withHeldRoles(countDeps(t, database))
	deps.RoleClaims = claims
	requireUnsent(t, deps, "after all four readers complete", map[string]int64{sendOwnerTopic: 4001, sendRoleForward: 4001})
	requireCountImports(t, trace, 3)
	if claims.calls.Load() != 1 || trace.held.Load() != 0 {
		t.Fatalf("completed read made %d claims and held %d connections, want one and none", claims.calls.Load(), trace.held.Load())
	}
}

type canceledSiblingClaims struct {
	entered chan struct{}
	ended   chan error
	once    sync.Once
}

func (c *canceledSiblingClaims) RoleClaim(ctx context.Context, _ string) (roleresolution.RoleClaim, error) {
	c.once.Do(func() { close(c.entered) })
	<-ctx.Done()
	c.ended <- ctx.Err()
	return roleresolution.RoleClaim{}, ctx.Err()
}

func TestCountWorkerFailureCancelsItsBlockedSibling(t *testing.T) {
	t.Parallel()
	base := storetest.Open(t)
	seedCountPages(t, base, 4001)
	for _, query := range []string{
		"update issues set route = 'role:reviewer' where key = 'T-1'",
		`update events set actor = '{"kind":"session","id":"writer"}'`,
	} {
		if _, err := base.Pool.Exec(t.Context(), query); err != nil {
			t.Fatal(err)
		}
	}
	claims := &canceledSiblingClaims{entered: make(chan struct{}), ended: make(chan error, 4)}
	trace := &countSnapshotTrace{}
	database := countPool(t, base, 4, trace)
	allImports := make(chan struct{})
	var imports atomic.Int64
	trace.onImport = func(ctx context.Context) {
		if imports.Add(1) == 3 {
			close(allImports)
		}
		select {
		case <-allImports:
		case <-ctx.Done():
		}
		select {
		case <-claims.entered:
		case <-ctx.Done():
		}
	}
	trace.failImport.Store(true)
	deps := withHeldRoles(countDeps(t, database))
	deps.RoleClaims = claims
	err := readOwed(t.Context(), deps, 10*time.Second, func(ctx context.Context, reader *owedReader) error {
		kinds, err := reader.kinds(ctx)
		if kinds != nil {
			t.Errorf("failed worker returned kinds: %v", kinds)
		}
		return err
	})
	requireCountImports(t, trace, 3)
	if !errors.Is(err, context.Canceled) || testwait.Receive(t, "the canceled sibling claim", claims.ended) != context.Canceled || trace.held.Load() != 0 {
		t.Fatalf("worker failure did not cancel and join its sibling: %v, held=%d", err, trace.held.Load())
	}
}

func TestCountHelperAdmissionEndsAtFiveMillisecondsOnItsClock(t *testing.T) {
	t.Parallel()
	base := storetest.Open(t)
	seedCountPages(t, base, 4001)
	trace := &countSnapshotTrace{}
	database := countPool(t, base, 4, trace)
	timers := clocktest.New(time.Now())
	var acquisitions atomic.Int64
	trace.onAcquire = func(ctx context.Context) {
		if acquisitions.Add(1) > 1 {
			<-ctx.Done()
		}
	}
	done := make(chan error, 1)
	go func() {
		done <- readOwed(t.Context(), Deps{Store: database, Clock: timers}, ampleBudget, func(ctx context.Context, reader *owedReader) error {
			kinds, err := reader.kinds(ctx)
			if err == nil && (kinds[sendOwnerTopic].count != 4001 || kinds[sendSession].count != 4001) {
				return fmt.Errorf("serial fallback lost events: %v", kinds)
			}
			return err
		})
	}()
	end := timers.Now().Add(5 * time.Millisecond)
	timers.AwaitArmedCountAt(t, "three helper admission timers at five milliseconds", end, 3)
	timers.Set(end.Add(-time.Nanosecond))
	select {
	case err := <-done:
		t.Fatalf("helper admission ended before five milliseconds: %v", err)
	default:
	}
	timers.Set(end)
	if err := testwait.Receive(t, "the complete serial fallback at the admission bound", done); err != nil {
		t.Fatal(err)
	}
	requireCountImports(t, trace, 0)
	if trace.held.Load() != 0 {
		t.Fatalf("admission timeout retained %d connections", trace.held.Load())
	}
}

func TestOptionalAdmissionPreparationRefusalFallsBackSerial(t *testing.T) {
	t.Parallel()
	base := storetest.Open(t)
	seedCountPages(t, base, 4001)
	trace := &countSnapshotTrace{}
	database := storetest.Reopened(t, base, func(config *pgxpool.Config) {
		config.MaxConns, config.MinConns, config.MinIdleConns = 4, 0, 0
		config.ConnConfig.Tracer = trace
		config.PrepareConn = func(context.Context, *pgx.Conn) (bool, error) { return true, nil }
	})
	warmCountConnections(t, database.Pool, 4)
	var heldAtFetch atomic.Int64
	trace.onFetch = func(context.Context) { heldAtFetch.Store(trace.held.Load()) }
	requireUnsent(t, countDeps(t, database), "after optional preparation-policy refusal", map[string]int64{sendOwnerTopic: 4001, sendSession: 4001})
	requireCountImports(t, trace, 0)
	if heldAtFetch.Load() != 1 || trace.held.Load() != 0 {
		t.Fatalf("acquisition refusal did not release helpers before serial fallback: at_fetch=%d held=%d", heldAtFetch.Load(), trace.held.Load())
	}
}
