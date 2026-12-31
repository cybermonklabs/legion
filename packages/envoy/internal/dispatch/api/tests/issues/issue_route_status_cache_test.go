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
	served.Rosters.Ttl = apitest.PastTheRun
	key := apitest.RoutedIssueKey(t, handler, "role:sre")
	before := roster.Lookups.Load()

	if got := apitest.DetailReach(t, handler, key); got != "live ses-sre" {
		t.Fatalf("first read: %s, want live ses-sre", got)
	}
	testwait.Returns(t, "the storage of the listener's answer to end", served.ReadWorkers.Wait)
	if sent, expires := storedRosterTimes(t, served); expires.Sub(sent) != served.Rosters.Ttl {
		t.Fatalf("the answer is stored for %s from its send, want the answered TTL %s, not the silence TTL %s",
			expires.Sub(sent), served.Rosters.Ttl, served.Rosters.SilenceTTL)
	}
	var began time.Time
	var batch pgx.Batch
	batch.Queue(`select now() from pg_sleep(0.001)`).QueryRow(func(row pgx.Row) error { return row.Scan(&began) })
	read := served.QueueRouteRoster(&batch)
	if err := served.Deps.Store.Pool.SendBatchInOneTrip(t.Context(), &batch).Close(); err != nil {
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
	served.Rosters.Ttl, served.Rosters.SilenceTTL = apitest.PastTheRun, time.Minute
	key := apitest.RoutedIssueKey(t, handler, "role:sre")
	before := roster.Lookups.Load()

	if got := apitest.DetailReach(t, handler, key); got != "unknown null" {
		t.Fatalf("read with the listener down: %s, want unknown null", got)
	}
	testwait.Returns(t, "the storage of the listener's failure to end", served.ReadWorkers.Wait)
	sent, expires := storedRosterTimes(t, served)
	if window := expires.Sub(sent); window < served.Rosters.SilenceTTL || window >= served.Rosters.Ttl {
		t.Fatalf("the failure is stored for %s from its send, want its %s silence window from when it was known, shorter than the %s answered TTL",
			window, served.Rosters.SilenceTTL, served.Rosters.Ttl)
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

func TestAFetchThatCannotReadTheStoredAnswerAsksTheListener(t *testing.T) {
	t.Parallel()
	fake, gate, roster := clocktest.New(rosterTestStart), storetest.NewStatementGate(), &apitest.FakeRoster{}
	roster.Set("ses-sre", "sre")
	_, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{EnvoyURL: testserver.RosterListenerURL(t, roster), Clock: fake, Tracer: gate})
	served.Rosters.Ttl = apitest.PastTheRun
	seedStoredAnswer(t, served, -time.Second)
	reached, locked := make(chan struct{}), make(chan struct{})
	proceed := sync.OnceFunc(func() { close(locked) })
	testcleanup.Add(t, proceed)
	gate.Arm(func(data pgx.TraceQueryStartData) bool { return data.SQL == core.RouteRosterStateQueryForTest }, func(context.Context, *pgx.Conn) {
		close(reached)
		<-locked
	})

	read := startStateRead(served)
	testwait.Receive(t, "the fetch to read the stored answer again", reached)
	held := apitest.HoldGateRow(t, database, "the table of the stored answer", `lock table route_roster in access exclusive mode`)
	proceed()
	storetest.WaitForStatementBehind(t, database, held.Tx, core.RouteRosterStateQueryForTest)
	bound := rosterTestStart.Add(core.RouteRosterTimeoutForTest)
	fake.AwaitArmedAt(t, "the limit of the fetch's read of the stored answer", bound)
	if calls := roster.Lookups.Load(); calls != 0 {
		t.Fatalf("the fetch made %d listener calls before its read of the stored answer ended, want none", calls)
	}
	fake.Set(bound)
	if got := sreReach(receiveRoster(t, "the state read to answer while no statement reads the stored answer", read)); got != "live ses-sre" {
		t.Fatalf("the state read answered %s, want the listener's live ses-sre", got)
	}
	held.Release()
	awaitRosterStorage(t, served)

	roster.End("ses-sre")
	roster.Set("ses-next", "sre")
	testserver.ExpireStoredRoster(t, served)
	if got := stateReach(t, served); got != "live ses-next" || roster.Lookups.Load() != 2 {
		t.Fatalf("the next state read answered %s with %d listener calls in all, want live ses-next with 2", got, roster.Lookups.Load())
	}
}

func TestAStoreOfAnAnswerThatDoesNotEndIsGivenUpAtItsLimit(t *testing.T) {
	t.Parallel()
	fake, roster := clocktest.New(rosterTestStart), &apitest.FakeRoster{}
	roster.Set("ses-sre", "sre")
	_, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{EnvoyURL: testserver.RosterListenerURL(t, roster), Clock: fake})
	served.Rosters.Ttl = apitest.PastTheRun
	seedStoredAnswer(t, served, -time.Second)
	_, seeded := storedRosterAnswer(t, served)
	held := apitest.HoldGateRow(t, database, "the row of the stored answer", `select 1 from route_roster for update`)

	waiting := startRosterRead(served)
	storing := storetest.WaitForStatementBehind(t, database, held.Tx, core.StoreRouteRosterQueryForTest)
	bound := rosterTestStart.Add(core.RouteRosterStoreTimeoutForTest)
	fake.AwaitArmedAt(t, "the limit of the store", bound)
	fake.Set(bound)
	if got := sreReach(receiveRoster(t, "the read that waits for the store to answer", waiting)); got != "live ses-sre" {
		t.Fatalf("the read that waited for the store answered %s, want the listener's live ses-sre", got)
	}
	awaitRosterStorage(t, served)
	testwait.Until(t, "the backend of the store that was given up to end", func() (storetest.Backend, bool) {
		backend := storetest.ReadBackend(database, storing)
		return backend, backend.Err == nil && !backend.There
	})
	if _, sent := storedRosterAnswer(t, served); !sent.Equal(seeded) {
		t.Fatalf("the store that was given up stored the answer sent at %s, want the one sent at %s kept", sent, seeded)
	}
	held.Release()

	roster.End("ses-sre")
	roster.Set("ses-next", "sre")
	if got := sreReach(readRoster(t, served, t.Context())); got != "live ses-next" || roster.Lookups.Load() != 2 {
		t.Fatalf("the next read answered %s with %d listener calls in all, want live ses-next with 2", got, roster.Lookups.Load())
	}
	if _, sent := storedRosterAnswer(t, served); !sent.After(seeded) {
		t.Fatalf("the stored answer was sent at %s after the next read, want one newer than %s", sent, seeded)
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

func TestAnAskListAnswersNoKeptRouteThatExpiredWhileItHeldItsSnapshot(t *testing.T) {
	t.Parallel()
	for _, kept := range []struct {
		name      string
		byAnother bool
		expires   bool
		wantRoute string
		wantCalls int32
	}{
		{"the kept answer still holds", false, false, model.RouteLive, 1},
		{"the kept answer has expired", false, true, model.RouteNoHolder, 2},
		{"another server's answer still holds", true, false, model.RouteLive, 1},
	} {
		for index, list := range []string{"the Inbox", "the ask list"} {
			t.Run(kept.name+"/"+list, func(t *testing.T) {
				t.Parallel()
				roster, snapshot := &apitest.FakeRoster{}, &testserver.HeldSnapshot{}
				roster.Set("s1")
				handler, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{EnvoyURL: testserver.RosterListenerURL(t, roster), Clock: clocktest.Held(), Tracer: snapshot})
				served.Rosters.Ttl = apitest.PastTheRun
				testserver.OpenAskAs(t, handler, apitest.RoutedIssueKey(t, handler, "session:s1"), "s1", "Routed question?")
				apitest.RoundTripSeedRead[json.RawMessage](t, handler, "/api/v1/agents")
				testserver.ExpireStoredRoster(t, served)
				refresher := handler
				if kept.byAnother {
					refresher, _ = secondRouteStatusServer(t, served)
				}
				before := roster.Lookups.Load()
				snapshot.Act = func() {
					apitest.RoundTripSeedRead[json.RawMessage](t, refresher, "/api/v1/agents")
					roster.End("s1")
					if kept.expires {
						testserver.ExpireStoredRoster(t, served)
					}
				}
				snapshot.Armed.Store(true)
				read := apitest.DispatchRequest(t, handler, http.MethodGet, apitest.RoutedListTargets[index], nil, "alice")
				apitest.RequireRoundTripSeedResponse(t, read, http.StatusOK, "read "+list)
				if snapshot.Armed.Load() {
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
	sent := testserver.DatabaseNow(t, served.Deps.Store.Pool)
	if stored, _ := core.ServerStoreRouteRosterForTest(served.Server, context.Background(), sent, answer); stored.Answered != answer.Answered || !core.RouteRosterSentForTest(stored).Equal(sent) {
		t.Fatalf("store the seeded answer: the store answered a roster sent at %s (answered %t), want the answer sent at %s (answered %t)",
			core.RouteRosterSentForTest(stored), stored.Answered, sent, answer.Answered)
	}
	storedRosterExpiresIn(t, served, left)
}

func builtRouteRoster(served *api.ServerForTest) core.RouteRosterForTest {
	mu := core.RosterCacheMuForTest(&served.Rosters)
	mu.Lock()
	defer mu.Unlock()
	return *core.RosterCacheBuiltForTest(&served.Rosters)
}

func requireStoredSession(t *testing.T, served *api.ServerForTest, want string, after time.Time) {
	t.Helper()
	var answered bool
	var sent time.Time
	var sessions []envoy.Session
	if err := served.Deps.Store.Pool.QueryRow(context.Background(), `select answered, sent_at, sessions from route_roster`).Scan(&answered, &sent, &sessions); err != nil {
		t.Fatalf("read the stored listener answer: %v", err)
	}
	if !answered || !sent.After(after) || len(sessions) != 1 || sessions[0].SessionID != want {
		t.Fatalf("the row holds answered=%t sent at %s with the sessions %+v, want an answer sent after %s that lists %s alone", answered, sent, sessions, after, want)
	}
}

func storedRosterExpiresIn(t *testing.T, served *api.ServerForTest, left time.Duration) {
	t.Helper()
	tag, err := served.Deps.Store.Pool.Exec(context.Background(), `update route_roster set expires_at = now() + make_interval(secs => $1::float8)`, left.Seconds())
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("move the stored listener answer's expiry %s past the database's clock: %d rows (%v), want the one stored row", left, tag.RowsAffected(), err)
	}
}

func storedRosterAnswer(t *testing.T, served *api.ServerForTest) (answered bool, sent time.Time) {
	t.Helper()
	if err := served.Deps.Store.Pool.QueryRow(context.Background(), `select answered, sent_at from route_roster`).Scan(&answered, &sent); err != nil {
		t.Fatalf("read the stored listener answer: %v", err)
	}
	return answered, sent
}

func setLastFetch(served *api.ServerForTest, took time.Duration) {
	core.RosterCacheSetTookForTest(&served.Rosters, took)
}

func rosterFetchInFlight(served *api.ServerForTest) *core.RosterFetchForTest {
	mu := core.RosterCacheMuForTest(&served.Rosters)
	mu.Lock()
	defer mu.Unlock()
	return core.RosterCacheFetchForTest(&served.Rosters)
}

func TestAReadOfAnAnswerDueToExpireWithinTheLeadAnswersItAtOnceAndFetchesTheNext(t *testing.T) {
	t.Parallel()
	served, calls, release := heldRosterServer(t)
	served.Rosters.Ttl = aheadTTL
	seedStoredAnswer(t, served, withinTheLead)
	setLastFetch(served, aheadFetch)

	before := testserver.DatabaseNow(t, served.Deps.Store.Pool)
	var first core.RouteRosterForTest
	testwait.Returns(t, "a read of an answer due to expire within the lead to answer while the listener holds the fetch it started", func() {
		first = readRoster(t, served, context.Background())
	})
	after := testserver.DatabaseNow(t, served.Deps.Store.Pool)
	if got := sreReach(first); got != "live ses-old" {
		t.Fatalf("the read within the lead read %s, want the stored answer's live ses-old", got)
	}
	apitest.AwaitCalls(t, calls, 1)
	fetch := rosterFetchInFlight(served)
	if fetch == nil {
		t.Fatal("no fetch is in flight while the listener holds a call, want the one the read within the lead started")
	}
	release()
	testwait.Receive(t, "the fetch the read within the lead started to end once the listener answered", core.RosterFetchStoredForTest(fetch))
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
	served.Rosters.Ttl = aheadTTL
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
	served.Rosters.Ttl = aheadTTL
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
	served.Rosters.Ttl, served.Rosters.SilenceTTL = aheadTTL, aheadTTL
	sent := testserver.DatabaseNow(t, served.Deps.Store.Pool)
	if stored, _ := core.ServerStoreRouteRosterForTest(served.Server, context.Background(), sent, core.RouteRosterForTest{Reason: model.RouteReasonUnreachable, Err: core.ErrListenerSilenceForTest}); stored.Answered || !core.RouteRosterSentForTest(stored).Equal(sent) {
		t.Fatalf("store the seeded silence: the store answered a roster sent at %s (answered %t), want the silence sent at %s", core.RouteRosterSentForTest(stored), stored.Answered, sent)
	}
	storedRosterExpiresIn(t, served, withinTheLead)
	setLastFetch(served, aheadFetch)

	var read core.RouteRosterForTest
	testwait.Returns(t, "a read inside the silence window to answer", func() {
		read = readRoster(t, served, context.Background())
	})
	if read.Answered {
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
	served.Rosters.Ttl, served.Rosters.SilenceTTL = aheadTTL, apitest.PastTheRun
	before := roster.Lookups.Load()
	fetchesEnded := func(what string) { testwait.Returns(t, what, served.ReadWorkers.Wait) }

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
		strings.Contains(body, "GET /v1/sessions") {
		t.Fatalf("an agents list once the answer expired: status %d: %s, want 503 ENVOY_UNAVAILABLE without the fetch's error", response.Code, body)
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
			served.Rosters.Ttl, served.Rosters.SilenceTTL = aheadTTL, apitest.PastTheRun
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
			if err := served.Deps.Store.Pool.QueryRow(context.Background(), `select answered, coalesce(reason, ''), coalesce(retry_after, ''), sent_at from route_roster`).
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
	for _, row := range []struct {
		name         string
		blockedStore bool
		refusedStore bool
	}{
		{name: "the listener holds the successful answer"},
		{name: "the store holds the successful answer", blockedStore: true},
		{name: "the store refuses the expired successful answer", blockedStore: true, refusedStore: true},
	} {
		t.Run(row.name, func(t *testing.T) {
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
			served.Rosters.Ttl = aheadTTL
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
			served.Rosters.Ttl = 0
			testserver.ExpireStoredRoster(t, served)

			var unblockStore func()
			if row.refusedStore {
				apitest.SeedExec(t, served.Deps.Store, "refuse the expired listener answer", `
					create function refuse_expired_roster() returns trigger language plpgsql as $$
					begin
						if new.sessions->0->>'session_id' = 'ses-expired' then
							raise exception 'the test refuses the expired listener answer';
						end if;
						return new;
					end $$;
					create trigger refuse_expired_roster before update on route_roster
					for each row execute function refuse_expired_roster()`)
			}
			if row.blockedStore {
				held := apitest.HoldGateRow(t, served.Deps.Store, "the stored roster while the successful fetch stores", `select id from route_roster for update`)
				pids := make(chan uint32, 1)
				statements.Arm(func(data pgx.TraceQueryStartData) bool {
					return data.SQL == core.StoreRouteRosterQueryForTest
				}, func(_ context.Context, conn *pgx.Conn) {
					pids <- conn.PgConn().PID()
				})
				release()
				pid := testwait.Receive(t, "the successful early fetch's store backend", pids)
				if _, ended := storetest.WaitForQueuedBehind(t, held.Tx, pid, core.RosterFetchStoredForTest(early)); ended {
					t.Fatal("the successful early fetch ended without its store waiting for the held row")
				}
				unblockStore = held.Release
			}
			observed := testserver.DatabaseNow(t, served.Deps.Store.Pool)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			joined := make(chan rosterRead, 1)
			done := make(chan struct{})
			go func() {
				defer close(done)
				roster, err := served.ReadRouteRoster(ctx)
				joined <- rosterRead{roster: roster, err: err}
			}()
			testcleanup.Add(t, func() {
				cancel()
				release()
				testwait.ReceiveInCleanup(t, "the reader past the expired answer to stop", done)
			})
			awaitRosterWaits(t, served, &calls, 1)
			if row.blockedStore {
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
			if !core.RouteRosterSentForTest(core.RosterFetchRosterForTest(early)).Before(observed) {
				t.Fatalf("the early fetch was sent at %s, want before the expired reader's observation at %s", core.RouteRosterSentForTest(core.RosterFetchRosterForTest(early)), observed)
			}
			requireStoredSession(t, served, "ses-sre", core.RouteRosterSentForTest(core.RosterFetchRosterForTest(early)))
		})
	}
}

func TestAReadThatJoinsAFreshEarlyFetchTakesItsAnswer(t *testing.T) {
	t.Parallel()
	served, calls, release := heldRosterServer(t)
	served.Rosters.Ttl = aheadTTL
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

func forgetBuiltRoster(served *api.ServerForTest) {
	core.RosterCacheForgetForTest(&served.Rosters)
}

func TestTheAskReadsAnswerWhileALockHoldsTheStorageOfTheListenersAnswer(t *testing.T) {
	t.Parallel()
	seeder, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour})
	issue := apitest.RoutedIssueKey(t, seeder, "role:sre")
	ask := testserver.OpenAskAs(t, seeder, issue, "s1", "Routed question?")
	if _, err := database.Pool.Exec(t.Context(), `
		insert into route_roster (answered, sessions, sent_at, expires_at)
		values (true, '[]', now() - interval '2 minutes', now() - interval '1 minute')
	`); err != nil {
		t.Fatalf("store an expired listener answer: %v", err)
	}
	lifetime, shutdown := context.WithCancel(t.Context())
	defer shutdown()
	listenerURL, calls, answer := apitest.HeldRosterListener(t)
	handler, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		Store: database, Settle: time.Hour, EnvoyURL: listenerURL, Clock: clocktest.Held(), Lifetime: lifetime,
	})
	served.Rosters.Ttl = apitest.PastTheRun
	const lockTheRow = `select 1 from route_roster for update`
	release := apitest.HoldLock(t, database, lockTheRow)
	requireOneStorageHeld := func(after string) {
		t.Helper()
		testwait.Until(t, "one storage of a listener answer to wait for the lock "+after+" (the sessions waiting)", func() (int, bool) {
			waiting := apitest.LockWaiters(t, database)
			return waiting, waiting == 1
		})
	}
	start := func(target string) <-chan string {
		body := make(chan string, 1)
		go func() {
			body <- apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "alice").Body.String()
		}()
		return body
	}
	requireLive := func(target string, body <-chan string) {
		t.Helper()
		if got := testwait.Receive(t, "GET "+target+" to answer while a lock holds the storage of the listener's answer", body); !strings.Contains(got, `"route_status":"live"`) {
			t.Errorf("GET %s answers no live route: %s", target, got)
		}
	}

	targets := append([]string{
		"/api/v2/me/inbox", "/api/v1/asks/" + ask, "/api/v2/asks/" + ask + "?include=thread",
		"/api/v1/issues/" + issue + "/asks?thread=1", "/api/v2/issues/" + issue + "/asks?include=thread",
	}, apitest.RoutedListTargets...)
	bodies := make([]<-chan string, len(targets))
	for index, target := range targets {
		bodies[index] = start(target)
	}
	apitest.AwaitCalls(t, calls, 1)
	awaitRosterWaits(t, served, calls, int32(len(targets)))
	answer()
	for index, target := range targets {
		requireLive(target, bodies[index])
	}
	requireOneStorageHeld("once the reads answered")
	requireLive(targets[0], start(targets[0]))
	if got := calls.Load(); got != 1 {
		t.Fatalf("%d reads inside the TTL made %d listener calls, want 1", len(targets)+1, got)
	}

	forgetBuiltRoster(served)
	requireLive(targets[0], start(targets[0]))
	if got := calls.Load(); got != 2 {
		t.Fatalf("a read past the first answer made %d listener calls in all, want 2", got)
	}
	requireOneStorageHeld("after a second answer")

	release()
	testwait.Returns(t, "the storage to end once the lock is released", served.ReadWorkers.Wait)
	other, _ := secondRouteStatusServer(t, served)
	if got := apitest.DetailReach(t, other, issue); got != "live ses-sre" || calls.Load() != 2 {
		t.Fatalf("another server reads %s with %d listener calls in all, want the stored live ses-sre with 2", got, calls.Load())
	}

	testserver.ExpireStoredRoster(t, served)
	forgetBuiltRoster(served)
	apitest.HoldLock(t, database, lockTheRow)
	requireLive(targets[0], start(targets[0]))
	requireOneStorageHeld("before the shutdown")
	if !apitest.WorkRunning(&served.Detached) {
		t.Fatal("the storage of a listener answer is no part of the server's background work")
	}
	shutdown()
	testwait.Returns(t, "the shutdown to end the storage that the lock holds", served.Detached.Wait)
}

func startRosterRequest(t *testing.T, handler http.Handler, ctx context.Context, target string) <-chan *httptest.ResponseRecorder {
	t.Helper()
	request := apitest.NewDispatchRequest(t, http.MethodGet, target, nil, "alice").WithContext(ctx)
	answer := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		answer <- response
	}()
	return answer
}

func requireRosterReadersWaiting(t *testing.T, served *api.ServerForTest, want int32, answers ...<-chan *httptest.ResponseRecorder) {
	t.Helper()
	testwait.Until(t, "the agents reads to wait for roster storage (the reads waiting)", func() (int32, bool) {
		for _, answer := range answers {
			select {
			case response := <-answer:
				t.Fatalf("an agents read answered before storage: status %d: %s", response.Code, response.Body.String())
			default:
			}
		}
		waiting := core.RosterCacheWaitingForTest(&served.Rosters).Load()
		return waiting, waiting == want
	})
}

func requireWholeRoster(t *testing.T, response *httptest.ResponseRecorder, want string) {
	t.Helper()
	if response.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/agents: status %d: %s", response.Code, response.Body.String())
	}
	sessions := apitest.DecodeBody[[]envoy.Session](t, response)
	if len(sessions) != 1 || sessions[0].SessionID != want {
		t.Fatalf("GET /api/v1/agents lists %+v, want only %s", sessions, want)
	}
}

func TestAgentsReadsBeforeAndAfterTheListenerAnswerWaitForItsStorage(t *testing.T) {
	t.Parallel()
	listenerURL, calls, releaseListener := apitest.HeldRosterListener(t)
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		EnvoyURL: listenerURL, Clock: clocktest.Held(), Settle: time.Hour,
	})
	served.Rosters.Ttl = apitest.PastTheRun
	seedStoredAnswer(t, served, -time.Second)
	releaseStore := apitest.HoldLock(t, database, `select 1 from route_roster for update`)
	early := startRosterRequest(t, handler, t.Context(), "/api/v1/agents")
	apitest.AwaitCalls(t, calls, 1)
	requireRosterReadersWaiting(t, served, 1, early)
	state := make(chan rosterRead, 1)
	go func() {
		roster, err := core.QueuedRouteRosterFinishForTest(core.ServerSendRouteRosterForTest(served.Server, t.Context()), t.Context(), served.Server, false)
		state <- rosterRead{roster, err}
	}()
	awaitRosterWaits(t, served, calls, 2)
	releaseListener()
	if got := sreReach(receiveRoster(t, "the live listener answer before its storage", state)); got != "live ses-sre" {
		t.Fatalf("the state read answered %s, want live ses-sre", got)
	}
	testwait.Until(t, "one roster store to wait on the row lock", func() (int, bool) {
		waiting := apitest.LockWaiters(t, database)
		return waiting, waiting == 1
	})
	late := startRosterRequest(t, handler, t.Context(), "/api/v1/agents")
	cancelCtx, cancel := context.WithCancel(t.Context())
	defer cancel()
	canceled := startRosterRequest(t, handler, cancelCtx, "/api/v1/agents")
	requireRosterReadersWaiting(t, served, 3, early, late, canceled)
	cancel()
	response := testwait.Receive(t, "the canceled agents read", canceled)
	if response.Code == http.StatusOK {
		t.Fatalf("a canceled read answered before storage: %s", response.Body.String())
	}
	requireRosterReadersWaiting(t, served, 2, early, late)
	releaseStore()
	requireWholeRoster(t, testwait.Receive(t, "the read that joined before the answer", early), "ses-sre")
	requireWholeRoster(t, testwait.Receive(t, "the read that joined after the answer", late), "ses-sre")
	if got := calls.Load(); got != 1 {
		t.Fatalf("the listener saw %d calls, want 1", got)
	}
}

