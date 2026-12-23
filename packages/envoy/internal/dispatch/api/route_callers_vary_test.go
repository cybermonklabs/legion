package api

// route_callers_vary_test.go is the part of pass (b) of
// TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmit that holds a 401 or a 403 the router does not
// make to a check the request or the server's own state decides: the checks of one value of a
// request (callerValueChecks), each sent again with that value changed to one it admits
// (callerVary), and the checks a handler makes of the server's own state (callerHandlerChecks),
// each sent again on a server whose state admits the caller.

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// callerValueCheck is a check a layer or a handler makes of one value of a request, which refuses a
// caller its route's rule admits with a 401 or a 403: its code, the check by name, the value it
// reads and why that refusal is no caller rule's. mounts, where it is not nil, is the mounts it
// gives the code on, for a code a caller rule also refuses with. layer, where it is not nil, says
// for which mounts and callers a layer of the router makes the check, not the handler: there the
// refused request sent again through the route's own chain must get the same answer with the
// handler not run. vary sends the same caller the request with that value changed to one the
// check admits, and answers what the world's server answered it, which must be a 2xx; or, where
// ruleAfter and the rule's late part judges the caller (callerRule.refusalIsLate), the rule's own
// refusal, which the varied request sent again through the route's own chain must get with the
// handler not run. Any other answer fails, a 400, a 404 or a 409 the edit itself causes among
// them, so a check that refuses whatever the value, a check of the caller alone, cannot pass as one
// of a value. unvaried, where it is not nil, says why a caller's value cannot be changed to one the
// check admits, where no state the world can make admits that caller at all: the judge varies it
// for every other caller of the mount.
type callerValueCheck struct {
	code              apicode.Code
	check, value, why string
	mounts            []string
	layer             func(mount callerMount, credential callerCredential) bool
	ruleAfter         bool
	vary              func(t *testing.T, v callerVary) callerReply
	unvaried          func(t *testing.T, v callerVary) string
}

// callerALayer is the layer of a check the router makes on every mount it gives its code on.
func callerALayer(callerMount, callerCredential) bool { return true }

