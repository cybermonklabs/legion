package pmdoc

import (
	"strings"
	"testing"
)

func TestTask58PlanTaskServesAndDecisionShapedAdmitARequirementNode(t *testing.T) {
	const requirement = "dispatch://requirement/1ccd9d19-0a0f-4e6f-894a-d76a714996cc"
	const check = "dispatch://check/1ccd9d19-0a0f-4e6f-894a-d76a714996cc"
	for _, tc := range []struct {
		block, attribute, target string
		valid                    bool
	}{
		{"plan_task", "serves", requirement, true},
		{"decision", "shaped", requirement, true},
		{"plan_task", "serves", "dispatch://SYN-1/spec#b-r1", true},
		{"decision", "shaped", "dispatch://SYN-1/spec#b-r1", true},
		{"plan_task", "needs", requirement, false},
		{"plan_task", "serves", check, false},
		{"decision", "shaped", requirement + " " + requirement, false},
	} {
		t.Run(tc.block+"/"+tc.attribute+"/"+tc.target, func(t *testing.T) {
			markdown := ":::" + tc.block + "{#typed " + tc.attribute + "=\"" + tc.target + "\"}\nKeep ten rows.\n:::\n"
			tree, err := Parse(markdown)
			if !tc.valid {
				if err == nil || !strings.Contains(err.Error(), tc.attribute) {
					t.Fatalf("invalid pointer %q: %v", tc.target, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("T58-R8-POINTER: an eligible %s pointer was refused: %v", tc.attribute, err)
			}
			pointers := BlockPointers(tree)
			if len(pointers) != 1 || pointers[0].Attribute != tc.attribute || pointers[0].Ref != tc.target {
				t.Fatalf("read %v, want one %s pointer to %s", pointers, tc.attribute, tc.target)
			}
		})
	}
}