func TestAReadThatJoinsStorageReturnsBeforeTheNextSlowStore(t *testing.T) {
	t.Parallel()
	for _, fails := range []bool{false, true} {
		for _, staleQueued := range []bool{false, true} {
			name := "an answer valid when the read asked"
			if staleQueued {
				name = "a queued answer expired before the read asked"
			}
			if fails {
				name += "/the listener is refilling"
			} else {
				name += "/the listener answers"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				fake := clocktest.Held()
				var calls atomic.Int32
				listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.URL.Path != "/v1/sessions" {
						http.NotFound(w, r)
						return
					}
					call := calls.Add(1)
					if fails {
						testserver.AnswerListRefilling(w, fmt.Sprint(call))
						return
					}
					_, _ = fmt.Fprintf(w, `[{"session_id":"ses-%d","title":"worker","roles":["sre"]}]`, call)
				}))
				testcleanup.Add(t, listener.Close)
				database := storetest.Open(t)
				recheck := storetest.NewStatementGate()
				_, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
					Store: database, EnvoyURL: listener.URL, Clock: fake, Settle: time.Hour,
					Tracer: recheck,
				})
				served.Rosters.Ttl, served.Rosters.SilenceTTL = time.Nanosecond, time.Nanosecond
				seedStoredAnswer(t, served, -time.Second)
				apitest.SeedExec(t, database, "hold each successor store on its own lock", `
					create function hold_roster_successor() returns trigger language plpgsql as $$
					declare
						answer text := coalesce(new.sessions->0->>'session_id', 'ses-' || new.retry_after);
					begin
						if answer <> 'ses-1' then
							perform pg_advisory_xact_lock(hashtext('held-roster-' || answer));
						end if;
						return new;
					end $$;
					create trigger hold_roster_successor before insert on route_roster
					for each row execute function hold_roster_successor()`)
				releaseFirst := apitest.HoldLock(t, database, `select 1 from route_roster for update`)
				holdSuccessor := func(round int) func() {
					return apitest.HoldLock(t, database, `select pg_advisory_xact_lock(hashtext($1))`, fmt.Sprintf("held-roster-ses-%d", round))
				}
				releaseSecond := holdSuccessor(2)
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				requireRound := func(what string, roster core.RouteRosterForTest, err error, round int) {
					t.Helper()
					if fails {
						if err != nil || roster.Answered || roster.Reason != model.RouteReasonRefilling || roster.RetryAfter != fmt.Sprint(round) {
							t.Fatalf("%s answered %s with reason %q and Retry-After %q (%v), want the refilling answer of call %d", what, sreReach(roster), roster.Reason, roster.RetryAfter, err, round)
						}
					} else if err != nil || sreReach(roster) != fmt.Sprintf("live ses-%d", round) {
						t.Fatalf("%s answered %s (%v), want live ses-%d", what, sreReach(roster), err, round)
					}
				}
				state := func(round int) {
					t.Helper()
					roster, err := core.QueuedRouteRosterFinishForTest(core.ServerSendRouteRosterForTest(served.Server, ctx), ctx, served.Server, false)
					requireRound(fmt.Sprintf("state read %d", round), roster, err, round)
				}
				awaitOneStore := func() {
					t.Helper()
					testwait.Until(t, "one roster store to wait on its database lock", func() (int, bool) {
						waiting := apitest.LockWaiters(t, database)
						return waiting, waiting == 1
					})
				}
				answers := make(chan rosterRead, 1)
				awaitTheReadWaiting := func() {
					t.Helper()
					testwait.Until(t, "the read to wait for roster storage (the reads waiting)", func() (int32, bool) {
						select {
						case early := <-answers:
							t.Fatalf("the read answered %s (%v) before storage", sreReach(early.roster), early.err)
						default:
						}
						waiting := core.RosterCacheWaitingForTest(&served.Rosters).Load()
						return waiting, waiting == 1
					})
				}
				finish := func(asked *core.QueuedRouteRosterForTest) {
					ended := make(chan struct{})
					go func() {
						defer close(ended)
						roster, err := core.QueuedRouteRosterFinishForTest(asked, ctx, served.Server, true)
						answers <- rosterRead{roster: roster, err: err}
					}()
					testcleanup.Add(t, func() {
						cancel()
						testwait.ReceiveInCleanup(t, "the read to stop", ended)
					})
					awaitTheReadWaiting()
				}
				asked := core.ServerSendRouteRosterForTest(served.Server, ctx)
				state(1)
				awaitOneStore()
				if !staleQueued {
					finish(asked)
				}
				fake.Advance(2 * core.RouteRosterTTL)
				state(2)
				first, second := core.RosterCacheStorageForTest(&served.Rosters)
				if first == nil || second == nil {
					t.Fatal("the listener's first two answers are not waiting on the active and successor stores")
				}
				if staleQueued {
					testwait.Until(t, "the queued answer to expire before the read asks", func() (time.Time, bool) {
						now := testserver.DatabaseNow(t, database.Pool)
						return now, now.After(core.RouteRosterSentForTest(core.RosterStorageRosterForTest(second)).Add(served.Rosters.Ttl))
					})
					finish(core.ServerSendRouteRosterForTest(served.Server, ctx))
				}
				reread := make(chan struct{}, 1)
				watchRecheck := func() {
					recheck.Arm(func(data pgx.TraceQueryStartData) bool {
						return data.SQL == core.RouteRosterQueryForTest
					}, func(context.Context, *pgx.Conn) {
						reread <- struct{}{}
					})
				}
				if !staleQueued {
					watchRecheck()
				}
				releaseFirst()
				testwait.Receive(t, "the first slow store to finish", core.RosterStorageStoredForTest(first))
				awaitOneStore()
				wantRound, wantCalls := 1, int32(2)
				next, releaseNext := second, releaseSecond
				if staleQueued {
					releaseThird := holdSuccessor(3)
					state(3)
					_, third := core.RosterCacheStorageForTest(&served.Rosters)
					if third == nil {
						t.Fatal("the third listener answer is not queued behind the second store")
					}
					watchRecheck()
					fake.Advance(2 * core.RouteRosterTTL)
					releaseSecond()
					testwait.Receive(t, "the expired queued answer's store to finish", core.RosterStorageStoredForTest(second))
					select {
					case early := <-answers:
						t.Fatalf("the read returned %s (%v), the answer that had expired before it asked", sreReach(early.roster), early.err)
					default:
					}
					awaitOneStore()
					testwait.Receive(t, "the read to reread after its expired queued answer", reread)
					awaitTheReadWaiting()
					releaseFourth := holdSuccessor(4)
					state(4)
					_, fourth := core.RosterCacheStorageForTest(&served.Rosters)
					if fourth == nil {
						t.Fatal("the fourth listener answer is not queued behind the read's second store")
					}
					watchRecheck()
					fake.Advance(2 * core.RouteRosterTTL)
					releaseThird()
					testwait.Receive(t, "the read's second store to finish", core.RosterStorageStoredForTest(third))
					awaitOneStore()
					wantRound, wantCalls = 3, 4
					next, releaseNext = fourth, releaseFourth
				}
				fake.Advance(2 * core.RouteRosterTTL)
				var answer rosterRead
				testwait.Until(t, "the read to answer without another storage wait", func() (bool, bool) {
					select {
					case <-reread:
						cancel()
						testwait.Receive(t, "the read to stop after an unnecessary roster reread", answers)
						t.Fatalf("the read asked again for the expired stored answer after store %d instead of returning before the next slow store", wantRound)
					default:
					}
					select {
					case answer = <-answers:
						return true, true
					default:
						return false, false
					}
				})
				select {
				case <-core.RosterStorageStoredForTest(next):
					t.Fatal("the next store finished before the read answered")
				default:
				}
				requireRound("the read", answer.roster, answer.err, wantRound)
				releaseNext()
				awaitRosterStorage(t, served)
				if got := calls.Load(); got != wantCalls {
					t.Fatalf("the listener saw %d calls, want the state reads' %d and none from the read", got, wantCalls)
				}
			})
		}
	}
}