// callerValueChecks is each check of a request value that the base refuses a caller with whose
// credential resolves, past the router's refusals, and how to change that value.
var callerValueChecks = []callerValueCheck{
	{code: apicode.ActorSessionMismatch, check: "bearerSessionActor, which the late parts of the session and daemon rules run as the handler does",
		value: "the writer the body's actor member names", why: "a credential that proved one session writes as that session; the body names another",
		// The late part of a Legion daemon's rule and of the step writer's, for a credential that
		// holds no person, and of callerOwnSession on a route the decoder does not read
		// (gateCallerRuleLate); the handler on every other mount.
		layer: func(mount callerMount, credential callerCredential) bool {
			switch kind := mount.rule().Kind; {
			case judgesItsWriterByBody(kind):
				return !credential.person
			case kind == callerOwnSession:
				return !mount.route.decoded()
			}
			return false
		},
		// With no actor named, the caller writes as the session its credential proved, which a
		// Legion daemon's late part then judges: a session that is no writer of the row is refused
		// there. A reply and an acceptance answer a delivery attempt only from the session it names
		// (answerCommentDelivery, answerMessageDelivery, acceptDelivery), so on either that
		// attempt is made the caller's (answersAttempt).
		ruleAfter: true,
		vary: func(t *testing.T, v callerVary) callerReply {
			built := v.fresh(t)
			if strings.HasSuffix(v.mount.pattern, "/reply") || strings.HasSuffix(v.mount.pattern, "/replies") || v.mount.acceptsAttempt() {
				v.answersAttempt(t, built)
			}
			return v.send(t, callerBodyEdited(t, built.send, func(body map[string]any) { delete(body, "actor") }), built.target)
		},
		// An acceptance is taken only of a direct message to the accepting session, and a session
		// whose id no route reads, a Legion daemon's, is sent none (model.ParseRoute).
		unvaried: func(t *testing.T, v callerVary) string {
			session := v.credentialActor(t, v.built).ID
			if _, err := model.ParseRoute("session:" + session); v.mount.acceptsAttempt() && err != nil {
				return "no message is sent to a session whose id no route reads, a Legion daemon's, so none is its own to accept"
			}
			return ""
		}},
	{code: apicode.NotAuthor, check: "the author check of an ask's, a comment's or a message's edit",
		value: "the object the path names", why: "only its author edits it, which the stored row says",
		vary: func(t *testing.T, v callerVary) callerReply {
			built := v.fresh(t)
			table := map[string]string{"asks": "asks", "comments": "comments", "messages": "messages"}[v.mount.segmentBefore("{id}")]
			v.exec(t, `update `+table+` set author = $2::jsonb where id = $1::uuid`, v.mount.pathValue(built.send.target, "{id}"), v.recorded(t, built))
			return v.send(t, built.send, built.target)
		}},
	{code: apicode.RetractionForbidden, check: "the retraction of a check result (results_retract.go)",
		value: "the result the path names", why: "only the session that recorded it, the claimant of its issue or a person retracts it, which the stored row says",
		vary: func(t *testing.T, v callerVary) callerReply {
			built := v.fresh(t)
			var recorder model.Actor
			if err := json.Unmarshal(v.recorded(t, built), &recorder); err != nil {
				t.Fatalf("read the caller's recorded actor: %v", err)
			}
			v.exec(t, `update check_results set session = $2 where id = $1::uuid`, v.mount.pathValue(built.send.target, "{id}"), recorder.ID)
			return v.send(t, built.send, built.target)
		}},
	{code: apicode.SearchRecordNotYours, check: "the opened hit of a search record (search_opened_hits.go)",
		value: "the search record the path names", why: "only the caller who searched writes its opened hits, which the stored record says",
		vary: func(t *testing.T, v callerVary) callerReply {
			search, hit := v.ownSearch(t)
			send := v.built.send.rekeyed()
			send.target = strings.Replace(v.mount.pattern, "{id}", search, 1)
			send.body, send.raw = map[string]any{"kind": hit.Kind, "id": hit.ID, "rank": 1}, nil
			return v.send(t, send, v.built.target)
		}},
	{code: apicode.SettleNotPermitted, check: "settleNode (maySettle)",
		value: "the proposal the path names", why: "a caller who is not a person settles only a proposal whose stored author it proves",
		vary: func(t *testing.T, v callerVary) callerReply {
			built := v.fresh(t)
			kind, id, _ := strings.Cut(v.mount.pathValue(built.send.target, "{id}"), "/")
			v.exec(t, `update graph_nodes set made_by = $3::jsonb where kind = $1 and id = $2`, kind, id, v.recorded(t, built))
			return v.send(t, built.send, built.target)
		}},
	{code: apicode.ReaderWordsForbidden, check: "the read of a reader's recorded words (reader_words.go)",
		value: "the reader the query names", why: "a person reads their own words alone, and the query names another person",
		vary: func(t *testing.T, v callerVary) callerReply {
			var reader model.Actor
			if err := json.Unmarshal(v.recorded(t, v.built), &reader); err != nil {
				t.Fatalf("read the caller's recorded actor: %v", err)
			}
			return v.send(t, callerQueryEdited(v.built.send, func(query url.Values) { query.Set("reader", reader.ID) }), v.built.target)
		}},
	{code: apicode.IssueCreateScopeRequired, check: "the issue-create scope's project check (refuseIssueCreateWithoutScope)",
		value: "the body's project", why: "the rule admits a credential that holds issue-create, which creates issues in the one project it names alone",
		mounts: callerIssueCreateMounts,
		// The create moved to the credential's own project is sent past the near-copy check
		// (force): earlier creates made there hold the same title.
		vary: func(t *testing.T, v callerVary) callerReply {
			built := v.fresh(t)
			actor, _, err := v.w.served.optionalActor(v.kind.present(t, v.w, built.send.rekeyed(), built.target))
			switch {
			case err != nil:
				v.sent.unsent = fmt.Sprintf("its credential does not resolve: %v", err)
				return callerReply{}
			case actor.Credential == nil || len(actor.Credential.Projects) != 1:
				v.sent.unsent = "its credential names no one project to move the create to"
				return callerReply{}
			}
			return v.send(t, callerBodyEdited(t, built.send, func(body map[string]any) {
				body["project"], body["force"] = actor.Credential.Projects[0], true
			}), built.target)
		}},
	{code: apicode.SessionScope, check: "gateV2Authorities, the sessions a /api/v2 body names (sessionAddressing)",
		value: "the session of each `agent` item of the body", why: "a broker token of one session writes the agent mark of that session alone, whatever scopes it holds",
		mounts: []string{"PATCH /api/v2/me/marks"}, layer: callerALayer,
		vary: func(t *testing.T, v callerVary) callerReply {
			built := v.fresh(t)
			var session model.Actor
			if err := json.Unmarshal(v.recorded(t, built), &session); err != nil {
				t.Fatalf("read the caller's recorded actor: %v", err)
			}
			return v.send(t, callerBodyEdited(t, built.send, func(body map[string]any) {
				items, _ := body["items"].([]any)
				for _, item := range items {
					if mark, _ := item.(map[string]any); mark["kind"] == "agent" {
						mark["id"] = session.ID
					}
				}
			}), built.target)
		}},
	callerAuthority("GET /api/v2/projects", "the query's include=default_assignee, the person each project defaults to, which only a credential holding person reads",
		func(t *testing.T, v callerVary) callerReply {
			return v.send(t, callerQueryEdited(v.built.send, func(query url.Values) { query.Del("include") }), v.built.target)
		}),
	callerAuthority("GET /api/v2/agents/{session_id}/artifacts", "the query's slug left out: the list of a conversation's files, where naming one file reads it without person",
		func(t *testing.T, v callerVary) callerReply {
			return v.send(t, callerQueryEdited(v.built.send, func(query url.Values) { query.Set("slug", v.w.drive.values["fileSlug"]) }), v.built.target)
		}),
	callerAuthority("PATCH /api/v2/asks/{id}", "the body's asked_of, which hands the ask to a person (askAskedOfAuthority)",
		// The caller made the ask's author too, as only its author rewords it (rewordAsk).
		func(t *testing.T, v callerVary) callerReply {
			built := v.fresh(t)
			v.exec(t, `update asks set author = $2::jsonb where id = $1::uuid`, v.mount.pathValue(built.send.target, "{id}"), v.recorded(t, built))
			return v.send(t, callerBodyEdited(t, built.send, func(body map[string]any) {
				delete(body, "asked_of")
				body["question"] = "Which way does the tour go now?"
			}), built.target)
		}),
	callerAuthority("PATCH /api/v2/projects/{key}", "the body's default_assignee, or its proven_sessions set to false, which a person decides",
		func(t *testing.T, v callerVary) callerReply {
			built := v.fresh(t)
			return v.send(t, callerBodyEdited(t, built.send, func(body map[string]any) {
				delete(body, "default_assignee")
				delete(body, "proven_sessions")
			}), built.target)
		}),
	callerAuthority("PUT /api/v2/asks/{id}/state", "the body's state answered or declined, a person's answer (askAnsweredAuthority, askDeclinedAuthority)",
		func(t *testing.T, v callerVary) callerReply {
			built := v.fresh(t)
			return v.send(t, callerBodyEdited(t, built.send, func(body map[string]any) {
				clear(body)
				body["state"], body["reason"] = "resolved", "Settled on the issue."
			}), built.target)
		}),
	callerAuthority("PUT /api/v2/credential-requests/{id}/state", "the body's state: approved or denied, which needs person and approve, or dismissed, which needs person",
		// On the request's own record: a fresh build would answer the broker's one machine-login
		// lookup with a record of its own, which every caller after this one would then be sent.
		func(t *testing.T, v callerVary) callerReply {
			record := v.mount.pathValue(v.built.send.target, "{id}")
			v.w.tour.secrets.answer(http.MethodPost, "/v1/credential-requests/"+record+"/dismiss", http.StatusOK, map[string]any{
				"record_id": record, "dismissed_by": "alice", "dismissed_at": "2026-11-19T00:00:00Z",
			})
			return v.send(t, callerBodyEdited(t, v.built.send, func(body map[string]any) {
				clear(body)
				body["state"] = "dismissed"
			}), v.built.target)
		}),
}

