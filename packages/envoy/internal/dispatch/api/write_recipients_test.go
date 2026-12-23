package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/routing"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

const recipientPrefer = `return=representation; include="dispatch-recipients"`

type recipientFixture struct {
	handler                                                           http.Handler
	db                                                                *store.Store
	broker                                                            *events.Broker
	issue, document, projectDocument, ask, comment, direct, mentioned string
	mu                                                                sync.Mutex
	interests                                                         map[string][]string
	subjects                                                          []string
	unanswered                                                        bool
	rolesUnavailable                                                  bool
	beforeResolve                                                     func()
	// relay is the server's own delivery intent relay (api.Background.RelayIntent), which the
	// outbox comparePublication starts hands each intent of an event it publishes, as
	// cmd/dispatch wires it into outbox.Deps.Intents. An outbox with none answers each intent
	// "delivery intent relay is not configured" and backs its event off, and the events written
	// after that event wait behind it (dispatch://INFRA-7343).
	relay model.RelayFunc
}

func newRecipientFixture(t *testing.T) *recipientFixture {
	t.Helper()
	return newRecipientFixtureWith(t, false)
}

// newRecipientFixtureWith is newRecipientFixture on a server whose test hooks are on where
// testHooks is set, for a test that arms the write conflict hook (/api/v1/writes/_test/conflicts).
func newRecipientFixtureWith(t *testing.T, testHooks bool) *recipientFixture {
	t.Helper()
	f := &recipientFixture{db: storetest.Open(t), broker: events.NewBroker(), interests: map[string][]string{}}
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/v1/interests/":
			f.mu.Lock()
			defer f.mu.Unlock()
			if f.unanswered {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			subject := r.URL.Query().Get("subject")
			f.subjects = append(f.subjects, subject)
			rows := []map[string]any{}
			for session, topics := range f.interests {
				if slices.ContainsFunc(topics, func(topic string) bool { return routing.Match(topic, subject) }) {
					rows = append(rows, map[string]any{"session_id": session, "topics": topics, "updated_at": time.Now().UnixMilli()})
				}
			}
			_ = json.NewEncoder(w).Encode(rows)
		case strings.HasPrefix(r.URL.Path, "/v1/registry/"):
			_ = json.NewEncoder(w).Encode(map[string]any{"session_id": "recipient", "title": "Receiver", "state": "live", "last_seen": time.Now().UnixMilli(), "capabilities": []string{"btw", "aside", "steer"}})
		case r.URL.Path == "/v1/sessions":
			_ = json.NewEncoder(w).Encode([]map[string]any{{"session_id": "recipient", "title": "Receiver", "state": "live", "last_seen": time.Now().UnixMilli(), "capabilities": []string{"btw", "aside", "steer"}}})
		case strings.HasPrefix(r.URL.Path, "/v1/roles/"):
			f.mu.Lock()
			unavailable := f.rolesUnavailable
			f.mu.Unlock()
			if unavailable {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			_, _ = w.Write([]byte(`{"holder":"recipient","holder_state":"live","state":"live","capabilities":["btw","aside","steer"]}`))
		case r.Method == http.MethodPost:
			_, _ = w.Write([]byte(`{"envelope_id":"recipient-envelope","state":"sent"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	testcleanup.Add(t, listener.Close)
	people := peoplestore.NewPgPeopleStore(f.db.Pool, auth.SingleSigningKey("recipient-tests"), nil)
	for _, login := range []string{"alice", "bob"} {
		if err := people.Record(t.Context(), login); err != nil {
			t.Fatal(err)
		}
	}
	documents := docs.New(docs.Deps{Store: f.db, Events: f.broker, Origins: text.NewOrigins("https://dispatch.example"), Settle: 20 * time.Millisecond})
	testcleanup.Add(t, func() {
		if err := docstest.Shutdown(t, testwait.Context(t), documents); err != nil {
			t.Error(err)
		}
	})
	tokens, err := auth.ParseSharedAgentTokens("agent-token")
	if err != nil {
		t.Fatal(err)
	}
	listenerToken := filepath.Join(t.TempDir(), "listener-token")
	if err := os.WriteFile(listenerToken, []byte("synthetic-listener-identity"), 0600); err != nil {
		t.Fatal(err)
	}
	deps, err := api.NewDeps(api.DepsInput{
		Store: f.db, Docs: documents, Events: f.broker, Identity: identity.HeaderIdentity{People: people},
		AgentTokens: tokens, ServerURL: "https://dispatch.example", EnvoyURL: listener.URL,
		EnvoyAccountTokenFile:  listenerToken,
		ListenerTakeoverWindow: time.Millisecond,
		TestHooksEnabled:       testHooks,
		ResolveWriteDestinations: func(ctx context.Context, ids []int64) ([]model.WriteEventDestinations, error) {
			f.mu.Lock()
			before := f.beforeResolve
			f.beforeResolve = nil
			f.mu.Unlock()
			if before != nil {
				before()
			}
			return outbox.SelectWriteDestinations(ctx, outbox.Deps{Store: f.db}, ids)
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	background := api.Register(mux, t.Context(), deps)
	testcleanup.Add(t, background.Wait)
	f.handler = mux
	f.relay = background.RelayIntent
	f.write(t, "/api/v1/projects", map[string]any{"key": "RECIP", "name": "Recipients", "default_assignee": "alice"}, false)
	issue := f.write(t, "/api/v1/issues", map[string]any{"project": "RECIP", "title": "Delivery audience", "spec": "# Example\n\nbefore\n"}, false)
	f.issue, _ = issue["key"].(string)
	f.document, _ = issue["primary_artifact_id"].(string)
	if f.issue == "" || f.document == "" {
		t.Fatalf("issue fixture: %#v", issue)
	}
	if _, err := f.db.Pool.Exec(t.Context(), `update issues set route = 'session:recipient' where key = $1`, f.issue); err != nil {
		t.Fatal(err)
	}
	projectDoc := f.write(t, "/api/v1/projects/RECIP/artifacts", map[string]any{"name": "guide.md", "content": "# Guide\n\nbefore\n"}, false)
	f.projectDocument = projectDoc["artifact"].(map[string]any)["id"].(string)
	f.ask = f.write(t, "/api/v1/issues/"+f.issue+"/asks", map[string]any{"question": "Which delivery should change?"}, false)["id"].(string)
	f.comment = f.write(t, "/api/v1/issues/"+f.issue+"/comments", map[string]any{"body": "Review this delivery."}, false)["id"].(string)
	f.direct = f.write(t, "/api/v1/agents/recipient/messages", map[string]any{"body": "Explain this delivery.", "delivery": "btw"}, false)["id"].(string)
	f.mentioned = f.write(t, "/api/v1/issues/"+f.issue+"/comments", map[string]any{"body": "Explain this mention.", "mentions": []any{map[string]any{"target": "session:recipient"}}}, false)["id"].(string)
	return f
}

func (f *recipientFixture) request(t *testing.T, method, path string, body any, agent bool, key string, prefer bool, logins ...string) *httptest.ResponseRecorder {
	t.Helper()
	var raw bytes.Buffer
	contentType := "application/json"
	if body == "multipart" {
		writer := multipart.NewWriter(&raw)
		_ = writer.WriteField("name", "attachment.bin")
		part, err := writer.CreateFormFile("file", "attachment.bin")
		if err != nil {
			t.Fatal(err)
		}
		_, _ = part.Write([]byte{1, 2, 3})
		if err := writer.Close(); err != nil {
			t.Fatal(err)
		}
		contentType = writer.FormDataContentType()
	} else if body != nil {
		if err := json.NewEncoder(&raw).Encode(body); err != nil {
			t.Fatal(err)
		}
	}
	r := httptest.NewRequest(method, path, &raw)
	r.Header.Set("Content-Type", contentType)
	if agent {
		r.Header.Set("Authorization", "Bearer agent-token")
	} else {
		login := "alice"
		if len(logins) > 0 {
			login = logins[0]
		}
		r.Header.Set("X-Dispatch-User", login)
	}
	if key != "" {
		r.Header.Set("Idempotency-Key", key)
	}
	if prefer {
		r.Header.Set("Prefer", recipientPrefer)
	}
	response := httptest.NewRecorder()
	f.handler.ServeHTTP(response, r)
	return response
}

func (f *recipientFixture) write(t *testing.T, path string, body any, agent bool) map[string]any {
	t.Helper()
	response := f.request(t, http.MethodPost, path, body, agent, uuid.NewString(), false)
	if response.Code < 200 || response.Code >= 300 {
		t.Fatalf("POST %s: %d %s", path, response.Code, response.Body.String())
	}
	var answer map[string]any
	if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil {
		t.Fatal(err)
	}
	return answer
}

func audienceOf(t *testing.T, response *httptest.ResponseRecorder) model.WriteRecipients {
	t.Helper()
	if response.Code < 200 || response.Code >= 300 {
		t.Fatalf("write: %d %s", response.Code, response.Body.String())
	}
	var answer struct {
		Recipients *model.WriteRecipients `json:"write_recipients"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil {
		t.Fatal(err)
	}
	if answer.Recipients == nil {
		t.Fatalf("write carries no recipients: %s", response.Body.String())
	}
	return *answer.Recipients
}

func TestAcceptedDirectRepliesReachTheirAuthorsInbox(t *testing.T) {
	t.Parallel()
	f := newRecipientFixture(t)
	root := f.write(t, "/api/v1/agents/recipient/messages", map[string]any{
		"body": "What happened?", "delivery": "steer",
	}, false)["id"].(string)
	actor := model.Actor{Kind: "session", ID: "recipient"}
	accepted := f.request(t, http.MethodPost, "/api/v1/messages/"+root+"/deliveries/1/accept",
		map[string]any{"actor": actor}, true, "", false)
	if accepted.Code != http.StatusOK {
		t.Fatalf("accept direct message: %d %s", accepted.Code, accepted.Body.String())
	}
	var attempt struct {
		AcceptedAs string `json:"accepted_as"`
	}
	if err := json.Unmarshal(accepted.Body.Bytes(), &attempt); err != nil || attempt.AcceptedAs != "user_turn" {
		t.Fatalf("accept response = %s, error = %v; want accepted_as user_turn", accepted.Body.String(), err)
	}
	for _, body := range []string{"I am looking.", "Here is the answer."} {
		response := f.request(t, http.MethodPost, "/api/v1/messages/"+root+"/reply?follow_up=true",
			map[string]any{"actor": actor, "attempt": 1, "body": body}, true, "", false)
		if response.Code != http.StatusCreated {
			t.Fatalf("reply: %d %s", response.Code, response.Body.String())
		}
		var reply model.Message
		if err := json.Unmarshal(response.Body.Bytes(), &reply); err != nil {
			t.Fatal(err)
		}
		audience := audienceOf(t, response)
		if !audience.Known || !slices.ContainsFunc(audience.Items, func(item model.WriteRecipient) bool {
			return item.Kind == "person" && item.ID == "alice" && item.State == "inbox"
		}) {
			t.Errorf("reply %s audience = %#v, want alice in the Inbox", reply.ID, audience)
		}
		assertRecipientInboxRow(t, f, "alice", root, reply.ID, "agent")
	}
	assertRecipientInboxAbsent(t, f, "bob", root)
}

func TestAcceptedCommandReceiptsDoNotReachTheInbox(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, body string
		accepted   bool
		wantInbox  bool
	}{
		{"slash command", "/model example", true, false},
		{"bang command", "!echo ok", true, false},
		{"unaccepted command", "/model example", false, true},
		{"ordinary message", "What happened?", true, true},
		{"leading space", " /model example", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newRecipientFixture(t)
			root := f.write(t, "/api/v1/agents/recipient/messages", map[string]any{
				"body": tc.body, "delivery": "steer",
			}, false)["id"].(string)
			actor := model.Actor{Kind: "session", ID: "recipient"}
			if tc.accepted {
				accepted := f.request(t, http.MethodPost, "/api/v1/messages/"+root+"/deliveries/1/accept",
					map[string]any{"actor": actor}, true, "", false)
				if accepted.Code != http.StatusOK {
					t.Fatalf("accept: %d %s", accepted.Code, accepted.Body.String())
				}
			}
			input := map[string]any{"actor": actor, "attempt": 1, "body": "Done."}
			if tc.accepted && (strings.HasPrefix(tc.body, "/") || strings.HasPrefix(tc.body, "!")) {
				input["command_outcome"] = "ran"
			}
			response := f.request(t, http.MethodPost, "/api/v1/messages/"+root+"/reply", input, true, "", false)
			if response.Code != http.StatusCreated {
				t.Fatalf("reply: %d %s", response.Code, response.Body.String())
			}
			audience := audienceOf(t, response)
			hasPerson := slices.ContainsFunc(audience.Items, func(item model.WriteRecipient) bool {
				return item.Kind == "person" && item.ID == "alice" && item.State == "inbox"
			})
			if !audience.Known || hasPerson != tc.wantInbox {
				t.Errorf("audience = %#v, want alice in Inbox = %t", audience, tc.wantInbox)
			}
			for _, state := range []string{"unread", "inbox"} {
				pageResponse := f.request(t, http.MethodGet, "/api/v1/me/replies?kind=agent&state="+state, nil, false, "", false)
				if pageResponse.Code != http.StatusOK {
					t.Fatalf("Inbox %s: %d %s", state, pageResponse.Code, pageResponse.Body.String())
				}
				var page displaymodel.MyRepliesResponse
				if err := json.Unmarshal(pageResponse.Body.Bytes(), &page); err != nil {
					t.Fatal(err)
				}
				hasRow := slices.ContainsFunc(page.Rows, func(row displaymodel.MyReplyRow) bool { return row.ThreadID == root })
				if hasRow != tc.wantInbox {
					t.Errorf("Inbox %s contains %s = %t, want %t", state, root, hasRow, tc.wantInbox)
				}
			}
		})
	}
}

func TestIssueMessageReplyStillReachesAuthorsInbox(t *testing.T) {
	t.Parallel()
	f := newRecipientFixture(t)
	path := "/api/v1/issues/" + f.issue + "/messages"
	root := f.write(t, path, map[string]any{"body": "What is the issue status?"}, false)["id"].(string)
	response := f.request(t, http.MethodPost, path, map[string]any{
		"body": "It is ready.", "in_reply_to": root, "actor": model.Actor{Kind: "session", ID: "recipient"},
	}, true, "", false)
	if response.Code != http.StatusCreated {
		t.Fatalf("issue reply: %d %s", response.Code, response.Body.String())
	}
	var reply model.Message
	if err := json.Unmarshal(response.Body.Bytes(), &reply); err != nil {
		t.Fatal(err)
	}
	audience := audienceOf(t, response)
	if !audience.Known || !slices.ContainsFunc(audience.Items, func(item model.WriteRecipient) bool {
		return item.Kind == "person" && item.ID == "alice" && item.State == "inbox"
	}) {
		t.Errorf("issue reply audience = %#v, want alice in the Inbox", audience)
	}
	assertRecipientInboxRow(t, f, "alice", root, reply.ID, "message")
	assertRecipientInboxAbsent(t, f, "bob", root)
}

func recipientInbox(t *testing.T, f *recipientFixture, login string) displaymodel.MyRepliesResponse {
	t.Helper()
	response := f.request(t, http.MethodGet, "/api/v1/me/replies?kind=reply,agent&state=inbox", nil, false, "", false, login)
	if response.Code != http.StatusOK {
		t.Fatalf("%s's Inbox: %d %s", login, response.Code, response.Body.String())
	}
	var page displaymodel.MyRepliesResponse
	if err := json.Unmarshal(response.Body.Bytes(), &page); err != nil {
		t.Fatal(err)
	}
	return page
}

func assertRecipientInboxRow(t *testing.T, f *recipientFixture, login, root, reply, kind string) {
	t.Helper()
	page := recipientInbox(t, f, login)
	if !slices.ContainsFunc(page.Rows, func(row displaymodel.MyReplyRow) bool {
		return row.ThreadID == root && row.Kind == kind && row.Reply.ID == reply && row.Unread
	}) {
		t.Errorf("%s's Inbox = %#v, want unread %s thread %s with reply %s", login, page.Rows, kind, root, reply)
	}
}

func assertRecipientInboxAbsent(t *testing.T, f *recipientFixture, login, root string) {
	t.Helper()
	page := recipientInbox(t, f, login)
	if slices.ContainsFunc(page.Rows, func(row displaymodel.MyReplyRow) bool { return row.ThreadID == root }) {
		t.Errorf("%s's Inbox exposes another person's thread %s", login, root)
	}
}

// Each row drives the real v1 or v2 handler and then lets the publisher process the events. Each
// row builds a fixture of its own, database, server and listener, so the rows run beside each other.
func TestWriteAnswersNameEventDestinations(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, path string
		body       func(*recipientFixture) any
		agent      bool
		eventless  bool
	}{
		{"createComment", "/api/v1/issues/{issue}/comments", func(f *recipientFixture) any { return map[string]any{"body": "New review."} }, false, false},
		{"threadReply", "/api/v1/issues/{issue}/comments", func(f *recipientFixture) any { return map[string]any{"body": "Thread reply.", "reply_to": f.comment} }, false, false},
		{"askReply", "/api/v1/issues/{issue}/comments", func(f *recipientFixture) any { return map[string]any{"body": "Ask reply.", "ask_id": f.ask} }, false, false},
		{"createArtifactComment", "/api/v1/artifacts/{project_document}/comments", func(f *recipientFixture) any { return map[string]any{"body": "Document review."} }, false, false},
		{"createMessage", "/api/v1/issues/{issue}/messages", func(f *recipientFixture) any { return map[string]any{"body": "Issue delivery."} }, false, false},
		{"createAsk", "/api/v1/issues/{issue}/asks", func(f *recipientFixture) any { return map[string]any{"question": "Which route is correct?"} }, false, false},
		{"createArtifactAsk", "/api/v1/artifacts/{project_document}/asks", func(f *recipientFixture) any { return map[string]any{"question": "Which document route is correct?"} }, false, false},
		{"uploadArtifact", "/api/v1/issues/{issue}/artifacts", func(f *recipientFixture) any { return map[string]any{"name": "other.md", "content": "# Other\n"} }, false, false},
		{"uploadProjectArtifact", "/api/v1/projects/RECIP/artifacts", func(f *recipientFixture) any { return map[string]any{"name": "other.md", "content": "# Other\n"} }, false, false},
		{"uploadAgentArtifact", "/api/v1/agents/recipient/artifacts", func(f *recipientFixture) any { return "multipart" }, false, true},
		{"editArtifact", "/api/v1/artifacts/{document}/edits", recipientEdit, false, false},
		{"createArtifactAskV2", "/api/v2/artifacts/{project_document}/asks", func(f *recipientFixture) any { return map[string]any{"question": "Which document route is correct?"} }, false, false},
		{"createArtifactCommentV2", "/api/v2/artifacts/{project_document}/comments", func(f *recipientFixture) any { return map[string]any{"body": "Document review."} }, false, false},
		{"editArtifactV2", "/api/v2/artifacts/{document}/edits", recipientEdit, false, false},
		{"uploadIssueArtifactV2", "/api/v2/issues/{issue}/artifacts", func(f *recipientFixture) any { return map[string]any{"name": "other.md", "content": "# Other\n"} }, false, false},
		{"uploadProjectArtifactV2", "/api/v2/projects/RECIP/artifacts", func(f *recipientFixture) any { return map[string]any{"name": "other.md", "content": "# Other\n"} }, false, false},
		{"uploadAgentArtifactV2", "/api/v2/agents/recipient/artifacts", func(f *recipientFixture) any { return "multipart" }, false, true},
		{"createIssueAskV2", "/api/v2/issues/{issue}/asks", func(f *recipientFixture) any { return map[string]any{"question": "Which route is correct?"} }, false, false},
		{"createIssueCommentV2", "/api/v2/issues/{issue}/comments", func(f *recipientFixture) any { return map[string]any{"body": "New review."} }, false, false},
		{"replyCommentV2", "/api/v2/comments/{mentioned}/replies", func(f *recipientFixture) any {
			return map[string]any{"body": "Mention answer.", "attempt": 1, "actor": model.Actor{Kind: "session", ID: "recipient"}}
		}, true, false},
		{"createIssueMessageV2", "/api/v2/issues/{issue}/messages", func(f *recipientFixture) any { return map[string]any{"body": "Issue delivery."} }, false, false},
		{"replyMessageV2", "/api/v2/messages/{direct}/replies", func(f *recipientFixture) any {
			return map[string]any{"body": "Direct answer.", "attempt": 1, "actor": model.Actor{Kind: "session", ID: "recipient"}}
		}, true, false},
		{"createAgentMessageV2", "/api/v2/agents/recipient/messages", func(f *recipientFixture) any { return map[string]any{"body": "Direct delivery.", "delivery": "btw"} }, false, false},
		{"createAgentMessage", "/api/v1/agents/recipient/messages", func(f *recipientFixture) any { return map[string]any{"body": "Direct delivery.", "delivery": "btw"} }, false, false},
		{"replyComment", "/api/v1/comments/{mentioned}/reply", func(f *recipientFixture) any {
			return map[string]any{"body": "Mention answer.", "attempt": 1, "actor": model.Actor{Kind: "session", ID: "recipient"}}
		}, true, false},
		{"replyMessage", "/api/v1/messages/{direct}/reply", func(f *recipientFixture) any {
			return map[string]any{"body": "Direct answer.", "attempt": 1, "actor": model.Actor{Kind: "session", ID: "recipient"}}
		}, true, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			f := newRecipientFixture(t)
			path := strings.NewReplacer("{issue}", f.issue, "{document}", f.document, "{project_document}", f.projectDocument, "{direct}", f.direct, "{mentioned}", f.mentioned).Replace(row.path)
			answer := audienceOf(t, f.request(t, http.MethodPost, path, row.body(f), row.agent, uuid.NewString(), false))
			if !answer.Known {
				t.Fatalf("audience unresolved: %#v", answer)
			}
			if row.eventless {
				if len(answer.EventIDs) != 0 || len(answer.Items) != 0 {
					t.Fatalf("agent upload owns no event: %#v", answer)
				}
				return
			}
			if len(answer.EventIDs) == 0 {
				t.Fatal("handler returned no stored event identity")
			}
			if row.agent && !slices.ContainsFunc(answer.Items, func(item model.WriteRecipient) bool { return item.Kind == "person" && item.ID == "alice" }) {
				t.Fatalf("reply omitted its receiving person: %#v", answer)
			}
			for _, item := range answer.Items {
				if strings.HasPrefix(item.ID, "notifications.") {
					t.Fatalf("topic is not a recipient: %#v", item)
				}
			}
			f.comparePublication(t, answer)
		})
	}
}

