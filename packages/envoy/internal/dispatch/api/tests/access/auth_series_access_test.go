//go:build testhooks

package access_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/going/agentwire"
	"github.com/cybermonklabs/legion/packages/envoy/internal/ciphertoken"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/requestkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/podview"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/roundtrip"
)

type refusingGrants struct {
	store.Queryer
	t testing.TB
}

type refusedGrants struct{ t testing.TB }

var errGrantsRefused = errors.New("the store refused the grants' read")

func (q refusingGrants) QueryRow(context.Context, string, ...any) pgx.Row { return refusedGrants{q.t} }

func (r refusedGrants) Scan(...any) error {
	passTime(r.t, 2*time.Second)
	return errGrantsRefused
}

// A read of a caller's grants (access.Resolve), or of what a viewer gained or lost since an event
// (access.GainedBetween, access.LossesSince), is timed by the context it is given, and a read that
// fails is timed as one that answers. Two reads of 2 s each run in one request whose timer is open:
// one under a context that dropped the timer, as a socket's checks and an agent's run do
// (withoutAuthTime), and one under the request's own. The request spends 2 s.
//
// Controls: a hook that holds the timer it was installed with spends 4 s; a read that calls no hook
// spends none.
func TestAReadOfACallersGrantsIsTimedByTheContextItIsGiven(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		read func(ctx context.Context, q store.Queryer) error
	}{
		{"the grants", func(ctx context.Context, q store.Queryer) error {
			_, err := access.Resolve(ctx, q, model.Actor{Kind: "user", ID: "alice", Credential: core.PersonCredentialForTest})
			return err
		}},
		{"what the viewer gained", func(ctx context.Context, q store.Queryer) error {
			_, err := access.GainedBetween(ctx, q, model.Viewer{Person: "alice", Open: true}, 1, 2)
			return err
		}},
		{"what the viewer lost", func(ctx context.Context, q store.Queryer) error {
			_, err := access.LossesSince(ctx, q, model.Viewer{Person: "alice", Open: true, AnyPrivate: true}, 1)
			return err
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			registry := metrics.New()
			served := testserver.DirectServer(core.Deps{})
			(*api.ServerAuthSecondsForTest(served)) = requestkit.RegisterAuthSecondsForTest(registry)
			testwait.Bubble(t, func(t testing.TB) {
				api.ServerTimeAuthForTest(served, func(_ http.ResponseWriter, r *http.Request) {
					core.AuthTimeNameForTest(core.AuthTimeOfForTest(r.Context()), core.CredentialSharedTokenForTest, nil, r)
					for _, ctx := range []context.Context{core.WithoutAuthTimeForTest(r.Context()), r.Context()} {
						if err := row.read(ctx, refusingGrants{t: t}); !errors.Is(err, errGrantsRefused) {
							t.Fatalf("the read of %s answered %v, want the store's refusal of it", row.name, err)
						}
					}
				})(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, apitest.WhoamiTarget, nil))
			})
			if spent := testserver.AuthSum(t, registry, core.AuthSharedTokenForTest); spent != 2 {
				t.Errorf("the request was observed with %v s, want 2, its own read's", spent)
			}
		})
	}
}

