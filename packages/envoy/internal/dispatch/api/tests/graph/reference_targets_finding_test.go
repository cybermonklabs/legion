//go:build testhooks

package graph_test

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
)

func TestAFindingNamedAsAReferenceTargetAnswersItsTextTree(t *testing.T) {
	t.Parallel()
	rig := testserver.NewReasoningRig(t)
	const words = "The cache doubles the write path."
	lens := rig.Invoke(rig.Spec, "trade-off", "alice", map[string]any{"findings": []string{words}})
	if len(lens.Findings) != 1 {
		t.Fatalf("the lens %s holds %d findings, want 1", lens.Address, len(lens.Findings))
	}
	finding := lens.Findings[0].Address

	read := apitest.DecodeBody[displaymodel.ReferenceTargets](t, apitest.TreesRequest(t, rig.Handler, apitest.ReferenceTargetsOf(finding, rig.Check), true))
	if len(read.Targets) != 2 {
		t.Fatalf("the read of %s and %s answers %d members, want 2", finding, rig.Check, len(read.Targets))
	}
	if document := read.Targets[1]; document.Gone || len(document.TextTree) == 0 {
		t.Fatalf("the document block %s answers gone=%v text_tree=%s, want its tree: the read asked for none",
			rig.Check, document.Gone, document.TextTree)
	}
	member := read.Targets[0]
	if member.Kind != "block" || member.Gone || member.Name != words {
		t.Fatalf("the finding %s answers kind=%q gone=%v name=%q, want a block that is not gone named %q",
			finding, member.Kind, member.Gone, member.Name, words)
	}
	if len(member.TextTree) == 0 {
		t.Errorf("the finding %s, a member of kind block that is not gone, answers no text_tree, "+
			"where the route answers one on each block member", finding)
	}
}
