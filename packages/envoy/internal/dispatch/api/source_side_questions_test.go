package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/modeltest"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// sourceQuestionRig uses the Rewrite/Define model and listener worlds, with a real broker-issued
// session credential. The writer remains a conversation party when bob loses RWD: its session is
// still askWriter, but its own viewer no longer sees the source project.
type sourceQuestionRig struct {
	*rewriteRig
	broker *brokerTokenRig
	caller *brokerCaller
	token  string
}

func newSourceQuestionRig(t *testing.T) *sourceQuestionRig {
	t.Helper()
	return newSourceQuestionRigWith(t, testServerOptions{})
}

func newSourceQuestionRigWith(t *testing.T, options testServerOptions) *sourceQuestionRig {
	t.Helper()
	stand := modeltest.New(t,
		modeltest.Rule{Contains: rewriteMarker, Reply: modeltest.Reply{Text: keptRewrite(t)}},
		modeltest.Rule{Contains: defineMarker, Reply: modeltest.Reply{Text: `{"definitions":[{"words":"store","meaning":"The table where a held text waits until it posts.","links":[]}]}`}},
	)
	listenerURL, listener := newRewriteListener(t, "btw", "steer")
	options.rewriteDefine = NewRewriteDefine(RewriteDefineConfig{Model: standInModel(stand.URL), Rules: reviewer.DefaultRules})
	options.envoyURL, options.envoyTimeout = listenerURL, 2*time.Second
	broker := newBrokerTokenRigOn(t, options)
	rig := &sourceQuestionRig{
		rewriteRig: &rewriteRig{t: t, handler: broker.handler, database: broker.database, served: broker.served, stand: stand, listener: listener},
		broker:     broker, caller: newBrokerCaller(t), token: "source-question-writer",
	}
	rig.issue = createInteractionIssue(t, rig.handler, "RWD", "Rewrite issue", "The store holds the held texts.\n").Key
	if _, err := rig.database.Pool.Exec(t.Context(), `
		insert into people (email) values ('bob') on conflict do nothing;
		insert into session_projects_filled default values on conflict do nothing;
		insert into session_owners (session_id, login) values ('s-writer', 'bob') on conflict do nothing;
	`); err != nil {
		t.Fatal(err)
	}
	// rig.ask uses the shared token, which proves no session. Record the writer's acted-in-project
	// fact separately so the conversation's session party is visible while RWD is private.
	placeSessions(t, rig.database, "RWD", askWriter)
	answer := liveNamedToken(rig.caller.jkt)
	answer.Session, answer.Person, answer.Projects = askWriter, "bob", []string{"RWD"}
	broker.broker.Says(rig.token, answer)
	if err := access.RecordTokenProjects(t.Context(), rig.database.Pool, askWriter, []string{"RWD"}, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	return rig
}

func (rig *sourceQuestionRig) writer(t *testing.T, method, path string, body any, key string) *httptest.ResponseRecorder {
	t.Helper()
	request := rig.caller.presenting(t, method, path, rig.token, body)
	if key != "" {
		request.Header.Set(contracts.IdempotencyKeyHeader, key)
	}
	return rig.broker.serve(request)
}

func (rig *sourceQuestionRig) private(t *testing.T, allowed bool) {
	t.Helper()
	makeRLSPrivate(t, rig.database, rig.broker.deps.Events, "RWD")
	if allowed {
		listOnProject(t, rig.database, "RWD", "person", "bob")
	}
}

func (rig *sourceQuestionRig) revoke(t *testing.T) {
	t.Helper()
	if _, err := rig.database.Pool.Exec(t.Context(), `delete from project_access where project_key = 'RWD' and principal_kind = 'person' and principal = 'bob'`); err != nil {
		t.Fatal(err)
	}
}

func (rig *sourceQuestionRig) requireSource(t *testing.T, id string) {
	t.Helper()
	var project, issue *string
	if err := rig.database.Pool.QueryRow(t.Context(), `select source_project, issue_key from messages where id = $1::uuid`, id).Scan(&project, &issue); err != nil {
		t.Fatal(err)
	}
	if project == nil || *project != "RWD" || issue != nil {
		t.Fatalf("message %s: source %v, issue %v; want RWD and no issue", id, project, issue)
	}
}

func (rig *sourceQuestionRig) requireTransport(t *testing.T, id, project string) {
	t.Helper()
	rig.listener.mu.Lock()
	defer rig.listener.mu.Unlock()
	for _, send := range rig.listener.sends {
		payload, _ := send["payload"].(string)
		var frame struct {
			Event struct {
				Payload model.Message `json:"payload"`
			} `json:"event"`
		}
		if err := json.Unmarshal([]byte(payload), &frame); err != nil {
			t.Fatal(err)
		}
		if frame.Event.Payload.ID == id {
			namesProject(t, "the side question "+id, send, project)
			if strings.Contains(payload, "source_project") || frame.Event.Payload.IssueKey != nil {
				t.Fatalf("the source leaked onto the public frame or became an issue card: %s", payload)
			}
			return
		}
	}
	t.Fatalf("the listener received no frame of %s", id)
}

func TestRewriteAndDefineSideQuestionsKeepTheirSourcesAdmissionAndTransport(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, transport  string
		private, allowed bool
	}{
		{name: "public", allowed: true},
		{name: "private allowed", private: true, allowed: true, transport: "RWD"},
		{name: "private refused", private: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newSourceQuestionRig(t)
			rewriteAsk := rig.ask(rewriteQuestion)
			defineAsk := rig.ask(rewriteQuestion + " The store holds it.")
			if row.private {
				rig.private(t, row.allowed)
			}
			before := countRows(t, rig.database, `select count(*) from messages`)
			rig.rewrite(rewriteAsk)
			if row.allowed {
				question := rig.sideQuestionOf(rewriteAsk)
				rig.requireSource(t, question)
				rig.requireTransport(t, question, row.transport)
				response := rig.writer(t, http.MethodPost, "/api/v1/messages/"+question+"/reply", map[string]any{
					"attempt": 1, "body": agentAnswer,
				}, "")
				if response.Code != http.StatusCreated {
					t.Fatalf("the writer's reply: %d %s", response.Code, response.Body.String())
				}
				rig.requireSource(t, decodeBody[replyRead](t, response).ID)
			}
			rig.waitRewrite(rewriteAsk, model.RewriteRewritten)
			if !row.allowed {
				if got := countRows(t, rig.database, `select count(*) from messages`); got != before || len(rig.listener.frames()) != 0 {
					t.Fatalf("refused Rewrite stored %d messages and sent %d frames", got-before, len(rig.listener.frames()))
				}
				if event := rig.rewriteEdit(rewriteAsk); event.Rewrite == nil || event.Rewrite.QuestionMessage != "" || event.Rewrite.AgentAnswer {
					t.Fatalf("refused Rewrite claims a side question or answer: %+v", event.Rewrite)
				}
			}
			messages := countRows(t, rig.database, `select count(*) from messages`)
			events := countRows(t, rig.database, `select count(*) from events`)
			defined := rig.define("alice", map[string]any{"ask_id": defineAsk, "words": []string{"store"}})
			if row.allowed {
				if defined.Agent.State != definitionAgentWaiting || len(rig.definitionFrames(defined.ID)) != 1 {
					t.Fatalf("allowed Define: %+v, frames %+v", defined.Agent, rig.definitionFrames(defined.ID))
				}
				rig.requireTransport(t, defined.ID, row.transport)
			} else if defined.Agent.State != definitionAgentNone || len(rig.definitionFrames(defined.ID)) != 0 {
				t.Fatalf("refused Define: %+v, frames %+v", defined.Agent, rig.definitionFrames(defined.ID))
			}
			if got := countRows(t, rig.database, `select count(*) from messages`); got != messages {
				t.Fatalf("Define stored %d messages", got-messages)
			}
			if got := countRows(t, rig.database, `select count(*) from events`); got != events {
				t.Fatalf("Define appended %d events", got-events)
			}
		})
	}
}

