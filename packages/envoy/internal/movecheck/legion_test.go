package movecheck_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/movecheck"
)

func TestTheSmallGroupHasNoRoleOfLegion(t *testing.T) {
	t.Parallel()
	require.Empty(t, movecheck.LegionRoles(nil))
	require.Empty(t, movecheck.LegionRoles([]string{"ACME.reviewer", "ACME.the-legion-reader", "LEGION.tester", "ACME.legion"}))
	why := movecheck.LegionRoles([]string{"ACME.legion-reviewer", "ACME.tester", "INFRA.legion-infra-12-architect"})
	require.Len(t, why, 2)
	require.Contains(t, why[0], "ACME.legion-reviewer")
	require.Contains(t, why[1], "INFRA.legion-infra-12-architect")
}
