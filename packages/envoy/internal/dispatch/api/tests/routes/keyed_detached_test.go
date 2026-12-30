//go:build testhooks

package routes_test

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

type keyedReply struct {
	status int
	body   string
	header http.Header
	err    error
}

func keyedPostAnswered(t *testing.T, server *httptest.Server, path, body, key string) keyedReply {
	t.Helper()
	status, body, header, err := apitest.KeyedPostContext(testwait.Context(t), server, path, body, key)
	return keyedReply{status: status, body: body, header: header, err: err}
}

func TestAKeyedWriteSlowerThanItsClientFinishesAndIsReplayed(t *testing.T) {
	t.Parallel()
	running := make(chan struct{})
	release, releaseOnce := apitest.HeldUntilReleased(t)
	options := testserver.TestServerOptions{Clock: clocktest.New(apitest.FakeClockEpoch)}
	rig := testserver.NewWritingRigWith(t, options, func(run int32, w http.ResponseWriter, r *http.Request, write testserver.RigWrite) {
		if run == 1 {
			close(running)
			select {
			case <-release:
			case <-r.Context().Done():
			}
			if r.Context().Err() != nil {
				core.WriteJSON(w, http.StatusServiceUnavailable, core.ErrorBodyForTest{Code: "CUT_OFF", Error: "the run was cut off with its client"})
				return
			}
		}
		if err := write(r.Context(), nil); err != nil {
			t.Errorf("run %d's write: %v", run, err)
		}
		testserver.AnswerRun(run, w, r)
	})
	clientGone, served := make(chan struct{}), make(chan struct{})
	var first atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if first.CompareAndSwap(false, true) {
			context.AfterFunc(r.Context(), func() { close(clientGone) })
			defer close(served)
		}
		rig.Handler.ServeHTTP(w, r)
	}))
	testcleanup.Add(t, server.Close)
	defer releaseOnce()

	ctx := testwait.Context(t)
	var beforeClaim time.Time
	if err := rig.Database.Pool.QueryRow(ctx, `select clock_timestamp()`).Scan(&beforeClaim); err != nil {
		t.Fatalf("read the database clock before claiming slow-press: %v", err)
	}
	client, giveUp := context.WithCancel(ctx)
	defer giveUp()
	firstReply := make(chan error, 1)
	go func() {
		_, _, _, err := apitest.KeyedPostContext(client, server, "/test/a/writes", `{"n":1}`, "slow-press")
		firstReply <- err
	}()
	testwait.Receive(t, "the first attempt's run to start", running)
	giveUp()
	if err := testwait.Receive(t, "the first client to give up", firstReply); !errors.Is(err, context.Canceled) {
		t.Fatalf("the first client's error = %v, want cancellation while its handler was held", err)
	}
	testwait.Receive(t, "the client cancellation to reach the server", clientGone)
	leasedAt := requestKeyLeasedAt(t, ctx, rig, "slow-press")
	if leasedAt == nil || leasedAt.Before(beforeClaim) {
		t.Fatalf("the claim's leased_at for alice/slow-press = %v, want a timestamp at or after %v", leasedAt, beforeClaim)
	}
	setRequestKeyLeaseAge(t, rig, "slow-press", 0)
	repeat := keyedPostAnswered(t, server, "/test/a/writes", `{"n":1}`, "slow-press")
	if repeat.err != nil || repeat.status != http.StatusConflict || !strings.Contains(repeat.body, contracts.IdempotencyKeyInFlight) ||
		repeat.header.Get("Retry-After") != "1" {
		t.Fatalf("the repeat after the client gave up: %d %s (%v), want 409 %s: the first run is still going",
			repeat.status, repeat.body, repeat.err, contracts.IdempotencyKeyInFlight)
	}
	releaseOnce()
	testwait.Receive(t, "the first run to finish serving and save its answer", served)
	answer := keyedPostAnswered(t, server, "/test/a/writes", `{"n":1}`, "slow-press")
	if answer.err != nil {
		t.Fatalf("the repeat after the first run finished: %v", answer.err)
	}
	if answer.status != http.StatusCreated || answer.header.Get(contracts.IdempotencyReplayedHeader) != "?1" || !strings.Contains(answer.body, `"run":1`) {
		t.Fatalf("the repeat once the first run finished: %d %s replayed=%q, want the first run's 201 replayed",
			answer.status, answer.body, answer.header.Get(contracts.IdempotencyReplayedHeader))
	}
	if runs, writes := rig.Runs.Load(), rig.Writes(t); runs != 1 || len(writes) != 1 {
		t.Fatalf("the handler ran %d times and wrote %v, want once and one row", runs, writes)
	}
}

