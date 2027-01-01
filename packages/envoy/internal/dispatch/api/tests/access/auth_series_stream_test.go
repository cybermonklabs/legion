//go:build testhooks

package access_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/cipheroauth"
	"github.com/cybermonklabs/legion/packages/envoy/ciphertoken"
	"github.com/cybermonklabs/legion/packages/envoy/ciphertoken/ciphertokentest"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/going"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/graph/graphkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/auth"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/identity"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/modeltest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/peoplestore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func newAuthSocketRig(t *testing.T, check time.Duration, fake *clocktest.Fake, registry *metrics.Registry, tracer pgx.QueryTracer, verifier ...func(*ciphertoken.Options)) *testserver.DocumentSocketTokenRig {
	t.Helper()
	database := storetest.Open(t)
	if tracer != nil {
		database = storetest.TracedStore(t, database, tracer)
	}
	rig := &testserver.DocumentSocketTokenRig{Sessions: peoplestore.NewPgSessionStore(database.Pool), Broker: ciphertokentest.NewStubBroker(t)}
	rig.Verifier = apitest.StubBrokerTokens(t, rig.Broker, append([]func(*ciphertoken.Options){func(o *ciphertoken.Options) { o.Now = fake.Now }}, verifier...)...)(database)
	person := identity.CookieIdentity{SigningKey: apitest.TestSigningKey, Sessions: rig.Sessions}
	rig.Logins = &apitest.CountedLogins{Identity: person}
	broker := events.NewBroker()
	documents := docs.New(docs.Deps{Store: database, Events: broker, Identity: person, Settle: time.Hour})
	testcleanup.Add(t, func() { _ = documents.Shutdown(context.Background()) })
	deps, err := api.NewDeps(api.DepsInput{
		Store: database, Identity: rig.Logins, AgentTokens: apitest.SharedAgentTokens(t, "agent-token"),
		ServerURL: apitest.TestServerURL, Docs: documents, Events: broker, BrokerTokens: rig.Verifier, CredentialCheck: check, Clock: fake,
		Metrics: registry,
	})
	if err != nil {
		t.Fatalf("new API dependencies: %v", err)
	}
	deps.LiveSocketClock = clocktest.Held()
	deps.LiveSocketPingClock = clocktest.Held()
	mux := http.NewServeMux()
	rig.Served = api.RegisterForTest(mux, t.Context(), deps)
	testcleanup.Add(t, func() { testserver.WaitBackgroundOf(t, rig.Served) })
	rig.Api = mux
	rig.Sockets = &apitest.ServedSockets{Finished: make(map[string]chan struct{})}
	rig.Server = httptest.NewServer(rig.Sockets.Serve(mux.ServeHTTP))
	testcleanup.Add(t, rig.Server.Close)

	apitest.SeedPeople(t, database, apitest.DocumentSocketPerson)
	generation, err := rig.Sessions.EnsureSession(context.Background(), apitest.DocumentSocketPerson)
	if err != nil {
		t.Fatalf("establish the session: %v", err)
	}
	if rig.Cookie, err = http.ParseSetCookie(auth.IssueSessionCookie(apitest.DocumentSocketPerson, generation, apitest.TestSigningKey, false)); err != nil {
		t.Fatalf("parse the session cookie: %v", err)
	}
	return rig
}

