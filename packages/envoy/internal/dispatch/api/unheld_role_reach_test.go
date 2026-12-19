package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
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
	testcleanup.Add(t, front.Close)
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

// An ask's answer is sent to each agent and role its text names (named_targets), and a Legion role,
// or a session that holds one, is among them only where the answerer may reach it, by the rule a
// message or a mention is held to (roleReach, sessionReach): the answerer sees the role's project,
// or the ask is in it. Carol, restricted and listed on TEST alone, answers an ask of TEST-1 with a
// text that names the reviewers of TEST-1 and of PRIV-1, a private project she does not see, and the
// live session that holds each. The answer is taken, and records only the role and the session of
// TEST, so the outbox sends her text to no agent of PRIV. Those of TEST, recorded beside them, are
// the control.
func TestAnAnswerNamesNoRoleOfAProjectItsAnswererMayNotReach(t *testing.T) {
	t.Parallel()
	listener := newQueueingListener(t, privateAndPublicHolders())
	handler, database, deps, _ := newRegisteredTestServer(t, testServerOptions{envoyURL: listener.url})
	seedRestrictedCarol(t, handler, database, deps)
	ask := createChangeableAsk(t, handler, "TEST-1")
	text := "Ship it. [@Reviewer](dispatch://role/legion-test-test-1-reviewer) and [@Private](dispatch://role/legion-priv-priv-1-reviewer) confirm, " +
		"and so do [@Held](dispatch://agent/test-held-session) and [@PrivateHeld](dispatch://agent/priv-held-session)."
	answered := dispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+ask.ID+"/answer", map[string]any{
		"selected": []string{"Ship"}, "text": text, "expected_answer_at": nil,
	}, restrictedCarol)
	if answered.Code != http.StatusOK {
		t.Fatalf("carol's answer: status=%d body=%s, want 200", answered.Code, answered.Body.String())
	}
	recorded := answeredParties(t, database, ask.ID)
	want := []string{"role:legion-test-test-1-reviewer", "session:test-held-session"}
	if len(recorded) != 1 || !slices.Equal(slices.Sorted(slices.Values(recorded[0].targets)), want) {
		t.Fatalf("carol's answer records named_targets %+v, want %v: the role and the session of TEST she sees, and none of PRIV", recorded, want)
	}
}

// privateAndPublicHolders is a listener's registry of two live sessions: priv-held-session, the
// holder of the reviewer of PRIV-1, and test-held-session, the holder of the reviewer of TEST-1.
func privateAndPublicHolders() map[string]fakeSession {
	capabilities := []string{"aside", "btw", "steer"}
	return map[string]fakeSession{
		"priv-held-session": {title: "reviewer of PRIV-1", capabilities: capabilities, roles: []string{"legion-priv-priv-1-reviewer"}},
		"test-held-session": {title: "reviewer of TEST-1", capabilities: capabilities, roles: []string{"legion-test-test-1-reviewer"}},
	}
}

// issueRoute is the route GET /api/v1/issues/<key> answers, read as alice.
func issueRoute(t *testing.T, handler http.Handler, key string) *string {
	t.Helper()
	read := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+key, nil, "alice")
	if read.Code != http.StatusOK {
		t.Fatalf("read %s: status=%d body=%s", key, read.Code, read.Body.String())
	}
	return decodeBody[struct {
		Route *string `json:"route"`
	}](t, read).Route
}

