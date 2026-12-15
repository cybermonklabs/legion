package api

// sight_agent_test.go holds the agent view on the live socket and the stream history route to the
// rule of a session's conversation (access.SessionContentClause, agentSessionHidden).

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// The sessions the tests below watch, uuids as an agent view names them: sightHiddenAgent acted in
// HIDDEN and is tied to sightControl, and sightSeenAgent acted in SEEN, which sightOutsider reads
// once it is tied to sightOutsider.
const (
	sightHiddenAgent = "3b8e5a1c-7d24-4f69-8c0e-5a9d2b7f1e43"
	sightSeenAgent   = "9c4f2e7a-1b36-4d58-a0e9-6f3b8d2c5a71"
)

// newAgentSightRig is the sight fixture (sightFixtureOn) on a server built from options that serves
// GET /ws/live behind a real listener and on a lifetime of its own, as newLiveSocketRig's does.
func newAgentSightRig(t *testing.T, options testServerOptions) (*sightFixture, *liveSocketRig) {
	t.Helper()
	lifetime, stop := context.WithCancel(t.Context())
	options.lifetime = lifetime
	rig := newBrokerTokenRigOn(t, options)
	listener := httptest.NewServer(rig.handler)
	testcleanup.Add(t, listener.Close)
	host := strings.TrimPrefix(listener.URL, "http://")
	sockets := &liveSocketRig{handler: rig.handler, database: rig.database, served: rig.served, host: host, url: "ws://" + host + "/ws/live", stop: stop}
	return sightFixtureOn(t, rig, nil), sockets
}

// sightHistoryPage is an empty history page of session, which the relay passes on as it is.
func sightHistoryPage(session string) string {
	return `{"v":1,"kind":"history","session_id":"` + session + `","frames":[]}`
}

// seedSightAgents places sightHiddenAgent in HIDDEN, tied to sightControl, and sightSeenAgent in
// SEEN, tied to sightOutsider.
func seedSightAgents(t *testing.T, database *store.Store) {
	t.Helper()
	for _, seed := range []struct{ what, statement, session, value string }{
		{"place HIDDEN's agent in HIDDEN", `insert into session_projects (session_id, project_key) values ($1, $2)`, sightHiddenAgent, sightHidden},
		{"tie HIDDEN's agent to " + sightControl, `insert into session_owners (session_id, login) values ($1, $2)`, sightHiddenAgent, sightControl},
		{"place SEEN's agent in SEEN", `insert into session_projects (session_id, project_key) values ($1, $2)`, sightSeenAgent, sightSeen},
		{"tie SEEN's agent to " + sightOutsider, `insert into session_owners (session_id, login) values ($1, $2)`, sightSeenAgent, sightOutsider},
	} {
		seedExec(t, database, seed.what, seed.statement, seed.session, seed.value)
	}
}