func TestASocketUpgradeIsTimedOnceAndItsChecksAreNot(t *testing.T) {
	t.Parallel()
	const check = 250 * time.Millisecond
	for _, socket := range []struct {
		name    string
		prepare func(*testing.T, *testserver.DocumentSocketTokenRig)
		open    func(*testing.T, *testserver.DocumentSocketTokenRig)
	}{
		{
			name:    "the live socket",
			prepare: func(*testing.T, *testserver.DocumentSocketTokenRig) {},
			open: func(t *testing.T, rig *testserver.DocumentSocketTokenRig) {
				testserver.OpenLiveSocketAt(t, gws.DefaultDialer, "ws"+strings.TrimPrefix(rig.Server.URL, "http")+core.LiveSocketPatternForTest+"?"+contracts.LiveSocketWebBuildParam+"=dev",
					http.Header{"Cookie": {rig.Cookie.Name + "=" + rig.Cookie.Value}})
			},
		},
		{
			name:    "the document socket",
			prepare: func(t *testing.T, rig *testserver.DocumentSocketTokenRig) { rig.CreateSpec(t) },
			open: func(t *testing.T, rig *testserver.DocumentSocketTokenRig) {
				rig.OpenDocument(t, rig.ArtifactID, true, nil)
			},
		},
	} {
		t.Run(socket.name, func(t *testing.T) {
			t.Parallel()
			registry := metrics.New()
			fake := clocktest.New(time.Now())
			opened := fake.Now()
			rig := newAuthSocketRig(t, check, fake, registry, nil)
			socket.prepare(t, rig)

			before := testserver.AuthCounts(t, registry)
			socket.open(t, rig)
			upgraded := testserver.AuthCounts(t, registry)
			upgradedSum := testserver.AuthSum(t, registry, core.AuthCookieForTest)
			testserver.RequireAuthMoved(t, socket.name+"'s upgrade", before, upgraded, map[core.AuthCredentialForTest]int64{core.AuthCookieForTest: 1})

			apitest.ResolvedThrough(t, fake, opened.Add(check), 20, check, rig.Logins)
			testserver.RequireAuthMoved(t, fmt.Sprintf("20 checks of %s", socket.name), upgraded, testserver.AuthCounts(t, registry), map[core.AuthCredentialForTest]int64{})
			if afterSum := testserver.AuthSum(t, registry, core.AuthCookieForTest); afterSum != upgradedSum {
				t.Errorf("20 checks of %s changed observed sum from %.6fs to %.6fs, want unchanged", socket.name, upgradedSum, afterSum)
			}
		})
	}
}

// A broker token's socket upgrade whose kept answer ended while it spent its proof waits for the
// broker's fresh answer (ciphertoken.Verifier.VerifyHeld), and its one observation holds that
// wait: the live socket's and the document socket's upgrade spends its proof while the server's
// clock moves half a check past the end of the answer its verification read (heldProofStore),
// then asks the broker again, and the broker holds that ask for half a second of the real clock,
// which authTime reads (slowIntrospectTransport). The upgrade is answered 101 and observed once,
// under broker_token, with at least that half second.
//
// Control: DecideBrokerToken ending its span before the verification (brokerTokenActor) runs
// leaves the held ask out of both upgrades' observations, and both subtests fail at the observed
// time.
func TestABrokerUpgradesFreshAskIsInItsObservedAuthTime(t *testing.T) {
	t.Parallel()
	const check, hold = time.Second, 500 * time.Millisecond
	for _, socket := range []struct {
		name     string
		document bool
	}{{"the live socket", false}, {"the document socket", true}} {
		t.Run(socket.name, func(t *testing.T) {
			t.Parallel()
			registry := metrics.New()
			fake := clocktest.New(time.Now())
			opened := fake.Now()
			spends, transport := newHeldProofStore(), &slowIntrospectTransport{}
			rig := newAuthSocketRig(t, check, fake, registry, nil, func(o *ciphertoken.Options) {
				o.Replay = spends
				o.HTTP = &http.Client{Transport: transport}
			})
			(*api.ServerSocketCheckBoundForTest(rig.Served)) = time.Hour
			caller := testserver.NewBrokerCaller(t)
			const token = "a-token-whose-upgrade-asks-the-broker-afresh"
			answer, path := apitest.LiveNamedTokenAt(caller.Jkt, opened), core.LiveSocketPatternForTest
			if socket.document {
				rig.CreateSpec(t)
				answer.ProjectScope, answer.Projects = cipheroauth.ProjectScopePerson, nil
				path = "/ws/doc/" + rig.ArtifactID
			}
			rig.Broker.Says(token, answer)
			before, spent := testserver.AuthCounts(t, registry), testserver.AuthSum(t, registry, core.AuthBrokerTokenForTest)
			releaseSpend := spends.holdNext(t)
			upgrade := dialHeld(t, "ws"+strings.TrimPrefix(rig.Server.URL, "http")+path,
				apitest.PresentedHeaders(caller.Presenting(t, http.MethodGet, path, token, nil)))
			testwait.Receive(t, "the upgrade's spend of its proof", spends.entered)
			fake.Set(opened.Add(apitest.BrokerAnswerHolds() + check/2))
			started, release := transport.Hold(t)
			releaseSpend()
			testwait.Receive(t, "the upgrade's fresh ask of the broker", started)
			testwait.Span(t, hold, "authTime reads the real clock, which no fake clock moves, so the broker holds its fresh ask that long on it for the upgrade's observation to show the ask")
			release()
			testwait.Receive(t, "the upgrade's answer once the broker answered its fresh ask", upgrade.answered)
			if upgrade.err != nil {
				t.Fatalf("%s's upgrade that asked the broker afresh was answered %s (%v), want 101", socket.name, upgrade.Answer(), upgrade.err)
			}
			testserver.RequireAuthMoved(t, socket.name+"'s upgrade", before, testserver.AuthCounts(t, registry), map[core.AuthCredentialForTest]int64{core.AuthBrokerTokenForTest: 1})
			if observed := testserver.AuthSum(t, registry, core.AuthBrokerTokenForTest) - spent; observed < hold.Seconds() {
				t.Errorf("%s's upgrade was observed with %.3f s on authentication, want at least the %s the broker held its fresh ask", socket.name, observed, hold)
			}
		})
	}
}

