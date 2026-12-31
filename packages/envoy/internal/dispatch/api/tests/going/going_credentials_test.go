//go:build testhooks

package going_test

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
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