func TestQueuedRosterAnswersShareOneStoreAndReadersFollowTheNewest(t *testing.T) {
	t.Parallel()
	for _, ending := range []string{"stored", "refused", "shutdown"} {
		t.Run(ending, func(t *testing.T) {
			t.Parallel()
			var calls atomic.Int32
			listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/v1/sessions" {
					http.NotFound(w, r)
					return
				}
				_, _ = fmt.Fprintf(w, `[{"session_id":"ses-%d","title":"worker","roles":["sre"]}]`, calls.Add(1))
			}))
			testcleanup.Add(t, listener.Close)
			lifetime, shutdown := context.WithCancel(t.Context())
			defer shutdown()
			database := storetest.Open(t)
			statements := &storetest.SentStatements{}
			handler, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
				Store: storetest.SentStore(t, database, statements), EnvoyURL: listener.URL, Clock: clocktest.Held(), Settle: time.Hour, Lifetime: lifetime,
			})
			served.Rosters.Ttl = apitest.PastTheRun
			seedStoredAnswer(t, served, -time.Second)
			if ending == "refused" {
				apitest.SeedExec(t, database, "refuse the successor roster", `
					create function refuse_roster_successor() returns trigger language plpgsql as $$
					begin
						if new.sessions->0->>'session_id' <> 'ses-1' then
							raise exception 'the test refuses the successor roster';
						end if;
						return new;
					end $$;
					create trigger refuse_roster_successor before insert or update on route_roster
					for each row execute function refuse_roster_successor()`)
			}
			before := len(statements.Statements())
			release := apitest.HoldLock(t, database, `select 1 from route_roster for update`)
			state := func(want string) {
				t.Helper()
				roster, err := core.QueuedRouteRosterFinishForTest(core.ServerSendRouteRosterForTest(served.Server, t.Context()), t.Context(), served.Server, false)
				if err != nil || sreReach(roster) != "live "+want {
					t.Fatalf("state read: %s (%v), want live %s", sreReach(roster), err, want)
				}
			}
			state("ses-1")
			testwait.Until(t, "the first roster store to wait for its row", func() (int, bool) {
				waiting := apitest.LockWaiters(t, database)
				return waiting, waiting == 1
			})
			forgetBuiltRoster(served)
			state("ses-2")
			_, superseded := core.RosterCacheStorageForTest(&served.Rosters)
			first := startRosterRequest(t, handler, t.Context(), "/api/v1/agents")
			requireRosterReadersWaiting(t, served, 1, first)
			for next := 3; next <= 6; next++ {
				forgetBuiltRoster(served)
				state(fmt.Sprintf("ses-%d", next))
			}
			second := startRosterRequest(t, handler, t.Context(), "/api/v1/agents")
			if got := apitest.LockWaiters(t, database); got != 1 {
				t.Fatalf("%d roster stores hold PostgreSQL connections, want only 1", got)
			}
			select {
			case <-core.RosterStorageStoredForTest(superseded):
				t.Fatal("a superseded answer completed before its successor was stored")
			default:
			}
			requireRosterReadersWaiting(t, served, 2, first, second)
			if ending == "shutdown" {
				shutdown()
			} else {
				release()
			}
			testwait.Returns(t, "all roster storage work to end", served.Detached.Wait)
			testwait.Receive(t, "the superseded answer's storage to end", core.RosterStorageStoredForTest(superseded))
			requireWholeRoster(t, testwait.Receive(t, "the read behind the superseded answer", first), "ses-6")
			requireWholeRoster(t, testwait.Receive(t, "the read behind the newest answer", second), "ses-6")
			if got := calls.Load(); got != 6 {
				t.Fatalf("the listener saw %d calls, want 6, with none started by the reads that waited", got)
			}
			if ending != "shutdown" {
				stores := 0
				for _, statement := range statements.Statements()[before:] {
					if strings.Contains(statement.SQL, "insert into route_roster") {
						stores++
					}
				}
				if stores != 2 {
					t.Fatalf("six listener answers sent %d stores, want only the active and newest queued answers' 2", stores)
				}
			}
			if ending == "stored" {
				requireStoredSession(t, served, "ses-6", time.Time{})
			}
		})
	}
}