// The one observation of a request, and of each socket's upgrade, holds the reads that decide what
// its caller may see, and none of the work behind them. Each row holds one statement as its own
// request sends it, found by the timer the request's context carries, which none of the server's
// own refreshes of the same tables does. An access read's row is observed with at least the time the
// test held it. Another read's row is observed with no more than the time it took less that hold,
// since no access read runs while the read that the test holds waits.
//
// Controls, each a planted edit: access.Resolve without its hook fails the three viewer rows;
// callerReadsRoom without its span fails the room row; the live socket observing before its viewer
// read (liveSocketViewer), or the document socket before its gate, fails that socket's access rows;
// TimeAuth holding a span open over its handler fails the route's other row; a socket observed only
// as it ends, with no observeAndClearAuthTime before it is served, fails its other row's count.
func TestAnObservedAuthTimeHoldsTheAccessReadsAndNoOther(t *testing.T) {
	t.Parallel()
	const entry = "/assets/index-live.js"
	comments := func(t *testing.T, rig *testserver.DocumentSocketTokenRig) func() string {
		request := httptest.NewRequest(http.MethodGet, "/api/v1/issues/TEST-1/comments", nil)
		request.AddCookie(rig.Cookie)
		answered := apitest.StartResultRequest(rig.Api, request)
		return func() string {
			if response := testwait.Receive(t, "the route's answer", answered); response.Code != http.StatusOK {
				return fmt.Sprintf("%d %s, want 200", response.Code, response.Body.String())
			}
			return ""
		}
	}
	upgrade := func(t *testing.T, rig *testserver.DocumentSocketTokenRig, path string) func() string {
		held := dialHeld(t, "ws"+strings.TrimPrefix(rig.Server.URL, "http")+path,
			http.Header{"Cookie": {rig.Cookie.Name + "=" + rig.Cookie.Value}})
		return func() string {
			testwait.Receive(t, "the upgrade's answer", held.answered)
			if held.err != nil {
				return fmt.Sprintf("%s (%v), want 101", held.Answer(), held.err)
			}
			return ""
		}
	}
	live := func(t *testing.T, rig *testserver.DocumentSocketTokenRig) func() string {
		return upgrade(t, rig, core.LiveSocketPatternForTest+"?"+contracts.LiveSocketWebBuildParam+"="+entry)
	}
	document := func(t *testing.T, rig *testserver.DocumentSocketTokenRig) func() string {
		return upgrade(t, rig, "/ws/doc/"+rig.ArtifactID+"?schema_version="+strconv.Itoa(pmdoc.SchemaVersion()))
	}
	for _, row := range []struct {
		name, statement string
		access          bool
		send            func(*testing.T, *testserver.DocumentSocketTokenRig) func() string
	}{
		{"a route's viewer read", access.VisibleProjectsSQL, true, comments},
		{"a route's read of what it answers", "pg_postmaster_start_time()", false, comments},
		{"the live socket's viewer read", access.VisibleProjectsSQL, true, live},
		{"the live socket's read of its page's build", "from dashboard_builds", false, live},
		{"the document socket's viewer read", access.VisibleProjectsSQL, true, document},
		{"the document socket's room read", "coalesce(a.project_key, '')", true, document},
		{"the document service's read of the room it opens", "artifact_retirements", false, document},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			registry := metrics.New()
			held := apitest.NewHeldStatement(t, row.statement)
			held.When = testserver.InARequest
			rig := newAuthSocketRig(t, time.Hour, clocktest.New(time.Now()), registry, held)
			rig.CreateSpec(t)
			apitest.PublishBuild(t, api.ServerDepsForTest(rig.Served).Store, "build-live", entry)
			apitest.RegisterProcess(t, api.ServerDepsForTest(rig.Served).Store, "build-live", 0)
			before, spent := testserver.AuthCounts(t, registry), testserver.AuthSum(t, registry, core.AuthCookieForTest)

			held.Armed.Store(true)
			began := time.Now()
			refused := row.send(t, rig)
			testwait.Receive(t, "the request to send "+row.statement, held.Reached)
			testwait.Span(t, apitest.AccessHeld, apitest.WhyAccessIsHeld)
			held.Let()
			if answer := refused(); answer != "" {
				t.Fatalf("it was answered %s", answer)
			}
			took := time.Since(began)

			testserver.RequireAuthMoved(t, row.name, before, testserver.AuthCounts(t, registry), map[core.AuthCredentialForTest]int64{core.AuthCookieForTest: 1})
			observed := testserver.AuthSum(t, registry, core.AuthCookieForTest) - spent
			if row.access && observed < apitest.AccessHeld.Seconds() {
				t.Errorf("observed %.3f s, want at least the %s the test held its access read", observed, apitest.AccessHeld)
			}
			if !row.access && observed > (took-apitest.AccessHeld).Seconds() {
				t.Errorf("observed %.3f s, want no more than the %s it took without the read the test held", observed, took-apitest.AccessHeld)
			}
		})
	}
}

