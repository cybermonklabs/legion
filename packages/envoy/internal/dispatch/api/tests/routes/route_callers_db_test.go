//go:build testhooks

package routes_test

import (
	"context"
	"fmt"
	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apptest/callerfixture"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"net/http"
	"slices"
	"strings"
	"testing"
)

func init() {
	callerRuleChecks = &callerRuleCheck{decided: callerDecided, judge: callerJudge,
		witnesses: callerWitnesses, unreached: callerWitnessUnreached, passes: []string{passGate, passMalformed, passRuleTable}}
}

const (
	passGate      = "pass (b): each refusal is the router's, before the handler, or a listed check of a request value"
	passMalformed = "pass (c): a caller the router refuses before reading its request is refused whatever its query, body and path ids"
	passRuleTable = "pass (d): each route's rule admits and refuses each caller as callerRuleTable states"
)

const (
	decisionBeforeSight = "decided difference at point 4 of dispatch://INFRA-7328/comment/1ab99368-fa98-42ea-a453-4dfe23f33cbc: " +
		"the caller gate answers a member before the sight gate"
	decisionFollowerHidden = "decided difference in class 1 of R1 of spec v11, at dispatch://INFRA-7328/comment/a38bc0d2-13ac-4fdd-9e65-305ba71f0504: " +
		"the follower rule refuses an ask that E1 marked hidden as it refuses a missing one"
	decisionDaemonPerson = "decided difference in class 2 of R1 of spec v11 (dispatch://INFRA-7328/spec#b-r-declared), " +
		"for the reason of dispatch://INFRA-7328/comment/34617589-2345-432c-9cc5-f5ea40a93c36: a Legion daemon's rule refuses " +
		"a credential that holds person before E1's layers"
	decisionBeforeActorCheck = "decided difference in class 2 of R1 of spec v11 (dispatch://INFRA-7328/spec#b-r-declared): " +
		"an early check of the rule refuses before the base's actor check"
	decisionNodeHidden = "decided difference in R1 of dispatch://INFRA-9882/spec: " +
		"the whole references read and the list of a node's lenses answer a node the caller may not read as one nobody holds"
	decisionUnkeyed = "decided difference at dispatch://INFRA-7328/comment/9c6bc8d8-141c-4c4c-98ac-8d83f33fb022: " +
		"a request with no credential gets the rule's 401 whether or not it carries an Idempotency-Key"
	decisionKeyUnnamed = "decided difference at dispatch://INFRA-7328/comment/0a781c73-b398-4c8a-aac7-f7e1500fd7e7: " +
		"the router's refusal of a keyed write names no key and stores nothing under it"
	decisionSessionOfAnotherPerson = "decided difference at dispatch://INFRA-3905/comment/6bb1fdba-62f7-4d72-aa11-0959c8916838: " +
		"a credential without the person scope reads no answers of a session that a secrets-broker token proved last for another person"
)

