package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/writingcheck"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// --- the registry ----------------------------------------------------------------------------

// unmarkedProseMembers is every member of request that holds text and that the registry marks
// neither prose nor not prose: the members TestTheProseRegistryMarksEveryRequestStringField fails
// on.
func unmarkedProseMembers(request reflect.Type) []string {
	var missing []string
	walkProseMembers(request, func(member proseMember) {
		if member.leaf && !member.marked {
			missing = append(missing, member.path)
		}
	})
	return missing
}

// TestTheProseRegistryMarksEveryRequestStringField holds the registry (writing_check_fields.go) to
// every request type a mounted route takes, at both versions and in each arm of a union: each
// member that holds text is marked prose or not prose with a reason, and no mark names a member no
// mounted request carries.
func TestTheProseRegistryMarksEveryRequestStringField(t *testing.T) {
	t.Parallel()
	reached := map[reflect.Type]map[string]bool{}
	requests := mountedRequests()
	for _, name := range slices.Sorted(maps.Keys(requests)) {
		for _, request := range requests[name] {
			walkProseMembers(reflect.TypeOf(request), func(member proseMember) {
				if reached[member.owner] == nil {
					reached[member.owner] = map[string]bool{}
				}
				reached[member.owner][member.name] = true
				if member.leaf && (!member.marked || (!member.mark.prose && member.mark.why == "")) {
					t.Errorf("%s: %s has no prose mark or exclusion reason", name, member.path)
				}
			})
		}
	}
	for owner, marks := range proseRegistry {
		for member := range marks {
			if !reached[owner][member] {
				t.Errorf("proseRegistry marks %s.%s, which no mounted request carries", owner, member)
			}
		}
	}
}

// TestTheProseRegistryFindsAnUnmarkedField is the negative control of the registry test: a
// request type with a string member the registry does not mark, nested and plain, is found.
func TestTheProseRegistryFindsAnUnmarkedField(t *testing.T) {
	t.Parallel()
	type nested struct {
		Words string `json:"words"`
	}
	type probe struct {
		Plain  string            `json:"plain"`
		Nested []nested          `json:"nested"`
		Map    map[string]string `json:"map"`
		Raw    json.RawMessage   `json:"raw"`
		Any    any               `json:"any"`
		Count  int               `json:"count"`
	}
	want := []string{"plain", "nested[].words", "map", "raw", "any"}
	if got := unmarkedProseMembers(reflect.TypeFor[probe]()); !slices.Equal(got, want) {
		t.Errorf("unmarked members = %q, want %q", got, want)
	}
	if unmarked := unmarkedProseMembers(reflect.TypeFor[commentInput]()); len(unmarked) != 0 {
		t.Errorf("commentInput has unmarked members %q", unmarked)
	}
}

// TestTheProseRegistryReadsEveryProseFieldOfARequest pins the reading: nested members, lists by
// index, a raw member through its shape, and nothing the registry marks not prose.
func TestTheProseRegistryReadsEveryProseFieldOfARequest(t *testing.T) {
	t.Parallel()
	reason := "This issue has no part in the architecture."
	question := "Which port should the server use?"
	var ask createAskInput
	ask.Question = question
	ask.Options = []model.AskOption{{Label: "Port one", Description: "The old port."}, {Label: "Port two"}}
	quote := "a quote of the document"
	ask.Anchor = &model.AnchorInput{Artifact: "doc", Quote: &quote}
	want := []writingcheck.Field{
		{Name: "question", Text: question},
		{Name: "options[0].label", Text: "Port one"},
		{Name: "options[0].description", Text: "The old port."},
		{Name: "options[1].label", Text: "Port two"},
	}
	if got := proseFieldsOf(ask); !reflect.DeepEqual(got, want) {
		t.Errorf("ask fields = %+v, want %+v", got, want)
	}
	issue := createIssueInput{Title: "A title", Components: json.RawMessage(`{"mode":"none","reason":"` + reason + `"}`)}
	if got := proseFieldsOf(issue); !reflect.DeepEqual(got, []writingcheck.Field{
		{Name: "title", Text: "A title"}, {Name: "components.reason", Text: reason},
	}) {
		t.Errorf("issue fields = %+v", got)
	}
	edit := editArtifactInput{Ops: []model.EditOp{{Op: "replace", Find: "old words", With: "New words."}}}
	if got := proseFieldsOf(edit); !reflect.DeepEqual(got, []writingcheck.Field{{Name: "ops[0].with", Text: "New words."}}) {
		t.Errorf("edit fields = %+v, want the text the edit adds alone", got)
	}
}

// --- the actor rule and the blocks a version adds ----------------------------------------------

func TestTheWritingCheckActorRule(t *testing.T) {
	t.Parallel()
	for _, probe := range []struct {
		name      string
		actor     model.Actor
		exemption string
	}{
		{"an agent session", model.Actor{Kind: "session", ID: "s-writer"}, ""},
		{"a project's daemon", model.Actor{Kind: "session", ID: "legion-daemon:WCK"}, writingcheck.ExemptDaemon},
		{"a person for themselves", model.Actor{Kind: "user", ID: "alice"}, writingcheck.ExemptPerson},
		{"a person's token with no session", model.Actor{Kind: "user", ID: "alice", Act: &model.ActorAct{TokenID: "t"}}, writingcheck.ExemptPerson},
		{"a person's token acting for a session", model.Actor{Kind: "user", ID: "alice", Act: &model.ActorAct{Session: "s-writer"}}, ""},
		{"a person's token acting for the daemon", model.Actor{Kind: "user", ID: "alice", Act: &model.ActorAct{Session: "legion-daemon:WCK"}}, writingcheck.ExemptDaemon},
		{"Dispatch itself", model.Actor{Kind: "system", ID: "dispatch"}, writingcheck.ExemptSystem},
	} {
		if exemption := writingCheckExemption(probe.actor); exemption != probe.exemption {
			t.Errorf("%s: exemption %q, want %q", probe.name, exemption, probe.exemption)
		}
	}
}

func TestTheWritingCheckReadsTheBlocksANewVersionAdds(t *testing.T) {
	t.Parallel()
	previous := "# Plan\n\nThe first paragraph.\n\n- one item\n- two item\n\n| a | b |\n| - | - |\n| c | d |\n\n```\ncode; here\n\nstill code\n```\n"
	next := "# Plan\n\nThe first paragraph.\n\nA new paragraph.\n\n- one item\n- three item\n  - nested item\n\n| a | b |\n| - | - |\n| c | e |\n\n```\ncode; here\n\nstill code\n```\n"
	want := "A new paragraph.\n\n- three item\n\n- nested item\n\nc\n\ne"
	if got := addedMarkdownBlocks(previous, next); got != want {
		t.Errorf("added blocks = %q, want %q", got, want)
	}
	if got := addedMarkdownBlocks("", "One.\n\nTwo.\n"); got != "One.\n\nTwo." {
		t.Errorf("a first version = %q, want every block", got)
	}
}

// --- the write path --------------------------------------------------------------------------

func TestTheWritingCheckLeavesUnavailableDatabaseRefusalsToTheHandler(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		database *store.Store
	}{
		{"no store", nil},
		{"no pool", &store.Store{}},
	} {
		t.Run(row.name, func(t *testing.T) {
			mux := http.NewServeMux()
			testcleanup.Add(t, Register(mux, t.Context(), Deps{
				Store: row.database, AgentTokens: sharedAgentTokens(t, "agent-token"),
			}).Wait)
			for _, version := range []string{"/api/v1", "/api/v2"} {
				path := version + "/artifacts/" + uuid.NewString() + "/approval-requests"
				answer := agentRequest(t, mux, http.MethodPost, path, map[string]any{
					"summary": "The deployment checks passed.",
					"actor":   map[string]any{"kind": "session", "id": "approval-writer"},
				}, "agent-token")
				requireRefused(t, answer, http.StatusServiceUnavailable, "DATABASE_UNAVAILABLE")
			}
		})
	}
}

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

