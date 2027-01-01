//go:build testhooks

package routes_test

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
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
	"github.com/sjawhar/envoy/internal/dispatch/api/documents"
	"github.com/sjawhar/envoy/internal/dispatch/api/usecases"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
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

func callerObserved(t *testing.T, run *callerRun, w *callerWorld, mount callerMount, kind capturedCaller, send func() callerReply) callerReply {
	t.Helper()
	before := testserver.AuthCounts(t, w.registry)
	reply := send()
	want := w.observedAs(mount, kind)
	if moved := testserver.AuthMoved(before, testserver.AuthCounts(t, w.registry)); !maps.Equal(moved, want) {
		run.Fail(passObserved, "%s sent as %s was observed %v, want %v", mount.Name(), kind.id, moved, want)
	} else {
		run.Count(passObserved, fmt.Sprintf("observed %v", want))
	}
	return reply
}

func (w *callerWorld) observedAs(mount callerMount, kind capturedCaller) map[core.AuthCredentialForTest]int64 {
	credential := kind.credential
	if !mount.socket && mount.route.Caller.Kind == core.CallerNoneForTest && !slices.Contains([]core.AuthCredentialForTest{core.AuthPersonalTokenForTest, core.AuthBrokerTokenForTest, core.AuthServiceTokenForTest}, credential) {
		return map[core.AuthCredentialForTest]int64{}
	}
	if _, behindProxy := w.deps.Identity.(identity.IAPIdentity); credential == core.AuthIAPForTest && !behindProxy {
		credential = core.AuthNoneForTest
	}
	return map[core.AuthCredentialForTest]int64{credential: 1}
}

func (mount callerMount) CodeName(code apicode.Code) string {
	name, _, _ := apirefusal.VersionPair(core.ApiRouteRefusalFormForTest(mount.route), code)
	return name
}

type callerCredential struct {
	resolves, person, hidden bool
	session                  bool
	admission, ruleAdmission callerAdmission
	unasked                  error
	named, unread            string
}

func (w *callerWorld) credentialOf(t *testing.T, mount callerMount, kind capturedCaller, built callerBuilt) callerCredential {
	t.Helper()
	call, resolves := w.callOf(t, mount, kind, built.send, built.target)
	if !resolves {
		return callerCredential{}
	}
	credential := callerCredential{resolves: true, person: call.Holds(model.ScopePerson), hidden: call.hidden, session: requestkit.ProvesControllerSessionForTest(call.actor)}
	credential.admission = call.admission(w, mount)
	asked := kind.present(t, w, built.send.rekeyed(), built.target)
	credential.unread = w.leavesTheCallerUnread(mount, asked)
	if credential.unread == "" {
		credential.named = usecases.CallerHeaderValueForTest(access.MeOfForTest(asked, call.actor, call.human))
	}
	for name, value := range call.path {
		asked.SetPathValue(name, value)
	}
	route := mount.route
	if mount.socket {
		route = *core.NewApiRouteForTest(core.ApiRouteFieldsForTest{RouteRow: core.RouteRowForTest{Method: mount.method, Pattern: mount.pattern, Caller: mount.rule()}})
	}
	if core.ApiRouteDecodedForTest(route) {
		decoded, err := api.DecodeV2RequestForTest(asked, route)
		if err != nil {
			credential.unasked = fmt.Errorf("the route's decoder refuses the request: %w", err)
			return credential
		}
		asked = decoded
	}
	credential.ruleAdmission = callerExpect(callerRuleAdmits(w.served, route, asked, call.actor, call.human))
	return credential
}

var limitedTokenRefusals = []apicode.Code{apicode.ReadOnlyToken, apicode.AsOfTokenNotServed, apicode.ResultsOnlyToken, apicode.ApproveOnlyToken, apicode.DeploysOnlyToken}

