//go:build testhooks

package issues_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
)

// TestMainAnswersALensOnARequirementOrACheckAsAnAddressOfNoNode is a probe of main: it answers a lens
// on a requirement, on a check and on the address of a requirement nobody holds as it answers a lens
// on a comment nobody holds.
func TestMainAnswersALensOnARequirementOrACheckAsAnAddressOfNoNode(t *testing.T) {
	t.Parallel()
	rig := testserver.NewReasoningRig(t)
	c := cvSeed{t: t, handler: rig.Handler, database: rig.Database, project: "RSN", issue: rig.Issue}
	comment := c.comment(cvPerson, "One region holds the store.", cvAt(1), "")
	requirement := c.node(cvNode{kind: graphstore.KindRequirement, parentKind: graphstore.KindComment, parentID: comment, at: cvAt(2), text: "Every write is idempotent.", rank: "a0"})
	check := c.node(cvNode{kind: graphstore.KindCheck, parentKind: graphstore.KindRequirement, parentID: requirement, at: cvAt(3), text: "Replay a write twice.", rank: "a0",
		serves: []string{requirement}})
	invoke := func(on string) *httptest.ResponseRecorder {
		t.Helper()
		return rig.PostLens(map[string]any{"on": on, "kind": "botec", "findings": []string{"A replay doubles a write."}}, "alice")
	}
	nobodys := "dispatch://" + rig.Issue + "/comment/00000000-0000-4000-8000-000000000000"
	unheld := invoke(nobodys)
	t.Logf("main answers a lens on %s with %d %s", nobodys, unheld.Code, strings.TrimSpace(unheld.Body.String()))
	apitest.RequireRefused(t, unheld, http.StatusNotFound, "NOT_FOUND", nobodys)
	want := strings.ReplaceAll(unheld.Body.String(), nobodys, "<on>")
	for name, on := range map[string]string{
		"a requirement":              "dispatch://requirement/" + requirement,
		"a check":                    "dispatch://check/" + check,
		"a requirement nobody holds": "dispatch://requirement/00000000-0000-4000-8000-000000000000",
	} {
		response := invoke(on)
		t.Logf("main answers a lens on %s with %d %s", on, response.Code, strings.TrimSpace(response.Body.String()))
		apitest.RequireRefused(t, response, http.StatusNotFound, "NOT_FOUND", on)
		if got := strings.ReplaceAll(response.Body.String(), on, "<on>"); got != want {
			t.Errorf("a lens on %s is answered %s, want the answer of a comment nobody holds, %s", name, got, want)
		}
	}
}
