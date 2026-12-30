package verify

import (
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natslayout"
	"github.com/sjawhar/envoy/natslayout/reviewed"
)

func TestEachRowNamesTheAccountsOfItsWriters(t *testing.T) {
	withoutPlacement := map[string][]string{
		reviewed.IdentityRoleStorage: {natslayout.RoleAccount},
		reviewed.IdentityRoleMove:    {natslayout.RoleAccount},
		reviewed.IdentityMarkOwner:   nil,
		reviewed.IdentityEndTool:     nil,
		reviewed.IdentitySessionMove: nil,
	}
	for _, step := range []natslayout.Step{natslayout.StepFirstHold, natslayout.StepContainment} {
		judged := newJudge(productionInput(t, step))
		for _, family := range reviewed.Families() {
			var want []string
			for _, writer := range family.Writers {
				accounts := accountsOf(judged.l, writer)
				if known, ok := withoutPlacement[writer]; ok {
					require.Empty(t, accounts, "%s: %s has a place now", step, writer)
					accounts = known
				} else if writer == reviewed.IdentityHeldOperator {
					store := storeAccount(judged, step, family.Pattern)
					require.Contains(t, accounts, store, "%s: no operator of a hold stands beside the store of %s", step, family.Pattern)
					require.Equal(t, store, family.CaptureAccount[string(step)], "%s: the account that captures %s", step, family.Pattern)
					accounts = []string{store}
				} else {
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

func accountsOf(layout natslayout.Layout, identity string) []string {
	var accounts []string
	for _, placement := range layout.Placements {
		if slices.Contains(identities(placement.Occupant), identity) {
			accounts = append(accounts, placement.Account)
		}
	}
	return accounts
}

func storeAccount(judged *judge, step natslayout.Step, pattern string) string {
	stream := bus.Stream
	if key, ok := strings.CutPrefix(pattern, kvKeys); ok {
		bucket, _, _ := strings.Cut(key, ".")
		stream = kvStream + bucket
	} else if pattern == bus.MailboxHoldBarrier {
		stream = native.MailboxStream
	}
	if account := judged.holder(stream); account != "" {
		return account
	}
	if step == natslayout.StepFirstHold {
		return natslayout.JetStreamAccount
	}
	return natslayout.StoreAccount
}
