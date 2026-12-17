package api_test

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

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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
}

func newRecipientFixture(t *testing.T) *recipientFixture {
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
	people := store.NewPgPeopleStore(f.db.Pool, auth.SingleSigningKey("recipient-tests"), nil)
	for _, login := range []string{"alice", "bob"} {
		if err := people.Record(t.Context(), login); err != nil {
			t.Fatal(err)
		}
	}
	documents := docs.New(docs.Deps{Store: f.db, Events: f.broker, Origins: text.NewOrigins("https://dispatch.example"), Settle: 20 * time.Millisecond})
	testcleanup.Add(t, func() {
		if err := documents.Shutdown(context.Background()); err != nil {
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
	box := outbox.New(outbox.Deps{Store: &store.Store{Pool: pool}, Broker: f.broker, Publisher: publisher, Listen: f.db.Pool.Listener})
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
			attempt := attempts[0]
			if attempt.SessionID == nil || *attempt.SessionID != "recipient" ||
				!slices.Contains([]string{"pending", "sent", "queued", "failed"}, attempt.State) ||
				attempt.Kept != (attempt.State == "queued") {
				t.Fatalf("invented attempt outcome or holder: %#v", attempt)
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

// namesInbox says whether a write's answer names login's Inbox.
func namesInbox(answer model.WriteRecipients, login string) bool {
	return slices.ContainsFunc(answer.Items, func(item model.WriteRecipient) bool { return item.Kind == "person" && item.ID == login })
}

// agentReply is the session's reply under alice's one-off message, with the answer's audience.
func (f *recipientFixture) agentReply(t *testing.T, body string) (string, model.WriteRecipients) {
	t.Helper()
	response := f.request(t, http.MethodPost, "/api/v1/messages/"+f.direct+"/reply?follow_up=true", map[string]any{
		"body": body, "attempt": 1, "actor": model.Actor{Kind: "session", ID: "recipient"},
	}, true, uuid.NewString(), false)
	var written struct {
		ID string `json:"id"`
	}
	answer := audienceOf(t, response)
	if err := json.Unmarshal(response.Body.Bytes(), &written); err != nil || written.ID == "" {
		t.Fatalf("the reply's answer names no message: %v %s", err, response.Body.String())
	}
	return written.ID, answer
}

// bobReply is bob's reply in one of alice's Reply threads - under the comment, or in the ask's
// thread - with the answer's audience.
func (f *recipientFixture) bobReply(t *testing.T, member, thread, body string) model.WriteRecipients {
	t.Helper()
	return audienceOf(t, f.request(t, http.MethodPost, "/api/v1/issues/"+f.issue+"/comments",
		map[string]any{"body": body, member: thread}, false, uuid.NewString(), false, "bob"))
}

// takeOut is alice's Dismiss (route /api/v1/me/inbox/dismiss) or Mute (/api/v1/me/inbox/mute)
// of one row, holding it to seen, what her page drew in it, and requiring it changed that row.
func (f *recipientFixture) takeOut(t *testing.T, route, row string, seen map[string]any) {
	t.Helper()
	response := f.request(t, http.MethodPost, route, map[string]any{
		"threads": []string{row}, "seen_replies": map[string]any{row: seen},
	}, false, uuid.NewString(), false)
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"dismissed":1`) {
		t.Fatalf("alice's %s of %s: %d %s, want the thread taken out", route, row, response.Code, response.Body.String())
	}
}

// replyVersion is the version of alice's row of a Reply thread, which a page holds a press to.
func (f *recipientFixture) replyVersion(t *testing.T, thread string) map[string]any {
	t.Helper()
	var version int64
	if err := f.db.Pool.QueryRow(t.Context(), `select version from user_threads where login = 'alice' and thread_id = $1`,
		thread).Scan(&version); err != nil {
		t.Fatalf("read alice's version of %s: %v", thread, err)
	}
	return map[string]any{"version": version}
}

// A write in a thread names a person's Inbox while the thread is in it, and after a plain Dismiss
// of it too, since that write brings the thread back; after a Mute it names them no more, since
// the write lands in no Inbox of theirs. Each kind of thread: the session's reply under alice's
// one-off message (an Agent row), and bob's reply under her comment and in the thread of her ask
// that waits on him (Reply rows).
func TestWriteRecipientsNameAPersonWhoDismissedTheThreadAndLeaveOutOneWhoMutedIt(t *testing.T) {
	t.Parallel()
	const dismiss, mute = "/api/v1/me/inbox/dismiss", "/api/v1/me/inbox/mute"
	t.Run("agent", func(t *testing.T) {
		t.Parallel()
		f := newRecipientFixture(t)
		row := "agent:" + f.direct
		drawn := func(newest string) map[string]any {
			return map[string]any{"newest_reply": newest, "unread_replies": []string{newest}}
		}
		first, answer := f.agentReply(t, "Direct answer.")
		if !namesInbox(answer, "alice") {
			t.Fatalf("the first reply did not name alice's Inbox: %#v", answer)
		}
		f.takeOut(t, dismiss, row, drawn(first))
		second, answer := f.agentReply(t, "Back again.")
		if !namesInbox(answer, "alice") {
			t.Fatalf("the reply after alice's plain dismissal did not name her Inbox, which it brings the thread back to: %#v", answer)
		}
		f.takeOut(t, mute, row, drawn(second))
		if _, answer := f.agentReply(t, "More on that."); namesInbox(answer, "alice") {
			t.Fatalf("a reply in the thread alice muted named her Inbox: %#v", answer)
		}
	})
	for _, thread := range []struct{ name, member string }{{"comment", "reply_to"}, {"ask", "ask_id"}} {
		t.Run(thread.name, func(t *testing.T) {
			t.Parallel()
			f := newRecipientFixture(t)
			// The issue is bob's, so alice's open ask waits on him and its thread is a Reply row
			// of hers: on her own issue it would wait on her, which every write names her for.
			if response := f.request(t, http.MethodPatch, "/api/v1/issues/"+f.issue, map[string]any{"assignee": "bob"},
				false, "", false); response.Code != http.StatusOK {
				t.Fatalf("assign the issue to bob: %d %s", response.Code, response.Body.String())
			}
			root := map[string]string{"reply_to": f.comment, "ask_id": f.ask}[thread.member]
			row := "reply:" + root
			if answer := f.bobReply(t, thread.member, root, "First."); !namesInbox(answer, "alice") {
				t.Fatalf("bob's first reply did not name alice's Inbox: %#v", answer)
			}
			f.takeOut(t, dismiss, row, f.replyVersion(t, root))
			if answer := f.bobReply(t, thread.member, root, "Back again."); !namesInbox(answer, "alice") {
				t.Fatalf("bob's reply after alice's plain dismissal did not name her Inbox, which it brings the thread back to: %#v", answer)
			}
			f.takeOut(t, mute, row, f.replyVersion(t, root))
			if answer := f.bobReply(t, thread.member, root, "More on that."); namesInbox(answer, "alice") {
				t.Fatalf("bob's reply in the thread alice muted named her Inbox: %#v", answer)
			}
		})
	}
}

func TestWriteRecipientsDeduplicateMentionedRoleHolderAndSession(t *testing.T) {
	t.Parallel()
	f := newRecipientFixture(t)
	answer := audienceOf(t, f.request(t, http.MethodPost, "/api/v1/issues/"+f.issue+"/comments", map[string]any{
		"body":     "Both addresses name one receiver.",
		"mentions": []any{map[string]any{"target": "role:reviewer"}, map[string]any{"target": "session:recipient"}},
	}, false, uuid.NewString(), false))
	var role *model.WriteRecipient
	for index := range answer.Items {
		item := &answer.Items[index]
		if item.Kind == "session" && item.ID == "recipient" {
			t.Fatalf("role holder counted again as a session: %#v", answer)
		}
		if item.Kind == "role" && item.ID == "reviewer" {
			role = item
		}
	}
	if role == nil || len(role.Attempts) != 2 {
		t.Fatalf("deduplication lost recorded attempt facts: %#v", answer)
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
