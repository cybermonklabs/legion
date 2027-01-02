//go:build testhooks

package checks_test

import (
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

func TestOneResultReadsAsItsRowOfTheList(t *testing.T) {
	t.Parallel()
	rig := newResultsListRig(t)
	apitest.UploadDocument(t, rig.rig.Handler, "/api/v1/issues/"+rig.issue, "verification.md", branchNewestChecks)
	for _, trees := range []bool{false, true} {
		for _, parameters := range [][]string{nil, {"include", "standing"}} {
			listed := readResultsList(t, apitest.TreesRequest(t, rig.rig.Handler, resultsListPath(rig.issue, parameters...), trees))
			for _, id := range rig.every() {
				path := "/api/v2/results/" + id
				if parameters != nil {
					path += "?include=standing"
				}
				response := apitest.TreesRequest(t, rig.rig.Handler, path, trees)
				row := apitest.DecodeBody[map[string]any](t, apitest.WantStatus(t, "GET "+path, response, http.StatusOK))
				if want := listed.row(t, id); !reflect.DeepEqual(row, want) {
					t.Errorf("GET %s, trees %t, answers\n\t%v\nwant the row of the list\n\t%v", path, trees, row, want)
				}
			}
			if row := listed.row(t, rig.atHead); (row["observed_tree"] != nil) != trees || (row["check_removed"] == true) != (parameters != nil) {
				t.Errorf("trees %t, %v: the result of the check that was dropped reads %v", trees, parameters, row)
			}
		}
	}
}

func TestOneResultIsNamedByItsIDInEachFormOfAUUIDAndByNoShortOne(t *testing.T) {
	t.Parallel()
	rig := newResultsListRig(t)
	read := func(id string) *httptest.ResponseRecorder {
		return apitest.DispatchRequest(t, rig.rig.Handler, http.MethodGet, "/api/v2/results/"+id, nil, "alice")
	}
	whole := apitest.WantStatus(t, "read a result by its id", read(rig.atHead), http.StatusOK).Body.String()
	for _, id := range []string{strings.ToUpper(rig.atHead), strings.ReplaceAll(rig.atHead, "-", "")} {
		if answer := read(id); answer.Code != http.StatusOK || answer.Body.String() != whole {
			t.Errorf("GET /api/v2/results/%s answers %d %s, want what its id in lower case with dashes answers, %s", id, answer.Code, answer.Body, whole)
		}
	}
	apitest.RequireRefused(t, read(rig.atHead[:8]), http.StatusNotFound, "RESULT_NOT_FOUND")
}

func TestOneResultAnswersAPastTime(t *testing.T) {
	t.Parallel()
	rig := newBranchNewestRigOf(t, resultsListChecks, branchNewestC)
	record := func(check, commit string) string {
		t.Helper()
		return apitest.RecordBranchResultAsPerson(t, rig.rig.Handler, rig.issue, "bob", apitest.ResultBody(check, "pass", commit, nil)).ID
	}
	first := record("k1", branchNewestH)
	cut := testserver.SettledResultsCut(t, rig.rig.Database, rig.rig.Served)
	later := record("k1", branchNewestH)
	retractListed(t, rig.rig.Handler, first)
	read := func(path string) *httptest.ResponseRecorder {
		return apitest.DispatchRequest(t, rig.rig.Handler, http.MethodGet, testserver.WithAsOf(t, path, cut), nil, "alice")
	}

	answer := apitest.WantStatus(t, "read a result at the cut", read("/api/v2/results/"+first), http.StatusOK)
	if row := apitest.DecodeBody[map[string]any](t, answer); row["id"] != first || row["retracted"] != nil {
		t.Errorf("the result reads at the cut %v, want it as it was before it was taken back", row)
	}
	if named := answer.Header().Get(contracts.DispatchAsOfHeader); named != cut.String() {
		t.Errorf("the answer names the time %q, want %s", named, cut)
	}
	apitest.RequireRefused(t, read("/api/v2/results/"+later), http.StatusNotFound, "RESULT_NOT_FOUND")
	apitest.RequireRefused(t, read("/api/v2/results/"+first+"?include=standing"), http.StatusBadRequest, contracts.DispatchAsOfNotServed, "include=standing")
}

func TestAResultThatDoesNotExistIsRefused(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	for _, id := range []string{uuid.NewString(), "no-uuid", "urn:uuid:" + uuid.NewString()} {
		apitest.RequireRefused(t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/results/"+id, nil, "alice"), http.StatusNotFound, "RESULT_NOT_FOUND")
	}
	apitest.RequireRefused(t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/results/"+uuid.NewString()+"?issue=TEST-1", nil, "alice"), http.StatusBadRequest, "QUERY_KEY_UNKNOWN")
}