// TestTheAgentStreamOfAHiddenSessionIsRefused: while HIDDEN is private, sightOutsider's read of the
// history of a session that acted in HIDDEN is answered byte for byte as its read of a session
// nobody answers for, and its agent view of that session is told that nobody answers while the
// session is asked nothing and holds no viewer; sightControl, the person the session is tied to,
// reads its history and watches its replay and frames. A session sightOutsider sees reaches its
// view until the session acts in HIDDEN: the next frame ends the view (behind) rather than reaching
// it, and the view the page opens again is told that nobody answers.
func TestTheAgentStreamOfAHiddenSessionIsRefused(t *testing.T) {
	t.Parallel()
	source := agentstream.NewMemory()
	f, sockets := newAgentSightRig(t, testServerOptions{agentStream: source})
	database := f.rig.database
	seedSightAgents(t, database)
	const hiddenReplay = `{"v":1,"kind":"hidden-replay"}`
	source.SetReplay(sightHiddenAgent, agentstream.Frame(hiddenReplay))
	source.SetHistory(sightHiddenAgent, "probe", agentstream.Frame(sightHistoryPage(sightHiddenAgent)))

	history := func(version, session, login string) *httptest.ResponseRecorder {
		return dispatchRequest(t, f.rig.handler, http.MethodGet, version+"/agents/"+session+"/stream/history?before=probe", nil, login)
	}
	for _, version := range []string{"/api/v1", "/api/v2"} {
		silent := history(version, sightSeenAgent, sightOutsider)
		requireHistoryRefusal(t, silent, apicode.AgentHistoryNoAnswer)
		if hidden := history(version, sightHiddenAgent, sightOutsider); hidden.Code != silent.Code || hidden.Body.String() != silent.Body.String() {
			t.Errorf("%s history of HIDDEN's agent as %s: %d %s, and of a session nobody answers for %d %s; want one answer",
				version, sightOutsider, hidden.Code, hidden.Body.String(), silent.Code, silent.Body.String())
		}
		requireHistoryPage(t, history(version, sightHiddenAgent, sightControl), sightHistoryPage(sightHiddenAgent))
	}
	// The answer the hidden read was held to is the relay's: once SEEN's agent answers, its page
	// reaches sightOutsider.
	source.SetHistory(sightSeenAgent, "probe", agentstream.Frame(sightHistoryPage(sightSeenAgent)))
	requireHistoryPage(t, history("/api/v2", sightSeenAgent, sightOutsider), sightHistoryPage(sightSeenAgent))

	outsider := sockets.dialBuild(t, "dev", asUser(sightOutsider))
	outsider.subscribeAgent(t, "hidden", sightHiddenAgent)
	if data := outsider.agentFrame(t, "hidden", agentEventResponder); data != string(responderEvent(false)) {
		t.Fatalf("%s's view of HIDDEN's agent opened with %s, want the no-responder verdict", sightOutsider, data)
	}
	if viewers, watches := source.Viewers(sightHiddenAgent), source.Watches(sightHiddenAgent); viewers != 0 || watches != 0 {
		t.Fatalf("%s's view of HIDDEN's agent left %d viewers on the session and watched it %d times, want neither", sightOutsider, viewers, watches)
	}
	control := sockets.dialBuild(t, "dev", asUser(sightControl))
	control.subscribeAgent(t, "hidden", sightHiddenAgent)
	if data := control.agentFrame(t, "hidden", agentEventResponder); data != string(responderEvent(true)) {
		t.Fatalf("%s's view of HIDDEN's agent opened with %s, want the session responding", sightControl, data)
	}
	if data := control.agentFrame(t, "hidden", agentEventReplay); data != hiddenReplay {
		t.Fatalf("%s's view of HIDDEN's agent replayed %s, want %s", sightControl, data, hiddenReplay)
	}
	// A frame the session publishes reaches each viewer subscribed to it then, which is
	// sightControl's view alone.
	if viewers := source.Viewers(sightHiddenAgent); viewers != 1 {
		t.Fatalf("HIDDEN's agent holds %d viewers, want %s's alone", viewers, sightControl)
	}
	const hiddenFrame = `{"v":1,"kind":"message","seq":1}`
	source.Publish(sightHiddenAgent, agentstream.Frame(hiddenFrame))
	if data := control.agentFrame(t, "hidden", agentEventFrame); data != hiddenFrame {
		t.Fatalf("%s's view of HIDDEN's agent got %s, want %s", sightControl, data, hiddenFrame)
	}

	source.SetResponder(sightSeenAgent, true)
	outsider.subscribeAgent(t, "seen", sightSeenAgent)
	if data := outsider.agentFrame(t, "seen", agentEventResponder); data != string(responderEvent(true)) {
		t.Fatalf("%s's view of SEEN's agent opened with %s, want the session responding", sightOutsider, data)
	}
	const before, after = `{"v":1,"kind":"message","seq":1}`, `{"v":1,"kind":"message","seq":2}`
	source.Publish(sightSeenAgent, agentstream.Frame(before))
	if data := outsider.agentFrame(t, "seen", agentEventFrame); data != before {
		t.Fatalf("%s's view of SEEN's agent got %s, want %s", sightOutsider, data, before)
	}
	seedExec(t, database, "place SEEN's agent in HIDDEN too", `insert into session_projects (session_id, project_key) values ($1, $2)`,
		sightSeenAgent, sightHidden)
	source.Publish(sightSeenAgent, agentstream.Frame(after))
	if reason := outsider.endedAs(t, "seen"); reason != liveEndedBehind {
		t.Fatalf("%s's view of SEEN's agent once it acted in HIDDEN ended %s, want %s", sightOutsider, reason, liveEndedBehind)
	}
	outsider.subscribeAgent(t, "seen", sightSeenAgent)
	if data := outsider.agentFrame(t, "seen", agentEventResponder); data != string(responderEvent(false)) {
		t.Fatalf("%s's view of SEEN's agent opened again with %s, want the no-responder verdict", sightOutsider, data)
	}
	if viewers := source.Viewers(sightSeenAgent); viewers != 0 {
		t.Fatalf("SEEN's agent holds %d viewers once %s may no longer read it, want none", viewers, sightOutsider)
	}
}