// callerAuthority is the check of an authority rule of mount's route (gateV2Authorities), which
// refuses 403 OAUTH_SCOPE_REQUIRED a credential that lacks the scope value needs: a scope that one
// value of a request needs is a rule of the route's Authorities, not of its caller rule, which
// implies no scope on these routes.
func callerAuthority(mount, value string, vary func(t *testing.T, v callerVary) callerReply) callerValueCheck {
	return callerValueCheck{code: apicode.OAuthScopeRequired, check: "gateV2Authorities, an authority rule of the route", value: value,
		why: "the route's caller rule implies no scope; the scope is one this value of the request needs", mounts: []string{mount},
		layer: callerALayer, vary: vary}
}

// valueCheck is the check of callerValueChecks that gave reply on the mount.
func (mount callerMount) valueCheck(reply callerReply) (callerValueCheck, bool) {
	for _, check := range callerValueChecks {
		if reply.code == mount.codeName(check.code) && (check.mounts == nil || slices.Contains(check.mounts, mount.name())) {
			return check, true
		}
	}
	return callerValueCheck{}, false
}

// moved judges moved, what the request whose value check's vary changed was answered: a 2xx; or,
// where check.ruleAfter and the table says the rule refuses the varied request in its late part
// (callerRuleTable), the rule's own refusal, which the varied request sent again through the
// route's own chain must get with the handler not run, and which, on a keyed write, is keyless for
// either request. It answers that answer in words, or what it wants where it is neither.
func (v callerVary) moved(t *testing.T, check callerValueCheck, moved callerReply) (string, bool) {
	t.Helper()
	if moved.succeeded() {
		return "a 2xx", true
	}
	rule := v.mount.rule()
	code := rule.refusalCode()
	call, resolves := v.w.callOf(t, v.mount, v.kind, v.sent.send, v.sent.target)
	if !resolves || !check.ruleAfter || code.IsZero() {
		return "a 2xx", false
	}
	if call.admission(v.w, v.mount) != callerRefusesLate {
		return "a 2xx", false
	}
	name := v.mount.codeName(code)
	wanted := "a 2xx or the caller rule's own 403 " + name + " from its late part, with the handler not run"
	if moved.status != http.StatusForbidden || moved.code != name {
		return wanted, false
	}
	request := v.kind.present(t, v.w, v.sent.send.rekeyed(), v.sent.target)
	key := request.Header.Get(contracts.IdempotencyKeyHeader)
	reply, ran := v.w.probe(t, v.mount, request)
	if ran > 0 || reply.status != moved.status || reply.code != name {
		return fmt.Sprintf("%s, and through the route's own chain it was answered %s and ran the handler %d times", wanted, reply, ran), false
	}
	if keyedMethod(v.mount.route) && (!v.w.keyless(t, moved, v.sent.key) || !v.w.keyless(t, reply, key)) {
		return fmt.Sprintf("%s, naming no Idempotency-Key and leaving no row under the key its request sent; through the route's own chain it was answered %s", wanted, reply), false
	}
	return "the caller rule's own 403 " + name + " from its late part", true
}

