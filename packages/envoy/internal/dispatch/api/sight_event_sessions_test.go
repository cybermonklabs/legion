package api

// sight_event_sessions_test.go holds the event reads that leave out what their caller does not see
// (leaveOutHiddenNames) to the sessions (access.SessionClause), the roles (access.RoleClause), the
// people (access.PersonClause) and the projects (access.ProjectClause) it may not see, and to the
// issue a check result was recorded on: a session that acted in HIDDEN and comments on SEEN's
// issue, a role of HIDDEN a message on SEEN's issue is sent to, a person who sees HIDDEN alone, a
// token that names HIDDEN, and HIDDEN's child's result against SEEN's check; a kept page of an
// issue's feed, which names no session its reader has lost since; and the walk's fixture, which
// places every session its events name as production places it. Every masked answer is held to
// the JSON types its event's written schema declares (maskedFieldTypes).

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
//   - in sightOutsider's report of the event pages of SEEN's issue and HIDDEN's, SEEN's page holds
//     the comment's event as a session with no id and names the session nowhere, and HIDDEN's page
//     is refused ISSUE_NOT_FOUND with no event;
//   - sightControl, who sees HIDDEN and so the session, reads its id in each of those reads, and
//     HIDDEN's page with its events.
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
		checkMaskedFieldTypes(t, read, sightOutsider, outsider.Body.Bytes())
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
	pages := "/api/v2/events/pages?issue=" + f.seen.issue + "&issue=" + f.hidden.issue
	type eventPages struct {
		Pages []struct {
			Events []struct {
				Type  string         `json:"type"`
				Actor map[string]any `json:"actor"`
			} `json:"events"`
			Error *struct {
				Code string `json:"code"`
			} `json:"error"`
		} `json:"pages"`
	}
	pagesOf := func(login string) (eventPages, string) {
		t.Helper()
		answer := dispatchRequest(t, rig.handler, http.MethodGet, pages, nil, login)
		var read eventPages
		if err := json.Unmarshal(answer.Body.Bytes(), &read); answer.Code != http.StatusOK || err != nil || len(read.Pages) != 2 {
			t.Fatalf("%s as %s: %d %v %s; want a page of SEEN's issue and one of HIDDEN's", pages, login, answer.Code, err, answer.Body.String())
		}
		return read, answer.Body.String()
	}
	control, controlBody := pagesOf(sightControl)
	if hidden := control.Pages[1]; !strings.Contains(controlBody, f.hiddenSession) || hidden.Error != nil || len(hidden.Events) == 0 {
		t.Errorf("%s as %s: %s; want HIDDEN's session %s named, and HIDDEN's page with its events", pages, sightControl, controlBody, f.hiddenSession)
	}
	reported, reportBody := pagesOf(sightOutsider)
	unnamed := false
	for _, event := range reported.Pages[0].Events {
		unnamed = unnamed || event.Type == "comment.created" && maps.Equal(event.Actor, nobody)
	}
	if !unnamed || strings.Contains(reportBody, f.hiddenSession) {
		t.Errorf("%s as %s: %s; want the comment's event as a session with no id, and HIDDEN's session %s named nowhere",
			pages, sightOutsider, reportBody, f.hiddenSession)
	}
	if hidden := reported.Pages[1]; hidden.Error == nil || hidden.Error.Code != "ISSUE_NOT_FOUND" || len(hidden.Events) != 0 {
		t.Errorf("%s as %s: %s; want HIDDEN's page refused ISSUE_NOT_FOUND with no event", pages, sightOutsider, reportBody)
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
			if answer.Code == http.StatusOK {
				checkMaskedFieldTypes(t, feed, sightOutsider, answer.Body.Bytes())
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
		checkMaskedFieldTypes(t, read, sightOutsider, outsider.Body.Bytes())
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

// TestAnEventNamesNoPersonItsRestrictedReaderMayNotSee: while every project is public dana, a full
// member, comments on SEEN's issue, approves its spec and pins the issue, and her session, which
// acted in SEEN alone, writes a version of a document of the issue under her broker token. Once
// HIDDEN is private she becomes a restricted member on HIDDEN's list alone, so she sees no project
// sightRestricted sees (access.PersonClause), while her session, which acted in SEEN alone, is one
// sightRestricted still sees (access.SessionClause). sightRestricted's reads of SEEN's issue feed
// and of the event log, at both versions, hold the comment's event and name dana nowhere:
//   - the comment's event and its author, and the approval's event and its payload's actor, are a
//     person with no id;
//   - the version's event and its author keep the session and name no owner, its author an entry
//     of the version's list of authors;
//   - the pin's user_state.updated names no login.
//
// sightOutsider, an open viewer, whom every person passes, reads her login in each read, as the
// version's author's owner and as the pin's login.
func TestAnEventNamesNoPersonItsRestrictedReaderMayNotSee(t *testing.T) {
	t.Parallel()
	rig := newBrokerTokenRigOn(t, testServerOptions{testHooks: true})
	const dana, danasSession = "dana@example.com", "session-of-dana-0001"
	var comment, spec, notes string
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
		if pinned := dispatchRequest(t, rig.handler, http.MethodPut, "/api/v1/me/issues/"+f.seen.issue+"/state",
			map[string]any{"pinned": true}, dana); pinned.Code != http.StatusOK {
			t.Fatalf("%s's pin of SEEN's issue: %d %s", dana, pinned.Code, pinned.Body.String())
		}
		owner := "/api/v1/issues/" + f.seen.issue
		notes = uploadDocument(t, rig.handler, owner, "dana-notes.md", "# Notes\n\nThe first version.\n").Artifact.ID
		awaitSettled(t, rig.database, notes)
		seedExec(t, rig.database, "place dana's session in SEEN", `insert into session_projects (session_id, project_key) values ($1, $2)`,
			danasSession, sightSeen)
		caller := newBrokerCaller(t)
		const token = "a-token-of-danas-session"
		answer := personScopedTokenAnswer(caller.jkt)
		answer.Session, answer.Person = danasSession, dana
		rig.broker.Says(token, answer)
		if versioned := rig.serve(caller.presenting(t, http.MethodPost, owner+"/artifacts", token, map[string]any{
			"name": "dana-notes.md", "content": "# Notes\n\nThe version dana's session wrote.\n",
			"precondition": uploadBaseNamed(t, rig.handler, owner+"/artifacts", "dana-notes.md"),
		})); versioned.Code != http.StatusCreated {
			t.Fatalf("dana's session's version of %s: %d %s", notes, versioned.Code, versioned.Body.String())
		}
		awaitBackgroundWrites(t, rig.served)
	})
	seedMember(t, rig.database, rig.deps, dana, "restricted", sightHidden)
	feed, log := "/api/v1/issues/"+f.seen.issue+"/events", "/api/v1/events/log"
	for _, read := range []string{feed, "/api/v2/issues/" + f.seen.issue + "/events", log, "/api/v2/events"} {
		restricted := dispatchRequest(t, rig.handler, http.MethodGet, read, nil, sightRestricted)
		if body := restricted.Body.String(); restricted.Code != http.StatusOK || !strings.Contains(body, comment) || strings.Contains(body, dana) {
			t.Errorf("%s as %s: %d %.600s; want the comment's event, naming %s nowhere", read, sightRestricted, restricted.Code, body, dana)
		}
		checkMaskedFieldTypes(t, read, sightRestricted, restricted.Body.Bytes())
		if outsider := dispatchRequest(t, rig.handler, http.MethodGet, read, nil, sightOutsider); outsider.Code != http.StatusOK ||
			!strings.Contains(outsider.Body.String(), dana) {
			t.Errorf("%s as %s: %d %.600s; want %s named", read, sightOutsider, outsider.Code, outsider.Body.String(), dana)
		}
	}
	type readEvent struct {
		Type    string         `json:"type"`
		Project string         `json:"project"`
		Actor   map[string]any `json:"actor"`
		Payload map[string]any `json:"payload"`
	}
	eventsOf := func(read, login string) []readEvent {
		t.Helper()
		var events []readEvent
		answer := dispatchRequest(t, rig.handler, http.MethodGet, read, nil, login)
		if err := json.Unmarshal(answer.Body.Bytes(), &events); answer.Code != http.StatusOK || err != nil {
			t.Fatalf("read the events of %s as %s: %d %v: %s", read, login, answer.Code, err, answer.Body.String())
		}
		return events
	}
	// authorOf is the author of the version dana's session wrote, in a payload of artifact.version.
	authorOf := func(event readEvent) map[string]any {
		version, _ := event.Payload["version"].(map[string]any)
		authors, _ := version["authors"].([]any)
		for _, author := range authors {
			if author, ok := author.(map[string]any); ok && author["id"] == danasSession {
				return author
			}
		}
		return nil
	}
	nobody := map[string]any{"kind": "user", "id": ""}
	commented, reviewed, versioned := false, false, false
	for _, event := range eventsOf(feed, sightRestricted) {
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
		case event.Type == "artifact.version" && event.Payload["artifact_id"] == notes:
			versioned = true
			author := authorOf(event)
			_, actorOwned := event.Actor["owner"]
			_, authorOwned := author["owner"]
			if event.Actor["id"] != danasSession || actorOwned || author == nil || authorOwned {
				t.Errorf("%s as %s: the version's event has actor %v and author %v, want the session %s with no owner for both",
					feed, sightRestricted, event.Actor, author, danasSession)
			}
		}
	}
	if !commented || !reviewed || !versioned {
		t.Errorf("%s as %s: the comment's event found %t, the approval's %t, the version's %t, want each",
			feed, sightRestricted, commented, reviewed, versioned)
	}
	versionOwned := false
	for _, event := range eventsOf(feed, sightOutsider) {
		versionOwned = versionOwned || event.Type == "artifact.version" && event.Payload["artifact_id"] == notes && authorOf(event)["owner"] == dana
	}
	if !versionOwned {
		t.Errorf("%s as %s: no artifact.version of %s whose author %s names its owner %s", feed, sightOutsider, notes, danasSession, dana)
	}
	pins := 0
	for _, event := range eventsOf(log, sightRestricted) {
		if event.Type != "user_state.updated" || event.Project != sightSeen {
			continue
		}
		pins++
		if login, carried := event.Payload["login"]; !maps.Equal(event.Actor, nobody) || !carried || login != "" {
			t.Errorf("%s as %s: a pin's user_state.updated has actor %v and login %v, want a person with no id and an empty login",
				log, sightRestricted, event.Actor, event.Payload["login"])
		}
	}
	pinnedOpen := false
	for _, event := range eventsOf(log, sightOutsider) {
		pinnedOpen = pinnedOpen || event.Type == "user_state.updated" && event.Project == sightSeen && event.Payload["login"] == dana
	}
	if pins == 0 || !pinnedOpen {
		t.Errorf("%s: %d pins of SEEN's issue as %s, and %s's login read by %s %t; want a pin read by each",
			log, pins, sightRestricted, dana, sightOutsider, pinnedOpen)
	}
}