// TestAHistoryPageOfASessionHiddenWhileItWasAskedIsRefused: while no project is private,
// sightOutsider asks for the history of a session that acted in HIDDEN, and HIDDEN turns private
// while the relay asks the session for the page. The page does not go out: the read is answered
// byte for byte as a read of a session nobody answers for. sightControl, on HIDDEN's list and tied
// to the session, asked the same way, is answered the page.
func TestAHistoryPageOfASessionHiddenWhileItWasAskedIsRefused(t *testing.T) {
	t.Parallel()
	memory := agentstream.NewMemory()
	memory.SetHistory(sightHiddenAgent, "probe", agentstream.Frame(sightHistoryPage(sightHiddenAgent)))
	var f *sightFixture
	asked := 0
	source := &historyTestSource{Memory: memory, history: func(ctx context.Context, session, cursor string) (agentstream.Frame, error) {
		if session == sightHiddenAgent {
			asked++
			accessWrite(t, f.rig.database, "make HIDDEN private while its session's page is asked for", func(tx pgx.Tx) error {
				_, _, err := access.SetVisibility(context.Background(), tx, f.rig.deps.Events, sightHidden, model.ProjectPrivate, model.Actor{Kind: "user", ID: "alice"})
				return err
			})
		}
		return memory.History(ctx, session, cursor)
	}}
	f = sightFixtureOn(t, newBrokerTokenRigOn(t, testServerOptions{agentStream: source}), nil)
	seedSightAgents(t, f.rig.database)
	history := func(session, login string) *httptest.ResponseRecorder {
		return dispatchRequest(t, f.rig.handler, http.MethodGet, "/api/v2/agents/"+session+"/stream/history?before=probe", nil, login)
	}

	f.hiddenNoLonger(t)
	hidden := history(sightHiddenAgent, sightOutsider)
	if asked != 1 {
		t.Fatalf("the relay was asked for HIDDEN's agent's page %d times, want once: %s's read passes the check before the page while no project is private",
			asked, sightOutsider)
	}
	silent := history(sightSeenAgent, sightOutsider)
	requireHistoryRefusal(t, silent, apicode.AgentHistoryNoAnswer)
	if hidden.Code != silent.Code || hidden.Body.String() != silent.Body.String() {
		t.Errorf("the history of HIDDEN's agent as %s, once HIDDEN turned private while it was asked: %d %s, and of a session nobody answers for %d %s; want one answer",
			sightOutsider, hidden.Code, hidden.Body.String(), silent.Code, silent.Body.String())
	}

	f.hiddenNoLonger(t)
	requireHistoryPage(t, history(sightHiddenAgent, sightControl), sightHistoryPage(sightHiddenAgent))
	if asked != 2 {
		t.Fatalf("the relay was asked for HIDDEN's agent's page %d times, want twice", asked)
	}
}

// requestRead marks the context of the one request requestReads hands its commit.
type requestRead struct{}

// requestReads hands between only the statements run on a context that carries requestRead, so a
// read another goroutine runs on the same tables, a background RecordedViewer among them, neither
// sets the armed commit off nor waits for it. It keeps the person ($1) each such read of what a
// caller sees (access.VisibleProjectsSQL) binds, in the order they started, and the count of them
// as the commit ran (firedAt), so the test reads whose read the commit ended and what came after.
type requestReads struct {
	between *storetest.CommitBetweenReads
	mu      sync.Mutex
	persons []string
	firedAt int
}

func (r *requestReads) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if ctx.Value(requestRead{}) == nil {
		return ctx
	}
	if strings.Contains(data.SQL, access.Marker+"VisibleProjectsSQL */") && len(data.Args) > 0 {
		person := ""
		if login, named := data.Args[0].(*string); named && login != nil {
			person = *login
		}
		r.mu.Lock()
		r.persons = append(r.persons, person)
		r.mu.Unlock()
	}
	return r.between.TraceQueryStart(ctx, conn, data)
}

func (r *requestReads) TraceQueryEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryEndData) {
	r.between.TraceQueryEnd(ctx, conn, data)
}

// arm arms between with commit, noting how many reads of what a caller sees had started as it ran.
func (r *requestReads) arm(commit func()) {
	r.between.Arm(func() {
		r.mu.Lock()
		r.firedAt = len(r.persons)
		r.mu.Unlock()
		commit()
	})
}