// An issue's route is held to the rule a message is: a writer may route an issue to a Legion role,
// or to a session that holds one, only of a project the writer may reach, the issue being the post
// (roleReach, sessionReach). Carol, restricted and listed on TEST alone, routes TEST-1 to the
// reviewer of PRIV-1, a private project she does not see, and to priv-held-session, the live
// session that holds that role. Each write is refused as a route that names nobody is, and the
// issue keeps no route, since the outbox would send every notify event of TEST-1 to that agent.
// The controls in the same run are bob's two same writes, which bob, PRIV's owner, may make.
func TestARestrictedMembersRouteWriteToAPrivateProjectsRoleOrSessionIsRefused(t *testing.T) {
	t.Parallel()
	listener := newQueueingListener(t, privateAndPublicHolders())
	handler, database, deps, _ := newRegisteredTestServer(t, testServerOptions{envoyURL: listener.url})
	seedRestrictedCarol(t, handler, database, deps)
	targets := []string{"role:legion-priv-priv-1-reviewer", "session:priv-held-session"}

	for _, target := range targets {
		patched := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/TEST-1", map[string]any{"route": target}, restrictedCarol)
		if patched.Code != http.StatusBadRequest || !strings.Contains(patched.Body.String(), "ROUTE_INVALID") {
			t.Fatalf("carol's route write %s: status=%d body=%s, want 400 ROUTE_INVALID", target, patched.Code, patched.Body.String())
		}
		if route := issueRoute(t, handler, "TEST-1"); route != nil {
			t.Fatalf("after carol's refused route write %s TEST-1's route is %q, want none", target, *route)
		}
	}
	for _, target := range targets {
		patched := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/TEST-1", map[string]any{"route": target}, "bob")
		if patched.Code != http.StatusOK {
			t.Fatalf("bob's route write %s: status=%d body=%s, want 200", target, patched.Code, patched.Body.String())
		}
		if route := issueRoute(t, handler, "TEST-1"); route == nil || *route != target {
			t.Fatalf("after bob's route write %s TEST-1's route is %v, want it", target, route)
		}
	}
}