// callerHandlerCheck is a check a handler makes of the server's own state, not of a value of the
// request, which refuses a caller its route's rule admits and which the handler alone holds by
// decision: its code, the check by name, the mounts it gives the code on and why no rule holds it.
// admit sends the same caller the same request on a server whose state the check admits, which
// must answer it a 2xx.
type callerHandlerCheck struct {
	code       apicode.Code
	check, why string
	mounts     []string
	admit      func(t *testing.T, v callerVary) callerReply
}

// callerHandlerChecks is each decided check of the server's own state that the base refuses a
// caller with whose credential resolves, past the router's refusals.
var callerHandlerChecks = []callerHandlerCheck{
	{code: apicode.BrowserSignInRequired, check: "the handler's check of the deployment's sign-in (github_account.go)",
		why:    "the browser rule admits any person at a browser, and the handler alone reads whether the deployment's sign-in holds a verified principal for that browser",
		mounts: []string{"GET /api/v1/me/github-account", "DELETE /api/v1/me/github-account", "GET /api/v2/me/github-account", "DELETE /api/v2/me/github-account"},
		admit: func(t *testing.T, v callerVary) callerReply {
			var person model.Actor
			if err := json.Unmarshal(v.recorded(t, v.built), &person); err != nil {
				t.Fatalf("read the caller's recorded actor: %v", err)
			}
			signIn := v.w.served.deps.Identity
			v.w.served.deps.Identity = callerVerified{PrincipalIdentity: signIn.(identity.PrincipalIdentity), login: person.ID}
			defer func() { v.w.served.deps.Identity = signIn }()
			return v.send(t, v.built.send.rekeyed(), v.built.target)
		}},
	{code: apicode.StepWriter, check: "the step write's and the commits write's hold of a person to the issue's assignee and to an acceptance run that person makes (refuseAllButTheAssignee, workflowstore.PutOwnAcceptance)",
		why: "the step writer's rule admits every credential that holds person, and only the write's transaction reads the issue's assignee and the run its write names",
		mounts: []string{"PUT /api/v1/issues/{key}/steps/{id}", "PUT /api/v2/issues/{key}/steps/{id}",
			"PUT /api/v1/issues/{key}/steps/{id}/commit-set", "PUT /api/v2/issues/{key}/steps/{id}/commit-set"},
		admit: func(t *testing.T, v callerVary) callerReply {
			person := v.credentialActor(t, v.built)
			login := person.ID
			if person.Owner != nil {
				login = *person.Owner
			}
			key := v.mount.pathValue(v.built.send.target, "{key}")
			v.exec(t, `update issues set assignee = $2 where key = $1`, key, login)
			send := v.built.send.rekeyed()
			send.target = callerFilled(t, v.mount.pattern, map[string]string{"key": key, "id": uuid.NewString()}, nil)
			acceptance := map[string]any{"task": "a", "step": 2, "kind": "step", "role": "acceptance", "generation": 1}
			if strings.HasSuffix(v.mount.pattern, "/commit-set") {
				acceptance["end_commit"] = strings.Repeat("a", 40)
			} else {
				acceptance["started_at"] = time.Now().UTC().Format(time.RFC3339)
			}
			send.body, send.raw = acceptance, nil
			return v.send(t, send, v.built.target)
		}},
	{code: apicode.ProjectOwnerRequired, check: "the access writes' hold of the caller to the project's owner or an administrator (mayChangeAccess)",
		why: "the access writes admit every credential that holds person and approve, and only the write's transaction reads the project's owner, under the locks an access write takes (writeProjectAccess)",
		mounts: []string{"PUT /api/v1/projects/{key}/access", "PUT /api/v2/projects/{key}/access",
			"PUT /api/v1/projects/{key}/access/persons/{email}", "PUT /api/v2/projects/{key}/access/persons/{email}",
			"DELETE /api/v1/projects/{key}/access/persons/{email}", "DELETE /api/v2/projects/{key}/access/persons/{email}"},
		admit: func(t *testing.T, v callerVary) callerReply {
			person := v.credentialActor(t, v.built)
			login := person.ID
			if person.Owner != nil {
				login = *person.Owner
			}
			key := v.mount.pathValue(v.built.send.target, "{key}")
			var owner *string
			if err := v.w.database.Pool.QueryRow(context.Background(), `select owner from projects where key = $1`, key).Scan(&owner); err != nil {
				t.Fatalf("read %s's owner: %v", key, err)
			}
			v.exec(t, `update projects set owner = $2 where key = $1`, key, login)
			defer v.exec(t, `update projects set owner = $2 where key = $1`, key, owner)
			return v.send(t, v.built.send.rekeyed(), v.built.target)
		}},
}

