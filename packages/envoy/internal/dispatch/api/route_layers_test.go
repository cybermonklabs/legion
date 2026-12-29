package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestEachRoutesStepIsJudgedByTheLayersItsRequestMeets(t *testing.T) {
	const routesOwn = -1
	var met, judged []int
	table := routeLayerTable()
	recording := make([]routeLayer, len(table))
	for row, layer := range table {
		recording[row] = routeLayer{
			applies: layer.applies,
			wrap: func(_ *server, _ apiRoute, next http.HandlerFunc) http.HandlerFunc {
				return func(w http.ResponseWriter, r *http.Request) {
					met = append(met, row)
					next(w, r)
				}
			},
			judge: func(*server, context.Context, queryer, ruleCaller, *ruleStep, []byte) (layerJudgement, error) {
				judged = append(judged, row)
				return layerJudgement{}, nil
			},
		}
	}
	served := &server{deps: Deps{TestHooksEnabled: true}}
	routes := served.routes()
	if len(routes) == 0 {
		t.Fatal("the table holds no route")
	}
	judge := func(*server, context.Context, queryer, ruleCaller, ruleStep) (*ruleAtCall, error) {
		judged = append(judged, routesOwn)
		return nil, nil
	}
	for _, route := range routes {
		name := route.Method + " " + route.Pattern
		var want []int
		for row, layer := range slices.Backward(table) {
			if layer.applies(route) {
				want = append(want, row)
			}
		}
		want = append(want, routesOwn)

		met, judged = nil, nil
		route.Handler = func(http.ResponseWriter, *http.Request) { met = append(met, routesOwn) }
		served.throughLayers(recording, route)(httptest.NewRecorder(), httptest.NewRequest(route.Method, "/", nil))
		if !slices.Equal(met, want) {
			t.Errorf("%s: a request meets the rows %v (%d is the route's handler), want %v", name, met, routesOwn, want)
		}
		verdict, err := served.judgeRules(context.Background(), nil, nil, ruleCaller{}, &ruleStep{route: &route, path: stepPath{}}, judge, recording)
		if err != nil || verdict != allowedStep() || !slices.Equal(judged, want) {
			t.Errorf("%s: judgeRules answers %+v and %v after the judges of the rows %v (%d is the route's judge), want allowed after %v",
				name, verdict, err, judged, routesOwn, want)
		}
	}
}

type layerVerdict struct {
	passed  bool
	refusal handlerRefusal
}

func versionedRequest(route apiRoute, r *http.Request) *http.Request {
	var versioned *http.Request
	withAPIVersion(route.Version, func(_ http.ResponseWriter, r *http.Request) { versioned = r })(httptest.NewRecorder(), r)
	return versioned
}

func gateVerdict(t *testing.T, gate func(http.HandlerFunc) http.HandlerFunc, r *http.Request) layerVerdict {
	t.Helper()
	passed := false
	response := httptest.NewRecorder()
	gate(func(http.ResponseWriter, *http.Request) { passed = true })(response, r)
	if passed {
		return layerVerdict{passed: true}
	}
	var body errorBody
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatalf("the gate answered %d %s, which is no refusal: %v", response.Code, response.Body.String(), err)
	}
	return layerVerdict{refusal: handlerRefusal{status: response.Code, code: body.Code, message: body.Error}}
}

func judgeVerdict(t *testing.T, served *server, r *http.Request, judged layerJudgement, err error) layerVerdict {
	t.Helper()
	if err != nil {
		t.Fatalf("the judge failed: %v", err)
	}
	if judged.refusal == nil {
		return layerVerdict{passed: true}
	}
	return layerVerdict{refusal: served.handlerRefusalOf(r, judged.refusal)}
}

