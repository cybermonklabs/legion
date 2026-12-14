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
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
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
	requests := storetest.Request(t, f.db)
	documents := docs.New(docs.Deps{Store: f.db, Request: requests, Events: f.broker, Origins: text.NewOrigins("https://dispatch.example"), Settle: 20 * time.Millisecond})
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
		Store: requests, System: f.db, Docs: documents, Events: f.broker, Identity: identity.HeaderIdentity{People: people},
		AgentTokens: tokens, ServerURL: "https://dispatch.example", EnvoyURL: listener.URL,
		EnvoyAccountTokenFile:  listenerToken,
		ListenerTakeoverWindow: time.Millisecond,
		ResolveWriteDestinations: func(ctx context.Context, system *store.Store, ids []int64) ([]model.WriteEventDestinations, error) {
			f.mu.Lock()
			before := f.beforeResolve
			f.beforeResolve = nil
			f.mu.Unlock()
			if before != nil {
				before()
			}
			return outbox.SelectWriteDestinations(ctx, outbox.Deps{Store: system}, ids)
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

// Each row drives the real v1 or v2 handler and then lets the publisher process the events.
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

// A receiver of a private project whose sight rests on an expired listener record is left out of
// the write answer, and the answer reads an unknown audience. Each row drives the real selector
// (newRecipientFixture's ResolveWriteDestinations, with the nil refresh production passes) on RECIP
// made private by its owner alice, after the backfill Dispatch runs at start
// (access.FillSessionProjects), so alice, an open viewer, sees a session by its listener record
// (access.SessionClause). The issue is routed to the receiver, which is tied to alice, who sees
// RECIP, so its sight rests on a list: the listener record's while it has not expired, else its
// recorded token list (access.SessionSeesProjectClause). The fixture's listener lists no interest
// and the comment names no mention, so the route is the receiver's one way into the answer. The
// record is written right before the selector runs (beforeResolve), since the write can refresh it
// itself. Rows A and B hold an expired record, in both directions; row C holds a fresh one, and
// reads the receiver named and the audience known.
func TestWriteRecipientsKeepAnExpiredListenerListUnread(t *testing.T) {
	t.Parallel()
	const receiver = "sight-receiver"
	for _, row := range []struct {
		name              string
		tokenList, listed []string
		expired, routed   bool
		why               string
	}{
		{"A_expired_record_lists_RECIP_and_the_token_does_not", []string{}, []string{"RECIP"}, true, false,
			"its token list does not name RECIP and its expired listener record does, so its sight rests on a list nobody read"},
		{"B_expired_record_does_not_list_RECIP_and_the_token_does", []string{"RECIP"}, []string{}, true, false,
			"its token list names RECIP and its expired listener record does not, so its sight rests on a list nobody read"},
		{"C_fresh_record_lists_RECIP_and_the_token_does_not", []string{}, []string{"RECIP"}, false, true,
			"its listener record has not expired and names RECIP"},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newRecipientFixture(t)
			ctx := t.Context()
			if err := pgx.BeginFunc(ctx, f.db.Pool, func(tx pgx.Tx) error {
				_, _, err := access.FillSessionProjects(ctx, tx)
				return err
			}); err != nil {
				t.Fatalf("row %s: fill the sessions' projects: %v", row.name, err)
			}
			// RECIP's default assignee, alice, owns it, and switches it as the owner's command does.
			if err := access.WriteWithBucket(ctx, f.db.Pool.Begin, access.NoBucket(), func(tx pgx.Tx, bucket *access.BucketWrite) error {
				_, _, err := access.SetVisibility(ctx, tx, bucket, f.broker, "RECIP", model.ProjectPrivate, model.Actor{Kind: "user", ID: "alice"})
				return err
			}); err != nil {
				t.Fatalf("row %s: make RECIP private: %v", row.name, err)
			}
			if err := access.TieSession(ctx, f.db.Pool, receiver, "alice"); err != nil {
				t.Fatalf("row %s: tie %s to alice: %v", row.name, receiver, err)
			}
			if err := access.RecordTokenProjects(ctx, f.db.Pool, receiver, row.tokenList, time.Now().Add(time.Hour)); err != nil {
				t.Fatalf("row %s: record %s's token list %v: %v", row.name, receiver, row.tokenList, err)
			}
			if _, err := f.db.Pool.Exec(ctx, `update issues set route = $2 where key = $1`, f.issue, "session:"+receiver); err != nil {
				t.Fatalf("row %s: route %s to %s: %v", row.name, f.issue, receiver, err)
			}
			f.mu.Lock()
			f.beforeResolve = func() {
				if _, err := f.db.Pool.Exec(ctx, `
					insert into route_roster (answered, sessions, sent_at, expires_at)
					values (true, jsonb_build_array(jsonb_build_object('session_id', $1::text, 'projects', to_jsonb($2::text[]))),
						now() - interval '1 hour', case when $3::boolean then now() - interval '1 minute' else now() + interval '1 hour' end)
					on conflict (id) do update
					set answered = excluded.answered, sessions = excluded.sessions, sent_at = excluded.sent_at, expires_at = excluded.expires_at
				`, receiver, row.listed, row.expired); err != nil {
					t.Errorf("row %s: store the listener record listing %v for %s: %v", row.name, row.listed, receiver, err)
				}
			}
			f.mu.Unlock()
			answer := audienceOf(t, f.request(t, http.MethodPost, "/api/v1/issues/"+f.issue+"/comments", map[string]any{"body": "A plain comment on a private issue."}, false, uuid.NewString(), false))
			f.mu.Lock()
			resolved := f.beforeResolve == nil
			f.mu.Unlock()
			if !resolved {
				t.Fatalf("row %s: the write answer never ran the selector, so %s's listener record was never stored: %#v", row.name, receiver, answer)
			}
			named := slices.ContainsFunc(answer.Items, func(item model.WriteRecipient) bool {
				if (item.Kind == "session" && item.ID == receiver) || (item.SessionID != nil && *item.SessionID == receiver) {
					return true
				}
				return slices.ContainsFunc(item.Attempts, func(attempt model.WriteRecipientAttempt) bool {
					return attempt.Target == "session:"+receiver || (attempt.SessionID != nil && *attempt.SessionID == receiver)
				})
			})
			routed := slices.ContainsFunc(answer.Items, func(item model.WriteRecipient) bool {
				return item.Kind == "session" && item.ID == receiver && item.State == "routed"
			})
			if answer.Known != row.routed {
				t.Errorf("row %s, receiver %s: write_recipients.known is %v, want %v, since %s: %#v", row.name, receiver, answer.Known, row.routed, row.why, answer)
			}
			if row.routed && !routed {
				t.Errorf("row %s, receiver %s: no item names it routed, want one that does, since %s: %#v", row.name, receiver, row.why, answer)
			}
			if !row.routed && named {
				t.Errorf("row %s, receiver %s: the answer names it, want it in no item, attempt or role holder, since %s: %#v", row.name, receiver, row.why, answer)
			}
		})
	}
}