// handlerCheck is the check of callerHandlerChecks that gave reply on the mount.
func (mount callerMount) handlerCheck(reply callerReply) (callerHandlerCheck, bool) {
	for _, check := range callerHandlerChecks {
		if reply.code == mount.codeName(check.code) && slices.Contains(check.mounts, mount.name()) {
			return check, true
		}
	}
	return callerHandlerCheck{}, false
}

// succeeded is whether the reply is a 2xx.
func (reply callerReply) succeeded() bool {
	return reply.status >= http.StatusOK && reply.status < http.StatusMultipleChoices
}

// callerVary is one refused send that a value check's vary or a handler check's admit sends again:
// the world, the mount, the kind of caller and the request it was refused, and the request send
// last sent in its place (callerSent).
type callerVary struct {
	w     *callerWorld
	mount callerMount
	kind  capturedCaller
	built callerBuilt
	sent  *callerSent
}

// callerSent is the request a vary sent, without its credential, and the Idempotency-Key it sent as
// its caller presented it, or, where it sent no request, unsent: why the value could not be
// changed to one the check admits.
type callerSent struct {
	send   callerSend
	target callerTarget
	key    string
	unsent string
}

// callerVaryBuilds is the valid request of every mount (callerRequests), which a vary builds again
// on a target of its own.
var callerVaryBuilds struct {
	once     sync.Once
	requests map[string]callerRequest
}