func callerDecided(mount callerfixture.CallerMount, kind callerfixture.CapturedCaller, want callerAnswer, got callerfixture.CallerReply, base, public, backlinks func(string) (callerAnswer, bool)) (string, callerfixture.CallerReply, bool) {
	rule := callerMountRule(mount)
	if slices.Contains(readsOfANamedNode, mount.Name()) && want.Status == http.StatusOK {
		if issue, ok := backlinks(kind.Id); ok && issue.Status == http.StatusNotFound {
			missing := callerReplyRefusedAs(want.Reply(), callerfixture.CallerReply{Status: http.StatusNotFound, Code: mount.CodeName(apicode.NotFound)})
			missing.CacheControl = ""
			return decisionNodeHidden, missing, true
		}
	}
	switch kind.Id {
	case "restricted", "outsider":
		sight := want.Status == http.StatusNotFound ||
			want.Status == http.StatusForbidden && want.Code == mount.CodeName(apicode.RestrictedMember)
		if browser, refused := callerMountRefusesAlicesBrowser(mount, base); sight && refused {
			return decisionBeforeSight, callerReplyRefusedAs(want.Reply(), browser), true
		}
	case "personal-person", "personal-person-login", "personal-person-approve", "person-elsewhere":
		decision := ""
		switch {
		case want.Status == http.StatusForbidden && want.Code == mount.CodeName(apicode.ActorSessionMismatch):
			decision = decisionBeforeActorCheck
		case want.Status == http.StatusNotFound && want.Code == mount.CodeName(apicode.IssueNotFound):
			decision = decisionDaemonPerson
		}
		if browser, refused := callerMountRefusesAlicesBrowser(mount, base); decision != "" && refused &&
			(daemonRule(rule.Kind) || rule.Kind == routing.CallerIssuePlan && slices.Contains(callerfixture.CallerIssuePlanMounts, mount.Name())) {
			return decision, callerReplyRefusedAs(want.Reply(), browser), true
		}
	case "none-unkeyed":
		if keyed, ok := base("none"); ok && keyed.Status == http.StatusUnauthorized && keyed.Reply() != want.Reply() {
			return decisionUnkeyed, callerReplyRefusedAs(want.Reply(), keyed.Reply()), true
		}
	case "personal-noscope":
		refused := got.Status == http.StatusForbidden && got.Code == mount.CodeName(apicode.ActorSessionMismatch)
		if refused && want.Status == http.StatusOK && slices.Contains(callerSessionAnswersMounts, mount.Name()) {
			return decisionSessionOfAnotherPerson, callerReplyRefusedAs(want.Reply(), got), true
		}
	}
	if rule.Kind == routing.CallerResultSupersession {
		// Supersession keeps hidden results missing and echoes keys on caller refusals.
		return "", callerfixture.CallerReply{}, false
	}
	if code := core.CallerRuleRefusalCodeForTest(rule); want.Status == http.StatusNotFound && want.Projects == "" && !code.IsZero() && api.ServerHeldByTheHiddenTargetCheckForTest(&api.ServerForTest{Server: &core.Server{}}, mount.Route) {
		if seen, ok := public(kind.Id); ok && seen.Status == http.StatusForbidden && seen.Code == mount.CodeName(code) {
			if rule.Kind == routing.CallerFollower {
				return decisionFollowerHidden, callerReplyRefusedAs(want.Reply(), seen.Reply()), true
			}
			return decisionBeforeSight, callerReplyRefusedAs(want.Reply(), seen.Reply()), true
		}
	}
	if expected := want.Reply(); expected.NamesKey && expected.Status >= http.StatusBadRequest {
		expected.NamesKey = false
		if got == expected {
			return decisionKeyUnnamed, expected, true
		}
	}
	return "", callerfixture.CallerReply{}, false
}

var readsOfANamedNode = []string{"GET /api/v1/references", "GET /api/v2/references", "GET /api/v1/lenses", "GET /api/v2/lenses"}

func callerReplyRefusedAs(reply callerfixture.CallerReply, refusal callerfixture.CallerReply) callerfixture.CallerReply {
	reply.Status, reply.Code, reply.NamesKey = refusal.Status, refusal.Code, false
	return reply
}

func callerMountRefusesAlicesBrowser(mount callerfixture.CallerMount, base func(string) (callerAnswer, bool)) (callerfixture.CallerReply, bool) {
	rule := callerMountRule(mount)
	code := core.CallerRuleRefusalCodeForTest(rule)
	browser, ok := base("cookie")
	if !ok || code.IsZero() || refusalIsLate(rule, true) || browser.Status != http.StatusForbidden || browser.Code != mount.CodeName(code) {
		return callerfixture.CallerReply{}, false
	}
	return browser.Reply(), true
}

type callerCredential struct {
	resolves, person, hidden bool
	session                  bool
	admission, ruleAdmission callerAdmission
	unasked                  error
}

func callerWorldCredentialOf(w *callerfixture.CallerWorld, t *testing.T, mount callerfixture.CallerMount, kind callerfixture.CapturedCaller, built callerfixture.CallerBuilt) callerCredential {
	t.Helper()
	call, resolves := callerWorldCallOf(w, t, mount, kind, built.Send, built.Target)
	if !resolves {
		return callerCredential{}
	}
	credential := callerCredential{resolves: true, person: call.Holds(model.ScopePerson), hidden: call.hidden, session: api.ProvesControllerSessionForTest(call.actor)}
	credential.admission = call.admission(w, mount)
	asked := kind.Present(t, w, callerSendRekeyed(built.Send), built.Target)
	for name, value := range call.path {
		asked.SetPathValue(name, value)
	}
	route := mount.Route
	if mount.Socket {
		route = *core.NewApiRouteForTest(core.ApiRouteFieldsForTest{RouteRow: core.RouteRowForTest{Method: mount.Method, Pattern: mount.Pattern, Caller: callerMountRule(mount)}})
	}
	if core.ApiRouteDecodedForTest(route) {
		decoded, err := api.DecodeV2RequestForTest(asked, route)
		if err != nil {
			credential.unasked = fmt.Errorf("the route's decoder refuses the request: %w", err)
			return credential
		}
		asked = decoded
	}
	credential.ruleAdmission = callerExpect(callerRuleAdmits(w.Served, route, asked, call.actor, call.human))
	return credential
}

