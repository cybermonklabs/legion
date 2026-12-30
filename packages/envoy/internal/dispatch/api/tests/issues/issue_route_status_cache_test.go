//go:build testhooks

package issues_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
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
	"github.com/sjawhar/envoy/internal/goroutinetest"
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
	_, answer := startRosterReader(served, context.Background())
	return answer
}

func startRosterReader(served *api.ServerForTest, ctx context.Context) (reader uint64, answer <-chan rosterRead) {
	ids, answers := make(chan uint64, 1), make(chan rosterRead, 1)
	go func() {
		ids <- goroutinetest.ID()
		roster, err := api.ServerReadRouteRosterForTest(served, ctx)
		answers <- rosterRead{roster: roster, err: err}
	}()
	return <-ids, answers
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

// rosterWaits counts the readers whose worker runs the fetch in flight or waits for it. A reader's own
// goroutine can wait before its worker has joined.
func rosterWaits(readers ...uint64) int {
	waits := 0
	for _, trace := range goroutinetest.Traces() {
		if !strings.Contains(trace, "singleflight.(*Group).doCall(") &&
			!(strings.Contains(trace, "singleflight.(*Group).Do(") && strings.Contains(trace, "sync.(*WaitGroup).Wait(")) {
			continue
		}
		if slices.ContainsFunc(readers, func(reader uint64) bool {
			return strings.Contains(trace, fmt.Sprintf(" in goroutine %d\n", reader))
		}) {
			waits++
		}
	}
	return waits
}

func awaitRosterWaits(t *testing.T, calls *atomic.Int32, readers ...uint64) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("%d reads to wait on the fetch in flight (the reads waiting)", len(readers)), func() (int, bool) {
		if seen := calls.Load(); seen > 1 {
			t.Fatalf("the listener saw %d calls while it held the first, want 1: a read started a fetch of its own rather than wait on the one in flight", seen)
		}
		waiting := rosterWaits(readers...)
		return waiting, waiting == len(readers)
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
						(*core.RosterCacheTtlForTest(api.ServerRostersForTest(served))) = time.Nanosecond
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
	ids := make([]uint64, readers)
	answers := make([]<-chan rosterRead, readers)
	for index := range answers {
		ids[index], answers[index] = startRosterReader(served, context.Background())
	}
	apitest.AwaitCalls(t, calls, 1)
	awaitRosterWaits(t, calls, ids...)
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
	leaderCtx, cancelLeader := context.WithCancel(context.Background())
	leaderID, leader := startRosterReader(served, leaderCtx)
	apitest.AwaitCalls(t, calls, 1)
	joinerCtx, cancelJoiner := context.WithCancel(context.Background())
	joinerID, joiner := startRosterReader(served, joinerCtx)
	patientID, patient := startRosterReader(served, context.Background())
	awaitRosterWaits(t, calls, leaderID, joinerID, patientID)

	cancelLeader()
	cancelJoiner()
	for name, answer := range map[string]<-chan rosterRead{"the read that started the fetch": leader, "a read that joined it": joiner} {
		if read := testwait.Receive(t, "the answer of "+name+" once its request ended", answer); core.RouteRosterAnsweredForTest(&read.roster) {
			t.Fatalf("%s answered a roster though the listener has not answered yet", name)
		}
	}
	if rosterWaits(patientID) == 0 {
		t.Fatal("the reads whose requests ended returned only once the shared fetch had ended, not when their requests did")
	}
	select {
	case <-patient:
		t.Fatal("a read whose request is still open returned before the listener answered")
	default:
	}

	release()
	if got := sreReach(receiveRoster(t, "the answer of the read that waited, once the listener answered", patient)); got != "live ses-sre" {
		t.Fatalf("the read that waited read %s, want live ses-sre", got)
	}
	if got := sreReach(readRoster(t, served, context.Background())); got != "live ses-sre" {
		t.Fatalf("the cached answer reads %s, want live ses-sre: the fetch whose starter left must still fill the cache", got)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("four reads made %d listener calls, want 1", got)
	}
}

func TestAFetchThatBeginsAfterAnotherFilledTheCacheAsksTheListenerNothing(t *testing.T) {
	t.Parallel()
	served, calls, release := heldRosterServer(t)
	release()
	if got := sreReach(readRoster(t, served, t.Context())); got != "live ses-sre" {
		t.Fatalf("the read that fills the cache read %s, want live ses-sre", got)
	}
	var sawNoAnswer time.Time
	now := testserver.DatabaseNow(t, api.ServerDepsForTest(served).Store.Pool)
	if got := sreReach(core.ServerFetchRouteRosterForTest(served.Server, sawNoAnswer, now)); got != "live ses-sre" {
		t.Errorf("the late reader's fetch read %s, want the cached live ses-sre", got)
	}
	if got := calls.Load(); got != 1 {
		t.Errorf("the two reads made %d listener calls, want 1: the cache was filled when the late reader's fetch began", got)
	}
}
