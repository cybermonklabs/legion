package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// --- the reader rule inventory ---------------------------------------------------------------

// proseRoutesWithNoReaderRule is every route of routes whose request carries prose, by requests
// (mountedRequests' form: each type the route's body may be), that names neither a reader rule nor
// a dry-run reason: the routes TestEveryProseRouteNamesItsReaderRule fails on.
func proseRoutesWithNoReaderRule(routes []apiRoute, requests map[string][]any) []string {
	var missing []string
	for _, route := range routes {
		name := route.Method + " " + route.Pattern
		if slices.ContainsFunc(requests[name], requestCarriesProse) && route.Writing.Reader == "" && route.Writing.DryRun == "" {
			missing = append(missing, name)
		}
	}
	slices.Sort(missing)
	return missing
}

// TestEveryProseRouteNamesItsReaderRule holds every row of either version whose request carries
// prose, in any arm of a union, to the rule that decides its reader, or to the reason its dry run
// is not read; a row that carries no prose names neither; the generated-text mark is on the two
// /api/v1 delivery replies alone; and the send to an agent and the broadcast, at each version, are
// the only routes no person reads. The analyzer internal/lint/writingcheckroute reads a route's
// prose off the reader rule and the dry-run reason, so this test is what holds every write whose
// request carries prose to reaching the writing check.
func TestEveryProseRouteNamesItsReaderRule(t *testing.T) {
	t.Parallel()
	routes := (&server{deps: Deps{TestHooksEnabled: true}}).routes()
	requests := mountedRequests()
	for _, name := range proseRoutesWithNoReaderRule(routes, requests) {
		t.Errorf("%s carries prose but names neither a reader rule nor a dry-run reason", name)
	}
	generated := []string{"POST /api/v1/messages/{id}/reply", "POST /api/v1/comments/{id}/reply"}
	noReader := []string{
		"POST /api/v1/agents/{session_id}/messages", "POST /api/v2/agents/{session_id}/messages",
		"POST /api/v1/broadcasts", "POST /api/v2/broadcasts",
	}
	for _, route := range routes {
		name := route.Method + " " + route.Pattern
		carries := slices.ContainsFunc(requests[name], requestCarriesProse)
		if !carries && (route.Writing.Reader != "" || route.Writing.DryRun != "") {
			t.Errorf("%s names a writing rule but carries no prose", name)
		}
		if route.Writing.Reader != "" && route.Writing.DryRun != "" {
			t.Errorf("%s names both a reader rule and a dry-run reason", name)
		}
		if route.Writing.Generated != slices.Contains(generated, name) {
			t.Errorf("%s: Generated is %v; only the two /api/v1 delivery replies take the generated-text mark", name, route.Writing.Generated)
		}
		if (route.Writing.Reader == readerNone) != slices.Contains(noReader, name) {
			t.Errorf("%s has reader rule %q; only the send to an agent and the broadcast are read by no person", name, route.Writing.Reader)
		}
	}
}

// TestTheReaderRuleGuardFindsAProseRouteWithNoRule is the guard's negative control: a prose route
// that names no rule is found, and neither a route that carries no prose, nor one that names a
// rule, nor one whose dry run is not read is.
func TestTheReaderRuleGuardFindsAProseRouteWithNoRule(t *testing.T) {
	t.Parallel()
	route := func(pattern string, writing writingRoute) apiRoute {
		return apiRoute{routeRow: routeRow{Method: http.MethodPost, Pattern: pattern, Writing: writing}}
	}
	routes := []apiRoute{
		route("/api/v1/unruled/comments", writingRoute{}),
		route("/api/v1/unruled/handoffs", writingRoute{}),
		route("/api/v1/ruled/comments", writingRoute{Reader: readerIssue}),
		route("/api/v1/dry/comments", writingRoute{DryRun: resultDryRunWritesNothing}),
	}
	requests := map[string][]any{
		"POST /api/v1/unruled/comments": {commentInput{}},
		"POST /api/v1/unruled/handoffs": {createHandoffInput{}},
		"POST /api/v1/ruled/comments":   {commentInput{}},
		"POST /api/v1/dry/comments":     {commentInput{}},
	}
	if got := proseRoutesWithNoReaderRule(routes, requests); !slices.Equal(got, []string{"POST /api/v1/unruled/comments"}) {
		t.Errorf("routes with no reader rule = %q, want the unruled prose route alone", got)
	}
}

