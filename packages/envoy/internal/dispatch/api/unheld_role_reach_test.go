package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/roleholder"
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

// roleHolderFront stands in front of the stand-in listener (stoppedAgentListener) and answers its
// role lookup of one role as a listener whose claim of the role names holder in holderState - live,
// unresponsive or gone - and passes every other request on. holderState "lapsed" answers the
// lookup's 404 for a holder whose claim lapsed (roleholder.HolderLapsed) and whose record the
// registry no longer has, in the listener's own words. Where holderState is empty it passes that
// lookup on too, so the stand-in answers it with no holder. It counts each lookup of the role. A
// live or unresponsive holder's own record, which a session route reads, names it the role's holder.
type roleHolderFront struct {
	*httptest.Server
	reads atomic.Int64
}

func newRoleHolderFront(t *testing.T, listener *stoppedAgentListener, role, holder, holderState string) *roleHolderFront {
	t.Helper()
	behind, err := url.Parse(listener.URL)
	if err != nil {
		t.Fatal(err)
	}
	pass := httputil.NewSingleHostReverseProxy(behind)
	front := &roleHolderFront{}
	front.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/v1/registry/"+holder && (holderState == "live" || holderState == "unresponsive") {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"session_id": holder, "title": "reviewer " + holder, "machine_id": "m1", "host": "m1",
				"capabilities": []string{"aside", "btw", "steer"}, "topics": []string{}, "roles": []string{role},
				"last_seen": 1, "state": holderState,
			})
			return
		}
		if r.Method != http.MethodGet || r.URL.Path != "/v1/roles/"+role {
			pass.ServeHTTP(w, r)
			return
		}
		front.reads.Add(1)
		switch holderState {
		case "":
			pass.ServeHTTP(w, r)
			return
		case "lapsed":
			released := false
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(listenerwire.RoleRefusal{
				Error:  "role " + role + " holder " + holder + " lapsed; claim retained (last seen unavailable)",
				Reason: roleholder.HolderLapsed, Holder: holder, HolderState: "unresponsive", ClaimReleased: &released,
			})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"role": role, "holder": holder, "holder_state": holderState, "title": "reviewer " + holder,
			"capabilities": []string{"aside", "btw", "steer"},
		})
	}))
	t.Cleanup(front.Close)
	return front
}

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
			listener := newStoppedAgentListener(t)
			front := newRoleHolderFront(t, listener, privateRole, row.holder, row.holderState)
			handler, database, deps, _ := newRegisteredTestServer(t, testServerOptions{envoyURL: front.URL})
			seedRestrictedCarol(t, handler, database, deps)
			took := func() int { return len(listener.sent()) + len(listener.published()) }

			_, bobs := messageRole(t, handler, "TEST-1", privateRole, "bob")
			if deref(bobs.Error) == refused || front.reads.Load() == 0 || took() != 1 {
				t.Fatalf("bob's message to role:%s is %s (error %q) after %d reads of the role, and the listener took %d sends and publishes; want it past the no-holder refusal, the role read and one send or publish",
					privateRole, bobs.State, deref(bobs.Error), front.reads.Load(), took())
			}
			readsBefore := front.reads.Load()

			_, message := messageRole(t, handler, "TEST-1", privateRole, restrictedCarol)
			if message.State != model.DeliveryStateFailed || message.SessionID != "" || deref(message.Error) != refused || message.EnvelopeID != nil {
				t.Fatalf("carol's message to role:%s is %s (session %q, error %q, envelope %q), want it failed %q with no session and nothing kept",
					privateRole, message.State, message.SessionID, deref(message.Error), deref(message.EnvelopeID), refused)
			}
			_, mention := mentionRole(t, handler, database, "TEST-1", privateRole, restrictedCarol)
			if mention.State != model.DeliveryStateFailed || mention.SessionID != nil || deref(mention.Error) != refused || mention.EnvelopeID != nil {
				t.Fatalf("carol's mention of role:%s is %s (session %q, error %q, envelope %q), want it failed %q with no session and nothing kept",
					privateRole, mention.State, deref(mention.SessionID), deref(mention.Error), deref(mention.EnvelopeID), refused)
			}
			if reads := front.reads.Load() - readsBefore; reads != 0 || took() != 1 {
				t.Fatalf("carol's sends read role:%s %d times and the listener took %d sends and publishes in all; want no read and only bob's one",
					privateRole, reads, took())
			}
		})
	}
}

// restrictedCarol is a restricted member whom seedRestrictedCarol lists on the public TEST alone.
const restrictedCarol = "carol@example.com"