// The reads of the listener's sessions name no session that holds a Legion role of a project the
// caller does not see: GET /api/v1/agents, GET /api/v2/agents/states, the route reach of an issue
// read, which reads no holder for such a session, and a route_status listing in the one board
// order, which judges the route by the roster its caller reads. Bob, PRIV's owner, routes TEST-1
// to the reviewer of PRIV-1, whose holder priv-held-session is live. Carol, restricted and listed
// on TEST alone, reads test-held-session, the holder of TEST-1's reviewer, and not
// priv-held-session, and TEST-1's route as reaching nobody: TEST-1 is in her no_holder listing
// with no holder and not in her live one. Bob's same reads, the controls, name both sessions and
// the route's live holder.
func TestARestrictedMembersReadsNameNoSessionThatHoldsAPrivateProjectsRole(t *testing.T) {
	t.Parallel()
	listener := newQueueingListener(t, privateAndPublicHolders())
	handler, database, deps, _ := newRegisteredTestServer(t, testServerOptions{envoyURL: listener.url})
	seedRestrictedCarol(t, handler, database, deps)
	if patched := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/TEST-1",
		map[string]any{"route": "role:legion-priv-priv-1-reviewer"}, "bob"); patched.Code != http.StatusOK {
		t.Fatalf("bob's route write: status=%d body=%s", patched.Code, patched.Body.String())
	}
	read := func(path, reader string) *httptest.ResponseRecorder {
		t.Helper()
		response := dispatchRequest(t, handler, http.MethodGet, path, nil, reader)
		if response.Code != http.StatusOK {
			t.Fatalf("%s reads %s: status=%d body=%s", reader, path, response.Code, response.Body.String())
		}
		return response
	}
	agents := func(reader string) []string {
		t.Helper()
		var ids []string
		for _, row := range decodeBody[[]struct {
			SessionID string `json:"session_id"`
		}](t, read("/api/v1/agents", reader)) {
			ids = append(ids, row.SessionID)
		}
		slices.Sort(ids)
		return ids
	}
	states := func(reader string) []string {
		t.Helper()
		return decodeBody[statesAnswer](t, read("/api/v2/agents/states?role=legion-priv-priv-1-reviewer&id=test-held-session", reader)).sessionIDs()
	}
	reach := func(reader string) model.IssueRouteReach {
		t.Helper()
		answer := decodeBody[struct {
			Reach *model.IssueRouteReach `json:"reach"`
		}](t, read("/api/v2/issues/TEST-1?include=reach", reader))
		if answer.Reach == nil {
			t.Fatalf("%s's read of TEST-1 with its reach carries none", reader)
		}
		return *answer.Reach
	}
	ranked := func(reader, status string) map[string]string {
		t.Helper()
		rows, _ := crossRankListed(t, read("/api/v2/issues?project=TEST&route_status="+status+"&limit=10&sort=rank", reader))
		listed := map[string]string{}
		for _, row := range rows {
			listed[row.Key] = deref(row.RouteHolder)
		}
		return listed
	}
	both := []string{"priv-held-session", "test-held-session"}

	if got := agents("bob"); !slices.Equal(got, both) {
		t.Fatalf("bob's agents list is %v, want %v", got, both)
	}
	if got := states("bob"); !slices.Equal(got, both) {
		t.Fatalf("bob's agent states are %v, want %v", got, both)
	}
	if got := reach("bob"); deref(got.RouteStatus) != model.RouteLive || deref(got.RouteHolder) != "priv-held-session" {
		t.Fatalf("bob reads TEST-1's route as %s held by %q, want live held by priv-held-session", deref(got.RouteStatus), deref(got.RouteHolder))
	}
	if got := ranked("bob", model.RouteLive); got["TEST-1"] != "priv-held-session" {
		t.Fatalf("bob's live listing in the one order is %v, want TEST-1 held by priv-held-session", got)
	}

	if got := agents(restrictedCarol); !slices.Equal(got, []string{"test-held-session"}) {
		t.Errorf("carol's agents list is %v, want test-held-session alone", got)
	}
	if got := states(restrictedCarol); !slices.Equal(got, []string{"test-held-session"}) {
		t.Errorf("carol's agent states are %v, want test-held-session alone", got)
	}
	if got := reach(restrictedCarol); deref(got.RouteStatus) != model.RouteNoHolder || got.RouteHolder != nil {
		t.Errorf("carol reads TEST-1's route as %s held by %q, want no_holder held by nobody", deref(got.RouteStatus), deref(got.RouteHolder))
	}
	if got := ranked(restrictedCarol, model.RouteLive); len(got) != 0 {
		t.Errorf("carol's live listing in the one order is %v, want none: TEST-1's holder is a session she does not read", got)
	}
	if got, listed := ranked(restrictedCarol, model.RouteNoHolder)["TEST-1"]; !listed || got != "" {
		t.Errorf("carol's no_holder listing in the one order holds TEST-1 %v with holder %q, want it with none", listed, got)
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

// GET /api/v1/agents/known answers no title for a session that holds a Legion role of a project
// the caller does not see: the title is the listener's word on that project's agent. Bob reads the
// agents list first, which fills the stored copy of the listener's sessions the known read takes
// its titles from. Carol, restricted and listed on TEST alone, asks for priv-held-session, the
// holder of PRIV-1's reviewer, and test-held-session, the holder of TEST-1's: she reads the
// second's title and no title for the first. Bob's same read, the control, reads both titles.
func TestARestrictedMembersKnownSessionsNameNoTitleOfAPrivateProjectsAgent(t *testing.T) {
	t.Parallel()
	listener := newQueueingListener(t, privateAndPublicHolders())
	handler, database, deps, _ := newRegisteredTestServer(t, testServerOptions{envoyURL: listener.url})
	seedRestrictedCarol(t, handler, database, deps)
	if listed := dispatchRequest(t, handler, http.MethodGet, "/api/v1/agents", nil, "bob"); listed.Code != http.StatusOK {
		t.Fatalf("bob's agents list: status=%d body=%s", listed.Code, listed.Body.String())
	}
	requireKnownTitlesSeenByReader(t, func(reader string) map[string]string { return knownTitles(t, handler, reader) })
}

// GET /api/v1/agents/known judges a title by the roles the stored registry copy lists beside it,
// the copy the title itself comes from, so a listener that does not answer, or whose newer list no
// longer names the session, shows no title those roles hide. The stored copy lists
// priv-held-session, the holder of PRIV-1's reviewer, and test-held-session, the holder of
// TEST-1's, and its life has ended, so a read of the listener's sessions made now asks the listener
// again. In one row the listener does not answer (503); in the other it answers a list that names
// neither session, as a read made after both ended does. Carol, restricted and listed on TEST
// alone, reads test-held-session's title and no title for priv-held-session; bob's same read, the
// control, reads both titles. The copy is written again before each read, since a read of the
// listener's sessions stores what the listener answered in its place.
func TestARestrictedMembersKnownSessionsNameNoTitleOfAPrivateProjectsAgentWhateverTheListenerAnswers(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		listener http.HandlerFunc
	}{
		{"the listener does not answer", func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusServiceUnavailable)
		}},
		{"the listener's list names neither session", func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodGet || r.URL.Path != "/v1/sessions" {
				http.NotFound(w, r)
				return
			}
			_, _ = w.Write([]byte(`[]`))
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			listener := httptest.NewServer(row.listener)
			testcleanup.Add(t, listener.Close)
			handler, database, deps, _ := newRegisteredTestServer(t, testServerOptions{envoyURL: listener.URL})
			seedRestrictedCarol(t, handler, database, deps)
			holders := privateAndPublicHolders()
			requireKnownTitlesSeenByReader(t, func(reader string) map[string]string {
				seedStaleRegistryCopy(t, database,
					liveRow("priv-held-session", holders["priv-held-session"]), liveRow("test-held-session", holders["test-held-session"]))
				return knownTitles(t, handler, reader)
			})
		})
	}
}

