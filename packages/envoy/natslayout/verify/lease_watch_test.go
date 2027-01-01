package verify

import (
	"slices"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/natslayout"
)

func TestTheLeaseWatchCrossesToRoleAlone(t *testing.T) {
	const (
		watch      = "_INBOX_envoy.role-storage.service.roleleases.>"
		delivery   = "_INBOX_envoy.role-storage.service.roleleases.x"
		wider      = "_INBOX_envoy.role-storage.>"
		allReplies = "_INBOX_envoy.>"
		elsewhere  = "elsewhere.>"
	)
	clients, fanout, role := natslayout.ClientsAccount, natslayout.FanoutAccount, natslayout.RoleAccount
	catchup, serving := natslayout.CatchupStoreAccount, natslayout.ServingAccount
	type row struct {
		name, account, subject string
		route                  func(*testing.T, *Input)
	}
	stream := func(to, from, subject string, local natslayout.Local) func(*testing.T, *Input) {
		return func(t *testing.T, in *Input) { importStream(t, &in.Layout, to, from, subject, local) }
	}
	service := func(to, from, subject, alias string) func(*testing.T, *Input) {
		return func(t *testing.T, in *Input) { importService(t, &in.Layout, to, from, subject, alias) }
	}
	for _, at := range []struct {
		step   natslayout.Step
		holder string
	}{{firstHold, natslayout.JetStreamAccount}, {containment, natslayout.RoleLeasesAccount}} {
		rows := []row{
			{"into-clients-too", clients, watch, stream(clients, at.holder, watch, natslayout.SameName())},
			{"into-fanout-too", fanout, watch, stream(fanout, at.holder, watch, natslayout.SameName())},
			{"into-catchup-store-too", catchup, watch, stream(catchup, at.holder, watch, natslayout.SameName())},
			{"into-serving-too", serving, watch, stream(serving, at.holder, watch, natslayout.SameName())},
			{"into-fanout-under-another-name", fanout, elsewhere, stream(fanout, at.holder, watch, natslayout.MapTo(elsewhere))},
			{"wider-stream-into-fanout", fanout, wider, stream(fanout, at.holder, wider, natslayout.SameName())},
			{"from-serving", role, watch, stream(role, serving, watch, natslayout.SameName())},
			{"another-subject-mapped-onto-a-delivery", role, delivery, stream(role, at.holder, "ordinary.x", natslayout.MapTo(delivery))},
			{"service-from-fanout-into-role", fanout, delivery, service(fanout, role, delivery, "")},
			{"service-out-of-the-holder-under-a-delivery", at.holder, "ordinary.x", service(at.holder, fanout, "ordinary.x", delivery)},
			{"all-replies-from-serving", clients, allReplies, stream(clients, serving, allReplies, natslayout.SameName())},
		}
		if at.step == containment {
			rows = append(rows, row{"all-replies-from-the-holder", clients, allReplies, stream(clients, at.holder, allReplies, natslayout.SameName())})
		}
		t.Run(string(at.step)+"/unchanged", func(t *testing.T) {
			require.Empty(t, Check(fixtureInput(t, at.step)))
		})
		for _, row := range rows {
			t.Run(string(at.step)+"/"+row.name, func(t *testing.T) {
				in := fixtureInput(t, at.step)
				row.route(t, &in)
				refusals := Check(in)
				requireDistinctLines(t, refusals)
				require.True(t, slices.ContainsFunc(refusals, func(r Refusal) bool {
					return r.Rule == RuleLeaseWatchCrossing && r.Account == row.account && r.Subject == row.subject
				}), "no %s refusal names %s in %s among %v", RuleLeaseWatchCrossing, row.subject, row.account, refusals)
			})
		}
	}
}
