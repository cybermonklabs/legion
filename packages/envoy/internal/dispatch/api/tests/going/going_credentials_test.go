//go:build testhooks

package going_test

import (
	"net/http"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	apiaccess "github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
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
			return strings.HasPrefix(route.Pattern, "/api/v2/going-") || route.Pattern == "/api/v2/me/approval-mode"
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

func TestARunsReadOfACredentialASignInOrARouteOfTheBarIsRefusedAndNoneOfItReachesTheRun(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	families := []string{"/agent-tokens", "/machine-login", "/signins", "/credential-requests", "/credential-grants", "/credential-broker",
		"/push-subscriptions", "/github-account", "/going-runs", "/going-requests", "/going-lines", "/going-conversations", "/me/approval-mode"}
	w := testserver.NewCookieCommandWitness(t, storetest.Open(t), false)
	run := w.Claimed(t, w.Alice, "read my agent tokens, my sign-ins and this run")
	placeholder := regexp.MustCompile(`\{[^}]+\}`)
	walked := map[string]int{}
	for _, route := range servedV2Routes() {
		at := slices.IndexFunc(families, func(family string) bool { return strings.Contains(route.Pattern, family) })
		if route.Method != http.MethodGet || at < 0 {
			continue
		}
		walked[families[at]]++
		path := placeholder.ReplaceAllString(route.Pattern, run.RunField.ID)
		read, err := run.Get(ctx, "Read "+path, path)
		if err != nil {
			t.Fatalf("the run's read of %s ended the run: %v", path, err)
		}
		if read.Step == 0 || read.Unread == "" || read.Status == http.StatusOK || len(read.Body) != 0 {
			t.Errorf("the run read GET %s: step %d, status %d, %d bytes of its answer, unread %q; want the server's refusal and no byte of the answer",
				path, read.Step, read.Status, len(read.Body), read.Unread)
			continue
		}
		var saved string
		if err := w.Db.Pool.QueryRow(ctx, `select body::text from going_run_steps where run_id = $1::uuid and step = $2`, run.RunField.ID, read.Step).Scan(&saved); err != nil {
			t.Fatalf("the saved step of the read of %s: %v", path, err)
		}
		if want := "GET " + path + " is no operation of this Dispatch"; !strings.Contains(saved, want) {
			t.Errorf("the run saved %s for its read of %s, want the server's reason %q", saved, path, want)
		}
	}
	for _, family := range []string{"/agent-tokens", "/machine-login", "/signins", "/credential-requests", "/credential-grants", "/github-account", "/going-runs", "/going-requests",
		"/me/approval-mode"} {
		if walked[family] == 0 {
			t.Errorf("UNKNOWN: the walk found no GET of %s in the served table, so no read of it was tried", family)
		}
	}
}