var limitedTokenRefusals = []apicode.Code{apicode.ReadOnlyToken, apicode.AsOfTokenNotServed, apicode.ResultsOnlyToken, apicode.ApproveOnlyToken, apicode.DeploysOnlyToken}

func callerMountRouterRefusal(mount callerfixture.CallerMount, reply callerfixture.CallerReply, credential callerCredential) (string, bool) {
	switch {
	case !credential.resolves && reply.Status == http.StatusUnauthorized:
		return "a credential that does not resolve, 401", true
	case !credential.resolves:
		return "", false
	case reply.Status == http.StatusConflict && reply.Code == mount.CodeName(apicode.LoginChanged):
		return "the login check of a write, 409 " + reply.Code, true
	case reply.Status == http.StatusForbidden && reply.Code == mount.CodeName(apicode.SignInRequired):
		return "the sign-in check of a write, 403 " + reply.Code, true
	case reply.Status == http.StatusForbidden && reply.Code == mount.CodeName(apicode.ApproveOnlyToken) && mount.Route.ApproveOnly:
		return "the approve-only gate of a state or an ask's kind, 403 " + reply.Code, false
	case reply.Status == http.StatusForbidden && slices.ContainsFunc(limitedTokenRefusals, func(code apicode.Code) bool { return reply.Code == mount.CodeName(code) }):
		return "the limited-token gate, 403 " + reply.Code, true
	}
	if refusal, own := callerMountRefusedByRule(mount, reply, credential); refusal != "" {
		return refusal, !own || credential.admission != callerRefusesLate
	}
	switch {
	case reply.Status != http.StatusForbidden:
	case reply.Code == mount.CodeName(apicode.ProjectScope) || reply.Code == mount.CodeName(apicode.ProjectScopeDeployment):
		return "the project check, 403 " + reply.Code, false
	case reply.Code == mount.CodeName(apicode.RestrictedMember):
		return "the sight gate, 403 " + reply.Code, false
	}
	return "", false
}

func callerMountRefusedByRule(mount callerfixture.CallerMount, reply callerfixture.CallerReply, credential callerCredential) (string, bool) {
	rule := callerMountRule(mount)
	switch {
	case reply.Status == http.StatusUnauthorized && mount.Socket && mount.Pattern == api.DocumentSocketPathForTest.Pattern() && credential.admission != callerAdmits:
		return "the caller rule, 401", false
	case reply.Status != http.StatusForbidden:
		return "", false
	}
	switch {
	case reply.Code == mount.CodeName(apicode.OAuthScopeRequired) && api.CallerRuleAlternativeForTest(rule) == routing.ControllerRule && credential.session:
		return "the caller rule's controller gate, 403 " + reply.Code + " of a scope it needs", true
	case reply.Code == mount.CodeName(apicode.OAuthScopeRequired):
		for _, scope := range api.CallerRuleScopesForTest(rule) {
			if reply.Challenge == core.InsufficientScopeChallengeForTest(scope) {
				return "the caller rule, 403 " + reply.Code + " of a scope it needs", false
			}
		}
	case reply.Code == mount.CodeName(apicode.SessionScope) && rule.Kind == routing.CallerOwnSession:
		return "the caller rule, 403 " + reply.Code, false
	}
	if code := core.CallerRuleRefusalCodeForTest(rule); !code.IsZero() && reply.Code == mount.CodeName(code) {
		if credential.admission == callerAdmits {
			return "", false
		}
		return "the caller rule, its own 403 " + reply.Code, true
	}
	if reply.Code == mount.CodeName(apicode.OAuthScopeRequired) && rule.Kind == routing.CallerPersonalCredential &&
		reply.Challenge == core.InsufficientScopeChallengeForTest(model.ScopePerson) && credential.admission != callerAdmits {
		return "the caller rule, 403 " + reply.Code + " of the person scope its late part needs", true
	}
	if reply.Code == mount.CodeName(apicode.IssueCreateScopeRequired) && rule.Kind == routing.CallerProjectDaemon &&
		reply.Challenge == core.InsufficientScopeChallengeForTest(model.ScopeIssueCreate) && credential.admission != callerAdmits {
		return "the caller rule, 403 " + reply.Code + " of the issue-create scope its late part needs", true
	}
	return "", false
}

