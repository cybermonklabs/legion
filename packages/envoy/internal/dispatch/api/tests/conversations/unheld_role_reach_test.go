//go:build testhooks

package conversations_test

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/listenerwire"
)

// A restricted member reaches a Legion role only of a project it sees, or of the project its post
// is in (writerSeesProject), and Dispatch judges that before it reads anything of the role, so the
// listener's word on who holds the role decides nothing for such a writer. Carol, a restricted
// member listed on the public TEST alone, writes on TEST-1 to the reviewer of PRIV-1, an issue of
// the private PRIV that bob owns and that lists nobody else. In every row - the listener's lookup
// names no holder and says that the role's project answers, names a holder of the role that is
// live, unresponsive or gone, or names a lapsed holder whose record is gone - her message and her
// comment's mention each fail with the listener's
// no-holder text (listenerwire.NoRoleHolderError), with no session and no envelope, Dispatch asks
// the listener nothing of the role, and nothing is sent or published: the attempt tells her
// nothing of PRIV's issues and agents, and her text reaches none of them. The control, sent first
// in each row, is bob's message to the same role: bob owns PRIV, Dispatch reads the role for it,
// and it reaches the listener as one send or one publish.
func TestARestrictedMembersSendToARoleOfAPrivateProjectItDoesNotSeeReadsAndReachesNothing(t *testing.T) {
	t.Parallel()
	const privateRole = "legion-priv-priv-1-reviewer"
	refused := listenerwire.NoRoleHolderError(privateRole)
	for _, row := range []struct{ name, holder, holderState string }{
		{name: "no holder, its project answering"},
		{name: "a live holder", holder: "priv-held-session", holderState: "live"},
		{name: "an unresponsive holder", holder: "priv-held-session", holderState: "unresponsive"},
		{name: "a gone holder", holder: "priv-gone-session", holderState: "gone"},
		{name: "a lapsed holder whose record is gone", holder: "priv-lapsed-session", holderState: "lapsed"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			listener := apitest.NewStoppedAgentListener(t)
			front := apitest.NewRoleHolderFront(t, listener, privateRole, row.holder, row.holderState)
			handler, database, deps, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{EnvoyURL: front.URL})
			apitest.SeedRestrictedCarol(t, handler, database, deps)
			took := func() int { return len(listener.Sent()) + len(listener.Published()) }

			_, bobs := testserver.MessageRole(t, handler, database, "TEST-1", privateRole, "bob")
			if core.DerefForTest(bobs.Error) == refused || front.Reads.Load() == 0 || took() != 1 {
				t.Fatalf("bob's message to role:%s is %s (error %q) after %d reads of the role, and the listener took %d sends and publishes; want it past the no-holder refusal, the role read and one send or publish",
					privateRole, bobs.State, core.DerefForTest(bobs.Error), front.Reads.Load(), took())
			}
			readsBefore := front.Reads.Load()

			_, message := testserver.MessageRole(t, handler, database, "TEST-1", privateRole, apitest.RestrictedCarol)
			if message.State != model.DeliveryStateFailed || message.SessionID != "" || core.DerefForTest(message.Error) != refused || message.EnvelopeID != nil {
				t.Fatalf("carol's message to role:%s is %s (session %q, error %q, envelope %q), want it failed %q with no session and nothing kept",
					privateRole, message.State, message.SessionID, core.DerefForTest(message.Error), core.DerefForTest(message.EnvelopeID), refused)
			}
			_, mention := testserver.MentionRole(t, handler, database, "TEST-1", privateRole, apitest.RestrictedCarol)
			if mention.State != model.DeliveryStateFailed || mention.SessionID != nil || core.DerefForTest(mention.Error) != refused || mention.EnvelopeID != nil {
				t.Fatalf("carol's mention of role:%s is %s (session %q, error %q, envelope %q), want it failed %q with no session and nothing kept",
					privateRole, mention.State, core.DerefForTest(mention.SessionID), core.DerefForTest(mention.Error), core.DerefForTest(mention.EnvelopeID), refused)
			}
			if reads := front.Reads.Load() - readsBefore; reads != 0 || took() != 1 {
				t.Fatalf("carol's sends read role:%s %d times and the listener took %d sends and publishes in all; want no read and only bob's one",
					privateRole, reads, took())
			}
		})
	}
}

