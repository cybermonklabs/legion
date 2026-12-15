package api

// sight_sockets_test.go holds the events view of GET /ws/live to what its socket's caller sees
// (live_events.go): a live socket of a caller who does not see HIDDEN is sent no event of HIDDEN's
// and no message of HIDDEN's session while HIDDEN is private, stops being sent them from the moment
// HIDDEN turns private, and is replayed only what its caller sees.

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// newSightSocketFixture is the sight fixture (sightFixtureOn, seed run before HIDDEN turns
// private) on a server behind a real listener and run on a lifetime, so Register mounts GET
// /ws/live as production does, and the rig that opens its sockets.
func newSightSocketFixture(t *testing.T, seed func(*sightFixture)) (*sightFixture, *liveSocketRig) {
	t.Helper()
	lifetime, stop := context.WithCancel(t.Context())
	rig := newBrokerTokenRigOn(t, testServerOptions{lifetime: lifetime})
	listening := httptest.NewServer(rig.handler)
	testcleanup.Add(t, listening.Close)
	host := strings.TrimPrefix(listening.URL, "http://")
	sockets := &liveSocketRig{
		handler: rig.handler, database: rig.database, served: rig.served, host: host, url: "ws://" + host + "/ws/live", stop: stop,
	}
	return sightFixtureOn(t, rig, seed), sockets
}

// tiedToAlice ties HIDDEN's session to alice, HIDDEN's owner (session_owners), so a viewer who sees
// HIDDEN reads the session's conversation (access.SessionContentClause), as seedHiddenConversation
// ties it.
func tiedToAlice(t *testing.T) func(*sightFixture) {
	return func(f *sightFixture) {
		seedExec(t, f.rig.database, "tie HIDDEN's session to alice", `insert into session_owners (session_id, login) values ($1, 'alice')`,
			f.hiddenSession)
	}
}

// sightComment is the id of alice's comment on issue.
func sightComment(t *testing.T, f *sightFixture, issue, body string) string {
	t.Helper()
	return seededRowID(t, "alice's comment on "+issue, http.StatusCreated,
		dispatchRequest(t, f.rig.handler, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{"body": body}, "alice"))
}

// sightDirectMessage is the id of sightControl's direct message to HIDDEN's session.
func sightDirectMessage(t *testing.T, f *sightFixture, body string) string {
	t.Helper()
	return seededRowID(t, sightControl+"'s direct message to HIDDEN's session", http.StatusCreated,
		dispatchRequest(t, f.rig.handler, http.MethodPost, "/api/v1/agents/"+f.hiddenSession+"/messages",
			map[string]any{"body": body, "delivery": "btw"}, sightControl))
}

// sightFeedEvent is what a socket test reads of the event an event frame carries.
type sightFeedEvent struct {
	ID      int64           `json:"id"`
	Type    string          `json:"type"`
	Project string          `json:"project"`
	Payload json.RawMessage `json:"payload"`
}

func readSightFeedEvent(t *testing.T, frame LiveEventFrame) sightFeedEvent {
	t.Helper()
	var event sightFeedEvent
	if err := json.Unmarshal(frame.Event, &event); err != nil {
		t.Fatalf("decode the event of frame %+v: %v", frame, err)
	}
	return event
}

// isComment reports whether event is the comment.created of the comment id.
func (event sightFeedEvent) isComment(id string) bool {
	var payload struct {
		ID string `json:"id"`
	}
	return event.Type == "comment.created" && json.Unmarshal(event.Payload, &payload) == nil && payload.ID == id
}

// feedThrough reads sub's frames on client until the comment.created of the comment marker,
// failing on any frame that is not one of sub's events, and answers every frame it read, marker's
// last.
func feedThrough(t *testing.T, client *socketClient, sub, marker string) []LiveEventFrame {
	t.Helper()
	var read []LiveEventFrame
	for {
		frame := eventFeedEvent(t, client, sub)
		read = append(read, frame)
		if readSightFeedEvent(t, frame).isComment(marker) {
			return read
		}
	}
}

// namedIn is each of names that some event of frames carries.
func namedIn(frames []LiveEventFrame, names ...string) []string {
	var named []string
	for _, name := range names {
		if slices.ContainsFunc(frames, func(frame LiveEventFrame) bool { return bytes.Contains(frame.Event, []byte(name)) }) {
			named = append(named, name)
		}
	}
	return named
}

