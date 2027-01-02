//go:build testhooks

package rest_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/subjectnames/subjectnamestest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	unknownSession = "gone"
)

// A message to a session whose read answers handoff true, on an issue and on the conversation
// page, is sent to that session in any mode and recorded sent there, the listener hands each to
// the session's daemon, nothing is published, and the session's reply, which its daemon posts,
// answers each. A session whose idle issue pod the daemon released is such a session too: the
// listener's read says which it hands off, and Dispatch reads nothing else of it.
// The held API clock prevents the one-second response timer from firing before message creates
// return the settled outcome; this test inspects that outcome, not the response bound.
func TestAMessageToASessionWhoseReadSaysHandoffIsSentThereAndTakesItsReply(t *testing.T) {
	t.Parallel()
	listener := apitest.NewStoppedAgentListener(t)
	handler, _ := testserver.NewTargetedMessageHandlerOn(t, listener.URL, clocktest.Held())
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Stopped agent", "before")

	onIssue := apitest.CreateIssueMessageWhileClockHeld(t, handler, issue.Key, map[string]any{
		"body": "Why did you pick this?", "target": "session:" + apitest.StoppedAgent, "delivery": "steer",
	}, "alice")
	apitest.AssertHandedOff(t, "an issue message", onIssue, apitest.StoppedAgent)

	created := apitest.AnswerWhileClockHeld(t, "the conversation page message's create to answer", func() *httptest.ResponseRecorder {
		return apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/agents/"+apitest.StoppedAgent+"/messages", map[string]any{
			"body": "And on the conversation page?", "delivery": "btw",
		}, "alice")
	})
	if created.Code != http.StatusCreated {
		t.Fatalf("issue-less message: status=%d body=%s", created.Code, created.Body.String())
	}
	issueless := apitest.DecodeBody[model.Message](t, created)
	if issueless.IssueKey != nil {
		t.Fatalf("conversation page message = %#v, want no issue", issueless)
	}
	apitest.AssertHandedOff(t, "an issue-less message", issueless, apitest.StoppedAgent)

	if got := listener.Sent(); len(got) != 2 || got[0] != apitest.StoppedAgent || got[1] != apitest.StoppedAgent {
		t.Fatalf("listener sends = %v, want both messages sent to %s", got, apitest.StoppedAgent)
	}
	apitest.RequireHandedOffTo(t, listener, apitest.StoppedAgent, 2)
	if got := listener.Published(); len(got) != 0 {
		t.Fatalf("listener publishes = %#v, want none", got)
	}

	apitest.AssertAnswered(t, "the issue message", apitest.ReplyAs(t, handler, onIssue.ID, apitest.StoppedAgent, "Because of the spec."), onIssue.ID)
	apitest.AssertAnswered(t, "the issue-less message", apitest.ReplyAs(t, handler, issueless.ID, apitest.StoppedAgent, "Same answer."), issueless.ID)
}