// GET /api/v1/agents/known hides a title too where the listener's current list, which it answered,
// names the session the holder of a Legion role of a project the caller does not see, though the
// stored copy the title comes from names no such role: the copy took the session after it
// registered its title and before it claimed its role. The stored copy, whose life has ended, lists
// priv-held-session and test-held-session titled and holding no role; the listener now lists each as
// the holder of its issue's reviewer. Carol, restricted and listed on TEST alone, reads
// test-held-session's title and no title for priv-held-session; bob's same read, the control, reads
// both titles. The copy is written again before each read, since a read of the listener's sessions
// stores what the listener answered in its place.
func TestARestrictedMembersKnownSessionsNameNoTitleOfAnAgentWhoseStoredEntryPredatesItsRole(t *testing.T) {
	t.Parallel()
	holders := privateAndPublicHolders()
	listener := newQueueingListener(t, holders)
	handler, database, deps, _ := newRegisteredTestServer(t, testServerOptions{envoyURL: listener.url})
	seedRestrictedCarol(t, handler, database, deps)
	unclaimed := func(id string) map[string]any {
		session := holders[id]
		session.roles = nil
		return liveRow(id, session)
	}
	requireKnownTitlesSeenByReader(t, func(reader string) map[string]string {
		seedStaleRegistryCopy(t, database, unclaimed("priv-held-session"), unclaimed("test-held-session"))
		return knownTitles(t, handler, reader)
	})
}

// seedStaleRegistryCopy writes rows, each a session as GET /v1/sessions lists it (liveRow), as the
// stored registry copy the known read takes its titles from (the route_roster row), with its life
// ended, so the next read of the listener's sessions asks the listener again.
func seedStaleRegistryCopy(t *testing.T, database *store.Store, rows ...map[string]any) {
	t.Helper()
	copied, err := json.Marshal(rows)
	if err != nil {
		t.Fatal(err)
	}
	seedExec(t, database, "a stored registry copy whose life has ended", `insert into route_roster (answered, sessions, sent_at, expires_at)
		values (true, $1::jsonb, now(), now() - interval '1 second')
		on conflict (id) do update
		set answered = excluded.answered, sessions = excluded.sessions,
		    sent_at = excluded.sent_at, expires_at = excluded.expires_at`, string(copied))
}

// knownTitles is what GET /api/v1/agents/known answers reader for priv-held-session and
// test-held-session: the title of each session it answers, "" for one it answers with none.
func knownTitles(t *testing.T, handler http.Handler, reader string) map[string]string {
	t.Helper()
	read := dispatchRequest(t, handler, http.MethodGet, "/api/v1/agents/known?id=priv-held-session&id=test-held-session", nil, reader)
	if read.Code != http.StatusOK {
		t.Fatalf("%s's known sessions: status=%d body=%s", reader, read.Code, read.Body.String())
	}
	found := map[string]string{}
	for _, known := range decodeBody[knownSessions](t, read).Sessions {
		found[known.SessionID] = deref(known.Title)
	}
	return found
}

