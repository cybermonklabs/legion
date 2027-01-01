//go:build testhooks

package routes_test

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/documents"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/sidebyside"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var callerDaemonMounts = []string{
	"PUT /api/v1/issues/{key}/attestations/{generation}/{task}/{attester}/{place}",
	"PUT /api/v1/issues/{key}/pull-request-attestations/{generation}/{task}/{attester}/{place}/{owner}/{repo}/{number}",
	"PUT /api/v1/issues/{key}/role-holders",
	"PUT /api/v1/issues/{key}/steps/{id}/experiment",
	"PUT /api/v1/issues/{key}/steps/{id}/rating",
	"POST /api/v2/issues/{key}/role-failures",
	"PUT /api/v2/issues/{key}/attestations/{generation}/{task}/{attester}/{place}",
	"PUT /api/v2/issues/{key}/pull-request-attestations/{generation}/{task}/{attester}/{place}/{owner}/{repo}/{number}",
	"PUT /api/v2/issues/{key}/role-holder-session-set",
	"PUT /api/v2/issues/{key}/role-holder-set",
	"PUT /api/v2/issues/{key}/steps/{id}/experiment",
	"PUT /api/v2/issues/{key}/steps/{id}/rating",
}

var callerIssuePlanMounts = []string{
	"PUT /api/v1/issues/{key}/plans/{id}",
	"PUT /api/v2/issues/{key}/plans/{id}",
}

type callerMount struct {
	method, pattern string
	route           core.ApiRouteForTest
	socket          bool
	hook            bool
	whole           bool
	at              *mountedCase
}

func (mount callerMount) address() (method, pattern, caseName string) {
	if mount.at == nil {
		return mount.method, mount.pattern, ""
	}
	return mount.at.route.Method, mount.at.route.Pattern, mount.at.name()
}

func callerMountName(method, pattern, caseName string) string {
	return sidebyside.Mount{Method: method, Pattern: pattern, Case: caseName}.Name()
}

func (mount callerMount) Name() string { return callerMountName(mount.address()) }

type callerDocumentService struct{ docs.API }

func (callerDocumentService) ServeHTTP(http.ResponseWriter, *http.Request) {}
func (callerDocumentService) RefuseHiddenDocument(http.ResponseWriter)     {}

var (
	_ documents.DocumentSocketForTest = (*docs.Service)(nil)
	_ documents.DocumentSocketForTest = callerDocumentService{}
)

func callerMounts(t *testing.T) []callerMount {
	t.Helper()
	lifetime, end := context.WithCancel(context.Background())
	defer end()
	mux := &routing.RecordingMux{}
	served := apptest.RegisterModules(mux, lifetime, core.Deps{Docs: callerDocumentService{}})
	deployed := map[string]bool{}
	for _, route := range testserver.ServedRoutes(served) {
		deployed[route.Method+" "+route.Pattern] = true
	}
	listed := map[string]bool{}
	var mounts []callerMount
	for _, route := range apptest.ReadOnlyTable() {
		name := route.Method + " " + route.Pattern
		listed[name] = true
		if testserver.MadeUp(route) {
			continue
		}
		if route.AtSecondAddress() {
			continue
		}
		for _, mount := range callerMountsOf(route) {
			mount.hook = !deployed[name]
			mounts = append(mounts, mount)
		}
	}
	var beside []string
	for _, mounted := range mux.Mounts {
		if listed[mounted.Pattern] {
			continue
		}
		method, path, _ := strings.Cut(mounted.Pattern, " ")
		mounts = append(mounts, callerMount{method: method, pattern: path, socket: true})
		beside = append(beside, mounted.Pattern)
	}
	if len(beside) != 2 {
		t.Fatalf("register mounted %d mounts beside the route table's rows, want the two sockets: %v", len(beside), beside)
	}
	return mounts
}

func (mount callerMount) rule() core.CallerRuleForTest {
	if mount.socket {
		return core.DeclaredSocketForTest(mount.pattern).Caller
	}
	return mount.route.Caller
}

func daemonRule(kind core.CallerKindForTest) bool {
	return kind == core.CallerLegionDaemonForTest || kind == core.CallerRoleHolderDaemonForTest
}

func TestCallerDaemonMountsMatchRouteRules(t *testing.T) {
	t.Parallel()
	var daemon, plans []string
	for _, mount := range callerMounts(t) {
		kind := mount.rule().Kind
		switch {
		case daemonRule(kind):
			daemon = append(daemon, mount.Name())
		case kind == core.CallerIssuePlanForTest:
			plans = append(plans, mount.Name())
		}
	}
	slices.Sort(daemon)
	if listed := slices.Sorted(slices.Values(callerDaemonMounts)); !slices.Equal(listed, daemon) {
		t.Errorf("callerDaemonMounts names %v, and the routes whose rule is a Legion daemon's are %v", listed, daemon)
	}
	slices.Sort(plans)
	if listed := slices.Sorted(slices.Values(callerIssuePlanMounts)); !slices.Equal(listed, plans) {
		t.Errorf("callerIssuePlanMounts names %v, and the routes whose rule is callerIssuePlan are %v", listed, plans)
	}
}

func seedGoingPlan(t *testing.T, database *store.Store, run, issue string) {
	t.Helper()
	tag, err := database.Pool.Exec(context.Background(), `
		with saved as (
			insert into going_plans (run_id, plan, step, state, summary, version, proposal)
			values ($1::uuid, 1, 1, 'waiting', 'A seeded plan', 'seeded', '{}')
			returning run_id, plan
		)
		insert into going_plan_rows (run_id, plan, row, change, needs, state, shown)
		select run_id, plan, 0,
			json_build_object('tool', 'dispatch_issue_update', 'class', 'field',
				'arguments', json_build_object('issue', $2::text, 'title', 'A proposed title')),
			'{}', 'waiting', json_build_object('item', $2::text, 'issue', $2::text)
		from saved`, run, issue)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("seed a plan of the run %s: %v (%v)", run, tag, err)
	}
}