// A mention of a session whose read answers handoff true is sent to that session and recorded sent
// there, the listener hands it to the session's daemon, and the session's reply, which its daemon
// posts, answers it in the mentioning comment's thread.
func TestAMentionOfASessionWhoseReadSaysHandoffIsSentThereAndTakesItsReply(t *testing.T) {
	t.Parallel()
	listener := apitest.NewStoppedAgentListener(t)
	handler, database := testserver.NewTargetedMessageHandler(t, listener.URL)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Stopped mention", "before")

	sessionTarget := "session:" + apitest.StoppedAgent
	comment := apitest.DecodeMentionedComment(t, apitest.PostMentionedComment(t, handler, issue.Key, map[string]any{
		"body": "Can you explain this?", "delivery": "btw", "mentions": []map[string]any{{"target": sessionTarget}},
	}))
	settled := testserver.SettledCommentDeliveries(t, database, comment.ID)
	if len(settled) != 1 || settled[0].State != model.DeliveryStateSent || settled[0].Attempt != 1 ||
		core.DerefForTest(settled[0].SessionID) != apitest.StoppedAgent || settled[0].Error != nil {
		t.Fatalf("the mention = %#v, want attempt 1 sent to %s", settled, apitest.StoppedAgent)
	}
	if row := apitest.CommentAttemptRow(t, database, comment.ID, sessionTarget, 1); row != "sent///"+apitest.StoppedAgent {
		t.Fatalf("the mention's attempt row = %q, want sent to %s", row, apitest.StoppedAgent)
	}
	if got := listener.Sent(); len(got) != 1 || got[0] != apitest.StoppedAgent {
		t.Fatalf("listener sends = %v, want the mention sent to %s", got, apitest.StoppedAgent)
	}
	apitest.RequireHandedOffTo(t, listener, apitest.StoppedAgent, 1)
	if got := listener.Published(); len(got) != 0 {
		t.Fatalf("listener publishes = %#v, want none", got)
	}

	answered := apitest.BearerRequest(t, handler, http.MethodPost, "/api/v1/comments/"+comment.ID+"/reply", map[string]any{
		"actor": map[string]any{"kind": "session", "id": apitest.StoppedAgent}, "attempt": 1, "target": sessionTarget,
		"body": "Answered by " + apitest.StoppedAgent + "'s daemon.",
	})
	if answered.Code != http.StatusCreated {
		t.Fatalf("%s's reply: status=%d body=%s", apitest.StoppedAgent, answered.Code, answered.Body.String())
	}
	if reply := apitest.DecodeBody[model.Comment](t, answered); reply.ReplyTo == nil || *reply.ReplyTo != comment.ID {
		t.Fatalf("%s's reply = %#v, want it in the mentioning comment's thread", apitest.StoppedAgent, reply)
	}
}