func recipientEdit(*recipientFixture) any {
	return map[string]any{"ops": []any{map[string]any{"op": "replace", "find": "before", "with": "after"}}}
}

type recipientPublisher struct {
	mu       sync.Mutex
	subjects map[string][]string
	actors   map[string]string
	changed  chan struct{}
}

func (p *recipientPublisher) WindowUntil(func() time.Time) bus.Sender { return p }
func (p *recipientPublisher) Connected() bool                         { return true }
func (p *recipientPublisher) ConnectionChanged() <-chan struct{}      { return p.changed }
func (p *recipientPublisher) Probe(time.Duration) error               { return nil }
func (p *recipientPublisher) record(subject string, item contracts.Envelope) <-chan error {
	p.mu.Lock()
	p.subjects[item.SourceEventID] = append(p.subjects[item.SourceEventID], subject)
	p.actors[item.SourceEventID] = item.SourceSession
	p.mu.Unlock()
	answer := make(chan error, 1)
	answer <- nil
	return answer
}
func (p *recipientPublisher) PublishAsync(item contracts.Envelope) <-chan error {
	return p.record(item.Topic, item)
}
func (p *recipientPublisher) PublishStoredAsync(subject string, item contracts.Envelope, _ string) <-chan error {
	return p.record(subject, item)
}
func (p *recipientPublisher) Request(subject string, item contracts.Envelope, _ bus.RequestOptions) <-chan error {
	return p.record(subject, item)
}

