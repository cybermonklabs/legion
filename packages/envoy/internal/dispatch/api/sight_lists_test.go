package api

// sight_lists_test.go holds what the reads that bind their caller's viewer (sightFiltered,
// sight_lists.go) answer beyond the mounted walk (sight_walk_test.go): the rows of HIDDEN's
// session's conversation and the control viewer's own rows the walk reads at HIDDEN's values
// (seedHiddenConversation); every list answering a viewer who does not see HIDDEN without HIDDEN's
// rows, and a viewer who sees every project exactly as once no project is private; a direct
// message of HIDDEN's session answering a viewer who may not read it as a message nobody holds;
// and the Inbox's counts counting only the asks their viewer sees.

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func init() {
	sightWalkSeeds = append(sightWalkSeeds, seedHiddenConversation)
}

// countReads are the held reads that answer counts, which name no row: a count holds no marker,
// so TestTheInboxCountsCountOnlyTheAsksTheirViewerSees holds them to the asks their caller sees.
var countReads = []string{"GET /api/v2/me/asks/waiting-count", "GET /api/v2/me/asks/by-session"}

// seedHiddenConversation writes, before HIDDEN turns private, what the reads of conversations and
// of the caller's own rows read at HIDDEN's values:
//   - HIDDEN's session tied to alice, HIDDEN's owner (session_owners), so a viewer who sees HIDDEN
//     may read the session's content (access.SessionContentClause), and no other viewer may;
//   - the control viewer's direct message to the session, the session's reply, the control
//     viewer's broadcast to it, and a file of its conversation;
//   - the control viewer's own rows in HIDDEN: an answer to HIDDEN's ask, a comment on HIDDEN's
//     issue that alice replied to, a pin of that issue, a read of HIDDEN's document and a review of
//     its issue's spec;
//   - every session the fixture's events name, placed as production places it
//     (placeTheFixturesSessions);
//
// and the values of HIDDEN's the walk sends the rows that read them, with their ids as markers.
func seedHiddenConversation(t *testing.T, tour *routeTour, f *sightFixture) {
	t.Helper()
	seedExec(t, tour.database, "tie HIDDEN's session to alice", `insert into session_owners (session_id, login) values ($1, 'alice')`,
		f.hiddenSession)
	direct := seededRowID(t, "the control viewer's direct message to HIDDEN's session", http.StatusCreated,
		dispatchRequest(t, tour.handler, http.MethodPost, "/api/v1/agents/"+f.hiddenSession+"/messages",
			map[string]any{"body": "A note for HIDDEN's session.", "delivery": "aside"}, sightControl))
	reply := seededRowID(t, "HIDDEN's session's reply", http.StatusCreated,
		sessionRequest(t, tour.handler, http.MethodPost, "/api/v1/messages/"+direct+"/reply", map[string]any{
			"actor": map[string]any{"kind": "session", "id": f.hiddenSession}, "attempt": 1, "body": "HIDDEN's session answers.",
		}))
	broadcast := seededRowID(t, "the control viewer's broadcast to HIDDEN's session", http.StatusCreated,
		dispatchRequest(t, tour.handler, http.MethodPost, "/api/v1/broadcasts", map[string]any{
			"body": "A broadcast for HIDDEN's session.", "delivery": "btw", "session_ids": []string{f.hiddenSession},
		}, sightControl))
	awaitBackgroundWrites(t, tour.served)
	file := tour.agentFile(t, f.hiddenSession)
	seededRowID(t, "the control viewer's answer to HIDDEN's ask", http.StatusOK,
		dispatchRequest(t, tour.handler, http.MethodPost, "/api/v1/asks/"+f.hidden.ask+"/answer",
			map[string]any{"text": "The control viewer's answer on HIDDEN."}, sightControl))
	remark := seededRowID(t, "the control viewer's comment on HIDDEN's issue", http.StatusCreated,
		dispatchRequest(t, tour.handler, http.MethodPost, "/api/v1/issues/"+f.hidden.issue+"/comments",
			map[string]any{"body": "The control viewer's remark on HIDDEN."}, sightControl))
	answer := seededRowID(t, "alice's reply to the control viewer's comment", http.StatusCreated,
		dispatchRequest(t, tour.handler, http.MethodPost, "/api/v1/issues/"+f.hidden.issue+"/comments",
			map[string]any{"body": "Alice's reply on HIDDEN.", "reply_to": remark}, "alice"))
	for path, body := range map[string]map[string]any{
		"/api/v1/me/issues/" + f.hidden.issue + "/state":      {"pinned": true},
		"/api/v1/me/documents/" + f.hidden.document + "/read": {"version": 1},
	} {
		if written := dispatchRequest(t, tour.handler, http.MethodPut, path, body, sightControl); written.Code != http.StatusOK {
			t.Fatalf("PUT %s as %s: %d %s", path, sightControl, written.Code, written.Body.String())
		}
	}
	spec := f.lookup(`select id::text from artifacts where issue_key = $1 and is_primary`, f.hidden.issue)
	if reviewed := dispatchRequest(t, tour.handler, http.MethodPost, "/api/v1/artifacts/"+spec+"/reviews",
		map[string]any{"state": "approved"}, sightControl); reviewed.Code != http.StatusCreated {
		t.Fatalf("review HIDDEN's spec as %s: %d %s", sightControl, reviewed.Code, reviewed.Body.String())
	}
	document := "dispatch://" + sightHidden + "/artifact/" + f.lookup(`select slug from artifacts where id::text = $1`, f.hidden.document)
	links := url.Values{"from": {document}, "to": {document}}.Encode()
	for name, value := range map[string]string{
		"GET /api/v1/broadcasts/{id} {id}":                                          broadcast,
		"GET /api/v2/broadcasts/{id} {id}":                                          broadcast,
		"GET /api/v1/agents/{session_id}/artifacts/{slug} {slug}":                   file.Slug,
		"GET /api/v1/agents/{session_id}/artifacts/{slug}/versions/{number} {slug}": file.Slug,
		"GET /api/v2/me/marks/{kind}/{id} {kind}":                                   "issue",
		"GET /api/v2/me/marks/{kind}/{id} {id}":                                     f.hidden.issue,
		"GET /api/v1/block-links ?":                                                 links,
		"GET /api/v2/block-links ?":                                                 links,
	} {
		f.walkValues[name] = value
	}
	f.walkMarkers = append(f.walkMarkers, direct, reply, broadcast, file.ID, remark, answer)
	placeTheFixturesSessions(t, tour)
}

