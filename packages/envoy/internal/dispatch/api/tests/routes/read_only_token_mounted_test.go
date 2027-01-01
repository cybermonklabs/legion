//go:build testhooks

package routes_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"

	"github.com/sjawhar/envoy/internal/dispatch/api/access"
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

// tokensOfEveryRow names the tokens that are sent to every row: a broker's token that holds person
// with no cut, one with a cut, and a personal token, which holds no person.
func tokensOfEveryRow(t *testing.T, tokens []testserver.ReadOnlyWalkToken) map[string]bool {
	t.Helper()
	every := map[string]bool{}
	for kind, is := range map[string]func(testserver.ReadOnlyWalkToken) bool{
		"a broker's token that holds person with no cut": func(token testserver.ReadOnlyWalkToken) bool {
			return !token.Personal && token.Cut == "" && token.Credential.Holds(model.ScopePerson)
		},
		"a broker's token with a cut": func(token testserver.ReadOnlyWalkToken) bool { return token.Cut != "" },
		"a personal token that holds no person": func(token testserver.ReadOnlyWalkToken) bool {
			return token.Personal && !token.Credential.Holds(model.ScopePerson)
		},
	} {
		at := slices.IndexFunc(tokens, is)
		if at < 0 {
			t.Fatalf("the walk sends no token of the kind %q", kind)
		}
		every[tokens[at].Name] = true
	}
	return every
}

// readOnlyWalkParts is the tests that divide walkReadOnlyTokens.
func readOnlyWalkParts() []func(*testing.T) {
	return []func(*testing.T){
		TestTheMountedServerAnswersEachReadOnlyTokenByItsClass1,
		TestTheMountedServerAnswersEachReadOnlyTokenByItsClass2,
		TestTheMountedServerAnswersEachReadOnlyTokenByItsClass3,
	}
}

func TestTheMountedServerAnswersEachReadOnlyTokenByItsClass1(t *testing.T) {
	t.Parallel()
	walkReadOnlyTokens(t)
}

func TestTheMountedServerAnswersEachReadOnlyTokenByItsClass2(t *testing.T) {
	t.Parallel()
	walkReadOnlyTokens(t)
}

func TestTheMountedServerAnswersEachReadOnlyTokenByItsClass3(t *testing.T) {
	t.Parallel()
	walkReadOnlyTokens(t)
}

// walkReadOnlyTokens sends the tokens of tokensOfEveryRow to every row, and for a route with cases to
// each case at the route's address, since each entry has its own class and caller rule. The answer follows from the
// token's scopes and cut and from the row's class and caller rule, so each other token is sent to
// one row of each answer and kind of caller, and to the rows that answer who the caller is. The
// parts take the requests in turn, so each request is sent by exactly one of them.
func walkReadOnlyTokens(t *testing.T) {
	t.Helper()
	parts := readOnlyWalkParts()
	part := slices.IndexFunc(parts, func(test func(*testing.T)) bool { return apitest.TestName(test) == t.Name() })
	if part < 0 {
		t.Fatalf("readOnlyWalkParts does not list %s, so nothing says which requests it sends", t.Name())
	}
	// The rig renders the OpenAPI document before it serves, as the dispatch command does.
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{TestHooks: true, Register: apptest.RegisterModules, PrepareOpenAPI: true})
	caller := testserver.NewBrokerCaller(t)
	tokens := readOnlyWalkTokens(t, rig, caller)
	table := apptest.ReadOnlyTable()
	process := documentProcessOf(t, rig.Deps.Docs)

	everyRow := tokensOfEveryRow(t, tokens)
	requests := 0
	for at, token := range tokens {
		met := map[string]bool{}
		for _, route := range core.RoutesAndEntries(table) {
			name := route.Method + " " + route.Pattern
			want := readOnlyAnswer(route, token)
			class := fmt.Sprintf("%q by the caller rule %v", want, route.Caller.Kind)
			namesTheCaller := name == access.AsOfCallerRowForTest || name == requestkit.AsOfCallerV2RowForTest
			if met[class] && !everyRow[token.Name] && !namesTheCaller && name != apitest.IntrospectionDocument {
				continue
			}
			met[class] = true
			requests++
			if requests%len(parts) != part {
				continue
			}
			response := rig.Serve(token.Probe(t, caller, table, route))
			switch want {
			case "":
				refusal, rule := apitest.GateRefusalOf(response), core.CallerRuleRefusalCodeForTest(route.Caller)
				gates := []string{contracts.DispatchReadOnlyToken, contracts.DispatchAsOfTokenNotServed, apitest.ReadWalkScopeCode}
				if response.Code == http.StatusUnauthorized || slices.Contains(gates, refusal.Code) ||
					!rule.IsZero() && notTheCallerRulesRefusal(response, route) == "" {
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
			case readWalkHostedCI:
				if why := apitest.NotTheHostedCIResolversRefusal(response); why != "" {
					t.Errorf("%s: %s %s, want the hosted CI resolver's refusal, since a hosted CI route reads a GitHub-hosted job's Actions OIDC token alone", token.Name, name, why)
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
			if namesTheCaller {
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
		}
		if len(met) == 0 {
			t.Fatalf("%s: walked no row", token.Name)
		}
		if at%len(parts) != part {
			continue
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
	}
}
