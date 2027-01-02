//go:build testhooks

package checks_test

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
)

// The coverage read names, after the gaps of the spec's requirement blocks, each requirement of the
// issue's conversation tree that a person settled with no check a person settled (`<address> has
// no check`) and, once the issue has a plan, with no plan task of a document of the issue or of an
// issue below it (`<address> has no plan task`), in the order the requirements were made; then each
// task of the issue's plan that serves no requirement, block or node (`<id> serves no
// requirement`). A requirement or a check whose change waits for a person counts as it was
// settled; a proposed check serves nothing yet; a proposed requirement is no gap. The nodes are
// counted in the gaps alone: requirements lists the spec's blocks.
func TestTheCoverageReadListsTheGapsOfTheConversationTree(t *testing.T) {
	t.Parallel()
	rig := newCheckNodeRig(t, "CNCOV", testserver.TestServerOptions{})
	issue := apitest.CreateIssue(t, rig.handler, map[string]any{"project": rig.project, "title": "Coverage of the tree", "spec": apitest.TwoRequirements}, "alice").Key
	unchecked := rig.requirement(issue)
	if changed := rig.ops(issue, true, map[string]any{"op": "text", "node": unchecked.Address, "revision": unchecked.Revision, "text": "Writes keep their order, always."})[0]; changed.State != graphstore.StateProposed {
		t.Fatalf("an agent's change of a settled requirement left it %s, want proposed", changed.State)
	}
	checked := rig.requirement(issue)
	waiting := rig.check(issue, afterMergeWords, checked, map[string]string{"when": "after_merge"})
	serveBoth := map[string]any{"op": "set", "node": waiting.Address, "revision": waiting.Revision, "serves": []string{checked.Address, unchecked.Address}}
	if changed := rig.ops(issue, true, serveBoth)[0]; changed.State != graphstore.StateProposed {
		t.Fatalf("an agent's change of what a settled check serves left it %s, want proposed", changed.State)
	}
	proposal := rig.proposedRequirement(issue)
	onlyProposed := rig.requirement(issue)
	rig.ops(issue, true, map[string]any{"op": "create", "kind": "check", "text": "An agent's check.", "serves": []string{onlyProposed.Address}, "fields": map[string]string{"when": "after_merge"}})
	dropped := rig.requirement(issue)
	kept := rig.requirement(issue)
	movedOn := rig.check(issue, "A check that serves another requirement now.", dropped, map[string]string{"when": "after_merge"})
	rig.ops(issue, false, map[string]any{"op": "set", "node": movedOn.Address, "revision": movedOn.Revision, "serves": []string{dropped.Address, kept.Address}})
	underKept := rig.ops(issue, false, map[string]any{"op": "move", "node": movedOn.Address, "under": kept.Address})[0]
	rig.ops(issue, false, map[string]any{"op": "set", "node": movedOn.Address, "revision": underKept.Revision, "serves": []string{kept.Address}})
	if node, listed := listedCheck(t, rig.checks(issue), movedOn.Address); !listed || !slices.Equal(node.Serves, []string{kept.Address}) {
		t.Fatalf("the checks read lists %s serving %v (listed %v), want %s alone", movedOn.Address, node.Serves, listed, kept.Address)
	}

	before := apitest.ReadCoverage(t, rig.handler, issue)
	want := []string{
		"r1 has no check", "r2 has no check",
		unchecked.Address + " has no check",
		onlyProposed.Address + " has no check",
		dropped.Address + " has no check",
	}
	if before.HasPlan || !slices.Equal(before.Gaps, want) {
		t.Fatalf("the gaps with no plan are %q (has_plan %v), want %q", before.Gaps, before.HasPlan, want)
	}
	if len(before.Requirements) != 2 || before.Requirements[0].BlockID != "r1" || before.Requirements[1].BlockID != "r2" {
		t.Errorf("requirements = %+v, want the spec's two blocks alone", before.Requirements)
	}

	spec := "dispatch://" + issue + "/spec"
	apitest.UploadDocument(t, rig.handler, "/api/v1/issues/"+issue, "plan.md",
		apitest.PlanTaskServing("t1", unchecked.Address)+"\n"+
			":::plan_task{#t2}\nTidy the code.\n:::\n\n"+
			apitest.PlanTaskServing("t3", proposal.Address)+"\n"+
			apitest.PlanTaskServing("t4", spec+"#b-r1"))
	child := rig.childIssue(issue, "The work below")
	apitest.UploadDocument(t, rig.handler, "/api/v1/issues/"+child, "notes.md", apitest.PlanTaskServing("c1", onlyProposed.Address))

	after := apitest.ReadCoverage(t, rig.handler, issue)
	want = []string{
		"r1 has no check", "r2 has no check", "r2 has no plan task",
		unchecked.Address + " has no check",
		checked.Address + " has no plan task",
		onlyProposed.Address + " has no check",
		dropped.Address + " has no check",
		dropped.Address + " has no plan task",
		kept.Address + " has no plan task",
		"t2 serves no requirement",
	}
	if !after.HasPlan || !slices.Equal(after.Gaps, want) {
		t.Fatalf("the gaps with a plan are %q (has_plan %v), want %q", after.Gaps, after.HasPlan, want)
	}
	if got := apitest.RequirementOf(t, after, "r1"); got.PlanTasks != 1 {
		t.Errorf("r1 = %+v, want the one plan task that serves it counted", got)
	}
}

// An issue whose one requirement is a node of its conversation tree is no issue whose spec marks
// none, even while that requirement is a proposal, which is no gap; once a person settles it, it
// has no check. An issue with neither still reads that its spec marks none.
func TestARequirementOfTheTreeIsARequirementAndAProposalIsNoGap(t *testing.T) {
	t.Parallel()
	rig := newCheckNodeRig(t, "CNPRO", testserver.TestServerOptions{})
	if got := apitest.ReadCoverage(t, rig.handler, rig.issue).Gaps; !slices.Equal(got, []string{"the spec marks no requirements"}) {
		t.Fatalf("the gaps of an issue with no requirement are %q, want that the spec marks none", got)
	}
	proposal := rig.proposedRequirement(rig.issue)
	if proposal.State != graphstore.StateProposed {
		t.Fatalf("an agent's requirement is %s, want proposed", proposal.State)
	}
	if got := apitest.ReadCoverage(t, rig.handler, rig.issue).Gaps; len(got) != 0 {
		t.Fatalf("the gaps with one proposed requirement are %q, want none", got)
	}
	rig.ops(rig.issue, false, map[string]any{"op": "settle", "node": proposal.Address, "revision": proposal.Revision})
	if got := apitest.ReadCoverage(t, rig.handler, rig.issue).Gaps; !slices.Equal(got, []string{proposal.Address + " has no check"}) {
		t.Fatalf("the gaps once the requirement is settled are %q, want that it has no check", got)
	}
}
