//go:build testhooks

package legion

import (
	"context"
	"errors"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	discoveryFallbackProject = "INFRA"
	discoveryFallbackIssue   = "INFRA-1"
)

func TestDiscoveryFallbackUsesBoundLegacyDaemonWithoutStartingARequest(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		setup func(*testing.T, *intakeRig, *Intake)
	}{
		{"slots_exhausted", func(_ *testing.T, _ *intakeRig, in *Intake) {
			for range cap(in.readSlots) {
				in.readSlots <- struct{}{}
			}
		}},
		{"request_write_failed", func(t *testing.T, rig *intakeRig, _ *Intake) {
			if _, err := rig.database.Pool.Exec(testwait.Context(t), `
				alter table legion_state_read_requests add check (project <> 'INFRA')
			`); err != nil {
				t.Fatalf("refuse new request rows for the saved-address project: %v", err)
			}
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rig, legacy, readers := newDiscoveryFallbackRig(t)
			const project, issue = discoveryFallbackProject, discoveryFallbackIssue
			requests := &snapshotTestDaemon{rig: rig, project: project}
			rig.startHeld(func(in *Intake) {
				in.takeOverHook = func(func()) {}
				in.stateReaders, in.discoveryBus = readers, rig.publisher
				tt.setup(t, rig, in)
			})
			result := queueFallbackWholeRead(t, rig, legacy.URL, nil)
			if result.err != nil || result.read == nil || result.read.failure != nil {
				t.Fatalf("whole read = %+v, %v, want a successful saved-address read", result.read, result.err)
			}
			if got := legacy.calls.Load(); got != 1 {
				t.Fatalf("legacy requests = %d, want one authenticated request", got)
			}
			requireLastSeq(t, rig.database, project, 10)
			if got := currentValues(t, rig.database, project)[issue+"/phase"]; got != `"planning"` {
				t.Fatalf("phase after fallback = %s, want planning from the saved-address daemon", got)
			}
			if count, err := requests.pending(); err != nil || count != 0 {
				t.Fatalf("stored discovery requests = %d, %v, want none", count, err)
			}

			registerSnapshotDaemon(t, rig, project)
			rig.clock.advance(ReadRetryAfter)
			result = queueFallbackWholeRead(t, rig, legacy.URL, nil)
			if result.err != nil || result.read == nil || !errors.Is(result.read.failure, errStateReadNotStarted) {
				t.Fatalf("whole read with a live lease = %+v, %v, want the request-start failure", result.read, result.err)
			}
			if got := legacy.calls.Load(); got != 1 {
				t.Fatalf("a live lease allowed a second legacy request, got %d calls", got)
			}
			if count, err := requests.pending(); err != nil || count != 0 {
				t.Fatalf("stored discovery requests after the refused start = %d, %v, want none", count, err)
			}
		})
	}
}

func TestDiscoveryKeepsTheMinuteThrottleAcrossIntakeGenerations(t *testing.T) {
	t.Parallel()
	rig, legacy, readers := newDiscoveryFallbackRig(t)
	const project = discoveryFallbackProject
	registerSnapshotDaemon(t, rig, project)
	rig.startHeld(func(in *Intake) {
		in.takeOverHook = func(func()) {}
		in.stateReaders, in.discoveryBus = readers, rig.publisher
		in.discoveryReadTime = nil
		in.clock = clocktest.WithNow(rig.clock, func() time.Time { return time.Now().Add(2 * time.Second) })
	})
	ctx, pool := testwait.Context(t), rig.database.Pool
	const lease = "test-discovery-retry"
	advance := func() context.Context {
		t.Helper()
		fence, err := duty.AdvanceGeneration(ctx, pool, lease)
		if err != nil {
			t.Fatal(err)
		}
		held, stop := duty.WithFence(ctx, fence)
		t.Cleanup(stop)
		return held
	}
	owed := readOf(Settings{Project: project, StateURL: legacy.URL}, ReadReasonStart)
	first := advance()
	_, started, grantBy, err := rig.intake.startDiscoveredRead(first, owed)
	if err != nil || started.IsZero() || grantBy.Sub(started) != 45*time.Second {
		t.Fatalf("first generation start = %v, deadline %v, error %v, want a 45-second grant window", started, grantBy, err)
	}
	request, err := startStateRequest(first, pool, project, grantBy)
	if err != nil {
		t.Fatal(err)
	}
	var retainedDeadline time.Time
	if err := pool.QueryRow(ctx, `select grant_by from legion_state_read_requests where request_id = $1`, request.ID).
		Scan(&retainedDeadline); err != nil || !retainedDeadline.Equal(grantBy) {
		t.Fatalf("stored grant deadline = %s, %v, want the recorded start's deadline %s", retainedDeadline, err, grantBy)
	}
	second := advance()
	if grant, err := CheckInDaemon(ctx, pool, project, 0, snapshotCheckIn()); err != nil || grant != nil {
		t.Fatalf("check-in after takeover = %+v, %v, want no grant from the old generation", grant, err)
	}
	ageRead := func(age time.Duration) time.Time {
		t.Helper()
		var previous time.Time
		if err := pool.QueryRow(ctx, `update legion_event_cursors
			set last_read_started_at = clock_timestamp() - $2::interval where project = $1
			returning last_read_started_at`, project, pgxInterval(age)).Scan(&previous); err != nil {
			t.Fatal(err)
		}
		return previous
	}
	previous := ageRead(59 * time.Second)
	if localAge := rig.intake.clock.Now().Sub(previous); localAge < time.Minute {
		t.Fatalf("the incoming replica's clock puts the prior start %s ago, want over a minute", localAge)
	}
	_, _, _, err = rig.intake.startDiscoveredRead(second, owed)
	var early *readNotDue
	if !errors.As(err, &early) || early.after <= 0 || early.after > time.Second {
		t.Fatalf("new generation at database time 59 seconds: %v, want the remaining shared throttle", err)
	}
	previous = ageRead(time.Minute)
	_, started, grantBy, err = rig.intake.startDiscoveredRead(second, owed)
	if err != nil || started.Sub(previous) < time.Minute {
		t.Fatalf("new generation at database time 60 seconds: started %s after its predecessor, error %v", started.Sub(previous), err)
	}
	next, err := startStateRequest(second, pool, project, grantBy)
	if err != nil || next.ID == request.ID {
		t.Fatalf("new generation request = %+v, %v, want a replacement for %s", next, err, request.ID)
	}
}