// The single reads one GET /api/v2/reference-reads answers run beside each other on that request's
// timer, so its observation is the time they took together and never their sum. Four reads wait at
// once on the table their sight gates read, for as long as the test holds it, and a request cannot
// have spent longer on access than it took. A private project of another person's is there so that
// the caller's gates read the store at all (access.SeesEveryRow).
//
// Control: a stop that adds each span's own time observes four times the hold, longer than the
// request took.
func TestReadsBesideEachOtherAreObservedForTheTimeTheyTookTogether(t *testing.T) {
	t.Parallel()
	registry := metrics.New()
	handler, database, _, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Metrics: registry})
	apitest.CreateReferenceAPIProject(t, handler, "HIDE")
	apitest.SeedExec(t, database, "a project of another person's made private", `update projects set owner = 'bob', visibility = 'private' where key = 'HIDE'`)
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	query := url.Values{}
	for _, title := range []string{"Lamp oil stock", "Harbour pilot rota", "Fog signal repair", "Chart room keys"} {
		issue := apitest.RequireCreatedIssue(t, apitest.CreateIssueRequest(t, handler, map[string]any{"project": "CORE", "title": title, "spec": "Spec."}))
		query.Add("read", "/api/v1/issues/"+issue.Key+"/summary")
	}
	reads := len(query["read"])
	request := apitest.NewDispatchRequest(t, http.MethodGet, "/api/v2/reference-reads?"+query.Encode(), nil, "alice")
	before, spent := testserver.AuthCounts(t, registry), testserver.AuthSum(t, registry, core.AuthHeaderForTest)

	release := apitest.HoldLock(t, database, "lock table issues in access exclusive mode")
	began := time.Now()
	answered := apitest.StartResultRequest(handler, request)
	apitest.AwaitLockWaiters(t, database, reads)
	testwait.Span(t, apitest.AccessHeld, apitest.WhyAccessIsHeld)
	release()
	response := testwait.Receive(t, "the read of several records' answer", answered)
	took := time.Since(began)
	if response.Code != http.StatusOK {
		t.Fatalf("the read of several records: %d %s, want 200", response.Code, response.Body.String())
	}
	testserver.RequireAuthMoved(t, "the read of several records", before, testserver.AuthCounts(t, registry), map[core.AuthCredentialForTest]int64{core.AuthHeaderForTest: 1})
	if observed := testserver.AuthSum(t, registry, core.AuthHeaderForTest) - spent; observed < apitest.AccessHeld.Seconds() || observed > took.Seconds() {
		t.Errorf("observed %.3f s, want at least the %s its %d reads waited together and at most the %s it took", observed, apitest.AccessHeld, reads, took)
	}
}

