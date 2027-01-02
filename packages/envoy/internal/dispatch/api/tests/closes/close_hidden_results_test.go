//go:build testhooks

package closes_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type hiddenResultsClose struct {
	*testserver.PrivateProjectRig
	owner, hidden, head string
	requests            *store.Store
}

func newHiddenResultsClose(t *testing.T) *hiddenResultsClose {
	t.Helper()
	rig := testserver.NewPrivateProjectRig(t, testserver.ResultsGitHubOptions(t, map[string]bool{apitest.CloseCheckRepo: true}, nil, "main",
		func(string, string) (int, string) { return http.StatusOK, "diverged" }))
	testserver.SetDefaultRepository(t, rig.Handler, apitest.BrokerTestProject, apitest.CloseCheckRepo)
	testserver.SeedMember(t, rig.Database, rig.Deps, apitest.UnlistedPerson, "full", "")
	c := &hiddenResultsClose{PrivateProjectRig: rig, owner: rig.Issue(t, apitest.BrokerTestProject, "Closed by its checks", nil)}
	apitest.CloseCheckDocument(t, rig.Handler, c.owner, apitest.CiCheckBlock("k1", apitest.CiCheckOrdinary))
	testserver.AwaitSettledDocuments(t, rig.Database)
	c.hidden = rig.Issue(t, apitest.PrivateTestProject, "Records results of it", map[string]any{"parent": c.owner})
	c.head = apitest.CloseCheckStoredMerge(t, rig.Database, c.owner)
	c.record(t, c.owner, "pass")
	rig.MakePrivate(t)
	storetest.OpenTaskTables(t, rig.Database)
	c.requests = storetest.Request(t, rig.Database)
	return c
}

func (c *hiddenResultsClose) record(t *testing.T, issue, verdict string) string {
	t.Helper()
	fields := map[string]any{}
	if verdict == "fail" {
		fields["failed"] = 1
	}
	answer := c.AsPerson(t, http.MethodPost, "/api/v1/issues/"+issue+"/results",
		apitest.ResultBody("dispatch://"+c.owner+"/artifact/verification-md#b-k1", verdict, c.head, fields))
	apitest.RequireTaken(t, "record a "+verdict+" on "+issue, answer, http.StatusCreated)
	return apitest.DecodeBody[apitest.RecordedResult](t, answer).Result.ID
}

func (c *hiddenResultsClose) retract(t *testing.T, result string) {
	t.Helper()
	apitest.RequireTaken(t, "retract "+result, c.AsPerson(t, http.MethodPost, "/api/v1/results/"+result+"/retract",
		map[string]any{"reason": "It ran on the wrong host."}), http.StatusCreated)
}

func (c *hiddenResultsClose) closesAs(t *testing.T, person string, sees ...string) (*issuekit.Server, context.Context) {
	t.Helper()
	deps := *api.ServerDepsForTest(c.Served)
	deps.Store = c.requests
	ctx := store.WithViewer(t.Context(), store.Viewer{Person: person, Sees: sees, Open: true})
	return issuekit.Of(testserver.DirectServer(deps).Server), core.WithHeldViewer(ctx, model.Viewer{Person: person, Sees: sees, Open: true})
}

func TestAHiddenFailHoldsACloseOnARequestPool(t *testing.T) {
	t.Parallel()
	c := newHiddenResultsClose(t)
	failed := c.record(t, c.hidden, "fail")
	refusal := func(person string, sees ...string) string {
		t.Helper()
		closes, ctx := c.closesAs(t, person, sees...)
		read, err := closes.ReadCloseChecks(ctx, c.owner, nil, false)
		if err != nil || read == nil || read.Refusal == nil {
			t.Fatalf("read the checks of %s as %s: %+v (%v), want a refusal of its close", c.owner, person, read, err)
		}
		return read.Refusal.Error()
	}
	member := refusal(apitest.BrokerTestPerson, apitest.BrokerTestProject, apitest.PrivateTestProject)
	if !strings.Contains(member, "k1 (unknown, pass_and_fail)") {
		t.Fatalf("the close is refused to a member with %q, want it held by a pass and a fail of k1", member)
	}
	outsider := refusal(apitest.UnlistedPerson, apitest.BrokerTestProject)
	if outsider != member {
		t.Errorf("the close is refused to an outsider with %q, want the member's %q", outsider, member)
	}
	for _, name := range []string{c.hidden, failed} {
		if strings.Contains(outsider, name) {
			t.Errorf("the refusal tells an outsider of %s: %s", name, outsider)
		}
	}
}

