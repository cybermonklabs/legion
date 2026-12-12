package api

import (
	"bytes"
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// The text every case writes: badProse breaks the phrasal-verb rule (badRule), one of the rules
// the bundle enables, and cleanProse breaks none of them.
const (
	badProse    = "We will spin up the server."
	badRule     = "phrasal-verb"
	cleanProse  = "The build failed because the cache was empty."
	checkWriter = "s-writer"
	daemonID    = "legion-daemon:WCK"
	// readerSession is the live session the rig's listener holds, which a send to an agent and a
	// broadcast reach.
	readerSession = "s-reader"
)

// writingRules is the prose policy of every mounted route (routeRow.Writing), by "<method>
// <pattern>".
func writingRules() map[string]writingRoute {
	rules := map[string]writingRoute{}
	for _, route := range (&server{deps: Deps{TestHooksEnabled: true}}).routes() {
		rules[route.Method+" "+route.Pattern] = route.Writing
	}
	return rules
}

type writingCheckRig struct {
	t        *testing.T
	handler  http.Handler
	database *store.Store
	// served is the rig's server, whose reader rule a test reads directly (wantReader).
	served *server
	// broken is the rig's document store, which hands the load breakNextLoad names a history
	// that does not decode.
	broken  *invalidLoadOnceStore
	token   agentTokenResponse
	fixture writingCheckFixture
	// uploads counts the documents the rig's cases uploaded, each under a name of its own.
	uploads int
}

// writingCheckFixture is the record every write of the check's tests is made on. A case at
// /api/v2 writes on records of its own where a write changes what a second write may do.
type writingCheckFixture struct {
	issue, spec                                 string
	notesID, notesSlug, notesV2ID               string
	editOneID, editTwoSlug, editThreeID         string
	projectDocID, projectDocSlug                string
	rebuildID, rebuildV2ID                      string
	askEdit, askAnswer, askResolve, askDecline  string
	askEditV2, askStateV2                       string
	message, messageV2, agentMessage            string
	comment, commentV2, commentBody, agentReply string
	result, resultV2                            string
}

// newWritingCheckRig builds the rig every write of the check's tests takes place on. A write the
// route refuses records nothing (recordTakenWrites), so the rig builds the state each write needs:
// a listener holding the session a send to an agent and a broadcast reach, a document store that
// can break a document for its rebuild, messages and comments delivered to checkWriter for its
// replies, and results checkWriter recorded for its retractions. alice reads every text of it:
// she holds the issue, the project's default assignee is her, she wrote the comments and messages
// the replies answer, and she opened the direct conversation.
func newWritingCheckRig(t *testing.T, tracers ...pgx.QueryTracer) *writingCheckRig {
	t.Helper()
	listener, _ := newBroadcastListener(t, `[{"session_id":"`+readerSession+`","title":"Reader","capabilities":["aside","btw","steer"],"last_seen":100}]`)
	var broken *invalidLoadOnceStore
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{
		envoyURL: listener.URL,
		tracer: func() pgx.QueryTracer {
			if len(tracers) > 0 {
				return tracers[0]
			}
			return nil
		}(),
		persistence: func(database *store.Store) docs.VersionedStore {
			broken = &invalidLoadOnceStore{VersionedStore: docs.NewPgVersioned(database), invalid: make(map[string]bool)}
			return broken
		},
	})
	rig := &writingCheckRig{t: t, handler: handler, database: database, served: served, broken: broken}
	rig.token = mintPersonalToken(t, handler, "alice", "writer", []string{model.ScopePerson, model.ScopeApprove})
	rig.exec(`insert into people (email) values ('bob'), ('dana') on conflict do nothing`)
	issue := createInteractionIssue(t, handler, "WCK", "Writing check issue", "Seed paragraph here.\n")
	f := &rig.fixture
	f.issue, f.spec = issue.Key, issue.PrimaryArtifactID
	upload := func(target, name string) (string, string) {
		response := dispatchRequest(t, handler, http.MethodPost, target, map[string]any{"name": name, "content": "Seed paragraph here.\n"}, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("upload %s: %d %s", name, response.Code, response.Body.String())
		}
		uploaded := decodeBody[artifactUploadResponse](t, response)
		return uploaded.Artifact.ID, uploaded.Artifact.Slug
	}
	issueArtifacts := "/api/v1/issues/" + f.issue + "/artifacts"
	f.notesID, f.notesSlug = upload(issueArtifacts, "notes")
	f.notesV2ID, _ = upload(issueArtifacts, "notes two")
	f.editOneID, _ = upload(issueArtifacts, "edit one")
	_, f.editTwoSlug = upload(issueArtifacts, "edit two")
	f.editThreeID, _ = upload(issueArtifacts, "edit three")
	f.rebuildID, _ = upload(issueArtifacts, "rebuilt")
	f.rebuildV2ID, _ = upload(issueArtifacts, "rebuilt two")
	f.projectDocID, f.projectDocSlug = upload("/api/v1/projects/WCK/artifacts", "guide")
	for _, ask := range []*string{&f.askEdit, &f.askAnswer, &f.askResolve, &f.askDecline, &f.askEditV2, &f.askStateV2} {
		*ask = rig.created("create an ask", rig.asSession(http.MethodPost, "/api/v1/issues/"+f.issue+"/asks",
			map[string]any{"question": "Which port should the server use?"}))
	}
	messages := "/api/v1/issues/" + f.issue + "/messages"
	for _, message := range []*string{&f.message, &f.messageV2} {
		*message = rig.created("create a message", dispatchRequest(t, handler, http.MethodPost, messages, map[string]any{"body": "The queue is empty."}, "alice"))
		rig.deliverMessage(*message, checkWriter, 1)
	}
	f.agentMessage = rig.created("create an agent's message", rig.asSession(http.MethodPost, messages, map[string]any{"body": "The worker is idle."}))
	comments := "/api/v1/issues/" + f.issue + "/comments"
	for _, comment := range []*string{&f.comment, &f.commentV2} {
		*comment = rig.created("create a comment", dispatchRequest(t, handler, http.MethodPost, comments, map[string]any{"body": "The cache is warm."}, "alice"))
		rig.deliverComment(*comment, checkWriter, 1)
	}
	f.commentBody = rig.created("create a comment", dispatchRequest(t, handler, http.MethodPost, comments, map[string]any{"body": "The disk is full."}, "alice"))
	f.agentReply = rig.created("create an agent's comment", rig.asSession(http.MethodPost, comments, map[string]any{"body": "The index is current."}))
	// Results checkWriter recorded on the issue, so each retraction is text on that issue and the
	// writer's to take back.
	uploadDocument(t, handler, "/api/v1/issues/"+f.issue, "verification.md", twoChecks)
	f.result = recordResultAsSession(t, handler, f.issue, checkWriter, resultBody("k1", "pass", headCommit, nil)).ID
	f.resultV2 = recordResultAsSession(t, handler, f.issue, checkWriter, resultBody("k1", "pass", headCommit, map[string]any{"run": "go test ./... -count=2"})).ID
	// alice's direct conversation with the agent session checkWriter, which makes her the person
	// who reads what that session puts into its conversation.
	rig.openConversation("user", "alice", checkWriter)
	rig.clearEvents()
	return rig
}

