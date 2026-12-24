package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/listenerwire"
)

const (
	stoppedAgent   = "stopped-1"
	stoppedNewest  = "stopped-2"
	handedOffRole  = "legion-test-test-1-planner"
	unstartedRole  = "legion-test-test-1-reviewer"
	unknownSession = "gone"
)

// hand-off subject it publishes it on (listenerwire.LegionHandoffSubject). While refuseSends is set
type stoppedAgentListener struct {
	*httptest.Server
	refuseSends        atomic.Bool
	storeSends         atomic.Bool
	notAnswering       atomic.Bool
	writesFalse        atomic.Bool
	rolesDown          atomic.Bool
	holderUnresponsive atomic.Bool
	publishAnswer      atomic.Int32
	roleHolder         atomic.Pointer[string]

	mu        sync.Mutex
	sends     []string
	publishes []map[string]any
	handoffs  []string
}

func newStoppedAgentListener(t *testing.T) *stoppedAgentListener {
	t.Helper()
	listener := &stoppedAgentListener{}
	listener.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasPrefix(r.URL.Path, "/v1/legion/"):
			t.Errorf("Dispatch asked the listener %s %s: it reads none of the listener's Legion routes", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		case r.Method == http.MethodGet && r.URL.Path == "/v1/sessions":
			_, _ = w.Write([]byte(`[]`))
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/registry/"):
			id := strings.TrimPrefix(r.URL.Path, "/v1/registry/")
			refusal := map[string]any{"error": contracts.NoLiveSession + " " + id, "state": "gone"}
			if id == stoppedAgent || id == stoppedNewest {
				listener.says(refusal, "handoff")
			}
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(refusal)
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/roles/") && listener.rolesDown.Load():
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"error":"service starting"}`))
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/roles/"):
			role := strings.TrimPrefix(r.URL.Path, "/v1/roles/")
			if holder := listener.roleHolder.Load(); holder != nil {
				state := "live"
				if listener.holderUnresponsive.Load() {
					state = "unresponsive"
				}
				_ = json.NewEncoder(w).Encode(map[string]any{
					"role": role, "holder": *holder, "holder_state": state, "title": "planner " + *holder,
					"capabilities": []string{"aside", "btw", "steer"},
				})
				return
			}
			refusal := map[string]any{"error": "no holder for role " + role, "reason": "unclaimed"}
			listener.says(refusal, "answering")
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(refusal)
		case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
			var input struct {
				TargetSession string `json:"target_session"`
			}
			if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
				t.Errorf("decode listener send: %v", err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			listener.mu.Lock()
			defer listener.mu.Unlock()
			listener.sends = append(listener.sends, input.TargetSession)
			count := len(listener.sends)
			if listener.refuseSends.Load() {
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"error":"no live session ` + input.TargetSession + `"}`))
				return
			}
			if listener.storeSends.Load() {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"event_id": "stored-" + strconv.Itoa(count), "recipient": input.TargetSession,
					"recipient_state": "gone", "state": "stopped",
				})
				return
			}
			listener.handoffs = append(listener.handoffs, listenerwire.LegionHandoffSubject("test", input.TargetSession))
			_ = json.NewEncoder(w).Encode(map[string]any{
				"event_id": "handed-off-" + strconv.Itoa(count), "recipient": input.TargetSession,
			})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/publish":
			var input map[string]any
			if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
				t.Errorf("decode listener publish: %v", err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			listener.mu.Lock()
			defer listener.mu.Unlock()
			listener.publishes = append(listener.publishes, input)
			count := len(listener.publishes)
			topic, _ := input["topic"].(string)
			switch {
			case listener.publishAnswer.Load() == http.StatusOK:
				_ = json.NewEncoder(w).Encode(map[string]any{
					"event_id": "delivered-" + strconv.Itoa(count), "topic": topic, "holder": "woken", "holder_state": "live",
				})
			case listener.publishAnswer.Load() == http.StatusNotFound:
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"error":"no holder for role ` + strings.TrimPrefix(topic, contracts.RoleTopicPrefix) +
					`","reason":"unclaimed","claim_revision":0}`))
			case topic == contracts.RoleTopicPrefix+handedOffRole && !listener.notAnswering.Load():
				listener.handoffs = append(listener.handoffs, listenerwire.LegionHandoffSubject("test", stoppedNewest))
				_ = json.NewEncoder(w).Encode(map[string]any{
					"event_id": "handed-off-" + strconv.Itoa(count), "topic": topic, "recipient": stoppedNewest,
				})
			default:
				w.WriteHeader(http.StatusAccepted)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"event_id": "kept-" + strconv.Itoa(count), "topic": topic, "kept": true,
					"kept_reason": "unclaimed", "kept_until": 1793003600000,
				})
			}
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"not found"}`))
		}
	}))
	testcleanup.Add(t, listener.Close)
	return listener
}

func (l *stoppedAgentListener) says(refusal map[string]any, field string) {
	switch {
	case !l.notAnswering.Load():
		refusal[field] = true
	case l.writesFalse.Load():
		refusal[field] = false
	}
}

func (l *stoppedAgentListener) sent() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string{}, l.sends...)
}

func (l *stoppedAgentListener) published() []map[string]any {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]map[string]any{}, l.publishes...)
}

func (l *stoppedAgentListener) handedOff() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string{}, l.handoffs...)
}

func requireHandedOffTo(t *testing.T, listener *stoppedAgentListener, sessionID string, count int) {
	t.Helper()
	subject := listenerwire.LegionHandoffSubject("test", sessionID)
	if got := listener.handedOff(); len(got) != count || slices.ContainsFunc(got, func(handed string) bool { return handed != subject }) {
		t.Fatalf("the listener handed off %v, want %d hand-offs on %s", got, count, subject)
	}
}

func assertHandedOff(t *testing.T, name string, message model.Message, sessionID string) {
	t.Helper()
	if got := message.Deliveries; len(got) != 1 || got[0].Attempt != 1 || got[0].State != "sent" ||
		got[0].SessionID != sessionID || got[0].Error != nil {
		t.Fatalf("%s: deliveries = %#v, want attempt 1 sent to %s", name, got, sessionID)
	}
}

func replyAs(t *testing.T, handler http.Handler, messageID, sessionID, body string) *httptest.ResponseRecorder {
	t.Helper()
	return bearerRequest(t, handler, http.MethodPost, "/api/v1/messages/"+messageID+"/reply", map[string]any{
		"actor": map[string]any{"kind": "session", "id": sessionID}, "attempt": 1, "body": body,
	})
}

func assertAnswered(t *testing.T, name string, response *httptest.ResponseRecorder, messageID string) {
	t.Helper()
	if response.Code != http.StatusCreated {
		t.Fatalf("%s: reply status=%d body=%s, want 201", name, response.Code, response.Body.String())
	}
	if reply := decodeBody[model.Message](t, response); reply.InReplyTo == nil || *reply.InReplyTo != messageID {
		t.Fatalf("%s: reply = %#v, want it in %s's thread", name, reply, messageID)
	}
}

// A message to a session whose read answers handoff true, on an issue and on the conversation
// page, is sent to that session in any mode and recorded sent there, the listener hands each to
// the session's daemon, nothing is published, and the session's reply, which its daemon posts,
// answers each. A session whose idle issue pod the daemon released is such a session too: the
// listener's read says which it hands off, and Dispatch reads nothing else of it.
func TestAMessageToASessionWhoseReadSaysHandoffIsSentThereAndTakesItsReply(t *testing.T) {
	t.Parallel()
	listener := newStoppedAgentListener(t)
	handler, _ := newTargetedMessageHandler(t, listener.URL)
	issue := createInteractionIssue(t, handler, "TEST", "Stopped agent", "before")

	onIssue := createIssueMessage(t, handler, issue.Key, map[string]any{
		"body": "Why did you pick this?", "target": "session:" + stoppedAgent, "delivery": "steer",
	}, "alice")
	assertHandedOff(t, "an issue message", onIssue, stoppedAgent)

	created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/agents/"+stoppedAgent+"/messages", map[string]any{
		"body": "And on the conversation page?", "delivery": "btw",
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("issue-less message: status=%d body=%s", created.Code, created.Body.String())
	}
	issueless := decodeBody[model.Message](t, created)
	if issueless.IssueKey != nil {
		t.Fatalf("conversation page message = %#v, want no issue", issueless)
	}
	assertHandedOff(t, "an issue-less message", issueless, stoppedAgent)

	if got := listener.sent(); len(got) != 2 || got[0] != stoppedAgent || got[1] != stoppedAgent {
		t.Fatalf("listener sends = %v, want both messages sent to %s", got, stoppedAgent)
	}
	requireHandedOffTo(t, listener, stoppedAgent, 2)
	if got := listener.published(); len(got) != 0 {
		t.Fatalf("listener publishes = %#v, want none", got)
	}

	assertAnswered(t, "the issue message", replyAs(t, handler, onIssue.ID, stoppedAgent, "Because of the spec."), onIssue.ID)
	assertAnswered(t, "the issue-less message", replyAs(t, handler, issueless.ID, stoppedAgent, "Same answer."), issueless.ID)
}

// A mention of a session whose read answers handoff true is sent to that session and recorded sent
// there, the listener hands it to the session's daemon, and the session's reply, which its daemon
// posts, answers it in the mentioning comment's thread.
func TestAMentionOfASessionWhoseReadSaysHandoffIsSentThereAndTakesItsReply(t *testing.T) {
	t.Parallel()
	listener := newStoppedAgentListener(t)
	handler, database := newTargetedMessageHandler(t, listener.URL)
	issue := createInteractionIssue(t, handler, "TEST", "Stopped mention", "before")

	sessionTarget := "session:" + stoppedAgent
	comment := decodeMentionedComment(t, postMentionedComment(t, handler, issue.Key, map[string]any{
		"body": "Can you explain this?", "delivery": "btw", "mentions": []map[string]any{{"target": sessionTarget}},
	}))
	settled := settledCommentDeliveries(t, database, comment.ID)
	if len(settled) != 1 || settled[0].State != model.DeliveryStateSent || settled[0].Attempt != 1 ||
		deref(settled[0].SessionID) != stoppedAgent || settled[0].Error != nil {
		t.Fatalf("the mention = %#v, want attempt 1 sent to %s", settled, stoppedAgent)
	}
	if row := commentAttemptRow(t, database, comment.ID, sessionTarget, 1); row != "sent///"+stoppedAgent {
		t.Fatalf("the mention's attempt row = %q, want sent to %s", row, stoppedAgent)
	}
	if got := listener.sent(); len(got) != 1 || got[0] != stoppedAgent {
		t.Fatalf("listener sends = %v, want the mention sent to %s", got, stoppedAgent)
	}
	requireHandedOffTo(t, listener, stoppedAgent, 1)
	if got := listener.published(); len(got) != 0 {
		t.Fatalf("listener publishes = %#v, want none", got)
	}

	answered := bearerRequest(t, handler, http.MethodPost, "/api/v1/comments/"+comment.ID+"/reply", map[string]any{
		"actor": map[string]any{"kind": "session", "id": stoppedAgent}, "attempt": 1, "target": sessionTarget,
		"body": "Answered by " + stoppedAgent + "'s daemon.",
	})
	if answered.Code != http.StatusCreated {
		t.Fatalf("%s's reply: status=%d body=%s", stoppedAgent, answered.Code, answered.Body.String())
	}
	if reply := decodeBody[model.Comment](t, answered); reply.ReplyTo == nil || *reply.ReplyTo != comment.ID {
		t.Fatalf("%s's reply = %#v, want it in the mentioning comment's thread", stoppedAgent, reply)
	}
}
<<<<<<< ours
||||||| base

// A session read and a role read whose 404s say no Legion daemon takes the send - leaving handoff
// and answering out, as a listener that predates them, an edge listener and one whose project does
// not answer do, or writing them false - get main's answer, and nothing is sent: a message to the
// session, whose answer is no live session, is queued by Dispatch itself on the session's own
// subject (queueForUnknownSession), a mention of the session fails with that answer, and a role
// message fails with the listener's no-holder answer. A comment's mention of a Legion role of its
// own issue is the one delivery published (keptForIssueRole): the listener keeps it for
// the role's first holder, a project that does not answer gets no hand-off, and the attempt reads
// queued with the kept copy's envelope. A mention of a role of another issue of the same project,
// or of another project, fails with the listener's no-holder answer and publishes nothing. A
// session whose read names no handoff while its project answers - one no daemon answers for - is
// answered the same way.
func TestALookupThatNamesNoDaemonGetsMainsAnswerAndNothingIsSentOrPublished(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name         string
		notAnswering bool
		writesFalse  bool
		session      string
		role         string
		messaged     bool
		kept         bool
	}{
		{name: "both fields left out", notAnswering: true, session: stoppedAgent, role: handedOffRole, messaged: true, kept: true},
		{name: "both fields written false", notAnswering: true, writesFalse: true, session: stoppedAgent, role: handedOffRole, messaged: true, kept: true},
		{name: "an unheld role, its answering field left out", notAnswering: true, session: unknownSession, role: unstartedRole, messaged: true, kept: true},
		{name: "a role of another issue of the same project", notAnswering: true, session: unknownSession, role: "legion-test-test-2-reviewer"},
		{name: "a role of another project", notAnswering: true, session: unknownSession, role: "legion-othr-othr-1-reviewer"},
		{name: "a session the read names no handoff for while its project answers", session: unknownSession},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			listener := newStoppedAgentListener(t)
			listener.notAnswering.Store(tc.notAnswering)
			listener.writesFalse.Store(tc.writesFalse)
			handler, database := newTargetedMessageHandler(t, listener.URL)
			issue := createInteractionIssue(t, handler, "TEST", "Unanswered", "before")

			queued := func(name string, message model.Message) {
				t.Helper()
				if got := message.Deliveries; len(got) != 1 || got[0].State != model.DeliveryStateQueued || got[0].SessionID != tc.session ||
					got[0].Error != nil || got[0].EnvelopeID == nil {
					t.Fatalf("%s: deliveries = %#v, want queued for %s by Dispatch, naming its envelope and no error", name, got, tc.session)
				}
			}
			queued("an issue message", createIssueMessage(t, handler, issue.Key, map[string]any{
				"body": "Anyone?", "target": "session:" + tc.session, "delivery": "btw",
			}, "alice"))
			created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/agents/"+tc.session+"/messages", map[string]any{
				"body": "Anyone here?", "delivery": "btw",
			}, "alice")
			if created.Code != http.StatusCreated {
				t.Fatalf("issue-less message: status=%d body=%s", created.Code, created.Body.String())
			}
			queued("an issue-less message", decodeBody[model.Message](t, created))

			sessionTarget, roleTarget := "session:"+tc.session, "role:"+tc.role
			want := map[string]string{sessionTarget: contracts.NoLiveSession + " " + tc.session}
			mentions := []map[string]any{{"target": sessionTarget}}
			if tc.role != "" {
				noHolder := "no holder for role " + tc.role
				if tc.messaged {
					roleMessage := createIssueMessage(t, handler, issue.Key, map[string]any{
						"body": "Who holds this?", "target": roleTarget, "delivery": "btw",
					}, "alice")
					if got := roleMessage.Deliveries; len(got) != 1 || got[0].State != model.DeliveryStateFailed || got[0].SessionID != "" ||
						deref(got[0].Error) != noHolder {
						t.Fatalf("a role message: deliveries = %#v, want failed %q with no session", got, noHolder)
					}
				}
				if !tc.kept {
					want[roleTarget] = noHolder
				}
				mentions = append(mentions, map[string]any{"target": roleTarget})
			}
			comment := decodeMentionedComment(t, postMentionedComment(t, handler, issue.Key, map[string]any{
				"body": "Mentioning nobody live.", "mentions": mentions,
			}))
			settled := settledCommentDeliveries(t, database, comment.ID)
			if len(settled) != len(mentions) {
				t.Fatalf("mention deliveries = %#v, want one per mention", settled)
			}
			for _, delivery := range settled {
				if delivery.Target == roleTarget && tc.kept {
					if delivery.State != model.DeliveryStateQueued || delivery.SessionID != nil || delivery.Error != nil ||
						delivery.EnvelopeID == nil || !strings.HasPrefix(*delivery.EnvelopeID, "kept-") {
						t.Fatalf("%s mention delivery = %#v, want queued for the role's first holder with the kept copy's envelope", delivery.Target, delivery)
					}
					continue
				}
				failure := want[delivery.Target]
				if delivery.State != model.DeliveryStateFailed || delivery.SessionID != nil || deref(delivery.Error) != failure {
					t.Fatalf("%s mention delivery = %#v (session %v, error %q), want failed %q with no session",
						delivery.Target, delivery, deref(delivery.SessionID), deref(delivery.Error), failure)
				}
				if row := commentAttemptRow(t, database, comment.ID, delivery.Target, 1); row != "failed/"+failure+"//" {
					t.Fatalf("%s mention attempt row = %q, want failed with no session", delivery.Target, row)
				}
			}

			published := listener.published()
			wantPublished := 0
			if tc.kept {
				wantPublished = 1
			}
			if len(published) != wantPublished {
				t.Fatalf("the listener took publishes %#v, want %d: the role mention alone", published, wantPublished)
			}
			if wantPublished == 1 {
				post, ok := published[0]["dispatch_post"].(map[string]any)
				if published[0]["topic"] != contracts.RoleTopicPrefix+tc.role || !ok || post["kind"] != "comment" || post["id"] != comment.ID {
					t.Fatalf("the role publish = %#v, want the comment for %s's first holder", published[0], tc.role)
				}
			}
			if sent, handed := listener.sent(), listener.handedOff(); len(sent) != 0 || len(handed) != 0 {
				t.Fatalf("the listener took sends %v and hand-offs %v, want none", sent, handed)
			}
		})
	}
}

// A session whose read said handoff true may still be handed to no daemon by the time it is sent
// to: the listener refuses the send, or, for a project that said it stopped answering after the
// read, only stores it for the stopped session. Either is the listener's own answer for the route,
// no live session: a message to the session, on an issue and on the conversation page, is queued by
// Dispatch itself on the session's own subject (queueForUnknownSession), and a mention of it fails
// with that answer and no session. Every try - a delivery tries again inside the take-over window,
// since no live session is what a take-over answers too - goes to that session, and nothing is
// published.
func TestASessionTheListenerHandsToNoDaemonAtTheSendGetsTheListenersAnswer(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		refuseSends bool
		storeSends  bool
	}{
		{name: "the listener refuses the send", refuseSends: true},
		{name: "the listener only stores the send", storeSends: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			listener := newStoppedAgentListener(t)
			listener.refuseSends.Store(tc.refuseSends)
			listener.storeSends.Store(tc.storeSends)
			handler, database := newTargetedMessageHandler(t, listener.URL)
			issue := createInteractionIssue(t, handler, "TEST", "Handed to nobody", "before")

			queued := func(name string, message model.Message) {
				t.Helper()
				if got := message.Deliveries; len(got) != 1 || got[0].State != model.DeliveryStateQueued || got[0].SessionID != stoppedAgent ||
					got[0].Error != nil || got[0].EnvelopeID == nil {
					t.Fatalf("%s: deliveries = %#v, want queued for %s by Dispatch, naming its envelope and no error", name, got, stoppedAgent)
				}
			}
			queued("an issue message", createIssueMessage(t, handler, issue.Key, map[string]any{
				"body": "Anyone?", "target": "session:" + stoppedAgent, "delivery": "btw",
			}, "alice"))
			created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/agents/"+stoppedAgent+"/messages", map[string]any{
				"body": "Anyone here?", "delivery": "btw",
			}, "alice")
			if created.Code != http.StatusCreated {
				t.Fatalf("issue-less message: status=%d body=%s", created.Code, created.Body.String())
			}
			queued("an issue-less message", decodeBody[model.Message](t, created))

			sessionTarget := "session:" + stoppedAgent
			failure := contracts.NoLiveSession + " " + stoppedAgent
			comment := decodeMentionedComment(t, postMentionedComment(t, handler, issue.Key, map[string]any{
				"body": "Mentioning a stopped agent.", "mentions": []map[string]any{{"target": sessionTarget}},
			}))
			settled := settledCommentDeliveries(t, database, comment.ID)
			if len(settled) != 1 || settled[0].State != model.DeliveryStateFailed || settled[0].SessionID != nil ||
				deref(settled[0].Error) != failure {
				t.Fatalf("the mention = %#v, want failed %q with no session", settled, failure)
			}
			if row := commentAttemptRow(t, database, comment.ID, sessionTarget, 1); row != "failed/"+failure+"//" {
				t.Fatalf("the mention's attempt row = %q, want failed with no session", row)
			}

			sent := listener.sent()
			if len(sent) < 3 || slices.ContainsFunc(sent, func(session string) bool { return session != stoppedAgent }) {
				t.Fatalf("listener sends = %v, want every try of the two messages and the mention sent to %s", sent, stoppedAgent)
			}
			if published, handed := listener.published(), listener.handedOff(); len(published) != 0 || len(handed) != 0 {
				t.Fatalf("the listener took publishes %#v and hand-offs %v, want none", published, handed)
			}
		})
	}
}
=======

// A session read and a role read whose 404s say no Legion daemon takes the send - leaving handoff
// and answering out, as a listener that predates them, an edge listener and one whose project does
// not answer do, or writing them false - get main's answer, and nothing is sent: a message to the
// session, whose answer is no live session, is queued by Dispatch itself on the session's own
// subject (queueForUnknownSession), a mention of the session fails with that answer, and a role
// message fails with the listener's no-holder answer. A comment's mention of a Legion role of its
// own issue is the one delivery published (keptForIssueRole): the listener keeps it for
// the role's first holder, a project that does not answer gets no hand-off, and the attempt reads
// queued with the kept copy's envelope. A mention of a role of another issue of the same project,
// or of another project, fails with the listener's no-holder answer and publishes nothing. A
// session whose read names no handoff while its project answers - one no daemon answers for - is
// answered the same way.
// If this test fails because it is brittle, delete it.
func TestALookupThatNamesNoDaemonGetsMainsAnswerAndNothingIsSentOrPublished(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name         string
		notAnswering bool
		writesFalse  bool
		session      string
		role         string
		messaged     bool
		kept         bool
	}{
		{name: "both fields left out", notAnswering: true, session: stoppedAgent, role: handedOffRole, messaged: true, kept: true},
		{name: "both fields written false", notAnswering: true, writesFalse: true, session: stoppedAgent, role: handedOffRole, messaged: true, kept: true},
		{name: "an unheld role, its answering field left out", notAnswering: true, session: unknownSession, role: unstartedRole, messaged: true, kept: true},
		{name: "a role of another issue of the same project", notAnswering: true, session: unknownSession, role: "legion-test-test-2-reviewer"},
		{name: "a role of another project", notAnswering: true, session: unknownSession, role: "legion-othr-othr-1-reviewer"},
		{name: "a session the read names no handoff for while its project answers", session: unknownSession},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			listener := newStoppedAgentListener(t)
			listener.notAnswering.Store(tc.notAnswering)
			listener.writesFalse.Store(tc.writesFalse)
			handler, database := newTargetedMessageHandler(t, listener.URL)
			issue := createInteractionIssue(t, handler, "TEST", "Unanswered", "before")

			queued := func(name string, message model.Message) {
				t.Helper()
				if got := message.Deliveries; len(got) != 1 || got[0].State != model.DeliveryStateQueued || got[0].SessionID != tc.session ||
					got[0].Error != nil || got[0].EnvelopeID == nil {
					t.Fatalf("%s: deliveries = %#v, want queued for %s by Dispatch, naming its envelope and no error", name, got, tc.session)
				}
			}
			queued("an issue message", createIssueMessage(t, handler, issue.Key, map[string]any{
				"body": "Anyone?", "target": "session:" + tc.session, "delivery": "btw",
			}, "alice"))
			created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/agents/"+tc.session+"/messages", map[string]any{
				"body": "Anyone here?", "delivery": "btw",
			}, "alice")
			if created.Code != http.StatusCreated {
				t.Fatalf("issue-less message: status=%d body=%s", created.Code, created.Body.String())
			}
			queued("an issue-less message", decodeBody[model.Message](t, created))

			sessionTarget, roleTarget := "session:"+tc.session, "role:"+tc.role
			want := map[string]string{sessionTarget: contracts.NoLiveSession + " " + tc.session}
			mentions := []map[string]any{{"target": sessionTarget}}
			if tc.role != "" {
				noHolder := "no holder for role " + tc.role
				if tc.messaged {
					roleMessage := createIssueMessage(t, handler, issue.Key, map[string]any{
						"body": "Who holds this?", "target": roleTarget, "delivery": "btw",
					}, "alice")
					if got := roleMessage.Deliveries; len(got) != 1 || got[0].State != model.DeliveryStateFailed || got[0].SessionID != "" ||
						deref(got[0].Error) != noHolder {
						t.Fatalf("a role message: deliveries = %#v, want failed %q with no session", got, noHolder)
					}
				}
				if !tc.kept {
					want[roleTarget] = noHolder
				}
				mentions = append(mentions, map[string]any{"target": roleTarget})
			}
			comment := decodeMentionedComment(t, postMentionedComment(t, handler, issue.Key, map[string]any{
				"body": "Mentioning nobody live.", "mentions": mentions,
			}))
			settled := settledCommentDeliveries(t, database, comment.ID)
			if len(settled) != len(mentions) {
				t.Fatalf("mention deliveries = %#v, want one per mention", settled)
			}
			for _, delivery := range settled {
				if delivery.Target == roleTarget && tc.kept {
					if delivery.State != model.DeliveryStateQueued || delivery.SessionID != nil || delivery.Error != nil ||
						delivery.EnvelopeID == nil || !strings.HasPrefix(*delivery.EnvelopeID, "kept-") {
						t.Fatalf("%s mention delivery = %#v, want queued for the role's first holder with the kept copy's envelope", delivery.Target, delivery)
					}
					continue
				}
				failure := want[delivery.Target]
				if delivery.State != model.DeliveryStateFailed || delivery.SessionID != nil || deref(delivery.Error) != failure {
					t.Fatalf("%s mention delivery = %#v (session %v, error %q), want failed %q with no session",
						delivery.Target, delivery, deref(delivery.SessionID), deref(delivery.Error), failure)
				}
				if row := commentAttemptRow(t, database, comment.ID, delivery.Target, 1); row != "failed/"+failure+"//" {
					t.Fatalf("%s mention attempt row = %q, want failed with no session", delivery.Target, row)
				}
			}

			published := listener.published()
			wantPublished := 0
			if tc.kept {
				wantPublished = 1
			}
			if len(published) != wantPublished {
				t.Fatalf("the listener took publishes %#v, want %d: the role mention alone", published, wantPublished)
			}
			if wantPublished == 1 {
				post, ok := published[0]["dispatch_post"].(map[string]any)
				if published[0]["topic"] != contracts.RoleTopicPrefix+tc.role || !ok || post["kind"] != "comment" || post["id"] != comment.ID {
					t.Fatalf("the role publish = %#v, want the comment for %s's first holder", published[0], tc.role)
				}
			}
			if sent, handed := listener.sent(), listener.handedOff(); len(sent) != 0 || len(handed) != 0 {
				t.Fatalf("the listener took sends %v and hand-offs %v, want none", sent, handed)
			}
		})
	}
}

// A session whose read said handoff true may still be handed to no daemon by the time it is sent
// to: the listener refuses the send, or, for a project that said it stopped answering after the
// read, only stores it for the stopped session. Either is the listener's own answer for the route,
// no live session: a message to the session, on an issue and on the conversation page, is queued by
// Dispatch itself on the session's own subject (queueForUnknownSession), and a mention of it fails
// with that answer and no session. Every try - a delivery tries again inside the take-over window,
// since no live session is what a take-over answers too - goes to that session, and nothing is
// published.
// If this test fails because it is brittle, delete it.
func TestASessionTheListenerHandsToNoDaemonAtTheSendGetsTheListenersAnswer(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		refuseSends bool
		storeSends  bool
	}{
		{name: "the listener refuses the send", refuseSends: true},
		{name: "the listener only stores the send", storeSends: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			listener := newStoppedAgentListener(t)
			listener.refuseSends.Store(tc.refuseSends)
			listener.storeSends.Store(tc.storeSends)
			handler, database := newTargetedMessageHandler(t, listener.URL)
			issue := createInteractionIssue(t, handler, "TEST", "Handed to nobody", "before")

			queued := func(name string, message model.Message) {
				t.Helper()
				if got := message.Deliveries; len(got) != 1 || got[0].State != model.DeliveryStateQueued || got[0].SessionID != stoppedAgent ||
					got[0].Error != nil || got[0].EnvelopeID == nil {
					t.Fatalf("%s: deliveries = %#v, want queued for %s by Dispatch, naming its envelope and no error", name, got, stoppedAgent)
				}
			}
			queued("an issue message", createIssueMessage(t, handler, issue.Key, map[string]any{
				"body": "Anyone?", "target": "session:" + stoppedAgent, "delivery": "btw",
			}, "alice"))
			created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/agents/"+stoppedAgent+"/messages", map[string]any{
				"body": "Anyone here?", "delivery": "btw",
			}, "alice")
			if created.Code != http.StatusCreated {
				t.Fatalf("issue-less message: status=%d body=%s", created.Code, created.Body.String())
			}
			queued("an issue-less message", decodeBody[model.Message](t, created))

			sessionTarget := "session:" + stoppedAgent
			failure := contracts.NoLiveSession + " " + stoppedAgent
			comment := decodeMentionedComment(t, postMentionedComment(t, handler, issue.Key, map[string]any{
				"body": "Mentioning a stopped agent.", "mentions": []map[string]any{{"target": sessionTarget}},
			}))
			settled := settledCommentDeliveries(t, database, comment.ID)
			if len(settled) != 1 || settled[0].State != model.DeliveryStateFailed || settled[0].SessionID != nil ||
				deref(settled[0].Error) != failure {
				t.Fatalf("the mention = %#v, want failed %q with no session", settled, failure)
			}
			if row := commentAttemptRow(t, database, comment.ID, sessionTarget, 1); row != "failed/"+failure+"//" {
				t.Fatalf("the mention's attempt row = %q, want failed with no session", row)
			}

			sent := listener.sent()
			if len(sent) < 3 || slices.ContainsFunc(sent, func(session string) bool { return session != stoppedAgent }) {
				t.Fatalf("listener sends = %v, want every try of the two messages and the mention sent to %s", sent, stoppedAgent)
			}
			if published, handed := listener.published(), listener.handedOff(); len(published) != 0 || len(handed) != 0 {
				t.Fatalf("the listener took publishes %#v and hand-offs %v, want none", published, handed)
			}
		})
	}
}
>>>>>>> theirs