func TestACloseOnARequestPoolNoticesAHiddenResult(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(t *testing.T, c *hiddenResultsClose, known []string){
		"a hidden result is recorded":  func(t *testing.T, c *hiddenResultsClose, _ []string) { c.record(t, c.hidden, "fail") },
		"a hidden result is retracted": func(t *testing.T, c *hiddenResultsClose, known []string) { c.retract(t, known[0]) },
		"a hidden result is explained": func(t *testing.T, c *hiddenResultsClose, known []string) {
			apitest.SeedSupersession(t, c.Database, known[1], known[0])
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := newHiddenResultsClose(t)
			known := []string{c.record(t, c.hidden, "pass"), c.record(t, c.hidden, "pass")}
			closes, ctx := c.closesAs(t, apitest.UnlistedPerson, apitest.BrokerTestProject)
			confirm := func(read *core.CloseCheckRead) error {
				return pgx.BeginFunc(ctx, c.requests.Pool, func(tx pgx.Tx) error {
					_, err := closes.ConfirmCloseCheckRead(ctx, tx, c.owner, read)
					return err
				})
			}
			read, err := closes.ReadCloseChecks(ctx, c.owner, nil, false)
			if err != nil {
				t.Fatalf("read the checks of %s as the outsider: %v", c.owner, err)
			}
			if err := confirm(read); err != nil {
				t.Fatalf("confirm the read while nothing changed: %v", err)
			}
			change(t, c, known)
			if err := confirm(read); !errors.Is(err, core.ErrStaleCloseChecks) {
				t.Errorf("confirm the read once %s: %v, want %v", name, err, core.ErrStaleCloseChecks)
			}
		})
	}
}