// A definition's stream is observed at its admission, while it is still open, with the read that
// decides its reader sees the definition (checkDefinitionAccess). The polls behind it read that
// again and the definition's own run goes on beside it, and neither adds to an observation or makes
// one. The model's reply is held, so the stream cannot end before the test has read the series.
//
// Controls: checkDefinitionAccess without its span is observed under the hold; streamDefinition
// leaving its timer to TimeAuth is observed only as the stream ends, once the held call has timed
// out and failed the run, and the row finds the run over.
func TestADefinitionsStreamIsObservedAtItsAdmissionAlone(t *testing.T) {
	t.Parallel()
	registry := metrics.New()
	hold, reply := apitest.HeldReply(t)
	admission := apitest.NewHeldStatement(t, "select exists (select 1 from definitions where id")
	rig := testserver.NewRewriteRigWith(t, nil, apitest.RewriteRigOptions{Metrics: registry, Tracer: admission, Rules: []modeltest.Rule{{Contains: apitest.DefineMarker, Reply: modeltest.Reply{
		Text: `{"definitions":[{"words":"store","meaning":"The database.","links":[]}]}`, Hold: hold,
	}}}})
	created := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v2/definitions",
		map[string]any{"ask_id": rig.Ask("The store keeps the deploy record."), "words": []string{"store"}}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("Define POST = %d %s, want 201", created.Code, created.Body)
	}
	definition := apitest.DecodeBody[graphkit.DefinitionReadForTest](t, created)
	request := apitest.Accepting(apitest.EventStream, apitest.NewDispatchRequest(t, http.MethodGet, "/api/v2/definitions/"+definition.ID, nil, "alice"))
	apitest.WaitUntil(t, "the definition's run to reach the model, past its own read of the definition", func() bool { return len(rig.Stand.Requests()) == 1 })
	before, spent := testserver.AuthCounts(t, registry), testserver.AuthSum(t, registry, core.AuthHeaderForTest)

	admission.Armed.Store(true)
	streamed := apitest.StartResultRequest(rig.Handler, request)
	testwait.Receive(t, "the stream's read of whether its reader sees the definition", admission.Reached)
	testwait.Span(t, apitest.AccessHeld, apitest.WhyAccessIsHeld)
	admission.Let()
	apitest.WaitUntil(t, "the stream's observation", func() bool {
		return testserver.AuthCounts(t, registry)[core.AuthHeaderForTest] > before[core.AuthHeaderForTest]
	})
	var running bool
	if err := rig.Database.Pool.QueryRow(t.Context(), `select finished_at is null from definitions where id = $1`, definition.ID).Scan(&running); err != nil || !running {
		t.Fatalf("the definition's run is going = %t (%v) once its stream was observed, want it going, and the stream open", running, err)
	}
	admitted := testserver.AuthSum(t, registry, core.AuthHeaderForTest)
	if admitted-spent < apitest.AccessHeld.Seconds() {
		t.Errorf("the stream was observed with %.3f s, want at least the %s the test held its access read", admitted-spent, apitest.AccessHeld)
	}

	reply()
	if own := testwait.Receive(t, "the stream to end once its definition did", streamed); own.Code != http.StatusOK || !strings.Contains(own.Body.String(), "event: end") {
		t.Fatalf("the stream = %d %s, want 200 and its end frame", own.Code, own.Body)
	}
	testserver.RequireAuthMoved(t, "the stream, its polls and the definition's run", before, testserver.AuthCounts(t, registry), map[core.AuthCredentialForTest]int64{core.AuthHeaderForTest: 1})
	if ended := testserver.AuthSum(t, registry, core.AuthHeaderForTest); ended != admitted {
		t.Errorf("the series' sum went from %v to %v after the stream's admission, want it unchanged", admitted, ended)
	}
}