// TestALiveSocketCarriesNoHiddenRowAndNoHiddenSessionsMessage: while HIDDEN is private,
// sightOutsider's and sightRestricted's sockets, each subscribed to the event feed, are sent alice's
// comment on SEEN's issue and no frame naming HIDDEN's issue, alice's comment on it written before,
// sightControl's direct message to HIDDEN's session or that session. sightControl's socket, which
// sees HIDDEN and the session's conversation, is sent each of those names: the same writes reach a
// socket that sees them.
func TestALiveSocketCarriesNoHiddenRowAndNoHiddenSessionsMessage(t *testing.T) {
	t.Parallel()
	f, sockets := newSightSocketFixture(t, tiedToAlice(t))
	clients := map[string]*socketClient{}
	for _, login := range []string{sightOutsider, sightRestricted, sightControl} {
		clients[login] = sockets.dialBuild(t, "dev", asUser(login))
		subscribeEvents(t, clients[login], "feed", nil)
	}
	comment := sightComment(t, f, f.hidden.issue, "A remark on HIDDEN's work.")
	message := sightDirectMessage(t, f, "A note for HIDDEN's session.")
	marker := sightComment(t, f, f.seen.issue, "A remark on SEEN's work.")
	hidden := []string{f.hidden.issue, comment, message, f.hiddenSession}
	for _, login := range []string{sightOutsider, sightRestricted} {
		if named := namedIn(feedThrough(t, clients[login], "feed", marker), hidden...); len(named) > 0 {
			t.Errorf("%s's socket was sent %v, of HIDDEN's", login, named)
		}
	}
	if named := namedIn(feedThrough(t, clients[sightControl], "feed", marker), hidden...); len(named) != len(hidden) {
		t.Errorf("%s's socket, which sees HIDDEN, was sent %v of %v", sightControl, named, hidden)
	}
}

// TestALiveSocketStopsCarryingWhatItsViewerLost: while no project is private, sightOutsider's socket
// is sent alice's comment on HIDDEN's issue, so the socket carries HIDDEN's events while its caller
// sees them. HIDDEN then turns private: the subscription ends (behind), and subscribed again from
// the last event it was sent, the socket is sent alice's next comment on SEEN's issue and, past
// HIDDEN's switch, no event of HIDDEN's and no frame naming HIDDEN's issue, either comment on it,
// sightControl's direct message to HIDDEN's session or that session.
func TestALiveSocketStopsCarryingWhatItsViewerLost(t *testing.T) {
	t.Parallel()
	f, sockets := newSightSocketFixture(t, nil)
	f.hiddenNoLonger(t)
	outsider := sockets.dialBuild(t, "dev", asUser(sightOutsider))
	last := subscribeEvents(t, outsider, "feed", nil)
	public := sightComment(t, f, f.hidden.issue, "A remark on HIDDEN while it is public.")
	for _, frame := range feedThrough(t, outsider, "feed", public) {
		last = readSightFeedEvent(t, frame).ID
	}

	accessWrite(t, f.rig.database, "make HIDDEN private again", func(tx pgx.Tx) error {
		_, _, err := access.SetVisibility(t.Context(), tx, f.rig.deps.Events, sightHidden, model.ProjectPrivate, model.Actor{Kind: "user", ID: "alice"})
		return err
	})
	switched, err := strconv.ParseInt(f.lookup(`select max(id)::text from events where project_key = $1 and type = 'project.access_changed'`, sightHidden), 10, 64)
	if err != nil {
		t.Fatalf("read the event of HIDDEN's switch to private: %v", err)
	}
	var sent []LiveEventFrame
	for ended := false; !ended; {
		switch frame := eventFeedFrame(t, outsider, "the end of the subscription HIDDEN's switch moved").(type) {
		case LiveEventFrame:
			sent = append(sent, frame)
			last = readSightFeedEvent(t, frame).ID
		case LiveEnded:
			if frame.Sub != "feed" || frame.Reason != liveEndedBehind {
				t.Fatalf("frame = %+v, want feed's end as behind", frame)
			}
			ended = true
		default:
			t.Fatalf("frame = %+v, want an event of feed or its end", frame)
		}
	}
	subscribeEventsStart(t, outsider, "feed", &last)
	private := sightComment(t, f, f.hidden.issue, "A remark on HIDDEN once it is private.")
	message := sightDirectMessage(t, f, "A note for HIDDEN's session once HIDDEN is private.")
	marker := sightComment(t, f, f.seen.issue, "A remark on SEEN once HIDDEN is private.")
	sent = append(sent, feedThrough(t, outsider, "feed", marker)...)
	hidden := []string{f.hidden.issue, public, private, message, f.hiddenSession}
	for _, frame := range sent {
		event := readSightFeedEvent(t, frame)
		if event.ID <= switched {
			continue
		}
		if named := namedIn([]LiveEventFrame{frame}, hidden...); event.Project == sightHidden || len(named) > 0 {
			t.Errorf("%s's socket was sent event %d of %s, naming %v, after HIDDEN's switch to private (event %d): %s",
				sightOutsider, event.ID, event.Project, named, switched, frame.Event)
		}
	}
}

