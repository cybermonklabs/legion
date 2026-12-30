package verify

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/natslayout"
)

func TestNoDeclarationHoldsTheHubLink(t *testing.T) {
	requireNoRefusal(t, Check(fixtureInput(t, containment)), RuleHubLink)
	for name, row := range map[string]struct {
		mutate           func(t *testing.T, l *natslayout.Layout)
		account, subject string
	}{
		"its account": {func(_ *testing.T, l *natslayout.Layout) {
			l.Accounts = append(l.Accounts, natslayout.Account{Name: "HUB_LINK", Why: "a fixture"})
		}, "HUB_LINK", ""},
		"a call of a mirror": {func(t *testing.T, l *natslayout.Layout) {
			importService(t, l, natslayout.JetStreamAccount, natslayout.ServingAccount, "$JS.OLD.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS", "")
		}, natslayout.JetStreamAccount, "$JS.OLD.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS"},
		"a call under another name": {func(t *testing.T, l *natslayout.Layout) {
			importService(t, l, natslayout.JetStreamAccount, natslayout.ServingAccount, "serving.ask", "$JS.OLD.API.INFO")
		}, natslayout.JetStreamAccount, "$JS.OLD.API.INFO"},
		"the deliveries of a mirror": {func(t *testing.T, l *natslayout.Layout) {
			importStream(t, l, natslayout.StoreAccount, natslayout.ServingAccount, "MIRROR.ENVOY_CI_EVENTS.>", natslayout.SameName())
		}, natslayout.StoreAccount, "MIRROR.ENVOY_CI_EVENTS.>"},
	} {
		t.Run(name, func(t *testing.T) {
			in := fixtureInput(t, containment)
			row.mutate(t, &in.Layout)
			refusals := Check(in)
			requireRefusal(t, refusals, RuleHubLink, row.subject)
			for _, r := range refusals {
				if r.Rule == RuleHubLink {
					require.Equal(t, row.account, r.Account)
				}
			}
		})
	}
}
