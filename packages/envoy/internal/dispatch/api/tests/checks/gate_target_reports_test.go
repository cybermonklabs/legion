//go:build testhooks

package checks_test

import (
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergebot"
)

func TestGatePreservesGroupTargetSelectors(t *testing.T) {
	t.Parallel()
	r := newGateRig(t, `:::check{#staging-test ci_check="bazel://pkg:test#TestSpec" ci_repo="acme/widgets" branches="legion/work" negative_control="The target fails."}
The test passes in the merge group.
:::

:::check{#other-branch ci_check="bazel://pkg:other" ci_repo="acme/widgets" branches="feat/other" negative_control="The target fails."}
A check assigned to another branch.
:::

:::check{#other-repo ci_check="bazel://pkg:other_repo" ci_repo="acme/gadgets" branches="legion/work" negative_control="The target fails."}
A check assigned to another repository.
:::

:::check{#job ci_check="ci" ci_repo="acme/widgets" branches="legion/work" negative_control="CI fails."}
The direct CI job passes.
:::
`)
	got, _ := r.readinessAt(t, apitest.HeadCommit, 70)
	want := []mergebot.GroupTargetCheck{{ID: "staging-test", Target: "//pkg:test", Test: "TestSpec"}}
	if !slices.Equal(got.GroupTargets, want) {
		t.Fatalf("group target selectors = %+v, want %+v", got.GroupTargets, want)
	}
	if !slices.Contains(got.Failing, "job") || slices.Contains(got.NoBranchNoResult, "job") {
		t.Fatalf("the direct CI job must still block without a result: %+v", got)
	}
}