// A message to, and a comment's mention of, a Legion workflow role of another issue that no live
// session holds, in a project whose no-holder answer does not say that it answers and that names
// no daemon, are kept for the role (keptForRole): each is published on the role's topic, from
// dispatch and naming its post, and recorded queued with no session and the kept copy's envelope.
// The controls, sent first from the same writer on the same issue: the comment's mention of the
// reviewer of the post's own issue is kept, and a token of no Legion role - a misspelt role, which
// the daemon never recorded - keeps the listener's no-holder answer and publishes nothing.
func TestASendToAnUnheldRoleOfAnotherIssueIsKeptForTheRole(t *testing.T) {
	t.Parallel()
	const otherRole = "legion-test-test-2-reviewer"
	const misspelt = "legion-test-test-2-reviewr"
	listener := apitest.NewStoppedAgentListener(t)
	listener.NotAnswering.Store(true)
	handler, database, _, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{EnvoyURL: listener.URL})
	if issue := apitest.CreateInteractionIssue(t, handler, "TEST", "A role nobody holds", "before"); issue.Key != "TEST-1" {
		t.Fatalf("the issue is %s, want TEST-1", issue.Key)
	}
	created := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{
		"project": "TEST", "title": "Another issue whose role nobody holds", "spec": "before",
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create TEST-2: status=%d body=%s", created.Code, created.Body.String())
	}
	if issue := apitest.DecodeBody[struct {
		Key string `json:"key"`
	}](t, created); issue.Key != "TEST-2" {
		t.Fatalf("the second issue is %s, want TEST-2, the issue %s names", issue.Key, otherRole)
	}

	ownCommentID, own := testserver.MentionRole(t, handler, database, "TEST-1", apitest.UnstartedRole, "alice")
	if own.State != model.DeliveryStateQueued || apitest.RolePublishes(t, listener, apitest.UnstartedRole)["comment/"+ownCommentID] == "" {
		t.Fatalf("the mention of the post's own issue's role:%s = %#v, want it published and queued for the role", apitest.UnstartedRole, own)
	}
	_, wrong := testserver.MentionRole(t, handler, database, "TEST-1", misspelt, "alice")
	if wrong.State != model.DeliveryStateFailed || core.DerefForTest(wrong.Error) != "no holder for role "+misspelt || wrong.EnvelopeID != nil {
		t.Fatalf("the mention of role:%s = %#v (error %q), want it failed with the listener's no-holder answer", misspelt, wrong, core.DerefForTest(wrong.Error))
	}
	if took := listener.Published(); len(took) != 1 {
		t.Fatalf("the listener took publishes %#v, want the one for the post's own issue's role and none for role:%s", took, misspelt)
	}

	messageID, message := testserver.MessageRole(t, handler, database, "TEST-1", otherRole, "alice")
	if message.State != model.DeliveryStateQueued || message.SessionID != "" || message.Error != nil || message.EnvelopeID == nil {
		t.Fatalf("the message to role:%s is %s (error %q), want it queued for the role with no session and the kept copy's envelope",
			otherRole, message.State, core.DerefForTest(message.Error))
	}
	commentID, mention := testserver.MentionRole(t, handler, database, "TEST-1", otherRole, "alice")
	if mention.State != model.DeliveryStateQueued || mention.SessionID != nil || mention.Error != nil || mention.EnvelopeID == nil {
		t.Fatalf("the mention of role:%s is %s (error %q), want it queued for the role with no session and the kept copy's envelope",
			otherRole, mention.State, core.DerefForTest(mention.Error))
	}
	if kept := apitest.RolePublishes(t, listener, otherRole); len(kept) != 2 || kept["comment/"+messageID] == "" || kept["comment/"+commentID] == "" {
		t.Fatalf("the listener took publishes %v on role:%s, want the message and the comment", kept, otherRole)
	}
}
