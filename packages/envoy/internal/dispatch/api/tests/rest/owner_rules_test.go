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
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestAnUndeclaredOwnerRuleIsRefused(t *testing.T) {
	t.Parallel()
	t.Run("in a capability check", aJudgedRouteRunsUnderItsOwnOwnerRules)
	_, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	storetest.TurnRowSecurityOn(t, database)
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
			ctx := context.WithValue(r.Context(), apitest.ExpectsUndeclaredRules{}, &heard)
			readRole := func(tx pgx.Tx) error {
				var role string
				err := tx.QueryRow(ctx, `select current_user::text`).Scan(&role)
				roles = append(roles, role)
				return err
			}
			got = pgx.BeginFunc(ctx, api.ServerDepsForTest(served).Store.Pool, func(tx pgx.Tx) error {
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
		for _, route := range api.MountRowForTest(made) {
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
	route := api.MountRowForTest(made)[0]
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
		if err != nil || verdict != api.AllowedStepForTest() || !judged {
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

func TestTheMergeReportOwnerReadStaysOnTheTailRoute(t *testing.T) {
	t.Parallel()
	const tail = "GET /api/v1/merge-window/repos/{owner}/{name}/tail"
	served := api.NewServerForTest(core.ServerFieldsForTest{Deps: core.Deps{TestHooks: core.TestHooks{Enabled: true}}})
	routes := api.ServerRoutesForTest(served)
	if faults := api.MergeReportOwnerRuleFaultsForTest(routes); len(faults) != 0 {
		t.Fatalf("the mounted route table has misplaced merge-report declarations: %q", faults)
	}
	nameOf := func(route core.ApiRouteForTest) string { return route.Method + " " + route.Pattern }
	var declared []string
	for _, route := range routes {
		if slices.Contains(route.OwnerRules, store.OwnerReadsMergeReports) {
			declared = append(declared, nameOf(route))
		}
	}
	if !slices.Equal(declared, []string{tail}) {
		t.Errorf("the routes %q declare the merge-report owner read, want %s alone", declared, tail)
	}
	const words = ": declares the merge-report owner read, which only " + tail + " may declare"
	for _, name := range []string{
		"GET /api/v2/merge-window/decisions", "GET /api/v2/merge-bot/shadow", "GET /api/v2/merge-bot/journal", "GET /api/v2/issues", "POST /api/v2/issues",
	} {
		index := slices.IndexFunc(routes, func(route core.ApiRouteForTest) bool { return nameOf(route) == name })
		if index < 0 {
			t.Fatalf("the mounted route table has no %s", name)
		}
		made := routes[index]
		made.OwnerRules = append(slices.Clone(made.OwnerRules), store.OwnerReadsMergeReports)
		if faults := api.MergeReportOwnerRuleFaultsForTest([]core.ApiRouteForTest{made}); !slices.Equal(faults, []string{name + words}) {
			t.Errorf("the faults of %s with the merge-report rule are %q, want %q", name, faults, name+words)
		}
	}
	const planted = "GET /api/v1/limits"
	declarations := slices.Clone(core.RouteRegistriesDeclarationsForTest(core.PackageRegistriesForTest()))
	index := slices.IndexFunc(declarations, func(route core.RouteDeclForTest) bool { return route.Method+" "+route.Pattern == planted })
	if index < 0 {
		t.Fatalf("no route declares %s", planted)
	}
	declarations[index].OwnerRules = append(slices.Clone(declarations[index].OwnerRules), store.OwnerReadsMergeReports)
	want := "api.Register: the route table declares the merge-report owner read where it may not stand: " + planted + words
	if refusal := testserver.RegisterRefusalOf(t, testserver.WithRouteRegistry(declarations)); !strings.Contains(refusal, want) {
		t.Errorf("Register refused the planted declaration with %q, want %q", refusal, want)
	}
}

func TestARefusedMergeReportOwnerReadIsHeardOnce(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		route string
		rules []store.OwnerRule
		write bool
	}{
		{"GET /api/v2/merge-window/decisions", nil, false},
		{"GET /api/v2/merge-window/decisions", []store.OwnerRule{store.OwnerReadsMergeReports}, false},
		{"GET /api/v2/merge-bot/shadow", []store.OwnerRule{store.OwnerReadsMergeReports}, false},
		{"GET /api/v1/merge-window/repos/{owner}/{name}/tail", []store.OwnerRule{store.OwnerReadsMergeReports}, true},
	} {
		var heard atomic.Int64
		ctx := store.WithOwnerRules(context.WithValue(t.Context(), apitest.ExpectsUndeclaredRules{}, &heard), row.route, row.rules)
		var err error
		if row.write {
			err = store.AsOwner(ctx, nil, store.OwnerReadsMergeReports, func(pgx.Tx) error {
				t.Errorf("%s: the refused write-capable callback ran", row.route)
				return nil
			})
		} else {
			err = store.AsOwnerIn(ctx, nil, store.OwnerReadsMergeReports, func(store.Queryer) error {
				t.Errorf("%s: the refused owner-read callback ran", row.route)
				return nil
			})
		}
		if !errors.Is(err, store.ErrOwnerRuleNotDeclared) || heard.Load() != 1 {
			t.Errorf("%s: the refusal is %v and was heard %d times, want ErrOwnerRuleNotDeclared, once", row.route, err, heard.Load())
		}
	}
}
