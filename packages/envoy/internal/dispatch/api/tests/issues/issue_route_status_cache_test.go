//go:build testhooks

package issues_test

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func sreReach(roster core.RouteRosterForTest) string {
	route := "role:sre"
	reach := core.RouteRosterReachForTest(roster, &route)
	return apitest.ReachText(reach.RouteStatus, reach.RouteHolder)
}

func readRoster(t *testing.T, served *api.ServerForTest, ctx context.Context) core.RouteRosterForTest {
	t.Helper()
	roster, err := api.ServerReadRouteRosterForTest(served, ctx)
	if err != nil {
		t.Errorf("read the route roster: %v", err)
	}
	return roster
}

type rosterRead struct {
	roster core.RouteRosterForTest
	err    error
}

func startRosterRead(served *api.ServerForTest) <-chan rosterRead {
	answer := make(chan rosterRead, 1)
	go func() {
		roster, err := api.ServerReadRouteRosterForTest(served, context.Background())
		answer <- rosterRead{roster: roster, err: err}
	}()
	return answer
}

func receiveRoster(t *testing.T, what string, answer <-chan rosterRead) core.RouteRosterForTest {
	t.Helper()
	read := testwait.Receive(t, what, answer)
	if read.err != nil {
		t.Errorf("read the route roster: %v", read.err)
	}
	return read.roster
}

var rosterTestStart = time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)

func heldRosterServer(t *testing.T) (served *api.ServerForTest, calls *atomic.Int32, release func()) {
	t.Helper()
	return heldRosterServerOn(t, testserver.TestServerOptions{Clock: clocktest.Held()})
}

func heldRosterServerOn(t *testing.T, options testserver.TestServerOptions) (served *api.ServerForTest, calls *atomic.Int32, release func()) {
	t.Helper()
	options.EnvoyURL, calls, release = apitest.HeldRosterListener(t)
	_, _, _, served = testserver.NewRegisteredTestServer(t, options)
	(*core.RosterCacheTtlForTest(api.ServerRostersForTest(served))) = apitest.PastTheRun
	return served, calls, release
}

func awaitRosterWaits(t *testing.T, served *api.ServerForTest, calls *atomic.Int32, want int32) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("%d reads to wait on the fetch in flight (the reads waiting)", want), func() (int32, bool) {
		if seen := calls.Load(); seen > 1 {
			t.Fatalf("the listener saw %d calls while it held the first, want 1: a read started a fetch of its own rather than wait on the one in flight", seen)
		}
		waiting := core.RosterCacheWaitingForTest(api.ServerRostersForTest(served)).Load()
		return waiting, waiting == want
	})
}

func storedRosterTimes(t *testing.T, served *api.ServerForTest) (sent, expires time.Time) {
	t.Helper()
	if err := api.ServerDepsForTest(served).Store.Pool.QueryRow(context.Background(), `select sent_at, expires_at from route_roster`).Scan(&sent, &expires); err != nil {
		t.Fatalf("read the stored listener answer: %v", err)
	}
	return sent, expires
}

func TestTwoIssueReadsWithinTheTTLMakeOneListenerCall(t *testing.T) {
	t.Parallel()
	roster := &apitest.FakeRoster{}
	roster.Set("ses-sre", "sre")
	handler, _, served := testserver.CachedRouteStatusServer(t, roster)
	(*core.RosterCacheTtlForTest(api.ServerRostersForTest(served))) = apitest.PastTheRun
	key := apitest.RoutedIssueKey(t, handler, "role:sre")
	before := roster.Lookups.Load()

	if got := apitest.DetailReach(t, handler, key); got != "live ses-sre" {
		t.Fatalf("first read: %s, want live ses-sre", got)
	}
	roster.End("ses-sre")
	if got := apitest.DetailReach(t, handler, key); got != "live ses-sre" {
		t.Fatalf("second read inside the TTL: %s, want the cached live ses-sre", got)
	}
	if calls := roster.Lookups.Load() - before; calls != 1 {
		t.Fatalf("two reads inside the TTL made %d listener calls, want 1", calls)
	}
}

func TestAnIssueReadAfterTheTTLAsksTheListenerAgain(t *testing.T) {
	t.Parallel()
	roster := &apitest.FakeRoster{}
	roster.Set("ses-sre", "sre")
	handler, _, served := testserver.CachedRouteStatusServer(t, roster)
	(*core.RosterCacheTtlForTest(api.ServerRostersForTest(served))) = apitest.PastTheRun
	key := apitest.RoutedIssueKey(t, handler, "role:sre")
	before := roster.Lookups.Load()

	if got := apitest.DetailReach(t, handler, key); got != "live ses-sre" {
		t.Fatalf("first read: %s, want live ses-sre", got)
	}
	if sent, expires := storedRosterTimes(t, served); expires.Sub(sent) != (*core.RosterCacheTtlForTest(api.ServerRostersForTest(served))) {
		t.Fatalf("the answer is stored for %s from its send, want the answered TTL %s, not the silence TTL %s",
			expires.Sub(sent), (*core.RosterCacheTtlForTest(api.ServerRostersForTest(served))), (*core.RosterCacheSilenceTTLForTest(api.ServerRostersForTest(served))))
	}
	var began time.Time
	var batch pgx.Batch
	batch.Queue(`select now() from pg_sleep(0.001)`).QueryRow(func(row pgx.Row) error { return row.Scan(&began) })
	read := api.ServerQueueRouteRosterForTest(served, &batch)
	if err := api.ServerDepsForTest(served).Store.Pool.SendBatchInOneTrip(t.Context(), &batch).Close(); err != nil {
		t.Fatalf("read the stored answer behind another statement of its batch: %v", err)
	}
	if !core.QueuedRouteRosterNowForTest(read).After(began) {
		t.Fatalf("the stored answer is judged at %s, when its batch began, not when its own statement ran", core.QueuedRouteRosterNowForTest(read))
	}
	roster.End("ses-sre")
	testserver.ExpireStoredRoster(t, served)
	if got := apitest.DetailReach(t, handler, key); got != "no_holder null" {
		t.Fatalf("read after the TTL: %s, want no_holder null", got)
	}
	if calls := roster.Lookups.Load() - before; calls != 2 {
		t.Fatalf("two reads a TTL apart made %d listener calls, want 2", calls)
	}
}