// The roster's visibility read is in the observation of the request that asks for it, and the same
// read by an agent inside its open run is sent on no timer: the run's synthetic request
// (AgentListener.serveRead) carries none, and gets none. The row reads the timer each send of the
// statement carries.
//
// Controls: ProjectVisibleSessions without its span leaves the request's observation under the
// hold; serveRead keeping the run's context as it is gives the agent's read a timer of its own.
func TestARostersVisibilityReadIsObservedForItsRequestAndNotForAnAgentsRun(t *testing.T) {
	t.Parallel()
	envoy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/sessions" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(`[{"session_id":"ses-first","title":"First fixture","last_seen":100}]`))
	}))
	testcleanup.Add(t, envoy.Close)
	registry := metrics.New()
	timers := make(chan *core.AuthTimeForTest, 8)
	held := apitest.NewHeldStatement(t, access.RosterSessionsSQL)
	held.When = func(ctx context.Context, _ *pgx.Conn) bool {
		timers <- core.AuthTimeOfForTest(ctx)
		return true
	}
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{EnvoyURL: envoy.URL, Metrics: registry, Tracer: held})
	listener, err := api.ServerListenAgentAtItsDirectoryForTest(served, "")
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, func() { listener.Close(clock.Real(), time.Now().Add(time.Second)) })
	apitest.CreateReferenceAPIProject(t, handler, "ROST")
	apitest.CreateReferenceAPIProject(t, handler, "HIDE")
	apitest.SeedExec(t, database, "a project of another person's made private", `update projects set owner = 'bob', visibility = 'private' where key = 'HIDE'`)
	apitest.SeedExec(t, database, "the sessions' projects marked filled", `insert into session_projects_filled default values on conflict do nothing`)
	apitest.SeedExec(t, database, "the session's project", `insert into session_projects (session_id, project_key) values ('ses-first', 'ROST')`)
	run := apitest.StartCommandBarRun(t, handler, "alice")
	client := agentwire.Client{Path: listener.Path(), Secret: listener.Secret()}
	claim, err := client.Claim(t.Context(), agentwire.ClaimRequest{Instance: "roster"})
	if err != nil || claim.Run == nil || claim.Run.ID != run {
		t.Fatalf("claim the run %s: %+v %v", run, claim, err)
	}
	before, spent := testserver.AuthCounts(t, registry), testserver.AuthSum(t, registry, core.AuthHeaderForTest)
	held.Armed.Store(true)
	answered := apitest.StartResultRequest(handler, apitest.NewDispatchRequest(t, http.MethodGet, "/api/v1/agents", nil, "alice"))
	testwait.Receive(t, "the roster to read which sessions its caller sees", held.Reached)
	testwait.Span(t, apitest.AccessHeld, apitest.WhyAccessIsHeld)
	held.Let()
	response := testwait.Receive(t, "the roster's answer", answered)
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), "First fixture") {
		t.Fatalf("the roster: %d %s, want 200 with the session", response.Code, response.Body.String())
	}
	if testwait.Receive(t, "the timer of the request's read", timers) == nil {
		t.Fatal("the request's read was sent on no timer, so the row shows nothing of the agent's")
	}
	testserver.RequireAuthMoved(t, "the roster's request", before, testserver.AuthCounts(t, registry), map[core.AuthCredentialForTest]int64{core.AuthHeaderForTest: 1})
	if observed := testserver.AuthSum(t, registry, core.AuthHeaderForTest) - spent; observed < apitest.AccessHeld.Seconds() {
		t.Errorf("the roster's request was observed with %.3f s, want at least the %s the test held its visibility read", observed, apitest.AccessHeld)
	}

	answer, err := client.Call(t.Context(), agentwire.CallRequest{Run: run, LeaseToken: claim.Run.LeaseToken, Kind: agentwire.KindRoute, Tool: agentwire.ReadRoster})
	if err != nil || answer.Status != http.StatusOK || !strings.Contains(string(answer.Body), "First fixture") {
		t.Fatalf("the agent's roster read = %+v, %v; want 200 with the session", answer, err)
	}
	if timer := testwait.Receive(t, "the timer of the agent's read", timers); timer != nil {
		t.Error("the agent's read of which sessions its person sees was sent on a timer, want none inside its run")
	}
}

type slowPodReader struct {
	*apitest.FakePodReader
	wait func()
}

func (r slowPodReader) Bindings(ctx context.Context) (map[string]podview.Binding, error) {
	r.wait()
	return r.FakePodReader.Bindings(ctx)
}