func TestTheLimitedTokenJudgeRefusesAServiceCallerAsItsGate(t *testing.T) {
	t.Parallel()
	served := &server{}
	served.publisherRefusal = legionPublisherRefusalFor(served.routes())
	judgeService, publisherService := oauthwire.DispatchJudge, "legion-full-suite-publisher"
	dispatchJudge := model.Actor{Kind: "session", ID: "judge", Service: &judgeService,
		Credential: &model.Credential{ReadOnly: true, ProjectScope: ciphertoken.ProjectScopeNone}}
	writingJudge := model.Actor{Kind: "session", ID: "judge", Service: &judgeService,
		Credential: &model.Credential{ProjectScope: ciphertoken.ProjectScopeNone}}
	projectJudge := model.Actor{Kind: "session", ID: "judge", Service: &judgeService,
		Credential: &model.Credential{ReadOnly: true, ProjectScope: ciphertoken.ProjectScopeNone, Projects: []string{"D"}}}
	writingPublisher := model.Actor{Kind: "session", ID: "publisher", Service: &publisherService, Credential: &model.Credential{}}
	readingPublisher := model.Actor{Kind: "session", ID: "publisher", Service: &publisherService, Credential: &model.Credential{ReadOnly: true}}
	publisherNamedAccount := model.Actor{Service: &publisherService,
		Credential: &model.Credential{ServiceAccount: true, ServiceAccountIssuer: "https://issuer.example"}}
	unauthorized := layerVerdict{refusal: handlerRefusal{status: http.StatusUnauthorized, code: apicode.Unauthorized.Name(), message: "invalid bearer token"}}
	publisherRefused := layerVerdict{refusal: handlerRefusal{status: http.StatusForbidden, code: apicode.ReadOnlyToken.Name(), message: served.publisherRefusal}}
	for _, row := range []struct {
		name, route, path string
		actor             model.Actor
		broker            bool
		want              layerVerdict
	}{
		{"the Dispatch judge's read-only credential on a write", "PATCH /api/v2/issues/{key}", "/api/v2/issues/D-1", dispatchJudge, true, unauthorized},
		{"the Dispatch judge's credential that is not read-only on caller introspection", introspectionCheck, capabilityChecksPath, writingJudge, true, unauthorized},
		{"the Dispatch judge's credential that names a project on caller introspection", introspectionCheck, capabilityChecksPath, projectJudge, true, unauthorized},
		{"the Legion publisher's writing credential on a write", "PATCH /api/v2/issues/{key}", "/api/v2/issues/D-1", writingPublisher, true, publisherRefused},
		{"the Legion publisher's read-only credential on a read other than its staging records", "GET /api/v2/issues/{key}", "/api/v2/issues/D-1", readingPublisher, true, publisherRefused},
		{"a service-account token whose subject is the Legion publisher's name, which the gate does not resolve", "PATCH /api/v2/issues/{key}", "/api/v2/issues/D-1",
			publisherNamedAccount, false, layerVerdict{passed: true}},
	} {
		route := tableRoute(t, row.route)
		request := httptest.NewRequest(route.Method, row.path, nil)
		if row.broker {
			request = request.WithContext(context.WithValue(request.Context(), resolvedCallerKey{}, resolvedCaller{actor: row.actor}))
		}
		request = versionedRequest(route, request)
		gate := gateVerdict(t, func(next http.HandlerFunc) http.HandlerFunc { return served.refuseLimitedToken(route, next) }, request)
		judged, err := served.judgeLimitedToken(context.Background(), nil, ruleCaller{actor: row.actor, credential: row.actor.Credential, broker: row.broker},
			&ruleStep{route: &route, path: stepPath{"key": "D-1"}}, nil)
		judge := judgeVerdict(t, served, request, judged, err)
		if gate != row.want || judge != row.want {
			t.Errorf("%s: the gate answers %+v and its judge %+v, want both %+v", row.name, gate, judge, row.want)
		}
	}
}