func TestAFailureTheStoreRefusesLeavesTheValidStoredAnswerAsTheProcessCopy(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	gate := make(chan struct{})
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/sessions" {
			http.NotFound(w, r)
			return
		}
		calls.Add(1)
		<-gate
		http.Error(w, "listener restarting", http.StatusServiceUnavailable)
	}))
	var once sync.Once
	release := func() { once.Do(func() { close(gate) }) }
	testcleanup.Add(t, listener.Close)
	testcleanup.Add(t, release)
	_, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{EnvoyURL: listener.URL, Clock: clocktest.Held()})
	served.Rosters.Ttl, served.Rosters.SilenceTTL = apitest.PastTheRun, apitest.PastTheRun
	seedStoredAnswer(t, served, -time.Second)
	_, answerSent := storedRosterAnswer(t, served)
	waiting := startRosterRead(served)
	apitest.AwaitCalls(t, &calls, 1)
	storedRosterExpiresIn(t, served, apitest.PastTheRun)
	release()
	if got := sreReach(receiveRoster(t, "the read whose fetch failed while the stored answer became valid", waiting)); got != "live ses-old" {
		t.Fatalf("the read answered %s, want the valid stored answer's live ses-old", got)
	}
	if kept := builtRouteRoster(served); !kept.Answered || !core.RouteRosterSentForTest(kept).Equal(answerSent) {
		t.Fatalf("the process keeps the answer sent at %s (answered %t), want the stored one sent at %s: each read would decode the stored sessions again", core.RouteRosterSentForTest(kept), kept.Answered, answerSent)
	}
	if got := sreReach(readRoster(t, served, t.Context())); got != "live ses-old" {
		t.Fatalf("the next read answered %s, want the stored live ses-old", got)
	}
	if answered, sent := storedRosterAnswer(t, served); !answered || !sent.Equal(answerSent) {
		t.Fatalf("the row holds answered=%t sent at %s, want the valid answer sent at %s", answered, sent, answerSent)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("the listener saw %d calls, want 1", got)
	}
}