// A Rewrite's stream is observed while it is open, as a definition's is, and its end adds nothing.
//
// Control: AskKit.Stream leaving its timer to TimeAuth is observed only as the stream ends, and
// the row finds the run over.
func TestARewritesStreamIsObservedWhileItIsOpen(t *testing.T) {
	t.Parallel()
	registry := metrics.New()
	hold, reply := apitest.HeldReply(t)
	rig := testserver.NewRewriteRigWith(t, []string{"steer"}, apitest.RewriteRigOptions{Metrics: registry, Rules: []modeltest.Rule{
		{Contains: apitest.RewriteMarker, Reply: modeltest.Reply{Text: apitest.KeptRewrite(t), Hold: hold}},
	}})
	id := rig.Ask(apitest.RewriteQuestion)
	rig.Rewrite(id)
	before := testserver.AuthCounts(t, registry)
	streamed := apitest.StartResultRequest(rig.Handler, apitest.Accepting(apitest.EventStream, apitest.NewDispatchRequest(t, http.MethodGet, "/api/v2/asks/"+id+"/rewrite", nil, "alice")))
	apitest.WaitUntil(t, "the stream's observation", func() bool {
		return testserver.AuthCounts(t, registry)[core.AuthHeaderForTest] > before[core.AuthHeaderForTest]
	})
	if run := rig.RunRow(id); run.FinishedAt != nil {
		t.Fatalf("the rewrite's run ended at %s before its stream was observed, want it going, and the stream open", run.FinishedAt)
	}
	admitted := testserver.AuthSum(t, registry, core.AuthHeaderForTest)
	reply()
	if own := testwait.Receive(t, "the stream to end once its rewrite did", streamed); own.Code != http.StatusOK || !strings.Contains(own.Body.String(), "event: end") {
		t.Fatalf("the stream = %d %s, want 200 and its end frame", own.Code, own.Body)
	}
	testserver.RequireAuthMoved(t, "the stream", before, testserver.AuthCounts(t, registry), map[core.AuthCredentialForTest]int64{core.AuthHeaderForTest: 1})
	if ended := testserver.AuthSum(t, registry, core.AuthHeaderForTest); ended != admitted {
		t.Errorf("the series' sum went from %v to %v after the stream's admission, want it unchanged", admitted, ended)
	}
}