func TestTheCallerJudgesRefuseAsTheirGates(t *testing.T) {
	t.Parallel()
	served := &server{deps: Deps{IssueCreateScope: true}}
	project := "D"
	member, limited := model.Viewer{Person: "member@example.com", Open: true}, model.Viewer{Person: "limited@example.com", Restricted: true}
	session := func(scopes ...string) model.Actor {
		return model.Actor{Kind: "session", ID: "s-own", Proven: true, Project: &project, Credential: &model.Credential{Session: "s-own", Scopes: scopes}}
	}
	callers := []struct {
		name   string
		actor  model.Actor
		human  bool
		viewer model.Viewer
		names  *model.Actor
	}{
		{name: "a person at a browser", actor: model.Actor{Kind: "user", ID: "member@example.com", Credential: personCredential, Proven: true}, human: true, viewer: member},
		{name: "a limited member at a browser", actor: model.Actor{Kind: "user", ID: "limited@example.com", Credential: personCredential, Proven: true}, human: true, viewer: limited},
		{name: "a session's token with no scope", actor: session(), viewer: member},
		{name: "a session's token holding person", actor: session(model.ScopePerson), viewer: member},
		{name: "a session's token holding issue-create", actor: session(model.ScopeIssueCreate), viewer: member},
		{name: "the shared token", actor: model.Actor{Credential: scopelessCredential}, viewer: member},
		{name: "the shared token naming the path's session", actor: model.Actor{Credential: scopelessCredential}, viewer: member, names: &model.Actor{Kind: "session", ID: "s-path"}},
		{name: "the shared token naming another session", actor: model.Actor{Credential: scopelessCredential}, viewer: member, names: &model.Actor{Kind: "session", ID: "s-other"}},
	}
	refused := map[callerKind]bool{}
	for _, route := range served.routes() {
		name := route.Method + " " + route.Pattern
		if _, judged := judgedRoutes[name]; !judged {
			continue
		}
		values := stepPath{"key": project, "session_id": "s-path"}
		for _, caller := range callers {
			decoded := &v2Request{bodyRead: true}
			if route.Caller.Kind == callerFollower {
				body, err := json.Marshal(actorInput{Actor: caller.names})
				if err == nil {
					decoded, err = mustV2Decoder(route).decodeBody(values, body)
				}
				if err != nil {
					t.Fatalf("%s, %s: decode the body the request sends: %v", name, caller.name, err)
				}
			}
			request := httptest.NewRequest(route.Method, "/", nil)
			for name, value := range values {
				request.SetPathValue(name, value)
			}
			ctx := context.WithValue(request.Context(), resolvedCallerKey{}, resolvedCaller{actor: caller.actor, human: caller.human})
			request = versionedRequest(route, withDecodedV2(request.WithContext(withHeldViewer(ctx, caller.viewer)), decoded))
			gate := gateVerdict(t, func(next http.HandlerFunc) http.HandlerFunc {
				return served.gateCallerScopes(route, served.gateCallerRule(route, served.gateCallerRuleLate(route, next)))
			}, request)
			judge := layerVerdict{passed: true}
			for _, row := range []layerJudge{(*server).judgeCallerScopes, (*server).judgeCallerRule, (*server).judgeCallerRuleLate} {
				judged, err := row(served, context.Background(), nil,
					ruleCaller{actor: caller.actor, human: caller.human, credential: caller.actor.Credential, viewer: caller.viewer},
					&ruleStep{route: &route, path: values, decoded: decoded}, nil)
				if judge = judgeVerdict(t, served, request, judged, err); !judge.passed {
					break
				}
			}
			if gate != judge {
				t.Errorf("%s, %s: the caller gate answers %+v and its judges %+v, want both alike", name, caller.name, gate, judge)
			}
			refused[route.Caller.Kind] = refused[route.Caller.Kind] || !gate.passed
		}
	}
	for _, kind := range []callerKind{callerPerson, callerBearer, callerIssueCreator, callerFollower} {
		if !refused[kind] {
			t.Errorf("no route of the caller rule %s refused a caller of this test", callerKindName(kind))
		}
	}
}