func startStateRead(served *api.ServerForTest) <-chan rosterRead {
	answer := make(chan rosterRead, 1)
	go func() {
		roster, err := core.QueuedRouteRosterFinishForTest(core.ServerSendRouteRosterForTest(served.Server, context.Background()), context.Background(), served.Server, false)
		answer <- rosterRead{roster: roster, err: err}
	}()
	return answer
}

func stateReach(t *testing.T, served *api.ServerForTest) string {
	t.Helper()
	return sreReach(receiveRoster(t, "a state read to answer", startStateRead(served)))
}

func awaitRosterStorage(t *testing.T, served *api.ServerForTest) {
	t.Helper()
	testwait.Returns(t, "the storage of the listener's answers to end", served.ReadWorkers.Wait)
}

func refuseRosterStores(t *testing.T, served *api.ServerForTest) {
	t.Helper()
	apitest.SeedExec(t, served.Deps.Store, "refuse each store of a listener answer", `
		create function refuse_roster_store() returns trigger language plpgsql as $$
		begin
			raise exception 'the test refuses to store a listener answer';
		end $$;
		create trigger refuse_roster_store before insert on route_roster
		for each row execute function refuse_roster_store()`)
}

func rosterStatementsSince(sent *storetest.SentStatements, from int) []string {
	var statements []string
	for _, statement := range sent.StatementsSince(from) {
		if strings.Contains(statement.SQL, "route_roster") {
			statements = append(statements, statement.SQL)
		}
	}
	return statements
}

