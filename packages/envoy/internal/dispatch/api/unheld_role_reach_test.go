package api

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// These tests drive only the API's routes and the stand-in listener (stoppedAgentListener), so
// they read a send to a Legion role no live session holds as a person meets it: the attempt the
// message or the comment's mention records, and what the listener was asked to publish.

// rolePublishes is the publishes the stand-in listener took on role's topic, each kept, from
// dispatch and naming the post it delivers, by the post's kind and id.
func rolePublishes(t *testing.T, listener *stoppedAgentListener, role string) map[string]string {
	t.Helper()
	found := map[string]string{}
	for _, publish := range listener.published() {
		if publish["topic"] != "notifications.role."+role {
			continue
		}
		post, _ := publish["dispatch_post"].(map[string]any)
		kind, _ := post["kind"].(string)
		id, _ := post["id"].(string)
		if publish["keep"] != true || publish["source"] != "dispatch" || kind == "" || id == "" {
			t.Fatalf("publish %#v on role %s's topic, want it kept, from dispatch, naming its post", publish, role)
		}
		found[kind+"/"+id] = role
	}
	return found
}

// mentionRole posts writer's comment on issue that mentions role:<role>, and answers the comment
// with the mention's one settled attempt.
func mentionRole(t *testing.T, handler http.Handler, database *store.Store, issue, role, writer string) (string, model.CommentDelivery) {
	t.Helper()
	comment := decodeMentionedComment(t, dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{
		"body": "Can the role explain this?", "delivery": "btw", "mentions": []map[string]any{{"target": "role:" + role}},
	}, writer))
	settled := settledCommentDeliveries(t, database, comment.ID)
	if len(settled) != 1 {
		t.Fatalf("the mention of role:%s has attempts %#v, want one", role, settled)
	}
	return comment.ID, settled[0]
}

// messageRole posts writer's message on issue to role:<role>, and answers its one attempt.
func messageRole(t *testing.T, handler http.Handler, issue, role, writer string) (string, model.MessageDelivery) {
	t.Helper()
	message := createIssueMessage(t, handler, issue, map[string]any{
		"body": "Who holds this?", "target": "role:" + role, "delivery": "aside",
	}, writer)
	if len(message.Deliveries) != 1 {
		t.Fatalf("the message to role:%s has attempts %#v, want one", role, message.Deliveries)
	}
	return message.ID, message.Deliveries[0]
}

