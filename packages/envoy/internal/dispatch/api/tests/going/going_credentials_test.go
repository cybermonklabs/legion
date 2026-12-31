//go:build testhooks

package going_test

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
)

func TestTheCatalogueOffersNoWriteThatMakesChangesOrRevokesACredentialOrASignIn(t *testing.T) {
	t.Parallel()
	catalogue, err := api.BuildGoingAPIForTest(servedV2Routes())
	if err != nil {
		t.Fatalf("%s: %v", goingCatalogueFor, err)
	}
	credential := func(name string) bool {
		return !strings.HasPrefix(name, http.MethodGet+" ") && slices.ContainsFunc([]string{"/agent-tokens", "/machine-login", "/signins", "/credential-requests"},
			func(part string) bool { return strings.Contains(name, part) })
	}
	walked := 0
	for _, left := range catalogue.LeftOut() {
		if credential(left.Name) {
			walked++
		}
	}
	for _, operation := range catalogue.Operations() {
		if credential(operation.Name) {
			walked++
			t.Errorf("the catalogue offers %s, a write of a credential or a sign-in, which the bar never makes", operation.Name)
		}
	}
	if walked == 0 {
		t.Fatal("the walk found no write of a credential or a sign-in in the served table, offered or left out")
	}
}