// fresh is the mount's request built again on its world: on a target of its own for a write, so
// what the changed request does is seen by no caller after it.
func (v callerVary) fresh(t *testing.T) callerBuilt {
	t.Helper()
	callerVaryBuilds.once.Do(func() { callerVaryBuilds.requests = callerRequests(t, callerMounts(t)) })
	return callerVaryBuilds.requests[v.mount.name()](t, v.w, v.mount)(t)
}

// send sends send under a key of its own to the world's server as the kind of caller, keeps what it
// sent as the one sent, and answers what it answered. On a route whose body declares an actor, a bearer that proves no
// session names the session it writes as (callerSend.bearerActor): the handler refuses one whose
// body names none 400 ACTOR_KIND (requestWriter), which no value it varies could admit.
func (v callerVary) send(t *testing.T, send callerSend, target callerTarget) callerReply {
	t.Helper()
	send.bearerActor = send.bearerActor || declaresActor(v.mount.route.Body)
	send = send.rekeyed()
	request := v.kind.present(t, v.w, send, target)
	*v.sent = callerSent{send: send, target: target, key: request.Header.Get(contracts.IdempotencyKeyHeader)}
	return v.w.send(t, v.mount, request)
}

// declaresActor is whether body, as its route declares it, has an actor member, as the decoder
// reads one (membersDeclaredBy, declaresMember): in the Go type it is decoded into, or in one of
// its union's arms.
func declaresActor(body requestBody) bool {
	types := []any{body.Type}
	for _, arm := range body.Arms {
		types = append(types, arm)
	}
	for _, value := range types {
		if value != nil && declaresMember(membersDeclaredBy(reflect.TypeOf(value)), "actor") {
			return true
		}
	}
	return false
}