// TestAnEventNamesNoProjectItsReaderMayNotSee: while every project is public, a session that acted
// in SEEN alone comments on SEEN's issue under a broker token that names HIDDEN, which its actor
// carries as its project (model.Actor.Project). Once HIDDEN is private, sightOutsider, who sees
// SEEN and the session but not HIDDEN, reads the comment's event in SEEN's issue feed and in the
// event log, at both versions, with the session as the comment's author naming no project; in
// SEEN's issue feed, which is written as bytes no writer pass reads, the session is the event's
// actor naming no project too, and HIDDEN is named as a project nowhere. The event's own actor in
// the event log, written through WriteJSON, is the writer pass's (holdWriters). sightControl, a
// viewer who sees HIDDEN, reads HIDDEN as the project of each.
func TestAnEventNamesNoProjectItsReaderMayNotSee(t *testing.T) {
	t.Parallel()
	rig := newBrokerTokenRigOn(t, testServerOptions{testHooks: true})
	const writer = "session-of-SEEN-0003"
	var comment string
	f := sightFixtureOn(t, rig, func(f *sightFixture) {
		seedExec(t, rig.database, "place the session in SEEN", `insert into session_projects (session_id, project_key) values ($1, $2)`,
			writer, sightSeen)
		caller := newBrokerCaller(t)
		const token = "a-token-naming-HIDDEN"
		answer := liveNamedToken(caller.jkt)
		answer.Session, answer.Projects = writer, []string{sightHidden}
		rig.broker.Says(token, answer)
		comment = seededRowID(t, "the session's comment on SEEN's issue under a token naming HIDDEN", http.StatusCreated,
			rig.serve(caller.presenting(t, http.MethodPost, "/api/v1/issues/"+f.seen.issue+"/comments", token,
				map[string]any{"body": "A remark from an agent HIDDEN's entry maps."})))
		awaitBackgroundWrites(t, rig.served)
	})
	// commentOf is the comment's event's own actor and the comment's author, in the answer read gives
	// login: a list of events, or a page of them under items.
	commentOf := func(read, login string) (actor, author map[string]any) {
		t.Helper()
		answer := dispatchRequest(t, rig.handler, http.MethodGet, read, nil, login)
		type readEvent struct {
			Type    string         `json:"type"`
			Actor   map[string]any `json:"actor"`
			Payload map[string]any `json:"payload"`
		}
		var events []readEvent
		if json.Unmarshal(answer.Body.Bytes(), &events) != nil {
			var page struct {
				Items []readEvent `json:"items"`
			}
			if err := json.Unmarshal(answer.Body.Bytes(), &page); answer.Code != http.StatusOK || err != nil {
				t.Fatalf("read the events of %s as %s: %d %v: %s", read, login, answer.Code, err, answer.Body.String())
			}
			events = page.Items
		}
		for _, event := range events {
			if event.Type == "comment.created" && event.Payload["id"] == comment {
				author, _ := event.Payload["author"].(map[string]any)
				return event.Actor, author
			}
		}
		t.Fatalf("%s as %s: no comment.created of %s: %.600s", read, login, comment, answer.Body.String())
		return nil, nil
	}
	feeds := []string{"/api/v1/issues/" + f.seen.issue + "/events", "/api/v2/issues/" + f.seen.issue + "/events"}
	for _, read := range slices.Concat(feeds, []string{"/api/v1/events/log", "/api/v2/events"}) {
		inFeed := slices.Contains(feeds, read)
		actor, author := commentOf(read, sightOutsider)
		_, actorNamed := actor["project"]
		_, authorNamed := author["project"]
		if author["id"] != writer || authorNamed || inFeed && (actor["id"] != writer || actorNamed) {
			t.Errorf("%s as %s: the comment's event has actor %v and author %v, want the session %s naming no project as the author, and in an issue's feed as the actor",
				read, sightOutsider, actor, author, writer)
		}
		actor, author = commentOf(read, sightControl)
		if author["project"] != sightHidden || inFeed && actor["project"] != sightHidden {
			t.Errorf("%s as %s: the comment's event has actor %v and author %v, want each naming the project %s",
				read, sightControl, actor, author, sightHidden)
		}
		outsider := dispatchRequest(t, rig.handler, http.MethodGet, read, nil, sightOutsider)
		checkMaskedFieldTypes(t, read, sightOutsider, outsider.Body.Bytes())
		if body := outsider.Body.String(); inFeed && (strings.Contains(body, `"project":"`+sightHidden+`"`) || strings.Contains(body, `"project": "`+sightHidden+`"`)) {
			t.Errorf("%s as %s: %.600s; want %s named as a project nowhere", read, sightOutsider, body, sightHidden)
		}
	}
}

