package api

// sight_lists_test.go holds what the reads that bind their caller's viewer (sightFiltered,
// sight_lists.go) answer beyond the mounted walk (sight_walk_test.go): the rows of HIDDEN's
// session's conversation and the control viewer's own rows the walk reads at HIDDEN's values
// (seedHiddenConversation); every list answering a viewer who does not see HIDDEN without HIDDEN's
// rows and with SEEN's, which it sees, and a viewer who sees every project exactly as once no
// project is private; the event log paged in short pages listing what it lists in one; a direct
// message of HIDDEN's session answering a viewer who may not read it as a message nobody holds;
// the Inbox's counts counting only the asks their viewer sees; and a key no issue holds whose
// prefix names HIDDEN answering as HIDDEN's issue does.

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func init() {
	sightWalkSeeds = append(sightWalkSeeds, seedHiddenConversation, seedHiddenExternalRef)
}

// countReads are the held reads that answer counts, which name no row: a count holds no marker,
// so TestTheInboxCountsCountOnlyTheAsksTheirViewerSees holds them to the asks their caller sees.
var countReads = []string{"GET /api/v2/me/asks/waiting-count", "GET /api/v2/me/asks/by-session"}

// seedHiddenExternalRef links HIDDEN's issue to a GitHub issue, and has the walk send GET
// /api/v1/issues/resolve at HIDDEN's values the reference to that GitHub issue, which holds nothing
// of HIDDEN, so the key the read answers is no value the request sent.
func seedHiddenExternalRef(t *testing.T, tour *routeTour, f *sightFixture) {
	t.Helper()
	seedExec(t, tour.database, "link HIDDEN's issue to a GitHub issue",
		`insert into issue_external_links (issue_key, url, kind) values ($1, 'https://github.com/sight/walk/issues/41', 'url')`, f.hidden.issue)
	f.walkValues["GET /api/v1/issues/resolve ?"] = url.Values{"ref": {"sight/walk#41"}}.Encode()
}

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
		"GET /api/v1/asks/open ?":                                                   url.Values{"project": {sightHidden}}.Encode(),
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
// as an answer of the listener that stays fresh past the test's end, beside every session the tour's
// listener lists, so no read asks that listener again and loses either.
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
	// The stored answer replaces the tour's listener's, so each session that listener lists stays
	// listed in it, as the listener lists it.
	own := map[string]bool{}
	for _, record := range listed {
		own[record["session_id"].(string)] = true
	}
	tour.listener.mu.Lock()
	for _, record := range tour.listener.sessions {
		if session, _ := record["session_id"].(string); !own[session] {
			listed = append(listed, record)
		}
	}
	tour.listener.mu.Unlock()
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

// seenEchoReads are the held reads whose answer at SEEN's values cannot name SEEN beyond the values
// the request sent, each with the reason, so that answer is held to being 2xx alone.
var seenEchoReads = map[string]string{
	"GET /api/v1/me/documents/{id}/read": "it names the document by the id the path sent, and the caller's read of it by a version and a time",
}

// sightSeenSession is the session the list test places in SEEN (seedSeenReads).
const sightSeenSession = "session-of-SEEN-0001"

// seenMarkers is what of SEEN's fixture an answer can name, as hiddenMarkers is HIDDEN's: SEEN's
// key, which every key of its issues and its session's id hold, the ids of its rows, and its
// issue's spec.
func (f *sightFixture) seenMarkers() []string {
	return []string{sightSeen, f.seen.document, f.seen.ask, f.seen.comment, f.seen.message,
		f.lookup(`select id::text from artifacts where issue_key = $1 and is_primary`, f.seen.issue)}
}

