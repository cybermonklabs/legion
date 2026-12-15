package api

// sight_event_sessions_test.go holds the event reads that leave out what their caller does not see
// (leaveOutHiddenNames) to the sessions it may not see (access.SessionClause): a session that acted
// in HIDDEN, which comments on SEEN's issue and which a message on SEEN's issue is sent to.

import (
	"encoding/json"
	"maps"
	"net/http"
	"strings"
	"testing"
)

// TestAnEventNamesNoSessionItsReaderMayNotSee: HIDDEN's session comments on SEEN's issue, and alice
// sends a message on SEEN's issue to that session, while every project is public. Once HIDDEN is
// private:
//   - sightOutsider's reads of SEEN's issue feed and of the event log, at both versions, hold the
//     comment's and the message's events and name the session nowhere;
//   - in the issue feed sightOutsider reads, the comment's event and its author are a session with
//     no id, and the message names no target;
//   - sightControl, who sees HIDDEN and so the session, reads its id in each of those reads.
func TestAnEventNamesNoSessionItsReaderMayNotSee(t *testing.T) {
	t.Parallel()
	rig := newBrokerTokenRigOn(t, testServerOptions{testHooks: true})
	var comment, message string
	f := sightFixtureOn(t, rig, func(f *sightFixture) {
		comment = seededRowID(t, "HIDDEN's session's comment on SEEN's issue", http.StatusCreated,
			sessionRequest(t, rig.handler, http.MethodPost, "/api/v1/issues/"+f.seen.issue+"/comments", map[string]any{
				"body": "A remark from another project's agent.", "actor": map[string]any{"kind": "session", "id": f.hiddenSession},
			}))
		message = seededRowID(t, "alice's message on SEEN's issue to HIDDEN's session", http.StatusCreated,
			dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues/"+f.seen.issue+"/messages", map[string]any{
				"body": "A question for that agent.", "target": "session:" + f.hiddenSession, "delivery": "btw",
			}, "alice"))
		awaitBackgroundWrites(t, rig.served)
	})
	feed := "/api/v1/issues/" + f.seen.issue + "/events"
	for _, read := range []string{feed, "/api/v2/issues/" + f.seen.issue + "/events", "/api/v1/events/log", "/api/v2/events"} {
		outsider := dispatchRequest(t, rig.handler, http.MethodGet, read, nil, sightOutsider)
		body := outsider.Body.String()
		if outsider.Code != http.StatusOK || !strings.Contains(body, comment) || !strings.Contains(body, message) {
			t.Errorf("%s as %s: %d %.600s; want the comment's and the message's events", read, sightOutsider, outsider.Code, body)
		}
		if strings.Contains(body, f.hiddenSession) {
			t.Errorf("%s as %s names HIDDEN's session %s: %s", read, sightOutsider, f.hiddenSession, body)
		}
		if control := dispatchRequest(t, rig.handler, http.MethodGet, read, nil, sightControl); control.Code != http.StatusOK ||
			!strings.Contains(control.Body.String(), f.hiddenSession) {
			t.Errorf("%s as %s: %d %.600s; want HIDDEN's session %s named", read, sightControl, control.Code, control.Body.String(), f.hiddenSession)
		}
	}
	var events []struct {
		Type    string         `json:"type"`
		Actor   map[string]any `json:"actor"`
		Payload map[string]any `json:"payload"`
	}
	answer := dispatchRequest(t, rig.handler, http.MethodGet, feed, nil, sightOutsider)
	if err := json.Unmarshal(answer.Body.Bytes(), &events); err != nil {
		t.Fatalf("read the events of %s as %s: %v: %s", feed, sightOutsider, err, answer.Body.String())
	}
	nobody := map[string]any{"kind": "session", "id": ""}
	commented, sent := false, false
	for _, event := range events {
		switch {
		case event.Type == "comment.created" && event.Payload["id"] == comment:
			commented = true
			author, _ := event.Payload["author"].(map[string]any)
			if !maps.Equal(event.Actor, nobody) || !maps.Equal(author, nobody) {
				t.Errorf("%s as %s: the comment's event has actor %v and author %v, want a session with no id for both",
					feed, sightOutsider, event.Actor, event.Payload["author"])
			}
		case event.Type == "message.created" && event.Payload["id"] == message:
			sent = true
			if target, carried := event.Payload["target"]; !carried || target != nil {
				t.Errorf("%s as %s: the message's event has target %v, want null", feed, sightOutsider, target)
			}
		}
	}
	if !commented || !sent {
		t.Errorf("%s as %s: the comment's event found %t, the message's %t, want both: %s", feed, sightOutsider, commented, sent, answer.Body.String())
	}
}