func (f *recipientFixture) comparePublication(t *testing.T, answer model.WriteRecipients, stable ...bool) {
	t.Helper()
	pool, err := f.db.Pool.Outbox()
	if err != nil {
		t.Fatal(err)
	}
	publisher := &recipientPublisher{subjects: map[string][]string{}, actors: map[string]string{}, changed: make(chan struct{})}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	box := outbox.New(outbox.Deps{Store: &store.Store{Pool: pool}, Broker: f.broker, Publisher: publisher, Listen: f.db.Pool.Listener, Intents: f.relay})
	go func() { defer close(done); box.Run(ctx) }()
	defer func() { cancel(); <-done }()
	testwait.Until(t, "write events published", func() (int, bool) {
		var pending int
		if err := f.db.Pool.QueryRow(t.Context(), `select count(*) from events where id = any($1::bigint[]) and published_at is null`, answer.EventIDs).Scan(&pending); err != nil {
			t.Fatal(err)
		}
		return pending, pending == 0
	})
	if len(stable) > 0 && !stable[0] {
		return
	}
	// The write sent nothing itself: the relay beside the publisher sends each delivery intent the
	// write committed after its commit and settles its attempt (dispatch://INFRA-7343), so the
	// attempts are read once no intent of the write's events is pending.
	testwait.Until(t, "the write's delivery intents settled", func() (int, bool) {
		var pending int
		if err := f.db.Pool.QueryRow(t.Context(), `select count(*) from delivery_intents where event_id = any($1::bigint[]) and state = 'pending'`, answer.EventIDs).Scan(&pending); err != nil {
			t.Fatal(err)
		}
		return pending, pending == 0
	})
	received := map[string]bool{}
	publisher.mu.Lock()
	f.mu.Lock()
	for _, id := range answer.EventIDs {
		key := fmt.Sprint(id)
		for _, subject := range publisher.subjects[key] {
			if session, own := strings.CutPrefix(subject, contracts.AgentTopicPrefix); own {
				received[session] = true
				continue
			}
			for session, topics := range f.interests {
				if session != publisher.actors[key] && slices.ContainsFunc(topics, func(topic string) bool {
					return slices.ContainsFunc(contracts.TopicForms(topic), func(form string) bool { return routing.Match(form, subject) })
				}) {
					received[session] = true
				}
			}
		}
	}
	f.mu.Unlock()
	publisher.mu.Unlock()
	rows, err := f.db.Pool.Query(t.Context(), `
		select session_id from (
			select d.session_id from comment_deliveries d join events e
			  on coalesce(e.payload->>'comment_id', e.payload->>'id') = d.comment_id::text
			where e.id = any($1::bigint[]) and e.type in ('comment.created', 'comment.delivery') and d.state in ('sent', 'queued')
			union
			select d.session_id from message_deliveries d join events e
			  on coalesce(e.payload->>'message_id', e.payload->>'id') = d.message_id::text
			where e.id = any($1::bigint[]) and e.type in ('message.created', 'message.delivery') and d.state in ('sent', 'queued')
		) delivered where session_id is not null and session_id <> ''
	`, answer.EventIDs)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var session string
		if err := rows.Scan(&session); err != nil {
			rows.Close()
			t.Fatal(err)
		}
		received[session] = true
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		t.Fatal(err)
	}
	reported := map[string]bool{}
	for _, item := range answer.Items {
		if item.Kind == "session" && (item.State != "attempted" || slices.ContainsFunc(item.Attempts, func(attempt model.WriteRecipientAttempt) bool { return attempt.State != "failed" })) {
			reported[item.ID] = true
		}
		if item.Kind == "role" && item.SessionID != nil && item.State != "skipped" {
			reported[*item.SessionID] = true
		}
		for _, attempt := range item.Attempts {
			if attempt.SessionID != nil && attempt.State != "failed" {
				reported[*attempt.SessionID] = true
			}
		}
	}
	var actual, expected []string
	for session := range received {
		actual = append(actual, session)
	}
	for session := range reported {
		expected = append(expected, session)
	}
	slices.Sort(actual)
	slices.Sort(expected)
	if !slices.Equal(actual, expected) {
		t.Fatalf("write reported sessions %v, actual destination/mention deliveries reached %v", expected, actual)
	}
}