// requireKnownTitlesSeenByReader fails t unless titles, the known read's titles for a reader,
// answers bob, PRIV's owner, both sessions' titles, and carol, listed on TEST alone,
// test-held-session's title and no title for priv-held-session.
func requireKnownTitlesSeenByReader(t *testing.T, titles func(reader string) map[string]string) {
	t.Helper()
	if got := titles("bob"); got["priv-held-session"] != "reviewer of PRIV-1" || got["test-held-session"] != "reviewer of TEST-1" {
		t.Fatalf("bob's known sessions are %v, want both titles", got)
	}
	got := titles(restrictedCarol)
	if title, known := got["priv-held-session"]; known && title != "" {
		t.Errorf("carol's known sessions name priv-held-session %q, want no title", title)
	}
	if got["test-held-session"] != "reviewer of TEST-1" {
		t.Errorf("carol's known sessions are %v, want test-held-session's title", got)
	}
}

// The subscriber lists of an issue and of a project document leave out a session that holds a
// Legion role of a project the caller does not see. priv-held-session, the holder of PRIV-1's
// reviewer, and test-held-session, the holder of TEST-1's, each follow TEST-1 and a TEST document.
// Carol, restricted and listed on TEST alone, reads test-held-session alone in both lists; bob's
// same reads, the control, list both.
func TestARestrictedMembersSubscriberListsLeaveOutAPrivateProjectsAgent(t *testing.T) {
	t.Parallel()
	setup := newQueueingListener(t, nil)
	handler, database, deps, _ := newRegisteredTestServer(t, testServerOptions{envoyURL: setup.url})
	seedRestrictedCarol(t, handler, database, deps)
	document := createProjectDocument(t, handler, "TEST", "A TEST document", "Its words.")
	topics := []string{"notifications.dispatch.issue.TEST-1.>", documentSubscriberBase(document.Project, document.Slug) + ".>"}
	url, _ := newFakeListener(t, map[string][]string{"priv-held-session": topics, "test-held-session": topics}, []map[string]any{
		liveRow("priv-held-session", privateAndPublicHolders()["priv-held-session"]),
		liveRow("test-held-session", privateAndPublicHolders()["test-held-session"]),
	})
	handler = newSubscribersHandler(t, database, url)
	subscribers := func(path, reader string) []string {
		t.Helper()
		read := dispatchRequest(t, handler, http.MethodGet, path, nil, reader)
		if read.Code != http.StatusOK {
			t.Fatalf("%s reads %s: status=%d body=%s", reader, path, read.Code, read.Body.String())
		}
		var ids []string
		for _, row := range decodeBody[[]subscriber](t, read) {
			ids = append(ids, row.SessionID)
		}
		slices.Sort(ids)
		return ids
	}
	both := []string{"priv-held-session", "test-held-session"}
	for _, path := range []string{"/api/v1/issues/TEST-1/subscribers", "/api/v1/artifacts/" + document.ID + "/subscribers"} {
		if got := subscribers(path, "bob"); !slices.Equal(got, both) {
			t.Fatalf("bob reads %s as %v, want %v", path, got, both)
		}
		if got := subscribers(path, restrictedCarol); !slices.Equal(got, []string{"test-held-session"}) {
			t.Errorf("carol reads %s as %v, want test-held-session alone", path, got)
		}
	}
}

// heldProjectRead is the statement roleReach reads a workflow role's project by (projectOfRole):
// whether Dispatch holds the project its issue key names.
const heldProjectRead = "select exists (select 1 from projects where key = $1)"

