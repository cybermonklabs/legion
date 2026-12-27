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
	recording := make([]routeLayer, len(routeLayerTable))
	for row, layer := range routeLayerTable {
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
	table := routeLayerTable
	routeLayerTable = recording
	defer func() { routeLayerTable = table }()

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
		for row, layer := range table {
			if layer.applies(&route) {
				want = append(want, row)
			}
		}
		want = append(want, routesOwn)

		met, judged = nil, nil
		route.Handler = func(http.ResponseWriter, *http.Request) { met = append(met, routesOwn) }
		served.routeLayers(route)(httptest.NewRecorder(), httptest.NewRequest(route.Method, "/", nil))
		if !slices.Equal(met, want) {
			t.Errorf("%s: a request meets the rows %v (%d is the route's handler), want %v", name, met, routesOwn, want)
		}
		verdict, err := served.judgeStep(context.Background(), nil, nil, ruleCaller{}, plannedStep{route: &route, path: route.Pattern, values: stepPath{}}, judge)
		if err != nil || verdict != (capabilityStepAnswer{Verdict: verdictAllowed, Path: route.Pattern}) || !slices.Equal(judged, want) {
			t.Errorf("%s: judgeStep answers %+v and %v after the judges of the rows %v (%d is the route's judge), want allowed after %v",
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

func TestTheProjectSettingsJudgeRefusesARestrictedMemberAsItsGate(t *testing.T) {
	t.Parallel()
	served := &server{}
	route := tableRoute(t, "PATCH /api/v2/projects/{key}")
	if !routeHoldsProjectSettings(&route) {
		t.Fatalf("%s %s is not held as a project setting", route.Method, route.Pattern)
	}
	restricted := model.Viewer{Person: "limited@example.com", Restricted: true}
	request := httptest.NewRequest(route.Method, "/api/v2/projects/D", nil)
	request = versionedRequest(route, request.WithContext(withHeldViewer(request.Context(), restricted)))
	gate := gateVerdict(t, func(next http.HandlerFunc) http.HandlerFunc { return served.holdProjectSettingsLayer(route, next) }, request)
	judged, err := served.judgeProjectSettings(context.Background(), nil, ruleCaller{viewer: restricted}, &ruleStep{route: &route, path: stepPath{"key": "D"}}, nil)
	judge := judgeVerdict(t, served, request, judged, err)
	want := layerVerdict{refusal: handlerRefusal{status: http.StatusForbidden, code: apicode.RestrictedMember.Name(), message: projectSettingsRefusal}}
	if gate != want || judge != want {
		t.Errorf("a restricted member's project setting: the gate answers %+v and its judge %+v, want both %+v", gate, judge, want)
	}
}