func TestDiscoveryFallbackLeaseAndGrantDecision(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		renewFirst bool
		grantFirst bool
		want       error
	}{
		{name: "expired and ungranted closes the grant path", want: errStateReadNoGrant},
		{name: "a concurrent renewal that takes the decision first prevents fallback", renewFirst: true, want: ErrStateReadExpired},
		{name: "a grant prevents fallback after the lease and transfer expire", grantFirst: true, want: ErrStateReadExpired},
	} {
		t.Run(tc.name, func(t *testing.T) {
			database := storetest.Open(t)
			ctx, pool := testwait.Context(t), database.Pool
			const project = discoveryFallbackProject
			seedProject(t, database, project)
			fence, err := duty.AdvanceGeneration(ctx, pool, "test-state-read-decision")
			if err != nil {
				t.Fatal(err)
			}
			held, stop := duty.WithFence(ctx, fence)
			defer stop()
			var grantBy time.Time
			if err := pool.QueryRow(ctx, `select clock_timestamp() + interval '45 seconds'`).Scan(&grantBy); err != nil {
				t.Fatal(err)
			}
			request, err := startStateRequest(held, pool, project, grantBy)
			if err != nil {
				t.Fatal(err)
			}
			if tc.grantFirst {
				grant, err := CheckInDaemon(ctx, pool, project, 0, snapshotCheckIn())
				if err != nil || grant == nil || grant.RequestID != request.ID {
					t.Fatalf("check-in before expiration = %+v, %v, want the grant for %s", grant, err, request.ID)
				}
			}
			if _, err := pool.Exec(ctx, `
				with expired_lease as (
					update legion_daemon_check_ins set lease_until = clock_timestamp() where project = $1
				)
				update legion_state_read_requests set grant_by = clock_timestamp(),
					upload_by = case when epoch is not null then clock_timestamp() end
				where project = $1`, project); err != nil {
				t.Fatal(err)
			}
			checkIn := func() {
				t.Helper()
				if grant, err := CheckInDaemon(ctx, pool, project, 0, snapshotCheckIn()); err != nil || grant != nil {
					t.Fatalf("check-in after the grant deadline = %+v, %v, want no grant", grant, err)
				}
			}
			if tc.renewFirst {
				checkIn()
			}
			_, _, err = waitForSnapshot(held, pool, request)
			if !errors.Is(err, tc.want) {
				t.Fatalf("fallback decision = %v, want %v", err, tc.want)
			}
			if !tc.renewFirst {
				checkIn()
			}
			if _, err := BeginStateUpload(ctx, pool, project, request.ID, 0); !errors.Is(err, ErrStateReadExpired) {
				t.Fatalf("body reservation after deciding fallback = %v, want an expired request", err)
			}
		})
	}
}

