package api

// sight_event_sessions_test.go holds the event reads that leave out what their caller does not see
// (leaveOutHiddenNames) to the sessions (access.SessionClause), the roles (access.RoleClause) and
// the people (access.PersonClause) it may not see: a session that acted in HIDDEN and comments on
// SEEN's issue, a role of HIDDEN a message on SEEN's issue is sent to, and a person who sees HIDDEN
// alone; a kept page of an issue's feed, which names no session its reader has lost since; and the
// walk's fixture, which places every session its events name as production places it.

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

// TestAnEventNamesNoSessionItsReaderMayNotSee: HIDDEN's session comments on SEEN's issue, and alice
// sends a message on SEEN's issue to that session, while every project is public. Once HIDDEN is
// private:
//   - sightOutsider's reads of SEEN's issue feed and of the event log, at both versions, hold the
//     comment's and the message's events and name the session nowhere;
//   - in the issue feed sightOutsider reads, the comment's event and its author are a session with
//     no id, and the message names no target and keeps no delivery;
//   - in sightOutsider's report of SEEN's issue's event pages, the comment's event is a session with
//     no id, and the session is named nowhere;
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
			if deliveries, _ := event.Payload["deliveries"].([]any); deliveries == nil || len(deliveries) != 0 {
				t.Errorf("%s as %s: the message's event has deliveries %v, want []", feed, sightOutsider, event.Payload["deliveries"])
			}
		}
	}
	if !commented || !sent {
		t.Errorf("%s as %s: the comment's event found %t, the message's %t, want both: %s", feed, sightOutsider, commented, sent, answer.Body.String())
	}
	pages := "/api/v2/events/pages?issue=" + f.seen.issue
	if control := dispatchRequest(t, rig.handler, http.MethodGet, pages, nil, sightControl); control.Code != http.StatusOK ||
		!strings.Contains(control.Body.String(), f.hiddenSession) {
		t.Errorf("%s as %s: %d %.600s; want HIDDEN's session %s named", pages, sightControl, control.Code, control.Body.String(), f.hiddenSession)
	}
	report := dispatchRequest(t, rig.handler, http.MethodGet, pages, nil, sightOutsider)
	var reported struct {
		Pages []struct {
			Events []struct {
				Type  string         `json:"type"`
				Actor map[string]any `json:"actor"`
			} `json:"events"`
		} `json:"pages"`
	}
	if err := json.Unmarshal(report.Body.Bytes(), &reported); report.Code != http.StatusOK || err != nil || len(reported.Pages) != 1 {
		t.Fatalf("%s as %s: %d %v %s; want one page", pages, sightOutsider, report.Code, err, report.Body.String())
	}
	unnamed := false
	for _, event := range reported.Pages[0].Events {
		unnamed = unnamed || event.Type == "comment.created" && maps.Equal(event.Actor, nobody)
	}
	if !unnamed || strings.Contains(report.Body.String(), f.hiddenSession) {
		t.Errorf("%s as %s: %s; want the comment's event as a session with no id, and HIDDEN's session %s named nowhere",
			pages, sightOutsider, report.Body.String(), f.hiddenSession)
	}
}