// The wait for the pods' bindings is in a request's observation where the request asks for them only
// to decide whose a hidden session is. It is not where the caller sees a named session already, on the
// pods' list, whose answer holds the bindings whoever asks.
//
// Controls: agentRosterVisibility with no span around the wait fails the first two rows, and with one
// on every route the last.
func TestTheWaitForThePodsBindingsIsObservedWhereItOnlyDecidesWhatItsCallerSees(t *testing.T) {
	t.Parallel()
	const bindingsHeld = time.Second
	envoy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`[{"session_id":"ses-of-a-pod","title":"Hidden","last_seen":100},{"session_id":"ses-seen","title":"Seen","last_seen":100}]`))
	}))
	testcleanup.Add(t, envoy.Close)
	registry := metrics.New()
	pods := slowPodReader{
		FakePodReader: &apitest.FakePodReader{BindingsField: map[string]podview.Binding{"ses-of-a-pod": {Owner: "alice"}, "ses-seen": {Owner: "bob"}}},
		wait:          func() { testwait.Span(t, bindingsHeld, apitest.WhyAccessIsHeld) },
	}
	handler, database, _, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{EnvoyURL: envoy.URL, Metrics: registry, PodView: pods})
	apitest.CreateReferenceAPIProject(t, handler, "ROST")
	apitest.CreateReferenceAPIProject(t, handler, "HIDE")
	apitest.SeedExec(t, database, "a project of another person's made private", `update projects set owner = 'bob', visibility = 'private' where key = 'HIDE'`)
	apitest.SeedExec(t, database, "the sessions' projects marked filled", `insert into session_projects_filled default values on conflict do nothing`)
	apitest.SeedExec(t, database, "the seen session's project", `insert into session_projects (session_id, project_key) values ('ses-seen', 'ROST')`)
	for _, row := range []struct {
		name, target string
		access       bool
		answers      []string
	}{
		{"the roster, with a session hidden from its caller", "/api/v2/agents", true, []string{"ses-of-a-pod", "ses-seen"}},
		{"the pods of a session hidden from their caller", "/api/v2/agents/pods?id=ses-of-a-pod", true, []string{"ses-of-a-pod"}},
		{"the pods of a session their caller sees and a hidden one", "/api/v2/agents/pods?id=ses-of-a-pod&id=ses-seen", false, []string{"ses-of-a-pod", "ses-seen"}},
	} {
		before, spent, began := testserver.AuthCounts(t, registry), testserver.AuthSum(t, registry, core.AuthHeaderForTest), time.Now()
		response := apitest.DispatchRequest(t, handler, http.MethodGet, row.target, nil, "alice")
		took := time.Since(began)
		for _, session := range row.answers {
			if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), session) {
				t.Errorf("%s: %d %s, want 200 with %s", row.name, response.Code, response.Body.String(), session)
			}
		}
		if took < bindingsHeld {
			t.Errorf("%s took %s, so it read no bindings", row.name, took)
		}
		testserver.RequireAuthMoved(t, row.name, before, testserver.AuthCounts(t, registry), map[core.AuthCredentialForTest]int64{core.AuthHeaderForTest: 1})
		observed := testserver.AuthSum(t, registry, core.AuthHeaderForTest) - spent
		if row.access && observed < bindingsHeld.Seconds() {
			t.Errorf("%s was observed with %.3f s, want at least the %s it waited for the bindings", row.name, observed, bindingsHeld)
		}
		if !row.access && observed > (took-bindingsHeld).Seconds() {
			t.Errorf("%s was observed with %.3f s of the %s it took, want none of the %s it waited for the bindings", row.name, observed, took, bindingsHeld)
		}
	}
}

// A person's Undo writes back through the write routes' own handlers inside the person's request
// (serveGoingWrite), so what those handlers read of the person's grants is in that request's one
// observation, unlike the same write inside an agent's run (callApprovedRow). The row holds the
// first such read, found by the mutation its context carries.
//
// Control: serveGoingWrite dropping the timer for each of its callers is observed under the hold.
func TestAnUndosWriteReadsItsPersonsGrantsInItsObservedAuthTime(t *testing.T) {
	t.Parallel()
	registry := metrics.New()
	held := apitest.NewHeldStatement(t, access.VisibleProjectsSQL)
	held.When = func(ctx context.Context, _ *pgx.Conn) bool { return core.GoingMutationForTest(ctx) != nil }
	w := testserver.NewHeaderCommandWitnessWithOptions(t, testserver.TestServerOptions{Metrics: registry, Tracer: held})
	issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Unpublished chart")
	path, client := w.Propose(t, "Publish the chart title", apitest.E4Rename(t, issue, "Published chart"))
	plan := w.ReadPlan(t, path)
	apitest.RequireCommandStatus(t, "approve the row", w.Review(t, path, plan, apitest.CommandTick{Row: 0, Tick: true}), http.StatusOK)
	apitest.ApplyCommandRows(t, client, plan.Run, []int{0})
	before, spent := testserver.AuthCounts(t, registry), testserver.AuthSum(t, registry, core.AuthHeaderForTest)

	held.Armed.Store(true)
	answered := apitest.StartResultRequest(w.Alice, httptest.NewRequest(http.MethodPut, path+"/reversal", nil))
	testwait.Receive(t, "the reversal's write to read its person's grants", held.Reached)
	testwait.Span(t, apitest.AccessHeld, apitest.WhyAccessIsHeld)
	held.Let()
	apitest.RequireCommandStatus(t, "the reversal", testwait.Receive(t, "the reversal's answer", answered), http.StatusOK)
	testserver.RequireAuthMoved(t, "the reversal", before, testserver.AuthCounts(t, registry), map[core.AuthCredentialForTest]int64{core.AuthHeaderForTest: 1})
	if observed := testserver.AuthSum(t, registry, core.AuthHeaderForTest) - spent; observed < apitest.AccessHeld.Seconds() {
		t.Errorf("the reversal was observed with %.3f s, want at least the %s the test held its write's read", observed, apitest.AccessHeld)
	}
	apitest.E4IssueTitle(t, w.Alice, issue, "", "Unpublished chart")
}