func TestSourceConversationReadsAndRepliesFollowCurrentSightWithoutChangingDirectMessages(t *testing.T) {
	t.Parallel()
	rig := newSourceQuestionRig(t)
	id := rig.ask(rewriteQuestion)
	rig.private(t, true)
	rig.rewrite(id)
	question := rig.sideQuestionOf(id)
	replied := rig.writer(t, http.MethodPost, "/api/v1/messages/"+question+"/reply", map[string]any{"attempt": 1, "body": agentAnswer}, "")
	if replied.Code != http.StatusCreated {
		t.Fatalf("the writer's reply: %d %s", replied.Code, replied.Body.String())
	}
	reply := decodeBody[replyRead](t, replied)
	rig.requireSource(t, reply.ID)
	rig.waitRewrite(id, model.RewriteRewritten)
	// A person's reply takes its source from the thread, not from a client field or a fake issue.
	human := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/agents/"+askWriter+"/messages", map[string]any{
		"body": "Continue with the held text.", "in_reply_to": reply.ID, "delivery": "btw",
	}, "alice")
	if human.Code != http.StatusCreated {
		t.Fatalf("a human reply: %d %s", human.Code, human.Body.String())
	}
	humanID := decodeBody[model.Message](t, human).ID
	rig.requireSource(t, humanID)
	ordinary := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/agents/"+askWriter+"/messages", map[string]any{
		"body": "An ordinary direct message.", "delivery": "btw",
	}, "alice")
	if ordinary.Code != http.StatusCreated {
		t.Fatalf("ordinary direct message: %d %s", ordinary.Code, ordinary.Body.String())
	}
	directID := decodeBody[model.Message](t, ordinary).ID
	cut := cutAtNow(t, rig.database)
	read := func(id, suffix string) *httptest.ResponseRecorder {
		return rig.writer(t, http.MethodGet, "/api/v1/messages/"+id+"?session="+askWriter+suffix, nil, "")
	}
	if visible := read(question, ""); visible.Code != http.StatusOK || !strings.Contains(visible.Body.String(), agentAnswer) {
		t.Fatalf("allowed conversation: %d %s", visible.Code, visible.Body.String())
	}
	// Person scope permits the list routes; the credential must also list the private source.
	reader := personScopedTokenAnswer(rig.caller.jkt)
	reader.Session, reader.Person, reader.Projects = askWriter, "bob", []string{"RWD"}
	rig.broker.broker.Says("source-conversation-reader", reader)
	list := func(path string) *httptest.ResponseRecorder {
		return rig.broker.serve(rig.caller.presenting(t, http.MethodGet, path, "source-conversation-reader", nil))
	}
	lists := []string{
		"/api/v1/agents/" + askWriter + "/messages",
		"/api/v2/agents/" + askWriter + "/messages",
	}
	for _, path := range lists {
		control := list(path)
		if control.Code != http.StatusOK || !strings.Contains(control.Body.String(), question) || !strings.Contains(control.Body.String(), directID) {
			t.Fatalf("the visible source/ordinary-DM list control at %s: %d %s", path, control.Code, control.Body.String())
		}
	}
	// The same reader reads each message's own graph node (refs.Node) through the registered
	// message-node routes; its person scope reads a direct conversation with no ?session=.
	nodeReads := func(id string) []string {
		return []string{"/api/v1/messages/" + id + "/blocks", "/api/v2/messages/" + id + "?include=blocks"}
	}
	for _, message := range []string{question, reply.ID, humanID, directID} {
		for _, path := range nodeReads(message) {
			if visible := list(path); visible.Code != http.StatusOK || !strings.Contains(visible.Body.String(), message) {
				t.Fatalf("the visible message-node control at %s: %d %s", path, visible.Code, visible.Body.String())
			}
		}
	}
	for _, path := range []string{
		"/api/v1/messages/" + question + "/blocks?session=" + askWriter,
		"/api/v2/messages/" + question + "?include=blocks&session=" + askWriter,
	} {
		control := rig.writer(t, http.MethodGet, path, nil, "")
		if control.Code != http.StatusOK || !strings.Contains(control.Body.String(), question) {
			t.Fatalf("the visible source block control at %s: %d %s", path, control.Code, control.Body.String())
		}
	}
	if feed := rig.writer(t, http.MethodGet, "/api/v1/events/log", nil, ""); feed.Code != http.StatusOK || !strings.Contains(feed.Body.String(), agentAnswer) {
		t.Fatalf("the allowed event log: %d %s", feed.Code, feed.Body.String())
	}
	if _, err := rig.database.Pool.Exec(t.Context(), `insert into people (email, member_kind) values ('lena', 'restricted') on conflict (email) do update set member_kind = 'restricted'`); err != nil {
		t.Fatal(err)
	}
	listOnProject(t, rig.database, "RWD", "person", "lena")
	if source := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/issues/"+rig.issue, nil, "lena"); source.Code != http.StatusOK {
		t.Fatalf("the non-party's source-project control: %d %s", source.Code, source.Body.String())
	}
	if conversation := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/messages/"+question, nil, "lena"); conversation.Code != http.StatusNotFound {
		t.Fatalf("source membership widened the conversation's parties: %d %s", conversation.Code, conversation.Body.String())
	}
	rig.revoke(t)
	for _, message := range []string{question, reply.ID, humanID} {
		for _, suffix := range []string{"", "&as_of=" + cut} {
			missingID := missingUUID()
			hidden := read(message, suffix)
			missing := read(missingID, suffix)
			if hidden.Code != http.StatusNotFound {
				t.Fatalf("source-hidden conversation: %d %s", hidden.Code, hidden.Body.String())
			}
			answeredAsMissing(t, "source-hidden conversation", hidden, missing, message, missingID)
		}
		for _, path := range []string{
			"/api/v1/messages/" + message + "/blocks?session=" + askWriter,
			"/api/v2/messages/" + message + "?include=blocks&session=" + askWriter,
		} {
			blocks := rig.writer(t, http.MethodGet, path, nil, "")
			if blocks.Code != http.StatusNotFound || strings.Contains(blocks.Body.String(), agentAnswer) {
				t.Fatalf("source-hidden blocks (%s): %d %s", path, blocks.Code, blocks.Body.String())
			}
		}
		ctx := store.WithViewer(t.Context(), model.Viewer{Session: askWriter, Person: "bob", Open: true, AnyPrivate: true})
		// Judge the actual stored parties under this viewer, with the keyed row read as owner.
		// Keeping this positive control separates the new source gate from the old party rule.
		var party, node bool
		if err := store.AsOwnerIn(ctx, rig.broker.deps.Store.Pool, func(q store.Queryer) error {
			return q.QueryRow(ctx, `
				select dispatch_party_visible(parties), dispatch_node_visible(kind, id, project_key, parties)
				from public.graph_nodes where kind = 'message' and id = $1`, message).Scan(&party, &node)
		}); err != nil {
			t.Fatal(err)
		}
		if !party || node {
			t.Fatalf("lost-source graph rule: party %t, node %t; want the party admitted and the node hidden", party, node)
		}
		if got, found, err := refs.Node(ctx, rig.broker.deps.Store.Pool, model.Actor{Kind: "session", ID: askWriter}, "message", message, false); err != nil || found {
			t.Fatalf("source-hidden reference node: %+v, found %t, error %v", got, found, err)
		}
		if edges, err := refs.Edges(ctx, rig.broker.deps.Store.Pool, model.Actor{Kind: "session", ID: askWriter}, refs.Query{Direction: "in", Kind: "message", ID: message}); err != nil || len(edges) != 0 {
			t.Fatalf("source-hidden reference edges: %+v, error %v", edges, err)
		}
	}
	if visible := read(directID, ""); visible.Code != http.StatusOK || !strings.Contains(visible.Body.String(), "An ordinary direct message.") {
		t.Fatalf("ordinary DM after losing RWD: %d %s", visible.Code, visible.Body.String())
	}
	for _, path := range lists {
		hidden := list(path)
		if hidden.Code != http.StatusOK || strings.Contains(hidden.Body.String(), question) || strings.Contains(hidden.Body.String(), reply.ID) || strings.Contains(hidden.Body.String(), humanID) || !strings.Contains(hidden.Body.String(), directID) {
			t.Fatalf("the source-hidden list and ordinary-DM control at %s: %d %s", path, hidden.Code, hidden.Body.String())
		}
	}
	for _, message := range []string{question, reply.ID, humanID} {
		missingID := missingUUID()
		for index, path := range nodeReads(message) {
			hidden := list(path)
			missing := list(nodeReads(missingID)[index])
			if hidden.Code != http.StatusNotFound || strings.Contains(hidden.Body.String(), agentAnswer) {
				t.Fatalf("source-hidden message node at %s: %d %s", path, hidden.Code, hidden.Body.String())
			}
			answeredAsMissing(t, "source-hidden message node at "+path, hidden, missing, message, missingID)
		}
	}
	for _, path := range nodeReads(directID) {
		if visible := list(path); visible.Code != http.StatusOK || !strings.Contains(visible.Body.String(), directID) {
			t.Fatalf("the ordinary-DM message-node control after losing RWD at %s: %d %s", path, visible.Code, visible.Body.String())
		}
	}
	for _, suffix := range []string{"", "?as_of=" + cut} {
		feed := rig.writer(t, http.MethodGet, "/api/v1/events/log"+suffix, nil, "")
		if feed.Code != http.StatusOK || strings.Contains(feed.Body.String(), agentAnswer) || !strings.Contains(feed.Body.String(), "An ordinary direct message.") {
			t.Fatalf("the source-hidden event log and ordinary-DM control: %d %s", feed.Code, feed.Body.String())
		}
	}
	if leaked := rig.writer(t, http.MethodPost, "/api/v1/messages/"+question+"/reply", map[string]any{"attempt": 1, "body": "A later answer."}, ""); leaked.Code != http.StatusNotFound {
		t.Fatalf("source-hidden reply: %d %s", leaked.Code, leaked.Body.String())
	}
}