func TestAFailingListenerIsAskedOnceWithinTheSilenceWindow(t *testing.T) {
	t.Parallel()
	roster := &apitest.FakeRoster{}
	roster.Down.Store(true)
	handler, _, served := testserver.CachedRouteStatusServer(t, roster)
	(*core.RosterCacheTtlForTest(api.ServerRostersForTest(served))), (*core.RosterCacheSilenceTTLForTest(api.ServerRostersForTest(served))) = 0, apitest.PastTheRun
	key := apitest.RoutedIssueKey(t, handler, "role:sre")
	before := roster.Lookups.Load()

	for read := 1; read <= 2; read++ {
		if got := apitest.DetailReach(t, handler, key); got != "unknown null" {
			t.Fatalf("read %d with the listener down: %s, want unknown null", read, got)
		}
	}
	blind := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues?project=TEST&route_status=no_holder", nil, "alice")
	if blind.Code != http.StatusServiceUnavailable {
		t.Fatalf("route_status=no_holder with the listener down: status=%d body=%s, want 503", blind.Code, blind.Body.String())
	}
	if calls := roster.Lookups.Load() - before; calls != 1 {
		t.Fatalf("three reads with the listener down made %d listener calls, want 1", calls)
	}
}

func TestAListenerThatFailedIsAskedAgainOnceItsSilenceWindowPasses(t *testing.T) {
	t.Parallel()
	roster := &apitest.FakeRoster{}
	roster.Down.Store(true)
	handler, _, served := testserver.CachedRouteStatusServer(t, roster)
	(*core.RosterCacheTtlForTest(api.ServerRostersForTest(served))), (*core.RosterCacheSilenceTTLForTest(api.ServerRostersForTest(served))) = apitest.PastTheRun, time.Minute
	key := apitest.RoutedIssueKey(t, handler, "role:sre")
	before := roster.Lookups.Load()

	if got := apitest.DetailReach(t, handler, key); got != "unknown null" {
		t.Fatalf("read with the listener down: %s, want unknown null", got)
	}
	sent, expires := storedRosterTimes(t, served)
	if window := expires.Sub(sent); window < (*core.RosterCacheSilenceTTLForTest(api.ServerRostersForTest(served))) || window >= (*core.RosterCacheTtlForTest(api.ServerRostersForTest(served))) {
		t.Fatalf("the failure is stored for %s from its send, want its %s silence window from when it was known, shorter than the %s answered TTL",
			window, (*core.RosterCacheSilenceTTLForTest(api.ServerRostersForTest(served))), (*core.RosterCacheTtlForTest(api.ServerRostersForTest(served))))
	}
	roster.Down.Store(false)
	roster.Set("ses-sre", "sre")
	testserver.ExpireStoredRoster(t, served)
	if got := apitest.DetailReach(t, handler, key); got != "live ses-sre" {
		t.Fatalf("read after the silence window: %s, want live ses-sre", got)
	}
	if calls := roster.Lookups.Load() - before; calls != 2 {
		t.Fatalf("two reads a silence window apart made %d listener calls, want 2", calls)
	}
}

func TestAListenerThatDoesNotAnswerHoldsAReadOnlyForTheFetchBound(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(rosterTestStart)
	served, calls, _ := heldRosterServerOn(t, testserver.TestServerOptions{Clock: fake})
	(*core.RosterCacheSilenceTTLForTest(api.ServerRostersForTest(served))) = apitest.PastTheRun
	bound := rosterTestStart.Add(core.RouteRosterTimeoutForTest)

	answer := startRosterRead(served)
	fake.AwaitArmedAt(t, "the fetch's bound", bound)
	apitest.AwaitCalls(t, calls, 1)
	fake.Set(bound)
	roster := receiveRoster(t, "the first read's answer once its fetch's bound ran out", answer)
	if core.RouteRosterAnsweredForTest(&roster) {
		t.Fatal("a read answered a roster though the listener never answered")
	}
	if core.RouteRosterErrForTest(&roster) == nil || !strings.Contains(core.RouteRosterErrForTest(&roster).Error(), context.DeadlineExceeded.Error()) || strings.Contains(core.RouteRosterErrForTest(&roster).Error(), envoy.ErrCallWindow.Error()) {
		t.Fatalf("the first read's fetch ended with %v, want its own %s bound's %v, not the listener client's window (%v)", core.RouteRosterErrForTest(&roster), core.RouteRosterTimeoutForTest, context.DeadlineExceeded, envoy.ErrCallWindow)
	}
	sent, _ := storedRosterTimes(t, served)
	second := receiveRoster(t, "a read inside the silence window to answer from the stored silence", startRosterRead(served))
	if core.RouteRosterAnsweredForTest(&second) {
		t.Fatal("a read inside the silence window answered a roster")
	}
	if again, _ := storedRosterTimes(t, served); !again.Equal(sent) {
		t.Fatalf("a read inside the silence window asked the listener again: the stored answer was sent at %s, after the first read's silence sent at %s", again, sent)
	}
}

func TestAnAnswersTTLCountsFromWhenItsCallWasSent(t *testing.T) {
	t.Parallel()
	served, calls, release := heldRosterServer(t)
	answer := startRosterRead(served)
	apitest.AwaitCalls(t, calls, 1)
	held := testserver.DatabaseNow(t, api.ServerDepsForTest(served).Store.Pool)
	release()
	if !core.RouteRosterAnsweredOfForTest(receiveRoster(t, "the first read's answer once the listener was released", answer)) {
		t.Fatal("the first read did not answer")
	}
	sent, expires := storedRosterTimes(t, served)
	if !held.After(sent) {
		t.Fatalf("the database's clock read while the listener held the call (%s) is not past the call's send (%s), so a TTL counted from the answer could not be told from one counted from the send", held, sent)
	}
	if expires.Sub(sent) != (*core.RosterCacheTtlForTest(api.ServerRostersForTest(served))) {
		t.Fatalf("the answer expires %s after its call was sent (at %s), want the %s TTL: the TTL must count from when the call was sent", expires.Sub(sent), sent, (*core.RosterCacheTtlForTest(api.ServerRostersForTest(served))))
	}
	testserver.ExpireStoredRoster(t, served)
	_ = readRoster(t, served, context.Background())
	if got := calls.Load(); got != 2 {
		t.Fatalf("a read once the answer's TTL had run out made %d listener calls in all, want 2", got)
	}
}

type heldSnapshot struct {
	armed atomic.Bool
	act   func()
}

func (*heldSnapshot) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	return ctx
}

func (*heldSnapshot) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (*heldSnapshot) TraceBatchStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	return ctx
}

var heldInboxStatement = testserver.AskStatementFor(asks.Reader{Snoozes: "alice"}, asks.Waiting(nil, "", nil, false))

func (h *heldSnapshot) TraceBatchQuery(_ context.Context, _ *pgx.Conn, data pgx.TraceBatchQueryData) {
	if (data.SQL == heldInboxStatement || data.SQL == asks.SnapshotTime) && h.armed.CompareAndSwap(true, false) {
		h.act()
	}
}

func (*heldSnapshot) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