func TestARunningHandlerRenewsItsKeyPastTheLease(t *testing.T) {
	t.Parallel()
	release, releaseOnce := apitest.HeldUntilReleased(t)
	running := make(chan struct{})
	fake := clocktest.New(apitest.FakeClockEpoch)
	rig := testserver.NewKeyedRigWith(t, testserver.TestServerOptions{Clock: fake}, apitest.KeyedRigPattern, func(run int32, w http.ResponseWriter, r *http.Request) {
		if run == 1 {
			close(running)
			<-release
		}
		testserver.AnswerRun(run, w, r)
	})
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- rig.Send(t, "a", nil, "alice", "long-run") }()
	testwait.Receive(t, "the first run to start", running)
	lapseRequestKeyLease(t, rig, "long-run")
	renewal := apitest.FakeClockEpoch.Add(api.KeyedLeaseRenewalForTest)
	fake.AwaitArmedAt(t, "the first lease renewal", renewal)
	ctx := testwait.Context(t)
	var since time.Time
	if err := rig.Database.Pool.QueryRow(ctx, `select clock_timestamp()`).Scan(&since); err != nil {
		t.Fatalf("read the database clock before renewal: %v", err)
	}
	fake.Set(renewal)
	testwait.Until(t, "a lease stamped by the renewal after the old lease lapsed", func() (*time.Time, bool) {
		leased := requestKeyLeasedAt(t, ctx, rig, "long-run")
		return leased, leased != nil && !leased.Before(since)
	})
	repeat := rig.Send(t, "a", nil, "alice", "long-run")
	if code, _ := testserver.RefusalOf(t, repeat); repeat.Code != http.StatusConflict || code != contracts.IdempotencyKeyInFlight {
		t.Fatalf("a repeat past the lease while the first run renews it: status=%d body=%s, want 409 %s",
			repeat.Code, repeat.Body.String(), contracts.IdempotencyKeyInFlight)
	}
	releaseOnce()
	first := apitest.AwaitResponse(t, answered)
	if after := rig.Send(t, "a", nil, "alice", "long-run"); !apitest.Replayed(after) || after.Body.String() != first.Body.String() {
		t.Fatalf("the repeat once the first run answered: replayed=%v body=%s, want %s", apitest.Replayed(after), after.Body.String(), first.Body.String())
	}
	if runs := rig.Runs.Load(); runs != 1 {
		t.Fatalf("the handler ran %d times, want once", runs)
	}

	dead := httptest.NewRequest(http.MethodPost, "/test/a/writes", nil)
	dead.Header.Set("Content-Type", "application/json")
	dead.SetPathValue("thing", "a")
	testserver.HoldRequestKey(t, rig.Database, apitest.HeldKey{Login: "alice", Key: "dead-run", Request: dead, Pattern: apitest.KeyedRigPattern})
	if inside := rig.Send(t, "a", nil, "alice", "dead-run"); inside.Code != http.StatusConflict {
		t.Fatalf("a repeat inside a dead holder's lease: status=%d body=%s, want 409", inside.Code, inside.Body.String())
	}
	lapseRequestKeyLease(t, rig, "dead-run")
	if takeover := rig.Send(t, "a", nil, "alice", "dead-run"); takeover.Code != http.StatusCreated || apitest.Replayed(takeover) {
		t.Fatalf("a repeat once the dead holder's lease lapsed: status=%d body=%s, want the request run", takeover.Code, takeover.Body.String())
	}
}

func lapseRequestKeyLease(t *testing.T, rig *testserver.KeyedRig, key string) {
	t.Helper()
	setRequestKeyLeaseAge(t, rig, key, contracts.IdempotencyLease+time.Second)
}