// A write whose audience read fails is answered with the events it committed all the same, and
// calls its audience unknown. Here the listener answers 503 to every interest read; a read that
// runs out of time fails the same way, since writeRecipients takes any error of ListInterests alike.
func TestWriteRecipientsNobodyAndUnknownListener(t *testing.T) {
	t.Parallel()
	f := newRecipientFixture(t)
	empty := audienceOf(t, f.request(t, http.MethodPost, "/api/v1/projects", map[string]any{
		"key": "EMPTY", "name": "Empty audience", "default_assignee": "alice",
	}, false, uuid.NewString(), false))
	if !empty.Known || len(empty.Items) != 0 {
		t.Fatalf("known empty audience = %#v", empty)
	}
	f.mu.Lock()
	f.unanswered = true
	f.mu.Unlock()
	unknown := audienceOf(t, f.request(t, http.MethodPost, "/api/v1/issues/"+f.issue+"/comments", map[string]any{"body": "Unanswered listener."}, false, uuid.NewString(), false))
	if unknown.Known {
		t.Fatalf("unanswered listener established an audience: %#v", unknown)
	}
	listed := f.request(t, http.MethodGet, "/api/v1/issues/"+f.issue+"/events", nil, false, "", false)
	var logged []model.Event
	if err := json.Unmarshal(listed.Body.Bytes(), &logged); err != nil {
		t.Fatalf("the issue's events: %d %s", listed.Code, listed.Body.String())
	}
	var created []int64
	for _, event := range logged {
		if payload, _ := event.Payload.(map[string]any); event.Type == "comment.created" && payload["body"] == "Unanswered listener." {
			created = append(created, event.ID)
		}
	}
	if len(created) != 1 || !slices.Equal(unknown.EventIDs, created) {
		t.Fatalf("the unknown audience names the events %v, want the one committed comment.created %v", unknown.EventIDs, created)
	}
}

