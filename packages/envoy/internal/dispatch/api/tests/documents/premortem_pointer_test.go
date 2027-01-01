//go:build testhooks

package documents_test

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
)

func TestAConvertedRisksCheckOfAnotherIssueIsRetargetedAndRetractedThroughThePointerRoute(t *testing.T) {
	t.Parallel()
	converted := func(t *testing.T) (testserver.PremortemRig, string, string) {
		t.Helper()
		rig := testserver.NewPremortemRig(t)
		report, err := rig.Convert(rig.PremortemMap(), false)
		if err != nil {
			t.Fatalf("convert the pre-mortem: %v", err)
		}
		if len(report.Risks) != 11 || report.Risks[8].Address == nil {
			t.Fatalf("the conversion answers %+v, want eleven risks written", report)
		}
		address := *report.Risks[8].Address
		id := strings.TrimPrefix(address, "dispatch://"+graphstore.KindRisk+"/")
		if got, want := rig.Current(graphstore.KindRisk, id, graphstore.TuplePreventedBy), []string{"block/" + rig.OtherIssueCheckNode}; !slices.Equal(got, want) {
			t.Fatalf("risk 8 is prevented by %v after the conversion, want %v", got, want)
		}
		return rig, address, id
	}

	t.Run("a retarget from the other issue's check", func(t *testing.T) {
		rig, address, id := converted(t)
		response := rig.Post(apitest.NodePath(address, "pointers"), map[string]any{
			"kind": graphstore.TuplePreventedBy, "action": "retarget", "from": rig.OtherIssueCheck, "to": rig.Check,
		}, "alice")
		t.Logf("retarget %s from %s to %s: status=%d body=%s", address, rig.OtherIssueCheck, rig.Check, response.Code, response.Body.String())
		if response.Code != http.StatusOK {
			t.Errorf("the retarget of risk 8's prevented_by from the check %s, which the conversion wrote, answers %d %s, want 200",
				rig.OtherIssueCheck, response.Code, response.Body.String())
		}
		if got, want := rig.Current(graphstore.KindRisk, id, graphstore.TuplePreventedBy), []string{"block/" + rig.CheckNode}; !slices.Equal(got, want) {
			t.Errorf("after the retarget risk 8 is prevented by %v, want %v", got, want)
		}
	})

	t.Run("a retract of the other issue's check", func(t *testing.T) {
		rig, address, id := converted(t)
		response := rig.Post(apitest.NodePath(address, "pointers"), map[string]any{
			"kind": graphstore.TuplePreventedBy, "action": "retract", "to": rig.OtherIssueCheck,
		}, "alice")
		t.Logf("retract %s to %s: status=%d body=%s", address, rig.OtherIssueCheck, response.Code, response.Body.String())
		if response.Code != http.StatusOK {
			t.Errorf("the retract of risk 8's prevented_by to the check %s, which the conversion wrote, answers %d %s, want 200",
				rig.OtherIssueCheck, response.Code, response.Body.String())
		}
		if got := rig.Current(graphstore.KindRisk, id, graphstore.TuplePreventedBy); len(got) != 0 {
			t.Errorf("after the retract risk 8 is prevented by %v, want nothing", got)
		}
	})
}