// A query-local cancellation fails only the auxiliary read, not the request or primary write.
type previousWordingFault struct {
	armed atomic.Bool
	fired atomic.Bool
}

func (f *previousWordingFault) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, "select coalesce((select markdown from artifact_versions") && f.armed.CompareAndSwap(true, false) {
		f.fired.Store(true)
		failed, cancel := context.WithCancel(ctx)
		cancel()
		return failed
	}
	return ctx
}

func (*previousWordingFault) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func TestTheWritingCheckPreparationFaultRefusesNoUploadOrRebuild(t *testing.T) {
	t.Parallel()
	fault := &previousWordingFault{}
	rig := newWritingCheckRig(t, fault)
	for _, version := range []string{"/api/v1", "/api/v2"} {
		t.Run(version, func(t *testing.T) {
			target := version + "/issues/" + rig.fixture.issue + "/artifacts"
			name, id := "notes", rig.fixture.notesID
			if version == "/api/v2" {
				name, id = "notes two", rig.fixture.notesV2ID
			}
			precondition := uploadBase(t, rig.handler, id)
			rig.clearEvents()
			fault.fired.Store(false)
			fault.armed.Store(true)
			response := rig.asSession(http.MethodPost, target, map[string]any{
				"name": name, "content": "The upload survives the auxiliary read fault.", "precondition": precondition,
			})
			if response.Code != http.StatusCreated || !fault.fired.Load() {
				t.Fatalf("upload under a preparation fault: %d %s, fault fired %t", response.Code, response.Body.String(), fault.fired.Load())
			}
			if text := agentText(t, rig.handler, id); !strings.Contains(text, "The upload survives") {
				t.Fatalf("upload did not store its text: %s", text)
			}
			if event := rig.lastEvent("upload with failed preparation"); !strings.Contains(event.Detail, "previous wording could not be read") {
				t.Fatalf("the preparation fault was not recorded: %+v", event)
			}

			id, suffix := rig.fixture.rebuildID, "/rebuild"
			if version == "/api/v2" {
				id, suffix = rig.fixture.rebuildV2ID, "/rebuilds"
			}
			rig.breakNextLoad(id)
			rig.clearEvents()
			fault.fired.Store(false)
			fault.armed.Store(true)
			response = rig.send(rig.tokenWrite(checkWriter, http.MethodPost, version+"/artifacts/"+id+suffix,
				map[string]any{"markdown": "The rebuild survives the auxiliary read fault."}))
			if response.Code != http.StatusOK || !fault.fired.Load() {
				t.Fatalf("rebuild under a preparation fault: %d %s, fault fired %t", response.Code, response.Body.String(), fault.fired.Load())
			}
			if text := agentText(t, rig.handler, id); !strings.Contains(text, "The rebuild survives") {
				t.Fatalf("rebuild did not store its text: %s", text)
			}
			if event := rig.lastEvent("rebuild with failed preparation"); !strings.Contains(event.Detail, "previous wording could not be read") {
				t.Fatalf("the rebuild preparation fault was not recorded: %+v", event)
			}
		})
	}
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

// proseRouteCase is one route the check reads, with how a writer writes text through it and the
// field the text goes in.
type proseRouteCase struct {
	route string
	field string
	// write builds a write of text through the route, writing first each record that write needs.
	// The request it answers is sent once, under a key of its own, and once again under the same
	// key, as the replay of that key.
	write func(rig *writingCheckRig, text string) writingCheckRequest
	// wantStatus is the status a write answers, 0 for any status: a second call that writes what
	// the first wrote, such as a second answer to one ask, is refused, and records nothing.
	wantStatus int
}

func proseRouteCases() []proseRouteCase {
	session := func(method string, target func(f writingCheckFixture) string, body func(text string) map[string]any) func(*writingCheckRig, string) writingCheckRequest {
		return func(rig *writingCheckRig, text string) writingCheckRequest {
			return rig.sessionWrite(checkWriter, method, target(rig.fixture), body(text))
		}
	}
	token := func(method string, target func(f writingCheckFixture) string, body func(text string) map[string]any) func(*writingCheckRig, string) writingCheckRequest {
		return func(rig *writingCheckRig, text string) writingCheckRequest {
			return rig.tokenWrite(checkWriter, method, target(rig.fixture), body(text))
		}
	}
	at := func(path string) func(writingCheckFixture) string {
		return func(writingCheckFixture) string { return path }
	}
	field := func(name string, extra ...any) func(string) map[string]any {
		return func(text string) map[string]any {
			body := map[string]any{name: text}
			for index := 0; index+1 < len(extra); index += 2 {
				body[extra[index].(string)] = extra[index+1]
			}
			return body
		}
	}
	// replace edits a document's text in place: the first call replaces the seed, and each call
	// after it the text the call before it wrote, so every call finds what it replaces.
	replace := func() func(text string) map[string]any {
		found := "Seed paragraph here."
		return func(text string) map[string]any {
			body := map[string]any{"ops": []map[string]any{{"op": "replace", "find": found, "with": text}}}
			found = text
			return body
		}
	}
	upload := func(target func(f writingCheckFixture) string) func(*writingCheckRig, string) writingCheckRequest {
		return func(rig *writingCheckRig, text string) writingCheckRequest {
			rig.uploads++
			return rig.sessionWrite(checkWriter, http.MethodPost, target(rig.fixture),
				map[string]any{"name": fmt.Sprintf("upload %d", rig.uploads), "content": text})
		}
	}
	// reply answers a delivered attempt of the text id names: the first call answers the attempt
	// the rig delivered, and each call after it a new attempt it delivers, so every call is a reply
	// that posts. A second reply to one attempt is its replay, which posts nothing and records no
	// row (TestTheWritingCheckRecordsNoRowForAReplyThatWritesNothing).
	reply := func(target func(f writingCheckFixture) string, id func(f writingCheckFixture) string,
		deliver func(rig *writingCheckRig, id, session string, attempt int)) func(*writingCheckRig, string) writingCheckRequest {
		attempt := 0
		return func(rig *writingCheckRig, text string) writingCheckRequest {
			attempt++
			if attempt > 1 {
				deliver(rig, id(rig.fixture), checkWriter, attempt)
			}
			return rig.sessionWrite(checkWriter, http.MethodPost, target(rig.fixture), map[string]any{"body": text, "attempt": attempt})
		}
	}
	result := func(text string) map[string]any {
		return resultBody("k1", "pass", headCommit, map[string]any{"run": text, "negative_control": cleanProse})
	}
	issue := func(path string) func(f writingCheckFixture) string {
		return func(f writingCheckFixture) string { return strings.ReplaceAll(path, "{key}", f.issue) }
	}
	return []proseRouteCase{
		// Issues.
		// Both versions reuse the same titles; force permits the writes without skipping the writing check.
		{"POST /api/v1/issues", "title", session(http.MethodPost, at("/api/v1/issues"), field("title", "project", "WCK", "force", true)), http.StatusCreated},
		{"POST /api/v2/issues", "title", session(http.MethodPost, at("/api/v2/issues"), field("title", "project", "WCK", "force", true)), http.StatusCreated},
		{"PATCH /api/v1/issues/{key}", "title", session(http.MethodPatch, issue("/api/v1/issues/{key}"), field("title")), http.StatusOK},
		{"PATCH /api/v2/issues/{key}", "title", session(http.MethodPatch, issue("/api/v2/issues/{key}"), field("title")), http.StatusOK},
		// Uploads.
		{"POST /api/v1/issues/{key}/artifacts", "content", upload(issue("/api/v1/issues/{key}/artifacts")), http.StatusCreated},
		{"POST /api/v2/issues/{key}/artifacts", "content", upload(issue("/api/v2/issues/{key}/artifacts")), http.StatusCreated},
		{"POST /api/v1/projects/{key}/artifacts", "content", upload(at("/api/v1/projects/WCK/artifacts")), http.StatusCreated},
		{"POST /api/v2/projects/{key}/artifacts", "content", upload(at("/api/v2/projects/WCK/artifacts")), http.StatusCreated},
		{"POST /api/v1/agents/{session_id}/artifacts", "summary", func(rig *writingCheckRig, text string) writingCheckRequest {
			rig.uploads++
			return rig.multipartWrite("/api/v1/agents/"+checkWriter+"/artifacts", fmt.Sprintf("trace-%d.txt", rig.uploads), "text/plain", "plain bytes", text, checkWriter)
		}, http.StatusCreated},
		{"POST /api/v2/agents/{session_id}/artifacts", "summary", func(rig *writingCheckRig, text string) writingCheckRequest {
			rig.uploads++
			return rig.multipartWrite("/api/v2/agents/"+checkWriter+"/artifacts", fmt.Sprintf("trace-%d.txt", rig.uploads), "text/plain", "plain bytes", text, checkWriter)
		}, http.StatusCreated},
		// Results.
		{"POST /api/v1/issues/{key}/results", "run", session(http.MethodPost, issue("/api/v1/issues/{key}/results"), result), 0},
		{"POST /api/v2/issues/{key}/results", "run", session(http.MethodPost, issue("/api/v2/issues/{key}/results"), result), 0},
		{"POST /api/v1/issues/{key}/results/dry-run", "run", session(http.MethodPost, issue("/api/v1/issues/{key}/results/dry-run"), result), http.StatusOK},
		{"POST /api/v2/issues/{key}/results/dry-run", "run", session(http.MethodPost, issue("/api/v2/issues/{key}/results/dry-run"), result), http.StatusOK},
		{"POST /api/v1/results/{id}/retract", "reason", session(http.MethodPost, func(f writingCheckFixture) string {
			return "/api/v1/results/" + f.result + "/retract"
		}, field("reason")), 0},
		{"PUT /api/v2/results/{id}/state", "reason", session(http.MethodPut, func(f writingCheckFixture) string {
			return "/api/v2/results/" + f.resultV2 + "/state"
		}, field("reason", "state", "retracted")), 0},
		// Messages.
		{"POST /api/v1/issues/{key}/messages", "body", session(http.MethodPost, issue("/api/v1/issues/{key}/messages"), field("body")), http.StatusCreated},
		{"POST /api/v2/issues/{key}/messages", "body", session(http.MethodPost, issue("/api/v2/issues/{key}/messages"), field("body")), http.StatusCreated},
		{"POST /api/v1/messages/{id}/reply", "body", reply(func(f writingCheckFixture) string { return "/api/v1/messages/" + f.message + "/reply" },
			func(f writingCheckFixture) string { return f.message }, (*writingCheckRig).deliverMessage), http.StatusCreated},
		{"POST /api/v2/messages/{id}/replies", "body", reply(func(f writingCheckFixture) string { return "/api/v2/messages/" + f.messageV2 + "/replies" },
			func(f writingCheckFixture) string { return f.messageV2 }, (*writingCheckRig).deliverMessage), http.StatusCreated},
		{"PATCH /api/v1/messages/{id}", "body", session(http.MethodPatch, func(f writingCheckFixture) string { return "/api/v1/messages/" + f.agentMessage }, field("body")), http.StatusOK},
		{"PATCH /api/v2/messages/{id}", "body", session(http.MethodPatch, func(f writingCheckFixture) string { return "/api/v2/messages/" + f.agentMessage }, field("body")), http.StatusOK},
		{"POST /api/v1/agents/{session_id}/messages", "body", token(http.MethodPost, at("/api/v1/agents/"+readerSession+"/messages"), field("body", "delivery", "btw")), 0},
		{"POST /api/v2/agents/{session_id}/messages", "body", token(http.MethodPost, at("/api/v2/agents/"+readerSession+"/messages"), field("body", "delivery", "btw")), 0},
		{"POST /api/v1/broadcasts", "body", token(http.MethodPost, at("/api/v1/broadcasts"), field("body", "delivery", "btw", "session_ids", []string{readerSession})), 0},
		{"POST /api/v2/broadcasts", "body", token(http.MethodPost, at("/api/v2/broadcasts"), field("body", "delivery", "btw", "session_ids", []string{readerSession})), 0},
		// Asks.
		{"POST /api/v1/issues/{key}/asks", "question", session(http.MethodPost, issue("/api/v1/issues/{key}/asks"), field("question")), http.StatusCreated},
		{"POST /api/v2/issues/{key}/asks", "question", session(http.MethodPost, issue("/api/v2/issues/{key}/asks"), field("question")), http.StatusCreated},
		{"POST /api/v1/artifacts/{id}/asks", "question", session(http.MethodPost, func(f writingCheckFixture) string { return "/api/v1/artifacts/" + f.projectDocID + "/asks" }, field("question")), http.StatusCreated},
		{"POST /api/v2/artifacts/{id}/asks", "question", session(http.MethodPost, func(f writingCheckFixture) string { return "/api/v2/artifacts/" + f.projectDocID + "/asks" }, field("question")), http.StatusCreated},
		{"PATCH /api/v1/asks/{id}", "question", session(http.MethodPatch, func(f writingCheckFixture) string { return "/api/v1/asks/" + f.askEdit }, field("question")), http.StatusOK},
		{"PATCH /api/v2/asks/{id}", "question", session(http.MethodPatch, func(f writingCheckFixture) string { return "/api/v2/asks/" + f.askEditV2 }, field("question")), http.StatusOK},
		{"POST /api/v1/asks/{id}/answer", "text", token(http.MethodPost, func(f writingCheckFixture) string { return "/api/v1/asks/" + f.askAnswer + "/answer" }, field("text", "expected_edited_at", nil)), 0},
		{"PUT /api/v2/asks/{id}/state", "text", token(http.MethodPut, func(f writingCheckFixture) string { return "/api/v2/asks/" + f.askStateV2 + "/state" },
			field("text", "state", "answered", "expected_edited_at", nil)), 0},
		{"POST /api/v1/asks/{id}/resolve", "reason", session(http.MethodPost, func(f writingCheckFixture) string { return "/api/v1/asks/" + f.askResolve + "/resolve" }, field("reason", "kind", "resolved")), 0},
		{"POST /api/v1/asks/{id}/decline", "note", token(http.MethodPost, func(f writingCheckFixture) string { return "/api/v1/asks/" + f.askDecline + "/decline" }, field("note")), 0},
		// Comments.
		{"POST /api/v1/issues/{key}/comments", "body", session(http.MethodPost, issue("/api/v1/issues/{key}/comments"), field("body")), http.StatusCreated},
		{"POST /api/v2/issues/{key}/comments", "body", session(http.MethodPost, issue("/api/v2/issues/{key}/comments"), field("body")), http.StatusCreated},
		{"POST /api/v1/artifacts/{id}/comments", "body", session(http.MethodPost, func(f writingCheckFixture) string { return "/api/v1/artifacts/" + f.projectDocID + "/comments" }, field("body")), http.StatusCreated},
		{"POST /api/v2/artifacts/{id}/comments", "body", session(http.MethodPost, func(f writingCheckFixture) string { return "/api/v2/artifacts/" + f.projectDocID + "/comments" }, field("body")), http.StatusCreated},
		{"POST /api/v1/comments/{id}/reply", "body", reply(func(f writingCheckFixture) string { return "/api/v1/comments/" + f.comment + "/reply" },
			func(f writingCheckFixture) string { return f.comment }, (*writingCheckRig).deliverComment), http.StatusCreated},
		{"POST /api/v2/comments/{id}/replies", "body", reply(func(f writingCheckFixture) string { return "/api/v2/comments/" + f.commentV2 + "/replies" },
			func(f writingCheckFixture) string { return f.commentV2 }, (*writingCheckRig).deliverComment), http.StatusCreated},
		{"PATCH /api/v1/comments/{id}", "body", token(http.MethodPatch, func(f writingCheckFixture) string { return "/api/v1/comments/" + f.comment }, field("body")), http.StatusOK},
		{"PATCH /api/v2/comments/{id}", "body", token(http.MethodPatch, func(f writingCheckFixture) string { return "/api/v2/comments/" + f.commentV2 }, field("body")), http.StatusOK},
		{"PUT /api/v2/comments/{id}/body", "body", func(rig *writingCheckRig, text string) writingCheckRequest {
			return rig.commentBodyPut(rig.fixture.commentBody, text)
		}, http.StatusOK},
		// Documents.
		{"POST /api/v1/artifacts/{id}/rebuild", "markdown", func(rig *writingCheckRig, text string) writingCheckRequest {
			rig.breakNextLoad(rig.fixture.rebuildID)
			return rig.tokenWrite(checkWriter, http.MethodPost, "/api/v1/artifacts/"+rig.fixture.rebuildID+"/rebuild", map[string]any{"markdown": text})
		}, 0},
		{"POST /api/v2/artifacts/{id}/rebuilds", "markdown", func(rig *writingCheckRig, text string) writingCheckRequest {
			rig.breakNextLoad(rig.fixture.rebuildV2ID)
			return rig.tokenWrite(checkWriter, http.MethodPost, "/api/v2/artifacts/"+rig.fixture.rebuildV2ID+"/rebuilds", map[string]any{"markdown": text})
		}, 0},
		{"POST /api/v1/artifacts/{id}/reviews", "reason", token(http.MethodPost, func(f writingCheckFixture) string { return "/api/v1/artifacts/" + f.notesID + "/reviews" },
			field("reason", "state", "changes_requested")), 0},
		{"POST /api/v2/artifacts/{id}/reviews", "reason", token(http.MethodPost, func(f writingCheckFixture) string { return "/api/v2/artifacts/" + f.notesV2ID + "/reviews" },
			field("reason", "state", "changes_requested")), 0},
		// The versioned review names the version its writer read, which must be the version the
		// review records: the document's latest settled version, as no approval request is open on
		// it until the approval-requests case below opens one.
		{"POST /api/v1/artifacts/{id}/versions/{number}/reviews", "reason", func(rig *writingCheckRig, text string) writingCheckRequest {
			version, err := settledVersionNumber(context.Background(), rig.database.Pool, rig.fixture.notesID)
			if err != nil {
				rig.t.Fatalf("read the settled version of the notes document: %v", err)
			}
			return rig.tokenWrite(checkWriter, http.MethodPost, fmt.Sprintf("/api/v1/artifacts/%s/versions/%d/reviews", rig.fixture.notesID, version),
				map[string]any{"reason": text, "state": "changes_requested"})
		}, http.StatusCreated},
		{"POST /api/v1/artifacts/{id}/approval-requests", "summary", session(http.MethodPost, func(f writingCheckFixture) string { return "/api/v1/artifacts/" + f.notesID + "/approval-requests" }, field("summary")), 0},
		{"POST /api/v2/artifacts/{id}/approval-requests", "summary", session(http.MethodPost, func(f writingCheckFixture) string { return "/api/v2/artifacts/" + f.notesV2ID + "/approval-requests" }, field("summary")), 0},
		{"POST /api/v1/artifacts/{id}/versions", "summary", session(http.MethodPost, func(f writingCheckFixture) string { return "/api/v1/artifacts/" + f.notesID + "/versions" }, field("summary")), 0},
		{"POST /api/v2/artifacts/{id}/versions", "summary", session(http.MethodPost, func(f writingCheckFixture) string { return "/api/v2/artifacts/" + f.notesV2ID + "/versions" }, field("summary")), 0},
		{"POST /api/v1/issues/{key}/artifacts/{slug}/versions", "summary", session(http.MethodPost, func(f writingCheckFixture) string {
			return "/api/v1/issues/" + f.issue + "/artifacts/" + f.notesSlug + "/versions"
		}, field("summary")), 0},
		{"POST /api/v1/projects/{key}/artifacts/{slug}/versions", "summary", session(http.MethodPost, func(f writingCheckFixture) string {
			return "/api/v1/projects/WCK/artifacts/" + f.projectDocSlug + "/versions"
		}, field("summary")), 0},
		{"POST /api/v1/artifacts/{id}/edits", "ops[0].with", session(http.MethodPost, func(f writingCheckFixture) string { return "/api/v1/artifacts/" + f.editOneID + "/edits" }, replace()), http.StatusOK},
		{"POST /api/v2/artifacts/{id}/edits", "ops[0].with", session(http.MethodPost, func(f writingCheckFixture) string { return "/api/v2/artifacts/" + f.editThreeID + "/edits" }, replace()), http.StatusOK},
		{"POST /api/v1/issues/{key}/artifacts/{slug}/edits", "ops[0].with", session(http.MethodPost, func(f writingCheckFixture) string {
			return "/api/v1/issues/" + f.issue + "/artifacts/" + f.editTwoSlug + "/edits"
		}, replace()), http.StatusOK},
		{"POST /api/v1/projects/{key}/artifacts/{slug}/edits", "ops[0].with", session(http.MethodPost, func(f writingCheckFixture) string {
			return "/api/v1/projects/WCK/artifacts/" + f.projectDocSlug + "/edits"
		}, replace()), http.StatusOK},
	}
}

// TestTheWritingCheckRecordsAndWritesOnEveryProseRoute is the check's behaviour on every route
// whose request carries prose, at both versions: a body breaking an enabled rule is written at
// once and recorded findings with the rule, its field and its reader, and a clean one is recorded
// clean. A route whose text no person reads (readerNone) writes the body, recorded
// exempt_no_reader. A write the route refuses records nothing, as it writes nothing else
// (recordTakenWrites), and every route takes at least one of its writes, which records exactly one
// row; that write sent again under its key is the key's replay, which runs no handler and records
// no row. A dry run, which the check does not read, records none. The cases are held to the
// route table: a route that starts to carry prose needs a case here.
func TestTheWritingCheckRecordsAndWritesOnEveryProseRoute(t *testing.T) {
	t.Parallel()
	rig := newWritingCheckRig(t)
	cases := proseRouteCases()
	rules := writingRules()
	covered := map[string]bool{}
	for _, c := range cases {
		if covered[c.route] {
			t.Errorf("%s has two cases", c.route)
		}
		covered[c.route] = true
	}
	requests := mountedRequests()
	for _, name := range slices.Sorted(maps.Keys(requests)) {
		if slices.ContainsFunc(requests[name], requestCarriesProse) && !covered[name] && !strings.Contains(name, "/_test") {
			t.Errorf("%s carries prose and has no case in proseRouteCases", name)
		}
	}
	for _, c := range cases {
		t.Run(c.route, func(t *testing.T) {
			rig.t = t
			method, route, _ := strings.Cut(c.route, " ")
			policy, mounted := rules[c.route]
			if !mounted {
				t.Fatalf("%s is no mounted route", c.route)
			}
			if policy.DryRun != "" {
				// The check does not read a dry run, which writes nothing, so it records nothing,
				// whatever its words break.
				for _, text := range []string{badProse, cleanProse} {
					rig.clearEvents()
					if answered := rig.send(c.write(rig, text)); answered.Code != c.wantStatus {
						t.Fatalf("%s: %d %s, want %d", c.route, answered.Code, answered.Body.String(), c.wantStatus)
					}
					rig.wantRows("the dry run", 0)
				}
				return
			}
			taken := 0
			replayed := false
			// write writes text through the route and answers the one row a write that took place
			// recorded, and false for a write the route refused, which must have recorded none.
			// The first write taken is sent again under its key: the replay records no row.
			write := func(text, what string) (writingCheckEventRow, bool) {
				t.Helper()
				rig.clearEvents()
				request := c.write(rig, text)
				key := uuid.NewString()
				written := rig.send(request, contracts.IdempotencyKeyHeader, key)
				if written.Code == http.StatusUnprocessableEntity || (c.wantStatus != 0 && written.Code != c.wantStatus) {
					t.Fatalf("%s: %d %s, want %d", what, written.Code, written.Body.String(), c.wantStatus)
				}
				if written.Code < 200 || written.Code >= 300 {
					rig.wantRows(fmt.Sprintf("%s, refused (%d %s),", what, written.Code, written.Body.String()), 0)
					return writingCheckEventRow{}, false
				}
				taken++
				event := rig.lastEvent(what)
				if !replayed {
					replayed = true
					rig.clearEvents()
					again := rig.send(request, contracts.IdempotencyKeyHeader, key)
					if again.Code != written.Code || again.Header().Get(contracts.IdempotencyReplayedHeader) == "" {
						t.Errorf("%s sent again under its key: %d %s, want the replay of its %d", what, again.Code, again.Body.String(), written.Code)
					}
					rig.wantRows("the keyed replay of "+what, 0)
				}
				return event, true
			}
			defer func() {
				if taken == 0 {
					t.Errorf("the route took none of its writes, so none shows it records one: give its case a write it takes")
				}
			}()
			if policy.Reader == readerNone {
				if event, took := write(badProse, "bad text to no person"); took && (event.Outcome != store.WritingCheckExemptNoReader ||
					event.Reader != "" || event.Route != route || event.Method != method) {
					t.Errorf("event = %+v, want %s with no reader on %s", event, store.WritingCheckExemptNoReader, c.route)
				}
				return
			}
			if event, took := write(badProse, "bad text"); took && (event.Outcome != store.WritingCheckFindings || event.Route != route ||
				event.Method != method || event.Reader != "alice" || !slices.Equal(event.Rules, []string{badRule}) ||
				!slices.Equal(event.Fields, []string{c.field})) {
				t.Errorf("bad text event = %+v, want %s with %s in %s and reader alice on %s", event, store.WritingCheckFindings, badRule, c.field, c.route)
			}
			want := store.WritingCheckClean
			if strings.HasSuffix(c.route, "/agents/{session_id}/artifacts") {
				want = store.WritingCheckExemptUnreadUpload
			}
			if event, took := write(cleanProse, "clean text"); took && (event.Outcome != want || event.Reader != "alice") {
				t.Errorf("clean event = %+v, want %s with reader alice", event, want)
			}
		})
	}
}

// replyTarget is one delivery reply mount, with how a test delivers a new attempt to checkWriter.
type replyTarget struct {
	route, target string
	deliver       func(attempt int)
}

// replyTargets are the four delivery reply mounts, each on a text of its own.
func (rig *writingCheckRig) replyTargets() []replyTarget {
	f := rig.fixture
	return []replyTarget{
		{"POST /api/v1/comments/{id}/reply", "/api/v1/comments/" + f.comment + "/reply", func(attempt int) { rig.deliverComment(f.comment, checkWriter, attempt) }},
		{"POST /api/v1/messages/{id}/reply", "/api/v1/messages/" + f.message + "/reply", func(attempt int) { rig.deliverMessage(f.message, checkWriter, attempt) }},
		{"POST /api/v2/comments/{id}/replies", "/api/v2/comments/" + f.commentV2 + "/replies", func(attempt int) { rig.deliverComment(f.commentV2, checkWriter, attempt) }},
		{"POST /api/v2/messages/{id}/replies", "/api/v2/messages/" + f.messageV2 + "/replies", func(attempt int) { rig.deliverMessage(f.messageV2, checkWriter, attempt) }},
	}
}

// TestTheWritingCheckRecordsNoRowForAReplyThatWritesNothing: a reply mount answers 2xx for a call
// that writes nothing - a reply to an attempt already answered, which is its replay, an error
// report on such an attempt, and an error report repeated on an attempt already failed - and such a
// call records no row, while the reply and the report it repeats record one each.
func TestTheWritingCheckRecordsNoRowForAReplyThatWritesNothing(t *testing.T) {
	t.Parallel()
	rig := newWritingCheckRig(t)
	for _, target := range rig.replyTargets() {
		target.deliver(2)
		for _, call := range []struct {
			what   string
			body   map[string]any
			status int
			rows   int
		}{
			{"a reply to attempt 1", map[string]any{"body": badProse, "attempt": 1}, http.StatusCreated, 1},
			{"the reply's replay", map[string]any{"body": badProse, "attempt": 1}, http.StatusOK, 0},
			{"an error report on the answered attempt 1", map[string]any{"error": badProse, "attempt": 1}, http.StatusOK, 0},
			{"an error report on attempt 2", map[string]any{"error": badProse, "attempt": 2}, http.StatusOK, 1},
			{"the error report repeated", map[string]any{"error": badProse, "attempt": 2}, http.StatusOK, 0},
		} {
			rig.clearEvents()
			if response := rig.asSession(http.MethodPost, target.target, call.body); response.Code != call.status {
				t.Fatalf("%s on %s: %d %s, want %d", call.what, target.route, response.Code, response.Body.String(), call.status)
			}
			rig.wantRows(call.what+" on "+target.route, call.rows)
		}
	}
}

// TestTheWritingCheckRecordsNoRowForADocumentCallThatWritesNothing: a call a route answers 2xx
// having written none of the words the check read records no row, while the write beside it that
// does write them records one: an edit batch that leaves the document as it was, on each edit
// route; an approval request that keeps the open request's summary, and one on a document already
// approved at its version; a comment body PUT of the body the comment holds; a result's
// retraction of a result already retracted by the same words; and an ask's state PUT that repeats
// the answer, the resolution or the decline the ask holds.
func TestTheWritingCheckRecordsNoRowForADocumentCallThatWritesNothing(t *testing.T) {
	t.Parallel()
	rig := newWritingCheckRig(t)
	f := rig.fixture
	// write sends request and holds the call to its status and to the rows it recorded.
	write := func(what string, request writingCheckRequest, status, rows int) {
		t.Helper()
		rig.clearEvents()
		if response := rig.send(request); response.Code != status {
			t.Fatalf("%s: %d %s, want %d", what, response.Code, response.Body.String(), status)
		}
		rig.wantRows(what, rows)
	}
	session := func(method, target string, body map[string]any) writingCheckRequest {
		return rig.sessionWrite(checkWriter, method, target, body)
	}
	replace := func(find, with string) map[string]any {
		return map[string]any{"ops": []map[string]any{{"op": "replace", "find": find, "with": with}}}
	}
	for _, target := range []string{
		"/api/v1/artifacts/" + f.editOneID + "/edits",
		"/api/v1/issues/" + f.issue + "/artifacts/" + f.editTwoSlug + "/edits",
		"/api/v1/projects/WCK/artifacts/" + f.projectDocSlug + "/edits",
		"/api/v2/artifacts/" + f.editThreeID + "/edits",
	} {
		write("an edit that changes the document on "+target, session(http.MethodPost, target, replace("Seed paragraph here.", badProse)), http.StatusOK, 1)
		write("an edit that leaves it as it was on "+target, session(http.MethodPost, target, replace(badProse, badProse)), http.StatusOK, 0)
	}

	approvals := "/api/v1/artifacts/" + f.notesID + "/approval-requests"
	write("an approval request that opens one", session(http.MethodPost, approvals, map[string]any{"summary": badProse}), http.StatusCreated, 1)
	rig.clearEvents()
	if response := rig.asSession(http.MethodPost, approvals, map[string]any{"summary": badProse}); response.Code < 200 || response.Code >= 300 {
		t.Fatalf("an approval request that keeps the open one's summary: %d %s, want it taken", response.Code, response.Body.String())
	}
	rig.wantRows("an approval request that keeps the open one's summary", 0)
	// Simulate an older stored question whose summary still holds CRLF. The normalized retry
	// must leave both the question and the writing-check log untouched.
	var approvalID, question string
	if err := rig.database.Pool.QueryRow(t.Context(), `
		select a.id::text, a.question from asks a
		where a.kind = 'approval' and a.state = 'open' and `+docs.ApprovalDocumentsJSONPath+` ? $1
	`, f.notesID).Scan(&approvalID, &question); err != nil {
		t.Fatal(err)
	}
	question += "\r\nThe disk is full."
	if _, err := rig.database.Pool.Exec(t.Context(), `update asks set question = $2 where id = $1`, approvalID, question); err != nil {
		t.Fatal(err)
	}
	askEventCount := func() int {
		t.Helper()
		var count int
		if err := rig.database.Pool.QueryRow(t.Context(), `
			select count(*) from events where type like 'ask.%' and payload->>'id' = $1
		`, approvalID).Scan(&count); err != nil {
			t.Fatal(err)
		}
		return count
	}
	beforeRetry := askEventCount()
	write("a CRLF-equivalent approval renewal", session(http.MethodPost, approvals, map[string]any{"summary": badProse + "\nThe disk is full."}), http.StatusOK, 0)
	var afterQuestion string
	if err := rig.database.Pool.QueryRow(t.Context(), `select question from asks where id = $1`, approvalID).Scan(&afterQuestion); err != nil {
		t.Fatal(err)
	}
	if afterQuestion != question || askEventCount() != beforeRetry {
		t.Fatal("the CRLF-equivalent renewal changed the stored question or appended an event")
	}
	reviewDocument(t, rig.handler, f.notesID, "alice", "approved", "")
	write("an approval request on the document approved at its version", session(http.MethodPost, approvals, map[string]any{"summary": badProse}), http.StatusOK, 0)

	write("a comment body PUT of a new body", rig.commentBodyPut(f.commentBody, badProse), http.StatusOK, 1)
	write("a comment body PUT of the body the comment holds", rig.commentBodyPut(f.commentBody, badProse), http.StatusOK, 0)

	retract := session(http.MethodPut, "/api/v2/results/"+f.resultV2+"/state", map[string]any{"state": "retracted", "reason": badProse})
	write("a result's retraction", retract, http.StatusOK, 1)
	write("the same retraction of the result retracted already", retract, http.StatusOK, 0)

	// alice's token acting for checkWriter answers and declines, as both need a person's
	// credential, and checkWriter resolves, so each repeat is by the writer the ask records.
	state := "/api/v2/asks/%s/state"
	answer := rig.tokenWrite(checkWriter, http.MethodPut, fmt.Sprintf(state, f.askStateV2),
		map[string]any{"state": "answered", "text": badProse, "expected_edited_at": nil})
	write("an ask's answer", answer, http.StatusOK, 1)
	write("the same answer of the ask answered already", answer, http.StatusOK, 0)
	resolve := session(http.MethodPut, fmt.Sprintf(state, f.askResolve), map[string]any{"state": "resolved", "reason": badProse})
	write("an ask's resolution", resolve, http.StatusOK, 1)
	write("the same resolution of the ask resolved already", resolve, http.StatusOK, 0)
	decline := rig.tokenWrite(checkWriter, http.MethodPut, fmt.Sprintf(state, f.askDecline), map[string]any{"state": "declined", "reason": badProse})
	write("an ask's decline", decline, http.StatusOK, 1)
	write("the same decline of the ask declined already", decline, http.StatusOK, 0)
}

// TestTheWritingCheckRecordsAGeneratedReplyExemptGenerated: a reply a plugin marks with the
// generated-text header, on either /api/v1 delivery reply mount, is not read and is recorded
// exempt_generated with its reader, and the same text with no header, on an attempt of its own,
// is read. On the two /api/v2 reply mounts the header changes nothing: a reply with it records
// what the same reply records without it, each on a valid attempt of its own, under the v2
// mount's own route. An ordinary comment, a document write and a message edit that carry the
// header record the agent's own outcome.
func TestTheWritingCheckRecordsAGeneratedReplyExemptGenerated(t *testing.T) {
	t.Parallel()
	rig := newWritingCheckRig(t)
	rules := writingRules()
	// reply posts badProse on attempt, which no reply has answered yet, and answers its one row.
	reply := func(target replyTarget, attempt int, headers ...string) writingCheckEventRow {
		t.Helper()
		rig.clearEvents()
		what := fmt.Sprintf("a reply to attempt %d on %s", attempt, target.route)
		if response := rig.asSession(http.MethodPost, target.target, map[string]any{"body": badProse, "attempt": attempt}, headers...); response.Code != http.StatusCreated {
			t.Fatalf("%s: %d %s, want 201", what, response.Code, response.Body.String())
		}
		return rig.lastEvent(what)
	}
	for _, target := range rig.replyTargets() {
		_, route, _ := strings.Cut(target.route, " ")
		target.deliver(2)
		marked := reply(target, 1, contracts.GeneratedTextHeader, "1")
		plain := reply(target, 2)
		if plain.Outcome != store.WritingCheckFindings || plain.Reader != "alice" || plain.Route != route {
			t.Errorf("an agent's reply on %s: event = %+v, want %s with reader alice", target.route, plain, store.WritingCheckFindings)
		}
		if rules[target.route].Generated {
			if marked.Outcome != store.WritingCheckExemptGenerated || marked.Reader != "alice" || len(marked.Rules) != 0 || marked.Route != route {
				t.Errorf("a generated reply on %s: event = %+v, want %s with reader alice and nothing read", target.route, marked, store.WritingCheckExemptGenerated)
			}
			continue
		}
		if strings.HasPrefix(route, "/api/v1/") {
			t.Errorf("%s is a v1 delivery reply mount that does not honour the generated-text header", target.route)
		}
		if marked.Outcome == store.WritingCheckExemptGenerated || marked.Outcome != plain.Outcome || marked.Reader != plain.Reader ||
			!slices.Equal(marked.Rules, plain.Rules) || marked.Route != route {
			t.Errorf("a reply with the header on %s: event = %+v, want what the reply without it records, %+v", target.route, marked, plain)
		}
	}
	generated := []string{contracts.GeneratedTextHeader, "1"}
	for _, control := range []struct {
		what    string
		request writingCheckRequest
		status  int
	}{
		{"an ordinary comment", rig.sessionWrite(checkWriter, http.MethodPost, "/api/v1/issues/"+rig.fixture.issue+"/comments", map[string]any{"body": badProse}), http.StatusCreated},
		{"a document write", rig.sessionWrite(checkWriter, http.MethodPost, "/api/v1/artifacts/"+rig.fixture.editOneID+"/edits",
			map[string]any{"ops": []map[string]any{{"op": "replace", "find": "Seed paragraph here.", "with": badProse}}}), http.StatusOK},
		{"a message edit", rig.sessionWrite(checkWriter, http.MethodPatch, "/api/v1/messages/"+rig.fixture.agentMessage, map[string]any{"body": badProse}), http.StatusOK},
	} {
		rig.clearEvents()
		if response := rig.send(control.request, generated...); response.Code != control.status {
			t.Fatalf("%s with the header: %d %s, want %d", control.what, response.Code, response.Body.String(), control.status)
		}
		if event := rig.lastEvent(control.what + " with the header"); event.Outcome != store.WritingCheckFindings {
			t.Errorf("%s with the header: event = %+v, want %s, as with no header", control.what, event, store.WritingCheckFindings)
		}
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

// TestTheWritingCheckRecordsAPersonTypedWriteExemptPersonTyped: a write the person-typed header
// marks - an agent comment, an ask's create, edit and answer, a message edit, a document upload and
// edit, and a review - is not read and is recorded exempt_person_typed with its reader, and the
// events it appends carry person_typed: true. With the generated-text header beside it, on a
// delivery reply that honours that header, person-typed wins. The same write with no header is
// read as the agent's, and none of its events carries the mark.
func TestTheWritingCheckRecordsAPersonTypedWriteExemptPersonTyped(t *testing.T) {
	t.Parallel()
	rig := newWritingCheckRig(t)
	f := rig.fixture
	typed := []string{contracts.PersonTypedHeader, "1"}
	asks := "/api/v1/issues/" + f.issue + "/asks"
	edit := func(find, with string) map[string]any {
		return map[string]any{"ops": []map[string]any{{"op": "replace", "find": find, "with": with}}}
	}
	for _, write := range []struct {
		what string
		// marked and plain are the write with the header and the same write with none, each of
		// which the route takes.
		marked, plain writingCheckRequest
	}{
		{"an agent comment",
			rig.sessionWrite(checkWriter, http.MethodPost, "/api/v1/issues/"+f.issue+"/comments", map[string]any{"body": badProse}),
			rig.sessionWrite(checkWriter, http.MethodPost, "/api/v1/issues/"+f.issue+"/comments", map[string]any{"body": badProse})},
		{"an ask's create",
			rig.sessionWrite(checkWriter, http.MethodPost, asks, map[string]any{"question": badProse}),
			rig.sessionWrite(checkWriter, http.MethodPost, asks, map[string]any{"question": badProse})},
		{"an ask's edit",
			rig.sessionWrite(checkWriter, http.MethodPatch, "/api/v1/asks/"+f.askEdit, map[string]any{"question": badProse}),
			rig.sessionWrite(checkWriter, http.MethodPatch, "/api/v1/asks/"+f.askEditV2, map[string]any{"question": badProse})},
		{"an ask's answer",
			rig.tokenWrite(checkWriter, http.MethodPost, "/api/v1/asks/"+f.askAnswer+"/answer", map[string]any{"text": badProse, "expected_edited_at": nil}),
			rig.tokenWrite(checkWriter, http.MethodPost, "/api/v1/asks/"+f.askStateV2+"/answer", map[string]any{"text": badProse, "expected_edited_at": nil})},
		{"a message edit",
			rig.sessionWrite(checkWriter, http.MethodPatch, "/api/v1/messages/"+f.agentMessage, map[string]any{"body": badProse}),
			rig.sessionWrite(checkWriter, http.MethodPatch, "/api/v1/messages/"+f.agentMessage, map[string]any{"body": "We will spin up the queue."})},
		{"a document upload",
			rig.sessionWrite(checkWriter, http.MethodPost, "/api/v1/issues/"+f.issue+"/artifacts", map[string]any{"name": "typed", "content": badProse}),
			rig.sessionWrite(checkWriter, http.MethodPost, "/api/v1/issues/"+f.issue+"/artifacts", map[string]any{"name": "untyped", "content": badProse})},
		{"a document edit",
			rig.sessionWrite(checkWriter, http.MethodPost, "/api/v1/artifacts/"+f.editOneID+"/edits", edit("Seed paragraph here.", badProse)),
			rig.sessionWrite(checkWriter, http.MethodPost, "/api/v1/artifacts/"+f.editThreeID+"/edits", edit("Seed paragraph here.", badProse))},
		{"a review",
			rig.tokenWrite(checkWriter, http.MethodPost, "/api/v1/artifacts/"+f.notesID+"/reviews", map[string]any{"reason": badProse, "state": "changes_requested"}),
			rig.tokenWrite(checkWriter, http.MethodPost, "/api/v1/artifacts/"+f.notesV2ID+"/reviews", map[string]any{"reason": badProse, "state": "changes_requested"})},
	} {
		rig.clearEvents()
		before := rig.lastEventID()
		if response := rig.send(write.marked, typed...); response.Code < 200 || response.Code >= 300 {
			t.Fatalf("%s with the header: %d %s, want it taken", write.what, response.Code, response.Body.String())
		}
		if event := rig.lastEvent(write.what + " with the header"); event.Outcome != store.WritingCheckExemptPersonTyped ||
			event.Reader != "alice" || len(event.Rules) != 0 {
			t.Errorf("%s with the header: event = %+v, want %s with reader alice and nothing read", write.what, event, store.WritingCheckExemptPersonTyped)
		}
		if appended, marked := rig.eventsSince(before); appended == 0 || marked == 0 {
			t.Errorf("%s with the header appended %d events, %d of them marked person_typed, want the write's text event marked", write.what, appended, marked)
		}
		rig.clearEvents()
		before = rig.lastEventID()
		if response := rig.send(write.plain); response.Code < 200 || response.Code >= 300 {
			t.Fatalf("%s with no header: %d %s, want it taken", write.what, response.Code, response.Body.String())
		}
		if event := rig.lastEvent(write.what + " with no header"); event.Outcome != store.WritingCheckFindings {
			t.Errorf("%s with no header: event = %+v, want %s", write.what, event, store.WritingCheckFindings)
		}
		if _, marked := rig.eventsSince(before); marked != 0 {
			t.Errorf("%s with no header appended %d events marked person_typed, want none", write.what, marked)
		}
	}
	// Both headers, on a delivery reply that honours the generated-text one: the person typed it.
	rig.clearEvents()
	both := []string{contracts.PersonTypedHeader, "1", contracts.GeneratedTextHeader, "1"}
	if response := rig.asSession(http.MethodPost, "/api/v1/comments/"+f.comment+"/reply", map[string]any{"body": badProse, "attempt": 1}, both...); response.Code != http.StatusCreated {
		t.Fatalf("a reply with both headers: %d %s, want 201", response.Code, response.Body.String())
	}
	if event := rig.lastEvent("a reply with both headers"); event.Outcome != store.WritingCheckExemptPersonTyped {
		t.Errorf("a reply with both headers: event = %+v, want %s", event, store.WritingCheckExemptPersonTyped)
	}
}

// TestTheWritingCheckActorCases is the actor rule through the server: who is read and who is
// exempt, with the personal token recorded on a daemon-named write made with it.
func TestTheWritingCheckActorCases(t *testing.T) {
	t.Parallel()
	rig := newWritingCheckRig(t)
	comments := "/api/v1/issues/" + rig.fixture.issue + "/comments"
	ask := func() string {
		id := rig.created("create an ask", rig.asSession(http.MethodPost, "/api/v1/issues/"+rig.fixture.issue+"/asks",
			map[string]any{"question": "Which port should the server use?"}))
		rig.clearEvents()
		return id
	}
	answer := map[string]any{"text": badProse, "expected_edited_at": nil}

	rig.clearEvents()
	if response := rig.asSession(http.MethodPost, comments, map[string]any{"body": badProse}); response.Code != http.StatusCreated {
		t.Errorf("a session: %d %s, want 201", response.Code, response.Body.String())
	}
	if event := rig.lastEvent("a session"); event.ActorKind != "session" || event.ActorID != checkWriter || event.Outcome != store.WritingCheckFindings {
		t.Errorf("a session's event = %+v", event)
	}

	rig.clearEvents()
	if response := rig.asTokenFor(checkWriter, http.MethodPost, "/api/v1/asks/"+ask()+"/answer", maps.Clone(answer)); response.Code != http.StatusOK {
		t.Errorf("a person's token acting for a session: %d %s, want 200", response.Code, response.Body.String())
	}
	if event := rig.lastEvent("token for a session"); event.ActorKind != "user" || event.ActSession != checkWriter ||
		event.TokenID != rig.token.ID || event.Outcome != store.WritingCheckFindings {
		t.Errorf("a person's token acting for a session: event = %+v", event)
	}

	askID := ask()
	if response := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/asks/"+askID+"/answer", maps.Clone(answer), "alice"); response.Code != http.StatusOK {
		t.Errorf("a person for themselves: %d %s, want 200", response.Code, response.Body.String())
	}
	if event := rig.lastEvent("a person"); event.Outcome != writingcheck.ExemptPerson || event.ActorID != "alice" || event.Reader != "alice" {
		t.Errorf("a person's event = %+v, want exempt_person with its reader recorded", event)
	}

	rig.clearEvents()
	if response := rig.asSessionNamed(daemonID, http.MethodPost, comments, map[string]any{"body": badProse}); response.Code != http.StatusCreated {
		t.Errorf("the daemon session: %d %s, want 201", response.Code, response.Body.String())
	}
	if event := rig.lastEvent("the daemon"); event.Outcome != writingcheck.ExemptDaemon || event.ActorID != daemonID || event.TokenID != "" || event.Reader != "alice" {
		t.Errorf("the daemon's event = %+v", event)
	}

	rig.clearEvents()
	named := map[string]any{"body": badProse, "actor": map[string]any{"kind": "session", "id": daemonID}}
	if response := agentRequest(t, rig.handler, http.MethodPost, comments, named, rig.token.Token); response.Code != http.StatusCreated {
		t.Errorf("a person's token naming the daemon in the body: %d %s, want 201", response.Code, response.Body.String())
	}
	if event := rig.lastEvent("token naming the daemon in the body"); event.Outcome != writingcheck.ExemptDaemon || event.TokenID != rig.token.ID {
		t.Errorf("a person's token naming the daemon in the body: event = %+v, want exempt_daemon with token %s", event, rig.token.ID)
	}

	askID = ask()
	if response := rig.asTokenFor(daemonID, http.MethodPost, "/api/v1/asks/"+askID+"/answer", maps.Clone(answer)); response.Code != http.StatusOK {
		t.Errorf("a person's token naming the daemon in ?session=: %d %s, want 200", response.Code, response.Body.String())
	}
	if event := rig.lastEvent("token naming the daemon in ?session="); event.Outcome != writingcheck.ExemptDaemon ||
		event.ActSession != daemonID || event.TokenID != rig.token.ID {
		t.Errorf("a person's token naming the daemon in ?session=: event = %+v", event)
	}
}

// TestTheWritingCheckReadsAMarkdownUploadAndNotAFile: an upload stored as a Markdown document is
// read as inline content is, and any other file is stored unread. A new version uploaded whole is
// read for the blocks it adds alone.
func TestTheWritingCheckReadsAMarkdownUploadAndNotAFile(t *testing.T) {
	t.Parallel()
	rig := newWritingCheckRig(t)
	target := "/api/v1/issues/" + rig.fixture.issue + "/artifacts"
	rig.clearEvents()
	if response := rig.multipartUpload(target, "plan.md", "text/markdown", badProse+"\n", "", checkWriter); response.Code != http.StatusCreated {
		t.Errorf("a text/markdown upload: %d %s, want 201", response.Code, response.Body.String())
	}
	if event := rig.lastEvent("markdown upload"); event.Outcome != store.WritingCheckFindings || !slices.Equal(event.Fields, []string{"content"}) {
		t.Errorf("markdown upload event = %+v", event)
	}
	rig.clearEvents()
	if response := rig.multipartUpload(target, "trace.txt", "text/plain", badProse+"\n", "", checkWriter); response.Code != http.StatusCreated {
		t.Errorf("a text/plain upload: %d %s, want 201", response.Code, response.Body.String())
	}
	if event := rig.lastEvent("plain upload"); event.Outcome != store.WritingCheckExemptUnreadUpload || !strings.Contains(event.Detail, "text/plain") {
		t.Errorf("plain upload event = %+v", event)
	}
	// Each new version names the token of the version it replaces (`precondition`), which every
	// replacement of a document must.
	whole := "Seed paragraph here.\n\n" + cleanProse + "\n"
	rig.clearEvents()
	if response := rig.asSession(http.MethodPost, target, map[string]any{"name": "notes", "content": whole,
		"precondition": uploadBaseNamed(t, rig.handler, target, "notes")}); response.Code != http.StatusCreated {
		t.Fatalf("a clean new version: %d %s", response.Code, response.Body.String())
	}
	if event := rig.lastEvent("a clean new version"); event.Outcome != store.WritingCheckClean {
		t.Errorf("a clean new version: event = %+v, want clean", event)
	}
	rig.clearEvents()
	if response := rig.asSession(http.MethodPost, target, map[string]any{"name": "notes", "content": whole + "\n" + badProse + "\n",
		"precondition": uploadBaseNamed(t, rig.handler, target, "notes")}); response.Code != http.StatusCreated {
		t.Errorf("a new version adding a bad block: %d %s, want 201", response.Code, response.Body.String())
	}
	if event := rig.lastEvent("a new version adding a bad block"); event.Outcome != store.WritingCheckFindings || !slices.Equal(event.Rules, []string{badRule}) {
		t.Errorf("a new version adding a bad block: event = %+v, want %s", event, store.WritingCheckFindings)
	}
}

// TestTheWritingCheckStateSaysItRefusesNothing reads GET /writing-check at both versions: the
// rules the check applies, the rules it leaves out, why it runs no detector, the bundle's model
// and `refuses`, present and false. The written-rules refusal's setting is on, as a deployment sets
// it, and the state still says the check refuses nothing.
func TestTheWritingCheckStateSaysItRefusesNothing(t *testing.T) {
	t.Parallel()
	handler, _, _ := newTestServer(t, testServerOptions{writingRules: WritingRulesConfig{Refusal: true}})
	want := writingCheckStateNow()
	for _, target := range []string{"/api/v1/writing-check", "/api/v2/writing-check"} {
		response := dispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s: %d %s", target, response.Code, response.Body.String())
		}
		var members map[string]json.RawMessage
		if err := json.Unmarshal(response.Body.Bytes(), &members); err != nil {
			t.Fatalf("GET %s: %v", target, err)
		}
		if refuses, present := members["refuses"]; !present || string(refuses) != "false" {
			t.Errorf("GET %s: refuses = %s (present %v), want false", target, refuses, present)
		}
		for _, member := range []string{"rules", "rules_left_out", "detector", "bundle_model_id"} {
			if _, present := members[member]; !present {
				t.Errorf("GET %s answers no %s", target, member)
			}
		}
		if got := decodeBody[writingCheckState](t, response); !reflect.DeepEqual(got, want) {
			t.Errorf("GET %s = %+v, want %+v", target, got, want)
		}
	}
	if len(want.Rules) == 0 || want.Refuses || want.Detector.Reason == "" {
		t.Errorf("the state = %+v, want the bundle's rules, a reason for no detector and refuses false", want)
	}
}
