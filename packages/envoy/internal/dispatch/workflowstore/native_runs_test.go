package workflowstore

import (
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/dispatchops/issues"
)

func TestTheRouteOfAnIssuesRunsDeclaresEachMemberThatAPastRunCanLeaveOut(t *testing.T) {
	t.Parallel()
	var declared []string
	for _, field := range issues.Runs.Policy.AbsentFields {
		if member, ofRun := strings.CutPrefix(field.Pointer, "/runs/*/"); ofRun {
			declared = append(declared, member)
		}
	}
	slices.Sort(declared)
	if left := slices.Sorted(maps.Keys(undatedNativeMembers)); !slices.Equal(declared, left) {
		t.Errorf("the route declares %v, and a run at a past time can leave out %v", declared, left)
	}
}
