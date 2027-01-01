//go:build testhooks

package routes_test

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/usecases"
	"github.com/sjawhar/envoy/internal/dispatch/apptest/callerfixture"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

func init() {
	callerRuleChecks = &callerRuleCheck{judge: callerJudge,
		witnesses: callerWitnesses, unreached: callerWitnessUnreached, passes: []string{passGate, passMalformed, passRuleTable, passNamed}}
}

const (
	passGate      = "pass (b): each refusal is the router's, before the handler, or a listed check of a request value"
	passMalformed = "pass (c): a caller the router refuses before reading its request is refused whatever its query, body and path ids"
	passRuleTable = "pass (d): each route's rule admits and refuses each caller as callerRuleTable states"
	passNamed     = "pass (e): each answer, a refusal by the router included, names the caller its request resolved"
)

const passObserved = "pass (e): a request that resolves a credential or runs an access gate is observed once, under the credential it presents, and no other is observed"

func init() {
	callerRuleChecks.observed = callerObserved
	callerRuleChecks.passes = append(callerRuleChecks.passes, passObserved)
}

func callerObserved(t *testing.T, run *callerRun, w *callerfixture.CallerWorld, mount callerfixture.CallerMount, kind callerfixture.CapturedCaller, send func() callerfixture.CallerReply) callerfixture.CallerReply {
	t.Helper()
	before := testserver.AuthCounts(t, w.Registry)
	reply := send()
	want := callerWorldObservedAs(w, mount, kind)
	if moved := testserver.AuthMoved(before, testserver.AuthCounts(t, w.Registry)); !maps.Equal(moved, want) {
		run.Fail(passObserved, "%s sent as %s was observed %v, want %v", mount.Name(), kind.Id, moved, want)
	} else {
		run.Count(passObserved, fmt.Sprintf("observed %v", want))
	}
	return reply
}

func callerWorldObservedAs(w *callerfixture.CallerWorld, mount callerfixture.CallerMount, kind callerfixture.CapturedCaller) map[core.AuthCredentialForTest]int64 {
	credential := kind.Credential
	if !mount.Socket && mount.Route.Caller.Kind == routing.CallerNone && !slices.Contains([]core.AuthCredentialForTest{core.AuthPersonalTokenForTest, core.AuthBrokerTokenForTest, core.AuthServiceTokenForTest}, credential) {
		return map[core.AuthCredentialForTest]int64{}
	}
	if _, behindProxy := w.Deps.Identity.(identity.IAPIdentity); credential == core.AuthIAPForTest && !behindProxy {
		credential = core.AuthNoneForTest
	}
	return map[core.AuthCredentialForTest]int64{credential: 1}
}

type callerCredential struct {
	resolves, person, hidden bool
	session                  bool
	admission, ruleAdmission callerAdmission
	unasked                  error
	named, unread            string
}

