//go:build testhooks

package routes_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/topicmatch"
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
	observeResolve                                                    func(context.Context, func() context.Context)
	observeInterests                                                  func(context.Context)
	holdInterests                                                     func(*http.Request)
	recipientRoles
	relay model.RelayFunc
}

type recipientTransport struct {
	http.RoundTripper
	fixture *recipientFixture
}

func (transport recipientTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Path == "/v1/interests/" {
		transport.fixture.mu.Lock()
		observe := transport.fixture.observeInterests
		transport.fixture.mu.Unlock()
		if observe != nil {
			observe(r.Context())
		}
	}
	return transport.RoundTripper.RoundTrip(r)
}

func newRecipientFixture(t *testing.T) *recipientFixture {
	t.Helper()
	f := &recipientFixture{db: storetest.Open(t), broker: events.NewBroker(), interests: map[string][]string{}}
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/v1/interests/":
			f.mu.Lock()
			hold := f.holdInterests
			f.mu.Unlock()
			if hold != nil {
				hold(r)
			}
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
				matched := slices.DeleteFunc(slices.Clone(topics), func(topic string) bool {
					return !slices.ContainsFunc(contracts.TopicForms(topic), func(form string) bool { return topicmatch.Match(form, subject) })
				})
				if len(matched) > 0 {
					rows = append(rows, map[string]any{"session_id": session, "topics": matched, "updated_at": time.Now().UnixMilli()})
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
		InboxMuteEnabled:       true,
		ResolveWriteDestinations: func(ctx context.Context, envoy func() context.Context, ids []int64) ([]model.WriteEventDestinations, error) {
			f.mu.Lock()
			before := f.beforeResolve
			f.beforeResolve = nil
			observe := f.observeResolve
			deps := outbox.Deps{Store: f.db, RoleClaims: f.claims, Sessions: f.sessions}
			f.mu.Unlock()
			if before != nil {
				before()
			}
			if observe != nil {
				observe(ctx, envoy)
			}
			return outbox.SelectWriteDestinations(ctx, envoy, deps, ids)
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	deps.Envoy = envoy.New(listener.URL, envoy.WithAccountTokenFile(listenerToken),
		envoy.WithHTTPClient(&http.Client{Transport: recipientTransport{RoundTripper: listener.Client().Transport, fixture: f}}))
	mux := http.NewServeMux()
	background := api.Register(mux, t.Context(), deps)
	testcleanup.Add(t, background.Wait)
	f.handler = mux
	f.relay = background.RelayIntent
	f.write(t, "/api/v2/projects", map[string]any{"key": "RECIP", "name": "Recipients", "default_assignee": "alice"}, false)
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

// Each row drives the real handler and then lets the publisher process the events. Each row builds a
// fixture of its own, database, server and listener, so the rows run beside each other. A comment, an
// edit, a message and a reply are written by one handler for both versions; /api/v2 answers an ask and
// an upload by code of its own, so each has a /api/v2 row.
// If this test fails because it is brittle, delete it.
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
		{"uploadIssueArtifactV2", "/api/v2/issues/{issue}/artifacts", func(f *recipientFixture) any { return map[string]any{"name": "other.md", "content": "# Other\n"} }, false, false},
		{"createIssueAskV2", "/api/v2/issues/{issue}/asks", func(f *recipientFixture) any { return map[string]any{"question": "Which route is correct?"} }, false, false},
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
	envoybustest.NoBatches
	mu       sync.Mutex
	subjects map[string][]string
	actors   map[string]string
	changed  chan struct{}
}

func (p *recipientPublisher) WindowUntil(func() time.Time) envoybustest.Sender { return p }
func (p *recipientPublisher) Connected() bool                                  { return true }
func (p *recipientPublisher) ConnectionChanged() <-chan struct{}               { return p.changed }
func (*recipientPublisher) AcknowledgedAt(<-chan error) time.Time              { return time.Time{} }
func (p *recipientPublisher) Probe(time.Duration) error                        { return nil }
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
func (p *recipientPublisher) PublishStoredAsync(subject string, item contracts.Envelope, _ string, _ *envoybustest.KeptCopyIdentity) <-chan error {
	return p.record(subject, item)
}
func (p *recipientPublisher) Request(subject string, item contracts.Envelope, _ envoybustest.RequestOptions) <-chan error {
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
		if err := f.db.Pool.QueryRow(t.Context(), `select count(*) from event_delivery where id = any($1::bigint[]) and published_at is null`, answer.EventIDs).Scan(&pending); err != nil {
			t.Fatal(err)
		}
		return pending, pending == 0
	})
	if len(stable) > 0 && !stable[0] {
		return
	}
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
			if form, ok := contracts.PerSessionFormOf(subject); ok && form.Kind == contracts.PerSessionFormDispatch {
				received[form.Session] = true
				continue
			}
			if session, own := strings.CutPrefix(subject, contracts.AgentTopicPrefix); own {
				received[session] = true
				continue
			}
			for session, topics := range f.interests {
				if session != publisher.actors[key] && slices.ContainsFunc(topics, func(topic string) bool {
					return slices.ContainsFunc(contracts.TopicForms(topic), func(form string) bool { return topicmatch.Match(form, subject) })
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

func TestWriteRecipientsNobodyAndUnknownListener(t *testing.T) {
	t.Parallel()
	f := newRecipientFixture(t)
	empty := audienceOf(t, f.request(t, http.MethodPost, "/api/v2/projects", map[string]any{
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
	project := contracts.DispatchIssueSubject("RECIP", f.issue, "")
	if !slices.Contains(f.subjects, project+"comment.created") || slices.Contains(f.subjects, project+"marker") {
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

func TestWriteRecipientsLeaveOutTheEventsOfAHiddenProject(t *testing.T) {
	t.Parallel()
	f := newRecipientFixture(t)
	f.write(t, "/api/v1/projects", map[string]any{"key": "HIDE", "name": "Hidden recipients"}, false)
	parent := f.write(t, "/api/v1/issues", map[string]any{"project": "HIDE", "title": "Above the delivery audience"}, false)["key"].(string)
	const role, hiddenSession, seenSession = "legion-hide-hide-1-architect", "watches-the-parent", "watches-the-child"
	apitest.SeedExec(t, f.db, "give the parent to its architect", `update issues set route = 'role:' || $2 where key = $1`, parent, role)
	apitest.SeedExec(t, f.db, "put the issue below the parent", `update issues set parent_key = $2 where key = $1`, f.issue, parent)
	apitest.SeedExec(t, f.db, "make HIDE private", `update projects set visibility = 'private' where key = 'HIDE'`)
	apitest.SeedExec(t, f.db, "record where each session worked", `insert into session_projects (session_id, project_key) values ($1, 'HIDE'), ($2, 'RECIP')`,
		hiddenSession, seenSession)
	apitest.SeedExec(t, f.db, "mark the session pairs filled", `insert into session_projects_filled default values on conflict do nothing`)
	f.mu.Lock()
	f.interests = map[string][]string{
		hiddenSession: {"notifications.dispatch.issue." + parent + ".>"},
		seenSession:   {"notifications.dispatch.issue." + f.issue + ".>"},
	}
	f.mu.Unlock()
	path := "/api/v1/issues/" + f.issue
	named := func(login string, body map[string]any) {
		t.Helper()
		key := uuid.NewString()
		for _, attempt := range []string{"first answer", "repeat"} {
			response := f.request(t, http.MethodPost, path+"/status-change", body, false, key, false, login)
			answer := audienceOf(t, response)
			ids := map[string]bool{}
			for _, item := range answer.Items {
				ids[item.ID] = true
			}
			if !ids[seenSession] {
				t.Errorf("%s of %v to %s names %v, want the visible issue's subscriber %s", attempt, body, login, ids, seenSession)
			}
			ofParent := apitest.CountRows(t, f.db, `select count(*) from events where id = any($1) and issue_key = $2`, answer.EventIDs, parent)
			ofIssue := apitest.CountRows(t, f.db, `select count(*) from events where id = any($1) and issue_key = $2`, answer.EventIDs, f.issue)
			if sees := login == "alice"; (ofParent != 0) != sees || ofIssue == 0 || !sees && ofIssue != int64(len(answer.EventIDs)) {
				t.Errorf("%s of %v to %s counts %d events of the parent and %d of the issue in %v", attempt, body, login, ofParent, ofIssue, answer.EventIDs)
			}
			if sees := login == "alice"; ids[role] != sees || ids[hiddenSession] != sees || strings.Contains(response.Body.String(), parent) != sees {
				t.Errorf("%s of %v to %s names %v, want the parent's role and subscriber named: %v; the whole answer: %s",
					attempt, body, login, ids, sees, response.Body)
			}
		}
	}
	named("alice", map[string]any{"status": "in_progress", "reason": "The work starts."})
	named("bob", map[string]any{"status": "todo", "reason": "The work waits."})
}

func TestWriteRecipientsLeaveOutASessionThatGetsNoCopyOfALimitedMembersWrite(t *testing.T) {
	t.Parallel()
	f := newRecipientFixture(t)
	const withLogin, withoutLogin = "with-login", "without-login"
	apitest.SeedExec(t, f.db, "make bob a limited member", `insert into people (email, member_kind) values ('bob', 'restricted') on conflict (email) do update set member_kind = excluded.member_kind`)
	apitest.SeedExec(t, f.db, "let bob see RECIP", `insert into project_access (project_key, principal_kind, principal, added_by) values ('RECIP', 'person', 'bob', '{"kind":"user","id":"alice"}')`)
	apitest.SeedExec(t, f.db, "say where each session worked", `insert into session_projects (session_id, project_key) select unnest($1::text[]), 'RECIP' on conflict do nothing`,
		[]string{"recipient", withLogin, withoutLogin})
	apitest.SeedExec(t, f.db, "make two sessions bob's own and record what their logins named", `insert into agent_sessions (id, person, target_project_keys) values ($1, 'bob', '{RECIP}'), ($2, 'bob', '{OTHER}')`,
		withLogin, withoutLogin)
	apitest.SeedExec(t, f.db, "sign both in for bob", `insert into session_owners (session_id, login) values ($1, 'bob'), ($2, 'bob')`, withLogin, withoutLogin)
	f.mu.Lock()
	f.interests = map[string][]string{
		withLogin:    {"notifications.dispatch.issue." + f.issue + ".>"},
		withoutLogin: {"notifications.dispatch.issue." + f.issue + ".>"},
	}
	f.mu.Unlock()
	for login, want := range map[string][]string{"alice": {"recipient", withLogin, withoutLogin}, "bob": {withLogin}} {
		answer := audienceOf(t, f.request(t, http.MethodPost, "/api/v1/issues/"+f.issue+"/comments",
			map[string]any{"body": "Who gets this?"}, false, uuid.NewString(), false, login))
		var sessions []string
		for _, item := range answer.Items {
			if item.Kind == "session" {
				sessions = append(sessions, item.ID)
			}
		}
		slices.Sort(sessions)
		if !slices.Equal(sessions, want) {
			t.Errorf("the answer to %s names the sessions %q, want %q", login, sessions, want)
		}
	}
}

func TestWriteRecipientsLeaveOutAFollowerWhosePersonMayNotSeeTheProject(t *testing.T) {
	t.Parallel()
	f := newRecipientFixture(t)
	const ofMember, ofOutsider = "of-a-member", "of-an-outsider"
	apitest.SeedExec(t, f.db, "say where each session worked", `insert into session_projects (session_id, project_key) select unnest($1::text[]), 'RECIP' on conflict do nothing`,
		[]string{"recipient", ofMember, ofOutsider})
	apitest.SeedExec(t, f.db, "tie two sessions to their people", `insert into session_owners (session_id, login) values ($1, 'alice'), ($2, 'bob')`, ofMember, ofOutsider)
	f.mu.Lock()
	f.interests = map[string][]string{
		ofMember:   {"notifications.dispatch.issue." + f.issue + ".>"},
		ofOutsider: {"notifications.dispatch.issue." + f.issue + ".>"},
	}
	f.mu.Unlock()
	for _, row := range []struct {
		name, change string
		want         []string
	}{
		{"while everybody sees the project", `select 1`, []string{ofMember, ofOutsider, "recipient"}},
		{"once it is private", `update projects set visibility = 'private', owner = 'alice' where key = 'RECIP'`, []string{ofMember, "recipient"}},
		{"once bob is on its list", `insert into project_access (project_key, principal_kind, principal, added_by) values ('RECIP', 'person', 'bob', '{"kind":"user","id":"alice"}')`,
			[]string{ofMember, ofOutsider, "recipient"}},
	} {
		apitest.SeedExec(t, f.db, row.name, row.change)
		answer := audienceOf(t, f.request(t, http.MethodPost, "/api/v1/issues/"+f.issue+"/comments", map[string]any{"body": "Who gets this?"}, false, uuid.NewString(), false))
		var sessions []string
		for _, item := range answer.Items {
			if item.Kind == "session" {
				sessions = append(sessions, item.ID)
			}
		}
		slices.Sort(sessions)
		if !slices.Equal(sessions, row.want) {
			t.Errorf("%s the answer names the sessions %q, want %q", row.name, sessions, row.want)
		}
	}
}

// Unmarked events use the current route on replay, not the route at commit.
func TestWriteRecipientsReplayUsesStoredEventAndCurrentRoute(t *testing.T) {
	t.Parallel()
	f := newRecipientFixture(t)
	path := "/api/v1/issues/" + f.issue + "/comments"
	key := uuid.NewString()
	body := map[string]any{"body": "One idempotent write."}
	firstResponse := f.request(t, http.MethodPost, path, body, false, key, false)
	first := audienceOf(t, firstResponse)
	for _, id := range first.EventIDs {
		storetest.ForgetRecipients(t, f.db, id)
	}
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

// Unmarked events use publish-time routing, so the write's answer is not a publication receipt.
func TestWriteRecipientsRouteSnapshotIsNotAPublicationReceipt(t *testing.T) {
	t.Parallel()
	f := newRecipientFixture(t)
	answer := audienceOf(t, f.request(t, http.MethodPost, "/api/v1/issues/"+f.issue+"/messages", map[string]any{"body": "Route can move."}, false, uuid.NewString(), false))
	for _, id := range answer.EventIDs {
		storetest.ForgetRecipients(t, f.db, id)
	}
	if _, err := f.db.Pool.Exec(t.Context(), `update issues set route = 'session:changed' where key = $1`, f.issue); err != nil {
		t.Fatal(err)
	}
	f.comparePublication(t, answer, false)
	var subjects []string
	if err := f.db.Pool.QueryRow(t.Context(), `select published_destinations from event_delivery where id = $1`, answer.EventIDs[len(answer.EventIDs)-1]).Scan(&subjects); err != nil {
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
	question := map[string]any{"question": "Is the delivery on time?"}
	asked := f.write(t, "/api/v1/issues/"+assigned+"/asks", question, false)["id"]
	if _, err := f.db.Pool.Exec(t.Context(), `update projects set visibility = 'private', owner = 'alice' where key = 'RECIP'`); err != nil {
		t.Fatalf("make the project private: %v", err)
	}
	for _, tc := range []struct {
		path string
		body map[string]any
		want []string
	}{
		{assigned + "/comments", map[string]any{"body": "It is late.", "ask_id": asked}, nil},
		{f.issue + "/asks", question, []string{"alice"}},
	} {
		answer := audienceOf(t, f.request(t, http.MethodPost, "/api/v1/issues/"+tc.path, tc.body, false, uuid.NewString(), true))
		var people []string
		for _, item := range answer.Items {
			if item.Kind == "person" && item.State == "inbox" {
				people = append(people, item.ID)
			}
		}
		if !answer.Known || !slices.Equal(people, tc.want) {
			t.Errorf("Inbox recipients of the write to %s: %v (known=%t), want %v", tc.path, people, answer.Known, tc.want)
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

func TestAReplyNamesNoPersonWhoOnlySnoozed(t *testing.T) {
	t.Parallel()
	f := newRecipientFixture(t)
	storetest.LetThreadRowsLackAPart(t, f.db)
	path := "/api/v1/issues/" + f.issue + "/comments"
	joined := f.write(t, path, map[string]any{"body": "Is the delivery on time?"}, false)["id"].(string)
	if response := f.request(t, http.MethodPost, path, map[string]any{"body": "It is.", "reply_to": joined}, false, uuid.NewString(), false, "bob"); response.Code != http.StatusCreated {
		t.Fatalf("bob's reply: %d %s", response.Code, response.Body.String())
	}
	storetest.PlantSnoozeAlone(t, f.db, "bob", "comment", f.comment)
	for root, want := range map[string]bool{joined: true, f.comment: false} {
		answer := audienceOf(t, f.request(t, http.MethodPost, path, map[string]any{"body": "It left today.", "reply_to": root}, false, uuid.NewString(), false))
		named := slices.ContainsFunc(answer.Items, func(item model.WriteRecipient) bool { return item.Kind == "person" && item.ID == "bob" })
		if !answer.Known || named != want {
			t.Errorf("alice's reply names bob: %t (known=%t), want %t, where bob wrote in the thread: %#v", named, answer.Known, want, answer.Items)
		}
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

func TestWriteRecipientsNameAPersonWhoDismissedTheThreadAndLeaveOutOneWhoMutedIt(t *testing.T) {
	t.Parallel()
	f := newRecipientFixture(t)
	if answer := f.request(t, http.MethodPatch, "/api/v1/issues/"+f.issue,
		map[string]any{"assignee": "bob"}, false, "", false); answer.Code != http.StatusOK {
		t.Fatalf("assign issue: %d %s", answer.Code, answer.Body.String())
	}
	messages := "/api/v1/issues/" + f.issue + "/messages"
	issueMessage := f.write(t, messages, map[string]any{"body": "What time is the deploy?"}, false)["id"].(string)
	comments := "/api/v1/issues/" + f.issue + "/comments"
	for _, thread := range []struct {
		name, root, path, parent string
	}{
		{"comment", f.comment, comments, "reply_to"},
		{"ask", f.ask, comments, "ask_id"},
		{"issue message", issueMessage, messages, "in_reply_to"},
		{"agent", f.direct, "/api/v1/messages/" + f.direct + "/reply?follow_up=true", ""},
	} {
		t.Run(thread.name, func(t *testing.T) {
			agent := thread.parent == ""
			row := "reply:" + thread.root
			if agent {
				row = "agent:" + thread.root
			}
			write := func(body string, wantInbox bool) {
				t.Helper()
				input := map[string]any{"body": body}
				if agent {
					input["actor"] = model.Actor{Kind: "session", ID: "recipient"}
					input["attempt"] = 1
				} else {
					input[thread.parent] = thread.root
				}
				answer := audienceOf(t, f.request(t, http.MethodPost, thread.path, input, agent, uuid.NewString(), false, "bob"))
				hasAlice := slices.ContainsFunc(answer.Items, func(item model.WriteRecipient) bool {
					return item.Kind == "person" && item.ID == "alice" && item.State == "inbox"
				})
				if hasAlice != wantInbox {
					t.Fatalf("%s gave audience %+v, want Alice in the Inbox audience: %t", body, answer.Items, wantInbox)
				}
			}
			takeOut := func(route string) {
				t.Helper()
				page := recipientInbox(t, f, "alice")
				index := slices.IndexFunc(page.Rows, func(candidate displaymodel.MyReplyRow) bool {
					return candidate.ThreadID == thread.root
				})
				if index < 0 {
					t.Fatalf("%s: the Inbox does not show %s", route, row)
				}
				drawn := page.Rows[index]
				var seen any = map[string]any{"version": drawn.Version}
				if agent {
					seen = map[string]any{"newest_reply": drawn.Reply.ID, "unread_replies": drawn.UnreadReplyIDs}
				}
				response := f.request(t, http.MethodPost, route, map[string]any{
					"threads": []string{row}, "seen_replies": map[string]any{row: seen},
				}, false, uuid.NewString(), false)
				if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"dismissed":1`) {
					t.Fatalf("%s of %s: %d %s, want the thread taken out", route, row, response.Code, response.Body.String())
				}
			}
			write("First reply.", true)
			takeOut("/api/v1/me/inbox/dismiss")
			write("Reply after Dismiss.", true)
			takeOut("/api/v2/me/inbox/mute")
			write("Reply after Mute.", false)
		})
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

	if _, err := f.db.Pool.Exec(t.Context(), `update issues set route = 'role:reviewer' where key = $1`, f.issue); err != nil {
		t.Fatal(err)
	}
	failed := silentRoles{wait: func(ctx context.Context) {
		if err := ctx.Err(); err != nil {
			t.Errorf("the role read started with an ended context: %v", err)
		}
	}}
	f.mu.Lock()
	f.rolesUnavailable = false
	f.claims, f.sessions = failed, failed
	f.interests = map[string][]string{"subscriber": {"notifications.dispatch.issue." + f.issue + ".>"}}
	f.mu.Unlock()
	answer = f.commentWhile(t, "Sent while the role read fails immediately.")
	want := []string{"person:alice inbox", "role:reviewer unknown", "session:subscriber subscribed"}
	if got := recipientStates(answer); answer.Known || !slices.Equal(got, want) {
		t.Errorf("the recipients are %q, known %t, want %q, not known", got, answer.Known, want)
	}
}

func TestWriteRecipientsPreserveBroadcastRecipientArrays(t *testing.T) {
	t.Parallel()
	f := newRecipientFixture(t)
	response := f.request(t, http.MethodPost, "/api/v2/broadcasts", map[string]any{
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
}
