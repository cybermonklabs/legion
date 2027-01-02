//go:build testhooks

package callerfixture

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var CallerDaemonMounts = []string{
	"PUT /api/v1/issues/{key}/steps/{id}/experiment",
	"PUT /api/v1/issues/{key}/steps/{id}/rating",
}

var CallerIssuePlanMounts = []string{
	"PUT /api/v1/issues/{key}/plans/{id}",
}

type CallerMount struct {
	Method, Pattern string
	Route           core.ApiRouteForTest
	Socket          bool
	Hook            bool
	Whole           bool
	At              *MountedCase
}

func (mount CallerMount) Name() string { return CallerMountName(mount.Address()) }

type CallerDocumentService struct{ docs.API }

func (CallerDocumentService) ServeHTTP(http.ResponseWriter, *http.Request) {}

func (CallerDocumentService) RefuseHiddenDocument(http.ResponseWriter) {}

var comparedSecondAddresses = map[string]bool{
	"PUT /api/internal/projects/{key}/controller":   true,
	"PUT /api/internal/projects/{key}/fence":        true,
	"POST /api/internal/projects/{key}/outages":     true,
	"GET /api/internal/repositories/{owner}/{repo}": true,
}

func CallerMounts(t *testing.T) []CallerMount {
	t.Helper()
	lifetime, end := context.WithCancel(context.Background())
	defer end()
	mux := &routing.RecordingMux{}
	served := apptest.RegisterModules(mux, lifetime, core.Deps{Docs: CallerDocumentService{}})
	deployed := map[string]bool{}
	for _, route := range testserver.ServedRoutes(served) {
		deployed[route.Method+" "+route.Pattern] = true
	}
	listed := map[string]bool{}
	var mounts []CallerMount
	for _, route := range apptest.ReadOnlyTable() {
		name := route.Method + " " + route.Pattern
		listed[name] = true
		if testserver.MadeUp(route) {
			continue
		}
		if route.AtSecondAddress() && !comparedSecondAddresses[name] {
			continue
		}
		for _, mount := range CallerMountsOf(route) {
			mount.Hook = !deployed[name]
			mounts = append(mounts, mount)
		}
	}
	var beside []string
	for _, mounted := range mux.Mounts {
		if listed[mounted.Pattern] {
			continue
		}
		method, path, _ := strings.Cut(mounted.Pattern, " ")
		mounts = append(mounts, CallerMount{Method: method, Pattern: path, Socket: true})
		beside = append(beside, mounted.Pattern)
	}
	if len(beside) != 2 {
		t.Fatalf("register mounted %d mounts beside the route table's rows, want the two sockets: %v", len(beside), beside)
	}
	return mounts
}

func SeedGoingPlan(t *testing.T, database *store.Store, run, issue string) {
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