// Three gates are answered by Envoy and send no statement: whether a session took over a direct
// conversation it asks to read, whether one took over the delivery it answers, and whether a session's own credential is bound to the key its live
// registration was made with. Envoy's answer to each is in its request's one observation.
//
// Control: each call without its span is observed under the hold, and still once.
func TestAGateThatEnvoyAnswersIsInItsRequestsObservedAuthTime(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, path string
		label      core.AuthCredentialForTest
		status     int
		envoy      func(*testing.T) http.Handler
		request    func(*testing.T, testserver.TestServerOptions) (http.Handler, *http.Request)
	}{
		{"a session's read of a direct conversation it is not in", "/v1/sessions/s1/successors", core.AuthSharedTokenForTest, http.StatusForbidden,
			func(t *testing.T) http.Handler {
				live, sent := true, []map[string]any{}
				return apitest.SessionListenerHandler(t, &live, &sent)
			},
			func(t *testing.T, options testserver.TestServerOptions) (http.Handler, *http.Request) {
				handler, database, _ := testserver.NewTestServer(t, options)
				created := apitest.PostAgentMessage(t, handler, "s1", map[string]any{"body": "Where is the dashboard?", "delivery": "aside"}, "alice")
				if created.Code != http.StatusCreated {
					t.Fatalf("direct message: status=%d body=%s", created.Code, created.Body.String())
				}
				root := apitest.DecodeBody[model.Message](t, created).ID
				testserver.AwaitIntentsSettled(t, database, root)
				request := httptest.NewRequest(http.MethodGet, "/api/v1/messages/"+root+"?session=s2", nil)
				request.Header.Set("Authorization", "Bearer agent-token")
				return handler, request
			}},
		{"a box's reservation of its session's move", "/v1/registry/" + apitest.BrokerTestSession, core.AuthBrokerTokenForTest, http.StatusForbidden,
			func(*testing.T) http.Handler {
				return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					core.WriteJSON(w, http.StatusOK, map[string]string{
						"session_id": apitest.BrokerTestSession, "registration_principal": "person:" + apitest.BrokerTestPerson, "key_thumbprint": "another-key",
					})
				})
			},
			func(t *testing.T, options testserver.TestServerOptions) (http.Handler, *http.Request) {
				options.Oidc = apitest.NewServiceTokenIssuer(t).Verifier(t)
				options.SessionMoveConsumers = []core.ServiceSubject{{Subject: apitest.SessionMoveWatch}}
				rig, box := testserver.NewBrokerTokenRigOn(t, options), testserver.NewBrokerCaller(t)
				answer := apitest.PersonScopedTokenAnswer(box.Jkt)
				answer.Machine = "box@project.iam.gserviceaccount.com"
				rig.Broker.Says("a-box-token", answer)
				return rig.Handler, box.Presenting(t, http.MethodPost, "/api/v2/session-moves", "a-box-token",
					map[string]string{"sandbox_uid": "019a0000-1234-7000-8000-000000000003", "registration_proof": "a-proof"})
			}},
		{"a delegated token's reply to a delivery of another session", "/v1/sessions/s1/successors", core.AuthBrokerTokenForTest, http.StatusForbidden,
			func(t *testing.T) http.Handler {
				live, sent := true, []map[string]any{}
				return apitest.SessionListenerHandler(t, &live, &sent)
			},
			func(t *testing.T, options testserver.TestServerOptions) (http.Handler, *http.Request) {
				rig, caller := testserver.NewBrokerTokenRigOn(t, options, apitest.ServeDelegationForTest), testserver.NewBrokerCaller(t)
				rig.Broker.SaysRaw("a-delegated-token", apitest.DelegationWireAnswer(t, caller.Jkt, "s2"))
				created := apitest.PostAgentMessage(t, rig.Handler, "s1", map[string]any{"body": "Where is the dashboard?", "delivery": "aside"}, "alice")
				if created.Code != http.StatusCreated {
					t.Fatalf("direct message: status=%d body=%s", created.Code, created.Body.String())
				}
				root := apitest.DecodeBody[model.Message](t, created).ID
				testserver.AwaitIntentsSettled(t, rig.Database, root)
				return rig.Handler, caller.Presenting(t, http.MethodPost, "/api/v1/messages/"+root+"/reply", "a-delegated-token", map[string]any{"attempt": 1, "body": "It is here."})
			}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			answers := row.envoy(t)
			asked, release := make(chan struct{}, 1), make(chan struct{})
			var holding atomic.Bool
			listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if holding.Load() && r.URL.Path == row.path {
					asked <- struct{}{}
					<-release
				}
				answers.ServeHTTP(w, r)
			}))
			testcleanup.Add(t, listener.Close)
			registry := metrics.New()
			handler, request := row.request(t, testserver.TestServerOptions{Metrics: registry, EnvoyURL: listener.URL})
			before, sum := testserver.AuthCounts(t, registry), testserver.AuthSum(t, registry, row.label)
			holding.Store(true)
			answered := apitest.StartResultRequest(handler, request)
			testwait.Receive(t, "the request's question to Envoy", asked)
			testwait.Span(t, apitest.AccessHeld, "the series reads the real clock, which no fake clock moves, so the test holds Envoy's answer that long on it for the observation to show the wait")
			close(release)
			if response := testwait.Receive(t, "the answer once Envoy answered", answered); response.Code != row.status {
				t.Fatalf("%s: %d %s, want %d", row.name, response.Code, response.Body.String(), row.status)
			}
			testserver.RequireAuthMoved(t, row.name, before, testserver.AuthCounts(t, registry), map[core.AuthCredentialForTest]int64{row.label: 1})
			if observed := testserver.AuthSum(t, registry, row.label) - sum; observed < apitest.AccessHeld.Seconds() {
				t.Errorf("%s was observed with %.3f s, want at least the %s the test held Envoy's answer", row.name, observed, apitest.AccessHeld)
			}
		})
	}
}

