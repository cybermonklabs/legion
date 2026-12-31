//go:build testhooks

package routes_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func documentProcessOf(t *testing.T, documents docs.API) string {
	t.Helper()
	served, ok := documents.(http.Handler)
	if !ok {
		t.Fatalf("the document service %T serves no socket", documents)
	}
	answer := httptest.NewRecorder()
	served.ServeHTTP(answer, httptest.NewRequest(http.MethodGet, "/ws/doc/00000000-0000-0000-0000-000000000001", nil))
	process := answer.Header().Get(docs.ProcessHeader)
	if process == "" {
		t.Fatalf("the document service's own answer (%d %s) names no process in %s", answer.Code, strings.TrimSpace(answer.Body.String()), docs.ProcessHeader)
	}
	return process
}

func TestTheMountedServerAnswersEachReadOnlyTokenByItsClass(t *testing.T) {
	t.Parallel()
	// The rig renders the OpenAPI document before it serves, as the dispatch command does, so
	// the walk's GET /api/v2/openapi answers the rendered document.
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{TestHooks: true, Register: apptest.RegisterModules, PrepareOpenAPI: true})
	if !api.ServerOpenAPIPreparedForTest(rig.Served) {
		t.Fatal("the rig serves before it renders the /api/v2 OpenAPI document; the dispatch command renders it first (PrepareOpenAPI)")
	}
	caller := testserver.NewBrokerCaller(t)
	tokens := readOnlyWalkTokens(t, rig, caller)
	table := apptest.ReadOnlyTable()
	process := documentProcessOf(t, rig.Deps.Docs)

	heldToADecode := map[bool]bool{}
	for _, token := range tokens {
		var tally readOnlyTally
		// GateRefusalOf reads an answer that names no code or error without decoding it. The first
		// walk of a broker token and of a personal token hold that reading of every route's answer
		// to a whole decode.
		decodeEach := !heldToADecode[token.Personal]
		heldToADecode[token.Personal] = true
		for _, route := range table {
			name := route.Method + " " + route.Pattern
			response := rig.Serve(token.Probe(t, caller, route))
			if decodeEach {
				var decoded apitest.RefusalAnswer
				_ = json.Unmarshal(response.Body.Bytes(), &decoded)
				if read := apitest.GateRefusalOf(response); read != decoded {
					t.Errorf("%s: %s answered %d, which GateRefusalOf reads as %+v and a whole decode as %+v", token.Name, name, response.Code, read, decoded)
				}
			}
			want := readOnlyAnswer(route, token)
			switch want {
			case "":
				if refusal := apitest.GateRefusalOf(response); response.Code == http.StatusUnauthorized ||
					refusal.Code == contracts.DispatchReadOnlyToken || refusal.Code == contracts.DispatchAsOfTokenNotServed {
					t.Errorf("%s: %s is a read and answered %d %s, want its handler's own answer", token.Name, name, response.Code, response.Body.String())
				}
			case apitest.ReadWalkScopeCode:
				if refusal := apitest.GateRefusalOf(response); response.Code != http.StatusForbidden || refusal.Code != apitest.ReadWalkScopeCode {
					t.Errorf("%s: %s answered %d %s, want its scopes' 403 %s", token.Name, name, response.Code, response.Body.String(), apitest.ReadWalkScopeCode)
				}
			case readWalkRuleRefusal:
				if why := notTheCallerRulesRefusal(response, route); why != "" {
					t.Errorf("%s: %s %s, want its caller rule's 403 %s with no challenge",
						token.Name, name, why, core.CallerRuleRefusalCodeForTest(route.Caller))
				}
			case readWalkNoSession:
				if refusal := apitest.GateRefusalOf(response); response.Code != http.StatusBadRequest || refusal.Code != apicode.ActorKind.Name() {
					t.Errorf("%s: %s answered %d %s, want 400 %s", token.Name, name, response.Code, response.Body.String(), apicode.ActorKind)
				}
			default:
				if why := apitest.NotTheGatesRefusal(response, want, token.Cut); why != "" {
					t.Errorf("%s: %s %s, want 403 %s", token.Name, name, why, want)
				}
			}
			if name == apitest.IntrospectionDocument && response.Code != http.StatusOK {
				t.Errorf("%s: %s answered %d %s, want 200", token.Name, name, response.Code, response.Body.String())
			}
			if name == api.AsOfCallerRowForTest || name == api.AsOfCallerV2RowForTest {
				wantCut := "null"
				if token.Cut != "" {
					wantCut = `"` + token.Cut + `"`
				}
				var answer struct {
					Cut json.RawMessage `json:"cut"`
				}
				if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil || response.Code != http.StatusOK || string(answer.Cut) != wantCut {
					t.Errorf("%s: %s answered %d %s, want 200 with the cut %s", token.Name, name, response.Code, response.Body.String(), wantCut)
				}
			}
			tally.Count(want)
		}

		live := rig.Serve(token.Presenting(t, caller, http.MethodGet, core.LiveSocketPatternForTest, nil))
		liveWant := liveSocketAnswer(token)
		if why := apitest.NotTheGatesRefusal(live, liveWant, token.Cut); why != "" {
			t.Errorf("%s: GET %s %s, want 403 %s", token.Name, core.LiveSocketPatternForTest, why, liveWant)
		}
		room := "/ws/doc/00000000-0000-0000-0000-000000000001"
		document := rig.Serve(token.Presenting(t, caller, http.MethodGet, room, nil))
		var documentWant string
		switch {
		case token.Personal && token.Credential.Holds(model.ScopePerson):
			documentWant = "404 for the missing room"
			if document.Code != http.StatusNotFound {
				t.Errorf("%s: GET %s answered %d %s, want %s once the token is admitted read-only", token.Name, room, document.Code, strings.TrimSpace(document.Body.String()), documentWant)
			}
		case token.Personal:
			documentWant = "401 UNAUTHORIZED"
			if refusal := apitest.GateRefusalOf(document); document.Code != http.StatusUnauthorized || refusal.Code != "UNAUTHORIZED" {
				t.Errorf("%s: GET %s answered %d %s, want %s for a token without person", token.Name, room, document.Code, strings.TrimSpace(document.Body.String()), documentWant)
			}
		default:
			if why := apitest.NotTheGatesRefusal(document, liveWant, token.Cut); why != "" {
				t.Errorf("%s: GET %s %s, want 403 %s, as GET %s answers it", token.Name, room, why, liveWant, core.LiveSocketPatternForTest)
			}
		}
		if named := document.Header().Get(docs.ProcessHeader); named != process {
			t.Errorf("%s: GET %s names the process %q in %s, want %q, the one the document service names", token.Name, room, named, docs.ProcessHeader, process)
		}
		if tally.walked == 0 {
			t.Fatalf("%s: walked no row", token.Name)
		}
	}
}