func TestWriteRecipientsMatchActualEventSubscriptionsAndDeduplicateClaimant(t *testing.T) {
	t.Parallel()
	f := newRecipientFixture(t)
	base := "notifications.dispatch.issue." + f.issue
	f.mu.Lock()
	f.interests = map[string][]string{
		"subscriber": {base + ".>"},
		"recipient":  {base + ".comment.>"},
		"too-short":  {base + ".*"},
	}
	f.mu.Unlock()
	if _, err := f.db.Pool.Exec(t.Context(), `update issues set claimed_by = '{"kind":"session","id":"recipient"}', claimed_at = now() where key = $1`, f.issue); err != nil {
		t.Fatal(err)
	}
	answer := audienceOf(t, f.request(t, http.MethodPost, "/api/v1/issues/"+f.issue+"/comments", map[string]any{"body": "Subscription audience."}, false, uuid.NewString(), false))
	counts := map[string]int{}
	for _, item := range answer.Items {
		if item.Kind == "session" {
			counts[item.ID]++
		}
	}
	if !answer.Known || counts["subscriber"] != 1 || counts["recipient"] != 1 || counts["too-short"] != 0 {
		t.Fatalf("event-specific subscriber audience = %#v", answer)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if !slices.Contains(f.subjects, base+".comment.created") || slices.Contains(f.subjects, base+".marker") {
		t.Fatalf("ListInterests subjects = %v", f.subjects)
	}
}

func TestWriteRecipientsIncludeProjectOnlySubscribers(t *testing.T) {
	t.Parallel()
	f := newRecipientFixture(t)
	legacy := "notifications.dispatch.issue." + f.issue
	project := "notifications.dispatch.issue.RECIP." + f.issue
	f.mu.Lock()
	f.interests = map[string][]string{
		"project-only":  {"notifications.dispatch.issue.RECIP.>"},
		"legacy-only":   {legacy + ".comment.>"},
		"both":          {legacy + ".comment.>", project + ".comment.>"},
		"other-project": {"notifications.dispatch.issue.OTHER.>"},
		"too-short":     {project + ".*"},
	}
	f.mu.Unlock()
	answer := audienceOf(t, f.request(t, http.MethodPost, "/api/v1/issues/"+f.issue+"/comments",
		map[string]any{"body": "Project-scoped subscription audience."}, false, uuid.NewString(), false))
	counts := map[string]int{}
	for _, item := range answer.Items {
		if item.Kind == "session" {
			counts[item.ID]++
		}
	}
	if !answer.Known || len(counts) != 4 || counts["project-only"] != 1 || counts["legacy-only"] != 1 ||
		counts["both"] != 1 || counts["recipient"] != 1 {
		t.Fatalf("project-scoped subscriber audience = %#v", answer)
	}
	f.comparePublication(t, answer)
}

func TestWriteRecipientsReplayUsesStoredEventAndCurrentRoute(t *testing.T) {
	t.Parallel()
	f := newRecipientFixture(t)
	path := "/api/v1/issues/" + f.issue + "/comments"
	key := uuid.NewString()
	body := map[string]any{"body": "One idempotent write."}
	firstResponse := f.request(t, http.MethodPost, path, body, false, key, false)
	first := audienceOf(t, firstResponse)
	if _, err := f.db.Pool.Exec(t.Context(), `update issues set route = 'session:changed' where key = $1`, f.issue); err != nil {
		t.Fatal(err)
	}
	secondResponse := f.request(t, http.MethodPost, path, body, false, key, false)
	second := audienceOf(t, secondResponse)
	if !slices.Equal(first.EventIDs, second.EventIDs) {
		t.Fatalf("replay appended another event: %v -> %v", first.EventIDs, second.EventIDs)
	}
	if !slices.ContainsFunc(first.Items, func(item model.WriteRecipient) bool { return item.ID == "recipient" }) ||
		!slices.ContainsFunc(second.Items, func(item model.WriteRecipient) bool { return item.ID == "changed" }) {
		t.Fatalf("routing snapshots: %#v then %#v", first, second)
	}
	var original, replay map[string]json.RawMessage
	_ = json.Unmarshal(firstResponse.Body.Bytes(), &original)
	_ = json.Unmarshal(secondResponse.Body.Bytes(), &replay)
	if !bytes.Equal(original["advice"], replay["advice"]) {
		t.Fatal("replay changed original advice")
	}
	var count int
	if err := f.db.Pool.QueryRow(t.Context(), `select count(*) from events where issue_key = $1 and type = 'comment.created' and payload->>'body' = $2`, f.issue, body["body"]).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("created %d events, want one", count)
	}
}

