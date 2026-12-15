package api

// sight_answers_test.go holds reads to their caller's viewer where the answer's shape, and not an
// item, could name what the caller does not see: a session's answers (heldSessionAnswers) at a cut,
// where an item the caller may not read could leave the answer's publication unknown, and for a
// session the caller may not see; and a conversation read by the id of a reply the caller may read
// whose root it may not (readableThreadAs).

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// deliverSightComment records the session's own topic among the destinations of the person's
// comment.created event of comment, settled at the event's own time where settled is set, and left
// unsettled otherwise, as an outbox attempt that recorded the destination and settled nothing
// leaves it. It fails unless exactly one such event changed.
func deliverSightComment(t *testing.T, f *sightFixture, comment, session string, settled bool) {
	t.Helper()
	tag, err := f.rig.database.Pool.Exec(context.Background(), `
		update events set published_destinations = array[$2::text],
		       published_at = case when $3::boolean then created_at end
		where type = 'comment.created' and payload->>'id' = $1 and actor->>'kind' = 'user'
	`, comment, contracts.LegacyAgentSubject(session), settled)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("deliver the person's comment %s to %s (settled %t): %s, %v", comment, session, settled, tag, err)
	}
}

// TestAHiddenItemsPublicationAtACutLeavesTheAnswersShapeAlone: a session that acted in SEEN alone
// has SEEN's comment, settled before the cut, as its answer at the cut; then HIDDEN's comment, also
// written before the cut, records the session's topic without being settled, so its publication by
// the cut is unknown. GET /api/v1/agents/<session>/answers at the cut (/api/v2's read holds no
// history) answers sightOutsider and sightRestricted, who do not see HIDDEN, byte for byte as before
// HIDDEN's comment named the session, SEEN's comment among its items, and leaves nothing out. The
// control: it answers sightControl, who sees HIDDEN and so may read the unsettled comment, with
// items and total left out, the shape a cut gives an item whose publication it cannot date.
func TestAHiddenItemsPublicationAtACutLeavesTheAnswersShapeAlone(t *testing.T) {
	t.Parallel()
	f := newSightFixture(t)
	const session = "session-of-SEEN-answers-0001"
	seedExec(t, f.rig.database, "place the session in SEEN", `insert into session_projects (session_id, project_key) values ($1, $2)`,
		session, sightSeen)
	deliverSightComment(t, f, f.seen.comment, session, true)
	cut := databaseCut(t, f.rig.database)
	target := withAsOf(t, "/api/v1/agents/"+session+"/answers", cut)
	read := func(login string) *httptest.ResponseRecorder {
		t.Helper()
		response := dispatchRequest(t, f.rig.handler, http.MethodGet, target, nil, login)
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s as %s: %d %s", target, login, response.Code, response.Body.String())
		}
		return response
	}
	before := map[string]string{}
	for _, login := range []string{sightOutsider, sightRestricted, sightControl} {
		before[login] = read(login).Body.String()
		if !strings.Contains(before[login], f.seen.comment) {
			t.Fatalf("GET %s as %s before HIDDEN's comment names the session: %s, want SEEN's comment %s",
				target, login, before[login], f.seen.comment)
		}
	}

	deliverSightComment(t, f, f.hidden.comment, session, false)
	for _, login := range []string{sightOutsider, sightRestricted} {
		after := read(login)
		if absent := after.Header().Get(contracts.DispatchAsOfAbsentHeader); after.Body.String() != before[login] || absent != "" {
			t.Errorf("GET %s as %s once HIDDEN's unsettled comment names the session: %.600s (absent %q); before it: %.600s; want one answer, nothing absent",
				target, login, after.Body.String(), absent, before[login])
		}
	}
	control := read(sightControl)
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(control.Body.Bytes(), &fields); err != nil {
		t.Fatalf("decode GET %s as %s: %v: %s", target, sightControl, err, control.Body.String())
	}
	if absent := control.Header().Get(contracts.DispatchAsOfAbsentHeader); absent != "/items,/total" || len(fields) != 2 ||
		fields["session_id"] == nil || fields["since"] == nil {
		t.Errorf("GET %s as %s once HIDDEN's unsettled comment names the session: %s (absent %q); want session_id and since alone, /items,/total absent",
			target, sightControl, control.Body.String(), absent)
	}
}

// TestAHiddenSessionsAnswersAnswerAsASessionNobodyHolds: SEEN's comment is delivered to HIDDEN's
// session, which acted in HIDDEN. GET /api/v1/agents/<HIDDEN's session>/answers and its /api/v2
// form answer sightOutsider and sightRestricted, who may not see that session, byte for byte as the
// same read of a session nobody holds, but for the session id the answer echoes, though each may
// read SEEN's comment. The control: each answers sightControl, who sees HIDDEN and so the session,
// with SEEN's comment.
func TestAHiddenSessionsAnswersAnswerAsASessionNobodyHolds(t *testing.T) {
	t.Parallel()
	f := newSightFixture(t)
	deliverSightComment(t, f, f.seen.comment, f.hiddenSession, true)
	const nobody = "session-nobody-holds-0001"
	start := time.Now().UTC().Add(-24 * time.Hour).Format(time.RFC3339)
	for _, read := range []struct{ prefix, query string }{
		{"/api/v1/agents/", url.Values{"since": {start}}.Encode()},
		{"/api/v2/agents/", url.Values{"from": {start}}.Encode()},
	} {
		hidden := read.prefix + f.hiddenSession + "/answers?" + read.query
		missing := read.prefix + nobody + "/answers?" + read.query
		for _, login := range []string{sightOutsider, sightRestricted} {
			answer := dispatchRequest(t, f.rig.handler, http.MethodGet, hidden, nil, login)
			unknown := dispatchRequest(t, f.rig.handler, http.MethodGet, missing, nil, login)
			if answer.Code != http.StatusOK || answer.Code != unknown.Code ||
				strings.ReplaceAll(answer.Body.String(), f.hiddenSession, nobody) != unknown.Body.String() {
				t.Errorf("GET %s as %s: %d %.600s; a session nobody holds: %d %.600s; want one answer but for the session id",
					hidden, login, answer.Code, answer.Body.String(), unknown.Code, unknown.Body.String())
			}
		}
		if seen := dispatchRequest(t, f.rig.handler, http.MethodGet, hidden, nil, sightControl); seen.Code != http.StatusOK ||
			!strings.Contains(seen.Body.String(), f.seen.comment) {
			t.Errorf("GET %s as %s: %d %.600s, want SEEN's comment %s", hidden, sightControl, seen.Code, seen.Body.String(), f.seen.comment)
		}
	}
}