// --- the reader of each kind of text -----------------------------------------------------------

// unassign leaves the rig's issue with no assignee.
func (rig *writingCheckRig) unassign() {
	rig.exec(`update issues set assignee = null where key = $1`, rig.fixture.issue)
}

// noProjectDefault leaves the rig's project with no default assignee. Every project names one
// (20261111210103), so the test takes the column's not-null off in its own database to build
// the record where nobody holds the text: the rule then names no person.
func (rig *writingCheckRig) noProjectDefault() {
	rig.exec(`alter table projects alter column default_assignee drop not null`)
	rig.exec(`update projects set default_assignee = null where key = 'WCK'`)
}

// wantRead writes badProse through call and holds it to a write the check read, recorded findings
// with reader. The check refuses no write, and a write the route refuses records nothing
// (recordTakenWrites), so the write must take place: the rig builds the state each write needs.
func (rig *writingCheckRig) wantRead(what, reader string, call func() *httptest.ResponseRecorder) {
	rig.t.Helper()
	if !rig.wantTaken(what, call) {
		return
	}
	if event := rig.lastEvent(what); event.Outcome != store.WritingCheckFindings || event.Reader != reader {
		rig.t.Errorf("%s: event = %+v, want %s with reader %s", what, event, store.WritingCheckFindings, reader)
	}
}

// wantUnread writes badProse through call and holds the write to one the check did not read,
// recorded exempt_no_reader with no reader.
func (rig *writingCheckRig) wantUnread(what string, call func() *httptest.ResponseRecorder) {
	rig.t.Helper()
	if !rig.wantTaken(what, call) {
		return
	}
	if event := rig.lastEvent(what); event.Outcome != store.WritingCheckExemptNoReader || event.Reader != "" {
		rig.t.Errorf("%s: event = %+v, want %s with no reader", what, event, store.WritingCheckExemptNoReader)
	}
}

// wantTaken runs call on a cleared record and reports whether the route took the write, the one
// kind of write the check's decision is recorded for.
func (rig *writingCheckRig) wantTaken(what string, call func() *httptest.ResponseRecorder) bool {
	rig.t.Helper()
	rig.clearEvents()
	if response := call(); response.Code < 200 || response.Code >= 300 {
		rig.t.Errorf("%s: %d %s, want the write taken, whose decision alone is recorded", what, response.Code, response.Body.String())
		return false
	}
	return true
}

// session writes body as the agent session checkWriter.
func (rig *writingCheckRig) session(method, target string, body map[string]any) func() *httptest.ResponseRecorder {
	return func() *httptest.ResponseRecorder { return rig.asSession(method, target, body) }
}

// tokenFor writes body with alice's personal token acting for session.
func (rig *writingCheckRig) tokenFor(session, method, target string, body map[string]any) func() *httptest.ResponseRecorder {
	return func() *httptest.ResponseRecorder { return rig.asTokenFor(session, method, target, body) }
}

// insertID runs one insert that returns an id on the rig's database and answers the id: the
// reader tests write a text on an issue's document as the store holds it, with the document's
// id and no issue_key.
func (rig *writingCheckRig) insertID(statement string, args ...any) string {
	rig.t.Helper()
	var id string
	if err := rig.database.Pool.QueryRow(context.Background(), statement, args...).Scan(&id); err != nil {
		rig.t.Fatalf("%s: %v", statement, err)
	}
	return id
}

// wantReader holds the reader the check decides for a write of route, as checkWriter, on the
// record the path values name, with input the write's decoded body, to reader. It reads the
// route's rule itself (writingCheckReader) rather than a record: it is for a text every route
// refuses a write on, whose decision is recorded nowhere (recordTakenWrites).
func (rig *writingCheckRig) wantReader(what, reader, route string, values map[string]string, input any) {
	rig.t.Helper()
	method, _, _ := strings.Cut(route, " ")
	policy, mounted := writingRules()[route]
	if !mounted || policy.Reader == "" {
		rig.t.Fatalf("%s names no rule of a mounted route", route)
	}
	request := jsonRequest(rig.t, method, "/", nil, values)
	got, err := rig.served.writingCheckReader(context.Background(), request, policy.Reader, model.Actor{Kind: "session", ID: checkWriter}, input)
	if err != nil || got != reader {
		rig.t.Errorf("%s: the reader is %q (%v), want %s", what, got, err, reader)
	}
}