// created holds response to a 201 and answers the id of what it created.
func (rig *writingCheckRig) created(what string, response *httptest.ResponseRecorder) string {
	rig.t.Helper()
	if response.Code != http.StatusCreated {
		rig.t.Fatalf("%s: %d %s", what, response.Code, response.Body.String())
	}
	id := decodeBody[struct {
		ID string `json:"id"`
	}](rig.t, response).ID
	if id == "" {
		rig.t.Fatalf("%s: the answer names no id: %s", what, response.Body.String())
	}
	return id
}

// exec runs one statement on the rig's database: a test sets the record a write reads.
func (rig *writingCheckRig) exec(statement string, args ...any) {
	rig.t.Helper()
	if _, err := rig.database.Pool.Exec(context.Background(), statement, args...); err != nil {
		rig.t.Fatalf("%s: %v", statement, err)
	}
}

// deliverMessage records the message's attempt as sent to session, as the send leaves it, so
// session's reply to that attempt takes place.
func (rig *writingCheckRig) deliverMessage(messageID, session string, attempt int) {
	rig.t.Helper()
	rig.exec(`
		insert into message_deliveries (message_id, attempt, delivery, session_id, state)
		values ($1::uuid, $3, 'btw', $2, 'sent')`, messageID, session, attempt)
}

// deliverComment records the comment's mention of session, once, and the mention's attempt, sent
// to session, as the comment's create and its send leave them, so session's reply to that attempt
// takes place.
func (rig *writingCheckRig) deliverComment(commentID, session string, attempt int) {
	rig.t.Helper()
	rig.exec(`
		insert into comment_mentions (comment_id, target, delivery, resolved_session_id)
		values ($1::uuid, 'session:' || $2::text, 'steer', $2::text)
		on conflict (comment_id, target) do nothing`, commentID, session)
	rig.exec(`
		insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state, claimed_at)
		values ($1::uuid, 'session:' || $2::text, $3, 'steer', $2::text, 'sent', now())`, commentID, session, attempt)
}