// placeTheFixturesSessions gives every session the fixture's events name what production gives it,
// so that a viewer who sees every project reads each one while HIDDEN is private as every viewer
// does once no project is: a session_projects pair in each project it wrote an event in, which a
// proved write records, and to every other session, one an event only names and the holder of a
// role, a listener record that lists the projects of the events that name it. The record is stored
// as an answer of the listener that stays fresh past the test's end, so no read asks the tour's
// listener, which lists no session, and replaces it.
func placeTheFixturesSessions(t *testing.T, tour *routeTour) {
	t.Helper()
	awaitBackgroundWrites(t, tour.served)
	acted, named := fixtureSessions(t, tour.database)
	for session, projects := range acted {
		for project := range projects {
			seedExec(t, tour.database, "place "+session+" in "+project,
				`insert into session_projects (session_id, project_key) values ($1, $2) on conflict do nothing`, session, project)
		}
	}
	ctx := context.Background()
	holders, err := tour.database.Pool.Query(ctx, `select distinct to_id from graph_tuples
		where from_kind = 'role' and kind = 'held_by' and to_kind = 'session' and asserted`)
	if err != nil {
		t.Fatalf("read the roles' holders: %v", err)
	}
	defer holders.Close()
	for holders.Next() {
		var session string
		if err := holders.Scan(&session); err != nil {
			t.Fatalf("read a role's holder: %v", err)
		}
		if named[session] == nil {
			named[session] = map[string]bool{}
		}
	}
	if err := holders.Err(); err != nil {
		t.Fatalf("read the roles' holders: %v", err)
	}
	listed := []map[string]any{}
	for _, session := range slices.Sorted(maps.Keys(named)) {
		var placed bool
		if err := tour.database.Pool.QueryRow(ctx, `select exists (select 1 from session_projects where session_id = $1)`, session).Scan(&placed); err != nil {
			t.Fatalf("read whether %s is placed: %v", session, err)
		}
		if !placed {
			listed = append(listed, map[string]any{
				"session_id": session, "title": session, "state": "live", "roles": []string{}, "capabilities": []string{},
				"projects": append([]string{}, slices.Sorted(maps.Keys(named[session]))...),
			})
		}
	}
	if len(listed) == 0 {
		return
	}
	sessions, err := json.Marshal(listed)
	if err != nil {
		t.Fatalf("encode the listener's sessions: %v", err)
	}
	seedExec(t, tour.database, "list the sessions the fixture's events only name", `insert into route_roster (answered, sessions, sent_at, expires_at)
		values (true, $1::jsonb, now(), now() + interval '1 hour')
		on conflict (id) do update set answered = excluded.answered, sessions = excluded.sessions,
			sent_at = excluded.sent_at, expires_at = excluded.expires_at`, sessions)
}

