//go:build testhooks

package rest_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/envoy/cipheroauth"
	"github.com/sjawhar/envoy/ciphertest"
	"github.com/sjawhar/envoy/ciphertoken"
	"github.com/sjawhar/envoy/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/dpopreplay"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

const (
	judgeFixtureService     = "dispatch-judge"
	judgeFixtureAccount     = apitest.ServiceTokenSubject
	publisherFixtureService = "legion-full-suite-publisher"
	publisherFixtureAccount = "system:serviceaccount:example:publisher"
	readerFixtureAccount    = "system:serviceaccount:example:reader"
	judgeExchangeAudience   = "example-broker-exchange"
)

type judgeDispatchFixture struct {
	rig          *testserver.PrivateProjectRig
	url          string
	judge, other *http.Client
	services     map[string]*cipherclient.Client
	issuer       *apitest.ServiceTokenIssuer
}

func newJudgeDispatchFixture(t *testing.T) judgeDispatchFixture {
	t.Helper()
	issuer := apitest.NewServiceTokenIssuer(t)
	broker := ciphertest.NewExchangeBroker(t, ciphertest.ExchangeConfig{
		IssuerURL: issuer.URL(), Audience: judgeExchangeAudience, IntrospectAs: apitest.ServiceTokenSubject,
		Reads: []ciphertest.ExchangeRead{
			{Account: judgeFixtureAccount, Service: judgeFixtureService, Session: judgeFixtureService},
			{Account: publisherFixtureAccount, Service: publisherFixtureService, Session: publisherFixtureService},
			{Account: readerFixtureAccount, Service: "example-reader", Session: "example-reader"},
		},
	})

	dispatchServer := httptest.NewUnstartedServer(nil)
	testcleanup.Add(t, dispatchServer.Close)
	origin := "http://" + dispatchServer.Listener.Addr().String()
	handler, database, deps, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		Oidc: issuer.Verifier(t), AccessAccounts: []core.ServiceSubject{{Subject: apitest.ServiceTokenSubject}},
		BrokerTokens: func(database *store.Store) *ciphertoken.Verifier {
			verifier, err := ciphertoken.New(ciphertoken.Options{
				BrokerURL: broker, Origins: []string{origin},
				Account: ciphertoken.NewAccountToken("DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE", apitest.AccountTokenFile(t, "fixture-introspection-caller")),
				Replay:  dpopreplay.NewPatientDPoPProofsForTest(database.Pool), ServesReadOnly: true,
				Address: auth.ForwardedAddress,
			})
			if err != nil {
				t.Fatal(err)
			}
			return verifier
		},
	})
	dispatchServer.Config.Handler = handler
	dispatchServer.Start()
	rig := &testserver.PrivateProjectRig{BrokerTokenRig: &testserver.BrokerTokenRig{Handler: handler, Database: database, Deps: deps, Served: served}}
	for _, project := range []string{apitest.BrokerTestProject, apitest.PrivateTestProject} {
		apitest.RequireTaken(t, "create project "+project, rig.AsPerson(t, http.MethodPost, "/api/v1/projects", map[string]string{"key": project, "name": project}), http.StatusCreated)
	}
	exchange := func(account string) *cipherclient.Client {
		claims := issuer.Claims(account, judgeExchangeAudience)
		claims["kubernetes.io"] = map[string]any{"pod": map[string]any{"uid": "judge-fixture-pod"}}
		projected := apitest.AccountTokenFile(t, issuer.Mint(t, issuer.Signing, claims))
		key, err := ciphertest.NewKey()
		if err != nil {
			t.Fatal(err)
		}
		trade, err := cipherclient.New(cipherclient.Config{
			BrokerURL: cipheraddr.New(broker), Key: key, Subject: cipherclient.NewProjectedToken(projected), NoLauncherCredential: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		return trade
	}
	client := func(trade *cipherclient.Client) *http.Client {
		return &http.Client{Transport: cipherclient.NewTokenTransport(trade, nil), Timeout: 10 * time.Second}
	}
	judgeTrade := exchange(judgeFixtureAccount)
	return judgeDispatchFixture{rig: rig, url: dispatchServer.URL, judge: client(judgeTrade), other: client(exchange(readerFixtureAccount)), issuer: issuer,
		services: map[string]*cipherclient.Client{judgeFixtureService: judgeTrade, publisherFixtureService: exchange(publisherFixtureAccount)},
	}
}

func (f judgeDispatchFixture) Class(service string) apitest.CredentialClass {
	client := f.services[service]
	return apitest.CredentialClass{Name: service, Session: service, Request: func(t *testing.T, method, path string, body any) *http.Request {
		t.Helper()
		token, err := client.Token(t.Context())
		if err != nil {
			t.Fatalf("trade for the broker's %s token: %v", service, err)
		}
		caller := ciphertokentest.NewCallerWith(t, client.Key())
		signed := caller.Signed(t, method, f.url+path, token.AccessToken)
		return apitest.BrokerRequest(t, method, path, body, signed.Header.Get("Authorization"), signed.Header.Get("DPoP"))
	}}
}

func (f judgeDispatchFixture) answeredAsk(t *testing.T, issue, question string) string {
	t.Helper()
	ask := apitest.CreateReferenceAPIAsk(t, f.rig.Handler, issue, question)
	apitest.AnswerAskForChange(t, f.rig.Handler, ask.ID, apitest.BrokerTestPerson, "Yes", nil)
	return ask.ID
}

func judgeReads(issue, ask string) map[string]string {
	return map[string]string{
		"GET /api/v1/issues/{key}":                       "/api/v1/issues/" + issue,
		"GET /api/v1/issues/{key}/artifacts/{slug}/text": "/api/v1/issues/" + issue + "/artifacts/spec/text",
		"GET /api/v1/asks/{id}":                          "/api/v1/asks/" + ask,
		"GET /api/v2/issues/{key}":                       brokerIssuePath(issue),
		"GET /api/v2/issues/{key}/artifacts":             brokerSpecPath(issue),
		"GET /api/v2/asks/{id}":                          brokerAskPath(ask),
	}
}

func TestTheJudgeReadsPublicDispatchWithAccessAccountsListed(t *testing.T) {
	t.Parallel()
	f := newJudgeDispatchFixture(t)
	public := f.rig.Issue(t, apitest.BrokerTestProject, "Public judge fixture", map[string]any{"spec": "# Public fixture\n\nThe model may read this.", "assignee": apitest.BrokerTestPerson})
	private := f.rig.Issue(t, apitest.PrivateTestProject, "Private judge fixture", map[string]any{"spec": "# Hidden fixture\n\nThe model must never see this.", "assignee": apitest.BrokerTestPerson})
	publicAsk := f.answeredAsk(t, public, "Public question?")
	privateAsk := f.answeredAsk(t, private, "Private question?")
	f.rig.MakePrivate(t)
	f.addMember(t, apitest.BrokerTestPerson)

	for _, path := range judgeReads(private, privateAsk) {
		apitest.RequireTaken(t, "owner reads "+path, f.rig.AsPerson(t, http.MethodGet, path, nil), http.StatusOK)
		f.expectStatus(t, f.judge, http.MethodGet, path, http.StatusNotFound)
	}
	apitest.HoldBrokerExchanges(t, "packages/envoy/internal/cipher/judge/testdata/dispatch-answers.json",
		f.issueExchange(t, public), f.specExchange(t, public), f.askExchange(t, publicAsk),
		f.issueExchange(t, private), f.askExchange(t, privateAsk),
		f.personExchange(t, apitest.BrokerTestPerson), f.membershipExchange(t, apitest.PrivateTestProject, ""), f.membershipExchange(t, apitest.BrokerTestProject, ""),
	)
}

func TestTheJudgeCredentialServesOnlyJudgeReads(t *testing.T) {
	t.Parallel()
	f := newJudgeDispatchFixture(t)
	started := time.Now()
	if err := api.ServerBackgroundForTest(f.rig.Served).PrepareOpenAPI(); err != nil {
		t.Fatalf("render the /api/v2 OpenAPI document before serving, as the dispatch command does: %v", err)
	}
	t.Logf("the server rendered its /api/v2 OpenAPI document in %s, before the first request for it", time.Since(started))
	issue := f.rig.Issue(t, apitest.BrokerTestProject, "Judge route scope", map[string]any{"spec": "# Scope"})
	ask := f.answeredAsk(t, issue, "Does this route require a separate credential?")
	account := f.issuer.MintMethod(t, apitest.ServiceTokenAudience)
	membership := "/api/v1/projects/" + apitest.BrokerTestProject + "/membership"
	apitest.RequireTaken(t, "the access credential works on membership", apitest.AgentRequest(t, f.rig.Handler, http.MethodGet, membership, nil, account), http.StatusOK)
	for _, path := range judgeReads(issue, ask) {
		response := apitest.AgentRequest(t, f.rig.Handler, http.MethodGet, path, nil, account)
		if code, _ := testserver.RefusalOf(t, response); response.Code != http.StatusUnauthorized || code != "UNAUTHORIZED" {
			t.Errorf("access credential on %s answered %d %s; want 401 UNAUTHORIZED", path, response.Code, code)
		}
	}
	for _, tc := range []struct{ method, path string }{
		{http.MethodGet, "/api/v2/me"},
		{http.MethodGet, "/api/v1/issues"},
		{http.MethodGet, "/api/v1/issues/" + issue + "/artifacts/other/text"},
		{http.MethodPatch, "/api/v1/issues/" + issue},
		{http.MethodHead, "/api/v1/issues/" + issue},
		{http.MethodGet, "/ws/live"},
	} {
		f.expectStatus(t, f.judge, tc.method, tc.path, http.StatusUnauthorized)
	}
	f.expectStatus(t, f.judge, http.MethodGet, requestkit.OpenAPIV2Path, http.StatusOK)
	f.expectStatus(t, f.other, http.MethodGet, "/api/v2/me", http.StatusOK)
	f.expectStatus(t, f.other, http.MethodGet, requestkit.OpenAPIV2Path, http.StatusOK)
	f.expectStatus(t, f.other, http.MethodGet, "/api/v1/issues/"+issue, http.StatusOK)
}

func serviceTokenRefusal(t *testing.T, served *api.ServerForTest, service string) requestkit.HandlerRefusalForTest {
	t.Helper()
	switch service {
	case judgeFixtureService:
		return *requestkit.NewHandlerRefusalForTest(requestkit.HandlerRefusalFieldsForTest{Status: http.StatusUnauthorized, Code: "UNAUTHORIZED", Message: "invalid bearer token"})
	case publisherFixtureService:
		if (*api.ServerPublisherRefusalForTest(served)) == "" {
			t.Fatal("the registered server has no publisher refusal")
		}
		return *requestkit.NewHandlerRefusalForTest(requestkit.HandlerRefusalFieldsForTest{Status: http.StatusForbidden, Code: "READ_ONLY_TOKEN", Message: (*api.ServerPublisherRefusalForTest(served))})
	}
	t.Fatalf("no refusal is declared for the service %q", service)
	return requestkit.HandlerRefusalForTest{}
}

func mountedIntrospectionRoutes(t *testing.T, served *api.ServerForTest) []core.ApiRouteForTest {
	t.Helper()
	var marked []core.ApiRouteForTest
	for _, route := range api.ServerRoutesForTest(served) {
		if route.CallerIntrospection {
			marked = append(marked, route)
		}
	}
	if len(marked) == 0 {
		t.Fatal("the server mounts no caller-introspection route")
	}
	return marked
}

func TestAMalformedServiceTokenIsRefusedOnItsReadsAndCallerIntrospection(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRig(t)
	caller := testserver.NewBrokerCaller(t)
	targets, policy := titleUpdate(apitest.BrokerTestProject+"-1", "A malformed service token must not write")
	body := apitest.CapabilityRequest(apitest.CredentialClass{}, "dispatch_issue_update", targets, policy)
	type routeProbe struct {
		name, path string
		body       any
	}
	for _, row := range []struct {
		name, service, scope, projectScope, resolvedScope string
		projects                                          []string
		readOnly                                          bool
	}{
		{name: "judge-not-read-only", service: judgeFixtureService,
			projectScope: cipheroauth.ProjectScopePublic, resolvedScope: cipheroauth.ProjectScopePublic},
		{name: "judge-project-scoped", service: judgeFixtureService, scope: cipheroauth.ScopeRead,
			projectScope: cipheroauth.ProjectScopeReadPerson, resolvedScope: cipheroauth.ProjectScopePerson, readOnly: true},
		{name: "judge-named-project", service: judgeFixtureService,
			projectScope: cipheroauth.ProjectScopeNamed, resolvedScope: cipheroauth.ProjectScopeNamed, projects: []string{apitest.BrokerTestProject}},
		{name: "publisher-not-read-only", service: publisherFixtureService,
			projectScope: cipheroauth.ProjectScopePublic, resolvedScope: cipheroauth.ProjectScopePublic},
	} {
		t.Run(row.name, func(t *testing.T) {
			answer := apitest.ReadOnlyToken(caller.Jkt)
			answer.Session, answer.Service, answer.Scope = row.name, row.service, row.scope
			answer.ProjectScope, answer.Person, answer.Projects = row.projectScope, "", row.projects
			rig.Broker.Says(row.name, answer)
			actor, _, err := api.ServerBrokerTokenActorForTest(rig.Served, caller.Presenting(t, http.MethodGet, "/api/v2/me", row.name, nil))
			if err != nil || actor.Service == nil || *actor.Service != row.service || actor.Credential == nil {
				t.Fatalf("the verifier resolved %+v (%v), want the %s service before its shape gate", actor, err, row.service)
			}
			if credential := actor.Credential; credential.ReadOnly != row.readOnly ||
				credential.ProjectScope != row.resolvedScope || !slices.Equal(credential.Projects, row.projects) {
				t.Fatalf("the verifier resolved credential %+v, not the malformed shape under test", credential)
			}
			var routes []routeProbe
			for _, route := range mountedIntrospectionRoutes(t, rig.Served) {
				probe := routeProbe{name: route.Method + " " + route.Pattern, path: testserver.ReadOnlyProbePath(route.Pattern)}
				if probe.name == apitest.IntrospectionCheck {
					probe.body = body
				}
				routes = append(routes, probe)
			}
			if row.service == judgeFixtureService {
				for name, path := range judgeReads(apitest.BrokerTestProject+"-1", "00000000-0000-0000-0000-000000000001") {
					routes = append(routes, routeProbe{name, path, nil})
				}
			} else {
				routes = append(routes, routeProbe{"GET /api/v2/merge-bot/staging", "/api/v2/merge-bot/staging?day=2026-12-07&repo=cybermonklabs%2Flegion", nil})
			}
			want := serviceTokenRefusal(t, rig.Served, row.service)
			judgedCaller := *core.NewRuleCallerForTest(core.RuleCallerFieldsForTest{Actor: actor, Credential: actor.Credential, Broker: true})
			for _, probe := range routes {
				t.Run(probe.name, func(t *testing.T) {
					route := testserver.TableRoute(t, probe.name)
					request := caller.Presenting(t, route.Method, probe.path, row.name, probe.body)
					response := rig.Serve(request)
					refusal := apitest.GateRefusalOf(response)
					if got := (*requestkit.NewHandlerRefusalForTest(requestkit.HandlerRefusalFieldsForTest{Status: response.Code, Code: refusal.Code, Message: refusal.Error})); got != want {
						t.Errorf("the mounted route answered %+v, want %+v", got, want)
					}
					judged, err := api.ServerJudgeLimitedTokenForTest(rig.Served, t.Context(), nil, judgedCaller,
						core.NewRuleStepForTest(core.RuleStepFieldsForTest{Route: &route, Path: core.StepPathForTest{"slug": "spec"}}), nil)
					if got := testserver.JudgeVerdict(t, rig.Served, testserver.VersionedRequest(route, request), judged, err); got != (testserver.LayerVerdict{Refusal: want}) {
						t.Errorf("the step judge answered %+v, want %+v", got, want)
					}
				})
			}
		})
	}
}

func TestCallerIntrospectionKeepsEachServiceShapeCondition(t *testing.T) {
	t.Parallel()
	f := newJudgeDispatchFixture(t)
	for _, row := range []struct {
		name, service string
		change        func(*model.Credential)
	}{
		{"judge-not-read-only", judgeFixtureService, func(credential *model.Credential) { credential.ReadOnly = false }},
		{"judge-project-scoped", judgeFixtureService, func(credential *model.Credential) { credential.ProjectScope = cipheroauth.ProjectScopePerson }},
		{"judge-named-project", judgeFixtureService, func(credential *model.Credential) { credential.Projects = []string{apitest.BrokerTestProject} }},
		{"publisher-not-read-only", publisherFixtureService, func(credential *model.Credential) { credential.ReadOnly = false }},
	} {
		t.Run(row.name, func(t *testing.T) {
			actor, _, err := api.ServerBrokerTokenActorForTest(f.rig.Served, f.Class(row.service).Request(t, http.MethodGet, "/api/v2/me", nil))
			if err != nil || actor.Service == nil || *actor.Service != row.service || actor.Credential == nil ||
				!actor.Credential.ReadOnly || actor.Credential.ProjectScope != cipheroauth.ProjectScopeNone || len(actor.Credential.Projects) != 0 {
				t.Fatalf("the real broker's %s token resolved to %+v (%v), want its valid read-only shape", row.service, actor, err)
			}
			credential := *actor.Credential
			row.change(&credential)
			actor.Credential = &credential
			want := serviceTokenRefusal(t, f.rig.Served, row.service)
			for _, route := range mountedIntrospectionRoutes(t, f.rig.Served) {
				name := route.Method + " " + route.Pattern
				t.Run(name, func(t *testing.T) {
					request := httptest.NewRequest(route.Method, testserver.ReadOnlyProbePath(route.Pattern), nil)
					request = request.WithContext(context.WithValue(request.Context(), core.ResolvedCallerKeyForTest{}, *core.NewResolvedCallerForTest(core.ResolvedCallerFieldsForTest{Actor: actor})))
					ran := 0
					gate := api.ServerRefuseLimitedTokenForTest(f.rig.Served, route, func(http.ResponseWriter, *http.Request) { ran++ })
					response := httptest.NewRecorder()
					api.WithAPIVersionForTest(route.Version, gate).ServeHTTP(response, request)
					refusal := apitest.GateRefusalOf(response)
					if got := (*requestkit.NewHandlerRefusalForTest(requestkit.HandlerRefusalFieldsForTest{Status: response.Code, Code: refusal.Code, Message: refusal.Error})); got != want || ran != 0 {
						t.Errorf("the shape gate answered %+v and ran its handler %d times, want %+v and no handler run", got, ran, want)
					}
				})
			}
		})
	}
}

func TestAServiceTokenGetsAdviceButStillCannotWrite(t *testing.T) {
	t.Parallel()
	f := newJudgeDispatchFixture(t)
	public := f.rig.Issue(t, apitest.BrokerTestProject, "Public service-token fixture", nil)
	private := f.rig.Issue(t, apitest.PrivateTestProject, "Private service-token fixture", nil)
	privateComment := apitest.CreateThreadComment(t, f.rig.Handler, private,
		map[string]any{"body": "Private service-token comment."}, apitest.BrokerTestPerson)
	f.rig.MakePrivate(t)
	apitest.RequireTaken(t, "the owner reads the private issue", f.rig.AsPerson(t, http.MethodGet, "/api/v1/issues/"+private, nil), http.StatusOK)
	rig := testserver.CapabilityRig{Check: f.rig.BrokerTokenRig, Call: f.rig.BrokerTokenRig}
	const renamed = "Renamed by a service token"
	for _, service := range []string{judgeFixtureService, publisherFixtureService} {
		class, refusal := f.Class(service), serviceTokenRefusal(t, f.rig.Served, service)
		advice := func(t *testing.T, issue string) string {
			t.Helper()
			targets, policy := titleUpdate(issue, renamed)
			answered := rig.Ask(t, class, "dispatch_issue_update", targets, policy)
			want := apitest.CapabilityStepForTest{
				Method: http.MethodPatch, Route: "/api/v2/issues/{key}", Path: "/api/v2/issues/" + issue,
				Verdict: "denied", Code: requestkit.HandlerRefusalCodeForTest(&refusal), Message: requestkit.HandlerRefusalMessageForTest(&refusal),
			}
			if step := apitest.OneStep(t, issue, answered.Answer); step != want || answered.Answer.Decision != "denied" || len(answered.Answer.Gaps) != 0 {
				t.Errorf("%s's advice on %s is %+v, want the one step %+v and no gap", service, issue, answered.Answer, want)
			}
			call := rig.MakeCall(t, class, "dispatch_issue_update", callArguments(targets, policy), nil)
			var refused apitest.RefusalAnswer
			if err := json.Unmarshal([]byte(call.Body), &refused); err != nil {
				t.Fatalf("%s's PATCH of %s answered %d %s, which is no refusal: %v", service, issue, call.Status, call.Body, err)
			}
			if got := (*requestkit.NewHandlerRefusalForTest(requestkit.HandlerRefusalFieldsForTest{Status: call.Status, Code: refused.Code, Message: refused.Error})); got != refusal ||
				call.Method != want.Method || call.Path != want.Path {
				t.Errorf("%s's %s %s answered %+v, want PATCH %s refused %+v", service, call.Method, call.Path, got, want.Path, refusal)
			}
			return strings.ReplaceAll(answered.Response.Body.String(), issue, "<supplied-issue>")
		}
		t.Run(service, func(t *testing.T) {
			t.Run("openapi", func(t *testing.T) {
				apitest.RequireTaken(t, service+" reads the API document", f.rig.Serve(class.Request(t, http.MethodGet, requestkit.OpenAPIV2Path, nil)), http.StatusOK)
			})
			t.Run("title-update", func(t *testing.T) {
				advice(t, public)
			})
			t.Run("hidden-and-missing-issue", func(t *testing.T) {
				if hidden, missing := advice(t, private), advice(t, apitest.MissingIssue); hidden != missing {
					t.Errorf("the advice differs beyond the supplied key:\nhidden  %s\nmissing %s", hidden, missing)
				}
			})
			t.Run("hidden-and-missing-reply-to-only", func(t *testing.T) {
				var answers [2]string
				for i, replyTo := range []string{privateComment.ID, capabilityMissingID} {
					answered := rig.Ask(t, class, "dispatch_comment", nil,
						map[string]any{"reply_to": replyTo})
					requireReplyOnEachRoute(t, "reply_to-only advice", answered.Answer,
						apitest.CapabilityStepForTest{Verdict: "denied", Code: requestkit.HandlerRefusalCodeForTest(&refusal), Message: requestkit.HandlerRefusalMessageForTest(&refusal)})
					answers[i] = strings.ReplaceAll(answered.Response.Body.String(), replyTo, "<supplied-comment>")
				}
				if answers[0] != answers[1] {
					t.Errorf("hidden and missing reply_to-only advice differs beyond the supplied identifier:\n%s\n%s", answers[0], answers[1])
				}
				for _, hidden := range []string{private, apitest.PrivateTestProject, "Private service-token fixture", privateComment.Body, apitest.BrokerTestPerson} {
					if strings.Contains(answers[0], hidden) {
						t.Errorf("reply_to-only advice disclosed %q: %s", hidden, answers[0])
					}
				}
			})
		})
	}
	if written := apitest.CountRows(t, f.rig.Database, `select count(*) from issues where title = $1`, renamed); written != 0 {
		t.Errorf("the refused title updates renamed %d issues, want none", written)
	}
}

func TestTheJudgeTokenIsRefusedOnEveryRouteButItsReadsAndCallerIntrospection(t *testing.T) {
	t.Parallel()
	f := newJudgeDispatchFixture(t)
	issue := f.rig.Issue(t, apitest.BrokerTestProject, "Judge route walk", map[string]any{"spec": "# Walk"})
	ask := f.answeredAsk(t, issue, "Which routes answer this token?")
	requireServiceTokenHeldToItsRoutes(t, f, judgeFixtureService, judgeReads(issue, ask))
	text := testserver.IntrospectionRoute(t, apptest.ReadOnlyTable(), "GET /api/v1/issues/{key}/artifacts/{slug}/text")
	mux := http.NewServeMux()
	mux.Handle(text.Method+" "+text.Pattern, api.ServerRouteHandlerForTest(f.rig.Served, text))
	request := f.Class(judgeFixtureService).Request(t, http.MethodGet, "/api/v1/issues/"+issue+"/artifacts/other/text", nil)
	response := httptest.NewRecorder()
	mux.ServeHTTP(response, request)
	got := apitest.GateRefusalOf(response)
	if want := serviceTokenRefusal(t, f.rig.Served, judgeFixtureService); (*requestkit.NewHandlerRefusalForTest(requestkit.HandlerRefusalFieldsForTest{Status: response.Code, Code: got.Code, Message: got.Error})) != want {
		t.Errorf("another artifact's text answered the judge's token %d %s, want %+v", response.Code, response.Body.String(), want)
	}
}

func TestTheLegionPublisherTokenIsRefusedOnEveryRouteButItsStagingAndCallerIntrospection(t *testing.T) {
	t.Parallel()
	admitted, refusal := requireServiceTokenHeldToItsRoutes(t, newJudgeDispatchFixture(t), publisherFixtureService, map[string]string{
		"GET /api/v2/merge-bot/staging": "/api/v2/merge-bot/staging?day=2026-12-07&repo=cybermonklabs%2Flegion",
	})
	routeNames := regexp.MustCompile(`(?:GET|POST|PUT|PATCH|DELETE) /[^ ,;)]+`)
	gotRoutes := routeNames.FindAllString(requestkit.HandlerRefusalMessageForTest(&refusal), -1)
	slices.Sort(gotRoutes)
	slices.Sort(admitted)
	if !slices.Equal(gotRoutes, admitted) {
		t.Errorf("publisher refusal %q names %v, want the admitted routes %v", requestkit.HandlerRefusalMessageForTest(&refusal), gotRoutes, admitted)
	}
}

func requireServiceTokenHeldToItsRoutes(t *testing.T, f judgeDispatchFixture, service string, own map[string]string) ([]string, requestkit.HandlerRefusalForTest) {
	t.Helper()
	served, class := f.rig.Served, f.Class(service)
	expectedRefusal := serviceTokenRefusal(t, served, service)
	admitted, refused := testserver.LayerVerdict{Passed: true}, testserver.LayerVerdict{Refusal: expectedRefusal}
	actor, _, err := api.ServerBrokerTokenActorForTest(served, class.Request(t, http.MethodGet, "/api/v2/me", nil))
	if err != nil || actor.Service == nil || *actor.Service != service {
		t.Fatalf("the broker's %s token resolved to %+v (%v), want that service", service, actor, err)
	}
	caller := *core.NewRuleCallerForTest(core.RuleCallerFieldsForTest{Actor: actor, Credential: actor.Credential, Broker: true})

	ran := 0
	standIn := func(w http.ResponseWriter, _ *http.Request) {
		ran++
		w.WriteHeader(http.StatusNoContent)
	}
	answer := func(handler http.Handler, request *http.Request) testserver.LayerVerdict {
		ran = 0
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if ran == 1 && response.Code == http.StatusNoContent {
			return admitted
		}
		refusal := apitest.GateRefusalOf(response)
		return testserver.LayerVerdict{Passed: ran != 0, Refusal: *requestkit.NewHandlerRefusalForTest(requestkit.HandlerRefusalFieldsForTest{Status: response.Code, Code: refusal.Code, Message: refusal.Error})}
	}

	table := apptest.ReadOnlyTable()
	if mounted := api.ServerMountedRoutesForTest(served); mounted == 0 || len(table) < mounted {
		t.Fatalf("the walk holds %d rows, want every one of the %d the server mounts", len(table), mounted)
	}
	reads, hosted := 0, 0
	var admittedRoutes, introspection []string
	for _, route := range table {
		name := route.Method + " " + route.Pattern
		want, path := refused, testserver.ReadOnlyProbePath(route.Pattern)
		if target, reader := own[name]; reader {
			want, path = admitted, target
			admittedRoutes = append(admittedRoutes, name)
			reads++
		} else if route.CallerIntrospection {
			want = admitted
			admittedRoutes = append(admittedRoutes, name)
			introspection = append(introspection, name)
		}
		route.Handler = standIn
		mux := http.NewServeMux()
		mux.Handle(name, api.ServerRouteHandlerForTest(served, route))
		request := class.Request(t, route.Method, path, testserver.RouteProbeBodyValue(route))
		if route.Caller.Kind == core.CallerHostedCI {
			hosted++
			ran = 0
			response := httptest.NewRecorder()
			mux.ServeHTTP(response, request)
			if apitest.NotTheHostedCIResolversRefusal(response) != "" || ran != 0 {
				t.Errorf("%s answered the %s token %d %s and ran its handler %d times, want the hosted CI resolver's refusal and no handler run, since a hosted CI route reads a GitHub-hosted job's Actions OIDC token alone",
					name, service, response.Code, response.Body.String(), ran)
			}
		} else if got := answer(mux, request); got != want {
			t.Errorf("%s answered the %s token %+v, want %+v", name, service, got, want)
		}
		judged, err := api.ServerJudgeLimitedTokenForTest(served, t.Context(), nil, caller, core.NewRuleStepForTest(core.RuleStepFieldsForTest{Route: &route, Path: core.StepPathForTest{"slug": "spec"}}), nil)
		if got := testserver.JudgeVerdict(t, served, testserver.VersionedRequest(route, request), judged, err); got != want {
			t.Errorf("the step judge of %s answered the %s token %+v, want %+v", name, service, got, want)
		}
	}
	if reads != len(own) {
		t.Errorf("the walk met %d of the %s token's own reads, want %d", reads, service, len(own))
	}
	for _, name := range []string{apitest.IntrospectionDocument, apitest.IntrospectionCheck, apitest.IntrospectionInvocation} {
		if !slices.Contains(introspection, name) {
			t.Errorf("the walk met no caller-introspection route %s, only %v", name, introspection)
		}
	}

	sockets := http.NewServeMux()
	api.LiveSocketPathForTest.Handle(sockets, api.ServerLiveSocketHandlerForTest(served, standIn))
	api.DocumentSocketPathForTest.Handle(sockets, api.ServerDocumentSocketHandlerForTest(served, apitest.SocketStandIn(standIn)))
	for _, path := range []string{core.LiveSocketPatternForTest, "/ws/doc/00000000-0000-0000-0000-000000000001"} {
		for _, chain := range []struct {
			name    string
			handler http.Handler
		}{{"its chain around a stand-in", sockets}, {"the mounted server", f.rig.Handler}} {
			if got := answer(chain.handler, class.Request(t, http.MethodGet, path, nil)); got != refused {
				t.Errorf("GET %s on %s answered the %s token %+v, want %+v", path, chain.name, service, got, refused)
			}
		}
	}
	t.Logf("%s: walked %d rows and both sockets: %d own reads, %d for caller introspection, %d hosted CI rows the hosted CI resolver refused, %d rows refused",
		service, len(table), reads, len(introspection), hosted, len(table)-reads-len(introspection)-hosted)
	return admittedRoutes, expectedRefusal
}

func (f judgeDispatchFixture) expectStatus(t *testing.T, client *http.Client, method, path string, want int) {
	t.Helper()
	request, err := http.NewRequestWithContext(t.Context(), method, f.url+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != want {
		t.Errorf("%s %s: got %d, want %d", method, path, response.StatusCode, want)
	}
}