func TestAStateReadThatJoinsAFetchAheadReadsTheStoredAnswerOnce(t *testing.T) {
	t.Parallel()
	listenerURL, calls, release := apitest.HeldRosterListener(t)
	sent := &storetest.SentStatements{}
	_, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		Store: storetest.SentStore(t, storetest.Open(t), sent), EnvoyURL: listenerURL, Clock: clocktest.Held(),
	})
	served.Rosters.Ttl = aheadTTL
	seedStoredAnswer(t, served, withinTheLead)
	setLastFetch(served, aheadFetch)
	if got := stateReach(t, served); got != "live ses-old" {
		t.Fatalf("the state read within the lead read %s, want the stored answer's live ses-old", got)
	}
	apitest.AwaitCalls(t, calls, 1)
	if early := rosterFetchInFlight(served); early == nil || core.RosterFetchAheadForTest(early).IsZero() {
		t.Fatal("no fetch ahead is in flight while the listener holds a call, want the one the state read within the lead started")
	}
	testserver.ExpireStoredRoster(t, served)
	before := sent.StatementCount()
	joined := startStateRead(served)
	awaitRosterWaits(t, served, calls, 1)
	release()
	if got := sreReach(receiveRoster(t, "the state read that joined the fetch ahead to answer", joined)); got != "live ses-sre" {
		t.Fatalf("the state read that joined the fetch ahead read %s, want that fetch's live ses-sre", got)
	}
	awaitRosterStorage(t, served)
	if got, want := rosterStatementsSince(sent, before), []string{core.RouteRosterQueryForTest, core.StoreRouteRosterQueryForTest}; !slices.Equal(got, want) {
		t.Errorf("the state read and the fetch ahead it joined sent %q, want the read's one query and the fetch's store", got)
	}
	if got := calls.Load(); got != 1 {
		t.Errorf("the listener saw %d calls, want the fetch ahead's 1", got)
	}
}

func TestAStateReadTakesTheAnswerStoredAfterItsQueryWithNoStatementOrCall(t *testing.T) {
	t.Parallel()
	roster := &apitest.FakeRoster{}
	roster.Set("ses-sre", "sre")
	sent := &storetest.SentStatements{}
	_, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		Store: storetest.SentStore(t, storetest.Open(t), sent), EnvoyURL: testserver.RosterListenerURL(t, roster), Clock: clocktest.Held(),
	})
	served.Rosters.Ttl = apitest.PastTheRun
	seedStoredAnswer(t, served, -time.Second)
	read := core.ServerSendRouteRosterForTest(served.Server, t.Context())
	current := readRoster(t, served, t.Context())
	awaitRosterStorage(t, served)
	if got := sreReach(current); got != "live ses-sre" {
		t.Fatalf("the read that asked the listener behind the queued one read %s, want live ses-sre", got)
	}
	before := sent.StatementCount()
	got, err := core.QueuedRouteRosterFinishForTest(read, t.Context(), served.Server, false)
	if err != nil || sreReach(got) != "live ses-sre" || !core.RouteRosterSentForTest(got).Equal(core.RouteRosterSentForTest(current)) {
		t.Fatalf("the queued state read answered %s sent at %s (%v), want the live ses-sre stored after its query, sent at %s", sreReach(got), core.RouteRosterSentForTest(got), err, core.RouteRosterSentForTest(current))
	}
	awaitRosterStorage(t, served)
	if statements := rosterStatementsSince(sent, before); len(statements) != 0 {
		t.Errorf("the queued state read sent %q after its query, want no statement: the process holds the answer", statements)
	}
	if calls := roster.Lookups.Load(); calls != 1 {
		t.Errorf("the listener saw %d calls, want 1", calls)
	}
}