func TestAnAskListAnswersNoKeptRouteThatExpiredWhileItHeldItsSnapshot(t *testing.T) {
	t.Parallel()
	for _, kept := range []struct {
		name      string
		expires   bool
		wantRoute string
		wantCalls int32
	}{
		{"the kept answer still holds", false, model.RouteLive, 1},
		{"the kept answer has expired", true, model.RouteNoHolder, 2},
	} {
		for index, list := range []string{"the Inbox", "the ask list"} {
			t.Run(kept.name+"/"+list, func(t *testing.T) {
				t.Parallel()
				roster, snapshot := &apitest.FakeRoster{}, &heldSnapshot{}
				roster.Set("s1")
				handler, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{EnvoyURL: testserver.RosterListenerURL(t, roster), Clock: clocktest.Held(), Tracer: snapshot})
				(*core.RosterCacheTtlForTest(api.ServerRostersForTest(served))) = apitest.PastTheRun
				testserver.OpenAskAs(t, handler, apitest.RoutedIssueKey(t, handler, "session:s1"), "s1", "Routed question?")
				apitest.RoundTripSeedRead[json.RawMessage](t, handler, "/api/v1/agents")
				testserver.ExpireStoredRoster(t, served)
				before := roster.Lookups.Load()
				snapshot.act = func() {
					apitest.RoundTripSeedRead[json.RawMessage](t, handler, "/api/v1/agents")
					roster.End("s1")
					if kept.expires {
						testserver.ExpireStoredRoster(t, served)
					}
				}
				snapshot.armed.Store(true)
				read := apitest.DispatchRequest(t, handler, http.MethodGet, apitest.RoutedListTargets[index], nil, "alice")
				apitest.RequireRoundTripSeedResponse(t, read, http.StatusOK, "read "+list)
				if snapshot.armed.Load() {
					t.Fatalf("%s never read its rows in a batch, so nothing was refreshed behind its snapshot", list)
				}
				calls := roster.Lookups.Load() - before
				if want := `"route_status":"` + kept.wantRoute + `"`; !strings.Contains(read.Body.String(), want) || calls != kept.wantCalls {
					t.Errorf("%s made %d listener calls and answered %s, want %d and %s", list, calls, read.Body.String(), kept.wantCalls, want)
				}
			})
		}
	}
}

func TestAFailuresWindowCountsFromWhenTheFailureIsKnown(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(rosterTestStart)
	served, calls, _ := heldRosterServerOn(t, testserver.TestServerOptions{Clock: fake})
	(*core.RosterCacheSilenceTTLForTest(api.ServerRostersForTest(served))) = apitest.PastTheRun
	bound := rosterTestStart.Add(core.RouteRosterTimeoutForTest)

	answer := startRosterRead(served)
	fake.AwaitArmedAt(t, "the fetch's bound", bound)
	apitest.AwaitCalls(t, calls, 1)
	held := testserver.DatabaseNow(t, api.ServerDepsForTest(served).Store.Pool)
	fake.Set(bound)
	if core.RouteRosterAnsweredOfForTest(receiveRoster(t, "the first read's answer once its fetch's bound ran out", answer)) {
		t.Fatal("a listener that hangs answered")
	}
	sent, expires := storedRosterTimes(t, served)
	if !held.After(sent) {
		t.Fatalf("the database's clock read while the listener held the call (%s) is not past the call's send (%s), so a window counted from the failure could not be told from one counted from the send", held, sent)
	}
	if want := held.Add((*core.RosterCacheSilenceTTLForTest(api.ServerRostersForTest(served)))); expires.Before(want) {
		t.Fatalf("the silence expires at %s, %s after its call was sent, want at least the %s window past %s, the database's clock while the listener still held the call: the window must count from when the call timed out",
			expires, expires.Sub(sent), (*core.RosterCacheSilenceTTLForTest(api.ServerRostersForTest(served))), held)
	}
	second := receiveRoster(t, "a read inside the silence window to answer from the stored silence", startRosterRead(served))
	if core.RouteRosterAnsweredForTest(&second) {
		t.Fatal("a read inside the silence window answered a roster")
	}
	if got := calls.Load(); got > 1 {
		t.Fatalf("two reads, the second inside the silence window, made %d listener calls in all, want at most the first read's 1", got)
	}
	if again, _ := storedRosterTimes(t, served); !again.Equal(sent) {
		t.Fatalf("a read inside the silence window asked the listener again: the stored answer was sent at %s, after the first read's silence sent at %s", again, sent)
	}
}

func TestAShutdownEndsAFetchInFlight(t *testing.T) {
	t.Parallel()
	lifetime, shutdown := context.WithCancel(t.Context())
	defer shutdown()
	served, calls, _ := heldRosterServerOn(t, testserver.TestServerOptions{Clock: clocktest.Held(), Lifetime: lifetime})
	answer := startRosterRead(served)
	apitest.AwaitCalls(t, calls, 1)
	shutdown()
	roster := receiveRoster(t, "the answer of a read waiting on a listener that hangs, once the shutdown began", answer)
	if core.RouteRosterAnsweredForTest(&roster) {
		t.Fatal("a read answered a roster after the shutdown")
	}
	if core.RouteRosterErrForTest(&roster) == nil || !strings.Contains(core.RouteRosterErrForTest(&roster).Error(), context.Canceled.Error()) {
		t.Fatalf("the read's fetch ended with %v, want the shutdown's %v: a fetch the shutdown did not end ran out of a bound instead", core.RouteRosterErrForTest(&roster), context.Canceled)
	}
}

func TestConcurrentReadsOnAColdCacheMakeOneListenerCall(t *testing.T) {
	t.Parallel()
	served, calls, release := heldRosterServer(t)
	const readers = 16
	answers := make([]<-chan rosterRead, readers)
	for index := range answers {
		answers[index] = startRosterRead(served)
	}
	apitest.AwaitCalls(t, calls, 1)
	awaitRosterWaits(t, served, calls, readers)
	release()
	what := fmt.Sprintf("the %d reads to answer once the listener answered its one call", readers)
	results := make([]core.RouteRosterForTest, readers)
	for index, answer := range answers {
		results[index] = receiveRoster(t, what, answer)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("%d concurrent reads on a cold cache made %d listener calls, want 1", readers, got)
	}
	for index, roster := range results {
		if got := sreReach(roster); got != "live ses-sre" {
			t.Fatalf("reader %d read %s, want the shared answer live ses-sre", index, got)
		}
	}
}