// A run report that waited for GitHub asks the broker again whether its writer's credential stands,
// and the broker's answer is in the request's one observation.
//
// Control: recheckBrokerWriter without its span is observed under the hold.
func TestABrokerWritersFreshAuthorityIsInItsRequestsObservedAuthTime(t *testing.T) {
	t.Parallel()
	registry := metrics.New()
	var holding atomic.Bool
	asked, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	let := func() { once.Do(func() { close(release) }) }
	defer let()
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{Metrics: registry}, func(options *ciphertoken.Options) {
		options.HTTP = &http.Client{Transport: roundtrip.Func(func(r *http.Request) (*http.Response, error) {
			if holding.Load() && r.URL.Path == ciphertoken.IntrospectPath {
				close(asked)
				select {
				case <-release:
				case <-t.Context().Done():
					return nil, t.Context().Err()
				}
			}
			return http.DefaultTransport.RoundTrip(r)
		})}
	})
	caller := testserver.NewBrokerCaller(t)
	const token = "a-broker-writer-with-fresh-authority"
	rig.Broker.Says(token, apitest.LiveNamedToken(caller.Jkt))
	request := caller.Presenting(t, http.MethodPut, "/api/v2/issues/TEST-1/plans/a-plan", token, nil)
	prior, _, err := api.ServerOptionalActorForTest(rig.Served, request)
	if err != nil {
		t.Fatalf("resolve the original credential: %v", err)
	}
	handler := api.ServerTimeAuthForTest(rig.Served, func(w http.ResponseWriter, r *http.Request) {
		core.AuthTimeNameForTest(core.AuthTimeOfForTest(r.Context()), core.CredentialBrokerTokenForTest, nil, r)
		if err := api.ServerRecheckBrokerWriterForTest(rig.Served, r, rig.Database.Pool, prior); err != nil {
			api.ServerWriteHandlerErrorForTest(rig.Served, w, r, err)
			return
		}
		core.WriteJSON(w, http.StatusOK, map[string]bool{"accepted": true})
	})
	before, sum := testserver.AuthCounts(t, registry), testserver.AuthSum(t, registry, core.AuthBrokerTokenForTest)
	holding.Store(true)
	answered := apitest.StartResultRequest(handler, request)
	testwait.Receive(t, "the fresh broker authority read", asked)
	testwait.Span(t, apitest.AccessHeld, apitest.WhyAccessIsHeld)
	let()
	if response := testwait.Receive(t, "the broker writer's answer", answered); response.Code != http.StatusOK {
		t.Fatalf("the writer's authority check: %d %s", response.Code, response.Body.String())
	}
	testserver.RequireAuthMoved(t, "the fresh broker writer check", before, testserver.AuthCounts(t, registry), map[core.AuthCredentialForTest]int64{core.AuthBrokerTokenForTest: 1})
	if observed := testserver.AuthSum(t, registry, core.AuthBrokerTokenForTest) - sum; observed < apitest.AccessHeld.Seconds() {
		t.Errorf("the fresh writer check was observed with %.3f s, want at least %s", observed, apitest.AccessHeld)
	}
}