// TestTheWritingCheckReaderOfAnAsk: an ask's question, its options and an approval request's
// summary are read by the person the ask waits on - the person a create or an edit names in
// asked_of, else the issue's assignee, else the project's default assignee.
func TestTheWritingCheckReaderOfAnAsk(t *testing.T) {
	t.Parallel()
	rig := newWritingCheckRig(t)
	rig.exec(`update projects set default_assignee = 'dana' where key = 'WCK'`)
	rig.exec(`update asks set asked_of = 'bob' where id = $1`, rig.fixture.askEdit)
	asks := "/api/v1/issues/" + rig.fixture.issue + "/asks"
	approval := "/api/v1/artifacts/" + rig.fixture.notesID + "/approval-requests"
	question := map[string]any{"question": badProse}
	options := map[string]any{"question": "Which port should the server use?", "options": []map[string]any{{"label": badProse}}}
	handedToBob := map[string]any{"question": badProse, "asked_of": "bob"}

	rig.wantRead("an ask handed to bob", "bob", rig.session(http.MethodPatch, "/api/v1/asks/"+rig.fixture.askEdit, question))
	rig.wantRead("an ask with no chosen person", "alice", rig.session(http.MethodPatch, "/api/v1/asks/"+rig.fixture.askAnswer, question))
	rig.wantRead("a new ask on an assigned issue", "alice", rig.session(http.MethodPost, asks, question))
	rig.wantRead("a new ask's options", "alice", rig.session(http.MethodPost, asks, options))
	rig.wantRead("a new ask naming bob in asked_of", "bob", rig.session(http.MethodPost, asks, handedToBob))
	rig.wantRead("a new ask at /api/v2 naming bob in asked_of", "bob",
		rig.session(http.MethodPost, "/api/v2/issues/"+rig.fixture.issue+"/asks", handedToBob))
	rig.wantRead("a new ask on a document naming bob in asked_of", "bob",
		rig.session(http.MethodPost, "/api/v1/artifacts/"+rig.fixture.projectDocID+"/asks", handedToBob))
	rig.wantRead("an approval request on an assigned issue's document", "alice", rig.session(http.MethodPost, approval, map[string]any{"summary": badProse}))

	rig.unassign()
	rig.wantRead("an ask handed to bob on an unassigned issue", "bob", rig.session(http.MethodPatch, "/api/v1/asks/"+rig.fixture.askEdit, question))
	rig.wantRead("an ask on an unassigned issue", "dana", rig.session(http.MethodPatch, "/api/v1/asks/"+rig.fixture.askAnswer, question))
	rig.wantRead("a new ask on an unassigned issue", "dana", rig.session(http.MethodPost, asks, question))
	rig.wantRead("a new ask naming bob on an unassigned issue", "bob", rig.session(http.MethodPost, asks, handedToBob))
	rig.wantRead("an approval request on an unassigned issue's document", "dana",
		rig.session(http.MethodPost, "/api/v1/artifacts/"+rig.fixture.notesV2ID+"/approval-requests", map[string]any{"summary": badProse}))
}

// TestTheWritingCheckReaderOfACommentOnAnIssue: a comment is read by the issue's assignee, else
// the project's default assignee, and by nobody where the record names neither; a reply to a
// person's comment is read by that person whatever the issue names.
func TestTheWritingCheckReaderOfACommentOnAnIssue(t *testing.T) {
	t.Parallel()
	rig := newWritingCheckRig(t)
	rig.exec(`update projects set default_assignee = 'dana' where key = 'WCK'`)
	comments := "/api/v1/issues/" + rig.fixture.issue + "/comments"
	comment := map[string]any{"body": badProse}
	replyToAlice := map[string]any{"body": badProse, "reply_to": rig.fixture.comment}
	replyToSession := map[string]any{"body": badProse, "reply_to": rig.fixture.agentReply}

	rig.wantRead("a comment on an assigned issue", "alice", rig.session(http.MethodPost, comments, comment))
	rig.wantRead("a reply to a session's comment on an assigned issue", "alice", rig.session(http.MethodPost, comments, replyToSession))

	rig.unassign()
	rig.wantRead("a comment on an unassigned issue", "dana", rig.session(http.MethodPost, comments, comment))

	rig.noProjectDefault()
	rig.wantUnread("a comment on an issue whose record names nobody", rig.session(http.MethodPost, comments, comment))
	rig.wantUnread("a reply to a session's comment where nobody is named", rig.session(http.MethodPost, comments, replyToSession))
	rig.wantRead("a reply to alice's comment where nobody is named", "alice", rig.session(http.MethodPost, comments, replyToAlice))
	rig.wantRead("a session's reply to the delivery of alice's comment", "alice",
		rig.session(http.MethodPost, "/api/v1/comments/"+rig.fixture.comment+"/reply", map[string]any{"body": badProse, "attempt": 1}))
	rig.wantRead("a message answering alice's message where nobody is named", "alice",
		rig.session(http.MethodPost, "/api/v1/issues/"+rig.fixture.issue+"/messages", map[string]any{"body": badProse, "in_reply_to": rig.fixture.message}))
	rig.wantUnread("a message on an issue whose record names nobody",
		rig.session(http.MethodPost, "/api/v1/issues/"+rig.fixture.issue+"/messages", map[string]any{"body": badProse}))
}