func TestDefinitionReplyAndKeyedReplayRequireCurrentSourceSight(t *testing.T) {
	t.Parallel()
	rig := newSourceQuestionRig(t)
	ask := rig.ask(rewriteQuestion + " The store holds it.")
	rig.private(t, true)
	defined := rig.define("alice", map[string]any{"ask_id": ask, "words": []string{"store"}})
	bobs := rig.define("bob", map[string]any{"ask_id": ask, "words": []string{"store"}})
	if own := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/definitions/"+bobs.ID, nil, "bob"); own.Code != http.StatusOK {
		t.Fatalf("bob's allowed definition: %d %s", own.Code, own.Body.String())
	}
	if words := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v2/words?reader=bob", nil, "bob"); words.Code != http.StatusOK || !strings.Contains(words.Body.String(), "\"store\"") {
		t.Fatalf("bob's visible-source recorded words: %d %s", words.Code, words.Body.String())
	}
	body := map[string]any{"attempt": 1, "body": agentAnswer}
	path := "/api/v1/messages/" + defined.ID + "/reply"
	for _, repeat := range []bool{false, true} {
		response := rig.writer(t, http.MethodPost, path, body, "source-definition-answer")
		if response.Code != http.StatusAccepted || replayed(response) != repeat || decodeBody[definitionAnswerRead](t, response).Body != agentAnswer {
			t.Fatalf("allowed reply/replay: %d %s", response.Code, response.Body.String())
		}
	}
	rig.revoke(t)
	for _, key := range []string{"source-definition-answer", "source-definition-new-answer"} {
		hidden := rig.writer(t, http.MethodPost, path, body, key)
		if hidden.Code != http.StatusNotFound || strings.Contains(hidden.Body.String(), agentAnswer) {
			t.Fatalf("hidden-source reply/replay under %s: %d %s", key, hidden.Code, hidden.Body.String())
		}
	}
	read := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/definitions/"+defined.ID, nil, "alice")
	if read.Code != http.StatusOK || decodeBody[definitionRead](t, read).Agent.Answer != agentAnswer {
		t.Fatalf("the requesting person's definition changed: %d %s", read.Code, read.Body.String())
	}
	if other := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/definitions/"+defined.ID, nil, "bob"); other.Code != http.StatusNotFound {
		t.Fatalf("another person's definition read: %d %s", other.Code, other.Body.String())
	}
	if own := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/definitions/"+bobs.ID, nil, "bob"); own.Code != http.StatusNotFound {
		t.Fatalf("bob's own definition after source revocation: %d %s", own.Code, own.Body.String())
	}
	for _, path := range []string{"/api/v1/me/definitions", "/api/v2/words?reader=bob"} {
		page := dispatchRequest(t, rig.handler, http.MethodGet, path, nil, "bob")
		if page.Code != http.StatusOK || strings.Contains(page.Body.String(), bobs.ID) || strings.Contains(page.Body.String(), "\"store\"") {
			t.Fatalf("source-hidden definition/word list: %d %s", page.Code, page.Body.String())
		}
	}
}