// fixtureSessions is every session the events database holds name, read as leaveOutHiddenNames
// reads a name (leaveOutActor, leaveOutNames), each with the projects of the events that name it:
// acted holds the sessions that wrote an event, with the projects they wrote in, and named every
// session an event names, its writer among them. An event of no project adds its sessions and no
// project.
func fixtureSessions(t *testing.T, database *store.Store) (acted, named map[string]map[string]bool) {
	t.Helper()
	acted, named = map[string]map[string]bool{}, map[string]map[string]bool{}
	add := func(sessions map[string]map[string]bool, session, project string) {
		if sessions[session] == nil {
			sessions[session] = map[string]bool{}
		}
		if project != "" {
			sessions[session][project] = true
		}
	}
	rows, err := database.Pool.Query(context.Background(), `
		select e.type, e.actor, e.payload, coalesce(e.project_key, i.project_key, ar.project_key, '')
		from events e left join issues i on i.key = e.issue_key left join artifacts ar on ar.id = e.artifact_id`)
	if err != nil {
		t.Fatalf("read the fixture's events: %v", err)
	}
	defer rows.Close()
	for rows.Next() {
		var kind, project string
		var actor model.Actor
		var payload []byte
		if err := rows.Scan(&kind, &actor, &payload, &project); err != nil {
			t.Fatalf("read one of the fixture's events: %v", err)
		}
		if actor.Kind == "session" && actor.ID != "" {
			add(acted, actor.ID, project)
		}
		name := func(of namedRow, session string) bool {
			if of == namedSession && session != "" {
				add(named, session, project)
			}
			return false
		}
		leaveOutActor(&actor, name)
		var decoded map[string]any
		if json.Unmarshal(payload, &decoded) == nil {
			leaveOutNames(kind, decoded, name)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the fixture's events: %v", err)
	}
	return acted, named
}

// seededRowID is the id of the row a seeding request wrote, failing t unless it answered status.
func seededRowID(t *testing.T, what string, status int, response *httptest.ResponseRecorder) string {
	t.Helper()
	if response.Code != status {
		t.Fatalf("%s: %d %s, want %d", what, response.Code, response.Body.String(), status)
	}
	id := decodeBody[struct {
		ID string `json:"id"`
	}](t, response).ID
	if id == "" {
		t.Fatalf("%s: no id in %s", what, response.Body.String())
	}
	return id
}

// heldReads are the reads whose answers the server holds to their caller's viewer: the lists and
// the caller's own rows that bind it (sightFiltered), and the path rows whose rows name other
// issues, which leave out those the caller does not see.
var heldReads = []string{
	"GET /api/v1/projects", "GET /api/v2/projects", "GET /api/v1/settings/project-default-assignees",
	"GET /api/v1/issues", "GET /api/v2/issues", "GET /api/v1/issues/resolve", "GET /api/v2/projects/{key}/issues",
	"GET /api/v1/issues/{key}", "GET /api/v2/issues/{key}", "GET /api/v1/issues/{key}/map", "GET /api/v2/issues/{key}/map",
	"GET /api/v1/issues/{key}/events", "GET /api/v2/issues/{key}/events",
	"GET /api/v1/events/log", "GET /api/v2/events", "GET /api/v2/events/pages",
	"GET /api/v1/agents/{session_id}/messages", "GET /api/v2/agents/{session_id}/messages",
	"GET /api/v1/agents/{session_id}/artifacts", "GET /api/v2/agents/{session_id}/artifacts",
	"GET /api/v1/agents/{session_id}/artifacts/{slug}", "GET /api/v1/agents/{session_id}/artifacts/{slug}/versions/{number}",
	"GET /api/v1/agents/{session_id}/answers", "GET /api/v2/agents/{session_id}/answers",
	"GET /api/v1/broadcasts", "GET /api/v2/broadcasts", "GET /api/v1/broadcasts/{id}", "GET /api/v2/broadcasts/{id}",
	"GET /api/v1/asks/open", "GET /api/v2/asks", "GET /api/v1/inbox",
	"GET /api/v1/me/replies", "GET /api/v2/me/threads", "GET /api/v2/me/asks/by-session", "GET /api/v2/me/asks/waiting-count",
	"GET /api/v1/me/answers", "GET /api/v2/me/answers", "GET /api/v1/me/reviews", "GET /api/v1/me/documents/{id}/read",
	"GET /api/v2/me/marks", "GET /api/v2/me/marks/{kind}/{id}", "GET /api/v1/me/state", "GET /api/v1/me/agents/state",
	"GET /api/v1/block-links", "GET /api/v2/block-links",
}

// eventLogReads are the reads of the whole event log, which the switch of HIDDEN to public appends
// an event to: the read after it answers the events the read before it did, and more after them.
var eventLogReads = []string{"GET /api/v1/events/log", "GET /api/v2/events"}

// TestEachListAnswersAHiddenViewerWithoutTheHiddenRows sends every held read (heldReads) at
// HIDDEN's values and at SEEN's, SEEN's issue blocked by HIDDEN's among them, on the walk's
// fixture with every seed of it:
//   - no answer to sightRestricted or sightOutsider names anything of HIDDEN (hiddenMarkers) beyond
//     the values the request sent;
//   - sightControl, who sees HIDDEN, reads something of HIDDEN in each read but the counts
//     (countReads);
//   - each answer to sightControl, read while HIDDEN is private and so held to what sightControl
//     sees, which is every project, is byte for byte the answer to the same request once no project
//     is private, which every statement answers as it did before any viewer was held: an event log
//     read before the switch is the start of the one read after it, which also holds the switch's
//     own event.
func TestEachListAnswersAHiddenViewerWithoutTheHiddenRows(t *testing.T) {
	t.Parallel()
	tour := newRouteTour(t)
	f := sightFixtureOn(t, sightTourRig(tour), func(f *sightFixture) { seedHiddenReads(t, tour, f) })
	markers := f.hiddenMarkers()
	waiting := f.seen
	waiting.issue = f.seenWaiting
	routes := map[string]apiRoute{}
	for _, route := range f.rig.served.routes() {
		routes[route.Method+" "+route.Pattern] = route
	}
	type heldRead struct {
		route apiRoute
		call  sightCall
		body  string
	}
	var held []heldRead
	for _, name := range heldReads {
		route, mounted := routes[name]
		if !mounted {
			t.Fatalf("%s is not mounted", name)
		}
		seen := false
		for _, of := range []projectFixture{f.hidden, f.seen, waiting} {
			for _, call := range f.calls(route, of) {
				for _, login := range []string{sightRestricted, sightOutsider} {
					response := f.serve(route, call, login)
					if fields := leakedFields(response.Body.String(), markers, call); len(fields) > 0 {
						t.Errorf("%s at %s as %s: %v name HIDDEN: %d %.600s", name, call.target, login, fields, response.Code, response.Body.String())
					}
				}
				response := f.serve(route, call, sightControl)
				seen = seen || len(heldMarkers(markers, call, response.Body.String())) > 0
				held = append(held, heldRead{route: route, call: call, body: response.Body.String()})
			}
		}
		if !seen && !slices.Contains(countReads, name) {
			t.Errorf("%s: no answer to %s holds anything of HIDDEN, which %s sees", name, sightControl, sightControl)
		}
	}
	f.hiddenNoLonger(t)
	for _, read := range held {
		name := read.route.Method + " " + read.route.Pattern
		open := f.serve(read.route, read.call, sightControl).Body.String()
		if slices.Contains(eventLogReads, name) {
			if before, after := logItems(t, read.body), logItems(t, open); len(after) < len(before) || !slices.Equal(before, after[:len(before)]) {
				t.Errorf("%s at %s as %s: held, %.600s; with no project private, %.600s; want the held read to start the other",
					name, read.call.target, sightControl, read.body, open)
			}
			continue
		}
		if read.body != open {
			t.Errorf("%s at %s as %s: held, %.600s; with no project private, %.600s; want one answer",
				name, read.call.target, sightControl, read.body, open)
		}
	}
}

// logItems are the events an event log's answer lists, each as it is written: the array of
// /api/v1, or the items of /api/v2's page.
func logItems(t *testing.T, body string) []string {
	t.Helper()
	var items []json.RawMessage
	if err := json.Unmarshal([]byte(body), &items); err != nil {
		var page struct {
			Items []json.RawMessage `json:"items"`
		}
		if err := json.Unmarshal([]byte(body), &page); err != nil {
			t.Fatalf("read the events of %.600s: %v", body, err)
		}
		items = page.Items
	}
	written := make([]string, len(items))
	for index, item := range items {
		written[index] = string(item)
	}
	return written
}

// TestAHiddenSessionsDirectMessageAnswersAsMissing: the control viewer's direct message to HIDDEN's
// session, read as its conversation at both versions and as its blocks, answers sightOutsider and
// sightRestricted exactly as a message nobody holds, and answers sightControl the message.
func TestAHiddenSessionsDirectMessageAnswersAsMissing(t *testing.T) {
	t.Parallel()
	tour := newRouteTour(t)
	f := sightFixtureOn(t, sightTourRig(tour), func(f *sightFixture) {
		seedHiddenReads(t, tour, f)
	})
	direct := f.lookup(`select id::text from messages
		where target = 'session:' || $1 and in_reply_to is null and broadcast_id is null and issue_key is null`, f.hiddenSession)
	if direct == "x" {
		t.Fatal("the seeds wrote no direct message to HIDDEN's session")
	}
	for _, read := range []string{"/api/v1/messages/%s", "/api/v2/messages/%s", "/api/v1/messages/%s/blocks"} {
		hidden := strings.Replace(read, "%s", direct, 1)
		missing := strings.Replace(read, "%s", uuid.NewString(), 1)
		for _, login := range []string{sightOutsider, sightRestricted} {
			answer := dispatchRequest(t, tour.handler, http.MethodGet, hidden, nil, login)
			nobody := dispatchRequest(t, tour.handler, http.MethodGet, missing, nil, login)
			if answer.Code != http.StatusNotFound || answer.Code != nobody.Code || gateRefusalOf(answer).Code != gateRefusalOf(nobody).Code ||
				strings.Contains(answer.Body.String(), direct) {
				t.Errorf("%s as %s: %d %s; a message nobody holds: %d %s; want one 404", hidden, login, answer.Code, answer.Body.String(),
					nobody.Code, nobody.Body.String())
			}
		}
		if seen := dispatchRequest(t, tour.handler, http.MethodGet, hidden, nil, sightControl); seen.Code != http.StatusOK ||
			!strings.Contains(seen.Body.String(), direct) {
			t.Errorf("%s as %s: %d %s, want the message", hidden, sightControl, seen.Code, seen.Body.String())
		}
	}
}

// TestTheInboxCountsCountOnlyTheAsksTheirViewerSees: an ask a session opens on HIDDEN's issue,
// which is assigned to sightOutsider, waits on sightOutsider; while HIDDEN is private neither of
// sightOutsider's Inbox counts counts it, and once HIDDEN is public both do.
func TestTheInboxCountsCountOnlyTheAsksTheirViewerSees(t *testing.T) {
	t.Parallel()
	rig := newBrokerTokenRigOn(t, testServerOptions{testHooks: true})
	f := sightFixtureOn(t, rig, func(f *sightFixture) {
		seedMember(t, rig.database, rig.deps, sightOutsider, "full", "")
		if assigned := dispatchRequest(t, rig.handler, http.MethodPatch, "/api/v1/issues/"+f.hidden.issue,
			map[string]any{"assignee": sightOutsider}, "alice"); assigned.Code != http.StatusOK {
			t.Fatalf("assign HIDDEN's issue to %s: %d %s", sightOutsider, assigned.Code, assigned.Body.String())
		}
		createSessionAsk(t, rig.handler, f.hidden.issue, "Which way for HIDDEN's work?")
	})
	asking := sessionActor()["id"].(string)
	counts := func(t *testing.T) (waiting, bySession int) {
		t.Helper()
		count := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v2/me/asks/waiting-count", nil, sightOutsider)
		sessions := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v2/me/asks/by-session", nil, sightOutsider)
		if count.Code != http.StatusOK || sessions.Code != http.StatusOK {
			t.Fatalf("the counts as %s: %d %s; %d %s", sightOutsider, count.Code, count.Body.String(), sessions.Code, sessions.Body.String())
		}
		for _, row := range decodeBody[sessionAskCountsRead](t, sessions).Sessions {
			if row.SessionID == asking {
				bySession = row.WaitingOnYou
			}
		}
		return decodeBody[asksWaitingCount](t, count).Count, bySession
	}
	if waiting, bySession := counts(t); waiting != 0 || bySession != 0 {
		t.Errorf("while HIDDEN is private %s's Inbox counts %d asks waiting and %d of %s, want neither to count HIDDEN's ask",
			sightOutsider, waiting, bySession, asking)
	}
	f.hiddenNoLonger(t)
	if waiting, bySession := counts(t); waiting == 0 || bySession != 1 {
		t.Errorf("once HIDDEN is public %s's Inbox counts %d asks waiting and %d of %s, want HIDDEN's asks in both",
			sightOutsider, waiting, bySession, asking)
	}
}
