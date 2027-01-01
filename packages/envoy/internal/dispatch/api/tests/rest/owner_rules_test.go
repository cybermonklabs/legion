//go:build testhooks

package rest_test

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestAnUndeclaredOwnerRuleIsRefused(t *testing.T) {
	t.Parallel()
	t.Run("in a capability check", aJudgedRouteRunsUnderItsOwnOwnerRules)
	_, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	requests := storetest.Request(t, database).Pool
	const rule store.OwnerRule = "a rule of this test"
	for _, row := range []struct {
		pattern string
		rules   []store.OwnerRule
		want    error
	}{
		{"/owner-rule-undeclared", nil, store.ErrOwnerRuleNotDeclared},
		{"/owner-rule-declared", []store.OwnerRule{rule}, nil},
	} {
		var got error
		var heard atomic.Int64
		var roles []string
		made := testserver.MadeUpRow()
		made.Versions, made.Pattern, made.OwnerRules = core.OnlyV2ForTest, row.pattern, row.rules
		made.Handler = func(w http.ResponseWriter, r *http.Request) {
			ctx := testserver.ExpectUndeclaredRules(store.WithViewer(r.Context(), store.Viewer{}), &heard)
			readRole := func(tx pgx.Tx) error {
				var role string
				err := tx.QueryRow(ctx, `select current_user::text`).Scan(&role)
				roles = append(roles, role)
				return err
			}
			got = pgx.BeginFunc(ctx, requests, func(tx pgx.Tx) error {
				if err := readRole(tx); err != nil {
					return err
				}
				if err := store.AsOwner(ctx, tx, rule, readRole); err != nil {
					return err
				}
				return readRole(tx)
			})
			w.WriteHeader(http.StatusNoContent)
		}
		mux := http.NewServeMux()
		for _, route := range requestkit.MountRowForTest(made) {
			mux.HandleFunc(route.Method+" "+route.Pattern, api.ServerRouteHandlerForTest(served, route))
		}
		if response := apitest.DispatchRequest(t, mux, http.MethodGet, "/api/v2"+row.pattern, nil, "alice"); response.Code != http.StatusNoContent {
			t.Fatalf("%s answered %d %s, want its handler's 204", row.pattern, response.Code, response.Body)
		}
		if !errors.Is(got, row.want) {
			t.Errorf("%s: the owner read answered %v, want %v", row.pattern, got, row.want)
		}
		if refused := heard.Load(); refused != 0 != (row.want != nil) {
			t.Errorf("%s: the run's guard heard of %d refusals, want one: %t", row.pattern, refused, row.want != nil)
		}
		switch {
		case len(roles) == 0 || roles[0] != store.RequestRole:
			t.Errorf("%s: the transaction began as %v, want %s", row.pattern, roles, store.RequestRole)
		case row.want != nil && len(roles) != 1:
			t.Errorf("%s: the refused rule ran as %v", row.pattern, roles[1:])
		case row.want == nil && (len(roles) != 3 || roles[1] == store.RequestRole || roles[2] != store.RequestRole):
			t.Errorf("%s: the transaction ran as %v, want the tables' owner for the rule alone", row.pattern, roles)
		}
	}
}

func aJudgedRouteRunsUnderItsOwnOwnerRules(t *testing.T) {
	const judgedRule, askingRule store.OwnerRule = "a rule of the judged route", "a rule of the asking route"
	made := testserver.MadeUpRow()
	made.Versions, made.Pattern, made.OwnerRules = core.OnlyV2ForTest, "/owner-rule-judged", []store.OwnerRule{judgedRule}
	route := requestkit.MountRowForTest(made)[0]
	table := api.RouteLayerTableForTest()
	for name, ctx := range map[string]context.Context{
		"no rules held":            t.Context(),
		"the asking route's rules": store.WithOwnerRules(t.Context(), "POST /asking-route", []store.OwnerRule{askingRule}),
	} {
		run := func(ctx context.Context, rule store.OwnerRule) error {
			return store.AsOwner(ctx, nil, rule, func(pgx.Tx) error { return nil })
		}
		judged := false
		judge := func(_ *core.Server, ctx context.Context, _ core.QueryerForTest, _ core.RuleCallerForTest, _ core.RuleStepForTest) (*core.RuleAtCallForTest, error) {
			judged = true
			if err := run(ctx, judgedRule); err != nil {
				t.Errorf("%s: the judged route's own rule is refused: %v", name, err)
			}
			if err := run(ctx, askingRule); !errors.Is(err, store.ErrOwnerRuleNotDeclared) {
				t.Errorf("%s: the asking route's rule answered %v, want %v", name, err, store.ErrOwnerRuleNotDeclared)
			}
			return nil, nil
		}
		verdict, err := api.ServerJudgeRulesForTest(&api.ServerForTest{Server: &core.Server{}}, ctx, nil, nil, core.RuleCallerForTest{},
			core.NewRuleStepForTest(core.RuleStepFieldsForTest{Route: &route, Path: core.StepPathForTest{}}), judge, table[len(table)-1:])
		if err != nil || verdict != requestkit.AllowedStepForTest() || !judged {
			t.Errorf("%s: judgeRules answered %+v, %v and ran the route's judge: %t; want it allowed by that judge", name, verdict, err, judged)
		}
	}
}

func TestAModuleDefaultSetsNoOwnerRules(t *testing.T) {
	t.Parallel()
	registries := testserver.WithRouteRegistry(core.RouteRegistriesDeclarationsForTest(core.PackageRegistriesForTest()))
	*core.RouteRegistryDefaultsForTest(core.RouteRegistriesV1LegacyForTest(&registries)) = core.Policy{OwnerRules: []store.OwnerRule{store.OwnerWalksIssueTree}}
	const want = "module v1legacy: its default policy sets OwnerRules, which only a route's own declaration states"
	if refusal := testserver.RegisterRefusalOf(t, registries); !strings.Contains(refusal, want) {
		t.Errorf("Register refused a default that sets OwnerRules with %q, want %q", refusal, want)
	}
}

// A close can ask GitHub for the pull requests of a result's commit, attribute them and store them. Without the two rules
// it answers 503 wherever it needs that read, which the tests of the route itself may never reach.
func TestEveryRouteThatClosesIssuesMayAttributeAndStoreTheirPullRequests(t *testing.T) {
	t.Parallel()
	closing := 0
	for _, route := range api.ServerRoutesForTest(&api.ServerForTest{Server: &core.Server{}}) {
		if !slices.ContainsFunc(route.Refusals, func(refusal apicode.Refusal) bool { return refusal.Condition == apicode.IssueChecksUnread }) {
			continue
		}
		closing++
		for _, rule := range []store.OwnerRule{store.OwnerAttributesPullRequests, store.OwnerStoresPullRequestHeads} {
			if !slices.Contains(route.OwnerRules, rule) {
				t.Errorf("%s %s reads the checks of the issues it closes, and its OwnerRules leave out %q", route.Method, route.Pattern, rule)
			}
		}
	}
	if closing == 0 {
		t.Error("no route declares that the checks of a close could not be read, so the test looked at none")
	}
}