// TestAKeptFeedPageNamesNoSessionItsReaderHasLostSince: a session that acted in SEEN alone comments
// on SEEN's issue, and sightOutsider reads the issue's feed at both versions, which names it. The
// session then acts in HIDDEN too, which moves no sequence of SEEN's issue. The same read of each
// feed, and the same read sent with the ETag the first one was given, answer 200 with the comment's
// event and name the session nowhere: neither the kept page nor a 304 gives sightOutsider what it
// has lost since.
func TestAKeptFeedPageNamesNoSessionItsReaderHasLostSince(t *testing.T) {
	t.Parallel()
	rig := newBrokerTokenRigOn(t, testServerOptions{testHooks: true})
	const leaving = "session-of-SEEN-0002"
	var comment string
	f := sightFixtureOn(t, rig, func(f *sightFixture) {
		seedExec(t, rig.database, "place the session in SEEN", `insert into session_projects (session_id, project_key) values ($1, $2)`,
			leaving, sightSeen)
		comment = seededRowID(t, "the session's comment on SEEN's issue", http.StatusCreated,
			sessionRequest(t, rig.handler, http.MethodPost, "/api/v1/issues/"+f.seen.issue+"/comments", map[string]any{
				"body": "A remark from SEEN's agent.", "actor": map[string]any{"kind": "session", "id": leaving},
			}))
		awaitBackgroundWrites(t, rig.served)
	})
	feeds := []string{"/api/v1/issues/" + f.seen.issue + "/events", "/api/v2/issues/" + f.seen.issue + "/events"}
	tags := map[string]string{}
	for _, feed := range feeds {
		first := dispatchRequest(t, rig.handler, http.MethodGet, feed, nil, sightOutsider)
		if first.Code != http.StatusOK || !strings.Contains(first.Body.String(), leaving) || first.Header().Get("ETag") == "" {
			t.Fatalf("%s as %s: %d %v %.600s; want the session %s, which acted in SEEN alone, named under an ETag",
				feed, sightOutsider, first.Code, first.Header(), first.Body.String(), leaving)
		}
		tags[feed] = first.Header().Get("ETag")
	}
	seedExec(t, rig.database, "place the session in HIDDEN too", `insert into session_projects (session_id, project_key) values ($1, $2)`,
		leaving, sightHidden)
	for _, feed := range feeds {
		again := dispatchRequest(t, rig.handler, http.MethodGet, feed, nil, sightOutsider)
		conditional := newDispatchRequest(t, http.MethodGet, feed, nil, sightOutsider)
		conditional.Header.Set("If-None-Match", tags[feed])
		revalidated := httptest.NewRecorder()
		rig.handler.ServeHTTP(revalidated, conditional)
		for name, answer := range map[string]*httptest.ResponseRecorder{"read again": again, "revalidated": revalidated} {
			if body := answer.Body.String(); answer.Code != http.StatusOK || !strings.Contains(body, comment) || strings.Contains(body, leaving) {
				t.Errorf("%s as %s, %s: %d %.600s; want 200 with the comment's event, naming the session %s nowhere",
					feed, sightOutsider, name, answer.Code, body, leaving)
			}
		}
	}
}

// TestAnEventNamesNoRoleItsReaderMayNotSee: alice sends a message on SEEN's issue to a role of
// HIDDEN (legion-hidden-…, access.RoleClause) while every project is public. Once HIDDEN is private,
// sightOutsider's reads of SEEN's issue feed and of the event log, at both versions, hold the
// message's event and name the role nowhere, and in its issue feed the message names no target and
// keeps no delivery; sightControl, who sees HIDDEN, reads the role's name in each.
func TestAnEventNamesNoRoleItsReaderMayNotSee(t *testing.T) {
	t.Parallel()
	rig := newBrokerTokenRigOn(t, testServerOptions{testHooks: true})
	const role = "legion-hidden-tester"
	var message string
	f := sightFixtureOn(t, rig, func(f *sightFixture) {
		message = seededRowID(t, "alice's message on SEEN's issue to a role of HIDDEN", http.StatusCreated,
			dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues/"+f.seen.issue+"/messages", map[string]any{
				"body": "A question for HIDDEN's tester.", "target": "role:" + role, "delivery": "btw",
			}, "alice"))
		awaitBackgroundWrites(t, rig.served)
	})
	feed := "/api/v1/issues/" + f.seen.issue + "/events"
	for _, read := range []string{feed, "/api/v2/issues/" + f.seen.issue + "/events", "/api/v1/events/log", "/api/v2/events"} {
		outsider := dispatchRequest(t, rig.handler, http.MethodGet, read, nil, sightOutsider)
		if body := outsider.Body.String(); outsider.Code != http.StatusOK || !strings.Contains(body, message) || strings.Contains(body, role) {
			t.Errorf("%s as %s: %d %.600s; want the message's event, naming the role %s nowhere", read, sightOutsider, outsider.Code, body, role)
		}
		if control := dispatchRequest(t, rig.handler, http.MethodGet, read, nil, sightControl); control.Code != http.StatusOK ||
			!strings.Contains(control.Body.String(), role) {
			t.Errorf("%s as %s: %d %.600s; want the role %s named", read, sightControl, control.Code, control.Body.String(), role)
		}
	}
	var events []struct {
		Type    string         `json:"type"`
		Payload map[string]any `json:"payload"`
	}
	answer := dispatchRequest(t, rig.handler, http.MethodGet, feed, nil, sightOutsider)
	if err := json.Unmarshal(answer.Body.Bytes(), &events); err != nil {
		t.Fatalf("read the events of %s as %s: %v: %s", feed, sightOutsider, err, answer.Body.String())
	}
	unaddressed := false
	for _, event := range events {
		if event.Type != "message.created" || event.Payload["id"] != message {
			continue
		}
		deliveries, _ := event.Payload["deliveries"].([]any)
		target, carried := event.Payload["target"]
		unaddressed = carried && target == nil && deliveries != nil && len(deliveries) == 0
	}
	if !unaddressed {
		t.Errorf("%s as %s: %s; want the message's event with a null target and no delivery", feed, sightOutsider, answer.Body.String())
	}
}

