//go:build testhooks

package legion_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func TestJointDeliveryPassRequiresBothCaseReceipts(t *testing.T) {
	for _, trial := range []struct {
		name, version string
		missing       int
	}{
		{"v1_missing_a", "v1", 0}, {"v1_missing_b", "v1", 1},
		{"v2_missing_a", "v2", 0}, {"v2_missing_b", "v2", 1},
	} {
		t.Run(trial.name, func(t *testing.T) {
			t.Parallel()
			const words = ":::check{#k1 when=\"after_merge\"}\nAt one build test the protected A and B deliveries.\n:::\n"
			rig := newProductionCoverageRig(t, words, false, 0)
			a, b := rig.deliveries[0], rig.deliveries[1]
			approved := rig.approvedCheck("k1")
			subjects := []map[string]any{jointDeliverySubject(a), jointDeliverySubject(b)}
			build := b.build
			tested := 1 - trial.missing
			partialReceipt := jointDeliveryCase(t, rig, rig.deliveries[tested], build)
			rig.requirePending(t, a.pending("k1"), b.pending("k1"))
			partial := sendDeliveryPass(t, rig, trial.version, approved, build, subjects, []map[string]any{partialReceipt})
			apitest.RequireRefused(t, partial, http.StatusBadRequest, "RESULT_INPUT")
			rig.requirePending(t, a.pending("k1"), b.pending("k1"))
			if got := apitest.CheckOf(t, apitest.ReadResults(t, rig.Handler, rig.Issue.Key), "k1"); len(got.Results) != 0 {
				t.Fatalf("refused joint result left a row: %+v", got.Results)
			}
			var unproved []map[string]any
			for _, d := range rig.deliveries {
				unproved = append(unproved, map[string]any{"delivery": jointDeliverySubject(d), "case": "example.com/delivery:TestProtected/" + d.name, "commit": rig.unrelated, "verdict": "pass"})
			}
			wrongBuild := sendDeliveryPass(t, rig, trial.version, approved, rig.unrelated, subjects, unproved)
			apitest.RequireRefused(t, wrongBuild, http.StatusBadRequest, "RESULT_INPUT")
			rig.requirePending(t, a.pending("k1"), b.pending("k1"))
			unqualified := sendDeliveryPass(t, rig, trial.version, "k1", build, nil, nil)
			apitest.RequireRefused(t, unqualified, http.StatusBadRequest, "RESULT_INPUT")
			rig.requirePending(t, a.pending("k1"), b.pending("k1"))
			receipts := make([]map[string]any, len(subjects))
			receipts[tested] = partialReceipt
			receipts[trial.missing] = jointDeliveryCase(t, rig, rig.deliveries[trial.missing], build)
			unpinned := sendDeliveryPass(t, rig, trial.version, "k1", build, subjects, receipts)
			apitest.RequireRefused(t, unpinned, http.StatusBadRequest, "RESULT_INPUT")
			forged := []map[string]any{receipts[0], {
				"delivery": jointDeliverySubject(b), "case": "example.com/delivery:TestUnrelated", "commit": build, "verdict": "pass",
			}}
			apitest.RequireRefused(t, sendDeliveryPass(t, rig, trial.version, approved, build, subjects, forged), http.StatusBadRequest, "RESULT_INPUT")
			complete := sendDeliveryPass(t, rig, trial.version, approved, build, subjects, receipts)
			result := apitest.DecodeBody[apitest.RecordedResult](t, apitest.WantStatus(t, "record the complete joint pass", complete, http.StatusCreated)).Result
			if result.ID == "" || result.Session != rig.architect.Token || result.CommitSHA != build || result.CheckVersion != 1 {
				t.Fatalf("joint result did not identify the approved check, actor and tested build: %+v", result)
			}
			stored := apitest.CheckOf(t, apitest.ReadResults(t, rig.Handler, rig.Issue.Key), "k1").Results
			if len(stored) != 1 || stored[0].ID != result.ID || len(stored[0].CaseReceipts) != 2 ||
				stored[0].CaseReceipts[0].Delivery.MergeCommit != a.merge || stored[0].CaseReceipts[1].Delivery.MergeCommit != b.merge {
				t.Fatalf("the one recorded joint result did not retain both subject receipts: %+v", stored)
			}
			rig.requireClose(t)
		})
	}
}

