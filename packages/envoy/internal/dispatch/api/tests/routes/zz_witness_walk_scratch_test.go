//go:build testhooks

package routes_test

import (
	"fmt"
	"maps"
	"net/http"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
)

func scratchWitnessDeref(s *string) string {
	if s == nil {
		return "<null>"
	}
	return *s
}

func TestScratchWitnessTokenIsAnsweredByItsClassOnEveryRow(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{TestHooks: true, Register: apptest.RegisterModules, PrepareOpenAPI: true})
	caller := testserver.NewBrokerCaller(t)
	answer := apitest.ReadOnlyToken(caller.Jkt)
	answer.Service, answer.Session = "staging-check-witness", "staging-check-witness-legion-delivery"
	const presented = "a-read-only-token-of-the-staging-check-witness"
	rig.Broker.Says(presented, answer)
	actor, _, err := api.ServerBrokerTokenActorForTest(rig.Served, caller.Presenting(t, http.MethodGet, "/api/v2/me", presented, nil))
	if err != nil || actor.Credential == nil || !actor.Credential.ReadOnly {
		t.Fatalf("Dispatch's actor of the witness's token is %+v (%v), want a read-only credential", actor, err)
	}
	credential := actor.Credential
	t.Logf("actor: kind=%s id=%s service=%s project=%s owner=%s; credential read_only=%t scopes=%v project_scope=%q projects=%v session=%s principal=%q",
		actor.Kind, actor.ID, scratchWitnessDeref(actor.Service), scratchWitnessDeref(actor.Project), scratchWitnessDeref(actor.Owner),
		credential.ReadOnly, credential.Scopes, credential.ProjectScope, credential.Projects, credential.Session, credential.Principal)
	token := testserver.ReadOnlyWalkToken{Name: "the staging-check witness's read entry token", Token: presented, Actor: actor, Credential: credential}
	table := apptest.ReadOnlyTable()
	rows, writes, writesRefused := 0, 0, 0
	classes := map[string]int{}
	answered := map[string]int{}
	for _, route := range core.RoutesAndEntries(table) {
		rows++
		name := route.Method + " " + route.Pattern
		want := readOnlyAnswer(route, token)
		response := rig.Serve(token.Probe(t, caller, table, route))
		refusal := apitest.GateRefusalOf(response)
		outcome := fmt.Sprintf("%d %s", response.Code, refusal.Code)
		classes[fmt.Sprintf("want %q", want)]++
		answered[outcome]++
		t.Logf("row %d: %s (caller rule %v) -> %s; want %q", rows, name, route.Caller.Kind, outcome, want)
		if route.Method != http.MethodGet && !route.CallerIntrospection {
			writes++
			if response.Code == http.StatusForbidden && refusal.Code == contracts.DispatchReadOnlyToken {
				writesRefused++
			}
		}
		if route.Method != http.MethodGet && !route.CallerIntrospection && response.Code < 300 {
			t.Errorf("%s: a write row answered %d %s to the witness's read-only token", name, response.Code, response.Body.String())
		}
		switch want {
		case "":
			rule := core.CallerRuleRefusalCodeForTest(route.Caller)
			gates := []string{contracts.DispatchReadOnlyToken, contracts.DispatchAsOfTokenNotServed, apitest.ReadWalkScopeCode}
			if response.Code == http.StatusUnauthorized || slices.Contains(gates, refusal.Code) ||
				!rule.IsZero() && notTheCallerRulesRefusal(response, route) == "" {
				t.Errorf("%s is a read and answered %d %s, want its handler's own answer", name, response.Code, response.Body.String())
			}
		case apitest.ReadWalkScopeCode:
			if response.Code != http.StatusForbidden || refusal.Code != apitest.ReadWalkScopeCode {
				t.Errorf("%s answered %d %s, want its scopes' 403 %s", name, response.Code, response.Body.String(), apitest.ReadWalkScopeCode)
			}
		case readWalkRuleRefusal:
			if why := notTheCallerRulesRefusal(response, route); why != "" {
				t.Errorf("%s %s, want its caller rule's 403 %s with no challenge", name, why, core.CallerRuleRefusalCodeForTest(route.Caller))
			}
		case readWalkNoSession:
			if response.Code != http.StatusBadRequest || refusal.Code != apicode.ActorKind.Name() {
				t.Errorf("%s answered %d %s, want 400 %s", name, response.Code, response.Body.String(), apicode.ActorKind)
			}
		default:
			if why := apitest.NotTheGatesRefusal(response, want, ""); why != "" {
				t.Errorf("%s %s, want 403 %s", name, why, want)
			}
		}
	}
	for _, class := range slices.Sorted(maps.Keys(classes)) {
		t.Logf("summary: %d rows %s", classes[class], class)
	}
	for _, outcome := range slices.Sorted(maps.Keys(answered)) {
		t.Logf("summary: %d rows answered %s", answered[outcome], outcome)
	}
	t.Logf("summary: %d rows walked; %d write rows (method other than GET, not caller introspection), %d of them answered 403 %s", rows, writes, writesRefused, contracts.DispatchReadOnlyToken)
	if writes == 0 || writesRefused != writes {
		t.Errorf("%d of %d write rows answered 403 %s, want every one", writesRefused, writes, contracts.DispatchReadOnlyToken)
	}
}