// seedSeenReads writes, before HIDDEN turns private, what each held read reads at SEEN's values for
// sightOutsider and sightRestricted, as seedHiddenReads and seedHiddenConversation write what
// sightControl reads at HIDDEN's, and sets the values of SEEN's the walk sends those reads
// (seenValues):
//   - SEEN's session (sightSeenSession), placed in SEEN and tied to sightRestricted alone, as a
//     session a restricted member's own credential proved, so both viewers read its conversation:
//     sightRestricted's direct message to it, which it answers, and broadcast to it, a file of its
//     conversation, and its message on SEEN's issue;
//   - for each of the two viewers, its comment on SEEN's issue that alice replied to, its answer to
//     an ask of alice's on that issue, a pin of the issue that holds SEEN's ask among the asks it
//     dismissed, a read of SEEN's document, a review of the issue's spec and a pin of SEEN's session;
//   - a sub-issue of SEEN's issue, which the issue's map draws; a link of the issue to a GitHub
//     issue, whose reference resolves it; and a document of the issue whose paragraph links a block
//     of the issue's spec.
func seedSeenReads(t *testing.T, tour *routeTour, f *sightFixture) {
	t.Helper()
	seedExec(t, tour.database, "place SEEN's session in SEEN",
		`insert into session_projects (session_id, project_key) values ($1, $2) on conflict do nothing`, sightSeenSession, sightSeen)
	seedExec(t, tour.database, "tie SEEN's session to "+sightRestricted,
		`insert into session_owners (session_id, login) values ($1, $2) on conflict do nothing`, sightSeenSession, sightRestricted)
	direct := seededRowID(t, sightRestricted+"'s direct message to SEEN's session", http.StatusCreated,
		dispatchRequest(t, tour.handler, http.MethodPost, "/api/v1/agents/"+sightSeenSession+"/messages",
			map[string]any{"body": "A note for SEEN's session.", "delivery": "aside"}, sightRestricted))
	asSession := map[string]any{"kind": "session", "id": sightSeenSession}
	seededRowID(t, "SEEN's session's reply", http.StatusCreated, sessionRequest(t, tour.handler, http.MethodPost,
		"/api/v1/messages/"+direct+"/reply", map[string]any{"actor": asSession, "attempt": 1, "body": "SEEN's session answers."}))
	seededRowID(t, "SEEN's session's message on SEEN's issue", http.StatusCreated, sessionRequest(t, tour.handler, http.MethodPost,
		"/api/v1/issues/"+f.seen.issue+"/messages", map[string]any{"actor": asSession, "body": "SEEN's session reports."}))
	broadcast := seededRowID(t, sightRestricted+"'s broadcast to SEEN's session", http.StatusCreated,
		dispatchRequest(t, tour.handler, http.MethodPost, "/api/v1/broadcasts", map[string]any{
			"body": "A broadcast for SEEN's session.", "delivery": "btw", "session_ids": []string{sightSeenSession},
		}, sightRestricted))
	awaitBackgroundWrites(t, tour.served)
	uploaded := multipartRequest(t, tour.handler, "/api/v1/agents/"+sightSeenSession+"/artifacts", map[string]string{"name": "SEEN-report.txt"},
		"SEEN-report.txt", "text/plain", []byte("SEEN's report.\n"), sightRestricted)
	if uploaded.Code != http.StatusCreated {
		t.Fatalf("upload a file to SEEN's session's conversation: %d %s", uploaded.Code, uploaded.Body.String())
	}
	file := decodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
	}](t, uploaded).Artifact
	createdIssue(t, "file SEEN's sub-issue", dispatchRequest(t, tour.handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": sightSeen, "title": "A SEEN sub-issue", "parent": f.seen.issue}, "alice"))
	seedExec(t, tour.database, "link SEEN's issue to a GitHub issue",
		`insert into issue_external_links (issue_key, url, kind) values ($1, 'https://github.com/sight/walk/issues/42', 'url')`, f.seen.issue)
	spec := f.lookup(`select id::text from artifacts where issue_key = $1 and is_primary`, f.seen.issue)
	comments := "/api/v1/issues/" + f.seen.issue + "/comments"
	for _, login := range []string{sightOutsider, sightRestricted} {
		remark := seededRowID(t, login+"'s comment on SEEN's issue", http.StatusCreated,
			dispatchRequest(t, tour.handler, http.MethodPost, comments, map[string]any{"body": "A remark on SEEN by " + login + "."}, login))
		seededRowID(t, "alice's reply to "+login+"'s comment", http.StatusCreated,
			dispatchRequest(t, tour.handler, http.MethodPost, comments, map[string]any{"body": "Alice's reply on SEEN.", "reply_to": remark}, "alice"))
		ask := seededRowID(t, "alice's ask of "+login+" on SEEN's issue", http.StatusCreated,
			dispatchRequest(t, tour.handler, http.MethodPost, "/api/v1/issues/"+f.seen.issue+"/asks",
				map[string]any{"question": "Which way for SEEN, " + login + "?"}, "alice"))
		seededRowID(t, login+"'s answer to alice's ask on SEEN", http.StatusOK,
			dispatchRequest(t, tour.handler, http.MethodPost, "/api/v1/asks/"+ask+"/answer",
				map[string]any{"text": "An answer on SEEN by " + login + "."}, login))
		for path, body := range map[string]map[string]any{
			"/api/v1/me/issues/" + f.seen.issue + "/state":      {"pinned": true, "dismissed": []string{f.seen.ask}},
			"/api/v1/me/documents/" + f.seen.document + "/read": {"version": 1},
			"/api/v1/me/agents/" + sightSeenSession + "/state":  {"pinned": true},
		} {
			if written := dispatchRequest(t, tour.handler, http.MethodPut, path, body, login); written.Code != http.StatusOK {
				t.Fatalf("PUT %s as %s: %d %s", path, login, written.Code, written.Body.String())
			}
		}
		if reviewed := dispatchRequest(t, tour.handler, http.MethodPost, "/api/v1/artifacts/"+spec+"/reviews",
			map[string]any{"state": "approved"}, login); reviewed.Code != http.StatusCreated {
			t.Fatalf("review SEEN's spec as %s: %d %s", login, reviewed.Code, reviewed.Body.String())
		}
	}
	awaitSettled(t, tour.database, spec)
	block := f.lookup(`select block_id from document_blocks where artifact_id::text = $1 order by block_id limit 1`, spec)
	if block == "x" {
		t.Fatalf("SEEN's spec %s holds no indexed block to link to", spec)
	}
	linking := uploadIssueDocument(t, tour.handler, f.seen.issue, "links.md",
		"Per dispatch://"+f.seen.issue+"/spec#b-"+text.EncodeBlockID(block)+".\n")
	from, to := "dispatch://"+f.seen.issue+"/artifact/"+linking.Slug, "dispatch://"+f.seen.issue+"/spec"
	if links := readBlockLinks(t, tour.handler, from, to).Links; len(links) == 0 {
		t.Fatalf("block links from %s to %s: none, want the one the document's paragraph writes", from, to)
	}
	for _, name := range heldReads {
		if strings.Contains(name, "{session_id}") {
			f.seenValues[name+" {session_id}"] = sightSeenSession
		}
	}
	linked := url.Values{"from": {from}, "to": {to}}.Encode()
	for name, value := range map[string]string{
		"GET /api/v1/agents/{session_id}/artifacts/{slug} {slug}":                   file.Slug,
		"GET /api/v1/agents/{session_id}/artifacts/{slug}/versions/{number} {slug}": file.Slug,
		"GET /api/v1/broadcasts/{id} {id}":                                          broadcast,
		"GET /api/v2/broadcasts/{id} {id}":                                          broadcast,
		"GET /api/v2/me/marks/{kind}/{id} {kind}":                                   "issue",
		"GET /api/v2/me/marks/{kind}/{id} {id}":                                     f.seen.issue,
		"GET /api/v1/issues/resolve ?":                                              url.Values{"ref": {"sight/walk#42"}}.Encode(),
		"GET /api/v1/block-links ?":                                                 linked,
		"GET /api/v2/block-links ?":                                                 linked,
		"GET /api/v1/asks/open ?":                                                   url.Values{"project": {sightSeen}}.Encode(),
	} {
		f.seenValues[name] = value
	}
}

// snapshotReads are the held reads whose answer names, as its top-level as_of, the database time of
// the one snapshot it read in, which no request names: two reads of the same rows name two times.
var snapshotReads = []string{"GET /api/v1/me/replies", "GET /api/v2/me/threads", "GET /api/v2/asks"}

// heldAgainstOpen is body, the answer to the read name, decoded as the held-against-open check
// compares it, and false for a body that is not one JSON value: HIDDEN's project row without its
// rank_revision, which the switch to public advances itself (trigger
// delivery_rank_visibility_revision), and the answer of a read snapshotReads names without its as_of.
func heldAgainstOpen(name, body string) (any, bool) {
	decoder := json.NewDecoder(strings.NewReader(body))
	decoder.UseNumber()
	var decoded any
	if decoder.Decode(&decoded) != nil || decoder.More() {
		return nil, false
	}
	var leaveOut func(value any)
	leaveOut = func(value any) {
		switch value := value.(type) {
		case map[string]any:
			if value["key"] == sightHidden {
				delete(value, "rank_revision")
			}
			for _, inner := range value {
				leaveOut(inner)
			}
		case []any:
			for _, inner := range value {
				leaveOut(inner)
			}
		}
	}
	leaveOut(decoded)
	if answer, object := decoded.(map[string]any); object && slices.Contains(snapshotReads, name) {
		delete(answer, "as_of")
	}
	return decoded, true
}

// heldOpenDifference is the first JSON pointer under path, by key and then by index, at which two
// decoded answers differ, and the value each holds there (nil where it holds none), or false where
// they hold the same.
func heldOpenDifference(path string, held, open any) (string, any, any, bool) {
	switch held := held.(type) {
	case map[string]any:
		other, object := open.(map[string]any)
		if !object {
			return path, held, open, true
		}
		keys := slices.Collect(maps.Keys(held))
		for key := range other {
			if _, both := held[key]; !both {
				keys = append(keys, key)
			}
		}
		slices.Sort(keys)
		for _, key := range keys {
			heldValue, inHeld := held[key]
			openValue, inOpen := other[key]
			if inHeld != inOpen {
				return pointerJoin(path, key), heldValue, openValue, true
			}
			if at, heldAt, openAt, differ := heldOpenDifference(pointerJoin(path, key), heldValue, openValue); differ {
				return at, heldAt, openAt, true
			}
		}
		return "", nil, nil, false
	case []any:
		other, array := open.([]any)
		if !array {
			return path, held, open, true
		}
		for index := range max(len(held), len(other)) {
			at := pointerJoin(path, fmt.Sprint(index))
			if index >= len(held) {
				return at, nil, other[index], true
			}
			if index >= len(other) {
				return at, held[index], nil, true
			}
			if at, heldAt, openAt, differ := heldOpenDifference(at, held[index], other[index]); differ {
				return at, heldAt, openAt, true
			}
		}
		return "", nil, nil, false
	}
	if held != open {
		return path, held, open, true
	}
	return "", nil, nil, false
}

// pinnedCall is call with query, where it is not empty, added to its target.
func pinnedCall(call sightCall, query string) sightCall {
	if query == "" {
		return call
	}
	separator := "?"
	if strings.Contains(call.target, "?") {
		separator = "&"
	}
	call.target += separator + query
	return call
}

// TestEachListAnswersAHiddenViewerWithoutTheHiddenRows sends every held read (heldReads) at
// HIDDEN's values and at SEEN's, SEEN's issue blocked by HIDDEN's among them, on the walk's
// fixture with every seed of it, what the two viewers who do not see HIDDEN read of SEEN
// (seedSeenReads), and EMPTY:
//   - no answer to sightRestricted or sightOutsider names anything of HIDDEN (hiddenMarkers) beyond
//     the values the request sent;
//   - each of sightRestricted and sightOutsider, who see SEEN, is answered 2xx by at least one call
//     of each read at SEEN's values, and that answer holds something of SEEN (seenMarkers) beyond
//     the values the request sent, but where the read is a count (countReads) or one seenEchoReads
//     names, which cannot name SEEN beyond them;
//   - sightControl, who sees HIDDEN, reads something of HIDDEN in each read but the counts: at
//     HIDDEN's values as the walk holds it (controlReadsHidden), a call that names no value by a
//     marker alone, or in an answer at SEEN's that holds something of HIDDEN;
//   - each answer to sightControl, read while HIDDEN is private and so held to what sightControl
//     sees, which is every project, is the answer to the same request once no project is private,
//     which every statement answers as it did before any viewer was held: each read that takes the
//     moment of its window or its answer from the clock is sent one (since, from, as_of), and the
//     two are compared by value but for what the switch to public changes of itself and a read's own
//     snapshot time (heldAgainstOpen), naming the first path at which they differ; an event log read
//     before the switch is the start of the one read after it, which also holds the switch's own
//     event.
func TestEachListAnswersAHiddenViewerWithoutTheHiddenRows(t *testing.T) {
	t.Parallel()
	tour := newRouteTour(t)
	f := sightFixtureOn(t, sightTourRig(tour), func(f *sightFixture) {
		seedSeenReads(t, tour, f)
		seedHiddenReads(t, tour, f)
	})
	f.empty = seedEmptyProject(t, f.rig)
	awaitSettled(t, f.rig.database, f.empty.document,
		f.lookup(`select id::text from artifacts where issue_key = $1 and is_primary`, f.empty.issue))
	awaitBackgroundWrites(t, f.rig.served)
	var now time.Time
	if err := f.rig.database.Pool.QueryRow(context.Background(), `select now()`).Scan(&now); err != nil {
		t.Fatalf("read the database's present time: %v", err)
	}
	// Each read that takes the moment of its window or its answer from the clock is sent one, so a
	// held read and the same read once no project is private ask the same window. The open asks'
	// cut is the database's present as read, to the microsecond (asof.ParseCut keeps that much): a
	// cut rounded down to the second falls before every ask the fixture wrote in the same second,
	// and the read then answers no ask to anyone.
	window := now.Add(-time.Hour).UTC().Format(time.RFC3339)
	clockPins := map[string]string{
		"GET /api/v1/agents/{session_id}/answers": url.Values{"since": {window}}.Encode(),
		"GET /api/v2/agents/{session_id}/answers": url.Values{"from": {window}}.Encode(),
		"GET /api/v1/asks/open":                   url.Values{"as_of": {now.UTC().Format(time.RFC3339Nano)}}.Encode(),
	}
	markers, seenMarkers := f.hiddenMarkers(), f.seenMarkers()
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
		_, echoes := seenEchoReads[name]
		holdsNoRow := echoes || slices.Contains(countReads, name)
		seen, served := false, map[string]bool{}
		var emptyCalls []sightCall
		for _, call := range f.calls(route, f.empty) {
			emptyCalls = append(emptyCalls, pinnedCall(call, clockPins[name]))
		}
		for _, of := range []projectFixture{f.hidden, f.seen, waiting} {
			for i, call := range f.calls(route, of) {
				call = pinnedCall(call, clockPins[name])
				for _, login := range []string{sightRestricted, sightOutsider} {
					response := f.serve(route, call, login)
					if fields := leakedFields(response.Body.String(), markers, call); len(fields) > 0 {
						t.Errorf("%s at %s as %s: %v name HIDDEN: %d %.600s", name, call.target, login, fields, response.Code, response.Body.String())
					}
					served[login] = served[login] || of.key == sightSeen && response.Code/100 == 2 &&
						(holdsNoRow || len(heldMarkers(seenMarkers, call, response.Body.String())) > 0)
				}
				response := f.serve(route, call, sightControl)
				// A call that names no value is held to a marker alone: sightOutsider holds rows of its
				// own here (seedSeenReads), so its answer differs from sightControl's whatever HIDDEN holds.
				if of.key == sightHidden && len(call.sent) > 0 {
					seen = seen || f.controlReadsHidden(route, call, i, emptyCalls, markers, response)
				} else {
					seen = seen || len(heldMarkers(markers, call, response.Body.String())) > 0
				}
				held = append(held, heldRead{route: route, call: call, body: response.Body.String()})
			}
		}
		if !seen && !slices.Contains(countReads, name) {
			t.Errorf("%s: no answer to %s reads anything of HIDDEN, which %s sees", name, sightControl, sightControl)
		}
		want := "a 2xx that holds something of SEEN"
		if holdsNoRow {
			want = "a 2xx"
		}
		for _, login := range []string{sightRestricted, sightOutsider} {
			if !served[login] {
				t.Errorf("%s: no answer to %s at SEEN's values is %s, though %s sees SEEN", name, login, want, login)
			}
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
		heldValue, heldJSON := heldAgainstOpen(name, read.body)
		openValue, openJSON := heldAgainstOpen(name, open)
		if !heldJSON || !openJSON {
			if read.body != open {
				t.Errorf("%s at %s as %s: held, %.600s; with no project private, %.600s; want one answer",
					name, read.call.target, sightControl, read.body, open)
			}
			continue
		}
		if at, was, is, differ := heldOpenDifference("", heldValue, openValue); differ {
			t.Errorf("%s at %s as %s: held and with no project private, the answers differ first at %s: %s held, %s open",
				name, read.call.target, sightControl, orRoot(at), abbreviateValue(was), abbreviateValue(is))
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

// TestAHeldEventLogPageIsWhatTheWholeLogStartsWith: as sightRestricted and sightOutsider, the event
// log read in short pages lists exactly the events the read of the whole log in one page lists, in
// its order: /api/v1's pages of 1 and of 3 events, each after the last event of the page before it,
// now and at a cut taken before HIDDEN's rows were seeded; and /api/v2's pages of 2 events at every
// offset, and paged by the last event of the page before, after it in ascending order and before it
// in descending order (sort=-id). /api/v2 reads no cut (as_of is 400 QUERY_KEY_UNKNOWN there). The walk's fixture with its hidden seeds holds message events of
// HIDDEN's session's conversation, which the held read's cheap pass leaves undecided and its
// judgment hides from both viewers (readSeenEventLog), so a page that meets one reads on past it,
// and an offset counts past it. Each cheap pass reads 2 events here (eventLogPassRows), so a whole
// read takes several passes, and a late offset several passes that count ids before the page's. At
// the cut the log lists no event written after it, though the control viewer's log now holds some.
//
// Controls: end readSeenEventLog's page rounds after the first, and a page that met a hidden
// message event ends short; count every event the offset's rounds read as one the viewer sees, and
// a late offset's page starts too early; move a descending read's after rather than its before,
// and its pages repeat the newest events; read the cut's pages at the present, and they list the
// events written after the cut. The comparison names each.
func TestAHeldEventLogPageIsWhatTheWholeLogStartsWith(t *testing.T) {
	// Not parallel: it sets eventLogPassRows, which every held read of the log reads.
	passRows := eventLogPassRows
	eventLogPassRows = 2
	testcleanup.Add(t, func() { eventLogPassRows = passRows })
	tour := newRouteTour(t)
	var cut asof.Cut
	f := sightFixtureOn(t, sightTourRig(tour), func(f *sightFixture) {
		settleServed(t, tour.served)
		cut = databaseCut(t, tour.database)
		awaitDatabasePast(t, tour.database, cut.Time())
		seedHiddenReads(t, tour, f)
	})
	settleServed(t, tour.served)
	read := func(path, login string) []string {
		t.Helper()
		response := dispatchRequest(t, f.rig.handler, http.MethodGet, path, nil, login)
		if response.Code != http.StatusOK {
			t.Fatalf("%s as %s: %d %.600s", path, login, response.Code, response.Body.String())
		}
		return logItems(t, response.Body.String())
	}
	idOf := func(item string) (event struct {
		ID       int64   `json:"id"`
		Type     string  `json:"type"`
		IssueKey *string `json:"issue_key"`
	}) {
		t.Helper()
		if err := json.Unmarshal([]byte(item), &event); err != nil {
			t.Fatalf("read the event %.600s: %v", item, err)
		}
		return event
	}
	whole := fmt.Sprintf("/api/v1/events/log?limit=%d", maxEventReplay)
	control := read(whole, sightControl)
	if len(control) >= maxEventReplay || len(control) <= 3*eventLogPassRows {
		t.Fatalf("the fixture's log holds %d events, want more than three passes of %d and fewer than one page of %d",
			len(control), eventLogPassRows, maxEventReplay)
	}
	var newestAtTheCut int64
	if err := tour.database.Pool.QueryRow(t.Context(), `select coalesce(max(id), 0) from events where created_at <= $1`, cut.Time()).Scan(&newestAtTheCut); err != nil {
		t.Fatalf("read the newest event at the cut: %v", err)
	}
	if newest := idOf(control[len(control)-1]).ID; newest <= newestAtTheCut {
		t.Fatalf("the control viewer's log ends at the event %d, at or before the cut's newest %d: want events written after the cut", newest, newestAtTheCut)
	}
	present := func(path string) string { return path }
	atTheCut := func(path string) string { return withAsOf(t, path, cut) }
	for _, login := range []string{sightRestricted, sightOutsider} {
		events := read(whole, login)
		listed := map[int64]bool{}
		for _, item := range events {
			listed[idOf(item).ID] = true
		}
		hiddenMessages := 0
		for _, item := range control {
			if event := idOf(item); strings.HasPrefix(event.Type, "message.") && event.IssueKey == nil && !listed[event.ID] {
				hiddenMessages++
			}
		}
		if hiddenMessages == 0 {
			t.Fatalf("%s's log hides no message event of no issue that %s's lists, so no page reads on past one", login, sightControl)
		}
		for _, when := range []struct {
			name string
			at   func(string) string
		}{{"now", present}, {"at the cut", atTheCut}} {
			wholeThen := read(when.at(whole), login)
			if when.name == "at the cut" {
				for _, item := range wholeThen {
					if id := idOf(item).ID; id > newestAtTheCut {
						t.Errorf("%s's log at the cut lists the event %d, written after the cut's newest %d", login, id, newestAtTheCut)
					}
				}
			}
			for _, size := range []int{1, 3} {
				var paged []string
				for after := int64(0); ; {
					page := read(when.at(fmt.Sprintf("/api/v1/events/log?after=%d&limit=%d", after, size)), login)
					paged = append(paged, page...)
					if len(page) < size {
						break
					}
					after = idOf(page[len(page)-1]).ID
				}
				if !slices.Equal(paged, wholeThen) {
					t.Errorf("%s's log %s in pages of %d lists %d events, the whole log in one page %d: want the same events in the same order",
						login, when.name, size, len(paged), len(wholeThen))
				}
			}
			if when.name != "now" {
				continue
			}
			for _, order := range []struct{ sort, cursor string }{{"", "after"}, {"&sort=-id", "before"}} {
				eventsV2 := read(fmt.Sprintf("/api/v2/events?limit=%d%s", maxEventReplay, order.sort), login)
				if len(eventsV2) <= 3*eventLogPassRows {
					t.Fatalf("%s's /api/v2/events%s lists %d events, want more than three passes of %d", login, order.sort, len(eventsV2), eventLogPassRows)
				}
				for offset := range len(eventsV2) + 1 {
					page := read(fmt.Sprintf("/api/v2/events?limit=2&offset=%d%s", offset, order.sort), login)
					if want := eventsV2[offset:min(offset+2, len(eventsV2))]; !slices.Equal(page, want) {
						t.Errorf("%s's /api/v2/events%s at offset %d lists %d events, want the %d the whole log holds there",
							login, order.sort, offset, len(page), len(want))
					}
				}
				var paged []string
				for cursor := ""; len(paged) <= len(eventsV2); {
					page := read(fmt.Sprintf("/api/v2/events?limit=2%s%s", order.sort, cursor), login)
					paged = append(paged, page...)
					if len(page) < 2 {
						break
					}
					cursor = fmt.Sprintf("&%s=%d", order.cursor, idOf(page[len(page)-1]).ID)
				}
				if !slices.Equal(paged, eventsV2) {
					t.Errorf("%s's /api/v2/events%s paged by %s lists %d events, the whole log in one page %d: want the same events in the same order",
						login, order.sort, order.cursor, len(paged), len(eventsV2))
				}
			}
		}
	}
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

// TestTheHiddenKeysReadAnswersAlikeOnEitherSideOfItsKeptPlan holds hiddenIssueKeys to one answer
// on each side of hiddenIssueKeysKeptPlan: the key of the issue of a project the viewer does not
// see and a key no issue holds whose prefix names that project, and neither the key of an issue of
// a project it sees nor a key no issue holds whose prefix names no project, read once with as many
// keys as the kept plan reads and once with one more, which arrive under
// QueryExecModeDescribeExec.
func TestTheHiddenKeysReadAnswersAlikeOnEitherSideOfItsKeptPlan(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	for _, statement := range []string{
		`insert into projects (key, name, default_assignee) values ('HKSEEN', 'Seen', 'alice@d.example'), ('HKHIDDEN', 'Hidden', 'alice@d.example')`,
		`insert into issues (key, project_key, number, title, created_by, rank)
		 values ('HKSEEN-1', 'HKSEEN', 1, 'Seen', '{"kind":"user","id":"alice"}', '00000001'),
		        ('HKHIDDEN-1', 'HKHIDDEN', 1, 'Hidden', '{"kind":"user","id":"alice"}', '00000002')`,
	} {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("seed: %v", err)
		}
	}
	viewer := model.Viewer{Sees: []string{"HKSEEN"}}
	for _, count := range []int{hiddenIssueKeysKeptPlan, hiddenIssueKeysKeptPlan + 1} {
		keys := []string{"HKSEEN-1", "HKHIDDEN-1", "HKHIDDEN-99"}
		for len(keys) < count {
			keys = append(keys, fmt.Sprintf("HKNONE-%d", len(keys)))
		}
		hidden, err := hiddenIssueKeys(ctx, database.Pool, viewer, keys)
		if err != nil {
			t.Fatalf("hiddenIssueKeys over %d keys: %v", count, err)
		}
		if want := map[string]bool{"HKHIDDEN-1": true, "HKHIDDEN-99": true}; !maps.Equal(hidden, want) {
			t.Errorf("hiddenIssueKeys over %d keys = %v, want %v", count, hidden, want)
		}
	}
}

// TestAMissingKeyOfAHiddenProjectAnswersAsAHiddenIssue: two events of SEEN's issue, one naming
// HIDDEN's issue as its parent and one naming HIDDEN-99, a key no issue holds whose prefix names
// HIDDEN, answer sightOutsider, who does not see HIDDEN, alike in the issue's feed but for each
// event's own id, seq and time, and neither names its key; sightControl, who sees HIDDEN, reads
// each naming its key.
//
// Control: with the prefix arm of issueKeyHiddenSQL answering false in hiddenIssueKeysStatement,
// the event naming HIDDEN-99 names it to sightOutsider, and the two answer apart.
func TestAMissingKeyOfAHiddenProjectAnswersAsAHiddenIssue(t *testing.T) {
	// Not parallel: its control sets hiddenIssueKeysStatement, which every held read of an issue's
	// key reads.
	f := newSightFixture(t)
	missing := sightHidden + "-99"
	if held := f.lookup(`select key from issues where key = $1`, missing); held != "x" {
		t.Fatalf("an issue holds %s, which the test needs no issue to hold", missing)
	}
	seqs := map[string]int{}
	for _, key := range []string{f.hidden.issue, missing} {
		var seq int
		if err := f.rig.database.Pool.QueryRow(t.Context(), `
			with next as (update issues set last_seq = last_seq + 1 where key = $1 returning last_seq)
			insert into events (issue_key, seq, type, actor, payload, notify)
			select $1, next.last_seq, 'issue.updated', '{"kind":"user","id":"alice"}', jsonb_build_object('parent', $2::text), false
			from next
			returning seq`, f.seen.issue, key).Scan(&seq); err != nil {
			t.Fatalf("write an event of %s naming %s as its parent: %v", f.seen.issue, key, err)
		}
		seqs[key] = seq
	}
	// eventsAs is each of the two events as login reads it in the feed, by the key it was written
	// naming, without its own id, seq and time.
	eventsAs := func(t *testing.T, login string) map[string]string {
		t.Helper()
		feed := "/api/v1/issues/" + f.seen.issue + "/events"
		response := dispatchRequest(t, f.rig.handler, http.MethodGet, feed, nil, login)
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s as %s: %d %.600s", feed, login, response.Code, response.Body.String())
		}
		read := map[string]string{}
		for _, item := range logItems(t, response.Body.String()) {
			var event map[string]any
			if err := json.Unmarshal([]byte(item), &event); err != nil {
				t.Fatalf("read the event %.600s: %v", item, err)
			}
			for key, seq := range seqs {
				if event["seq"] != float64(seq) {
					continue
				}
				delete(event, "id")
				delete(event, "seq")
				delete(event, "created_at")
				encoded, err := json.Marshal(event)
				if err != nil {
					t.Fatalf("write the event naming %s: %v", key, err)
				}
				read[key] = string(encoded)
			}
		}
		if len(read) != len(seqs) {
			t.Fatalf("GET %s as %s lists %d of the two events (%v), want both", feed, login, len(read), seqs)
		}
		return read
	}
	for key, event := range eventsAs(t, sightControl) {
		if !strings.Contains(event, key) {
			t.Errorf("%s reads the event written naming %s as %s, want it to name %s", sightControl, key, event, key)
		}
	}
	held := eventsAs(t, sightOutsider)
	for key, event := range held {
		if strings.Contains(event, key) {
			t.Errorf("%s reads the event written naming %s as %s, which names it", sightOutsider, key, event)
		}
	}
	if held[f.hidden.issue] != held[missing] {
		t.Errorf("%s reads the event naming %s as %s, and the one naming %s as %s: want one answer",
			sightOutsider, f.hidden.issue, held[f.hidden.issue], missing, held[missing])
	}

	t.Run("control: a prefix arm that answers false tells the two apart", func(t *testing.T) {
		const arm = "else exists (select 1 from projects named"
		if count := strings.Count(hiddenIssueKeysStatement, arm); count != 1 {
			t.Fatalf("hiddenIssueKeysStatement holds %q %d times, want once: %s", arm, count, hiddenIssueKeysStatement)
		}
		statement := hiddenIssueKeysStatement
		hiddenIssueKeysStatement = strings.Replace(statement, arm, "else false and exists (select 1 from projects named", 1)
		testcleanup.Add(t, func() { hiddenIssueKeysStatement = statement })
		broken := eventsAs(t, sightOutsider)
		if !strings.Contains(broken[missing], missing) || broken[f.hidden.issue] == broken[missing] {
			t.Errorf("with no prefix arm %s reads the event naming %s as %s, and the one naming %s as %s: want %s named and two answers",
				sightOutsider, f.hidden.issue, broken[f.hidden.issue], missing, broken[missing], missing)
		}
	})
}