func (mount callerMount) routerRefusal(reply callerReply, credential callerCredential) (string, bool) {
	switch {
	case !credential.resolves && reply.status == http.StatusUnauthorized:
		return "a credential that does not resolve, 401", true
	case mount.rule().Kind == core.CallerHostedCI && reply.status == http.StatusForbidden && reply.code == mount.CodeName(apicode.HostedCICallerRefused):
		return "the hosted CI resolver, 403 " + reply.code + " of a deployment with no hosted CI grant or a token no grant admits", true
	case !credential.resolves:
		return "", false
	case mount.rule().Kind == core.CallerHostedCI && reply.status == http.StatusUnauthorized && reply.code == mount.CodeName(apicode.Unauthorized):
		return "the hosted CI resolver, 401 " + reply.code + " of a request with no Actions OIDC token", true
	case reply.status == http.StatusConflict && reply.code == mount.CodeName(apicode.LoginChanged):
		return "the login check of a write, 409 " + reply.code, true
	case reply.status == http.StatusForbidden && reply.code == mount.CodeName(apicode.SignInRequired):
		return "the sign-in check of a write, 403 " + reply.code, true
	case reply.status == http.StatusForbidden && reply.code == mount.CodeName(apicode.ApproveOnlyToken) && mount.route.ApproveOnly:
		return "the approve-only gate of a state or an ask's kind, 403 " + reply.code, false
	case reply.status == http.StatusForbidden && slices.ContainsFunc(limitedTokenRefusals, func(code apicode.Code) bool { return reply.code == mount.CodeName(code) }):
		return "the limited-token gate, 403 " + reply.code, true
	}
	if refusal, own := mount.refusedByRule(reply, credential); refusal != "" {
		return refusal, !own || credential.admission != callerRefusesLate
	}
	switch {
	case reply.status != http.StatusForbidden:
	case reply.code == mount.CodeName(apicode.ProjectScope) || reply.code == mount.CodeName(apicode.ProjectScopeDeployment):
		return "the project check, 403 " + reply.code, false
	case reply.code == mount.CodeName(apicode.RestrictedMember):
		return "the sight gate, 403 " + reply.code, false
	}
	return "", false
}

func (mount callerMount) refusedByRule(reply callerReply, credential callerCredential) (string, bool) {
	rule := mount.rule()
	switch {
	case reply.status == http.StatusUnauthorized && mount.socket && mount.pattern == api.DocumentSocketPathForTest.Pattern() && credential.admission != callerAdmits:
		return "the caller rule, 401", false
	case reply.status != http.StatusForbidden:
		return "", false
	}
	switch {
	case reply.code == mount.CodeName(apicode.OAuthScopeRequired) && requestkit.CallerRuleAlternativeForTest(rule) == core.ControllerRuleForTest && credential.session:
		return "the caller rule's controller gate, 403 " + reply.code + " of a scope it needs", true
	case reply.code == mount.CodeName(apicode.OAuthScopeRequired):
		for _, scope := range requestkit.CallerRuleScopesForTest(rule) {
			if reply.challenge == core.InsufficientScopeChallengeForTest(scope) {
				return "the caller rule, 403 " + reply.code + " of a scope it needs", false
			}
		}
	case reply.code == mount.CodeName(apicode.SessionScope) && rule.Kind == core.CallerOwnSessionForTest:
		return "the caller rule, 403 " + reply.code, false
	}
	if code := core.CallerRuleRefusalCodeForTest(rule); !code.IsZero() && reply.code == mount.CodeName(code) {
		if credential.admission == callerAdmits {
			return "", false
		}
		return "the caller rule, its own 403 " + reply.code, true
	}
	if reply.code == mount.CodeName(apicode.OAuthScopeRequired) && rule.Kind == core.CallerPersonalCredentialForTest &&
		reply.challenge == core.InsufficientScopeChallengeForTest(model.ScopePerson) && credential.admission != callerAdmits {
		return "the caller rule, 403 " + reply.code + " of the person scope its late part needs", true
	}
	if reply.code == mount.CodeName(apicode.IssueCreateScopeRequired) && rule.Kind == core.CallerProjectDaemonForTest &&
		reply.challenge == core.InsufficientScopeChallengeForTest(model.ScopeIssueCreate) && credential.admission != callerAdmits {
		return "the caller rule, 403 " + reply.code + " of the issue-create scope its late part needs", true
	}
	return "", false
}

func (w *callerWorld) leavesTheCallerUnread(mount callerMount, asked *http.Request) string {
	if mount.rule().Kind == core.CallerHostedCI {
		return "a hosted CI route reads a GitHub-hosted job's Actions OIDC token alone, through its own resolver"
	}
	presents, _ := w.served.CredentialOf(asked)
	switch presents {
	case core.CredentialBrokerToken, core.CredentialPersonalTokenForTest:
		return ""
	case core.CredentialSharedTokenForTest, core.CredentialServiceToken:
		if mount.socket && mount.pattern == core.DocumentSocketPatternForTest {
			return "the document socket refuses the kind of token before it resolves one"
		}
	}
	if mount.rule().Kind == core.CallerNoneForTest {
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
		return auth.Principal{Issuer: callerPrincipal.Issuer, Subject: "callers-subject-" + email}, true, nil
	}
	return i.PrincipalIdentity.Principal(r, email)
}

