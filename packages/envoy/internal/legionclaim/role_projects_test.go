package legionclaim_test

import (
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/legionclaim"
)

func TestRoleProjectsReadsEachPlaceOfAName(t *testing.T) {
	t.Parallel()
	for role, want := range map[string][]string{
		"night-watch":                          nil,
		"legion-planner":                       nil,
		"INFRA.reviewer":                       {"INFRA"},
		"_.reviewer":                           nil,
		"legion-infra-controller":              {"INFRA"},
		"legion-infra-infra-10021-implementer": {"INFRA"},
		"legion-infra-vlx-6771-tester":         {"INFRA", "VLX"},
		"SEEN.legion-infra-vlx-6771-tester":    {"SEEN", "INFRA", "VLX"},
	} {
		if got := legionclaim.RoleProjects(role); !slices.Equal(got, want) {
			t.Errorf("RoleProjects(%q) is %q, want %q", role, got, want)
		}
	}
}