func callerWorldCredentialOf(w *callerfixture.CallerWorld, t *testing.T, mount callerfixture.CallerMount, kind callerfixture.CapturedCaller, built callerfixture.CallerBuilt) callerCredential {
	t.Helper()
	call, resolves := callerWorldCallOf(w, t, mount, kind, built.Send, built.Target)
	if !resolves {
		return callerCredential{}
	}
	credential := callerCredential{resolves: true, person: call.Holds(model.ScopePerson), hidden: call.hidden, session: requestkit.ProvesControllerSessionForTest(call.actor)}
	credential.admission = call.admission(w, mount)
	asked := kind.Present(t, w, callerSendRekeyed(built.Send), built.Target)
	credential.unread = callerWorldLeavesTheCallerUnread(w, mount, asked)
	if credential.unread == "" {
		credential.named = usecases.CallerHeaderValueForTest(access.MeOfForTest(asked, call.actor, call.human))
	}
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
	case callerMountRule(mount).Kind == routing.CallerHostedCI && reply.Status == http.StatusForbidden && reply.Code == mount.CodeName(apicode.HostedCICallerRefused):
		return "the hosted CI resolver, 403 " + reply.Code + " of a deployment with no hosted CI grant or a token no grant admits", true
	case !credential.resolves:
		return "", false
	case callerMountRule(mount).Kind == routing.CallerHostedCI && reply.Status == http.StatusUnauthorized && reply.Code == mount.CodeName(apicode.Unauthorized):
		return "the hosted CI resolver, 401 " + reply.Code + " of a request with no Actions OIDC token", true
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
	case reply.Code == mount.CodeName(apicode.OAuthScopeRequired) && requestkit.CallerRuleAlternativeForTest(rule) == routing.ControllerRule && credential.session:
		return "the caller rule's controller gate, 403 " + reply.Code + " of a scope it needs", true
	case reply.Code == mount.CodeName(apicode.OAuthScopeRequired):
		for _, scope := range requestkit.CallerRuleScopesForTest(rule) {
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

func callerWorldLeavesTheCallerUnread(w *callerfixture.CallerWorld, mount callerfixture.CallerMount, asked *http.Request) string {
	if callerMountRule(mount).Kind == routing.CallerHostedCI {
		return "a hosted CI route reads a GitHub-hosted job's Actions OIDC token alone, through its own resolver"
	}
	presents, _ := w.Served.CredentialOf(asked)
	switch presents {
	case core.CredentialBrokerToken, core.CredentialPersonalTokenForTest:
		return ""
	case core.CredentialSharedTokenForTest, core.CredentialServiceToken:
		if mount.Socket && mount.Pattern == core.DocumentSocketPatternForTest {
			return "the document socket refuses the kind of token before it resolves one"
		}
	}
	if callerMountRule(mount).Kind == routing.CallerNone {
		return "a route that admits no credential reads no sign-in, shared token or service token"
	}
	return ""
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
	if usecases.KeyedMethodForTest(mount.Route) && want.Status >= http.StatusBadRequest {
		reply, ran, key := probe()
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
				run.Count(passGate, "a refusal of the router's of a keyed write, naming no key and leaving no row, "+requestkit.CallerKindNameForTest(rule.Kind))
			}
		}
	}
	credential := callerWorldCredentialOf(w, t, mount, kind, built)
	switch {
	case want.Caller != credential.named:
		run.Fail(passNamed, "%s answered %s and names the caller %q, want %q", where, want, want.Caller, credential.named)
	case credential.unread != "":
		run.Count(passNamed, "names none: "+credential.unread)
	case want.Caller == "":
		run.Count(passNamed, "names none: no caller resolves")
	case want.Status >= http.StatusBadRequest:
		run.Count(passNamed, fmt.Sprintf("a refusal or an error that names its caller, %d %s", want.Status, want.Code))
	default:
		run.Count(passNamed, "an answer that names its caller")
	}
	if credential.resolves {
		_, inTable := callerRuleTable[rule.Kind]
		switch {
		case !inTable:
			run.Fail(passRuleTable, "%s: callerRuleTable states no rule of the kind %s", where, requestkit.CallerKindNameForTest(rule.Kind))
		case credential.unasked != nil:
			run.Fail(passRuleTable, "%s: the head's %s rule could not be asked: %v", where, requestkit.CallerKindNameForTest(rule.Kind), credential.unasked)
		case credential.admission != credential.ruleAdmission:
			run.Fail(passRuleTable, "%s: callerRuleTable says the %s rule %s, and the head's rule %s", where, requestkit.CallerKindNameForTest(rule.Kind), credential.admission, credential.ruleAdmission)
		default:
			run.Count(passRuleTable, requestkit.CallerKindNameForTest(rule.Kind)+" "+credential.admission.String())
		}
		if inTable && credential.admission != callerAdmits {
			if _, ran, _ := probe(); ran != 0 {
				run.Fail(passGate, "%s: callerRuleTable says the %s rule %s, and the route's own chain ran the handler %d times before it answered %s",
					where, requestkit.CallerKindNameForTest(rule.Kind), credential.admission, ran, want)
			} else {
				run.Count(passGate, "a caller callerRuleTable refuses never reaches the handler, "+requestkit.CallerKindNameForTest(rule.Kind))
			}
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
			run.Fail(passGate, "%s: on a row the caller does not see it was answered %s, and on one nobody holds (%s) %s", where, callerReplyWithCaller(want), missing.Target, callerReplyWithCaller(reply))
		case usecases.KeyedMethodForTest(mount.Route) && !callerWorldKeyless(w, t, reply, key):
			run.Fail(passGate, "%s: on a row nobody holds (%s) it was answered %s and left a row under the key its request sent", where, missing.Target, reply)
		default:
			run.Count(passGate, "a hidden row answered as a missing one, "+requestkit.CallerKindNameForTest(rule.Kind))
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
			"nor a check that callerValueChecks or callerHandlerChecks names", where, want, whose, requestkit.CallerKindNameForTest(rule.Kind))
		return
	}
	reply, ran, _ := probe()
	switch {
	case ran > 0:
		run.Fail(passGate, "%s: the base answered %s, %s, and the handler ran %d times through the route's own chain", where, want, refusal, ran)
	case reply != want:
		run.Fail(passGate, "%s: the base answered %s, %s, and the route's own chain answered %s", where, callerReplyWithCaller(want), refusal, callerReplyWithCaller(reply))
	}
	run.Count(passGate, "refused by "+refusal)
	if !early || !mount.Whole {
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
				where, spoil.name, spoiled.Method, spoiled.Target, callerReplyWithCaller(answer), ran, callerReplyWithCaller(want), refusal)
		case usecases.KeyedMethodForTest(mount.Route) && !callerWorldKeyless(w, t, answer, key):
			run.Fail(passMalformed, "%s with %s (%s %s): answered %s and left a row under the key its request sent", where, spoil.name, spoiled.Method, spoiled.Target, answer)
		}
		run.Count(passMalformed, spoil.name+", "+requestkit.CallerKindNameForTest(rule.Kind))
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