// TestTheQuestionBeforeACommitIsInItsRequestsObservedAuthTime catches a write that waited for a lock
// and then asked the broker about its token again without counting that ask as authentication, and
// one that counts the wait for the lock. The lock is held three times as long as the broker, so a
// time that holds the wait for the lock and not the ask is over the bound too.
//
// Control: Server.CredentialStandsOn without its span is observed under the hold.
func TestTheQuestionBeforeACommitIsInItsRequestsObservedAuthTime(t *testing.T) {
	t.Parallel()
	registry := metrics.New()
	fake := clocktest.New(time.Now())
	transport := &slowIntrospectTransport{}
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{Clock: fake, Metrics: registry, Tracer: apitest.RequestTracer{}}, func(options *ciphertoken.Options) {
		options.Now, options.HTTP = fake.Now, &http.Client{Transport: transport}
	})
	caller := testserver.NewBrokerCaller(t)
	const token = "a-token-asked-about-before-a-commit"
	rig.Broker.Says(token, apitest.PersonScopedTokenAnswer(caller.Jkt))
	issue := testserver.SeedProject(t, rig, apitest.BrokerTestProject, "Behind a lock").Issue
	before, sum := testserver.AuthCounts(t, registry), testserver.AuthSum(t, registry, core.AuthBrokerTokenForTest)

	lock := apitest.HoldIssueElsewhere(t, rig.Database, issue)
	began := time.Now()
	answered := apitest.StartBehind(t, rig.Handler, caller.Presenting(t, http.MethodPost, "/api/v2/issues/"+issue+"/comments", token, map[string]any{"body": "Behind a lock."}), lock)
	waiting := time.Now()
	testwait.Span(t, 3*apitest.AccessHeld, "authTime reads the real clock, which no fake clock moves, so the write waits for its issue that long on it for the observation to show whether it holds the wait")
	fake.Advance(apitest.RevokedWithin)
	asked, answer := transport.Hold(t)
	waited := time.Since(waiting)
	lock.Release()
	testwait.Receive(t, "the broker to be asked again before the commit", asked)
	testwait.Span(t, apitest.AccessHeld, apitest.WhyAccessIsHeld)
	answer()
	response := testwait.Receive(t, "the comment's answer", answered)
	took := time.Since(began)
	if response.Code != http.StatusCreated {
		t.Fatalf("the live token's comment: %d %s, want 201", response.Code, response.Body.String())
	}
	testserver.RequireAuthMoved(t, "the comment that waited for its issue", before, testserver.AuthCounts(t, registry), map[core.AuthCredentialForTest]int64{core.AuthBrokerTokenForTest: 1})
	observed := testserver.AuthSum(t, registry, core.AuthBrokerTokenForTest) - sum
	if observed < apitest.AccessHeld.Seconds() {
		t.Errorf("the comment was observed with %.3f s, want at least the %s the broker held the question before the commit", observed, apitest.AccessHeld)
	}
	if most := (took - waited).Seconds(); observed > most {
		t.Errorf("the comment was observed with %.3f s, want at most %.3f s: it took %s, and waited %s of that for its issue", observed, most, took, waited)
	}
}