func TestWriteRecipientsRouteSnapshotIsNotAPublicationReceipt(t *testing.T) {
	t.Parallel()
	f := newRecipientFixture(t)
	answer := audienceOf(t, f.request(t, http.MethodPost, "/api/v1/issues/"+f.issue+"/messages", map[string]any{"body": "Route can move."}, false, uuid.NewString(), false))
	if _, err := f.db.Pool.Exec(t.Context(), `update issues set route = 'session:changed' where key = $1`, f.issue); err != nil {
		t.Fatal(err)
	}
	f.comparePublication(t, answer, false)
	var subjects []string
	if err := f.db.Pool.QueryRow(t.Context(), `select published_destinations from events where id = $1`, answer.EventIDs[len(answer.EventIDs)-1]).Scan(&subjects); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(subjects, "notifications.agent.changed") {
		t.Fatalf("publication ignored the moved route: %v", subjects)
	}
	if !slices.ContainsFunc(answer.Items, func(item model.WriteRecipient) bool { return item.ID == "recipient" }) {
		t.Fatalf("write snapshot lost original route: %#v", answer)
	}
}

func TestWriteRecipientsIncludeRecordedRoleAndSessionMentions(t *testing.T) {
	t.Parallel()
	for _, target := range []string{"session:recipient", "role:reviewer"} {
		t.Run(target, func(t *testing.T) {
			f := newRecipientFixture(t)
			response := f.request(t, http.MethodPost, "/api/v1/issues/"+f.issue+"/comments", map[string]any{
				"body": "A named delivery.", "mentions": []any{map[string]any{"target": target}},
			}, false, uuid.NewString(), false)
			answer := audienceOf(t, response)
			var attempts []model.WriteRecipientAttempt
			for _, item := range answer.Items {
				attempts = append(attempts, item.Attempts...)
			}
			if len(attempts) != 1 || attempts[0].Target != target || attempts[0].Attempt != 1 {
				t.Fatalf("mention attempt absent: %#v", answer)
			}
			// A comment's create answers each first attempt pending (R5 of dispatch://INFRA-7343), and
			// the request asks the listener nothing and resolves no role holder (that spec's summary,
			// R1, R2): the relay names the session when it sends, so the answer names none.
			attempt := attempts[0]
			if attempt.SessionID != nil || attempt.State != "pending" || attempt.Kept {
				t.Fatalf("the create's answer names an outcome or a holder its request did not resolve: %#v", attempt)
			}
		})
	}
}

func TestWriteRecipientsUnicodeAndLargeAudienceUseTheBody(t *testing.T) {
	t.Parallel()
	f := newRecipientFixture(t)
	if _, err := f.db.Pool.Exec(t.Context(), `update issues set route = null where key = $1`, f.issue); err != nil {
		t.Fatal(err)
	}
	const count = 3000
	f.mu.Lock()
	for index := range count {
		f.interests[fmt.Sprintf("séance-雪-%04d", index)] = []string{"notifications.dispatch.issue." + f.issue + ".comment.>"}
	}
	f.mu.Unlock()
	response := f.request(t, http.MethodPost, "/api/v1/issues/"+f.issue+"/comments", map[string]any{"body": "Large audience."}, false, uuid.NewString(), false)
	answer := audienceOf(t, response)
	if !answer.Known || len(answer.Items) != count {
		t.Fatalf("audience truncated: known=%v count=%d", answer.Known, len(answer.Items))
	}
	if !strings.Contains(response.Body.String(), "séance-雪-0000") {
		t.Fatal("Unicode name did not survive JSON")
	}
	for name, values := range response.Header() {
		if strings.Contains(strings.Join(values, ","), "séance") {
			t.Fatalf("audience leaked into header %s", name)
		}
	}
}

func TestWriteRecipientsCrossPreferenceReplayKeepsOld204(t *testing.T) {
	t.Parallel()
	for _, firstPrefers := range []bool{false, true} {
		t.Run(fmt.Sprint(firstPrefers), func(t *testing.T) {
			f := newRecipientFixture(t)
			path := "/api/v1/asks/" + f.ask + "/followers/recipient"
			key := uuid.NewString()
			body := map[string]any{"actor": model.Actor{Kind: "session", ID: "recipient"}}
			for _, prefers := range []bool{firstPrefers, !firstPrefers, firstPrefers} {
				response := f.request(t, http.MethodPut, path, body, true, key, prefers)
				if !prefers {
					if response.Code != http.StatusNoContent || response.Body.Len() != 0 {
						t.Fatalf("old client: %d %s", response.Code, response.Body.String())
					}
					continue
				}
				audienceOf(t, response)
				var wrapper struct {
					Value json.RawMessage `json:"value"`
				}
				if err := json.Unmarshal(response.Body.Bytes(), &wrapper); err != nil || string(wrapper.Value) != "null" {
					t.Fatalf("new client: %s", response.Body.String())
				}
			}
		})
	}
}

func TestWriteRecipientsObserveDocumentCreatedAsks(t *testing.T) {
	t.Parallel()
	f := newRecipientFixture(t)
	response := f.request(t, http.MethodPost, "/api/v1/artifacts/"+f.projectDocument+"/approval-requests", map[string]any{
		"actor": model.Actor{Kind: "session", ID: "recipient"},
	}, true, uuid.NewString(), false)
	answer := audienceOf(t, response)
	if !answer.Known || !slices.ContainsFunc(answer.Items, func(item model.WriteRecipient) bool { return item.Kind == "person" && item.ID == "alice" }) {
		t.Fatalf("document-created question omitted its Inbox recipient: %#v", answer)
	}
	var questions int
	if err := f.db.Pool.QueryRow(t.Context(), `select count(*) from events where id = any($1::bigint[]) and type = 'ask.opened'`, answer.EventIDs).Scan(&questions); err != nil {
		t.Fatal(err)
	}
	if questions != 1 {
		t.Fatalf("observed %d document-created asks, want one: %v", questions, answer.EventIDs)
	}
}