// TestAConversationReadByAReplyWhoseRootStatesNoPartiesAnswersAsMissing: sightOutsider sends a
// direct message to a session that acted in SEEN alone and is tied to sightOutsider, and the
// session replies. Then the root's node states no parties, as a node written before message nodes
// stated their parties does until the backfill reaches it, while the reply's node still states
// sightOutsider and the session. So the sight gate passes sightOutsider the reply's id, and the
// root check refuses it the root. Each route that reads a conversation by a message's id
// (readableThreadAs) answers sightOutsider at the reply's id exactly as at an id no message has.
// No viewer that does not see every row may read a root that states no parties, so sightControl
// is refused too. The control: once no project is private, sightOutsider sees every row, and
// each route answers it 200 at the reply's id.
func TestAConversationReadByAReplyWhoseRootStatesNoPartiesAnswersAsMissing(t *testing.T) {
	t.Parallel()
	tour := newRouteTour(t)
	f := sightFixtureOn(t, sightTourRig(tour), nil)
	const session = "session-of-SEEN-thread-0001"
	seedExec(t, tour.database, "place the session in SEEN", `insert into session_projects (session_id, project_key) values ($1, $2)`,
		session, sightSeen)
	seedExec(t, tour.database, "tie the session to "+sightOutsider, `insert into session_owners (session_id, login) values ($1, $2)`,
		session, sightOutsider)
	root := seededRowID(t, sightOutsider+"'s direct message to the session", http.StatusCreated,
		dispatchRequest(t, tour.handler, http.MethodPost, "/api/v1/agents/"+session+"/messages",
			map[string]any{"body": "A note for the session.", "delivery": "aside"}, sightOutsider))
	reply := seededRowID(t, "the session's reply", http.StatusCreated,
		sessionRequest(t, tour.handler, http.MethodPost, "/api/v1/messages/"+root+"/reply", map[string]any{
			"actor": map[string]any{"kind": "session", "id": session}, "attempt": 1, "body": "The session answers.",
		}))
	awaitBackgroundWrites(t, tour.served)
	ctx := context.Background()
	if tag, err := tour.database.Pool.Exec(ctx, `update graph_nodes set parties = null where kind = 'message' and id = $1`, root); err != nil ||
		tag.RowsAffected() != 1 {
		t.Fatalf("take the parties off the root's node %s: %s, %v", root, tag, err)
	}
	outsider, err := access.Resolve(ctx, tour.database.Pool, model.BrowserActor(sightOutsider))
	if err != nil {
		t.Fatalf("resolve what %s sees: %v", sightOutsider, err)
	}
	var gatePasses bool
	if err := tour.database.Pool.QueryRow(ctx, sightStatements[projectPathMessage].statement, reply,
		access.VisibilityArgument(outsider)).Scan(&gatePasses); err != nil {
		t.Fatalf("read whether the gate passes %s the reply: %v", sightOutsider, err)
	}
	rootSeen, err := threadRootSeen(ctx, tour.database.Pool, outsider, root)
	if err != nil {
		t.Fatalf("read whether %s may read the root: %v", sightOutsider, err)
	}
	if !gatePasses || rootSeen {
		t.Fatalf("the gate passes %s the reply %s: %t, and the root %s: %t; want the reply passed and the root refused, the case the root check alone holds",
			sightOutsider, reply, gatePasses, root, rootSeen)
	}

	reads := []struct{ prefix, suffix string }{
		{"/api/v1/messages/", ""}, {"/api/v1/messages/", "/blocks"}, {"/api/v1/messages/", "/history"},
		{"/api/v2/messages/", ""}, {"/api/v2/messages/", "/corrections"},
	}
	for _, read := range reads {
		byReply := read.prefix + reply + read.suffix
		missing := read.prefix + uuid.NewString() + read.suffix
		for _, login := range []string{sightOutsider, sightControl} {
			answer := dispatchRequest(t, tour.handler, http.MethodGet, byReply, nil, login)
			nobody := dispatchRequest(t, tour.handler, http.MethodGet, missing, nil, login)
			if answer.Code != http.StatusNotFound || answer.Code != nobody.Code || answer.Body.String() != nobody.Body.String() {
				t.Errorf("GET %s as %s: %d %.600s; an id no message has: %d %.600s; want one 404", byReply, login,
					answer.Code, answer.Body.String(), nobody.Code, nobody.Body.String())
			}
		}
	}
	f.hiddenNoLonger(t)
	for _, read := range reads {
		byReply := read.prefix + reply + read.suffix
		if answer := dispatchRequest(t, tour.handler, http.MethodGet, byReply, nil, sightOutsider); answer.Code != http.StatusOK {
			t.Errorf("GET %s as %s once no project is private: %d %.600s, want 200", byReply, sightOutsider, answer.Code, answer.Body.String())
		}
	}
}