// TestAnAccessChangeHeardWhileTheHistoryPagesLastReadRunsIsRefused: while no project is private,
// sightOutsider asks for the history of a session that acted in HIDDEN. HIDDEN turns private, and
// the process hears of it, at the end of the route's read of what sightOutsider sees that follows
// the page (storetest.CommitBetweenReads, handed that request's statements alone by requestReads),
// after that read's snapshot, which still holds no private project. The read spans an access
// change, so the route reads again, and the page does not go out: the read is answered byte for
// byte as a read of a session nobody answers for.
func TestAnAccessChangeHeardWhileTheHistoryPagesLastReadRunsIsRefused(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	reads := &requestReads{between: storetest.NewCommitBetweenReads(access.Marker + "VisibleProjectsSQL */")}
	memory := agentstream.NewMemory()
	memory.SetHistory(sightHiddenAgent, "probe", agentstream.Frame(sightHistoryPage(sightHiddenAgent)))
	var f *sightFixture
	asked := 0
	// The page's hook arms the commit, so the request's next read of what a caller sees, the
	// route's read past the page, ends with it. The commit runs on database, which is not traced,
	// as the listener's handlers would hear it: the private watch moved first, then the server's
	// hook.
	source := &historyTestSource{Memory: memory, history: func(ctx context.Context, session, cursor string) (agentstream.Frame, error) {
		if session == sightHiddenAgent {
			asked++
			reads.arm(func() {
				background := context.Background()
				tx, err := database.Pool.Begin(background)
				if err == nil {
					defer tx.Rollback(background)
					if _, _, err = access.SetVisibility(background, tx, f.rig.deps.Events, sightHidden, model.ProjectPrivate, model.Actor{Kind: "user", ID: "alice"}); err == nil {
						err = tx.Commit(background)
					}
				}
				if err != nil {
					t.Errorf("make HIDDEN private once the read past the page took its snapshot: %v", err)
					return
				}
				f.rig.served.deps.PrivateWatch.Moved()
				f.rig.served.accessChanged()
			})
		}
		return memory.History(ctx, session, cursor)
	}}
	f = sightFixtureOn(t, newBrokerTokenRigOn(t, testServerOptions{store: database, tracer: reads, agentStream: source}), nil)
	seedSightAgents(t, f.rig.database)
	const target = "/api/v2/agents/" + sightHiddenAgent + "/stream/history?before=probe"

	f.hiddenNoLonger(t)
	request := newDispatchRequest(t, http.MethodGet, target, nil, sightOutsider)
	hidden := httptest.NewRecorder()
	f.rig.handler.ServeHTTP(hidden, request.WithContext(context.WithValue(request.Context(), requestRead{}, true)))
	if asked != 1 || !reads.between.Fired() {
		t.Fatalf("the relay was asked for the page %d times and the change came %t (answered %d %s); want once and true, or nothing here is tested",
			asked, reads.between.Fired(), hidden.Code, hidden.Body.String())
	}
	reads.mu.Lock()
	persons, firedAt := reads.persons, reads.firedAt
	reads.mu.Unlock()
	if firedAt < 1 || persons[firedAt-1] != sightOutsider {
		t.Fatalf("the change came at the end of read %d of what a caller sees, of %q; want a read of %s's", firedAt, persons, sightOutsider)
	}
	if len(persons) == firedAt {
		t.Errorf("the route read what %s sees %d times, the last ending with the change; want it read again past the change", sightOutsider, len(persons))
	}
	silent := dispatchRequest(t, f.rig.handler, http.MethodGet, "/api/v2/agents/"+sightSeenAgent+"/stream/history?before=probe", nil, sightOutsider)
	requireHistoryRefusal(t, silent, apicode.AgentHistoryNoAnswer)
	if hidden.Code != silent.Code || hidden.Body.String() != silent.Body.String() {
		t.Errorf("the history of HIDDEN's agent as %s, once HIDDEN turned private as the read past the page ran: %d %s, and of a session nobody answers for %d %s; want one answer",
			sightOutsider, hidden.Code, hidden.Body.String(), silent.Code, silent.Body.String())
	}
}