func TestUnreadSourceAdmissionSendsAndStoresNoSideQuestion(t *testing.T) {
	t.Parallel()
	for _, define := range []bool{false, true} {
		t.Run(map[bool]string{false: "Rewrite", true: "Define"}[define], func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			failer := &sightReadFailer{}
			rig := newSourceQuestionRigWith(t, testServerOptions{store: database, system: storetest.TracedStore(t, database, failer)})
			question := rewriteQuestion
			if define {
				question += " The store holds it."
			}
			ask := rig.ask(question)
			// A failed sight read, not a stand-in send that merely echoes a project argument.
			before := countRows(t, rig.database, `select count(*) from messages`)
			failer.armed.Store(true)
			if define {
				defined := rig.define("alice", map[string]any{"ask_id": ask, "words": []string{"store"}})
				if defined.Agent.State != definitionAgentNone {
					t.Fatalf("unread Define claims a sent side question: %+v", defined.Agent)
				}
			} else {
				rig.rewrite(ask)
				testwait.Eventually(t, "the Rewrite to finish after its unread source admission", func() bool {
					return len(rig.rewriteRequests()) != 0
				})
				rig.waitRewrite(ask, model.RewriteRewritten)
			}
			if failer.failed.Load() != 1 || len(rig.listener.frames()) != 0 || countRows(t, rig.database, `select count(*) from messages`) != before {
				t.Fatalf("unread admission: %d failed sight reads, frames %+v, message count before %d after %d", failer.failed.Load(), rig.listener.frames(), before, countRows(t, rig.database, `select count(*) from messages`))
			}
		})
	}
}