func TestAReadWhoseRequestEndsWhileItWaitsReturnsPromptly(t *testing.T) {
	t.Parallel()
	served, calls, release := heldRosterServer(t)
	read := func(ctx context.Context) <-chan core.RouteRosterForTest {
		answer := make(chan core.RouteRosterForTest, 1)
		go func() {
			roster, _ := api.ServerReadRouteRosterForTest(served, ctx)
			answer <- roster
		}()
		return answer
	}
	leaderCtx, cancelLeader := context.WithCancel(context.Background())
	leader := read(leaderCtx)
	apitest.AwaitCalls(t, calls, 1)
	joinerCtx, cancelJoiner := context.WithCancel(context.Background())
	joiner := read(joinerCtx)
	patient := read(context.Background())
	awaitRosterWaits(t, served, calls, 3)

	cancelLeader()
	cancelJoiner()
	for name, answer := range map[string]<-chan core.RouteRosterForTest{"the read that started the fetch": leader, "a read that joined it": joiner} {
		if roster := testwait.Receive(t, "the answer of "+name+" once its request ended", answer); core.RouteRosterAnsweredForTest(&roster) {
			t.Fatalf("%s answered a roster though the listener has not answered yet", name)
		}
	}
	core.RosterCacheMuForTest(api.ServerRostersForTest(served)).Lock()
	inFlight := core.RosterCacheFetchForTest(api.ServerRostersForTest(served)) != nil
	core.RosterCacheMuForTest(api.ServerRostersForTest(served)).Unlock()
	if !inFlight {
		t.Fatal("the reads whose requests ended returned only once the shared fetch had ended, not when their requests did")
	}
	select {
	case <-patient:
		t.Fatal("a read whose request is still open returned before the listener answered")
	default:
	}

	release()
	if got := sreReach(testwait.Receive(t, "the answer of the read that waited, once the listener answered", patient)); got != "live ses-sre" {
		t.Fatalf("the read that waited read %s, want live ses-sre", got)
	}
	if got := sreReach(readRoster(t, served, context.Background())); got != "live ses-sre" {
		t.Fatalf("the cached answer reads %s, want live ses-sre: the fetch whose starter left must still fill the cache", got)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("four reads made %d listener calls, want 1", got)
	}
}

const (
	aheadTTL       = 8 * apitest.PastTheRun
	aheadFetch     = apitest.PastTheRun
	withinTheLead  = apitest.PastTheRun
	outsideTheLead = 3 * apitest.PastTheRun
)

func seedStoredAnswer(t *testing.T, served *api.ServerForTest, left time.Duration) {
	t.Helper()
	storeAnswer(t, served, core.BuildRouteRosterForTest([]envoy.Session{{SessionID: "ses-old", Title: "worker", Roles: []string{"sre"}, State: envoy.StateLive}}), left)
}

func storeAnswer(t *testing.T, served *api.ServerForTest, answer core.RouteRosterForTest, left time.Duration) {
	t.Helper()
	sent := testserver.DatabaseNow(t, api.ServerDepsForTest(served).Store.Pool)
	if stored := core.ServerStoreRouteRosterForTest(served.Server, context.Background(), sent, answer); core.RouteRosterAnsweredForTest(&stored) != core.RouteRosterAnsweredForTest(&answer) || !stored.Sent.Equal(sent) {
		t.Fatalf("store the seeded answer: the store answered a roster sent at %s (answered %t), want the answer sent at %s (answered %t)",
			stored.Sent, core.RouteRosterAnsweredForTest(&stored), sent, core.RouteRosterAnsweredForTest(&answer))
	}
	storedRosterExpiresIn(t, served, left)
}

func storedRosterExpiresIn(t *testing.T, served *api.ServerForTest, left time.Duration) {
	t.Helper()
	tag, err := api.ServerDepsForTest(served).Store.Pool.Exec(context.Background(), `update route_roster set expires_at = now() + make_interval(secs => $1::float8)`, left.Seconds())
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("move the stored listener answer's expiry %s past the database's clock: %d rows (%v), want the one stored row", left, tag.RowsAffected(), err)
	}
}

func storedRosterAnswer(t *testing.T, served *api.ServerForTest) (answered bool, sent time.Time) {
	t.Helper()
	if err := api.ServerDepsForTest(served).Store.Pool.QueryRow(context.Background(), `select answered, sent_at from route_roster`).Scan(&answered, &sent); err != nil {
		t.Fatalf("read the stored listener answer: %v", err)
	}
	return answered, sent
}

func setLastFetch(served *api.ServerForTest, took time.Duration) {
	core.RosterCacheMuForTest(api.ServerRostersForTest(served)).Lock()
	defer core.RosterCacheMuForTest(api.ServerRostersForTest(served)).Unlock()
	(*core.RosterCacheTookForTest(api.ServerRostersForTest(served))) = took
}

func rosterFetchInFlight(served *api.ServerForTest) *core.RosterFetchForTest {
	core.RosterCacheMuForTest(api.ServerRostersForTest(served)).Lock()
	defer core.RosterCacheMuForTest(api.ServerRostersForTest(served)).Unlock()
	return core.RosterCacheFetchForTest(api.ServerRostersForTest(served))
}

func TestAReadOfAnAnswerDueToExpireWithinTheLeadAnswersItAtOnceAndFetchesTheNext(t *testing.T) {
	t.Parallel()
	served, calls, release := heldRosterServer(t)
	(*core.RosterCacheTtlForTest(api.ServerRostersForTest(served))) = aheadTTL
	seedStoredAnswer(t, served, withinTheLead)
	setLastFetch(served, aheadFetch)

	before := testserver.DatabaseNow(t, api.ServerDepsForTest(served).Store.Pool)
	var first core.RouteRosterForTest
	testwait.Returns(t, "a read of an answer due to expire within the lead to answer while the listener holds the fetch it started", func() {
		first = readRoster(t, served, context.Background())
	})
	after := testserver.DatabaseNow(t, api.ServerDepsForTest(served).Store.Pool)
	if got := sreReach(first); got != "live ses-old" {
		t.Fatalf("the read within the lead read %s, want the stored answer's live ses-old", got)
	}
	apitest.AwaitCalls(t, calls, 1)
	fetch := rosterFetchInFlight(served)
	if fetch == nil {
		t.Fatal("no fetch is in flight while the listener holds a call, want the one the read within the lead started")
	}
	release()
	testwait.Receive(t, "the fetch the read within the lead started to end once the listener answered", core.RosterFetchDoneForTest(fetch))
	if sent, _ := storedRosterTimes(t, served); sent.Before(before) || sent.After(after) {
		t.Fatalf("the next answer was sent at %s, want the database's clock the read within the lead saw, between %s and %s", sent, before, after)
	}
	if got := sreReach(readRoster(t, served, context.Background())); got != "live ses-sre" {
		t.Fatalf("the read after the fetch ahead read %s, want its answer's live ses-sre", got)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("the listener saw %d calls, want the fetch ahead's 1", got)
	}
}