func TestAnUnstoredFailureLeavesStateReadsTheUnstoredAnswerThatHolds(t *testing.T) {
	t.Parallel()
	for _, kept := range []struct {
		name string
		ttl  time.Duration
		want string
	}{
		{"the answer still holds", apitest.PastTheRun, "live ses-sre"},
		{"the answer has expired", 0, "unknown null"},
	} {
		t.Run(kept.name, func(t *testing.T) {
			t.Parallel()
			roster := &apitest.FakeRoster{}
			roster.Set("ses-sre", "sre")
			_, _, served := testserver.CachedRouteStatusServer(t, roster)
			served.Rosters.Ttl, served.Rosters.SilenceTTL = apitest.PastTheRun, apitest.PastTheRun
			seedStoredAnswer(t, served, -time.Second)
			refuseRosterStores(t, served)
			if got := stateReach(t, served); got != "live ses-sre" {
				t.Fatalf("the first state read answered %s, want the listener's live ses-sre", got)
			}
			awaitRosterStorage(t, served)
			roster.Down.Store(true)
			served.Rosters.Ttl = kept.ttl
			if failed := readRoster(t, served, t.Context()); failed.Answered || failed.Err == nil {
				t.Fatalf("the agents read with the listener down answered a roster (error %v), want its own call's failure", failed.Err)
			}
			awaitRosterStorage(t, served)
			if got := stateReach(t, served); got != kept.want {
				t.Errorf("a state read after the failure answered %s, want %s", got, kept.want)
			}
			awaitRosterStorage(t, served)
			if calls := roster.Lookups.Load(); calls != 2 {
				t.Errorf("the listener saw %d calls, want 2: the first state read's and the agents read's", calls)
			}
		})
	}
}

func TestAStateReadTakesNoAnswerThatExpiredAfterItsQuery(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name            string
		stored, expired bool
		want            string
		wantCalls       int32
	}{
		{"an unstored answer that still holds", false, false, "live ses-sre", 1},
		{"an unstored answer that has expired", false, true, "no_holder null", 2},
		{"a stored answer that still holds", true, false, "live ses-sre", 1},
		{"a stored answer that has expired", true, true, "no_holder null", 2},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			fake := clocktest.Held()
			roster := &apitest.FakeRoster{}
			roster.Set("ses-sre", "sre")
			_, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{EnvoyURL: testserver.RosterListenerURL(t, roster), Clock: fake})
			served.Rosters.Ttl = apitest.PastTheRun
			seedStoredAnswer(t, served, -time.Second)
			if !row.stored {
				refuseRosterStores(t, served)
			}
			held := core.ServerSendRouteRosterForTest(served.Server, t.Context())
			if got := stateReach(t, served); got != "live ses-sre" {
				t.Fatalf("the state read behind the held one answered %s, want the listener's live ses-sre", got)
			}
			awaitRosterStorage(t, served)
			roster.End("ses-sre")
			if row.expired {
				fake.Advance(2 * served.Rosters.Ttl)
				testserver.ExpireStoredRoster(t, served)
			}
			got, err := core.QueuedRouteRosterFinishForTest(held, t.Context(), served.Server, false)
			if err != nil || sreReach(got) != row.want {
				t.Errorf("the held state read answered %s (%v), want %s", sreReach(got), err, row.want)
			}
			awaitRosterStorage(t, served)
			if calls := roster.Lookups.Load(); calls != row.wantCalls {
				t.Errorf("the listener saw %d calls, want %d", calls, row.wantCalls)
			}
		})
	}
}

func TestAFetchAheadIsStoredAsSentAtTheClockItsReadSaw(t *testing.T) {
	t.Parallel()
	for name, awaitStorage := range map[string]bool{"a state read": false, "a read that waits for storage": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			served, calls, release := heldRosterServer(t)
			served.Rosters.Ttl = aheadTTL
			answerSent := testserver.DatabaseNow(t, served.Deps.Store.Pool).Add(-time.Hour)
			core.ServerStoreRouteRosterForTest(served.Server, t.Context(), answerSent, core.BuildRouteRosterForTest([]envoy.Session{
				{SessionID: "ses-old", Title: "worker", Roles: []string{"sre"}, State: envoy.StateLive},
			}))
			storedRosterExpiresIn(t, served, withinTheLead)
			setLastFetch(served, aheadFetch)
			read := core.ServerSendRouteRosterForTest(served.Server, t.Context())
			if !core.QueuedRouteRosterSentForTest(read).Equal(answerSent) {
				t.Fatalf("the read saw an answer sent at %s, want the seeded one sent at %s", core.QueuedRouteRosterSentForTest(read), answerSent)
			}
			saw := answerSent.Add(time.Minute)
			core.QueuedRouteRosterSetNowForTest(read, saw)
			got, err := core.QueuedRouteRosterFinishForTest(read, t.Context(), served.Server, awaitStorage)
			if err != nil || sreReach(got) != "live ses-old" {
				t.Fatalf("the read within the lead answered %s (%v), want the stored answer's live ses-old", sreReach(got), err)
			}
			apitest.AwaitCalls(t, calls, 1)
			early := rosterFetchInFlight(served)
			if early == nil || !core.RosterFetchAheadForTest(early).Equal(answerSent) {
				t.Fatal("no fetch ahead of the seeded answer's expiry is in flight while the listener holds a call")
			}
			release()
			testwait.Receive(t, "the fetch ahead to be stored once the listener answered", core.RosterFetchStoredForTest(early))
			if sent, _ := storedRosterTimes(t, served); !sent.Equal(saw) {
				t.Fatalf("the fetch ahead is stored as sent at %s, want exactly %s, the database's clock its read saw", sent, saw)
			}
		})
	}
}