// breakNextLoad leaves the document id out of every room and hands its next load a history that
// does not decode, the one state a rebuild takes place on.
func (rig *writingCheckRig) breakNextLoad(id string) {
	rig.t.Helper()
	if err := rig.served.deps.Docs.(*docs.Service).Evict(context.Background(), id); err != nil {
		rig.t.Fatalf("evict document %s: %v", id, err)
	}
	rig.broken.failNextLoad(id)
}

// openConversation opens a direct conversation to session, as the author kind and id write it,
// and answers its root message's id.
func (rig *writingCheckRig) openConversation(kind, id, session string) string {
	rig.t.Helper()
	var root string
	if err := rig.database.Pool.QueryRow(context.Background(), `
		insert into messages (author, body, target) values (jsonb_build_object('kind', $1::text, 'id', $2::text), 'Is the queue empty?', $3)
		returning id::text`, kind, id, "session:"+session).Scan(&root); err != nil {
		rig.t.Fatalf("open a direct conversation to %s: %v", session, err)
	}
	return root
}

// writingCheckRequest is one write a test sends, as many times as it needs: once, again under the
// same key as a replay, or with a header of its own.
type writingCheckRequest struct {
	method, target, contentType string
	body                        []byte
	header                      http.Header
}

// jsonWrite is a write of body as JSON with header.
func (rig *writingCheckRig) jsonWrite(method, target string, body map[string]any, header http.Header) writingCheckRequest {
	rig.t.Helper()
	data, err := json.Marshal(body)
	if err != nil {
		rig.t.Fatalf("encode %s %s: %v", method, target, err)
	}
	return writingCheckRequest{method: method, target: target, contentType: "application/json", body: data, header: header}
}

// sessionWrite is a write as the agent session session, with the deployment's shared token: the
// body names the session as its actor.
func (rig *writingCheckRig) sessionWrite(session, method, target string, body map[string]any) writingCheckRequest {
	withActor := maps.Clone(body)
	withActor["actor"] = map[string]any{"kind": "session", "id": session}
	return rig.jsonWrite(method, target, withActor, http.Header{"Authorization": {"Bearer agent-token"}})
}

// tokenWrite is a write with alice's personal token, acting for session through ?session=.
func (rig *writingCheckRig) tokenWrite(session, method, target string, body map[string]any) writingCheckRequest {
	separator := "?"
	if strings.Contains(target, "?") {
		separator = "&"
	}
	return rig.jsonWrite(method, target+separator+"session="+session, body, http.Header{"Authorization": {"Bearer " + rig.token.Token}})
}

// multipartWrite uploads one file part with its own content type, and a summary, as session.
func (rig *writingCheckRig) multipartWrite(target, name, contentType, content, summary, session string) writingCheckRequest {
	rig.t.Helper()
	fields := map[string]string{"name": name, "actor": `{"kind":"session","id":"` + session + `"}`}
	if summary != "" {
		fields["summary"] = summary
	}
	body, bodyType, err := apitest.MultipartUpload(fields, name, contentType, []byte(content))
	if err != nil {
		rig.t.Fatal(err)
	}
	return writingCheckRequest{method: http.MethodPost, target: target, contentType: bodyType, body: body.Bytes(),
		header: http.Header{"Authorization": {"Bearer agent-token"}}}
}

// send sends request with the headers given as name and value pairs beside its own.
func (rig *writingCheckRig) send(request writingCheckRequest, headers ...string) *httptest.ResponseRecorder {
	rig.t.Helper()
	sent := httptest.NewRequest(request.method, request.target, bytes.NewReader(request.body))
	sent.Header.Set("Content-Type", request.contentType)
	for name, values := range request.header {
		for _, value := range values {
			sent.Header.Add(name, value)
		}
	}
	for index := 0; index+1 < len(headers); index += 2 {
		sent.Header.Set(headers[index], headers[index+1])
	}
	response := httptest.NewRecorder()
	rig.handler.ServeHTTP(response, sent)
	return response
}

// asSession writes as the agent session checkWriter, with the deployment's shared token.
func (rig *writingCheckRig) asSession(method, target string, body map[string]any, headers ...string) *httptest.ResponseRecorder {
	rig.t.Helper()
	return rig.send(rig.sessionWrite(checkWriter, method, target, body), headers...)
}

// asSessionNamed writes as the agent session session.
func (rig *writingCheckRig) asSessionNamed(session, method, target string, body map[string]any) *httptest.ResponseRecorder {
	rig.t.Helper()
	return rig.send(rig.sessionWrite(session, method, target, body))
}

