//go:build testhooks

package api

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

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
		// role is the role a mention also goes to, "" for none; a message goes to it too where
		// messaged is set.
		role     string
		messaged bool
		// kept is whether the role mention is a role of the comment's own issue, kept for its
		// first holder; every other role mention fails with the listener's no-holder answer.
		kept bool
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