// seedRestrictedCarol files TEST-1 and PRIV-1, makes PRIV private and owned by bob, a full member,
// and lists restrictedCarol on TEST alone, so she sees TEST and not PRIV.
func seedRestrictedCarol(t *testing.T, handler http.Handler, database *store.Store, deps Deps) {
	t.Helper()
	if issue := createInteractionIssue(t, handler, "TEST", "A public issue", "before"); issue.Key != "TEST-1" {
		t.Fatalf("the issue is %s, want TEST-1", issue.Key)
	}
	if issue := createInteractionIssue(t, handler, privateTestProject, "A private role", "before"); issue.Key != "PRIV-1" {
		t.Fatalf("the private issue is %s, want PRIV-1", issue.Key)
	}
	seedExec(t, database, "bob, a full member, and carol, a restricted one", `insert into people (email, member_kind)
		values ('bob', 'full'), ($1, 'restricted')
		on conflict (email) do update set member_kind = excluded.member_kind`, restrictedCarol)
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
	if _, _, err := access.AddPrincipal(t.Context(), tx, deps.Events, "TEST", access.PrincipalPerson, restrictedCarol, by); err != nil {
		t.Fatalf("list carol on TEST: %v", err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatalf("commit the access writes: %v", err)
	}
}

// An ask's answer is sent to each agent and role its text names (named_targets), and a Legion role
// is among them only where the answerer may reach it, by the rule a message or a mention is held
// to (writerSeesProject): the answerer sees the role's project, or the ask is in it. Carol,
// restricted and listed on TEST alone, answers an ask of TEST-1 with a text that names the reviewer
// of TEST-1 and the reviewer of PRIV-1, a private project she does not see. The answer is taken,
// and records only the role of TEST, so the outbox sends her text to no agent of PRIV. The role of
// TEST, recorded beside it, is the control.
func TestAnAnswerNamesNoRoleOfAProjectItsAnswererMayNotReach(t *testing.T) {
	t.Parallel()
	handler, database, deps, _ := newRegisteredTestServer(t, testServerOptions{})
	seedRestrictedCarol(t, handler, database, deps)
	ask := createChangeableAsk(t, handler, "TEST-1")
	text := "Ship it. [@Reviewer](dispatch://role/legion-test-test-1-reviewer) and [@Private](dispatch://role/legion-priv-priv-1-reviewer) confirm."
	answered := dispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+ask.ID+"/answer", map[string]any{
		"selected": []string{"Ship"}, "text": text, "expected_answer_at": nil,
	}, restrictedCarol)
	if answered.Code != http.StatusOK {
		t.Fatalf("carol's answer: status=%d body=%s, want 200", answered.Code, answered.Body.String())
	}
	recorded := answeredParties(t, database, ask.ID)
	if want := []string{"role:legion-test-test-1-reviewer"}; len(recorded) != 1 || !slices.Equal(recorded[0].targets, want) {
		t.Fatalf("carol's answer records named_targets %+v, want %v: the role of TEST she sees, and none of PRIV", recorded, want)
	}
}

// A session that holds a Legion role is held to the rule its role is held to: a restricted member's
// message to the session by its id reaches it only where the member may reach the role. Carol,
// restricted and listed on TEST alone, messages session:priv-held-session, the live holder of the
// reviewer of PRIV-1, a private project she does not see. The attempt fails with the text of a
// session the listener holds no record of, names no session and no title, and nothing is sent. The
// control, sent first, is bob's message to the same session, which is sent to it.
func TestARestrictedMembersMessageToASessionThatHoldsAPrivateProjectsRoleReachesNothing(t *testing.T) {
	t.Parallel()
	const holder = "priv-held-session"
	listener := newStoppedAgentListener(t)
	front := newRoleHolderFront(t, listener, "legion-priv-priv-1-reviewer", holder, "live")
	handler, database, deps, _ := newRegisteredTestServer(t, testServerOptions{envoyURL: front.URL})
	seedRestrictedCarol(t, handler, database, deps)
	message := func(writer string) model.MessageDelivery {
		t.Helper()
		sent := createIssueMessage(t, handler, "TEST-1", map[string]any{
			"body": "Read this.", "target": "session:" + holder, "delivery": "aside",
		}, writer)
		if len(sent.Deliveries) != 1 {
			t.Fatalf("%s's message to session:%s has attempts %#v, want one", writer, holder, sent.Deliveries)
		}
		return sent.Deliveries[0]
	}

	if bobs := message("bob"); bobs.State != model.DeliveryStateSent || bobs.SessionID != holder || len(listener.sent()) != 1 {
		t.Fatalf("bob's message to session:%s is %s (session %q, error %q) with sends %v, want it sent to the session",
			holder, bobs.State, bobs.SessionID, deref(bobs.Error), listener.sent())
	}
	refused := contracts.NoLiveSession + " " + holder
	carols := message(restrictedCarol)
	if carols.State != model.DeliveryStateFailed || carols.SessionID != "" || deref(carols.Error) != refused || carols.EnvelopeID != nil {
		t.Fatalf("carol's message to session:%s is %s (session %q, error %q, envelope %q), want it failed %q with no session",
			holder, carols.State, carols.SessionID, deref(carols.Error), deref(carols.EnvelopeID), refused)
	}
	if sent := listener.sent(); len(sent) != 1 {
		t.Fatalf("the listener took sends %v, want bob's one alone", sent)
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