func setRequestKeyLeaseAge(t *testing.T, rig *testserver.KeyedRig, key string, age time.Duration) {
	t.Helper()
	if age < 0 {
		t.Fatalf("set the age of the lease for %s: %v would stage it ahead of the database's now()", key, age)
	}
	tag, err := rig.Database.Pool.Exec(testwait.Context(t), `
		update request_keys set leased_at = now() - make_interval(secs => $2)
		where login = 'alice' and idempotency_key = $1 and leased_at is not null`, key, age.Seconds())
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("set the age of the lease for %s: %v (%d rows)", key, err, tag.RowsAffected())
	}
}

func requestKeyLeasedAt(t *testing.T, ctx context.Context, rig *testserver.KeyedRig, key string) *time.Time {
	t.Helper()
	var leased *time.Time
	if err := rig.Database.Pool.QueryRow(ctx, `
		select leased_at from request_keys where login = 'alice' and idempotency_key = $1
	`, key).Scan(&leased); err != nil {
		t.Fatalf("read the lease of the key %s: %v", key, err)
	}
	return leased
}

func TestAKeyedHandlerRunsUnderTheServersOwnBound(t *testing.T) {
	t.Parallel()
	running := make(chan context.Context, 1)
	proceed, release := apitest.HeldUntilReleased(t)
	fake := clocktest.New(apitest.FakeClockEpoch)
	rig := testserver.NewKeyedRigWith(t, testserver.TestServerOptions{Clock: fake}, apitest.KeyedRigPattern, func(run int32, w http.ResponseWriter, r *http.Request) {
		running <- r.Context()
		<-proceed
		testserver.AnswerRun(run, w, r)
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	request := httptest.NewRequestWithContext(ctx, http.MethodPost, "/test/a/writes", bytes.NewReader([]byte("{}")))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Dispatch-User", "alice")
	request.Header.Set(contracts.IdempotencyKeyHeader, "bounded")
	response := httptest.NewRecorder()
	served := make(chan struct{})
	go func() {
		defer close(served)
		rig.Handler.ServeHTTP(response, request)
	}()
	run := testwait.Receive(t, "the keyed handler's run context", running)
	bound := apitest.FakeClockEpoch.Add(contracts.IdempotencyRunLimit)
	fake.AwaitArmedAt(t, "the handler's own run bound", bound)
	cancel()
	fake.Set(bound.Add(-time.Nanosecond))
	if err := run.Err(); err != nil {
		t.Fatalf("run context after client cancellation and before the run bound: %v", err)
	}
	fake.Set(bound)
	if err := run.Err(); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("run context at the run bound: %v, want deadline exceeded", err)
	}
	release()
	testwait.Receive(t, "the handler to answer after client cancellation", served)
	if response.Code != http.StatusCreated {
		t.Fatalf("run whose client went away: status=%d body=%s, want the handler's 201",
			response.Code, response.Body.String())
	}
}

func TestTheBackgroundWaitWaitsForARunningKeyedHandler(t *testing.T) {
	t.Parallel()
	release, releaseOnce := apitest.HeldUntilReleased(t)
	running := make(chan struct{})
	rig := testserver.NewKeyedRig(t, func(run int32, w http.ResponseWriter, r *http.Request) {
		close(running)
		<-release
		testserver.AnswerRun(run, w, r)
	})
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- rig.Send(t, "a", nil, "alice", "draining") }()
	testwait.Receive(t, "the keyed handler to start", running)
	if !testserver.DetachedWorkRuns(rig.Server) {
		t.Fatal("the server's background work counts nothing while the keyed handler is held; want the handler counted")
	}
	waited := apitest.WaitParkedIn(t, "the wait on the server's background work", api.ServerDetachedForTest(rig.Server).Wait,
		"duty.(*Work).Wait", "the keyed handler was still held")
	releaseOnce()
	apitest.AwaitResponse(t, answered)
	testwait.Receive(t, "the background wait to return once the handler answered", waited)
}