type callerVerified struct {
	identity.PrincipalIdentity
	login string
}

func (i callerVerified) Principal(r *http.Request, email string) (auth.Principal, bool, error) {
	if email == i.login {
		return auth.Principal{Issuer: callerfixture.CallerPrincipal.Issuer, Subject: "callers-subject-" + email}, true, nil
	}
	return i.PrincipalIdentity.Principal(r, email)
}

func callerJudge(t *testing.T, run *callerRun, w *callerfixture.CallerWorld, mount callerfixture.CallerMount, kind callerfixture.CapturedCaller, built callerfixture.CallerBuilt, want callerfixture.CallerReply) {
	t.Helper()
	rule := callerMountRule(mount)
	row := callerAnswer{Method: mount.Method, Pattern: mount.Pattern, Caller: kind.Id,
		Hooks: callerfixture.CallerSetting(w.Server.Hooks), IssueCreateScope: callerServerIssueCreateScopeSetting(w.Server), Projects: callerServerProjectsSetting(w.Server)}
	where := row.where()
	var probed struct {
		sent  bool
		reply callerfixture.CallerReply
		ran   int
		key   string
	}
	probe := func() (callerfixture.CallerReply, int, string) {
		if !probed.sent {
			request := kind.Present(t, w, callerSendRekeyed(built.Send), built.Target)
			probed.sent, probed.key = true, request.Header.Get(contracts.IdempotencyKeyHeader)
			probed.reply, probed.ran = w.Probe(t, mount, request)
		}
		return probed.reply, probed.ran, probed.key
	}
	if core.KeyedMethodForTest(mount.Route) && want.Status >= http.StatusBadRequest {
		reply, ran, key := probe()
		base, _ := run.baseOf(row)(kind.Id)
		switch {
		case key == "":
		case rule.Kind == routing.CallerResultSupersession && want.Code == mount.CodeName(apicode.ResultSupersessionForbidden):
			if ran != 0 || !want.NamesKey || !reply.NamesKey || !callerWorldNoRequestKeyRow(w, t, built.SentKey) || !callerWorldNoRequestKeyRow(w, t, key) {
				run.Fail(passGate, "%s: the supersession refusal ran its handler %d times or failed to echo the key without storing it. Router answered %s and route chain answered %s",
					where, ran, want, reply)
			} else {
				run.Count(passGate, "a supersession refusal echoes the key and leaves no row")
			}
		case ran == 0:
			if !callerWorldKeyless(w, t, want, built.SentKey) || !callerWorldKeyless(w, t, reply, key) {
				run.Fail(passGate, "%s: the router refuses it, %s, and its refusal through the route's own chain, %s, names a key or leaves a row under the key its request sent",
					where, want, reply)
			} else {
				run.Count(passGate, "a refusal of the router's of a keyed write, naming no key and leaving no row, "+api.CallerKindNameForTest(rule.Kind))
			}
		case base.NamesKey && !want.NamesKey:
			run.Fail(passGate, "%s: the base answered %s and the head %s, naming no key, which only a refusal of the router's does; the route's own chain ran the handler %d times",
				where, base.Reply(), want, ran)
		}
	}
	credential := callerWorldCredentialOf(w, t, mount, kind, built)
	if credential.resolves {
		switch _, inTable := callerRuleTable[rule.Kind]; {
		case !inTable:
			run.Fail(passRuleTable, "%s: callerRuleTable states no rule of the kind %s", where, api.CallerKindNameForTest(rule.Kind))
		case credential.unasked != nil:
			run.Fail(passRuleTable, "%s: the head's %s rule could not be asked: %v", where, api.CallerKindNameForTest(rule.Kind), credential.unasked)
		case credential.admission != credential.ruleAdmission:
			run.Fail(passRuleTable, "%s: callerRuleTable says the %s rule %s, and the head's rule %s", where, api.CallerKindNameForTest(rule.Kind), credential.admission, credential.ruleAdmission)
		default:
			run.Count(passRuleTable, api.CallerKindNameForTest(rule.Kind)+" "+credential.admission.String())
		}
	}
	if credential.hidden && credential.admission != callerAdmits && strings.Contains(mount.Pattern, "{id}") {
		id := mount.PathValue(built.Send.Target, "{id}")
		missing := callerSendRekeyed(built.Send)
		missing.Target = strings.Replace(missing.Target, id, uuid.NewString(), 1)
		request := kind.Present(t, w, missing, built.Target)
		key := request.Header.Get(contracts.IdempotencyKeyHeader)
		switch reply := w.Send(t, mount, request); {
		case reply != want:
			run.Fail(passGate, "%s: on an ask the caller does not see it was answered %s, and on one nobody holds (%s) %s", where, want, missing.Target, reply)
		case core.KeyedMethodForTest(mount.Route) && !callerWorldKeyless(w, t, reply, key):
			run.Fail(passGate, "%s: on an ask nobody holds (%s) it was answered %s and left a row under the key its request sent", where, missing.Target, reply)
		default:
			run.Count(passGate, "a hidden ask answered as a missing one, "+api.CallerKindNameForTest(rule.Kind))
		}
	}
	refused := want.Status == http.StatusUnauthorized || want.Status == http.StatusForbidden ||
		want.Status == http.StatusConflict && want.Code == mount.CodeName(apicode.LoginChanged)
	if !refused {
		run.Count(passGate, "no refusal of a caller, not judged")
		return
	}
	refusal, early := callerMountRouterRefusal(mount, want, credential)
	if refusal == "" {
		vary := callerVary{w: w, mount: mount, kind: kind, built: built, sent: &callerSent{}}
		if entry, check, listed := callerMountValueCheck(mount, want); listed {
			if credential.hidden && !w.Server.Public && !mount.Hook {
				run.Count(passGate, "a check of a request value, varied where the caller sees the ask its path names")
				return
			}
			if check.unvaried != nil {
				if why := check.unvaried(t, vary); why != "" {
					run.Count(passGate, "a check of a request value, not varied: "+why)
					return
				}
			}
			maker := "a handler's"
			if check.layer != nil && check.layer(mount, credential) {
				maker = "a router layer's"
				if reply, ran, _ := probe(); ran > 0 || reply != want {
					run.Fail(passGate, "%s: the base answered %s, which %s gives in a layer of the router, and the route's own chain answered %s and ran the handler %d times",
						where, want, check.check, reply, ran)
					return
				}
			}
			moved := check.vary(t, vary)
			if vary.sent.unsent != "" {
				run.Fail(passGate, "%s: the base answered %s, which %s gives for %s, and its value cannot be changed to one it admits: %s",
					where, want, check.check, check.value, vary.sent.unsent)
				return
			}
			answer, moves := vary.moved(t, check, moved)
			if !moves {
				run.Fail(passGate, "%s: the base answered %s, which %s gives for %s, and sent with that value changed to one it admits it is answered %s, want %s",
					where, want, check.check, check.value, moved, answer)
				return
			}
			run.reach(entry, w, mount)
			run.Count(passGate, maker+" check of a request value, answered "+answer+" once its value changes, "+check.check)
			return
		}
		if entry, check, listed := callerMountHandlerCheck(mount, want); listed {
			if admitted := check.admit(t, vary); !callerReplySucceeded(admitted) {
				run.Fail(passGate, "%s: expected %s, which %s gives, and its admission control answered %s, want a 2xx",
					where, want, check.check, admitted)
				return
			}
			run.reach(entry, w, mount)
			run.Count(passGate, "a handler check with a successful admission control, "+check.check)
			return
		}
		whose := "whose credential resolves"
		if !credential.resolves {
			whose = "whose credential does not resolve"
		}
		run.Fail(passGate, "%s: the base answered %s to a caller %s, which is neither a refusal of the router's "+
			"(the limited-token gate, the login and sign-in checks of a write, the route's caller rule %s, the project check, the sight gate), "+
			"nor a check that callerValueChecks or callerHandlerChecks names, nor a decided difference", where, want, whose, api.CallerKindNameForTest(rule.Kind))
		return
	}
	reply, ran, _ := probe()
	switch {
	case ran > 0:
		run.Fail(passGate, "%s: the base answered %s, %s, and the handler ran %d times through the route's own chain", where, want, refusal, ran)
	case reply != want:
		run.Fail(passGate, "%s: the base answered %s, %s, and the route's own chain answered %s", where, want, refusal, reply)
	}
	run.Count(passGate, "refused by "+refusal)
	if !early {
		return
	}
	for _, spoil := range callerSpoils {
		spoiled, applies := spoil.spoil(mount, callerSendRekeyed(built.Send))
		if !applies {
			continue
		}
		request := kind.Present(t, w, spoiled, built.Target)
		key := request.Header.Get(contracts.IdempotencyKeyHeader)
		answer, ran := w.Probe(t, mount, request)
		switch {
		case ran > 0 || answer != want:
			run.Fail(passMalformed, "%s with %s (%s %s): answered %s and ran its handler %d times, want %s, %s",
				where, spoil.name, spoiled.Method, spoiled.Target, answer, ran, want, refusal)
		case core.KeyedMethodForTest(mount.Route) && !callerWorldKeyless(w, t, answer, key):
			run.Fail(passMalformed, "%s with %s (%s %s): answered %s and left a row under the key its request sent", where, spoil.name, spoiled.Method, spoiled.Target, answer)
		}
		run.Count(passMalformed, spoil.name+", "+api.CallerKindNameForTest(rule.Kind))
	}
}