// TestACheckResultNamesNoIssueItsReaderMayNotSee: while every project is public, SEEN's issue holds
// a Verification document with a check, and HIDDEN's child of that issue, which has no
// Verification document of its own, records a result against it, so its result.recorded is
// appended on SEEN's issue and names HIDDEN's child as the result's issue. Once HIDDEN is private,
// sightOutsider reads that event in SEEN's issue feed and in the event log, at both versions, and
// the result's id nowhere; in SEEN's issue feed the event's issue and result_id read "", each a
// string as the payload's written schema declares, and its check_issue, check_artifact_id and
// check_block_id, the check's own, read as sightControl reads them. sightControl, a viewer who sees
// HIDDEN, reads HIDDEN's child and the result's id.
func TestACheckResultNamesNoIssueItsReaderMayNotSee(t *testing.T) {
	t.Parallel()
	rig := newBrokerTokenRigOn(t, testServerOptions{testHooks: true})
	var result string
	f := sightFixtureOn(t, rig, func(f *sightFixture) {
		uploadDocument(t, rig.handler, "/api/v1/issues/"+f.seen.issue, "verification.md", twoChecks)
		result = recordResultAsSession(t, rig.handler, f.hiddenChild, brokerTestSession, resultBody("k1", "pass", headCommit, nil)).ID
		awaitBackgroundWrites(t, rig.served)
	})
	feed := "/api/v1/issues/" + f.seen.issue + "/events"
	for _, read := range []string{feed, "/api/v2/issues/" + f.seen.issue + "/events", "/api/v1/events/log", "/api/v2/events"} {
		outsider := dispatchRequest(t, rig.handler, http.MethodGet, read, nil, sightOutsider)
		if body := outsider.Body.String(); outsider.Code != http.StatusOK || !strings.Contains(body, `result.recorded`) || strings.Contains(body, result) {
			t.Errorf("%s as %s: %d %.600s; want the result's event, naming its id %s nowhere", read, sightOutsider, outsider.Code, body, result)
		}
		checkMaskedFieldTypes(t, read, sightOutsider, outsider.Body.Bytes())
	}
	recordedOf := func(login string) map[string]any {
		t.Helper()
		var events []struct {
			Type    string         `json:"type"`
			Payload map[string]any `json:"payload"`
		}
		answer := dispatchRequest(t, rig.handler, http.MethodGet, feed, nil, login)
		if err := json.Unmarshal(answer.Body.Bytes(), &events); answer.Code != http.StatusOK || err != nil {
			t.Fatalf("read the events of %s as %s: %d %v: %s", feed, login, answer.Code, err, answer.Body.String())
		}
		var recorded []map[string]any
		for _, event := range events {
			if event.Type == "result.recorded" {
				recorded = append(recorded, event.Payload)
			}
		}
		if len(recorded) != 1 {
			t.Fatalf("%s as %s: %d result.recorded events, want the one of HIDDEN's child's result: %s", feed, login, len(recorded), answer.Body.String())
		}
		return recorded[0]
	}
	control, outsider := recordedOf(sightControl), recordedOf(sightOutsider)
	if control["issue"] != f.hiddenChild || control["result_id"] != result {
		t.Errorf("%s as %s: the result's event names issue %v and result %v, want %s and %s",
			feed, sightControl, control["issue"], control["result_id"], f.hiddenChild, result)
	}
	if outsider["issue"] != "" || outsider["result_id"] != "" {
		t.Errorf("%s as %s: the result's event names issue %v and result %v, want \"\" for both", feed, sightOutsider, outsider["issue"], outsider["result_id"])
	}
	for _, own := range []string{"check_issue", "check_artifact_id", "check_block_id"} {
		if value, _ := outsider[own].(string); value == "" || outsider[own] != control[own] {
			t.Errorf("%s: the result's event's %s reads %v as %s and %v as %s, want the check's own, the same to each",
				feed, own, outsider[own], sightOutsider, control[own], sightControl)
		}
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

// maskedFieldTypes is every field a held read can mask to a placeholder in an event it answers,
// with the JSON type its event's written schema (packages/contracts/src) declares for it: the type
// of a value that is not null, and whether null is allowed. A path runs from the event's root, dot
// by dot; * steps into each entry of a list. A row that lists no event type holds every event.
// suppressed_route_session_id is declared by no written schema: Go writes it as a pointer. A list a
// read masks keeps its other entries and stays a list (withoutHiddenValues), so no row holds one.
var maskedFieldTypes = func() []maskedFieldType {
	issues := []string{"issue.created", "issue.updated", "issue.closed"}
	claims := []string{"issue.claimed", "issue.released"}
	asks := []string{"ask.opened", "ask.anchor_refreshed", "ask.edited", "ask.handed_back", "ask.asked_of", "ask.rewriting",
		"ask.rewrite_failed", "ask.answered", "ask.resolved"}
	comments := []string{"comment.created", "comment.anchor_refreshed", "comment.answered", "comment.resolved", "comment.reopened",
		"comment.edited", "comment.deleted", "suggestion.accepted", "suggestion.rejected"}
	messages := []string{"message.created", "message.answered", "message.edited", "message.deleted"}
	receipts := []string{"message.delivery", "message.accepted", "message.withdrawn"}
	documents := []string{"artifact.created", "artifact.renamed", "artifact.removed", "artifact.restored"}
	follows := []string{"ask.follower_added", "ask.follower_removed", "thread.follower_added", "thread.follower_removed",
		"subscription.remove_requested", "subscription.removed", "user_agent_state.updated"}
	return []maskedFieldType{
		{nil, "actor", "object", false},
		{nil, "actor.id", "string", false},
		{nil, "actor.project", "string", false},
		{issues, "payload.parent", "string", true},
		{issues, "payload.priority_from", "string", true},
		{issues, "payload.resolved_priority", "number", true},
		{issues, "payload.route", "string", true},
		{issues, "payload.assignee", "string", true},
		{issues, "payload.project", "string", false},
		{issues, "payload.created_by.id", "string", false},
		{slices.Concat(issues, claims), "payload.claim.actor.id", "string", false},
		{claims, "payload.previous_claim.actor.id", "string", false},
		{[]string{"child.status", "child.added", "child.removed"}, "payload.child_key", "string", false},
		{[]string{"result.recorded", "result.retracted"}, "payload.issue", "string", false},
		{[]string{"result.recorded", "result.retracted"}, "payload.result_id", "string", false},
		{[]string{"issue.pull_request_attribution_changed"}, "payload.from", "string", true},
		{[]string{"issue.pull_request_attribution_changed"}, "payload.to", "string", true},
		{[]string{"project.controller_changed"}, "payload.session", "string", true},
		{[]string{"project.controller_changed"}, "payload.previous_session", "string", true},
		{[]string{"settings.project_default_assignee.updated"}, "payload.assignee", "string", true},
		{[]string{"user_state.updated", "user_thread_state.updated", "user_agent_state.updated"}, "payload.login", "string", false},
		{documents, "payload.artifact.session_id", "string", true},
		{documents, "payload.artifact.project", "string", false},
		{documents, "payload.artifact.created_by.id", "string", false},
		{[]string{"artifact.version"}, "payload.version.authors.*.id", "string", false},
		{[]string{"artifact.approved", "artifact.changes_requested"}, "payload.actor.id", "string", false},
		{[]string{"role.undelivered"}, "payload.role", "string", false},
		{asks, "payload.asked_of", "string", true},
		{asks, "payload.asked_of_by", "string", true},
		{asks, "payload.anchor", "object", true},
		{asks, "payload.author.id", "string", false},
		{asks, "payload.answer.user", "string", false},
		{[]string{"ask.edited"}, "payload.rewrite.question_message", "string", false},
		{comments, "payload.anchor", "object", true},
		{comments, "payload.author.id", "string", false},
		{comments, "payload.project_key", "string", false},
		{comments, "payload.suppressed_route", "string", false},
		{comments, "payload.suppressed_route_session_id", "string", true},
		{[]string{"comment.delivery"}, "payload.target", "string", false},
		{[]string{"comment.delivery"}, "payload.session_id", "string", true},
		{[]string{"comment.delivery"}, "payload.error", "string", false},
		{messages, "payload.target", "string", true},
		{messages, "payload.thread_target", "string", false},
		{messages, "payload.author.id", "string", false},
		{receipts, "payload.session_id", "string", false},
		{receipts, "payload.target", "string", false},
		{[]string{"message.delivery"}, "payload.title", "string", false},
		{[]string{"message.delivery"}, "payload.error", "string", false},
		{follows, "payload.session_id", "string", false},
	}
}()

// maskedFieldType is one row of maskedFieldTypes: the event types it holds (none: every type), the
// field's path, the JSON type of a value that is not null, and whether null is allowed.
type maskedFieldType struct {
	types    []string
	path     string
	json     string
	nullable bool
}

// checkMaskedFieldTypes holds each event of body, the answer read gave login (a list of events, or a
// page of them under items), to maskedFieldTypes: each field a row names that the event carries is
// null only where the row allows it, and otherwise of the row's JSON type.
func checkMaskedFieldTypes(t *testing.T, read, login string, body []byte) {
	t.Helper()
	var events []map[string]any
	if json.Unmarshal(body, &events) != nil {
		var page struct {
			Items []map[string]any `json:"items"`
		}
		if err := json.Unmarshal(body, &page); err != nil {
			t.Errorf("%s as %s: %v: %.600s; want a list or a page of events", read, login, err, body)
			return
		}
		events = page.Items
	}
	for _, event := range events {
		kind, _ := event["type"].(string)
		for _, field := range maskedFieldTypes {
			if field.types != nil && !slices.Contains(field.types, kind) {
				continue
			}
			for _, value := range valuesAt(event, strings.Split(field.path, ".")) {
				if value == nil && !field.nullable || value != nil && jsonTypeOf(value) != field.json {
					allowed := field.json
					if field.nullable {
						allowed += " or null"
					}
					t.Errorf("%s as %s: a %s event's %s reads %#v, want a %s", read, login, kind, field.path, value, allowed)
				}
			}
		}
	}
}

// valuesAt is each value at path under value, one per list entry a * steps into; a path that ends
// at a key the object does not carry, or runs through a null, yields nothing there.
func valuesAt(value any, path []string) []any {
	if len(path) == 0 {
		return []any{value}
	}
	switch value := value.(type) {
	case map[string]any:
		next, carried := value[path[0]]
		if !carried {
			return nil
		}
		if len(path) > 1 && next == nil {
			return nil
		}
		return valuesAt(next, path[1:])
	case []any:
		if path[0] != "*" {
			return nil
		}
		var values []any
		for _, entry := range value {
			values = append(values, valuesAt(entry, path[1:])...)
		}
		return values
	}
	return nil
}

// jsonTypeOf is the JSON type of a value encoding/json decoded.
func jsonTypeOf(value any) string {
	switch value.(type) {
	case string:
		return "string"
	case float64:
		return "number"
	case bool:
		return "boolean"
	case []any:
		return "array"
	case map[string]any:
		return "object"
	}
	return "null"
}