// If this test fails because it is brittle, delete it.
// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // it sets the environment variable TMPDIR of the whole process (t.Setenv in unspooled).
func TestAnInFlightRepeatIsJudgedWithoutSpoolingItsBody(t *testing.T) {
	const pattern = "/api/v1/issues/{key}/artifacts"
	rig := testserver.NewKeyedRigAt(t, pattern, testserver.AnswerRun)
	body := `{"name":"big.bin","content":"` + strings.Repeat("a", 2<<20) + `"}`
	first := httptest.NewRequest(http.MethodPost, "/api/v1/issues/UP-1/artifacts", strings.NewReader(body))
	first.Header.Set("Content-Type", "application/json")
	first.SetPathValue("key", "UP-1")
	testserver.HoldRequestKey(t, rig.Database, apitest.HeldKey{Login: "alice", Key: "slow-upload", Request: first, Pattern: pattern})

	sent := &apitest.CountingBody{Reader: strings.NewReader(body)}
	repeat := httptest.NewRequest(http.MethodPost, "/api/v1/issues/UP-1/artifacts", sent)
	repeat.Header.Set("Content-Type", "application/json")
	repeat.Header.Set("X-Dispatch-User", "alice")
	repeat.Header.Set(contracts.IdempotencyKeyHeader, "slow-upload")
	response := httptest.NewRecorder()
	apitest.Unspooled(t, func() { rig.Handler.ServeHTTP(response, repeat) })
	if code, _ := testserver.RefusalOf(t, response); response.Code != http.StatusConflict || code != contracts.IdempotencyKeyInFlight ||
		response.Header().Get("Retry-After") != "1" || response.Header().Get(contracts.IdempotencyKeyHeader) != "slow-upload" {
		t.Fatalf("a repeat while the first upload runs: status=%d headers=%v body=%s, want 409 %s naming its key, unspooled",
			response.Code, response.Header(), response.Body.String(), contracts.IdempotencyKeyInFlight)
	}
	if read := sent.ReadField.Load(); read != int64(len(body)) {
		t.Fatalf("the repeat was judged with %d of its %d bytes read, want all of them", read, len(body))
	}
	if runs := rig.Runs.Load(); runs != 0 {
		t.Fatalf("the handler ran %d times, want none", runs)
	}
}

func TestAKeyedClaimFinishesWhenItsClientGivesUpDuringIt(t *testing.T) {
	t.Parallel()
	rig := testserver.NewKeyedRig(t, testserver.AnswerRun)
	ctx := context.Background()
	hold, err := rig.Database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, func() { _ = hold.Rollback(ctx) })
	if _, err := hold.Exec(ctx, `
		insert into request_keys (login, idempotency_key, request_digest, method, path)
		values ('alice', 'cut-claim', 'held', 'POST', '/test/a/writes')
	`); err != nil {
		t.Fatalf("hold the key: %v", err)
	}
	client, giveUp := context.WithCancel(ctx)
	defer giveUp()
	request := httptest.NewRequestWithContext(client, http.MethodPost, "/test/a/writes", strings.NewReader("{}"))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Dispatch-User", "alice")
	request.Header.Set(contracts.IdempotencyKeyHeader, "cut-claim")
	response := httptest.NewRecorder()
	served := make(chan struct{})
	go func() {
		defer close(served)
		rig.Handler.ServeHTTP(response, request)
	}()
	apitest.WaitForDatabaseLocks(t, hold, 1)
	giveUp()
	testwait.Span(t, 300*time.Millisecond, "pgx delivers a context cancellation by setting the statement's connection deadline asynchronously. "+
		"No state exposes that deadline, no later test action is ordered after it, and synctest cannot reach the PostgreSQL socket.")
	if err := hold.Rollback(ctx); err != nil {
		t.Fatalf("release the hold: %v", err)
	}
	testwait.Receive(t, "the request to finish once the hold on its key was released", served)
	if response.Code != http.StatusCreated || rig.Runs.Load() != 1 {
		t.Fatalf("a request whose client gave up mid-claim: status=%d body=%s, ran %d times; want it claimed, run once and answered",
			response.Code, response.Body.String(), rig.Runs.Load())
	}
	var status *int
	if err := rig.Database.Pool.QueryRow(ctx,
		`select status from request_keys where login = 'alice' and idempotency_key = 'cut-claim'`).Scan(&status); err != nil {
		t.Fatalf("read the key: %v", err)
	}
	if status == nil || *status != http.StatusCreated {
		t.Fatalf("the key holds status %v, want the run's 201 kept for its repeats", status)
	}
}