// TestTheWritingCheckReaderOfTextOnAnIssuesDocument: a comment or an ask on an issue's document
// names the document and no issue, and is read by that issue's assignee, not by the project's
// default; a reply to a person's comment on the document is read by that person. Every route
// refuses a write on such a text, since the owner check takes a document only where no issue
// holds it, so the rule is read for each route directly (wantReader).
func TestTheWritingCheckReaderOfTextOnAnIssuesDocument(t *testing.T) {
	t.Parallel()
	rig := newWritingCheckRig(t)
	rig.exec(`update projects set default_assignee = 'dana' where key = 'WCK'`)
	onDocument := func(author string) string {
		return rig.insertID(`insert into comments (artifact_id, author, body) values ($1::uuid, $2::jsonb, 'The cache is warm.') returning id::text`,
			rig.fixture.notesID, author)
	}
	agentComment := onDocument(`{"kind":"session","id":"s-other"}`)
	bobComment := onDocument(`{"kind":"user","id":"bob"}`)
	agentReplyToBob := rig.insertID(`insert into comments (artifact_id, author, body, answers, reply_to) values ($1::uuid, $2::jsonb, 'The queue is empty.', $3::uuid, $3::uuid) returning id::text`,
		rig.fixture.notesID, `{"kind":"session","id":"s-other"}`, bobComment)
	ask := rig.insertID(`insert into asks (artifact_id, author, question) values ($1::uuid, $2::jsonb, 'Which port should the server use?') returning id::text`,
		rig.fixture.notesID, `{"kind":"session","id":"s-other"}`)
	handed := rig.insertID(`insert into asks (artifact_id, author, question, asked_of) values ($1::uuid, $2::jsonb, 'Which disk should the server use?', 'bob') returning id::text`,
		rig.fixture.notesID, `{"kind":"session","id":"s-other"}`)
	on := func(id string) map[string]string { return map[string]string{"id": id} }
	answering := func(id string) commentInput { return commentInput{Body: badProse, ReplyTo: &id} }
	issue := map[string]string{"key": rig.fixture.issue}

	rig.wantReader("a reply to a session's comment on the document", "alice", "POST /api/v1/comments/{id}/reply", on(agentComment), nil)
	rig.wantReader("an edit of a session's comment on the document", "alice", "PATCH /api/v1/comments/{id}", on(agentComment), nil)
	rig.wantReader("a new comment answering a session's comment on the document", "alice",
		"POST /api/v1/issues/{key}/comments", issue, answering(agentComment))
	rig.wantReader("an edit of an ask on the document", "alice", "PATCH /api/v1/asks/{id}", on(ask), nil)
	rig.wantReader("an answer to a session's ask on the document", "alice", "POST /api/v1/asks/{id}/answer", on(ask), nil)
	rig.wantReader("an edit of an ask on the document handed to bob", "bob", "PATCH /api/v1/asks/{id}", on(handed), nil)

	rig.wantReader("a reply to bob's comment on the document", "bob", "POST /api/v1/comments/{id}/reply", on(bobComment), nil)
	rig.wantReader("a new comment answering bob's comment on the document", "bob",
		"POST /api/v1/issues/{key}/comments", issue, answering(bobComment))
	rig.wantReader("an edit of a session's reply to bob on the document", "bob", "PATCH /api/v1/comments/{id}", on(agentReplyToBob), nil)
}