func TestWriteRecipientsNameOnlyPeopleWhoCanReadTheAsk(t *testing.T) {
	t.Parallel()
	f := newRecipientFixture(t)
	assigned := f.write(t, "/api/v1/issues", map[string]any{
		"project": "RECIP", "title": "Check the delivery", "assignee": "bob",
	}, false)["key"].(string)
	if _, err := f.db.Pool.Exec(t.Context(), `update projects set visibility = 'private', owner = 'alice' where key = 'RECIP'`); err != nil {
		t.Fatalf("make the project private: %v", err)
	}
	for _, tc := range []struct {
		issue string
		want  []string
	}{{assigned, nil}, {f.issue, []string{"alice"}}} {
		answer := audienceOf(t, f.request(t, http.MethodPost, "/api/v1/issues/"+tc.issue+"/asks",
			map[string]any{"question": "Is the delivery on time?"}, false, uuid.NewString(), true))
		var people []string
		for _, item := range answer.Items {
			if item.Kind == "person" && item.State == "inbox" {
				people = append(people, item.ID)
			}
		}
		if !answer.Known || !slices.Equal(people, tc.want) {
			t.Errorf("Inbox recipients of the ask on %s: %v (known=%t), want %v", tc.issue, people, answer.Known, tc.want)
		}
	}
}

func TestWriteRecipientsOmitParticipantsWhoLostProjectAccess(t *testing.T) {
	t.Parallel()
	f := newRecipientFixture(t)
	people := peoplestore.NewPgPeopleStore(f.db.Pool, auth.SingleSigningKey("recipient-tests"), nil)
	const alice, bob, carol = "alice@example.com", "bob@example.com", "carol@example.com"
	for _, person := range []string{alice, bob, carol} {
		if err := people.Record(t.Context(), person); err != nil {
			t.Fatal(err)
		}
	}
	path := "/api/v1/issues/" + f.issue + "/comments"
	root := f.request(t, http.MethodPost, path, map[string]any{"body": "Is the delivery on time?"}, false, uuid.NewString(), false, alice)
	if root.Code != http.StatusCreated {
		t.Fatalf("Alice's root: status=%d body=%s", root.Code, root.Body.String())
	}
	var comment model.Comment
	if err := json.Unmarshal(root.Body.Bytes(), &comment); err != nil {
		t.Fatal(err)
	}
	replied := f.request(t, http.MethodPost, path, map[string]any{"body": "It is on time.", "reply_to": comment.ID}, false, uuid.NewString(), false, bob)
	if replied.Code != http.StatusCreated {
		t.Fatalf("Bob's reply: status=%d body=%s", replied.Code, replied.Body.String())
	}
	if _, err := f.db.Pool.Exec(t.Context(), `update projects set owner = $1, visibility = 'private' where key = 'RECIP'`, carol); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.Pool.Exec(t.Context(), `insert into project_access (project_key, principal_kind, principal, added_by)
		values ('RECIP', 'person', $1, '{"kind":"user","id":"carol@example.com"}')`, alice); err != nil {
		t.Fatal(err)
	}
	answer := audienceOf(t, f.request(t, http.MethodPost, path, map[string]any{
		"body": "The delivery arrived.", "reply_to": comment.ID,
	}, false, uuid.NewString(), true, carol))
	var named []string
	for _, item := range answer.Items {
		if item.Kind == "person" && item.State == "inbox" {
			named = append(named, item.ID)
		}
	}
	if !answer.Known || !slices.Equal(named, []string{alice}) {
		t.Errorf("Inbox recipients of the reply on the private project: %v (known=%t), want only %s", named, answer.Known, alice)
	}
}

func TestReadRowsDoNotCarryWriteRecipients(t *testing.T) {
	t.Parallel()
	f := newRecipientFixture(t)
	for _, path := range []string{
		"/api/v1/comments/" + f.comment,
		"/api/v2/comments/" + f.comment,
		"/api/v1/asks/" + f.ask,
		"/api/v2/asks/" + f.ask,
		"/api/v1/issues/" + f.issue,
		"/api/v2/issues/" + f.issue,
	} {
		response := f.request(t, http.MethodGet, path, nil, false, "", false)
		if response.Code != http.StatusOK || strings.Contains(response.Body.String(), `"write_recipients"`) {
			t.Fatalf("read shape changed on %s: %d %s", path, response.Code, response.Body.String())
		}
	}
}

func TestWriteRecipientsKeepInboxPeopleAfterANewerReply(t *testing.T) {
	t.Parallel()
	f := newRecipientFixture(t)
	path := "/api/v1/issues/" + f.issue + "/comments"
	f.mu.Lock()
	f.beforeResolve = func() {
		response := f.request(t, http.MethodPost, path, map[string]any{"body": "A newer reply.", "reply_to": f.comment}, false, uuid.NewString(), false, "bob")
		if response.Code != http.StatusCreated {
			t.Fatalf("newer reply: %d %s", response.Code, response.Body.String())
		}
	}
	f.mu.Unlock()
	answer := audienceOf(t, f.request(t, http.MethodPost, path, map[string]any{"body": "The first reply.", "reply_to": f.comment}, false, uuid.NewString(), false, "bob"))
	if !slices.ContainsFunc(answer.Items, func(item model.WriteRecipient) bool { return item.Kind == "person" && item.ID == "alice" }) {
		t.Fatalf("a newer reply hid the root author's Inbox entry: %#v", answer)
	}
	if slices.ContainsFunc(answer.Items, func(item model.WriteRecipient) bool { return item.Kind == "person" && item.ID == "bob" }) {
		t.Fatalf("thread_logins' writer was mistaken for a notified person: %#v", answer)
	}
}

// A role mention and a mention of the session that holds the role are two recipients of the
// create's answer, each with its first attempt pending and no session named: the request resolves
// no role holder (dispatch://INFRA-7343's summary, R1 and R2; R5 for the answer), so it cannot
// know that both name one receiver. At delivery each mention is its own intent under its own key
// (model.CommentMentionIdempotencyKey names the target), so the session is handed two copies, as
// the base's sender sent each mention's attempt under that same key.
func TestWriteRecipientsNameARoleAndItsHoldersSessionMentionedTogetherApart(t *testing.T) {
	t.Parallel()
	f := newRecipientFixture(t)
	answer := audienceOf(t, f.request(t, http.MethodPost, "/api/v1/issues/"+f.issue+"/comments", map[string]any{
		"body":     "Both addresses name one receiver.",
		"mentions": []any{map[string]any{"target": "role:reviewer"}, map[string]any{"target": "session:recipient"}},
	}, false, uuid.NewString(), false))
	for _, want := range []struct{ kind, id, target string }{
		{"role", "reviewer", "role:reviewer"},
		{"session", "recipient", "session:recipient"},
	} {
		index := slices.IndexFunc(answer.Items, func(item model.WriteRecipient) bool { return item.Kind == want.kind && item.ID == want.id })
		if index < 0 {
			t.Fatalf("the answer has no %s %s: %#v", want.kind, want.id, answer)
		}
		attempts := answer.Items[index].Attempts
		if len(attempts) != 1 || attempts[0].Target != want.target || attempts[0].State != "pending" || attempts[0].SessionID != nil {
			t.Fatalf("the %s %s holds %#v, want its one first attempt of %s pending and naming no session", want.kind, want.id, attempts, want.target)
		}
	}
}