func TestStateRequestWaitRecoversAfterATransientDatabaseFailure(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx, pool := testwait.Context(t), database.Pool
	const project = discoveryFallbackProject
	seedProject(t, database, project)
	fence, err := duty.AdvanceGeneration(ctx, pool, "test-state-read-transient-wait")
	if err != nil {
		t.Fatal(err)
	}
	held, stop := duty.WithFence(ctx, fence)
	defer stop()
	grantBy := time.Now().Add(stateReadGrantWindow)
	request, err := startStateRequest(held, pool, project, grantBy)
	if err != nil {
		t.Fatal(err)
	}
	fault := &fallbackAcceptanceReadFault{failed: make(chan error, 1)}
	traced := storetest.Traced(t, pool, fault, nil)
	type reply struct {
		body  []byte
		epoch int64
		err   error
	}
	result := make(chan reply, 1)
	go func() {
		body, epoch, err := waitForSnapshot(held, traced, request)
		result <- reply{body, epoch, err}
	}()
	if err := testwait.Receive(t, "the first snapshot poll to fail", fault.failed); !errors.Is(err, context.Canceled) {
		t.Fatalf("the injected query failure = %v, want cancellation", err)
	}
	grant, err := CheckInDaemon(ctx, pool, project, 0, snapshotCheckIn())
	if err != nil || grant == nil || grant.RequestID != request.ID {
		t.Fatalf("check-in after the failed poll = %+v, %v, want the original request %s", grant, err, request.ID)
	}
	reservedBy, err := BeginStateUpload(ctx, pool, project, request.ID, 0)
	if err != nil || !reservedBy.Equal(grant.UploadBy) {
		t.Fatalf("reserve after the failed poll = %v, %v, want the granted deadline %v", reservedBy, err, grant.UploadBy)
	}
	body := daemonState(project, 1, planning(project))
	if err := CompleteStateUpload(ctx, pool, project, request.ID, 0, []byte(body)); err != nil {
		t.Fatal(err)
	}
	got := testwait.Receive(t, "the original waiter to receive the upload", result)
	if got.err != nil || got.epoch != 0 || string(got.body) != body {
		t.Fatalf("original waiter after the transient database failure = %q, %d, %v, want the uploaded snapshot", got.body, got.epoch, got.err)
	}
}

func TestStateRequestWaitRetiresTheRequestAfterTheDecisionLockTimesOut(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx, pool := testwait.Context(t), database.Pool
	const project = discoveryFallbackProject
	seedProject(t, database, project)
	fence, err := duty.AdvanceGeneration(ctx, pool, "test-state-read-retirement")
	if err != nil {
		t.Fatal(err)
	}
	held, stop := duty.WithFence(ctx, fence)
	defer stop()
	request, err := startStateRequest(held, pool, project, time.Now().Add(stateReadGrantWindow))
	if err != nil {
		t.Fatal(err)
	}
	block, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = block.Rollback(ctx) }()
	if err := lockStateReadDecision(ctx, block, project); err != nil {
		t.Fatal(err)
	}
	fault := &stateReadDecisionLockFault{}
	traced := storetest.Traced(t, pool, fault, map[string]string{"lock_timeout": "50ms"})
	wait, cancel := context.WithCancel(held)
	cancel()
	result := make(chan error, 1)
	go func() {
		_, _, err := waitForSnapshot(wait, traced, request)
		result <- err
	}()
	testwait.Until(t, "retirement to retry its decision lock or the waiter to exit", func() (int32, bool) {
		failures := fault.failures.Load()
		return failures, failures >= 2 || len(result) != 0
	})
	if err := block.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the canceled waiter to retire its request", result); !errors.Is(err, context.Canceled) {
		t.Fatalf("the canceled waiter returned %v, want cancellation", err)
	}
	if grant, err := CheckInDaemon(ctx, pool, project, 0, snapshotCheckIn()); err != nil || grant != nil {
		t.Fatalf("check-in after canceled wait and decision lock timeout = %+v, %v, want no ownerless grant", grant, err)
	}
}

type stateReadDecisionLockFault struct{ failures atomic.Int32 }

type stateReadDecisionLockFaultKey struct{}

func (f *stateReadDecisionLockFault) TraceQueryStart(ctx context.Context, _ *pgx.Conn, query pgx.TraceQueryStartData) context.Context {
	if strings.Contains(query.SQL, "select pg_advisory_xact_lock(") {
		return context.WithValue(ctx, stateReadDecisionLockFaultKey{}, true)
	}
	return ctx
}

func (f *stateReadDecisionLockFault) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, query pgx.TraceQueryEndData) {
	if ctx.Value(stateReadDecisionLockFaultKey{}) != nil && query.Err != nil {
		f.failures.Add(1)
	}
}