// A read of whether a writer may reach a route that fails reads as that failure, never as a route
// that names nobody: the write is refused as a server fault, which a client may try again, and a
// send fails saying the read failed, and nothing is stored, sent or published for the route. Bob,
// PRIV's owner, who reaches PRIV's roles, routes TEST-1 to the reviewer of PRIV-1 and to
// priv-held-session, the live session that holds that role, and messages each, while every read of
// whether Dispatch holds a role's project fails. Each route write is answered 500 INTERNAL,
// not 400 ROUTE_INVALID, and TEST-1 keeps no route; each message fails with the text that says the
// read failed, naming the route, not with the listener's no-holder or no-live-session text, and the
// listener takes no send. The read failed for each write and each message, so the fault the test
// injects is the one each answer reports.
func TestAFailedReadOfAWritersReachIsNoInvalidRoute(t *testing.T) {
	t.Parallel()
	failing := &failingStatement{marker: heldProjectRead}
	listener := newQueueingListener(t, privateAndPublicHolders())
	handler, database, deps, _ := newRegisteredTestServer(t, testServerOptions{envoyURL: listener.url, tracer: failing})
	seedRestrictedCarol(t, handler, database, deps)
	for _, target := range []string{"role:legion-priv-priv-1-reviewer", "session:priv-held-session"} {
		before := failing.failed.Load()
		patched := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/TEST-1", map[string]any{"route": target}, "bob")
		if code, _ := refusalOf(t, patched); patched.Code != http.StatusInternalServerError || code != apicode.InternalError.Name() {
			t.Errorf("bob's route write %s while the read fails: status=%d body=%s, want 500 %s", target, patched.Code, patched.Body.String(), apicode.InternalError.Name())
		}
		if route := issueRoute(t, handler, "TEST-1"); route != nil {
			t.Errorf("after bob's route write %s while the read fails TEST-1's route is %q, want none", target, *route)
		}
		if failing.failed.Load() == before {
			t.Fatalf("setup: bob's route write %s read whether Dispatch holds the role's project with no failure", target)
		}

		before = failing.failed.Load()
		message := createIssueMessage(t, handler, "TEST-1", map[string]any{"body": "Read this.", "target": target, "delivery": "aside"}, "bob")
		if len(message.Deliveries) != 1 {
			t.Fatalf("bob's message to %s has attempts %#v, want one", target, message.Deliveries)
		}
		attempt := message.Deliveries[0]
		unread := "dispatch: could not read whether this post may reach " + target
		if attempt.State != model.DeliveryStateFailed || attempt.SessionID != "" || deref(attempt.Error) != unread || attempt.EnvelopeID != nil {
			t.Errorf("bob's message to %s while the read fails is %s (session %q, error %q, envelope %q), want it failed %q with no session and nothing kept",
				target, attempt.State, attempt.SessionID, deref(attempt.Error), deref(attempt.EnvelopeID), unread)
		}
		if failing.failed.Load() == before {
			t.Fatalf("setup: bob's message to %s read whether Dispatch holds the role's project with no failure", target)
		}
	}
	if sent := listener.sentTo("priv-held-session"); len(sent) != 0 {
		t.Errorf("the listener took sends %v, want none while the read fails", sent)
	}
}

// postProjectRead is the statement postProject reads a document's project by.
const postProjectRead = "select project_key from artifacts where id = $1"

// failingCarolViewerRead is a pgx tracer (storetest.Traced) that, while armed, runs each read of
// what restrictedCarol sees (access.VisibleProjectsSQL naming her, as access.RecordedViewer reads a
// stored post's author) on a context already cancelled, so the read fails, and counts them. A read
// naming another person, such as the caller's own that authenticates a request, runs.
type failingCarolViewerRead struct {
	armed  atomic.Bool
	failed atomic.Int32
}

func (f *failingCarolViewerRead) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if !f.armed.Load() || data.SQL != access.VisibleProjectsSQL || len(data.Args) == 0 {
		return ctx
	}
	switch person := data.Args[0].(type) {
	case *string:
		if person == nil || *person != restrictedCarol {
			return ctx
		}
	case string:
		if person != restrictedCarol {
			return ctx
		}
	default:
		return ctx
	}
	f.failed.Add(1)
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	return cancelled
}