// TestTheReplayReadsAsItsCaller: alice's comment on HIDDEN's issue, sightControl's direct message to
// HIDDEN's session and alice's comment on SEEN's issue are written while no socket is open, so the
// first subscription, which starts the relay's run at the log's newest event, is replayed every
// one of them, and so is the one after it. sightOutsider, resuming from before them, is replayed in
// full the SEEN comment and no frame naming HIDDEN's issue, its comment, the message or HIDDEN's
// session; sightControl, resuming from the same event, is replayed each of those names.
func TestTheReplayReadsAsItsCaller(t *testing.T) {
	t.Parallel()
	f, sockets := newSightSocketFixture(t, tiedToAlice(t))
	since := eventHead(t, f.rig.database)
	comment := sightComment(t, f, f.hidden.issue, "A remark on HIDDEN before anyone watched.")
	message := sightDirectMessage(t, f, "A note for HIDDEN's session before anyone watched.")
	marker := sightComment(t, f, f.seen.issue, "A remark on SEEN before anyone watched.")
	hidden := []string{f.hidden.issue, comment, message, f.hiddenSession}
	for _, viewer := range []struct {
		login string
		sees  bool
	}{{sightOutsider, false}, {sightControl, true}} {
		client := sockets.dialBuild(t, "dev", asUser(viewer.login))
		if start := subscribeEventsStart(t, client, "feed", &since); start != liveEventsStart("feed", since, true) {
			t.Fatalf("%s's events_start = %+v, want a complete replay after %d", viewer.login, start, since)
		}
		named := namedIn(feedThrough(t, client, "feed", marker), hidden...)
		if viewer.sees && len(named) != len(hidden) {
			t.Errorf("%s, who sees HIDDEN, was replayed %v of %v", viewer.login, named, hidden)
		}
		if !viewer.sees && len(named) > 0 {
			t.Errorf("%s was replayed %v, of HIDDEN's", viewer.login, named)
		}
	}
}

// sightStream is a gatedStream whose socket holds viewer.
type sightStream struct {
	*gatedStream
	viewer model.Viewer
}

func (stream sightStream) Viewer() model.Viewer { return stream.viewer }

// TestALiveRunReadsNothingForAViewerThatSeesEveryRow: a run of relayed events goes to the server's
// own viewer and to an open viewer while no project is private whole, as the relay encoded it, with
// no statement; for an open viewer while a project is private the run is judged by a statement the
// count sees, so the count can see one.
func TestALiveRunReadsNothingForAViewerThatSeesEveryRow(t *testing.T) {
	t.Parallel()
	counter := &roundTrips{}
	_, _, _, served := newRegisteredTestServer(t, testServerOptions{tracer: counter})
	ctx := context.WithValue(t.Context(), countedRead{}, true)
	// Ids no event holds, so the judged run keeps none of them.
	run := []relayedEvent{
		{Event: model.Event{ID: 1 << 60, Type: "issue.updated"}, Encoded: []byte(`{"id":1152921504606846976}`)},
		{Event: model.Event{ID: 1<<60 + 1, Type: "issue.updated"}, Encoded: []byte(`{"id":1152921504606846977}`)},
	}
	send := func(viewer model.Viewer) sightStream {
		stream := sightStream{gatedStream: newGatedStream(), viewer: viewer}
		close(stream.gate)
		if !served.sendRun(ctx, stream, "feed", sightOf(stream), run, 0) {
			t.Fatalf("the run to %+v ended its subscription", viewer)
		}
		return stream
	}
	for name, viewer := range map[string]model.Viewer{
		"the server's own viewer":                    *model.ServerViewer,
		"an open viewer while no project is private": {Person: sightOutsider, Open: true},
	} {
		stream := send(viewer)
		if statements := counter.take(); len(statements) != 0 {
			t.Errorf("%s was sent the run with %d statements, want none:\n%s", name, len(statements), strings.Join(statements, "\n"))
		}
		if sent := len(stream.frames); sent != len(run) {
			t.Errorf("%s was sent %d frames of a run of %d", name, sent, len(run))
		}
	}
	send(model.Viewer{Person: sightOutsider, Open: true, AnyPrivate: true})
	if !slices.ContainsFunc(counter.take(), func(statement string) bool { return strings.Contains(statement, "e.id = any($1)") }) {
		t.Fatal("the count saw no statement judge the run for a viewer that does not see every row")
	}
}