// A restricted member reaches a Legion role only of a project it sees, or of the project its post
// is in (writerSeesProject), whether or not the role's project answers. Carol, a restricted member
// listed on the public TEST alone, writes on TEST-1 to the reviewer of PRIV-1, an issue of the
// private PRIV that bob owns and that lists nobody else, while the listener's no-holder answer says
// that the role's project answers. Her message and her comment's mention each fail with the
// listener's no-holder answer, with no session, and nothing is published: the attempt tells her
// nothing of PRIV's issues and agents, and wakes none of them with her text. The control, sent
// first, is her same message and mention to the reviewer of TEST-1, a project she sees, which are
// published on that role's topic and queued for it, so a publish of hers is one the stand-in takes.
func TestARestrictedMembersSendToAnAnsweringRoleOfAPrivateProjectItDoesNotSeePublishesNothing(t *testing.T) {
	t.Parallel()
	const carol = "carol@example.com"
	const privateRole = "legion-priv-priv-1-reviewer"
	listener := newStoppedAgentListener(t)
	handler, database, deps, _ := newRegisteredTestServer(t, testServerOptions{envoyURL: listener.URL})
	if issue := createInteractionIssue(t, handler, "TEST", "A role nobody holds", "before"); issue.Key != "TEST-1" {
		t.Fatalf("the issue is %s, want TEST-1", issue.Key)
	}
	if issue := createInteractionIssue(t, handler, privateTestProject, "A private role nobody holds", "before"); issue.Key != "PRIV-1" {
		t.Fatalf("the private issue is %s, want PRIV-1, the issue %s names", issue.Key, privateRole)
	}
	seedExec(t, database, "bob, a full member, and carol, a restricted one", `insert into people (email, member_kind)
		values ('bob', 'full'), ($1, 'restricted')
		on conflict (email) do update set member_kind = excluded.member_kind`, carol)
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin the access writes: %v", err)
	}
	defer tx.Rollback(t.Context())
	by := model.Actor{Kind: "user", ID: "alice"}
	if _, _, err := access.SetOwner(t.Context(), tx, deps.Events, privateTestProject, "bob", by); err != nil {
		t.Fatalf("give %s to bob: %v", privateTestProject, err)
	}
	if _, _, err := access.SetVisibility(t.Context(), tx, deps.Events, privateTestProject, model.ProjectPrivate, by); err != nil {
		t.Fatalf("make %s private: %v", privateTestProject, err)
	}
	if _, _, err := access.AddPrincipal(t.Context(), tx, deps.Events, "TEST", access.PrincipalPerson, carol, by); err != nil {
		t.Fatalf("list carol on TEST: %v", err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatalf("commit the access writes: %v", err)
	}

	messageID, seen := messageRole(t, handler, "TEST-1", unstartedRole, carol)
	commentID, seenMention := mentionRole(t, handler, database, "TEST-1", unstartedRole, carol)
	if seen.State != model.DeliveryStateQueued || seenMention.State != model.DeliveryStateQueued {
		t.Fatalf("carol's message and mention to role:%s are %s and %s, want both queued for the role", unstartedRole, seen.State, seenMention.State)
	}
	if got := rolePublishes(t, listener, unstartedRole); len(got) != 2 || got["message/"+messageID] == "" || got["comment/"+commentID] == "" {
		t.Fatalf("the listener took publishes %v on role:%s, want carol's message and comment", got, unstartedRole)
	}

	refused := "no holder for role " + privateRole
	_, message := messageRole(t, handler, "TEST-1", privateRole, carol)
	if message.State != model.DeliveryStateFailed || message.SessionID != "" || deref(message.Error) != refused || message.EnvelopeID != nil {
		t.Fatalf("carol's message to role:%s is %s (error %q, envelope %q), want it failed %q with no session and nothing kept",
			privateRole, message.State, deref(message.Error), deref(message.EnvelopeID), refused)
	}
	_, mention := mentionRole(t, handler, database, "TEST-1", privateRole, carol)
	if mention.State != model.DeliveryStateFailed || mention.SessionID != nil || deref(mention.Error) != refused || mention.EnvelopeID != nil {
		t.Fatalf("carol's mention of role:%s is %s (error %q, envelope %q), want it failed %q with no session and nothing kept",
			privateRole, mention.State, deref(mention.Error), deref(mention.EnvelopeID), refused)
	}
	if took := listener.published(); len(took) != 2 {
		t.Fatalf("the listener took publishes %#v, want only carol's two to the role of TEST, none for a role of a project she does not see", took)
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
	listener := newStoppedAgentListener(t)
	listener.notAnswering.Store(true)
	handler, database, _, _ := newRegisteredTestServer(t, testServerOptions{envoyURL: listener.URL})
	if issue := createInteractionIssue(t, handler, "TEST", "A role nobody holds", "before"); issue.Key != "TEST-1" {
		t.Fatalf("the issue is %s, want TEST-1", issue.Key)
	}
	created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{
		"project": "TEST", "title": "Another issue whose role nobody holds", "spec": "before",
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create TEST-2: status=%d body=%s", created.Code, created.Body.String())
	}
	if issue := decodeBody[struct {
		Key string `json:"key"`
	}](t, created); issue.Key != "TEST-2" {
		t.Fatalf("the second issue is %s, want TEST-2, the issue %s names", issue.Key, otherRole)
	}

	ownCommentID, own := mentionRole(t, handler, database, "TEST-1", unstartedRole, "alice")
	if own.State != model.DeliveryStateQueued || rolePublishes(t, listener, unstartedRole)["comment/"+ownCommentID] == "" {
		t.Fatalf("the mention of the post's own issue's role:%s = %#v, want it published and queued for the role", unstartedRole, own)
	}
	_, wrong := mentionRole(t, handler, database, "TEST-1", misspelt, "alice")
	if wrong.State != model.DeliveryStateFailed || deref(wrong.Error) != "no holder for role "+misspelt || wrong.EnvelopeID != nil {
		t.Fatalf("the mention of role:%s = %#v (error %q), want it failed with the listener's no-holder answer", misspelt, wrong, deref(wrong.Error))
	}
	if took := listener.published(); len(took) != 1 {
		t.Fatalf("the listener took publishes %#v, want the one for the post's own issue's role and none for role:%s", took, misspelt)
	}

	messageID, message := messageRole(t, handler, "TEST-1", otherRole, "alice")
	if message.State != model.DeliveryStateQueued || message.SessionID != "" || message.Error != nil || message.EnvelopeID == nil {
		t.Fatalf("the message to role:%s is %s (error %q), want it queued for the role with no session and the kept copy's envelope",
			otherRole, message.State, deref(message.Error))
	}
	commentID, mention := mentionRole(t, handler, database, "TEST-1", otherRole, "alice")
	if mention.State != model.DeliveryStateQueued || mention.SessionID != nil || mention.Error != nil || mention.EnvelopeID == nil {
		t.Fatalf("the mention of role:%s is %s (error %q), want it queued for the role with no session and the kept copy's envelope",
			otherRole, mention.State, deref(mention.Error))
	}
	if kept := rolePublishes(t, listener, otherRole); len(kept) != 2 || kept["message/"+messageID] == "" || kept["comment/"+commentID] == "" {
		t.Fatalf("the listener took publishes %v on role:%s, want the message and the comment", kept, otherRole)
	}
}
