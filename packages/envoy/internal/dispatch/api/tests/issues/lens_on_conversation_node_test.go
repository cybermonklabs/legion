//go:build testhooks

package issues_test

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
)

// TestALensOnARequirementOrACheckTakesAFindingAndARisk invokes a pre-mortem on a requirement and on
// a check of the conversation tree through a server of this release, writes a finding and a risk on
// each lens, and reads both under the lens with GET /api/v2/lenses.
func TestALensOnARequirementOrACheckTakesAFindingAndARisk(t *testing.T) {
	t.Parallel()
	rig := testserver.NewReasoningRig(t)
	c := reasonedConversation(t, rig)
	comment := c.comment(cvPerson, "One region holds the store.", cvAt(1), "")
	requirement := c.node(cvNode{kind: graphstore.KindRequirement, parentKind: graphstore.KindComment, parentID: comment, at: cvAt(2), text: cvLensRequirement, rank: "a0"})
	check := c.node(cvNode{kind: graphstore.KindCheck, parentKind: graphstore.KindRequirement, parentID: requirement, at: cvAt(3), text: "Replay a write twice.", rank: "a0",
		serves: []string{requirement}})
	for _, on := range []string{"dispatch://requirement/" + requirement, "dispatch://check/" + check} {
		lens := rig.Invoke(on, graphstore.LensKindPreMortem, "alice", nil)
		if lens.On != on {
			t.Errorf("the lens on %s answers it stands on %s", on, lens.On)
		}
		found := rig.Post(apitest.NodePath(lens.Address, "findings"), map[string]any{"text": "A replay can double a write."}, "alice")
		if found.Code != http.StatusCreated {
			t.Fatalf("a finding on the lens %s on %s: status=%d body=%s, want 201", lens.Address, on, found.Code, found.Body.String())
		}
		risk := cvRisk(t, rig, lens.Address, "A replayed write doubles.", nil)
		read := rig.Lenses(lens.Address, "alice").Lens
		switch {
		case read == nil || read.On == nil || *read.On != on:
			t.Errorf("the lens %s reads as %s, want it standing on %s", lens.Address, apitest.AsJSON(t, read), on)
		case len(read.Findings) != 1 || read.Findings[0].Text != "A replay can double a write.":
			t.Errorf("the lens %s on %s reads the findings %s, want the one written", lens.Address, on, apitest.AsJSON(t, read.Findings))
		case len(read.Risks) != 1 || read.Risks[0].Address != risk.Address:
			t.Errorf("the lens %s on %s reads the risks %s, want %s", lens.Address, on, apitest.AsJSON(t, read.Risks), risk.Address)
		}
	}
}