func TestDiscoveryFallbackReplaysRetainedMovesAfterStreamLookupRecovers(t *testing.T) {
	t.Parallel()
	rig, legacy, readers := newDiscoveryFallbackRig(t)
	const project, issue = discoveryFallbackProject, discoveryFallbackIssue
	rig.startWith(func(in *Intake) { in.stateReaders = readers })
	rig.awaitStartingRead(project)
	rig.drained(project)
	requireLastSeq(t, rig.database, project, 10)
	rig.stop()
	rig.clock.advance(ReadRetryAfter + time.Second)
	legacy.snapshot.Store(daemonState(project, 12, inPhase("reviewing")))

	ctx := testwait.Context(t)
	relay := testnats.StartUnansweredRelayOn(t, testnats.URL(t), testnats.StreamInfo(envoybustest.Stream))
	client := envoybustest.HeldClient(t, relay.URL())
	const refused = "test.discovery-fallback.stream-info-refused"
	testnats.RespondOn(t, rig.publisher.ConnectedConn(), refused, `{"error":{"code":503,"err_code":10008,"description":"JetStream system temporarily unavailable"}}`)
	relay.Misdirect(0, 2, refused)
	if info, err := client.NotificationStreamInfo(ctx); err == nil {
		t.Fatalf("stream lookup with the refusal armed = %+v, want an error", info)
	}
	sub := &snapshotTestDaemon{rig: rig, project: project}
	rig.startHeld(func(in *Intake) {
		in.takeOverHook = func(func()) {}
		in.stateReaders, in.discoveryBus = readers, client
		for range cap(in.readSlots) {
			in.readSlots <- struct{}{}
		}
	})
	queued := make(chan struct{})
	begin, retry := make(chan bool, 1), make(chan bool, 1)
	defer close(begin)
	defer close(retry)
	first, second := make(chan fallbackReadResult, 1), make(chan fallbackReadResult, 1)
	rig.queue(project, func(ctx context.Context) {
		close(queued)
		if <-begin {
			first <- readFallbackWhole(rig, ctx, legacy.URL)
		}
		if <-retry {
			second <- readFallbackWhole(rig, ctx, legacy.URL)
		}
	})
	testwait.Receive(t, "the fallback reads to hold the project runner", queued)
	testingAt := rig.publish(project, change(11, issue, moved("phase", "testing")))
	reviewingAt := rig.publish(project, change(12, issue, moved("phase", "reviewing")))
	tail := rig.storedSeq()
	begin <- true
	outage := testwait.Receive(t, "the fallback read during the lookup refusal", first)
	if outage.err != nil || outage.read == nil || outage.read.failure == nil || outage.read.observed {
		t.Fatalf("whole read during the lookup refusal = %+v, %v, want a failed read without observations", outage.read, outage.err)
	}
	if calls := legacy.calls.Load(); calls != 2 {
		t.Fatalf("legacy requests during the refusal = %d, want one baseline and one authenticated fallback", calls)
	}
	if c := fallbackCursor(t, rig); !c.readOwed() || stateValue(c.lastSeq) != 10 {
		t.Fatalf("cursor during the refusal = %+v, want the original state and an owed read", c)
	}
	if got := history(t, rig.database, project, issue, FieldPhase); !slices.Equal(got, []string{`"planning"`}) {
		t.Fatalf("phase history during the refusal = %v, want only the baseline planning phase", got)
	}

	stream, err := client.NotificationStreamInfo(ctx)
	if err != nil || !stream.FromLeader || stream.Epoch <= 0 || stream.LastSeq != tail {
		t.Fatalf("stream after the refusal = %+v, %v, want the leader's position at %d", stream, err, tail)
	}
	rig.clock.advance(ReadRetryAfter + time.Second)
	retry <- true
	recovered := testwait.Receive(t, "the fallback read with a confirmed stream epoch", second)
	if recovered.err != nil || recovered.read == nil || recovered.read.failure != nil || recovered.read.replay == nil {
		t.Fatalf("whole read after lookup recovery = %+v, %v, want a successful saved-address read with replay", recovered.read, recovered.err)
	}
	if calls := legacy.calls.Load(); calls != 3 {
		t.Fatalf("legacy requests after lookup recovery = %d, want one additional authenticated fallback", calls)
	}
	if c := fallbackCursor(t, rig); c.readOwed() || stateValue(c.lastSeq) != 12 || !c.hasStreamMessage(stream.Epoch, int64(tail)) {
		t.Fatalf("cursor after lookup recovery = %+v, want sequence 12 with replay committed through %d", c, tail)
	}
	phases := discoveryRestartPhases(t, rig, project, issue)
	want := []discoveryRestartPhase{{`"testing"`, testingAt}, {`"reviewing"`, reviewingAt}}
	if len(phases) != 3 || !slices.EqualFunc(phases[1:], want, discoveryRestartPhase.equal) {
		t.Fatalf("phase history after lookup recovery = %v, want planning followed by the two retained moves %v", phases, want)
	}
	if messages, err := sub.pending(); err != nil || messages != 0 {
		t.Fatalf("stored discovery requests = %d, %v, want none", messages, err)
	}
}