// Each source supplies its recipient without a route or listener subscription. Once the viewer
// loses RECIP, it may read no event of the write, so every row's replay keeps no event id, leaves
// its recipient out and reads unknown: the session rows' recipient, which the session rule hides
// too, and the person rows' alice, whom PersonClause's open arm still passes, since only those
// events reached her. The baseline names the recorded recipient alone, so under the request-pool
// control the replay has no recipient to leave out and fails on known.
func TestWriteRecipientsReplayReadsCompleteRecordedSources(t *testing.T) {
	t.Parallel()
	const viewer = "recorded-viewer@example.com"
	for _, row := range []struct {
		name, event, kind, recipient string
	}{
		{"comment_attempt_session_hidden_after_project_loss", "comment.delivery", "session", "recipient"},
		{"message_attempt_session_hidden_after_project_loss", "message.delivery", "session", "recipient"},
		{"asked_of_person_still_visible_to_full_member", "ask.edited", "person", "alice"},
		{"inbox_person_still_visible_to_full_member", "ask.answered", "person", "alice"},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newRecipientFixture(t)
			ctx := t.Context()
			if err := pgx.BeginFunc(ctx, f.db.Pool, func(tx pgx.Tx) error {
				_, _, err := access.FillSessionProjects(ctx, tx)
				return err
			}); err != nil {
				t.Fatalf("row %s, recipient %s: fill session projects: %v", row.name, row.recipient, err)
			}
			if _, err := f.db.Pool.Exec(ctx, `
				insert into people (email, member_kind, signed_in_at) values ($1, 'full', now());
			`, viewer); err != nil {
				t.Fatalf("row %s, recipient %s: register the full-member viewer: %v", row.name, row.recipient, err)
			}
			if _, err := f.db.Pool.Exec(ctx, `update issues set route = null where key = $1`, f.issue); err != nil {
				t.Fatalf("row %s, recipient %s: remove the independent route: %v", row.name, row.recipient, err)
			}
			if _, err := f.db.Pool.Exec(ctx, `
				insert into session_projects (session_id, project_key) values ('recipient', 'RECIP') on conflict do nothing
			`); err != nil {
				t.Fatalf("row %s, recipient %s: record recipient's act in RECIP: %v", row.name, row.recipient, err)
			}
			if err := access.RecordTokenProjects(ctx, f.db.Pool, "recipient", []string{"RECIP"}, time.Now().Add(time.Hour)); err != nil {
				t.Fatalf("row %s, recipient %s: record the delivery session's private-project list: %v", row.name, row.recipient, err)
			}
			accessPath := "/api/v1/projects/RECIP/access/people/" + viewer
			listed := f.request(t, http.MethodPut, accessPath, nil, false, "", false)
			if listed.Code != http.StatusOK {
				t.Fatalf("row %s, recipient %s: list the viewer on RECIP: %d %s", row.name, row.recipient, listed.Code, listed.Body)
			}
			if err := access.WriteWithBucket(ctx, f.db.Pool.Begin, access.NoBucket(), func(tx pgx.Tx, bucket *access.BucketWrite) error {
				_, _, err := access.SetVisibility(ctx, tx, bucket, f.broker, "RECIP", model.ProjectPrivate, model.Actor{Kind: "user", ID: "alice"})
				return err
			}); err != nil {
				t.Fatalf("row %s, recipient %s: make RECIP private: %v", row.name, row.recipient, err)
			}
			recipientSeen := func(want bool) {
				t.Helper()
				sight, err := access.ResolveCaller(ctx, f.db.Pool, model.Actor{Kind: "user", ID: viewer, Credential: &model.Credential{}})
				if err != nil {
					t.Fatalf("row %s, recipient %s: resolve the viewer: %v", row.name, row.recipient, err)
				}
				if !sight.AnyPrivate || !sight.Open {
					t.Fatalf("row %s, recipient %s: want an open full-member viewer while RECIP is private, got %#v", row.name, row.recipient, sight)
				}
				clause := access.PersonClause("$1::text", "$2")
				if row.kind == "session" {
					// This is the session rule hiddenDeliverySessionsOfAnswer uses.
					clause = access.SessionClause("$1::text", "$2")
				}
				var seen bool
				if err := f.db.Pool.QueryRow(ctx, "select "+clause, row.recipient, access.VisibilityArgument(sight)).Scan(&seen); err != nil {
					t.Fatalf("row %s, recipient %s: judge the recipient with the mask's rule: %v", row.name, row.recipient, err)
				}
				if seen != want {
					t.Fatalf("row %s, recipient %s: the mask's visibility rule passes it = %v, want %v", row.name, row.recipient, seen, want)
				}
			}
			recipientSeen(true)
			method := http.MethodPost
			path := "/api/v1/comments/" + f.mentioned + "/deliveries"
			body := map[string]any{"delivery": "steer"}
			itemID := f.mentioned
			switch row.event {
			case "message.delivery":
				created := f.write(t, "/api/v1/issues/"+f.issue+"/messages", map[string]any{
					"body": "A recorded targeted message.", "target": "session:recipient", "delivery": "btw",
				}, false)
				itemID = created["id"].(string)
				path = "/api/v1/messages/" + itemID + "/deliveries"
			case "ask.edited":
				method, path = http.MethodPatch, "/api/v1/asks/"+f.ask
				body = map[string]any{"question": "Which recorded person receives this edit?"}
				itemID = f.ask
			case "ask.answered":
				path = "/api/v1/asks/" + f.ask + "/answer"
				body = map[string]any{"text": "The recorded Inbox person receives this answer.", "expected_edited_at": nil}
				itemID = f.ask
			}
			key := uuid.NewString()
			submit := func() *httptest.ResponseRecorder {
				return f.request(t, method, path, body, false, key, true, viewer)
			}
			readAudience := func(response *httptest.ResponseRecorder) model.WriteRecipients {
				t.Helper()
				var answer struct {
					Recipients *model.WriteRecipients `json:"write_recipients"`
				}
				if response.Code < 200 || response.Code >= 300 || json.Unmarshal(response.Body.Bytes(), &answer) != nil || answer.Recipients == nil {
					t.Fatalf("row %s, recipient %s: want a successful answer with write_recipients, got %d %s", row.name, row.recipient, response.Code, response.Body)
				}
				return *answer.Recipients
			}
			namesRecipient := func(items []model.WriteRecipient) bool {
				return slices.ContainsFunc(items, func(item model.WriteRecipient) bool {
					if item.ID == row.recipient || (item.SessionID != nil && *item.SessionID == row.recipient) {
						return true
					}
					return slices.ContainsFunc(item.Attempts, func(attempt model.WriteRecipientAttempt) bool {
						return attempt.Target == "session:"+row.recipient || attempt.Target == "role:"+row.recipient ||
							(attempt.SessionID != nil && *attempt.SessionID == row.recipient)
					})
				})
			}
			withoutAudience := func(raw []byte) []byte {
				t.Helper()
				decoder := json.NewDecoder(bytes.NewReader(raw))
				if token, err := decoder.Token(); err != nil || token != json.Delim('{') {
					t.Fatalf("row %s, recipient %s: want a kept JSON object, got %s", row.name, row.recipient, raw)
				}
				for decoder.More() {
					member, err := decoder.Token()
					var value json.RawMessage
					if err != nil || decoder.Decode(&value) != nil {
						t.Fatalf("row %s, recipient %s: want decodable kept members, got %s", row.name, row.recipient, raw)
					}
					if member == "write_recipients" {
						end := int(decoder.InputOffset())
						return slices.Concat(raw[:end-len(value)], []byte("null"), raw[end:])
					}
				}
				t.Fatalf("row %s, recipient %s: want a kept write_recipients member, got %s", row.name, row.recipient, raw)
				return nil
			}
			firstResponse := submit()
			first := readAudience(firstResponse)
			if !first.Known {
				t.Fatalf("row %s, recipient %s: baseline known = false, want true: %#v", row.name, row.recipient, first)
			}
			if len(first.Items) != 1 || first.Items[0].Kind != row.kind || first.Items[0].ID != row.recipient {
				t.Fatalf("row %s, recipient %s: baseline must name only this %s from its recorded source: %#v", row.name, row.recipient, row.kind, first)
			}
			if row.kind == "session" && (first.Items[0].State != "attempted" || len(first.Items[0].Attempts) != 1 ||
				first.Items[0].Attempts[0].ItemID != itemID || first.Items[0].Attempts[0].Target != "session:"+row.recipient) {
				t.Fatalf("row %s, recipient %s: baseline must name its recorded attempt on %s: %#v", row.name, row.recipient, itemID, first)
			}
			selected, err := outbox.SelectWriteDestinations(ctx, outbox.Deps{Store: f.db}, first.EventIDs)
			if err != nil || len(selected) != 1 || selected[0].Event.Type != row.event {
				t.Fatalf("row %s, recipient %s: want just its %s event, got %#v (%v)", row.name, row.recipient, row.event, selected, err)
			}
			if namesRecipient(selected[0].Items) {
				t.Fatalf("row %s, recipient %s: want no independent selector recipient, got %#v", row.name, row.recipient, selected[0].Items)
			}
			f.mu.Lock()
			interests := len(f.interests)
			f.mu.Unlock()
			if interests != 0 {
				t.Fatalf("row %s, recipient %s: want no independent listener subscription, got %d", row.name, row.recipient, interests)
			}
			var stored []byte
			if err := f.db.Pool.QueryRow(ctx, `select response from request_keys where login = $1 and idempotency_key = $2`, viewer, key).Scan(&stored); err != nil {
				t.Fatalf("row %s, recipient %s: read the kept answer: %v", row.name, row.recipient, err)
			}
			if !bytes.Equal(stored, firstResponse.Body.Bytes()) {
				t.Fatalf("row %s, recipient %s: want the populated baseline kept byte for byte", row.name, row.recipient)
			}
			removed := f.request(t, http.MethodDelete, accessPath, nil, false, "", false)
			if removed.Code != http.StatusOK {
				t.Fatalf("row %s, recipient %s: remove the viewer from RECIP: %d %s", row.name, row.recipient, removed.Code, removed.Body)
			}
			hidden := f.request(t, http.MethodGet, "/api/v1/issues/"+f.issue, nil, false, "", false, viewer)
			if hidden.Code != http.StatusNotFound {
				t.Fatalf("row %s, recipient %s: want the viewer's private issue hidden after removal, got %d %s", row.name, row.recipient, hidden.Code, hidden.Body)
			}
			// The mask's recipient rule still passes alice to the full-member viewer and no longer passes
			// the session; the events decide the answer below.
			recipientSeen(row.kind == "person")
			replayResponse := submit()
			replay := readAudience(replayResponse)
			if replayResponse.Code != firstResponse.Code || replayResponse.Header().Get(contracts.IdempotencyReplayedHeader) != "?1" {
				t.Fatalf("row %s, recipient %s: want the kept %d answer replayed, got %d %s", row.name, row.recipient, firstResponse.Code, replayResponse.Code, replayResponse.Body)
			}
			if !bytes.Equal(withoutAudience(firstResponse.Body.Bytes()), withoutAudience(replayResponse.Body.Bytes())) {
				t.Fatalf("row %s, recipient %s: want every kept byte outside write_recipients unchanged:\nfirst %s\nreplay %s", row.name, row.recipient, firstResponse.Body, replayResponse.Body)
			}
			if replay.EventIDs == nil || len(replay.EventIDs) != 0 {
				t.Fatalf("row %s, recipient %s: want no recorded event id of %v left once the viewer may read none, got %v", row.name, row.recipient, first.EventIDs, replay.EventIDs)
			}
			if replay.Known {
				t.Errorf("row %s, recipient %s: replay known = true, want false once every event of the write is unreadable: %#v", row.name, row.recipient, replay)
			}
			if namesRecipient(replay.Items) {
				t.Errorf("row %s, recipient %s: replay names it, want it in no item, attempt or holder once every event that reached it is unreadable: %#v", row.name, row.recipient, replay)
			}
			var kept []byte
			if err := f.db.Pool.QueryRow(ctx, `select response from request_keys where login = $1 and idempotency_key = $2`, viewer, key).Scan(&kept); err != nil {
				t.Fatalf("row %s, recipient %s: read the key after replay: %v", row.name, row.recipient, err)
			}
			if !bytes.Equal(stored, kept) {
				t.Errorf("row %s, recipient %s: want the key's stored answer unchanged by replay", row.name, row.recipient)
			}
		})
	}
}