func TestAReadOfAnAnswerDueToExpireOutsideTheLeadStartsNoFetch(t *testing.T) {
	t.Parallel()
	served, calls, _ := heldRosterServer(t)
	(*core.RosterCacheTtlForTest(api.ServerRostersForTest(served))) = aheadTTL
	seedStoredAnswer(t, served, outsideTheLead)
	setLastFetch(served, aheadFetch)

	var read core.RouteRosterForTest
	testwait.Returns(t, "a read of an answer due to expire outside the lead to answer", func() {
		read = readRoster(t, served, context.Background())
	})
	if got := sreReach(read); got != "live ses-old" {
		t.Fatalf("the read outside the lead read %s, want the stored answer's live ses-old", got)
	}
	if rosterFetchInFlight(served) != nil {
		t.Fatal("a read of an answer due to expire outside the lead started a fetch")
	}
	if got := calls.Load(); got != 0 {
		t.Fatalf("a read of an answer due to expire outside the lead made %d listener calls, want 0", got)
	}
}

func TestAProcessThatHasMadeNoFetchStartsNoneAheadOfAnExpiry(t *testing.T) {
	t.Parallel()
	served, calls, _ := heldRosterServer(t)
	(*core.RosterCacheTtlForTest(api.ServerRostersForTest(served))) = aheadTTL
	seedStoredAnswer(t, served, withinTheLead)

	var read core.RouteRosterForTest
	testwait.Returns(t, "a read of a fresh answer on a process that has made no fetch to answer", func() {
		read = readRoster(t, served, context.Background())
	})
	if got := sreReach(read); got != "live ses-old" {
		t.Fatalf("the read read %s, want the stored answer's live ses-old", got)
	}
	if rosterFetchInFlight(served) != nil {
		t.Fatal("a process that has made no fetch started one ahead of an answer's expiry")
	}
	if got := calls.Load(); got != 0 {
		t.Fatalf("a process that has made no fetch made %d listener calls ahead of an answer's expiry, want 0", got)
	}
}

func TestAStoredSilenceInsideItsWindowStartsNoFetchAhead(t *testing.T) {
	t.Parallel()
	served, calls, _ := heldRosterServer(t)
	(*core.RosterCacheTtlForTest(api.ServerRostersForTest(served))), (*core.RosterCacheSilenceTTLForTest(api.ServerRostersForTest(served))) = aheadTTL, aheadTTL
	sent := testserver.DatabaseNow(t, api.ServerDepsForTest(served).Store.Pool)
	if stored := core.ServerStoreRouteRosterForTest(served.Server, context.Background(), sent, core.RouteRoster{Reason: model.RouteReasonUnreachable, Err: core.ErrListenerSilenceForTest}); core.RouteRosterAnsweredForTest(&stored) || !stored.Sent.Equal(sent) {
		t.Fatalf("store the seeded silence: the store answered a roster sent at %s (answered %t), want the silence sent at %s", stored.Sent, core.RouteRosterAnsweredForTest(&stored), sent)
	}
	storedRosterExpiresIn(t, served, withinTheLead)
	setLastFetch(served, aheadFetch)

	var read core.RouteRosterForTest
	testwait.Returns(t, "a read inside the silence window to answer", func() {
		read = readRoster(t, served, context.Background())
	})
	if core.RouteRosterAnsweredForTest(&read) {
		t.Fatal("a read inside the silence window answered a roster")
	}
	if rosterFetchInFlight(served) != nil {
		t.Fatal("a read of a stored silence started a fetch ahead of its window's end")
	}
	if got := calls.Load(); got != 0 {
		t.Fatalf("a read of a stored silence made %d listener calls ahead of its window's end, want 0", got)
	}
}

func TestAnEarlyFetchWhoseListenerFailsStoresNoSilenceWhileTheAnswerIsFresh(t *testing.T) {
	t.Parallel()
	roster := &apitest.FakeRoster{}
	roster.Set("ses-sre", "sre")
	handler, _, served := testserver.CachedRouteStatusServer(t, roster)
	(*core.RosterCacheTtlForTest(api.ServerRostersForTest(served))), (*core.RosterCacheSilenceTTLForTest(api.ServerRostersForTest(served))) = aheadTTL, apitest.PastTheRun
	before := roster.Lookups.Load()
	fetchesEnded := func(what string) { testwait.Returns(t, what, (*api.ServerReadWorkersForTest(served)).Wait) }

	if got := sreReach(readRoster(t, served, context.Background())); got != "live ses-sre" {
		t.Fatalf("first read: %s, want live ses-sre", got)
	}
	_, answerSent := storedRosterAnswer(t, served)
	storedRosterExpiresIn(t, served, withinTheLead)
	setLastFetch(served, aheadFetch)
	roster.Down.Store(true)

	if got := sreReach(readRoster(t, served, context.Background())); got != "live ses-sre" {
		t.Fatalf("the read within the lead read %s, want the stored answer's live ses-sre", got)
	}
	fetchesEnded("the fetch the read within the lead started to end")
	if calls := roster.Lookups.Load() - before; calls != 2 {
		t.Fatalf("the listener saw %d calls, want the first read's and the early fetch's 2", calls)
	}
	if answered, sent := storedRosterAnswer(t, served); !answered || !sent.Equal(answerSent) {
		t.Fatalf("after the early fetch failed the row holds answered=%t sent at %s, want the fresh answer sent at %s", answered, sent, answerSent)
	}

	setLastFetch(served, aheadFetch)
	if got := sreReach(readRoster(t, served, context.Background())); got != "live ses-sre" {
		t.Fatalf("a read inside the TTL after the early fetch failed read %s, want the stored answer's live ses-sre", got)
	}
	fetchesEnded("any fetch the read inside the TTL started to end")
	if calls := roster.Lookups.Load() - before; calls != 2 {
		t.Fatalf("the listener saw %d calls, want 2: a read started a second early fetch for the answer one already failed for", calls)
	}

	testserver.ExpireStoredRoster(t, served)
	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/agents", nil, "alice")
	body := response.Body.String()
	if response.Code != http.StatusServiceUnavailable || !strings.Contains(body, `"code":"ENVOY_UNAVAILABLE"`) ||
		!strings.Contains(body, "GET /v1/sessions returned 503") {
		t.Fatalf("an agents list once the answer expired: status %d: %s, want 503 ENVOY_UNAVAILABLE carrying the fetch's error", response.Code, body)
	}
	if calls := roster.Lookups.Load() - before; calls != 3 {
		t.Fatalf("the listener saw %d calls, want 3: the read after the expiry fetches", calls)
	}
	if answered, sent := storedRosterAnswer(t, served); answered || !sent.After(answerSent) {
		t.Fatalf("after the read past the expiry the row holds answered=%t sent at %s, want a silence sent after the answer's %s", answered, sent, answerSent)
	}
}