// TestARelayedEventKeepsWhatItsCallerDoesNotSee: a relayed event of SEEN's whose actor's act names
// HIDDEN's session, and whose payload names it under a field no rule of leftOutHiddenNames reads (as
// TestTheAnswerHoldAnswersNoNameItCouldNotHold's "recorder" does), goes to sightOutsider with the
// act's session left out and the field held "", encoded again, and the relay's own event, which
// every other subscriber is sent, still names the session.
//
// Controls: drop seenRelayedEvents' call of holdRelayed, and the encoding still names the session
// under "recorder"; drop its copy of the act, and the relay's own event loses the session.
func TestARelayedEventKeepsWhatItsCallerDoesNotSee(t *testing.T) {
	t.Parallel()
	f := sightFixtureOn(t, newBrokerTokenRigOn(t, testServerOptions{}), nil)
	id, err := strconv.ParseInt(f.lookup(`select max(id)::text from events where issue_key = $1`, f.seen.issue), 10, 64)
	if err != nil {
		t.Fatalf("read an event of SEEN's issue: %v", err)
	}
	relayed := relayedEvent{
		Event: model.Event{
			ID: id, Type: "comment.created", Project: sightSeen, Payload: json.RawMessage(`{"recorder":"` + f.hiddenSession + `"}`),
			Actor: model.Actor{Kind: "user", ID: "alice", Act: &model.ActorAct{Session: f.hiddenSession, SessionProven: true}},
		},
		Encoded: []byte(`{"relayed":true}`),
	}
	viewer, err := access.Resolve(t.Context(), f.rig.database.Pool, model.BrowserActor(sightOutsider))
	if err != nil {
		t.Fatalf("resolve %s: %v", sightOutsider, err)
	}
	seen, err := f.rig.served.seenRelayedEvents(t.Context(), viewer, []relayedEvent{relayed})
	if err != nil || len(seen) != 1 || seen[0].Event.Actor.Act == nil || seen[0].Event.Actor.Act.Session != "" ||
		bytes.Contains(seen[0].Encoded, []byte(f.hiddenSession)) || !bytes.Contains(seen[0].Encoded, []byte(`"recorder":""`)) {
		t.Fatalf("the event as %s sees it: %+v, %v; want it encoded again with no act session and recorder held \"\"", sightOutsider, seen, err)
	}
	if relayed.Event.Actor.Act.Session != f.hiddenSession || !relayed.Event.Actor.Act.SessionProven {
		t.Fatalf("the relay's own event's act is %+v after %s's pass, want HIDDEN's session still named", *relayed.Event.Actor.Act, sightOutsider)
	}
}

// childEventsIn is the type and the child of each child.* event frames carry, in order: the child
// "" where a read left its child_key out.
func childEventsIn(t *testing.T, frames []LiveEventFrame) []string {
	t.Helper()
	var children []string
	for _, frame := range frames {
		var event sightChildEvent
		if err := json.Unmarshal(frame.Event, &event); err != nil {
			t.Fatalf("decode the event of frame %+v: %v", frame, err)
		}
		if strings.HasPrefix(event.Type, "child.") {
			children = append(children, event.Type+" "+event.child(t))
		}
	}
	return children
}

