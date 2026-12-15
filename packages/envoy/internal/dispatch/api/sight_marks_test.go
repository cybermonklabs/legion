package api

// sight_marks_test.go holds the caller's own marks to its viewer where they name a row of a
// project it does not see: a position of the Dismissed view past every dismissal it may read
// answers as a position past every dismissal, and a write of its state on an issue it does not see
// answers as the same write on a key no issue holds.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

// TestADismissedPositionPastAHiddenDismissalAnswersAsNothingReachesIt: sightOutsider writes in a
// comment thread on HIDDEN's issue while HIDDEN is public, alice replies, and sightOutsider
// dismisses it, its one dismissal. While HIDDEN is private, GET /api/v2/me/threads?state=dismissed
// with that dismissal's position as after answers sightOutsider the 400 POSITION_INVALID a position
// past every dismissal answers, in the same words but for the position; once HIDDEN is public it
// answers 200.
func TestADismissedPositionPastAHiddenDismissalAnswersAsNothingReachesIt(t *testing.T) {
	t.Parallel()
	rig := newBrokerTokenRigOn(t, testServerOptions{testHooks: true})
	var thread string
	f := sightFixtureOn(t, rig, func(f *sightFixture) {
		seedMember(t, rig.database, rig.deps, sightOutsider, "full", "")
		thread = seededRowID(t, "the outsider's comment on HIDDEN's issue", http.StatusCreated,
			dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues/"+f.hidden.issue+"/comments",
				map[string]any{"body": "The outsider's remark on HIDDEN."}, sightOutsider))
		seededRowID(t, "alice's reply to the outsider's comment", http.StatusCreated,
			dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues/"+f.hidden.issue+"/comments",
				map[string]any{"body": "Alice's reply on HIDDEN.", "reply_to": thread}, "alice"))
		if dismissed := dismissRows(t, rig.handler, rig.database, sightOutsider, inboxDismissReplyPrefix+thread); dismissed != 1 {
			t.Fatalf("%s's dismissal of its thread on HIDDEN's issue changed %d threads, want 1", sightOutsider, dismissed)
		}
	})
	at := threadDismissal(t, rig.database, sightOutsider, thread)
	if at == nil {
		t.Fatalf("%s holds no dismissal of its thread %s on HIDDEN's issue", sightOutsider, thread)
	}
	hidden := at.UTC().Format(time.RFC3339Nano) + "," + thread
	nothing := at.Add(time.Hour).UTC().Format(time.RFC3339Nano) + "," + thread
	threadsAfter := func(t *testing.T, after string) *httptest.ResponseRecorder {
		t.Helper()
		return dispatchRequest(t, rig.handler, http.MethodGet,
			"/api/v2/me/threads?"+url.Values{"state": {myRepliesStateDismissed}, "after": {after}}.Encode(), nil, sightOutsider)
	}

	nobody := threadsAfter(t, nothing)
	refused := gateRefusalOf(nobody)
	if nobody.Code != http.StatusBadRequest || refused.Code != apicode.PositionInvalid.Name() {
		t.Fatalf("after=%s, past every dismissal, as %s: %d %s, want 400 %s", nothing, sightOutsider, nobody.Code,
			nobody.Body.String(), apicode.PositionInvalid.Name())
	}
	want := refusalAnswer{Code: refused.Code, Error: strings.Replace(refused.Error, nothing, hidden, 1)}
	if answer := threadsAfter(t, hidden); answer.Code != nobody.Code || gateRefusalOf(answer) != want {
		t.Errorf("after=%s, the position of a dismissal on HIDDEN, as %s while HIDDEN is private: %d %s, want %d %+v",
			hidden, sightOutsider, answer.Code, answer.Body.String(), nobody.Code, want)
	}

	f.hiddenNoLonger(t)
	if answer := threadsAfter(t, hidden); answer.Code != http.StatusOK {
		t.Errorf("after=%s as %s once HIDDEN is public: %d %s, want 200", hidden, sightOutsider, answer.Code, answer.Body.String())
	}
}

// TestAMissingOrHiddenIssuesStateAnswers404: sightOutsider's PUT /api/v1/me/issues/{key}/state of a
// key no issue holds, and of HIDDEN's issue, which it does not see, each answer 404
// ISSUE_NOT_FOUND naming the key and write no row of user_issue_state; sightControl's PUT of
// HIDDEN's issue answers 200 and writes its row.
func TestAMissingOrHiddenIssuesStateAnswers404(t *testing.T) {
	t.Parallel()
	f := newSightFixture(t)
	body := map[string]any{"pinned": true}
	rows := func(t *testing.T, login, key string) int {
		t.Helper()
		var count int
		if err := f.rig.database.Pool.QueryRow(context.Background(),
			`select count(*) from user_issue_state where login = $1 and issue_key = $2`, login, key).Scan(&count); err != nil {
			t.Fatalf("count %s's state rows of %s: %v", login, key, err)
		}
		return count
	}
	for _, key := range []string{sightHidden + "-404", f.hidden.issue} {
		path := "/api/v1/me/issues/" + key + "/state"
		answer := dispatchRequest(t, f.rig.handler, http.MethodPut, path, body, sightOutsider)
		want := refusalAnswer{Code: apicode.IssueNotFound.V1Name(), Error: "no issue " + key}
		if answer.Code != http.StatusNotFound || gateRefusalOf(answer) != want {
			t.Errorf("PUT %s as %s: %d %s, want 404 %+v", path, sightOutsider, answer.Code, answer.Body.String(), want)
		}
		if written := rows(t, sightOutsider, key); written != 0 {
			t.Errorf("PUT %s as %s wrote %d state rows, want none", path, sightOutsider, written)
		}
	}

	path := "/api/v1/me/issues/" + f.hidden.issue + "/state"
	if taken := dispatchRequest(t, f.rig.handler, http.MethodPut, path, body, sightControl); taken.Code != http.StatusOK {
		t.Fatalf("PUT %s as %s, who sees HIDDEN: %d %s, want 200", path, sightControl, taken.Code, taken.Body.String())
	}
	if written := rows(t, sightControl, f.hidden.issue); written != 1 {
		t.Errorf("PUT %s as %s wrote %d state rows, want its one", path, sightControl, written)
	}
}