var callerSpoils = []struct {
	name  string
	spoil func(mount callerfixture.CallerMount, send callerfixture.CallerSend) (callerfixture.CallerSend, bool)
}{
	{name: "a query that does not decode", spoil: func(_ callerfixture.CallerMount, send callerfixture.CallerSend) (callerfixture.CallerSend, bool) {
		path, query, _ := strings.Cut(send.Target, "?")
		send.Target = path + "?" + callerMalformedQuery
		if query != "" {
			send.Target += "&" + query
		}
		return send, true
	}},
	{name: "a body that is no JSON", spoil: func(_ callerfixture.CallerMount, send callerfixture.CallerSend) (callerfixture.CallerSend, bool) {
		send.Body, send.Raw, send.ContentType = nil, []byte(callerMalformedBody), "application/json"
		return send, true
	}},
	{name: "path ids that name nothing", spoil: func(mount callerfixture.CallerMount, send callerfixture.CallerSend) (callerfixture.CallerSend, bool) {
		spoiled := callerMountSpoiledPath(mount, send.Target)
		if spoiled == send.Target {
			return send, false
		}
		send.Target = spoiled
		return send, true
	}},
}

const callerMalformedQuery = core.AsOfParameterForTest + "=%zz&zz_undeclared=1"

const callerMalformedBody = `{"zz`