// TestALiveSocketSendsNoEventOfAHiddenChildOfASeenParent: while HIDDEN is private, with every
// socket subscribed to the event feed, a SEEN child is added under SEEN's issue and moves to
// backlog, HIDDEN's child of SEEN's issue moves to backlog, and another HIDDEN issue is added under
// SEEN's issue and removed again, so SEEN's issue hears child.added, child.status and
// child.removed of HIDDEN's children between those of its SEEN child; then alice comments on SEEN's
// issue. sightOutsider's and sightRestricted's live sockets are sent the SEEN child's two events
// and no child.* event of a HIDDEN child, its child_key left out or not; sightControl's is sent
// every one. A socket of each opened afterwards and resuming from before the writes is replayed
// the same.
//
// Control: drop the `and not` hiddenChildEvent of relayedRunPass, and the live sockets of
// sightOutsider and sightRestricted are sent HIDDEN's children's events with child_key "" (as
// leaveOutNames leaves it out): "<login>'s live socket was sent the child events ["child.added
// <SEEN child>" "child.added " "child.status <SEEN child>" "child.status " "child.removed "], want
// only the SEEN child's ...". The replay half passes under that control: the replay reads the
// log's page (readSeenEventLog), whose own pass leaves those events out (eventLogPage.pass, which
// TestAHiddenChildIsNoEventOfItsSeenParent's control covers).
func TestALiveSocketSendsNoEventOfAHiddenChildOfASeenParent(t *testing.T) {
	t.Parallel()
	var seenChild, leaving string
	f, sockets := newSightSocketFixture(t, func(f *sightFixture) {
		file := func(project, title string) string {
			t.Helper()
			return createdIssue(t, "file "+title, f.rig.asPerson(t, http.MethodPost, "/api/v1/issues",
				map[string]any{"project": project, "title": title, "force": true})).Key
		}
		seenChild = file(sightSeen, "A SEEN child of SEEN's issue")
		leaving = file(sightHidden, "A HIDDEN issue that leaves SEEN's issue")
	})
	patch := func(key string, body map[string]any) {
		t.Helper()
		if patched := f.rig.asPerson(t, http.MethodPatch, "/api/v1/issues/"+key, body); patched.Code != http.StatusOK {
			t.Fatalf("PATCH %s %v: %d %s", key, body, patched.Code, patched.Body.String())
		}
	}
	logins := []string{sightOutsider, sightRestricted, sightControl}
	live := map[string]*socketClient{}
	for _, login := range logins {
		live[login] = sockets.dialBuild(t, "dev", asUser(login))
		subscribeEvents(t, live[login], "feed", nil)
	}
	before := eventHead(t, f.rig.database)
	patch(seenChild, map[string]any{"parent": f.seen.issue})
	patch(leaving, map[string]any{"parent": f.seen.issue})
	patch(seenChild, map[string]any{"status": "backlog"})
	patch(f.hiddenChild, map[string]any{"status": "backlog"})
	patch(leaving, map[string]any{"parent": nil})
	marker := sightComment(t, f, f.seen.issue, "A remark after the children moved.")

	seenOnly := []string{"child.added " + seenChild, "child.status " + seenChild}
	every := append(slices.Clone(seenOnly), "child.added "+leaving, "child.status "+f.hiddenChild, "child.removed "+leaving)
	check := func(how, login string, client *socketClient) {
		t.Helper()
		children := childEventsIn(t, feedThrough(t, client, "feed", marker))
		want := seenOnly
		if login == sightControl {
			want = every
		}
		for _, child := range want {
			if !slices.Contains(children, child) {
				t.Errorf("%s's %s socket was sent the child events %q, want each of %q", login, how, children, want)
				return
			}
		}
		if login != sightControl && slices.ContainsFunc(children, func(child string) bool { return !strings.HasSuffix(child, " "+seenChild) }) {
			t.Errorf("%s's %s socket was sent the child events %q, want only the SEEN child's %q", login, how, children, seenOnly)
		}
	}
	for _, login := range logins {
		check("live", login, live[login])
	}
	for _, login := range logins {
		resumed := sockets.dialBuild(t, "dev", asUser(login))
		if start := subscribeEventsStart(t, resumed, "feed", &before); start != liveEventsStart("feed", before, true) {
			t.Fatalf("%s's events_start = %+v, want a complete replay after %d", login, start, before)
		}
		check("replayed", login, resumed)
	}
}