type renewalStopClock struct {
	*clocktest.Fake
	stopped func()
}

func (c renewalStopClock) NewTimer(d time.Duration) clock.Timer {
	timer := c.Fake.NewTimer(d)
	if d == api.KeyedLeaseRenewalForTest {
		return renewalStopTimer{Timer: timer, stopped: c.stopped}
	}
	return timer
}

type renewalStopTimer struct {
	clock.Timer
	stopped func()
}

func (t renewalStopTimer) Stop() bool {
	wasArmed := t.Timer.Stop()
	t.stopped()
	return wasArmed
}

func TestARunPastItsLimitStopsRenewingItsLease(t *testing.T) {
	t.Parallel()
	release, releaseOnce := apitest.HeldUntilReleased(t)
	runContext := make(chan context.Context, 1)
	fake := clocktest.New(apitest.FakeClockEpoch)
	stopped := make(chan struct{})
	options := testserver.TestServerOptions{Clock: renewalStopClock{Fake: fake, stopped: sync.OnceFunc(func() { close(stopped) })}}
	rig := testserver.NewKeyedRigWith(t, options, apitest.KeyedRigPattern, func(run int32, w http.ResponseWriter, r *http.Request) {
		if run == 1 {
			runContext <- r.Context()
			<-release
		}
		testserver.AnswerRun(run, w, r)
	})
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- rig.Send(t, "a", nil, "alice", "overrun") }()
	run := testwait.Receive(t, "the first handler's run context", runContext)
	bound := apitest.FakeClockEpoch.Add(contracts.IdempotencyRunLimit)
	fake.AwaitArmedAt(t, "the handler's run bound", bound)
	for tick := apitest.FakeClockEpoch.Add(api.KeyedLeaseRenewalForTest); !tick.After(bound); tick = tick.Add(api.KeyedLeaseRenewalForTest) {
		if tick.Equal(bound) {
			fake.AwaitArmedCountAt(t, "the run bound and the renewal due with it", tick, 2)
		} else {
			fake.AwaitArmedAt(t, "the next renewal after the preceding statement finished", tick)
		}
		fake.Set(tick)
	}
	fake.Set(bound)
	if err := run.Err(); err != context.DeadlineExceeded {
		t.Fatalf("run context at its bound: %v, want deadline exceeded", err)
	}
	testwait.Receive(t, "the renewal ticker to stop while the original handler remains held", stopped)
	if armed := fake.Armed(); len(armed) != 0 {
		t.Fatalf("after the run bound and ticker stop, timers remain armed: %v", armed)
	}
	lapseRequestKeyLease(t, rig, "overrun")
	takeover := rig.Send(t, "a", nil, "alice", "overrun")
	if takeover.Code != http.StatusCreated || apitest.Replayed(takeover) || !strings.Contains(takeover.Body.String(), `"run":2`) {
		t.Fatalf("a repeat a lease past the run's limit: status=%d body=%s, want the key taken over and run again",
			takeover.Code, takeover.Body.String())
	}
	releaseOnce()
	apitest.AwaitResponse(t, answered)
}