// TestAnEventNamesNoPersonItsRestrictedReaderMayNotSee: dana, a full member, comments on SEEN's
// issue and approves its spec while every project is public, and once HIDDEN is private becomes a
// restricted member on HIDDEN's list alone, so she sees no project sightRestricted sees
// (access.PersonClause). sightRestricted's reads of SEEN's issue feed and of the event log, at both
// versions, hold the comment's event and name dana nowhere. In its issue feed the comment's event
// and its author are a person with no id, and so are the approval's event and its payload's actor,
// which is the one name of a person the artifact.approved payload holds; sightOutsider, an open
// viewer, whom every person passes, reads her login in each read.
func TestAnEventNamesNoPersonItsRestrictedReaderMayNotSee(t *testing.T) {
	t.Parallel()
	rig := newBrokerTokenRigOn(t, testServerOptions{testHooks: true})
	const dana = "dana@example.com"
	var comment, spec string
	f := sightFixtureOn(t, rig, func(f *sightFixture) {
		seedMember(t, rig.database, rig.deps, dana, "full", "")
		comment = seededRowID(t, dana+"'s comment on SEEN's issue", http.StatusCreated,
			dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues/"+f.seen.issue+"/comments",
				map[string]any{"body": "A remark from a person on her way to HIDDEN."}, dana))
		spec = f.lookup(`select id::text from artifacts where issue_key = $1 and is_primary`, f.seen.issue)
		awaitSettled(t, rig.database, spec)
		if reviewed := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/artifacts/"+spec+"/reviews",
			map[string]any{"state": "approved"}, dana); reviewed.Code != http.StatusCreated {
			t.Fatalf("%s's approval of SEEN's spec: %d %s", dana, reviewed.Code, reviewed.Body.String())
		}
		awaitBackgroundWrites(t, rig.served)
	})
	seedMember(t, rig.database, rig.deps, dana, "restricted", sightHidden)
	feed := "/api/v1/issues/" + f.seen.issue + "/events"
	for _, read := range []string{feed, "/api/v2/issues/" + f.seen.issue + "/events", "/api/v1/events/log", "/api/v2/events"} {
		restricted := dispatchRequest(t, rig.handler, http.MethodGet, read, nil, sightRestricted)
		if body := restricted.Body.String(); restricted.Code != http.StatusOK || !strings.Contains(body, comment) || strings.Contains(body, dana) {
			t.Errorf("%s as %s: %d %.600s; want the comment's event, naming %s nowhere", read, sightRestricted, restricted.Code, body, dana)
		}
		if outsider := dispatchRequest(t, rig.handler, http.MethodGet, read, nil, sightOutsider); outsider.Code != http.StatusOK ||
			!strings.Contains(outsider.Body.String(), dana) {
			t.Errorf("%s as %s: %d %.600s; want %s named", read, sightOutsider, outsider.Code, outsider.Body.String(), dana)
		}
	}
	var events []struct {
		Type    string         `json:"type"`
		Actor   map[string]any `json:"actor"`
		Payload map[string]any `json:"payload"`
	}
	answer := dispatchRequest(t, rig.handler, http.MethodGet, feed, nil, sightRestricted)
	if err := json.Unmarshal(answer.Body.Bytes(), &events); err != nil {
		t.Fatalf("read the events of %s as %s: %v: %s", feed, sightRestricted, err, answer.Body.String())
	}
	nobody := map[string]any{"kind": "user", "id": ""}
	commented, reviewed := false, false
	for _, event := range events {
		switch {
		case event.Type == "comment.created" && event.Payload["id"] == comment:
			commented = true
			if author, _ := event.Payload["author"].(map[string]any); !maps.Equal(event.Actor, nobody) || !maps.Equal(author, nobody) {
				t.Errorf("%s as %s: the comment's event has actor %v and author %v, want a person with no id for both",
					feed, sightRestricted, event.Actor, event.Payload["author"])
			}
		case event.Type == "artifact.approved" && event.Payload["artifact_id"] == spec:
			reviewed = true
			if actor, _ := event.Payload["actor"].(map[string]any); !maps.Equal(event.Actor, nobody) || !maps.Equal(actor, nobody) {
				t.Errorf("%s as %s: the approval's event has actor %v and its payload's actor %v, want a person with no id for both",
					feed, sightRestricted, event.Actor, event.Payload["actor"])
			}
		}
	}
	if !commented || !reviewed {
		t.Errorf("%s as %s: the comment's event found %t, the approval's %t, want both: %s",
			feed, sightRestricted, commented, reviewed, answer.Body.String())
	}
}