func TestDiscoveryFallbackRefusesALeaderConfirmedStreamEpochMismatch(t *testing.T) {
	t.Parallel()
	rig, legacy, readers := newDiscoveryFallbackRig(t)
	stream, err := rig.publisher.NotificationStreamInfo(testwait.Context(t))
	if err != nil || !stream.FromLeader || stream.Epoch <= 0 {
		t.Fatalf("read the physical stream epoch: %+v, %v", stream, err)
	}
	rig.startHeld(func(in *Intake) {
		in.takeOverHook = func(func()) {}
		in.stateReaders, in.discoveryBus = readers, rig.publisher
	})
	result := queueFallbackWholeRead(t, rig, legacy.URL, func(ctx context.Context) context.Context {
		rig.intake.streamEpoch.Store(stream.Epoch + 1)
		return ctx
	})
	if result.err == nil || !strings.Contains(result.err.Error(), "notifications stream changed") || result.read != nil {
		t.Fatalf("whole read after a confirmed stream change = %+v, %v, want the stream-change refusal", result.read, result.err)
	}
	if got := legacy.calls.Load(); got != 0 {
		t.Fatalf("legacy requests across a confirmed stream change = %d, want none", got)
	}
}

func TestDiscoveryFallbackLeavesReadOwedWhenAcceptanceIsUnknown(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"database_read_failed", "intake_canceled", "intake_canceled_after_reservation"} {
		t.Run(name, func(t *testing.T) {
			rig, legacy, readers := newDiscoveryFallbackRig(t)
			const project = discoveryFallbackProject
			sub := registerSnapshotDaemon(t, rig, project)
			if name == "database_read_failed" {
				if _, err := rig.database.Pool.Exec(testwait.Context(t), `
					create function refuse_state_request_poll() returns trigger language plpgsql as $$
					begin
						raise check_violation using message = 'refuse the snapshot poll';
					end;
					$$;
					create trigger refuse_state_request_poll before delete on legion_state_read_requests
						for each statement execute function refuse_state_request_poll()
				`); err != nil {
					t.Fatal(err)
				}
			}
			rig.startHeld(func(in *Intake) {
				in.takeOverHook = func(func()) {}
				in.stateReaders, in.discoveryBus = readers, rig.publisher
			})
			result := make(chan fallbackReadResult, 1)
			cancelRead := make(chan context.CancelFunc, 1)
			rig.queue(project, func(ctx context.Context) {
				ctx, cancel := context.WithCancel(ctx)
				defer cancel()
				cancelRead <- cancel
				result <- readFallbackWhole(rig, ctx, legacy.URL)
			})
			request := receiveSnapshotRequest(t, rig, sub)
			ctx, pool := testwait.Context(t), rig.database.Pool
			reserved := name == "intake_canceled_after_reservation"
			if reserved {
				uploadBy, err := grantSnapshotRequest(t, rig, request, 0)
				if err != nil {
					t.Fatal(err)
				}
				if by, err := BeginStateUpload(ctx, pool, project, request.ID, 0); err != nil || !by.Equal(uploadBy) {
					t.Fatalf("reserve the upload before cancellation = %v, %v, want %v", by, err, uploadBy)
				}
			}
			if name != "database_read_failed" {
				testwait.Receive(t, "the whole read's cancel function", cancelRead)()
			}
			got := testwait.Receive(t, "the whole read with unknown acceptance", result)
			if name == "database_read_failed" {
				if got.err != nil || got.read == nil || refusedForGood(got.read.failure) == nil {
					t.Fatalf("whole read after the failed acceptance query = %+v, %v, want a recorded failed read", got.read, got.err)
				}
			} else if !errors.Is(got.err, context.Canceled) || got.read != nil {
				t.Fatalf("whole read after cancellation = %+v, %v, want cancellation", got.read, got.err)
			}
			if got := legacy.calls.Load(); got != 0 {
				t.Fatalf("legacy requests with unknown acceptance = %d, want none", got)
			}
			if c := fallbackCursor(t, rig); !c.readOwed() || c.lastReadStartedAt == nil || c.lastSeq != nil || c.replayFloor == nil {
				t.Fatalf("cursor with unknown acceptance = %+v, want the original read still owed", c)
			}
			var storedID string
			if err := rig.database.Pool.QueryRow(testwait.Context(t), `
				select request_id from legion_state_read_requests where project = $1
			`, project).Scan(&storedID); err != nil || storedID != request.ID {
				t.Fatalf("stored request = %q, %v, want unresolved request %q", storedID, err, request.ID)
			}
			if grant, err := CheckInDaemon(testwait.Context(t), rig.database.Pool, project, 0, snapshotCheckIn()); err != nil || grant != nil {
				t.Fatalf("check-in after the failed wait = %+v, %v, want no ownerless grant", grant, err)
			}
			if reserved {
				body := []byte(daemonState(project, 1, planning(project)))
				if err := CompleteStateUpload(ctx, pool, project, request.ID, 0, body); !errors.Is(err, ErrStateReadExpired) {
					t.Fatalf("complete after the waiter abandoned the reservation = %v, want expired request", err)
				}
			}
		})
	}
}