// A stream of an answer or of a command run is observed before its response starts, and once. Each
// poll of an answer that cites an item reads its reader's grants again (canReplayShortCard), and the
// row holds that read, by which time the observation is made and after which it is unchanged.
//
// Control: a stream that leaves its timer to TimeAuth has no observation at either point.
func TestAGoingStreamIsObservedAtItsAdmissionAlone(t *testing.T) {
	t.Parallel()
	open := func(handler http.Handler, path string) (*apitest.GoingStreamSink, <-chan struct{}) {
		sink := &apitest.GoingStreamSink{HeaderField: http.Header{}, Flushed: make(chan struct{}, 4)}
		request := httptest.NewRequest(http.MethodGet, path, nil)
		request.Header.Set("X-Dispatch-User", "alice")
		served := make(chan struct{})
		go func() {
			defer close(served)
			handler.ServeHTTP(sink, request)
		}()
		return sink, served
	}

	t.Run("an answer's", func(t *testing.T) {
		t.Parallel()
		registry := metrics.New()
		held := apitest.NewHeldStatement(t, access.VisibleProjectsSQL)
		handler, database, deps, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Clock: clocktest.Held(), Metrics: registry, Tracer: held})
		issue := apitest.CreateInteractionIssue(t, handler, "GSO", "Where the answer reads", "The issue the comment is on.")
		const phrase = "zarquonobservedcomment"
		comment := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{"body": "The " + phrase + " drifted."}, "alice")
		run, err := api.ServerRecordGoingRequestForTest(testserver.DirectServer(deps), t.Context(), apitest.GoingAsker, "GSO", "what drifted?")
		if err != nil {
			t.Fatalf("record the run: %v", err)
		}
		frames := apitest.QuotingFrames("comment", comment.ID, phrase)
		for _, frame := range frames[:2] {
			if _, err := going.AppendGoingEventForTest(t.Context(), database.Pool, run.ID, frame); err != nil {
				t.Fatalf("append %s: %v", frame.Name, err)
			}
		}
		if _, err := going.EndGoingRunForTest(t.Context(), database.Pool, run.ID, frames[2]); err != nil {
			t.Fatalf("end the run: %v", err)
		}
		before := testserver.AuthCounts(t, registry)

		held.Armed.Store(true)
		sink, served := open(handler, "/api/v2/going-requests/"+run.ID+"/stream")
		testwait.Receive(t, "the stream's poll to read its reader's grants", held.Reached)
		testserver.RequireAuthMoved(t, "the stream, while its poll reads", before, testserver.AuthCounts(t, registry), map[core.AuthCredentialForTest]int64{core.AuthHeaderForTest: 1})
		admitted := testserver.AuthSum(t, registry, core.AuthHeaderForTest)
		held.Let()
		testwait.Receive(t, "the end of the answer's stream", served)
		if got, want := sink.Text(), apitest.QuotingStream("comment", comment.ID, phrase); got != want {
			t.Fatalf("the stream wrote\n%q\nwant\n%q", got, want)
		}
		testserver.RequireAuthMoved(t, "the stream and its poll", before, testserver.AuthCounts(t, registry), map[core.AuthCredentialForTest]int64{core.AuthHeaderForTest: 1})
		if ended := testserver.AuthSum(t, registry, core.AuthHeaderForTest); ended != admitted {
			t.Errorf("the series' sum went from %v to %v after the stream's admission, want it unchanged", admitted, ended)
		}
	})

	t.Run("a command run's", func(t *testing.T) {
		t.Parallel()
		registry := metrics.New()
		handler, _, _, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Metrics: registry})
		run := apitest.StartCommandBarRun(t, handler, "alice")
		before := testserver.AuthCounts(t, registry)

		sink, served := open(handler, apitest.CommandBarRuns+"/"+run+"/events")
		testwait.Receive(t, "the start of the run's stream", sink.Flushed)
		testserver.RequireAuthMoved(t, "the stream, while it is open", before, testserver.AuthCounts(t, registry), map[core.AuthCredentialForTest]int64{core.AuthHeaderForTest: 1})
		if stopped := apitest.DispatchRequest(t, handler, http.MethodPut, apitest.CommandBarRuns+"/"+run+"/state", map[string]string{"state": "stopped"}, "alice"); stopped.Code != http.StatusOK {
			t.Fatalf("stop the run: %d %s", stopped.Code, stopped.Body)
		}
		testwait.Receive(t, "the end of the run's stream", served)
		testserver.RequireAuthMoved(t, "the stream and the stop", before, testserver.AuthCounts(t, registry), map[core.AuthCredentialForTest]int64{core.AuthHeaderForTest: 2})
	})
}
