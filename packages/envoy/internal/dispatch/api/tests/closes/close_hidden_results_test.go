//go:build testhooks

package closes_test

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const closeOutsider = "bob"

// hiddenResultsClose is a merged issue whose check k1 passed, and its child in a project that the outsider may not see,
// which records results of the same check.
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
	testserver.SeedMember(t, rig.Database, rig.Deps, closeOutsider, "full", "")
	c := &hiddenResultsClose{PrivateProjectRig: rig, owner: rig.Issue(t, apitest.BrokerTestProject, "Closed by its checks", nil)}
	apitest.CloseCheckDocument(t, rig.Handler, c.owner, apitest.CiCheckBlock("k1", apitest.CiCheckOrdinary))
	testserver.AwaitSettledDocuments(t, rig.Database)
	c.hidden = rig.Issue(t, apitest.PrivateTestProject, "Records results of it", map[string]any{"parent": c.owner})
	c.head = apitest.CloseCheckStoredMerge(t, rig.Database, c.owner)
	c.record(t, c.owner, "pass")
	rig.MakePrivate(t)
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

func TestAHiddenFailHoldsACloseOnARequestPool(t *testing.T) {
	t.Parallel()
	c := newHiddenResultsClose(t)
	failed := c.record(t, c.hidden, "fail")
	apitest.RequireTaken(t, "finish the hidden child", c.AsPerson(t, http.MethodPatch, "/api/v1/issues/"+c.hidden, map[string]any{"status": "done"}), http.StatusOK)
	routes := []struct {
		name, path string
		body       map[string]any
	}{
		{"PATCH /api/v1/issues/{key}", "/api/v1/issues/%s", map[string]any{"status": "done"}},
		{"PATCH /api/v2/issues/{key}", "/api/v2/issues/%s", map[string]any{"status": "done"}},
		{"POST /api/v1/issues/{key}/status-change", "/api/v1/issues/%s/status-change", map[string]any{"status": "done"}},
		{"PUT /api/v2/issues/{key}/state", "/api/v2/issues/%s/state", map[string]any{"state": "done"}},
	}
	for _, route := range routes {
		handler := testserver.RoutesOnRequests(t, c.Database, c.Served, route.name)
		send := func(login string) *httptest.ResponseRecorder {
			method, _, _ := strings.Cut(route.name, " ")
			return apitest.DispatchRequest(t, handler, method, fmt.Sprintf(route.path, c.owner), route.body, login)
		}
		member, outsider := send(apitest.BrokerTestPerson), send(closeOutsider)
		apitest.RequireRefused(t, member, http.StatusConflict, apitest.CloseCheckNotPassing, "k1 (unknown, pass_and_fail)")
		if outsider.Code != member.Code || outsider.Body.String() != member.Body.String() {
			t.Errorf("%s by an outsider: %d %s, want the member's answer %d %s", route.name, outsider.Code, outsider.Body, member.Code, member.Body)
		}
		for _, name := range []string{c.hidden, failed} {
			if strings.Contains(outsider.Body.String(), name) {
				t.Errorf("%s tells an outsider of %s: %s", route.name, name, outsider.Body)
			}
		}
		apitest.CloseCheckStatus(t, c.Database, c.owner, "triage", false)
	}
}

func TestACloseOnARequestPoolNoticesAHiddenResult(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(t *testing.T, c *hiddenResultsClose, known []string){
		"a hidden result is recorded":  func(t *testing.T, c *hiddenResultsClose, _ []string) { c.record(t, c.hidden, "fail") },
		"a hidden result is retracted": func(t *testing.T, c *hiddenResultsClose, known []string) { c.retract(t, known[0]) },
		"a hidden result is explained": func(t *testing.T, c *hiddenResultsClose, known []string) {
			apitest.SeedExec(t, c.Database, "explain the later hidden result", `
				insert into check_result_supersessions (later_result_id, earlier_result_id, reason, earlier_context, later_context, recorded_by)
				values ($1, $2, 'The gateway was repaired.', '{"branch":"main","environment":"old"}', '{"branch":"main","environment":"new"}', '{"kind":"user","id":"alice"}')`,
				known[1], known[0])
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := newHiddenResultsClose(t)
			known := []string{c.record(t, c.hidden, "pass"), c.record(t, c.hidden, "pass")}
			deps := *api.ServerDepsForTest(c.Served)
			deps.Store = c.requests
			closes := issuekit.Of(testserver.DirectServer(deps).Server)
			sees := []string{apitest.BrokerTestProject}
			ctx := core.WithHeldViewer(store.WithViewer(t.Context(), store.Viewer{Person: closeOutsider, Sees: sees, Open: true}),
				model.Viewer{Person: closeOutsider, Sees: sees, Open: true})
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
