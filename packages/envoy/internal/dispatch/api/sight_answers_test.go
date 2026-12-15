package api

// sight_answers_test.go holds the read of a session's answers (heldSessionAnswers) to its caller's
// viewer where the answer's shape, and not an item, could name what the caller does not see: the
// publication at a cut of an item the caller may not read, and a session the caller may not see.

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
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