type fallbackReadResult struct {
	read *wholeRead
	err  error
}

func queueFallbackWholeRead(t *testing.T, rig *intakeRig, url string, prepare func(context.Context) context.Context) fallbackReadResult {
	t.Helper()
	result := make(chan fallbackReadResult, 1)
	rig.queue(discoveryFallbackProject, func(ctx context.Context) {
		if prepare != nil {
			ctx = prepare(ctx)
		}
		result <- readFallbackWhole(rig, ctx, url)
	})
	return testwait.Receive(t, "the whole read on the project runner", result)
}

func readFallbackWhole(rig *intakeRig, ctx context.Context, url string) fallbackReadResult {
	var pending *wholeRead
	setting := Settings{Project: discoveryFallbackProject, StateURL: url}
	read, err := rig.intake.readWhole(ctx, readOf(setting, ReadReasonStart), &pending)
	return fallbackReadResult{read, err}
}

type fallbackAcceptanceReadFault struct {
	injected atomic.Bool
	failed   chan error
}

type fallbackAcceptanceFaultKey struct{}

func (f *fallbackAcceptanceReadFault) TraceQueryStart(ctx context.Context, _ *pgx.Conn, query pgx.TraceQueryStartData) context.Context {
	if strings.Contains(query.SQL, "delete from legion_state_read_requests where project") && f.injected.CompareAndSwap(false, true) {
		failed, cancel := context.WithCancel(context.WithValue(ctx, fallbackAcceptanceFaultKey{}, true))
		cancel()
		return failed
	}
	return ctx
}

func (f *fallbackAcceptanceReadFault) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, query pgx.TraceQueryEndData) {
	if ctx.Value(fallbackAcceptanceFaultKey{}) != nil {
		f.failed <- query.Err
	}
}

func TestDiscoveryFallbackUsesBoundLegacyDaemonAfterUngrantableRequest(t *testing.T) {
	t.Parallel()
	rig, legacy, readers := newDiscoveryFallbackRig(t)
	const project, issue = discoveryFallbackProject, discoveryFallbackIssue
	ctx, pool := testwait.Context(t), rig.database.Pool
	if _, _, err := New(legacy.URL).State(ctx); !errors.Is(err, ErrUnavailable) || !strings.Contains(err.Error(), "answered 403") {
		t.Fatalf("state request without the saved bearer: %v, want HTTP 403", err)
	}

	sub := registerSnapshotDaemon(t, rig, project)
	rig.startWith(func(in *Intake) {
		in.stateReaders, in.discoveryBus = readers, rig.publisher
	})
	request := receiveSnapshotRequest(t, rig, sub)
	if got := legacy.calls.Load(); got != 1 {
		t.Fatalf("legacy requests before the acceptance deadline: %d, want only the unauthenticated control", got)
	}
	tag, err := pool.Exec(ctx, `
		with expired_lease as (
			update legion_daemon_check_ins set lease_until = clock_timestamp() - interval '1 second' where project = $1
		)
		update legion_state_read_requests set grant_by = clock_timestamp() - interval '1 second'
		where project = $1 and request_id = $2 and grant_by > clock_timestamp()
			and epoch is null and upload_by is null and not uploading and snapshot is null
	`, project, request.ID)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("expire the unaccepted request %s: %d rows, %v", request.ID, tag.RowsAffected(), err)
	}
	rig.awaitStartingRead(project)
	rig.drained(project)
	if got := legacy.calls.Load(); got != 2 {
		t.Fatalf("legacy requests after the unaccepted read: %d, want the control and one authenticated fallback", got)
	}
	requireLastSeq(t, rig.database, project, 10)
	if got := currentValues(t, rig.database, project)[issue+"/phase"]; got != `"planning"` {
		t.Fatalf("phase after fallback = %s, want planning from the legacy snapshot", got)
	}
	if setting, err := GetSettings(ctx, pool, project); err != nil || setting.StateURL != legacy.URL {
		t.Fatalf("setting after fallback = %+v, %v, want %s", setting, err, legacy.URL)
	}
	sub = registerSnapshotDaemon(t, rig, project)
	rig.clock.advance(ReadRetryAfter + time.Second)

	rig.publish(project, change(12, issue, moved("phase", "testing")))
	answerSnapshotRequest(t, rig, sub, daemonState(project, 12, inPhase("testing")))
	rig.settledThrough(rig.storedSeq())
	rig.drained(project)
	if _, err := GetSettings(ctx, pool, project); !errors.Is(err, ErrNoSettings) {
		t.Fatalf("setting after the accepted snapshot = %v, want it hidden", err)
	}
	if got := legacy.calls.Load(); got != 2 {
		t.Fatalf("legacy requests after the accepted snapshot: %d, want none after the fallback", got)
	}

	rig.stop()
	rig.clock.advance(ReadRetryAfter + time.Second)
	legacy.snapshot.Store(daemonState(project, 14, inPhase("reviewing")))
	rig.startWith(func(in *Intake) { in.stateReaders = readers })
	rig.publish(project, change(14, issue, moved("phase", "reviewing")))
	rig.settledThrough(rig.storedSeq())
	rig.drained(project)
	if got := legacy.calls.Load(); got != 3 {
		t.Fatalf("legacy requests after restarting without discovery: %d, want one additional authenticated read", got)
	}
	reads := wholeReadsOf(t, rig.database, project)
	if len(reads) != 3 {
		t.Fatalf("whole reads = %v, want fallback, accepted snapshot and legacy rollback", reads)
	}
	requireWholeRead(t, reads[1], ReadReasonGap, true)
	requireWholeRead(t, reads[2], ReadReasonGap, true)
	requireLastSeq(t, rig.database, project, 14)
	if got, want := history(t, rig.database, project, issue, FieldPhase), []string{`"planning"`, `"testing"`, `"reviewing"`}; !slices.Equal(got, want) {
		t.Fatalf("phase history through rollback = %v, want %v", got, want)
	}
}

