//go:build testhooks

package callerfixture

import (
	"context"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"net/http"
	"strings"
	"testing"
)

var CallerDaemonMounts = []string{
	"PUT /api/v1/issues/{key}/attestations/{generation}/{task}/{attester}/{place}",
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

var CallerIssuePlanMounts = []string{
	"PUT /api/v1/issues/{key}/plans/{id}",
	"PUT /api/v2/issues/{key}/plans/{id}",
}

type CallerMount struct {
	Method, Pattern string
	Route           core.ApiRouteForTest
	Socket          bool
	Hook            bool
	Whole           bool
}

func (mount CallerMount) Name() string { return mount.Method + " " + mount.Pattern }

type CallerDocumentService struct{ docs.API }

func (CallerDocumentService) ServeHTTP(http.ResponseWriter, *http.Request) {}

func (CallerDocumentService) RefuseHiddenDocument(http.ResponseWriter) {}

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
		mount := CallerMount{Method: route.Method, Pattern: route.Pattern, Route: route}
		mount.Hook = !deployed[mount.Name()]
		listed[mount.Name()] = true
		if entries := len(route.Entries); entries > 1 {
			t.Errorf("%s has %d cases and dry runs, and the table of the callers has one row for a route and a caller: it would hold the rule of one alone", mount.Name(), entries)
		}
		if !route.AtSecondAddress() {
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