// TestTheWritingCheckReaderOfADirectConversation: a session's reply in a person's direct
// conversation, and a file it puts there, are read by that person; a reply in a conversation a
// session opened to another session, and a file put where no person has a conversation, by
// nobody. The send to an agent and the broadcast are read by nobody.
func TestTheWritingCheckReaderOfADirectConversation(t *testing.T) {
	t.Parallel()
	rig := newWritingCheckRig(t)
	reply := map[string]any{"body": badProse, "attempt": 1}
	fromBob := rig.openConversation("user", "bob", checkWriter)
	fromSession := rig.openConversation("session", "s-other", checkWriter)
	rig.deliverMessage(fromBob, checkWriter, 1)
	rig.deliverMessage(fromSession, checkWriter, 1)

	rig.wantRead("a direct message to bob", "bob", rig.session(http.MethodPost, "/api/v1/messages/"+fromBob+"/reply", reply))
	rig.wantUnread("a reply between two sessions", rig.session(http.MethodPost, "/api/v1/messages/"+fromSession+"/reply", reply))
	rig.wantRead("a file's summary in bob's conversation", "bob", func() *httptest.ResponseRecorder {
		return rig.multipartUpload("/api/v1/agents/"+checkWriter+"/artifacts", "trace.txt", "text/plain", "plain bytes", badProse, checkWriter)
	})
	rig.wantUnread("a file's summary where no person has a conversation", func() *httptest.ResponseRecorder {
		return rig.multipartUpload("/api/v1/agents/s-lonely/artifacts", "trace.txt", "text/plain", "plain bytes", badProse, "s-lonely")
	})
	rig.wantUnread("a send to an agent", rig.tokenFor(checkWriter, http.MethodPost, "/api/v1/agents/"+readerSession+"/messages",
		map[string]any{"body": badProse, "delivery": "btw"}))
	rig.wantUnread("a broadcast", rig.tokenFor(checkWriter, http.MethodPost, "/api/v1/broadcasts",
		map[string]any{"body": badProse, "delivery": "btw", "session_ids": []string{readerSession}}))
}

// TestTheWritingCheckReaderOfAProjectDocument: a project's document and the text on it are read
// by the project's default assignee, and by nobody where the project names none.
func TestTheWritingCheckReaderOfAProjectDocument(t *testing.T) {
	t.Parallel()
	rig := newWritingCheckRig(t)
	rig.exec(`update projects set default_assignee = 'dana' where key = 'WCK'`)
	edit := map[string]any{"ops": []map[string]any{{"op": "replace", "find": "Seed paragraph here.", "with": badProse}}}
	// The second edit replaces what the first wrote, so it finds what it replaces.
	editAgain := map[string]any{"ops": []map[string]any{{"op": "replace", "find": badProse, "with": "We will spin up the queue."}}}
	edits := "/api/v1/projects/WCK/artifacts/" + rig.fixture.projectDocSlug + "/edits"
	comments := "/api/v1/artifacts/" + rig.fixture.projectDocID + "/comments"

	rig.wantRead("an edit of a project document", "dana", rig.session(http.MethodPost, edits, edit))
	rig.wantRead("a comment on a project document", "dana", rig.session(http.MethodPost, comments, map[string]any{"body": badProse}))
	rig.wantRead("a new project document", "dana", rig.session(http.MethodPost, "/api/v1/projects/WCK/artifacts", map[string]any{"name": "runbook", "content": badProse}))

	rig.noProjectDefault()
	rig.wantUnread("an edit of a project document with no default assignee", rig.session(http.MethodPost, edits, editAgain))
	rig.wantUnread("a comment on a project document with no default assignee", rig.session(http.MethodPost, comments, map[string]any{"body": badProse}))
	// A new document of its own: the runbook above was written, and a version that adds no block
	// gives the check nothing to read.
	rig.wantUnread("a new project document with no default assignee", rig.session(http.MethodPost, "/api/v1/projects/WCK/artifacts",
		map[string]any{"name": "rota", "content": badProse}))
}