func TestDiscoveryFallbackLeavesReadOwedAfterAcceptedUploadRefusal(t *testing.T) {
	t.Parallel()
	rig, legacy, readers := newDiscoveryFallbackRig(t)
	const project, issue = discoveryFallbackProject, discoveryFallbackIssue
	ctx, pool := testwait.Context(t), rig.database.Pool
	rig.startWith(func(in *Intake) { in.stateReaders = readers })
	rig.awaitStartingRead(project)
	rig.publish(project, change(11, issue, moved("phase", "testing")))
	rig.settled()
	requireLastSeq(t, rig.database, project, 11)
	before := currentValues(t, rig.database, project)
	stream, err := rig.publisher.NotificationStreamInfo(ctx)
	if err != nil || !stream.FromLeader || stream.Epoch <= 0 || stream.LastSeq != rig.storedSeq() {
		t.Fatalf("stream before discovery = %+v, %v, want the leader's position at the published state", stream, err)
	}
	if got := legacy.calls.Load(); got != 1 {
		t.Fatalf("legacy requests in the old intake: %d, want one successful control", got)
	}
	rig.stop()
	rig.clock.advance(ReadRetryAfter + time.Second)
	legacy.snapshot.Store(daemonState(project, 13, inPhase("reviewing")))

	sub := registerSnapshotDaemon(t, rig, project)
	rig.startWith(func(in *Intake) {
		in.stateReaders, in.discoveryBus = readers, rig.publisher
	})
	request := receiveSnapshotRequest(t, rig, sub)
	const epoch = 0
	acceptedBy, err := grantSnapshotRequest(t, rig, request, epoch)
	if err != nil || !acceptedBy.After(request.RequestedAt) {
		t.Fatalf("accept request %s: upload by %s, %v", request.ID, acceptedBy, err)
	}
	reservedBy, err := BeginStateUpload(ctx, pool, project, request.ID, epoch)
	if err != nil || !reservedBy.Equal(acceptedBy) {
		t.Fatalf("reserve request %s: upload by %s, %v, want acceptance deadline %s", request.ID, reservedBy, err, acceptedBy)
	}
	wantFloor := stateStreamPosition{Epoch: stream.Epoch, Sequence: stream.LastSeq, StoreID: rigStateID, Run: rigRun, StateSeq: 11}
	if floor := fallbackCursor(t, rig).replayFloor; floor == nil || *floor != wantFloor {
		t.Fatalf("replay floor at acceptance = %+v, want %+v", floor, wantFloor)
	}

	rig.publish(project, change(13, issue, moved("phase", "reviewing")))
	gap := rig.storedSeq()
	if gap <= wantFloor.Sequence {
		t.Fatalf("gap message stored at %d, want a position beyond the original replay floor %d", gap, wantFloor.Sequence)
	}
	if err := CompleteStateUpload(ctx, pool, project, request.ID, epoch, []byte(`{"daemon":`)); !errors.Is(err, ErrInvalidSnapshot) {
		t.Fatalf("complete the reserved upload with truncated JSON: %v, want invalid snapshot", err)
	}
	tag, err := pool.Exec(ctx, `
		update legion_state_read_requests set upload_by = clock_timestamp() - interval '1 second'
		where project = $1 and request_id = $2 and epoch = $3 and uploading and snapshot is null
			and upload_by > clock_timestamp()
	`, project, request.ID, epoch)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("expire the accepted reservation %s: %d rows, %v", request.ID, tag.RowsAffected(), err)
	}
	rig.awaitWholeReads(2)
	rig.settledHolding(1)
	rig.drained(project)

	if got := legacy.calls.Load(); got != 1 {
		t.Fatalf("legacy requests after refusing the accepted upload: %d, want only the old intake's control", got)
	}
	reads := wholeReadsOf(t, rig.database, project)
	if len(reads) != 2 {
		t.Fatalf("whole reads = %v, want the old intake's success and the discovery intake's failure", reads)
	}
	requireWholeRead(t, reads[1], ReadReasonStart, false)
	if reads[1].error == nil || !strings.Contains(*reads[1].error, ErrStateReadExpired.Error()) {
		t.Fatalf("failed whole read = %v, want the accepted upload's expiration", reads[1])
	}
	c := fallbackCursor(t, rig)
	if c.replayFloor == nil || *c.replayFloor != wantFloor || !slices.Contains(c.readReasons, ReadReasonRetry) || stateValue(c.readHolder) != int64(gap) {
		t.Fatalf("after the failed read, floor = %+v, reasons = %v, holder = %v; want floor %+v and a retry held by stream sequence %d",
			c.replayFloor, c.readReasons, orNone(c.readHolder), wantFloor, gap)
	}
	if c.stateURL != legacy.URL || stateValue(c.stateID) != rigStateID || stateValue(c.run) != rigRun || stateValue(c.lastSeq) != 11 || c.replayPosition != nil || c.discoveredAt != nil {
		t.Fatalf("after the failed read, cursor = %+v, want the old store at sequence 11 with the saved URL and no discovery position", c)
	}
	if got := currentValues(t, rig.database, project); !maps.Equal(got, before) {
		t.Fatalf("observations after the failed read = %v, want the previous observations %v", got, before)
	}
	if got, want := history(t, rig.database, project, issue, FieldPhase), []string{`"planning"`, `"testing"`}; !slices.Equal(got, want) {
		t.Fatalf("phase history after the failed read = %v, want %v", got, want)
	}
	if setting, err := GetSettings(ctx, pool, project); err != nil || setting.StateURL != legacy.URL {
		t.Fatalf("setting after the failed read = %+v, %v, want %s", setting, err, legacy.URL)
	}
}