// TestTheWalksFixtureNamesEverySessionToAViewerWhoSeesEveryProject: on the mounted walk's fixture
// (seedHiddenReads), the whole event log sightControl reads while HIDDEN is private names every
// session and every role the log it reads once no project is private names: the fixture places
// each session its events name as production places it (placeTheFixturesSessions), so a viewer
// who sees every project may see each one while a project is private.
func TestTheWalksFixtureNamesEverySessionToAViewerWhoSeesEveryProject(t *testing.T) {
	t.Parallel()
	tour := newRouteTour(t)
	f := sightFixtureOn(t, sightTourRig(tour), func(f *sightFixture) { seedHiddenReads(t, tour, f) })
	held := wholeLogNames(t, tour.handler, sightControl)
	f.hiddenNoLonger(t)
	open := wholeLogNames(t, tour.handler, sightControl)
	if len(open[namedSession]) == 0 {
		t.Fatalf("UNKNOWN: the event log %s reads once no project is private names no session, so nothing here can fail", sightControl)
	}
	for _, kind := range []namedRow{namedSession, namedRole} {
		for _, name := range slices.Sorted(maps.Keys(open[kind])) {
			if !held[kind][name] {
				t.Errorf("the event log %s reads while HIDDEN is private names no %s, which it names once no project is private",
					sightControl, name)
			}
		}
	}
}

// wholeLogNames is every session and role the whole event log login reads names (GET
// /api/v1/events/log, page after page), read as leaveOutHiddenNames reads a name.
func wholeLogNames(t *testing.T, handler http.Handler, login string) rowNames {
	t.Helper()
	names := newRowNames()
	collect := names.collect(false)
	after := int64(0)
	for {
		read := fmt.Sprintf("/api/v1/events/log?after=%d&limit=%d", after, maxEventReplay)
		page := dispatchRequest(t, handler, http.MethodGet, read, nil, login)
		var events []keptEvent
		if err := json.Unmarshal(page.Body.Bytes(), &events); page.Code != http.StatusOK || err != nil {
			t.Fatalf("%s as %s: %d %v %.600s", read, login, page.Code, err, page.Body.String())
		}
		for _, event := range events {
			leaveOutActor(&event.Actor, collect)
			var payload map[string]any
			if json.Unmarshal(event.Payload, &payload) == nil {
				leaveOutNames(event.Type, payload, collect)
			}
			after = max(after, event.ID)
		}
		if len(events) < maxEventReplay {
			return names
		}
	}
}