const callerSpoiledID = "zz-spoiled-0"

func callerMountSpoiledPath(mount callerfixture.CallerMount, target string) string {
	facts := core.CallerKindFactsOfForTest(callerMountRule(mount).Kind)
	decides := core.CallerKindFactsOwnSessionForTest(&facts) || core.CallerKindFactsPathForTest(&facts) == "session_id"
	path, query, queried := strings.Cut(target, "?")
	values := strings.Split(path, "/")
	for at, segment := range strings.Split(mount.Pattern, "/") {
		if at >= len(values) || !strings.HasPrefix(segment, "{") || decides && segment == "{session_id}" {
			continue
		}
		if strings.HasSuffix(segment, "...}") {
			values = append(values[:at], callerSpoiledID)
			break
		}
		values[at] = callerSpoiledID
	}
	spoiled := strings.Join(values, "/")
	if queried {
		spoiled += "?" + query
	}
	return spoiled
}

func callerWorldKeyless(w *callerfixture.CallerWorld, t *testing.T, reply callerfixture.CallerReply, key string) bool {
	t.Helper()
	return !reply.NamesKey && callerWorldNoRequestKeyRow(w, t, key)
}

func callerWorldNoRequestKeyRow(w *callerfixture.CallerWorld, t *testing.T, key string) bool {
	t.Helper()
	if key == "" {
		return true
	}
	var rows int
	if err := w.Database.Pool.QueryRow(context.Background(), `select count(*) from request_keys where idempotency_key = $1`, key).Scan(&rows); err != nil {
		t.Fatalf("count the rows under the key %s: %v", key, err)
	}
	return rows == 0
}

func callerWitnesses() []callerWitness {
	var witnesses []callerWitness
	for at, check := range callerValueChecks {
		witnesses = append(witnesses, callerWitness{callerReach{callerValueEntry(at), check.witness},
			fmt.Sprintf("%s, %s (%s)", check.code.Name(), check.check, check.value)})
	}
	for at, check := range callerHandlerChecks {
		witnesses = append(witnesses, callerWitness{callerReach{callerHandlerEntry(at), check.witness},
			fmt.Sprintf("%s, %s", check.code.Name(), check.check)})
	}
	return witnesses
}

func callerWitnessUnreached(run *callerRun, witness callerWitness) {
	run.Fail(passGate, "%s lists %s, and its witness, %s, held no request to it", witness.entry, witness.lists, witness.at)
}