// answersAttempt makes the caller's session the one delivery attempt 1 of the comment or the
// message built's path names was sent to, as its reply is answered only from that session; and,
// for an acceptance of that attempt, the session the message is a direct message to, as only such
// a message is taken as that session's turn (acceptDirect).
func (v callerVary) answersAttempt(t *testing.T, built callerBuilt) {
	t.Helper()
	var session model.Actor
	if err := json.Unmarshal(v.recorded(t, built), &session); err != nil {
		t.Fatalf("read the caller's recorded actor: %v", err)
	}
	id := v.mount.pathValue(built.send.target, "{id}")
	deliveries := map[string][2]string{"comments": {"comment_deliveries", "comment_id"}, "messages": {"message_deliveries", "message_id"}}[v.mount.segmentBefore("{id}")]
	v.exec(t, `update `+deliveries[0]+` set session_id = $2 where `+deliveries[1]+` = $1::uuid and attempt = 1`, id, session.ID)
	if v.mount.acceptsAttempt() {
		v.exec(t, `update messages set target = 'session:' || $2 where id = $1::uuid and in_reply_to is null`, id, session.ID)
	}
}

// acceptsAttempt is whether the mount accepts a message's delivery attempt, on /api/v1 or /api/v2
// (acceptDelivery, putDeliveryStateV2).
func (mount callerMount) acceptsAttempt() bool {
	return strings.Contains(mount.pattern, "/deliveries/{attempt}/")
}

// recorded is the actor a write of the caller records, as JSON, with no credential
// (model.Actor.Recorded): the writer built's request names as a varied request names it
// (callerVary.send), where the caller's credential records that writer (recordedActor), and
// otherwise the actor that credential resolves to.
func (v callerVary) recorded(t *testing.T, built callerBuilt) []byte {
	t.Helper()
	send := built.send.rekeyed()
	send.bearerActor = send.bearerActor || declaresActor(v.mount.route.Body)
	presented := v.kind.present(t, v.w, send, built.target)
	actor, human := v.resolve(t, presented)
	var body struct {
		Actor *model.Actor `json:"actor"`
	}
	if presented.Body != nil {
		if raw, err := io.ReadAll(presented.Body); err == nil {
			_ = json.Unmarshal(raw, &body)
		}
	}
	if written, err := recordedActor(presented, actor, human, body.Actor); err == nil {
		actor = written
	}
	encoded, err := json.Marshal(actor.Recorded())
	if err != nil {
		t.Fatalf("encode %s's actor: %v", v.kind.id, err)
	}
	return encoded
}

// credentialActor is the actor the caller's credential resolves to on built's request, with no
// credential (model.Actor.Recorded): the person a personal token acts for, not the session its
// body names.
func (v callerVary) credentialActor(t *testing.T, built callerBuilt) model.Actor {
	t.Helper()
	actor, _ := v.resolve(t, v.kind.present(t, v.w, built.send.rekeyed(), built.target))
	return actor.Recorded()
}

// resolve is the actor presented's credential resolves to (optionalActor), and whether it is a
// person at a browser.
func (v callerVary) resolve(t *testing.T, presented *http.Request) (model.Actor, bool) {
	t.Helper()
	actor, human, err := v.w.served.optionalActor(presented)
	if err != nil {
		t.Fatalf("resolve %s: %v", v.kind.id, err)
	}
	return actor, human
}

// exec runs statement on the world's database, which must change exactly one row.
func (v callerVary) exec(t *testing.T, statement string, args ...any) {
	t.Helper()
	changed, err := v.w.database.Pool.Exec(context.Background(), statement, args...)
	if err != nil || changed.RowsAffected() != 1 {
		t.Fatalf("change the value (%s %v): %d rows, %v", statement, args, changed.RowsAffected(), err)
	}
}