func TestAStateReadTakesTheNewestAnswerTheProcessHolds(t *testing.T) {
	t.Parallel()
	t.Run("before the read waits", func(t *testing.T) {
		t.Parallel()
		roster := &apitest.FakeRoster{}
		roster.Set("ses-sre", "sre")
		_, _, served := testserver.CachedRouteStatusServer(t, roster)
		served.Rosters.Ttl = apitest.PastTheRun
		seedStoredAnswer(t, served, -time.Second)
		refuseRosterStores(t, served)
		held := core.ServerSendRouteRosterForTest(served.Server, t.Context())
		if got := stateReach(t, served); got != "live ses-sre" {
			t.Fatalf("the state read behind the held one answered %s, want the listener's live ses-sre", got)
		}
		awaitRosterStorage(t, served)
		apitest.SeedExec(t, served.Deps.Store, "store listener answers again", `drop trigger refuse_roster_store on route_roster`)
		newest := testserver.DatabaseNow(t, served.Deps.Store.Pool)
		if _, stored := core.ServerStoreRouteRosterForTest(served.Server, t.Context(), newest, core.BuildRouteRosterForTest([]envoy.Session{
			{SessionID: "ses-new", Title: "worker", Roles: []string{"sre"}, State: envoy.StateLive},
		})); !stored {
			t.Fatal("the store refused the newer answer, want it stored beside the older unstored one")
		}
		got, err := core.QueuedRouteRosterFinishForTest(held, t.Context(), served.Server, false)
		if err != nil || sreReach(got) != "live ses-new" || !core.RouteRosterSentForTest(got).Equal(newest) {
			t.Errorf("the held state read answered %s sent at %s (%v), want the newest answer's live ses-new, sent at %s", sreReach(got), core.RouteRosterSentForTest(got), err, newest)
		}
		awaitRosterStorage(t, served)
		if calls := roster.Lookups.Load(); calls != 1 {
			t.Errorf("the listener saw %d calls, want the first state read's 1", calls)
		}
	})
	for _, row := range []struct {
		name    string
		fails   bool
		expires bool
		want    string
	}{
		{"while the ordinary fetch waits", false, false, "live ses-new"},
		{"while the ordinary fetch that fails waits", true, false, "live ses-new"},
		{"the newer answer expires while the ordinary fetch waits", false, true, "live ses-own"},
		{"the newer answer expires while the ordinary fetch that fails waits", true, true, "unknown null"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			fake := clocktest.Held()
			var calls atomic.Int32
			gate := make(chan struct{})
			var once sync.Once
			release := func() { once.Do(func() { close(gate) }) }
			listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/v1/sessions" {
					http.NotFound(w, r)
					return
				}
				calls.Add(1)
				<-gate
				if row.fails {
					http.Error(w, "the listener is restarting", http.StatusServiceUnavailable)
					return
				}
				_, _ = w.Write([]byte(`[{"session_id":"ses-own","title":"worker","roles":["sre"]}]`))
			}))
			testcleanup.Add(t, listener.Close)
			testcleanup.Add(t, release)
			_, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
				EnvoyURL: listener.URL, Clock: fake, EnvoyTimeout: 4 * apitest.PastTheRun,
			})
			*core.RosterCacheTimeoutForTest(&served.Rosters) = 4 * apitest.PastTheRun
			served.Rosters.Ttl = apitest.PastTheRun
			seedStoredAnswer(t, served, -time.Second)
			start := func() <-chan rosterRead {
				ctx, cancel := context.WithCancel(t.Context())
				answer := make(chan rosterRead, 1)
				done := make(chan struct{})
				go func() {
					defer close(done)
					roster, err := core.QueuedRouteRosterFinishForTest(core.ServerSendRouteRosterForTest(served.Server, ctx), ctx, served.Server, false)
					answer <- rosterRead{roster: roster, err: err}
				}()
				testcleanup.Add(t, func() {
					cancel()
					release()
					testwait.ReceiveInCleanup(t, "the state read to stop", done)
				})
				return answer
			}
			first := start()
			apitest.AwaitCalls(t, &calls, 1)
			joined := start()
			awaitRosterWaits(t, served, &calls, 2)
			_, other := secondRouteStatusServer(t, served)
			storeAnswer(t, other, core.BuildRouteRosterForTest([]envoy.Session{
				{SessionID: "ses-new", Title: "worker", Roles: []string{"sre"}, State: envoy.StateLive},
			}), apitest.PastTheRun)
			newest := core.RouteRosterSentForTest(builtRouteRoster(other))
			if got := stateReach(t, served); got != "live ses-new" {
				t.Fatalf("the concurrent state read answered %s, want the newer stored answer's live ses-new", got)
			}
			if row.expires {
				fake.Advance(2 * served.Rosters.Ttl)
			}
			release()
			for name, answer := range map[string]<-chan rosterRead{"the fetch's starter": first, "the fetch's joiner": joined} {
				got := receiveRoster(t, name+" to choose the newest valid answer after its ordinary fetch", answer)
				if sreReach(got) != row.want {
					t.Errorf("%s answered %s sent at %s (listener error %v), want %s", name, sreReach(got), core.RouteRosterSentForTest(got), got.Err, row.want)
				}
				if !row.expires && !core.RouteRosterSentForTest(got).Equal(newest) {
					t.Errorf("%s answered the roster sent at %s, want the newer valid answer sent at %s", name, core.RouteRosterSentForTest(got), newest)
				}
			}
			awaitRosterStorage(t, served)
			if got := calls.Load(); got != 1 {
				t.Errorf("the listener saw %d calls, want the one ordinary fetch", got)
			}
		})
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
	for _, row := range []struct {
		name       string
		fails      bool
		calls      int32
		statements []string
	}{
		{
			name: "the early fetch answers", calls: 1,
			statements: []string{core.RouteRosterStateQueryForTest, core.StoreRouteRosterQueryForTest},
		},
		{
			name: "the early fetch fails and the page's own answers", fails: true, calls: 2,
			statements: []string{
				core.RouteRosterStateQueryForTest, core.RouteRosterStateQueryForTest,
				core.RouteRosterStateQueryForTest, core.StoreRouteRosterQueryForTest,
			},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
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
					if row.fails {
						http.Error(w, "listener restarting", http.StatusServiceUnavailable)
						return
					}
				}
				_, _ = w.Write([]byte(`[{"session_id":"ses-sre","title":"worker","roles":["sre"]}]`))
			}))
			var once sync.Once
			release := func() { once.Do(func() { close(gate) }) }
			testcleanup.Add(t, listener.Close)
			testcleanup.Add(t, release)
			sent := &storetest.SentStatements{}
			handler, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
				Store: storetest.SentStore(t, storetest.Open(t), sent), EnvoyURL: listener.URL, Clock: clocktest.Held(),
			})
			served.Rosters.Ttl = aheadTTL
			seedStoredAnswer(t, served, withinTheLead)
			setLastFetch(served, aheadFetch)
			page := func() *httptest.ResponseRecorder {
				return apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/agents", nil, "alice")
			}
			requireAgentsPage(t, page(), "within the lead", "ses-old")
			apitest.AwaitCalls(t, &calls, 1)
			testserver.ExpireStoredRoster(t, served)
			before := sent.StatementCount()
			joined := make(chan *httptest.ResponseRecorder, 1)
			go func() { joined <- page() }()
			awaitRosterWaits(t, served, &calls, 1)
			release()
			requireAgentsPage(t, testwait.Receive(t, "the page that joined the early fetch to answer", joined), "past the early fetch", "ses-sre")
			if got := calls.Load(); got != row.calls {
				t.Fatalf("the listener saw %d calls, want %d", got, row.calls)
			}
			if got := rosterStatementsSince(sent, before); !slices.Equal(got, row.statements) {
				t.Errorf("the page that joined the early fetch and the fetches it waited on sent %q, want %q: no read of the stored answer's sessions", got, row.statements)
			}
		})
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
	if again := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/agents", nil, "alice"); again.Code != first.Code || again.Body.String() != first.Body.String() {
		t.Errorf("GET /api/v2/agents after the failed call: status %d: %s, want the first page's %s", again.Code, again.Body.String(), first.Body.String())
	}
	v1 := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/agents", nil, "alice")
	if got, want := apitest.DecodeBody[apitest.RefusalAnswer](t, v1), apitest.DecodeBody[apitest.RefusalAnswer](t, first); v1.Code != first.Code || got != want {
		t.Errorf("GET /api/v1/agents after the failed call: status %d with %+v, want the first page's %d with %+v", v1.Code, got, first.Code, want)
	}
	if got := roster.Lookups.Load(); got != 1 {
		t.Errorf("the listener saw %d calls, want 1 inside its silence window", got)
	}
}