func TestAnEarlyFetchThatFailsAfterTheAnswerExpiredStoresNoSilence(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name                     string
		fail                     func(http.ResponseWriter)
		code, reason, retryAfter string
	}{
		{
			name:   "a listener that fails",
			fail:   func(w http.ResponseWriter) { http.Error(w, "listener restarting", http.StatusServiceUnavailable) },
			code:   "ENVOY_UNAVAILABLE",
			reason: model.RouteReasonUnreachable,
		},
		{
			name:       "a listener that is refilling",
			fail:       func(w http.ResponseWriter) { testserver.AnswerListRefilling(w, "7") },
			code:       "ENVOY_REFILLING",
			reason:     model.RouteReasonRefilling,
			retryAfter: "7",
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var calls atomic.Int32
			var failing atomic.Bool
			gate := make(chan struct{})
			listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/v1/sessions" {
					http.NotFound(w, r)
					return
				}
				if calls.Add(1) == 1 {
					<-gate
					row.fail(w)
					return
				}
				if failing.Load() {
					row.fail(w)
					return
				}
				_, _ = w.Write([]byte(`[{"session_id":"ses-sre","title":"worker","roles":["sre"]}]`))
			}))
			var once sync.Once
			release := func() { once.Do(func() { close(gate) }) }
			testcleanup.Add(t, listener.Close)
			testcleanup.Add(t, release)
			handler, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{EnvoyURL: listener.URL, Clock: clocktest.Held()})
			(*core.RosterCacheTtlForTest(api.ServerRostersForTest(served))), (*core.RosterCacheSilenceTTLForTest(api.ServerRostersForTest(served))) = aheadTTL, apitest.PastTheRun
			seedStoredAnswer(t, served, withinTheLead)
			setLastFetch(served, aheadFetch)
			_, answerSent := storedRosterAnswer(t, served)

			if got := sreReach(readRoster(t, served, context.Background())); got != "live ses-old" {
				t.Fatalf("the read within the lead read %s, want the stored answer's live ses-old", got)
			}
			apitest.AwaitCalls(t, &calls, 1)
			if early := rosterFetchInFlight(served); early == nil || !core.RosterFetchAheadForTest(early).Equal(answerSent) {
				t.Fatal("no early fetch for the stored answer is in flight while the listener holds a call, want the one the read within the lead started")
			}
			testserver.ExpireStoredRoster(t, served)
			joined := make(chan core.RouteRosterForTest, 1)
			go func() { joined <- readRoster(t, served, context.Background()) }()
			awaitRosterWaits(t, served, &calls, 1)
			release()
			if got := sreReach(testwait.Receive(t, "the read that joined the early fetch to answer", joined)); got != "live ses-sre" {
				t.Fatalf("the read that found the answer expired and joined the early fetch read %s once that fetch's call failed, want the recovered listener's live ses-sre", got)
			}
			if got := calls.Load(); got != 2 {
				t.Fatalf("the listener saw %d calls, want the early fetch's and the joined read's own fetch's 2", got)
			}
			recovered, recoveredSent := storedRosterAnswer(t, served)
			if !recovered || !recoveredSent.After(answerSent) {
				t.Fatalf("the row holds answered=%t sent at %s, want the recovered listener's answer sent after the expired one's %s", recovered, recoveredSent, answerSent)
			}

			failing.Store(true)
			testserver.ExpireStoredRoster(t, served)
			for _, when := range []string{"once the recovered answer expired", "inside the silence window that list stored"} {
				response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/agents", nil, "alice")
				if body := response.Body.String(); response.Code != http.StatusServiceUnavailable || !strings.Contains(body, `"code":"`+row.code+`"`) ||
					(row.retryAfter != "" && response.Header().Get("Retry-After") != row.retryAfter) {
					t.Fatalf("an agents list %s: status %d, Retry-After %q: %s, want 503 %s with Retry-After %q",
						when, response.Code, response.Header().Get("Retry-After"), body, row.code, row.retryAfter)
				}
			}
			if got := calls.Load(); got != 3 {
				t.Fatalf("the listener saw %d calls, want 3: the first list's fetch, and none for the list inside its silence", got)
			}
			var answered bool
			var reason, retryAfter string
			var sent time.Time
			if err := api.ServerDepsForTest(served).Store.Pool.QueryRow(context.Background(), `select answered, coalesce(reason, ''), coalesce(retry_after, ''), sent_at from route_roster`).
				Scan(&answered, &reason, &retryAfter, &sent); err != nil {
				t.Fatalf("read the stored listener answer: %v", err)
			}
			if answered || reason != row.reason || retryAfter != row.retryAfter || !sent.After(recoveredSent) {
				t.Fatalf("after the ordinary fetch failed the row holds answered=%t reason %q Retry-After %q sent at %s, want a silence naming %q with Retry-After %q sent after the recovered answer's %s",
					answered, reason, retryAfter, sent, row.reason, row.retryAfter, recoveredSent)
			}
		})
	}
}

