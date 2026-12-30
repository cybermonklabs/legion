package verify

import (
	"slices"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/natslayout"
	"github.com/sjawhar/envoy/natslayout/reviewed"
)

func TestEachRowNamesTheAccountsOfItsWriters(t *testing.T) {
	roles := []string{reviewed.IdentityRoleStorage, reviewed.IdentityRoleMove}
	unplaced := []string{reviewed.IdentityMarkOwner, reviewed.IdentityEndTool, reviewed.IdentitySessionMove}
	for _, step := range []natslayout.Step{natslayout.StepFirstHold, natslayout.StepContainment} {
		placements := productionInput(t, step).Layout.Placements
		for _, family := range reviewed.Families() {
			if family.Class == reviewed.ClassNoCrossing {
				continue
			}
			var want []string
			for _, writer := range family.Writers {
				var accounts []string
				for _, placement := range placements {
					if slices.Contains(identities(placement.Occupant), writer) {
						accounts = append(accounts, placement.Account)
					}
				}
				switch {
				case slices.Contains(unplaced, writer):
					require.Empty(t, accounts, "%s: %s has a place now", step, writer)
				case slices.Contains(roles, writer):
					require.Empty(t, accounts, "%s: %s has a place now", step, writer)
					accounts = []string{natslayout.RoleAccount}
				case writer == reviewed.IdentityHeldOperator:
					capture := family.CaptureAccount[string(step)]
					require.Contains(t, accounts, capture, "%s: no operator of a hold stands beside the store of %s", step, family.Pattern)
					accounts = []string{capture}
				default:
					require.NotEmpty(t, accounts, "%s: no account holds %s, a writer of %s", step, writer, family.Pattern)
				}
				want = append(want, accounts...)
			}
			slices.Sort(want)
			got := slices.Sorted(slices.Values(family.WriterAccounts[string(step)]))
			require.Equal(t, slices.Compact(want), got, "%s: the accounts of the writers of %s", step, family.Pattern)
		}
	}
}