// TestTheWritingCheckReaderOfANewIssue: a new issue's title and spec are read by the person the
// create gives it, by the create's own rule (defaultAssignee): the assignee it names; for a create
// marked unassigned, the project's default assignee, who reads an issue nobody holds; else the
// person the credential acts for, whatever an explicit null says; else a parent's assignee where
// the parent is in the issue's own project, never one of another project; else the project's
// default assignee.
func TestTheWritingCheckReaderOfANewIssue(t *testing.T) {
	t.Parallel()
	rig := newWritingCheckRig(t)
	rig.exec(`update projects set default_assignee = 'dana' where key = 'WCK'`)
	issues := "/api/v1/issues"
	create := func(fields map[string]any) map[string]any {
		// Each reader case reuses this title; force permits the write without skipping the writing check.
		body := map[string]any{"project": "WCK", "title": badProse, "force": true}
		for name, value := range fields {
			body[name] = value
		}
		return body
	}
	// parent creates an issue assigned to bob in project, as alice, and answers its key.
	parent := func(project, title string) string {
		response := dispatchRequest(t, rig.handler, http.MethodPost, issues, map[string]any{"project": project, "title": title, "assignee": "bob"}, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("create %s in %s: %d %s", title, project, response.Code, response.Body.String())
		}
		return decodeBody[struct {
			Key string `json:"key"`
		}](t, response).Key
	}
	sameProject := parent("WCK", "A parent here")
	if response := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": "OTH", "name": "Other project"}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create the other project: %d %s", response.Code, response.Body.String())
	}
	otherProject := parent("OTH", "A parent there")

	rig.wantRead("a new issue naming bob", "bob", rig.session(http.MethodPost, issues, create(map[string]any{"spec": badProse, "assignee": "Bob"})))
	rig.wantRead("a new issue naming nobody, from a credential that acts for nobody", "dana", rig.session(http.MethodPost, issues, create(nil)))
	rig.wantRead("a new issue at /api/v2 naming nobody", "dana", rig.session(http.MethodPost, "/api/v2/issues", create(nil)))
	// alice's personal token names checkWriter as the writer: a session whose credential alice owns.
	owned := map[string]any{"kind": "session", "id": checkWriter}
	rig.wantRead("a new issue marked unassigned", "dana",
		rig.tokenFor(checkWriter, http.MethodPost, issues, create(map[string]any{"unassigned": true, "actor": owned})))
	rig.wantRead("a new issue with an explicit null assignee, from a session credential alice owns", "alice",
		rig.tokenFor(checkWriter, http.MethodPost, issues, create(map[string]any{"assignee": nil, "actor": owned})))
	rig.wantRead("a new issue naming nobody, from a session credential alice owns", "alice",
		rig.tokenFor(checkWriter, http.MethodPost, issues, create(map[string]any{"actor": owned})))
	rig.wantRead("a new issue under a parent of its own project", "bob", rig.session(http.MethodPost, issues, create(map[string]any{"parent": sameProject})))
	rig.wantRead("a new issue under a parent of another project", "dana", rig.session(http.MethodPost, issues, create(map[string]any{"parent": otherProject})))
}

// TestTheWritingCheckReaderOfAMessageEdit: a session's edit of its message is read by the person
// who wrote the message it answers, else by the issue's assignee, else by the project's default
// assignee.
func TestTheWritingCheckReaderOfAMessageEdit(t *testing.T) {
	t.Parallel()
	rig := newWritingCheckRig(t)
	rig.exec(`update projects set default_assignee = 'dana' where key = 'WCK'`)
	messages := "/api/v1/issues/" + rig.fixture.issue + "/messages"
	fromBob := rig.created("bob's message", dispatchRequest(t, rig.handler, http.MethodPost, messages, map[string]any{"body": "Is the queue empty?"}, "bob"))
	answeringBob := rig.created("the session's answer to bob", rig.asSession(http.MethodPost, messages, map[string]any{"body": "The queue is empty.", "in_reply_to": fromBob}))
	edit := map[string]any{"body": badProse}

	rig.wantRead("an edit of the answer to bob", "bob", rig.session(http.MethodPatch, "/api/v1/messages/"+answeringBob, edit))
	rig.wantRead("an edit at /api/v2 of the answer to bob", "bob", rig.session(http.MethodPatch, "/api/v2/messages/"+answeringBob, edit))
	rig.wantRead("an edit of a message that answers nobody", "alice", rig.session(http.MethodPatch, "/api/v1/messages/"+rig.fixture.agentMessage, edit))
	rig.unassign()
	rig.wantRead("an edit of a message that answers nobody on an unassigned issue", "dana",
		rig.session(http.MethodPatch, "/api/v1/messages/"+rig.fixture.agentMessage, map[string]any{"body": "We will spin up the queue."}))
	rig.wantRead("an edit of the answer to bob on an unassigned issue", "bob",
		rig.session(http.MethodPatch, "/api/v1/messages/"+answeringBob, map[string]any{"body": "We will spin up the worker."}))
}