func callerJudge(t *testing.T, run *callerRun, w *callerWorld, mount callerMount, kind capturedCaller, built callerBuilt, want callerReply) {
	t.Helper()
	rule := mount.rule()
	row := callerAnswer{Method: mount.method, Pattern: mount.pattern, Caller: kind.id,
		Hooks: callerSetting(w.server.hooks), IssueCreateScope: w.server.issueCreateScopeSetting(), Projects: w.server.projectsSetting()}
	where := row.where()
	var probed struct {
		sent  bool
		reply callerReply
		ran   int
		key   string
	}
	probe := func() (callerReply, int, string) {
		if !probed.sent {
			request := kind.present(t, w, built.send.rekeyed(), built.target)
			probed.sent, probed.key = true, request.Header.Get(contracts.IdempotencyKeyHeader)
			probed.reply, probed.ran = w.Probe(t, mount, request)
		}
		return probed.reply, probed.ran, probed.key
	}
	if usecases.KeyedMethodForTest(mount.route) && want.status >= http.StatusBadRequest {
		reply, ran, key := probe()
		switch {
		case key == "":
		case rule.Kind == core.CallerResultSupersession && want.code == mount.CodeName(apicode.ResultSupersessionForbidden):
			if ran != 0 || !want.namesKey || !reply.namesKey || !w.noRequestKeyRow(t, built.sentKey) || !w.noRequestKeyRow(t, key) {
				run.Fail(passGate, "%s: the supersession refusal ran its handler %d times or failed to echo the key without storing it. Router answered %s and route chain answered %s",
					where, ran, want, reply)
			} else {
				run.Count(passGate, "a supersession refusal echoes the key and leaves no row")
			}
		case ran == 0:
			if !w.keyless(t, want, built.sentKey) || !w.keyless(t, reply, key) {
				run.Fail(passGate, "%s: the router refuses it, %s, and its refusal through the route's own chain, %s, names a key or leaves a row under the key its request sent",
					where, want, reply)
			} else {
				run.Count(passGate, "a refusal of the router's of a keyed write, naming no key and leaving no row, "+requestkit.CallerKindNameForTest(rule.Kind))
			}
		}
	}
	credential := w.credentialOf(t, mount, kind, built)
	switch {
	case want.caller != credential.named:
		run.Fail(passNamed, "%s answered %s and names the caller %q, want %q", where, want, want.caller, credential.named)
	case credential.unread != "":
		run.Count(passNamed, "names none: "+credential.unread)
	case want.caller == "":
		run.Count(passNamed, "names none: no caller resolves")
	case want.status >= http.StatusBadRequest:
		run.Count(passNamed, fmt.Sprintf("a refusal or an error that names its caller, %d %s", want.status, want.code))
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
	if credential.hidden && credential.admission != callerAdmits && strings.Contains(mount.pattern, "{id}") {
		id := mount.pathValue(built.send.target, "{id}")
		missing := built.send.rekeyed()
		missing.target = strings.Replace(missing.target, id, uuid.NewString(), 1)
		request := kind.present(t, w, missing, built.target)
		key := request.Header.Get(contracts.IdempotencyKeyHeader)
		switch reply := w.Send(t, mount, request); {
		case reply != want:
			run.Fail(passGate, "%s: on a row the caller does not see it was answered %s, and on one nobody holds (%s) %s", where, want.withCaller(), missing.target, reply.withCaller())
		case usecases.KeyedMethodForTest(mount.route) && !w.keyless(t, reply, key):
			run.Fail(passGate, "%s: on a row nobody holds (%s) it was answered %s and left a row under the key its request sent", where, missing.target, reply)
		default:
			run.Count(passGate, "a hidden row answered as a missing one, "+requestkit.CallerKindNameForTest(rule.Kind))
		}
	}
	refused := want.status == http.StatusUnauthorized || want.status == http.StatusForbidden ||
		want.status == http.StatusConflict && want.code == mount.CodeName(apicode.LoginChanged)
	if !refused {
		run.Count(passGate, "no refusal of a caller, not judged")
		return
	}
	refusal, early := mount.routerRefusal(want, credential)
	if refusal == "" {
		vary := callerVary{w: w, mount: mount, kind: kind, built: built, sent: &callerSent{}}
		if entry, check, listed := mount.valueCheck(want); listed {
			if credential.hidden && !w.server.public && !mount.hook {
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
		if entry, check, listed := mount.handlerCheck(want); listed {
			if admitted := check.admit(t, vary); !admitted.succeeded() {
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
		run.Fail(passGate, "%s: the base answered %s, %s, and the route's own chain answered %s", where, want.withCaller(), refusal, reply.withCaller())
	}
	run.Count(passGate, "refused by "+refusal)
	if !early || !mount.whole {
		return
	}
	for _, spoil := range callerSpoils {
		spoiled, applies := spoil.spoil(mount, built.send.rekeyed())
		if !applies {
			continue
		}
		request := kind.present(t, w, spoiled, built.target)
		key := request.Header.Get(contracts.IdempotencyKeyHeader)
		answer, ran := w.Probe(t, mount, request)
		switch {
		case ran > 0 || answer != want:
			run.Fail(passMalformed, "%s with %s (%s %s): answered %s and ran its handler %d times, want %s, %s",
				where, spoil.name, spoiled.method, spoiled.target, answer.withCaller(), ran, want.withCaller(), refusal)
		case usecases.KeyedMethodForTest(mount.route) && !w.keyless(t, answer, key):
			run.Fail(passMalformed, "%s with %s (%s %s): answered %s and left a row under the key its request sent", where, spoil.name, spoiled.method, spoiled.target, answer)
		}
		run.Count(passMalformed, spoil.name+", "+requestkit.CallerKindNameForTest(rule.Kind))
	}
}

var callerSpoils = []struct {
	name  string
	spoil func(mount callerMount, send callerSend) (callerSend, bool)
}{
	{name: "a query that does not decode", spoil: func(_ callerMount, send callerSend) (callerSend, bool) {
		path, query, _ := strings.Cut(send.target, "?")
		send.target = path + "?" + callerMalformedQuery
		if query != "" {
			send.target += "&" + query
		}
		return send, true
	}},
	{name: "a body that is no JSON", spoil: func(_ callerMount, send callerSend) (callerSend, bool) {
		send.body, send.raw, send.contentType = nil, []byte(callerMalformedBody), "application/json"
		return send, true
	}},
	{name: "path ids that name nothing", spoil: func(mount callerMount, send callerSend) (callerSend, bool) {
		spoiled := mount.spoiledPath(send.target)
		if spoiled == send.target {
			return send, false
		}
		send.target = spoiled
		return send, true
	}},
}

const callerMalformedQuery = core.AsOfParameterForTest + "=%zz&zz_undeclared=1"

const callerMalformedBody = `{"zz`

const callerSpoiledID = "zz-spoiled-0"

func (mount callerMount) spoiledPath(target string) string {
	facts := core.CallerKindFactsOfForTest(mount.rule().Kind)
	decides := core.CallerKindFactsOwnSessionForTest(&facts) || core.CallerKindFactsPathForTest(&facts) == "session_id"
	path, query, queried := strings.Cut(target, "?")
	values := strings.Split(path, "/")
	for at, segment := range strings.Split(mount.pattern, "/") {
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

func (w *callerWorld) Probe(t *testing.T, mount callerMount, request *http.Request) (callerReply, int) {
	t.Helper()
	ran := 0
	counter := func(rw http.ResponseWriter, _ *http.Request) {
		ran++
		rw.WriteHeader(http.StatusNoContent)
	}
	mux := http.NewServeMux()
	switch {
	case !mount.socket:
		route := mount.route
		route.Handler = counter
		if route.AuthorizeRequestKey != nil {
			route.AuthorizeRequestKey = w.servedRoute(t, mount).AuthorizeRequestKey
		}
		mux.HandleFunc(mount.Name(), api.ServerRouteHandlerForTest(w.served, route))
	case mount.pattern == core.LiveSocketPatternForTest:
		mux.Handle(mount.Name(), api.ServerLiveSocketHandlerForTest(w.served, counter))
	default:
		mux.Handle(mount.Name(), api.ServerDocumentSocketHandlerForTest(w.served, callerProbedDocuments{DocumentSocketForTest: w.deps.Docs.(documents.DocumentSocketForTest), serve: counter}))
	}
	sent, key := request.Method+" "+request.URL.RequestURI(), request.Header.Get(contracts.IdempotencyKeyHeader)
	response := httptest.NewRecorder()
	mux.ServeHTTP(response, request)
	return callerReplyOf(t, sent, response.Code, response.Result().Header, response.Body, key), ran
}

func (w *callerWorld) servedRoute(t *testing.T, mount callerMount) core.ApiRouteForTest {
	t.Helper()
	routes := api.ServerRoutesForTest(w.served)
	at := slices.IndexFunc(routes, func(route core.ApiRouteForTest) bool {
		return route.Method == mount.method && route.Pattern == mount.pattern
	})
	if at < 0 {
		t.Fatalf("the served server mounts no %s", mount.Name())
	}
	return routes[at]
}

func (w *callerWorld) keyless(t *testing.T, reply callerReply, key string) bool {
	t.Helper()
	return !reply.namesKey && w.noRequestKeyRow(t, key)
}

func (w *callerWorld) noRequestKeyRow(t *testing.T, key string) bool {
	t.Helper()
	if key == "" {
		return true
	}
	var rows int
	if err := w.database.Pool.QueryRow(context.Background(), `select count(*) from request_keys where idempotency_key = $1`, key).Scan(&rows); err != nil {
		t.Fatalf("count the rows under the key %s: %v", key, err)
	}
	return rows == 0
}

type callerProbedDocuments struct {
	documents.DocumentSocketForTest
	serve http.HandlerFunc
}

func (d callerProbedDocuments) ServeHTTP(w http.ResponseWriter, r *http.Request) { d.serve(w, r) }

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