func (*failingCarolViewerRead) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// Where a post's author does not see a Legion role's project, its reach of the role reads what the
// author sees and then the project the post is in (writerSeesProject), and a failure of either read
// is that failure, never a role the writer does not reach. Carol, restricted and listed on TEST
// alone, writes to the reviewer of PRIV-1, a private project she does not see:
//   - her message on TEST-1 fails no-holder, as a role she may not reach does (the control); bob
//     then retries it while every read of what carol sees fails, and the retry, which resolves her
//     message again as hers, fails with the text that says the read failed;
//   - her comment on a TEST document mentions the role while every read of a document's project
//     fails, and the mention fails with that text too.
//
// Each read failed at least once, so the fault the test injects is the one each attempt reports.
func TestAFailedReadOfWhatAWriterSeesOrOfItsPostsProjectIsNoUnreachedRole(t *testing.T) {
	t.Parallel()
	const role = "legion-priv-priv-1-reviewer"
	unread := "dispatch: could not read whether this post may reach role:" + role
	t.Run("what the author sees", func(t *testing.T) {
		t.Parallel()
		failing := &failingCarolViewerRead{}
		listener := newQueueingListener(t, privateAndPublicHolders())
		handler, database, deps, _ := newRegisteredTestServer(t, testServerOptions{envoyURL: listener.url, tracer: failing})
		seedRestrictedCarol(t, handler, database, deps)
		messageID, first := messageRole(t, handler, "TEST-1", role, restrictedCarol)
		if refused := listenerwire.NoRoleHolderError(role); first.State != model.DeliveryStateFailed || deref(first.Error) != refused {
			t.Fatalf("carol's message to role:%s is %s (error %q), want it failed %q, a role she may not reach",
				role, first.State, deref(first.Error), refused)
		}
		failing.armed.Store(true)
		retried := dispatchRequest(t, handler, http.MethodPost, "/api/v1/messages/"+messageID+"/deliveries", map[string]any{"delivery": "aside"}, "bob")
		failing.armed.Store(false)
		if retried.Code != http.StatusCreated {
			t.Fatalf("bob's retry of carol's message while the read of what she sees fails: status=%d body=%s, want 201", retried.Code, retried.Body.String())
		}
		if attempt := decodeBody[model.MessageDelivery](t, retried); attempt.State != model.DeliveryStateFailed || attempt.SessionID != "" ||
			deref(attempt.Error) != unread || attempt.EnvelopeID != nil {
			t.Errorf("bob's retry of carol's message to role:%s is %s (session %q, error %q, envelope %q), want it failed %q with no session and nothing kept",
				role, attempt.State, attempt.SessionID, deref(attempt.Error), deref(attempt.EnvelopeID), unread)
		}
		if failing.failed.Load() == 0 {
			t.Fatal("setup: bob's retry read what carol sees with no failure")
		}
	})
	t.Run("the post's project", func(t *testing.T) {
		t.Parallel()
		failing := &failingStatement{marker: postProjectRead}
		listener := newQueueingListener(t, privateAndPublicHolders())
		handler, database, deps, _ := newRegisteredTestServer(t, testServerOptions{envoyURL: listener.url, tracer: failing})
		seedRestrictedCarol(t, handler, database, deps)
		document := createProjectDocument(t, handler, "TEST", "A TEST document", "Its words.")
		comment := decodeMentionedComment(t, dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+document.ID+"/comments", map[string]any{
			"body": "Can the role explain this?", "delivery": "btw", "mentions": []map[string]any{{"target": "role:" + role}},
		}, restrictedCarol))
		settled := settledCommentDeliveries(t, database, comment.ID)
		if len(settled) != 1 {
			t.Fatalf("carol's mention of role:%s has attempts %#v, want one", role, settled)
		}
		if mention := settled[0]; mention.State != model.DeliveryStateFailed || mention.SessionID != nil ||
			deref(mention.Error) != unread || mention.EnvelopeID != nil {
			t.Errorf("carol's mention of role:%s on a TEST document is %s (session %q, error %q, envelope %q), want it failed %q with no session and nothing kept",
				role, mention.State, deref(mention.SessionID), deref(mention.Error), deref(mention.EnvelopeID), unread)
		}
		if failing.failed.Load() == 0 {
			t.Fatal("setup: carol's mention read the document's project with no failure")
		}
	})
}