func TestAnEarlySuccessfulFetchThatExpiredBeforeTheReadIsFetchedAgain(t *testing.T) {
	t.Parallel()
	for _, blockedStore := range []bool{false, true} {
		name := "the listener holds the successful answer"
		if blockedStore {
			name = "the store holds the successful answer"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var calls atomic.Int32
			gate := make(chan struct{})
			listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/v1/sessions" {
					http.NotFound(w, r)
					return
				}
				if calls.Add(1) == 1 {
					<-gate
					_, _ = w.Write([]byte(`[{"session_id":"ses-expired","title":"worker","roles":["sre"]}]`))
					return
				}
				_, _ = w.Write([]byte(`[{"session_id":"ses-sre","title":"worker","roles":["sre"]}]`))
			}))
			var once sync.Once
			release := func() { once.Do(func() { close(gate) }) }
			testcleanup.Add(t, listener.Close)
			testcleanup.Add(t, release)
			statements := storetest.NewStatementGate()
			_, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
				EnvoyURL: listener.URL, Clock: clocktest.Held(), Tracer: statements,
			})
			(*core.RosterCacheTtlForTest(api.ServerRostersForTest(served))) = aheadTTL
			seedStoredAnswer(t, served, withinTheLead)
			setLastFetch(served, aheadFetch)
			if got := sreReach(readRoster(t, served, context.Background())); got != "live ses-old" {
				t.Fatalf("the read within the lead read %s, want live ses-old", got)
			}
			apitest.AwaitCalls(t, &calls, 1)
			early := rosterFetchInFlight(served)
			if early == nil || core.RosterFetchAheadForTest(early).IsZero() {
				t.Fatal("the read within the lead started no early fetch")
			}
			(*core.RosterCacheTtlForTest(api.ServerRostersForTest(served))) = 0
			testserver.ExpireStoredRoster(t, served)

			var unblockStore func()
			if blockedStore {
				holder := apitest.BeginRowTx(t, api.ServerDepsForTest(served).Store)
				if _, err := holder.Exec(context.Background(), `select id from route_roster for update`); err != nil {
					t.Fatalf("hold the stored roster while the successful fetch stores: %v", err)
				}
				pids := make(chan uint32, 1)
				statements.Arm(func(data pgx.TraceQueryStartData) bool {
					return data.SQL == core.StoreRouteRosterQueryForTest
				}, func(_ context.Context, conn *pgx.Conn) {
					pids <- conn.PgConn().PID()
				})
				release()
				pid := testwait.Receive(t, "the successful early fetch's store backend", pids)
				if _, ended := storetest.WaitForQueuedBehind(t, holder, pid, core.RosterFetchDoneForTest(early)); ended {
					t.Fatal("the successful early fetch ended without its store waiting for the held row")
				}
				unblockStore = func() { apitest.CommitTx(t, holder, "release the successful early fetch's store") }
			}
			observed := testserver.DatabaseNow(t, api.ServerDepsForTest(served).Store.Pool)
			joined := startRosterRead(served)
			awaitRosterWaits(t, served, &calls, 1)
			if blockedStore {
				unblockStore()
			} else {
				release()
			}
			if got := sreReach(receiveRoster(t, "the expired reader to fetch an answer newer than the expired speculative answer", joined)); got != "live ses-sre" {
				t.Fatalf("the read at %s answered %s, want a new fetch's live ses-sre, not the early answer whose send-based TTL had already expired", observed, got)
			}
			if got := calls.Load(); got != 2 {
				t.Fatalf("the listener saw %d calls, want the expired speculative fetch and the reader's new fetch", got)
			}
			if !core.RosterFetchRosterForTest(early).Sent.Before(observed) {
				t.Fatalf("the early fetch was sent at %s, want before the expired reader's observation at %s", core.RosterFetchRosterForTest(early).Sent, observed)
			}
			stored := apitest.RequireStoredAnswer(t, api.ServerDepsForTest(served).Store, []envoy.Session{
				{SessionID: "ses-sre", Title: "worker", Roles: []string{"sre"}, State: envoy.StateLive},
			}, core.RosterFetchRosterForTest(early).Sent)
			apitest.RequireRosterKept(t, api.ServerDepsForTest(served).Store, stored, name)
		})
	}
}

func TestAReadThatJoinsAFreshEarlyFetchTakesItsAnswer(t *testing.T) {
	t.Parallel()
	served, calls, release := heldRosterServer(t)
	(*core.RosterCacheTtlForTest(api.ServerRostersForTest(served))) = aheadTTL
	seedStoredAnswer(t, served, withinTheLead)
	setLastFetch(served, aheadFetch)
	if got := sreReach(readRoster(t, served, context.Background())); got != "live ses-old" {
		t.Fatalf("the read within the lead read %s, want the stored answer's live ses-old", got)
	}
	apitest.AwaitCalls(t, calls, 1)
	testserver.ExpireStoredRoster(t, served)
	joined := startRosterRead(served)
	awaitRosterWaits(t, served, calls, 1)
	release()
	if got := sreReach(receiveRoster(t, "the read that joined the early fetch to answer", joined)); got != "live ses-sre" {
		t.Fatalf("the read that joined the early fetch read %s, want that fetch's live ses-sre", got)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("the listener saw %d calls, want the early fetch's 1: the joined read takes its fresh answer", got)
	}
}

func TestAnAgentsPageThatAsksTheListenerItselfAnswersItsFailureOverAFreshStoredAnswer(t *testing.T) {
	t.Parallel()
	listener := testserver.NewRosterListener(t)
	listener.Answers(t, []envoy.Session{{SessionID: "ses-sre", Title: "worker", Roles: []string{"sre"}, LastSeen: 1}})
	handler, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{EnvoyURL: listener.Url, ListenerRosterUncached: true})
	(*core.RosterCacheTtlForTest(api.ServerRostersForTest(served))) = apitest.PastTheRun

	if response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/agents", nil, "alice"); response.Code != http.StatusOK {
		t.Fatalf("GET /api/v2/agents with the listener up: status %d: %s", response.Code, response.Body.String())
	}
	_, answerSent := storedRosterAnswer(t, served)
	listener.Fail()
	if response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/agents", nil, "alice"); response.Code != http.StatusServiceUnavailable {
		t.Fatalf("GET /api/v2/agents with the listener down: status %d: %s, want 503", response.Code, response.Body.String())
	}
	if answered, sent := storedRosterAnswer(t, served); !answered || !sent.Equal(answerSent) {
		t.Fatalf("after the failed page the row holds answered=%t sent at %s, want the answer sent at %s still stored", answered, sent, answerSent)
	}
}

func requireAgentsPage(t *testing.T, response *httptest.ResponseRecorder, what string, want ...string) {
	t.Helper()
	if response.Code != http.StatusOK {
		t.Fatalf("GET /api/v2/agents %s: status %d: %s", what, response.Code, response.Body.String())
	}
	if got := apitest.SessionIDsOf(apitest.AgentRowsOf(t, apitest.DecodeBody[apitest.AgentsPage](t, response).Items)); !slices.Equal(got, want) {
		t.Fatalf("GET /api/v2/agents %s lists %v, want %v", what, got, want)
	}
}