func TestAHiddenFailAfterTheMergeHoldsAVerifiedClose(t *testing.T) {
	t.Parallel()
	const project, private = "VCLHR", "VCLHP"
	rig, github := testserver.NewAfterMergeCloseRig(t, project)
	github.Carry("main", apitest.MergeCommit)
	apitest.PublishGatedSteps(t, rig.Handler, rig.Project, []string{model.GatedStepCriteria})
	apitest.WantStatus(t, "create the child's project", apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/projects",
		map[string]string{"key": private, "name": "Private"}, "alice"), http.StatusCreated)
	child := apitest.DecodeBody[model.Issue](t, apitest.WantStatus(t, "create the child that records on the root's check",
		apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues",
			map[string]any{"project": private, "title": "Records on the root's check", "parent": rig.Issue}, "alice"), http.StatusCreated)).Key
	rig.PatchDone(t, child)
	rig.ApproveVerification(t, ":::check{#d1 when=\"after_merge\"}\nThe trunk carries the work.\n:::\n")
	work := apitest.CloseTask("work", map[string]any{"merges": true})
	apitest.WantStatus(t, "select the work", rig.PutPlan(t, uuid.NewString(), map[string]any{"tasks": []any{work}}), http.StatusOK)
	rig.SeedAttempt(t, "work", uuid.NewString(), uuid.NewString(), fmt.Sprintf(`{"repository":%q,"number":70}`, apitest.CloseRepo))
	rig.ProtectedMerge(t, 70)
	const check = "dispatch://" + project + "-1/artifact/verification-md#b-d1"
	record := func(issue, verdict string, fields map[string]any) string {
		t.Helper()
		return apitest.RecordBranchResultAsPerson(t, rig.Handler, issue, "bob", apitest.ResultBody(check, verdict, apitest.MergeCommit, fields)).ID
	}
	failed := record(child, "fail", map[string]any{"failed": 1, "run_branch": "main"})
	apitest.SeedExec(t, rig.Database, "make the child's project private", `update projects set visibility = 'private' where key = $1`, private)

	read := func(caller testserver.TourCaller, query string) (issues.IssueCloseStateForTest, string) {
		t.Helper()
		route := *core.NewApiRouteForTest(core.ApiRouteFieldsForTest{RouteRow: core.RouteRowForTest{Method: http.MethodGet, Pattern: "/api/v2/issues/" + rig.Issue + "/close"}})
		request := rig.Request(t, route, testserver.TourRequest{As: caller}, "")
		request.URL.RawQuery = query
		answer := apitest.WantStatus(t, "read the close state", rig.Serve(request), http.StatusOK)
		return apitest.DecodeBody[issues.IssueCloseStateForTest](t, answer), answer.Body.String()
	}
	blocks := func(state issues.IssueCloseStateForTest, rule string) *issuekit.IssueCloseBlockerForTest {
		for index := range state.Blockers {
			if state.Blockers[index].Rule == rule {
				return &state.Blockers[index]
			}
		}
		return nil
	}
	storetest.OpenTaskTables(t, rig.Database)
	system, requests := rig.Handler, testserver.RoutesOnRequests(t, rig.Database, rig.Served, "GET /api/v2/issues/{key}/close", "PUT /api/v2/issues/{key}/plans/{id}")
	for _, pool := range []struct {
		name    string
		handler http.Handler
	}{{"the system pool", system}, {"a request pool", requests}} {
		rig.Handler = pool.handler
		for _, reader := range []struct {
			name, result string
			defects      []string
			caller       testserver.TourCaller
		}{
			{"a member of the child's project", failed, []string{failed}, testserver.TourPerson("alice")},
			{"a daemon outside it", "", []string{}, rig.Daemon},
		} {
			state, body := read(reader.caller, "verification=all")
			at := issuekit.IssueCloseCheckDelivery{Check: "d1", Repository: apitest.CloseRepo, PullRequest: 70, MergeCommit: apitest.MergeCommit, ResultID: reader.result}
			if block := blocks(state, apicode.CloseCheckFailed.Name()); block == nil || !slices.Equal(block.Keys, []string{"d1"}) || !slices.Equal(block.Checks, []issuekit.IssueCloseCheckDelivery{at}) {
				t.Errorf("on %s %s reads the blockers %+v, want d1 failed at %+v", pool.name, reader.name, state.Blockers, at)
			}
			if block := blocks(state, apicode.CloseDefectOpen.Name()); block == nil || !slices.Equal(block.Keys, reader.defects) {
				t.Errorf("on %s %s reads the blockers %+v, want the open defects %v", pool.name, reader.name, state.Blockers, reader.defects)
			}
			if outstanding := []issuekit.IssueOutstandingCheck{{Check: "d1", ResultID: reader.result}}; state.Verification == nil || len(state.Verification.Deliveries) != 1 ||
				!state.Verification.Deliveries[0].HasResult || !slices.Equal(state.Verification.Deliveries[0].Checks, outstanding) {
				t.Errorf("on %s %s reads the deliveries %s, want one tested with %+v outstanding", pool.name, reader.name, body, outstanding)
			}
			_, named := read(reader.caller, "verification="+failed)
			_, missing := read(reader.caller, "verification="+uuid.NewString())
			if sees := reader.result != ""; (named != missing) != sees || strings.Contains(body+named, failed) != sees || strings.Contains(body+named, child) {
				t.Errorf("on %s %s selects the deliveries of %s: %s, and of a result that nobody has: %s, want a difference and the id: %t", pool.name, reader.name, failed, named, missing, sees)
			}
		}
	}

	rig.Handler = system
	passed := record(rig.Issue, "pass", map[string]any{"run_branch": "main"})
	apitest.SeedSupersession(t, rig.Database, passed, failed)
	rig.Handler = requests
	state, body := read(rig.Daemon, "")
	if len(state.Blockers) != 1 || state.Blockers[0].Rule != apicode.CloseDefectOpen.Name() || len(state.Blockers[0].Keys) != 0 {
		t.Errorf("once d1 passes, the close state outside the child's project is %s, want it held by a defect that it does not name", body)
	}
	apitest.WantStatus(t, "select work for a defect that the plan's writer does not see", rig.PutPlan(t, uuid.NewString(), map[string]any{
		"tasks": []any{work, apitest.CloseTask("fix", map[string]any{"fixes_defect": failed, "merges": true})},
	}), http.StatusOK)
}