func TestWriteRecipientsUnresolvedRoleMentionsRemainUnknown(t *testing.T) {
	t.Parallel()
	f := newRecipientFixture(t)
	f.mu.Lock()
	f.rolesUnavailable = true
	f.mu.Unlock()
	answer := audienceOf(t, f.request(t, http.MethodPost, "/api/v1/issues/"+f.issue+"/comments", map[string]any{
		"body": "An unresolved role.", "mentions": []any{map[string]any{"target": "role:reviewer"}},
	}, false, uuid.NewString(), false))
	if answer.Known {
		t.Fatalf("unresolved mention established a known audience: %#v", answer)
	}
}

func TestWriteRecipientsPreserveBroadcastRecipientArrays(t *testing.T) {
	t.Parallel()
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			f := newRecipientFixture(t)
			response := f.request(t, http.MethodPost, "/api/"+version+"/broadcasts", map[string]any{
				"body": "A compatible broadcast.", "delivery": "btw", "session_ids": []string{"recipient"},
			}, false, uuid.NewString(), false)
			if response.Code != http.StatusCreated {
				t.Fatalf("broadcast: %d %s", response.Code, response.Body.String())
			}
			var oldReader struct {
				Recipients []struct {
					SessionID string `json:"session_id"`
				} `json:"recipients"`
			}
			if err := json.Unmarshal(response.Body.Bytes(), &oldReader); err != nil {
				t.Fatal(err)
			}
			if len(oldReader.Recipients) != 1 || oldReader.Recipients[0].SessionID != "recipient" {
				t.Fatalf("broadcast copies changed: %s", response.Body.String())
			}
			var newReader struct {
				Audience *model.WriteRecipients `json:"write_recipients"`
			}
			if err := json.Unmarshal(response.Body.Bytes(), &newReader); err != nil {
				t.Fatal(err)
			}
			if newReader.Audience == nil || !newReader.Audience.Known {
				t.Fatalf("broadcast audience absent: %s", response.Body.String())
			}
			if !slices.ContainsFunc(newReader.Audience.Items, func(item model.WriteRecipient) bool { return item.Kind == "session" && item.ID == "recipient" }) {
				t.Fatalf("broadcast omitted its receiving session: %#v", newReader.Audience)
			}
		})
	}
}

// A write whose first attempt meets a serialization failure at its commit, after it appended its
// event, runs again, and its answer names the audience of the attempt that committed alone: each
// attempt names recipients from a capture of its own (nameWriteRecipients, inside writeAttempts),
// which hears only committed events (events.WithCommittedObserver). So the event the first attempt
// appended and rolled back names nobody, and the committed event is named once.
func TestARetriedWriteNamesTheRecipientsOfTheAttemptThatCommitted(t *testing.T) {
	t.Parallel()
	f := newRecipientFixtureWith(t, true)
	path := "/api/v1/issues/" + f.issue + "/comments"
	arm := f.request(t, http.MethodPost, "/api/v1/writes/_test/conflicts", map[string]any{
		"method": http.MethodPost, "path": path, "sqlstate": "40001", "attempts": 1,
		"place": store.CommitConflict, "transaction": 1, "statement": "",
	}, false, "", false)
	if arm.Code != http.StatusCreated {
		t.Fatalf("arm the conflict: %d %s", arm.Code, arm.Body.String())
	}
	var armed struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(arm.Body.Bytes(), &armed); err != nil || armed.ID == "" {
		t.Fatalf("the armed conflict names no case: %s", arm.Body.String())
	}
	body := "A comment whose first attempt rolled back."
	audience := audienceOf(t, f.request(t, http.MethodPost, path, map[string]any{"body": body}, false, "", false))

	// The trace holds every request's attempts on the path, the fixture's own comments among them:
	// this request's attempts are the ones under the request id of the attempt the case refused.
	traced := f.request(t, http.MethodGet, "/api/v1/writes/_test/attempts?"+url.Values{"method": {http.MethodPost}, "path": {path}}.Encode(), nil, false, "", false)
	var trace struct {
		Attempts []struct {
			RequestID string             `json:"request_id"`
			Attempt   int                `json:"attempt"`
			CaseID    string             `json:"case_id"`
			SQLState  string             `json:"sqlstate"`
			Place     store.RefusalPlace `json:"place"`
			Status    int                `json:"status"`
		} `json:"attempts"`
	}
	if err := json.Unmarshal(traced.Body.Bytes(), &trace); err != nil {
		t.Fatalf("attempts: %d %s", traced.Code, traced.Body.String())
	}
	var request string
	for _, attempt := range trace.Attempts {
		if attempt.CaseID == armed.ID {
			request = attempt.RequestID
		}
	}
	var attempts []int
	var refused, answered bool
	for _, attempt := range trace.Attempts {
		if request == "" || attempt.RequestID != request {
			continue
		}
		attempts = append(attempts, attempt.Attempt)
		switch attempt.Attempt {
		case 1:
			refused = attempt.SQLState == "40001" && attempt.Place == store.AtCommit
		case 2:
			answered = attempt.Status == http.StatusCreated
		}
	}
	if !slices.Equal(attempts, []int{1, 2}) || !refused || !answered {
		t.Fatalf("the write's attempts %v (refused at commit %t, second answered 201 %t), want attempt 1 refused 40001 at its commit and attempt 2 answered 201: %s",
			attempts, refused, answered, traced.Body.String())
	}

	listed := f.request(t, http.MethodGet, "/api/v1/issues/"+f.issue+"/events", nil, false, "", false)
	var logged []model.Event
	if err := json.Unmarshal(listed.Body.Bytes(), &logged); err != nil {
		t.Fatalf("the issue's events: %d %s", listed.Code, listed.Body.String())
	}
	var committed []int64
	for _, event := range logged {
		if payload, _ := event.Payload.(map[string]any); event.Type == "comment.created" && payload["body"] == body {
			committed = append(committed, event.ID)
		}
	}
	if len(committed) != 1 {
		t.Fatalf("the issue logs %d comment.created events of the write, want the second attempt's one: %v", len(committed), committed)
	}
	if !audience.Known || !slices.Equal(audience.EventIDs, committed) {
		t.Fatalf("the answer names the events %v (known=%t), want only the committed event %v, known", audience.EventIDs, audience.Known, committed)
	}
	named := 0
	for _, item := range audience.Items {
		if item.ID == "recipient" {
			named++
		}
	}
	if named != 1 {
		t.Fatalf("the answer names the issue's receiving session %d times, want once: %#v", named, audience.Items)
	}
}
