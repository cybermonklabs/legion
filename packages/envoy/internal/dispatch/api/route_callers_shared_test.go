package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var callerDaemonMounts = []string{
	"PUT /api/v1/issues/{key}/attestations/{generation}/{task}/{attester}/{place}",
	"PUT /api/v1/issues/{key}/pull-request-attestations/{generation}/{task}/{attester}/{place}/{owner}/{repo}/{number}",
	"PUT /api/v1/issues/{key}/role-holders",
	"PUT /api/v1/issues/{key}/steps/{id}/experiment",
	"PUT /api/v1/issues/{key}/steps/{id}/rating",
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
	route           apiRoute
	socket          bool
	hook            bool
}

func (mount callerMount) name() string { return mount.method + " " + mount.pattern }

type callerDocumentService struct{ docs.API }

func (callerDocumentService) ServeHTTP(http.ResponseWriter, *http.Request) {}
func (callerDocumentService) RefuseHiddenDocument(http.ResponseWriter)     {}

var (
	_ documentSocket = (*docs.Service)(nil)
	_ documentSocket = callerDocumentService{}
)

func callerMounts(t *testing.T) []callerMount {
	t.Helper()
	lifetime, end := context.WithCancel(context.Background())
	defer end()
	mux := &routing.RecordingMux{}
	served, _ := mountComposed(t, mux, lifetime, Deps{Docs: callerDocumentService{}})
	deployed := map[string]bool{}
	for _, route := range composedOf(served) {
		deployed[route.Method+" "+route.Pattern] = true
	}
	table := readOnlyTable()
	listed := map[string]bool{}
	var mounts []callerMount
	for _, route := range table {
		mount := callerMount{method: route.Method, pattern: route.Pattern, route: route}
		mount.hook = !deployed[mount.name()]
		listed[mount.name()] = true
		mounts = append(mounts, mount)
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

func (mount callerMount) rule() callerRule {
	if mount.socket {
		return declaredSocket(mount.pattern).Caller
	}
	return mount.route.Caller
}

func daemonRule(kind callerKind) bool {
	return kind == callerLegionDaemon || kind == callerRoleHolderDaemon
}

func TestCallerDaemonMountsMatchRouteRules(t *testing.T) {
	t.Parallel()
	var daemon, plans []string
	for _, mount := range callerMounts(t) {
		kind := mount.rule().Kind
		switch {
		case daemonRule(kind):
			daemon = append(daemon, mount.name())
		case kind == callerIssuePlan:
			plans = append(plans, mount.name())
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

func stoppedGoingRun(t *testing.T, handler http.Handler, token string) string {
	t.Helper()
	send := func(method, target string, body any, want int) *httptest.ResponseRecorder {
		t.Helper()
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, brokerRequest(t, method, target, body, "Bearer "+token, ""))
		if response.Code != want {
			t.Fatalf("seed %s %s with the personal token: status=%d body=%s, want %d", method, target, response.Code, cutBody(response.Body.String()), want)
		}
		return response
	}
	run := idOf(t, "command-bar run", send(http.MethodPost, "/api/v2/going-runs", map[string]any{"words": "What does the drive read?"}, http.StatusCreated))
	send(http.MethodPut, "/api/v2/going-runs/"+run+"/state", map[string]any{"state": "stopped"}, http.StatusOK)
	return run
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