func TestSingleDeliveryPassAtSecondMergeLeavesFirstPending(t *testing.T) {
	rig := newProductionCoverageRig(t, ownCheckAfterMerge, false, 0)
	a, b := rig.deliveries[0], rig.deliveries[1]
	rig.recordPass(t, "k1", b.repo, b.merge)
	rig.requirePending(t, a.pending("k1"))
	rig.recordPass(t, "k1", a.repo, a.merge)
	rig.requireClose(t)
}

func TestScopedPassAtSecondMergeLeavesFirstPendingOnBothCloseRoutes(t *testing.T) {
	for _, route := range []string{"verified", "dashboard"} {
		t.Run(route, func(t *testing.T) {
			rig := newProductionCoverageRig(t, ownCheckAfterMerge, false, 0)
			a, b := rig.deliveries[0], rig.deliveries[1]
			subjects := []map[string]any{jointDeliverySubject(b)}
			receipts := []map[string]any{jointDeliveryCase(t, rig, b, b.merge)}
			written := sendDeliveryPass(t, rig, "v2", rig.approvedCheck("k1"), b.merge, subjects, receipts)
			apitest.WantStatus(t, "record the scoped pass for B", written, http.StatusCreated)
			stored := apitest.CheckOf(t, apitest.ReadResults(t, rig.Handler, rig.Issue.Key), "k1").Results
			if len(stored) != 1 || len(stored[0].CaseReceipts) != 1 || stored[0].CaseReceipts[0].Delivery.MergeCommit != b.merge {
				t.Fatalf("the stored pass must cover only B at its exact merge: %+v", stored)
			}
			if route == "verified" {
				rig.requirePending(t, a.pending("k1"))
				return
			}
			response := apitest.DispatchRequest(t, rig.Handler, http.MethodPut, apitest.IssueStatePath(rig.Issue.Key), map[string]any{"state": "done"}, "alice")
			if response.Code != http.StatusConflict || !strings.Contains(response.Body.String(), "k1") {
				t.Fatalf("dashboard Close must refuse while delivery A lacks its k1 pass: HTTP %d %s", response.Code, response.Body)
			}
			if closed := rig.close.Events(t, "issue.closed"); closed != 0 {
				t.Fatalf("dashboard Close recorded %d closes while delivery A lacked its pass", closed)
			}
		})
	}
}

func (r productionCoverageRig) recordJointPass(t *testing.T, check, build string) {
	t.Helper()
	a, b := r.deliveries[0], r.deliveries[1]
	subjects := []map[string]any{jointDeliverySubject(a), jointDeliverySubject(b)}
	receipts := []map[string]any{jointDeliveryCase(t, r, a, build), jointDeliveryCase(t, r, b, build)}
	apitest.WantStatus(t, "record the jointly tested deliveries",
		sendDeliveryPass(t, r, "v2", r.approvedCheck(check), build, subjects, receipts), http.StatusCreated)
}

func (r productionCoverageRig) approvedCheck(check string) string {
	return "dispatch://" + r.Issue.Key + "/artifact/verification-md#b-" + check + "@v1"
}

func jointDeliverySubject(d productionCoverageDelivery) map[string]any {
	return map[string]any{"repository": d.repo, "pull_request": d.pull, "merge_commit": d.merge}
}

func jointDeliveryCase(t *testing.T, rig productionCoverageRig, d productionCoverageDelivery, build string) map[string]any {
	t.Helper()
	if got := rig.origin.Git(t, rig.work, "show", build+":"+d.name+".txt"); got != d.name {
		t.Fatalf("case %s did not find its delivery in build %s: %q", d.name, build, got)
	}
	return map[string]any{"delivery": jointDeliverySubject(d), "case": "example.com/delivery:TestProtected/" + d.name, "commit": build, "verdict": "pass"}
}

func sendDeliveryPass(t *testing.T, rig productionCoverageRig, version, check, build string, subjects, receipts []map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	body := apitest.ResultBody(check, "pass", build, map[string]any{"negative_control": "Remove the delivery marker and its case fails."})
	delete(body, "role")
	if len(subjects) != 0 {
		body["deliveries"], body["case_receipts"] = subjects, receipts
	}
	route := *core.NewApiRouteForTest(core.ApiRouteFieldsForTest{RouteRow: core.RouteRowForTest{
		Method: http.MethodPost, Pattern: "/api/" + version + "/issues/{key}/results",
	}})
	return rig.Send(t, route, testserver.TourRequest{As: rig.architect, Path: map[string]string{"key": rig.Issue.Key}, Body: body}, uuid.NewString())
}