// TestAHiddenAgentViewEndsOnceItsSessionIsReadable: sightOutsider's view of a session that acted in
// SEEN and is tied to nobody is told that nobody answers, and keeps that answer through a re-arm
// that finds the session still hidden; the re-arm after the session is tied to sightOutsider ends
// the view (behind), and the view the page opens again relays the session.
//
// The server's clock is a fake only the test moves, so the view asks again only at the re-arm the
// test moves it to, and the next re-arm armed shows the one before has done its read
// (clock.Ticker).
func TestAHiddenAgentViewEndsOnceItsSessionIsReadable(t *testing.T) {
	t.Parallel()
	source := agentstream.NewMemory()
	source.SetResponder(sightSeenAgent, true)
	fake := clocktest.New(time.Now())
	f, sockets := newAgentSightRig(t, testServerOptions{agentStream: source, clock: fake})
	seedExec(t, f.rig.database, "place SEEN's agent in SEEN", `insert into session_projects (session_id, project_key) values ($1, $2)`,
		sightSeenAgent, sightSeen)
	outsider := sockets.dialBuild(t, "dev", asUser(sightOutsider))
	first := fake.Now().Add(agentStreamWatchInterval)
	early := armedCountAt(fake, first)
	outsider.subscribeAgent(t, "agent", sightSeenAgent)
	if data := outsider.agentFrame(t, "agent", agentEventResponder); data != string(responderEvent(false)) {
		t.Fatalf("%s's view of a session tied to nobody opened with %s, want the no-responder verdict", sightOutsider, data)
	}
	fake.AwaitArmedCountAt(t, "the hidden view's first re-arm", first, early+1)
	second := first.Add(agentStreamWatchInterval)
	early = armedCountAt(fake, second)
	fake.Set(first)
	fake.AwaitArmedCountAt(t, "the hidden view's next re-arm, once the first found the session still hidden", second, early+1)
	if viewers, watches := source.Viewers(sightSeenAgent), source.Watches(sightSeenAgent); viewers != 0 || watches != 0 {
		t.Fatalf("the hidden view left %d viewers on the session and watched it %d times, want neither", viewers, watches)
	}
	seedExec(t, f.rig.database, "tie SEEN's agent to "+sightOutsider, `insert into session_owners (session_id, login) values ($1, $2)`,
		sightSeenAgent, sightOutsider)
	fake.Set(second)
	if reason := outsider.endedAs(t, "agent"); reason != liveEndedBehind {
		t.Fatalf("the hidden view, at the re-arm after its session was tied to %s, ended %s, want %s", sightOutsider, reason, liveEndedBehind)
	}
	outsider.subscribeAgent(t, "agent", sightSeenAgent)
	if data := outsider.agentFrame(t, "agent", agentEventResponder); data != string(responderEvent(true)) {
		t.Fatalf("%s's view of the session tied to it opened with %s, want the session responding", sightOutsider, data)
	}
	const frame = `{"v":1,"kind":"message","seq":1}`
	source.Publish(sightSeenAgent, agentstream.Frame(frame))
	if data := outsider.agentFrame(t, "agent", agentEventFrame); data != frame {
		t.Fatalf("%s's view of the session tied to it got %s, want %s", sightOutsider, data, frame)
	}
}

// TestAViewerThatSeesEveryRowJudgesAnAgentSessionWithNoStatement: the server's own viewer, an open
// viewer while no project is private and the session's own viewer read a session's conversation
// with no statement, and a viewer that does not see every row is judged by a statement the count
// sees.
func TestAViewerThatSeesEveryRowJudgesAnAgentSessionWithNoStatement(t *testing.T) {
	t.Parallel()
	counter := &roundTrips{}
	_, _, _, served := newRegisteredTestServer(t, testServerOptions{tracer: counter})
	ctx := context.WithValue(t.Context(), countedRead{}, true)
	for name, viewer := range map[string]model.Viewer{
		"the server's own viewer":                    *model.ServerViewer,
		"an open viewer while no project is private": {Person: sightOutsider, Open: true},
		"the session's own viewer":                   {Session: plannerSessionID, Open: true, AnyPrivate: true},
	} {
		if hidden, err := served.agentSessionHidden(ctx, viewer, plannerSessionID); err != nil || hidden {
			t.Errorf("%s: hidden %t, %v; want the session read", name, hidden, err)
		}
		if statements := counter.take(); len(statements) != 0 {
			t.Errorf("%s was judged with %d statements, want none:\n%s", name, len(statements), strings.Join(statements, "\n"))
		}
	}
	outsider := model.Viewer{Person: sightOutsider, Open: true, AnyPrivate: true}
	if hidden, err := served.agentSessionHidden(ctx, outsider, plannerSessionID); err != nil || !hidden {
		t.Fatalf("an open viewer while a project is private, of a session tied to nobody: hidden %t, %v; want it hidden", hidden, err)
	}
	judged := false
	for _, statement := range counter.take() {
		judged = judged || strings.Contains(statement, "session_content_visible")
	}
	if !judged {
		t.Fatal("the count saw no statement judge the session for a viewer that does not see every row")
	}
}