// A session read and a role read whose 404s say no Legion daemon takes the send - leaving handoff
// and answering out, as a listener that predates them, an edge listener and one whose project does
// not answer do, or writing them false - get main's answer, and nothing is sent: a message to the
// session, whose answer is no live session, is queued by Dispatch itself on the session's own
// subject (queueForUnknownSession), a mention of the session fails with that answer, and a role
// message waits for a holder with the listener's no-holder answer and fails with it once its send
// window ends. A comment's mention of a Legion role of its own issue is the one delivery published
// (keptForIssueRole): the listener keeps it for the role's first holder, a project that does not
// answer gets no hand-off, and the attempt reads queued with the kept copy's envelope. A mention of
// a role of another issue of the same project, or of another project, waits the same way, fails
// with the listener's no-holder answer and publishes nothing. A session whose read names no
// handoff while its project answers - one no daemon answers for - is answered the same way.
// The held API clock prevents the one-second response timer from firing before message creates
// return the settled outcome; this test inspects that outcome, not the response bound.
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
		{name: "both fields left out", notAnswering: true, session: apitest.StoppedAgent, role: apitest.HandedOffRole, messaged: true, kept: true},
		{name: "both fields written false", notAnswering: true, writesFalse: true, session: apitest.StoppedAgent, role: apitest.HandedOffRole, messaged: true, kept: true},
		{name: "an unheld role, its answering field left out", notAnswering: true, session: unknownSession, role: apitest.UnstartedRole, messaged: true, kept: true},
		{name: "a role of another issue of the same project", notAnswering: true, session: unknownSession, role: "legion-test-test-2-reviewer"},
		{name: "a role of another project", notAnswering: true, session: unknownSession, role: "legion-othr-othr-1-reviewer"},
		{name: "a session the read names no handoff for while its project answers", session: unknownSession},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			listener := apitest.NewStoppedAgentListener(t)
			listener.NotAnswering.Store(tc.notAnswering)
			listener.WritesFalse.Store(tc.writesFalse)
			handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{EnvoyURL: listener.URL, Relay: true, Clock: clocktest.Held(), ControllerDeliveryGate: true})
			issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Unanswered", "before")

			queued := func(name string, message model.Message) {
				t.Helper()
				if len(message.Deliveries) != 1 {
					t.Fatalf("%s: deliveries = %#v, want one initial delivery attempt", name, message.Deliveries)
				}
				got := testserver.SettledMessageDelivery(t, database, message.ID, message.Deliveries[0].Attempt)
				if got.State != model.DeliveryStateQueued || got.SessionID != tc.session ||
					got.Error != nil || got.EnvelopeID == nil {
					t.Fatalf("%s: settled delivery = %#v, want queued for %s by Dispatch, naming its envelope and no error", name, got, tc.session)
				}
			}
			queued("an issue message", apitest.CreateIssueMessageWhileClockHeld(t, handler, issue.Key, map[string]any{
				"body": "Anyone?", "target": "session:" + tc.session, "delivery": "btw",
			}, "alice"))
			created := apitest.AnswerWhileClockHeld(t, "the issue-less message's create to answer", func() *httptest.ResponseRecorder {
				return apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/agents/"+tc.session+"/messages", map[string]any{
					"body": "Anyone here?", "delivery": "btw",
				}, "alice")
			})
			if created.Code != http.StatusCreated {
				t.Fatalf("issue-less message: status=%d body=%s", created.Code, created.Body.String())
			}
			queued("an issue-less message", apitest.DecodeBody[model.Message](t, created))

			sessionTarget, roleTarget := "session:"+tc.session, "role:"+tc.role
			want := map[string]string{sessionTarget: contracts.NoLiveSession + " " + tc.session}
			mentions := []map[string]any{{"target": sessionTarget}}
			if tc.role != "" {
				noHolder := "no holder for role " + tc.role
				waitEnded := fmt.Sprintf("%s. The relay stopped after %d hours", noHolder, int(model.IntentSendWindow/time.Hour))
				if tc.messaged {
					created := make(chan *httptest.ResponseRecorder, 1)
					go func() {
						created <- apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/messages", map[string]any{
							"body": "Who holds this?", "target": roleTarget, "delivery": "btw",
						}, "alice")
					}()
					testserver.AgeRoleWaitPastTheSendWindow(t, database, roleTarget, noHolder)
					response := testwait.Receive(t, "the role message's create to answer once its wait for a holder ended", created)
					if response.Code != http.StatusCreated {
						t.Fatalf("a role message: status=%d body=%s", response.Code, response.Body.String())
					}
					roleMessage := apitest.DecodeBody[model.Message](t, response)
					if got := roleMessage.Deliveries; len(got) != 1 || got[0].State != model.DeliveryStateFailed || got[0].SessionID != "" ||
						!strings.HasPrefix(core.DerefForTest(got[0].Error), waitEnded) {
						t.Fatalf("a role message: deliveries = %#v, want failed %q with no session", got, waitEnded)
					}
				}
				if !tc.kept {
					want[roleTarget] = waitEnded + "; its event was not published"
				}
				mentions = append(mentions, map[string]any{"target": roleTarget})
			}
			comment := apitest.DecodeMentionedComment(t, apitest.PostMentionedComment(t, handler, issue.Key, map[string]any{
				"body": "Mentioning nobody live.", "mentions": mentions,
			}))
			if tc.role != "" && !tc.kept {
				testserver.AgeRoleWaitPastTheSendWindow(t, database, roleTarget, "no holder for role "+tc.role)
			}
			settled := testserver.SettledCommentDeliveries(t, database, comment.ID)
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
				if delivery.State != model.DeliveryStateFailed || delivery.SessionID != nil || core.DerefForTest(delivery.Error) != failure {
					t.Fatalf("%s mention delivery = %#v (session %v, error %q), want failed %q with no session",
						delivery.Target, delivery, core.DerefForTest(delivery.SessionID), core.DerefForTest(delivery.Error), failure)
				}
				if row := apitest.CommentAttemptRow(t, database, comment.ID, delivery.Target, 1); row != "failed/"+failure+"//" {
					t.Fatalf("%s mention attempt row = %q, want failed with no session", delivery.Target, row)
				}
			}

			published := listener.Published()
			wantPublished := 0
			if tc.kept {
				wantPublished = 1
			}
			if len(published) != wantPublished {
				t.Fatalf("the listener took publishes %#v, want %d: the role mention alone", published, wantPublished)
			}
			if wantPublished == 1 {
				post, ok := published[0]["dispatch_post"].(map[string]any)
				if published[0]["topic"] != subjectnamestest.RoleTopic(tc.role) || !ok || post["kind"] != "comment" || post["id"] != comment.ID {
					t.Fatalf("the role publish = %#v, want the comment for %s's first holder", published[0], tc.role)
				}
			}
			if sent, handed := listener.Sent(), listener.HandedOff(); len(sent) != 0 || len(handed) != 0 {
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
// The held API clock prevents the one-second response timer from firing before message creates
// return the settled outcome; this test inspects that outcome, not the response bound.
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
			listener := apitest.NewStoppedAgentListener(t)
			listener.RefuseSends.Store(tc.refuseSends)
			listener.StoreSends.Store(tc.storeSends)
			handler, database := testserver.NewTargetedMessageHandlerOn(t, listener.URL, clocktest.Held())
			issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Handed to nobody", "before")

			queued := func(name string, message model.Message) {
				t.Helper()
				if got := message.Deliveries; len(got) != 1 || got[0].State != model.DeliveryStateQueued || got[0].SessionID != apitest.StoppedAgent ||
					got[0].Error != nil || got[0].EnvelopeID == nil {
					t.Fatalf("%s: deliveries = %#v, want queued for %s by Dispatch, naming its envelope and no error", name, got, apitest.StoppedAgent)
				}
			}
			queued("an issue message", apitest.CreateIssueMessageWhileClockHeld(t, handler, issue.Key, map[string]any{
				"body": "Anyone?", "target": "session:" + apitest.StoppedAgent, "delivery": "btw",
			}, "alice"))
			created := apitest.AnswerWhileClockHeld(t, "the issue-less message's create to answer", func() *httptest.ResponseRecorder {
				return apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/agents/"+apitest.StoppedAgent+"/messages", map[string]any{
					"body": "Anyone here?", "delivery": "btw",
				}, "alice")
			})
			if created.Code != http.StatusCreated {
				t.Fatalf("issue-less message: status=%d body=%s", created.Code, created.Body.String())
			}
			queued("an issue-less message", apitest.DecodeBody[model.Message](t, created))

			sessionTarget := "session:" + apitest.StoppedAgent
			failure := contracts.NoLiveSession + " " + apitest.StoppedAgent
			comment := apitest.DecodeMentionedComment(t, apitest.PostMentionedComment(t, handler, issue.Key, map[string]any{
				"body": "Mentioning a stopped agent.", "mentions": []map[string]any{{"target": sessionTarget}},
			}))
			settled := testserver.SettledCommentDeliveries(t, database, comment.ID)
			if len(settled) != 1 || settled[0].State != model.DeliveryStateFailed || settled[0].SessionID != nil ||
				core.DerefForTest(settled[0].Error) != failure {
				t.Fatalf("the mention = %#v, want failed %q with no session", settled, failure)
			}
			if row := apitest.CommentAttemptRow(t, database, comment.ID, sessionTarget, 1); row != "failed/"+failure+"//" {
				t.Fatalf("the mention's attempt row = %q, want failed with no session", row)
			}

			sent := listener.Sent()
			if len(sent) < 3 || slices.ContainsFunc(sent, func(session string) bool { return session != apitest.StoppedAgent }) {
				t.Fatalf("listener sends = %v, want every try of the two messages and the mention sent to %s", sent, apitest.StoppedAgent)
			}
			if published, handed := listener.Published(), listener.HandedOff(); len(published) != 0 || len(handed) != 0 {
				t.Fatalf("the listener took publishes %#v and hand-offs %v, want none", published, handed)
			}
		})
	}
}