func TestTheV2AgentsPageTakesNoSessionsFromTheStoredAnswer(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	listenerURL, calls := apitest.SessionsListener(t, `[]`)
	process := func() (http.Handler, *api.ServerForTest) {
		handler, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Store: database, EnvoyURL: listenerURL, Clock: clocktest.Held()})
		return handler, served
	}
	_, storing := process()
	cold, _ := process()
	behind, _ := process()
	control, _ := process()
	seedStoredAnswer(t, storing, apitest.PastTheRun)
	key := apitest.RoutedIssueKey(t, behind, "role:sre")
	requireReach(t, behind, key, "live", "ses-old", "")
	storeAnswer(t, storing, core.BuildRouteRosterForTest([]envoy.Session{
		{SessionID: "ses-new", Title: "worker", Roles: []string{"sre"}, LastSeen: 2, State: envoy.StateLive},
		{SessionID: "ses-quiet", Title: "worker", LastSeen: 1, State: envoy.StateUnresponsive},
	}), apitest.PastTheRun)

	rename := func(from, to string) {
		if _, err := database.Pool.Exec(ctx, `alter table route_roster rename column `+from+` to `+to); err != nil {
			t.Fatalf("rename route_roster.%s: %v", from, err)
		}
	}
	rename("sessions", "sessions_withheld")
	requireAgentsPage(t, apitest.DispatchRequest(t, cold, http.MethodGet, "/api/v2/agents", nil, "alice"),
		"in a process that has read no stored answer", "ses-new", "ses-quiet")
	requireAgentsPage(t, apitest.DispatchRequest(t, behind, http.MethodGet, "/api/v2/agents", nil, "alice"),
		"in a process that holds an older answer", "ses-new", "ses-quiet")
	if response := apitest.DispatchRequest(t, control, http.MethodGet, "/api/v1/agents", nil, "alice"); response.Code == http.StatusOK {
		t.Fatalf("GET /api/v1/agents, which lists the stored sessions, answered %s with the column withheld: the test refuses no read of it", response.Body.String())
	}
	rename("sessions_withheld", "sessions")

	for name, handler := range map[string]http.Handler{"had read no stored answer": cold, "held an older answer": behind} {
		response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/agents", nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("GET /api/v1/agents after the page of a process that %s: status %d: %s", name, response.Code, response.Body.String())
		}
		states := map[string]string{}
		for _, session := range apitest.DecodeBody[[]envoy.Session](t, response) {
			states[session.SessionID] = session.State
		}
		if want := map[string]string{"ses-new": envoy.StateLive, "ses-quiet": envoy.StateUnresponsive}; !maps.Equal(states, want) {
			t.Errorf("GET /api/v1/agents after the page of a process that %s lists %v, want %v", name, states, want)
		}
		requireReach(t, handler, key, "live", "ses-new", "")
	}
	if got := calls.Load(); got != 0 {
		t.Errorf("the listener saw %d calls, want none: the stored answer was fresh throughout", got)
	}
}

func TestAnAgentsPageThatJoinsAnEarlyFetchTakesNoSessionsFromTheStoredAnswer(t *testing.T) {
	t.Parallel()
	listenerURL, calls, release := apitest.HeldRosterListener(t)
	sent := &storetest.SentStatements{}
	handler, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		Store: storetest.SentStore(t, storetest.Open(t), sent), EnvoyURL: listenerURL, Clock: clocktest.Held(),
	})
	(*core.RosterCacheTtlForTest(api.ServerRostersForTest(served))) = aheadTTL
	seedStoredAnswer(t, served, withinTheLead)
	setLastFetch(served, aheadFetch)
	page := func() *httptest.ResponseRecorder {
		return apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/agents", nil, "alice")
	}
	requireAgentsPage(t, page(), "within the lead", "ses-old")
	apitest.AwaitCalls(t, calls, 1)
	testserver.ExpireStoredRoster(t, served)
	before := len(sent.Statements())
	joined := make(chan *httptest.ResponseRecorder, 1)
	go func() { joined <- page() }()
	awaitRosterWaits(t, served, calls, 1)
	release()
	requireAgentsPage(t, testwait.Receive(t, "the page that joined the early fetch to answer", joined), "past the early fetch", "ses-sre")
	if got := calls.Load(); got != 1 {
		t.Fatalf("the listener saw %d calls, want the early fetch's 1", got)
	}
	reads := 0
	for _, statement := range sent.Statements()[before:] {
		if strings.Contains(statement.SQL, "route_roster") && !strings.Contains(statement.SQL, "insert into route_roster") {
			reads++
			if strings.Contains(statement.SQL, "sessions") {
				t.Errorf("the page took the stored answer's sessions: %s", statement.SQL)
			}
		}
	}
	if reads != 2 {
		t.Errorf("the page read the stored answer %d times, want 2: before the fetch and after it", reads)
	}
}

func TestTheV2AgentsPageRefusesFromAStoredFailureAsTheV1ListDoes(t *testing.T) {
	t.Parallel()
	for name, failure := range map[string]struct {
		stored     core.RouteRosterForTest
		code       string
		retryAfter string
	}{
		"refilling": {core.RouteRoster{Reason: model.RouteReasonRefilling, RetryAfter: "7"}, "ENVOY_REFILLING", "7"},
		"silent":    {core.RouteRoster{Reason: model.RouteReasonUnreachable}, "ENVOY_UNAVAILABLE", ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			listenerURL, calls := apitest.SessionsListener(t, `[]`)
			_, _, _, storing := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Store: database, EnvoyURL: listenerURL, Clock: clocktest.Held()})
			storeAnswer(t, storing, failure.stored, apitest.PastTheRun)
			answers := map[string]*httptest.ResponseRecorder{}
			for _, target := range []string{"/api/v1/agents", "/api/v2/agents"} {
				handler, _, _, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Store: database, EnvoyURL: listenerURL, Clock: clocktest.Held()})
				response := apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
				answers[target] = response
				if response.Code != http.StatusServiceUnavailable || apitest.DecodeBody[apitest.RefusalAnswer](t, response).Code != failure.code ||
					response.Header().Get("Retry-After") != failure.retryAfter {
					t.Errorf("GET %s: status %d, Retry-After %q: %s, want 503 %s with Retry-After %q", target, response.Code,
						response.Header().Get("Retry-After"), response.Body.String(), failure.code, failure.retryAfter)
				}
			}
			if v1, v2 := apitest.DecodeBody[apitest.RefusalAnswer](t, answers["/api/v1/agents"]), apitest.DecodeBody[apitest.RefusalAnswer](t, answers["/api/v2/agents"]); v1 != v2 {
				t.Errorf("GET /api/v2/agents refuses with %+v, want the %+v of GET /api/v1/agents", v2, v1)
			}
			if got := calls.Load(); got != 0 {
				t.Errorf("the listener saw %d calls, want none: the stored failure was inside its window", got)
			}
		})
	}
}

func TestTheV2AgentsPageRepeatsTheErrorOfItsOwnListenerCall(t *testing.T) {
	t.Parallel()
	roster := &apitest.FakeRoster{}
	roster.Down.Store(true)
	handler, _, served := testserver.CachedRouteStatusServer(t, roster)
	(*core.RosterCacheSilenceTTLForTest(api.ServerRostersForTest(served))) = apitest.PastTheRun
	first := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/agents", nil, "alice")
	if first.Code != http.StatusServiceUnavailable || !strings.Contains(first.Body.String(), "ENVOY_UNAVAILABLE") {
		t.Fatalf("GET /api/v2/agents with the listener down: status %d: %s, want 503 ENVOY_UNAVAILABLE", first.Code, first.Body.String())
	}
	for _, target := range []string{"/api/v2/agents", "/api/v1/agents"} {
		if again := apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "alice"); again.Code != first.Code || again.Body.String() != first.Body.String() {
			t.Errorf("GET %s after the failed call: status %d: %s, want the first page's %s", target, again.Code, again.Body.String(), first.Body.String())
		}
	}
	if got := roster.Lookups.Load(); got != 1 {
		t.Errorf("the listener saw %d calls, want 1 inside its silence window", got)
	}
}
