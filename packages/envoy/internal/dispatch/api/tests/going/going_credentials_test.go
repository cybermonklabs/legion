//go:build testhooks

package going_test

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	apiaccess "github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func routeOf(name string) string {
	parts := strings.SplitN(name, " ", 3)
	if len(parts) < 2 {
		return name
	}
	return parts[0] + " " + parts[1]
}

func TestTheCatalogueOffersNoWriteThatMakesChangesOrRevokesACredentialOrASignIn(t *testing.T) {
	t.Parallel()
	served := servedV2Routes()
	catalogue, err := api.BuildGoingAPIForTest(served)
	if err != nil {
		t.Fatalf("%s: %v", goingCatalogueFor, err)
	}
	families := []string{"/agent-tokens", "/machine-login", "/signins", "/credential-requests", "/credential-grants", "/push-subscriptions", "/me/github-account"}
	walked := map[string]int{}
	credentials := map[string]bool{}
	for _, route := range served {
		if route.Method == http.MethodGet {
			continue
		}
		name := route.Method + " " + route.Pattern
		for _, family := range families {
			if strings.Contains(route.Pattern, family) {
				walked[family]++
				credentials[name] = true
			}
		}
		if route.CreatesCredential || len(route.CreatesCredentialStates) != 0 || route.AnswerHoldsSecret {
			credentials[name] = true
		}
	}
	for _, family := range families {
		if walked[family] == 0 {
			t.Errorf("the walk found no write of %s in the served table: a renamed family would pass unseen", family)
		}
	}
	if len(credentials) == 0 {
		t.Fatal("the walk found no write of a credential or a sign-in in the served table")
	}
	for _, operation := range catalogue.Operations() {
		if credentials[routeOf(operation.Name)] {
			t.Errorf("the catalogue offers %s, a write of a credential or a sign-in, which the bar never makes", operation.Name)
		}
	}
	for name := range credentials {
		if !slices.ContainsFunc(catalogue.LeftOut(), func(out goingapi.LeftOut) bool { return routeOf(out.Name) == name }) {
			t.Errorf("the catalogue gives no reason for leaving out %s", name)
		}
	}
}

func TestTheCatalogueOffersNoRouteOfTheBarItselfAndNoRouteOfACredentialOrASignIn(t *testing.T) {
	t.Parallel()
	served := servedV2Routes()
	catalogue, err := api.BuildGoingAPIForTest(served)
	if err != nil {
		t.Fatalf("%s: %v", goingCatalogueFor, err)
	}
	offered := map[string]bool{}
	for _, operation := range catalogue.Operations() {
		offered[routeOf(operation.Name)] = true
	}
	reasoned := map[string]bool{}
	for _, out := range catalogue.LeftOut() {
		reasoned[routeOf(out.Name)] = true
	}
	facts := []struct {
		says  string
		holds func(core.ApiRouteForTest) bool
	}{
		{"it relays to the secrets broker", func(route core.ApiRouteForTest) bool {
			return slices.ContainsFunc(route.Refusals, func(refusal apicode.Refusal) bool {
				return refusal.Condition == apiaccess.BrokerUnconfiguredRefusalForTest.Condition
			})
		}},
		{"it manages the person's own agent tokens", func(route core.ApiRouteForTest) bool {
			return slices.Contains(route.OwnerRules, store.OwnerManagesPersonalTokens)
		}},
		{"it makes a credential", func(route core.ApiRouteForTest) bool {
			return route.CreatesCredential || len(route.CreatesCredentialStates) != 0
		}},
		{"its answer holds a secret", func(route core.ApiRouteForTest) bool { return route.AnswerHoldsSecret }},
		{"it is a route of the command bar itself", func(route core.ApiRouteForTest) bool {
			return strings.HasPrefix(route.Pattern, "/api/v2/going-")
		}},
		{"it is about a credential that no other fact marks", func(route core.ApiRouteForTest) bool {
			return slices.Contains([]string{"github-account", "push-subscriptions", "credential-broker"}, route.Resource)
		}},
	}
	for _, fact := range facts {
		found := 0
		for _, route := range served {
			if !fact.holds(route) {
				continue
			}
			found++
			name := route.Method + " " + route.Pattern
			if offered[name] {
				t.Errorf("the catalogue offers %s, and %s", name, fact.says)
			}
			if !reasoned[name] {
				t.Errorf("the catalogue gives no reason for leaving out %s, and %s", name, fact.says)
			}
		}
		if found == 0 {
			t.Errorf("UNKNOWN: no served route holds the fact that %s, so the walk could not see a route of it", fact.says)
		}
	}
}