type discoveryFallbackDaemon struct {
	*httptest.Server
	calls    atomic.Int32
	snapshot atomic.Value
}

func newDiscoveryFallbackRig(t *testing.T) (*intakeRig, *discoveryFallbackDaemon, StateReaders) {
	t.Helper()
	const bearer = "legacy-state-bearer-for-discovery-fixture"
	const project = discoveryFallbackProject
	rig := newIntakeRig(t)
	legacy := &discoveryFallbackDaemon{}
	legacy.snapshot.Store(daemonState(project, 10, planning(project)))
	legacy.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		legacy.calls.Add(1)
		if req.Method != http.MethodGet || req.URL.Path != "/legion/v1/state" || req.URL.Query().Get("view") != "observed" {
			http.NotFound(w, req)
			return
		}
		if auth := req.Header.Values("Authorization"); len(auth) != 1 || auth[0] != "Bearer "+bearer {
			http.Error(w, "invalid state read credential", http.StatusForbidden)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, legacy.snapshot.Load().(string))
	}))
	t.Cleanup(legacy.Close)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, project), []byte(bearer+"\n"), 0o600); err != nil {
		t.Fatalf("write the fixture's state bearer: %v", err)
	}
	seedLegionProject(t, rig.database, project, legacy.URL)
	return rig, legacy, StateReaders{TokenDir: dir, URLs: map[string]string{project: legacy.URL}}
}

func fallbackCursor(t *testing.T, rig *intakeRig) cursor {
	t.Helper()
	c, err := scanCursor(rig.database.Pool.QueryRow(testwait.Context(t), cursorQuery, discoveryFallbackProject))
	if err != nil || !c.exists {
		t.Fatalf("read the stored cursor for %s: %+v, %v", discoveryFallbackProject, c, err)
	}
	return c
}