// ownSearch is a search of the caller's own, made through the world's server, its record's id and
// its first hit. An issue the search finds is made first in a project of the tour's and in the
// other project, which a restricted member sees alone, the second past the near-copy check of the
// ones before it (force). A search that hit nothing answers a hit no rank holds, which the route
// refuses, so the vary that sent it fails.
func (v callerVary) ownSearch(t *testing.T) (string, displaymodel.SearchResult) {
	t.Helper()
	v.w.tour.issue(t)
	created := dispatchRequest(t, v.w.handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": callerOtherProject, "title": "A toured issue", "spec": "# Spec\n\nA passage the tour reads.", "force": true,
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create an issue of %s: status=%d body=%s", callerOtherProject, created.Code, cutBody(created.Body.String()))
	}
	awaitSettled(t, v.w.database, decodeBody[tourIssue](t, created).Document)
	response := httptest.NewRecorder()
	v.w.handler.ServeHTTP(response, v.kind.present(t, v.w, callerSend{method: http.MethodGet, target: "/api/v2/search-results?q=toured+issue"}, v.built.target))
	if response.Code != http.StatusOK {
		t.Fatalf("search as %s: status=%d body=%s", v.kind.id, response.Code, cutBody(response.Body.String()))
	}
	answer := decodeBody[searchResultsV2](t, response)
	awaitBackgroundWrites(t, v.w.served)
	if len(answer.Items) == 0 {
		return answer.SearchID, displaymodel.SearchResult{Kind: "issue", ID: "NONE-1"}
	}
	return answer.SearchID, answer.Items[0]
}

// segmentBefore is the literal segment of the mount's pattern just before wildcard.
func (mount callerMount) segmentBefore(wildcard string) string {
	segments := strings.Split(mount.pattern, "/")
	if at := slices.Index(segments, wildcard); at > 0 {
		return segments[at-1]
	}
	return ""
}

// pathValue is the value target holds at wildcard of the mount's pattern, such as {id}, unescaped.
func (mount callerMount) pathValue(target, wildcard string) string {
	return mount.pathValues(target)[strings.Trim(wildcard, "{}")]
}

// pathValues is each wildcard of the mount's pattern by its name with the value target holds
// there, unescaped, as the mux sets them: a {name...} wildcard holds the rest of the path.
func (mount callerMount) pathValues(target string) map[string]string {
	path, _, _ := strings.Cut(target, "?")
	values := strings.Split(path, "/")
	named := map[string]string{}
	for at, segment := range strings.Split(mount.pattern, "/") {
		name, wildcard := strings.CutPrefix(segment, "{")
		if !wildcard || at >= len(values) {
			continue
		}
		name = strings.TrimSuffix(name, "}")
		value := values[at]
		if rest, ok := strings.CutSuffix(name, "..."); ok {
			name, value = rest, strings.Join(values[at:], "/")
		}
		if unescaped, err := url.PathUnescape(value); err == nil {
			named[name] = unescaped
		}
	}
	return named
}

// callerBodyEdited is send with its JSON body decoded, edited and sent as JSON.
func callerBodyEdited(t *testing.T, send callerSend, edit func(body map[string]any)) callerSend {
	t.Helper()
	encoded := send.raw
	if encoded == nil {
		var err error
		if encoded, err = json.Marshal(send.body); err != nil {
			t.Fatalf("encode the body of %s %s: %v", send.method, send.target, err)
		}
	}
	body := map[string]any{}
	if err := json.Unmarshal(encoded, &body); err != nil {
		t.Fatalf("the body of %s %s is no JSON object: %v", send.method, send.target, err)
	}
	edit(body)
	send.body, send.raw, send.contentType = body, nil, ""
	return send
}

// callerQueryEdited is send with its query edited.
func callerQueryEdited(send callerSend, edit func(query url.Values)) callerSend {
	path, raw, _ := strings.Cut(send.target, "?")
	query, _ := url.ParseQuery(raw)
	edit(query)
	send.target = path
	if encoded := query.Encode(); encoded != "" {
		send.target += "?" + encoded
	}
	return send
}