func TestAKeyedCloseWhoseSettlementIsHeldOnTheIssuesOwnerLockEndsAtItsRunsBound(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(apitest.FakeClockEpoch)
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Clock: fake, Settle: apitest.PastTheRun})
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Closed while its owner lock is held", "Context\n")
	apitest.SettleDocumentNow(t, deps.Docs.(*docs.Service), database, issue.PrimaryArtifactID)
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx,
		`insert into doc_settlements_pending (artifact_id) values ($1)`, issue.PrimaryArtifactID); err != nil {
		t.Fatalf("mark the spec owed a settlement: %v", err)
	}
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the holder's transaction: %v", err)
	}
	defer func() { _ = holder.Rollback(ctx) }()
	if err := store.LockOwner(ctx, holder, store.IssueOwner(issue.Key)); err != nil {
		t.Fatalf("hold the issue's owner lock: %v", err)
	}

	closing := map[string]any{"status": "done"}
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		answered <- apitest.KeyedRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, closing, "alice", "close-held")
	}()
	apitest.WaitForDatabaseLocks(t, holder, 1)
	bound := apitest.FakeClockEpoch.Add(contracts.IdempotencyRunLimit)
	fake.AwaitArmedAt(t, "the close's run bound", bound)
	fake.Set(bound)
	if response := testwait.Receive(t, "the close held on the issue's owner lock to end at its run's bound", answered); response.Code < http.StatusInternalServerError {
		t.Fatalf("a close held past its run's bound: status=%d body=%s, want a 5xx that releases its key",
			response.Code, response.Body.String())
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatalf("release the issue's owner lock: %v", err)
	}
	var open bool
	if err := database.Pool.QueryRow(ctx,
		`select closed_at is null from issues where key = $1`, issue.Key).Scan(&open); err != nil {
		t.Fatalf("read the issue: %v", err)
	}
	if !open {
		t.Fatal("the close that ended at its bound closed the issue")
	}
	repeat := apitest.KeyedRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, closing, "alice", "close-held")
	if repeat.Code != http.StatusOK || apitest.Replayed(repeat) {
		t.Fatalf("the repeat once the owner lock is free: status=%d body=%s, want the key released and the close run",
			repeat.Code, repeat.Body.String())
	}
}

type closeCommitHold struct {
	docs.API
	joins     atomic.Int32
	committed chan struct{}
	release   chan struct{}
}

func (h *closeCommitHold) Join(ctx context.Context, tx pgx.Tx) (context.Context, *docs.Ledger) {
	if h.joins.Add(1) == 2 {
		close(h.committed)
		<-h.release
	}
	return h.API.Join(ctx, tx)
}

func TestAKeyedCloseWhoseSweepIsHeldOnTheIssuesOwnerLockEndsAtItsRunsBound(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(apitest.FakeClockEpoch)
	handler, database, deps, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Clock: fake, Settle: apitest.PastTheRun})
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Swept while its row is held", "Context\n")
	apitest.SettleDocumentNow(t, deps.Docs.(*docs.Service), database, issue.PrimaryArtifactID)
	ctx := context.Background()
	hold := &closeCommitHold{API: deps.Docs, committed: make(chan struct{}), release: make(chan struct{})}
	api.ServerDepsForTest(served).Docs = hold
	releaseHold := sync.OnceFunc(func() { close(hold.release) })
	testcleanup.Add(t, releaseHold)

	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		answered <- apitest.KeyedRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]any{"status": "done"}, "alice", "close-swept")
	}()
	testwait.Receive(t, "the close to commit", hold.committed)
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		releaseHold()
		t.Fatalf("begin the holder's transaction: %v", err)
	}
	defer func() { _ = holder.Rollback(ctx) }()
	if err := store.LockOwner(ctx, holder, store.IssueOwner(issue.Key)); err != nil {
		releaseHold()
		t.Fatalf("hold the issue's owner lock: %v", err)
	}
	releaseHold()
	apitest.WaitForDatabaseLocks(t, holder, 1)
	bound := apitest.FakeClockEpoch.Add(contracts.IdempotencyRunLimit)
	fake.AwaitArmedAt(t, "the close's run bound", bound)
	fake.Set(bound)
	if response := testwait.Receive(t, "the close whose sweep is held on the issue's owner lock to answer at its run's bound", answered); response.Code != http.StatusOK {
		t.Fatalf("a close whose sweep ended at its run's bound: status=%d body=%s, want the committed close's 200",
			response.Code, response.Body.String())
	}
	var closed bool
	if err := database.Pool.QueryRow(ctx,
		`select closed_at is not null from issues where key = $1`, issue.Key).Scan(&closed); err != nil {
		t.Fatalf("read the issue: %v", err)
	}
	if !closed {
		t.Fatal("the close whose sweep ended at its bound left the issue open")
	}
}