// asTokenFor writes with alice's personal token, acting for session through ?session=.
func (rig *writingCheckRig) asTokenFor(session, method, target string, body map[string]any, headers ...string) *httptest.ResponseRecorder {
	rig.t.Helper()
	return rig.send(rig.tokenWrite(session, method, target, body), headers...)
}

// multipartUpload uploads one file part with its own content type, and a summary, as session.
func (rig *writingCheckRig) multipartUpload(target, name, contentType, content, summary, session string) *httptest.ResponseRecorder {
	rig.t.Helper()
	return rig.send(rig.multipartWrite(target, name, contentType, content, summary, session))
}

// commentBodyTag is the ETag GET /api/v2/comments/{id}/body answers alice for the comment id now.
func (rig *writingCheckRig) commentBodyTag(id string) string {
	rig.t.Helper()
	response := dispatchRequest(rig.t, rig.handler, http.MethodGet, "/api/v2/comments/"+id+"/body", nil, "alice")
	if response.Code != http.StatusOK || response.Header().Get("ETag") == "" {
		rig.t.Fatalf("read the body of comment %s: %d %s", id, response.Code, response.Body.String())
	}
	return response.Header().Get("ETag")
}

// commentBodyPut is a PUT of body over comment id's body as alice reads it now, with alice's token
// acting for checkWriter.
func (rig *writingCheckRig) commentBodyPut(id, body string) writingCheckRequest {
	rig.t.Helper()
	request := rig.tokenWrite(checkWriter, http.MethodPut, "/api/v2/comments/"+id+"/body", map[string]any{"body": body})
	request.header.Set("If-Match", rig.commentBodyTag(id))
	return request
}

type writingCheckEventRow struct {
	Route, Method, ActorKind, ActorID, ActSession, TokenID, Outcome, Detail, Reader string
	Rules, Fields                                                                   []string
}

func (rig *writingCheckRig) events() []writingCheckEventRow {
	rig.t.Helper()
	rows, err := rig.database.Pool.Query(context.Background(), `
		select route, method, actor_kind, actor_id, coalesce(act_session, ''), coalesce(token_id, ''), outcome,
			coalesce(detail, ''), coalesce(reader, ''), rules, fields
		from writing_check_events order by id`)
	if err != nil {
		rig.t.Fatalf("read writing check events: %v", err)
	}
	defer rows.Close()
	var events []writingCheckEventRow
	for rows.Next() {
		var row writingCheckEventRow
		if err := rows.Scan(&row.Route, &row.Method, &row.ActorKind, &row.ActorID, &row.ActSession, &row.TokenID,
			&row.Outcome, &row.Detail, &row.Reader, &row.Rules, &row.Fields); err != nil {
			rig.t.Fatalf("scan a writing check event: %v", err)
		}
		events = append(events, row)
	}
	if err := rows.Err(); err != nil {
		rig.t.Fatalf("read writing check events: %v", err)
	}
	return events
}

func (rig *writingCheckRig) clearEvents() {
	rig.t.Helper()
	rig.exec(`delete from writing_check_events`)
}

// lastEvent is the one event the write just made: the rig clears the table before each write.
func (rig *writingCheckRig) lastEvent(what string) writingCheckEventRow {
	rig.t.Helper()
	events := rig.events()
	if len(events) != 1 {
		rig.t.Fatalf("%s: %d writing check events %+v, want one", what, len(events), events)
	}
	return events[0]
}

// wantRows holds what to rows writing check events, the table cleared before the call.
func (rig *writingCheckRig) wantRows(what string, rows int) {
	rig.t.Helper()
	if events := rig.events(); len(events) != rows {
		rig.t.Errorf("%s recorded %+v, want %d rows", what, events, rows)
	}
}

// eventsSince counts the events appended after the event id after, and those of them whose payload
// carries person_typed: true.
func (rig *writingCheckRig) eventsSince(after int64) (appended, typed int) {
	rig.t.Helper()
	if err := rig.database.Pool.QueryRow(context.Background(), `
		select count(*), count(*) filter (where payload ->> 'person_typed' = 'true') from events where id > $1`,
		after).Scan(&appended, &typed); err != nil {
		rig.t.Fatalf("count the events appended: %v", err)
	}
	return appended, typed
}

// lastEventID is the id of the newest event, 0 for none.
func (rig *writingCheckRig) lastEventID() int64 {
	rig.t.Helper()
	var id int64
	if err := rig.database.Pool.QueryRow(context.Background(), `select coalesce(max(id), 0) from events`).Scan(&id); err != nil {
		rig.t.Fatalf("read the newest event: %v", err)
	}
	return id
}
