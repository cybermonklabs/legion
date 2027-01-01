package verify

import (
	"slices"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/natslayout"
)

func dropLiveCrossing(t *testing.T, l *natslayout.Layout, holder, live string) {
	t.Helper()
	exporter, importer := mustAccount(t, l, holder), mustAccount(t, l, natslayout.ClientsAccount)
	exports, imports := len(exporter.StreamExports), len(importer.StreamImports)
	exporter.StreamExports = slices.DeleteFunc(exporter.StreamExports, func(e natslayout.StreamExport) bool { return e.Subject == live })
	importer.StreamImports = slices.DeleteFunc(importer.StreamImports, func(i natslayout.StreamImport) bool { return i.Subject == live })
	require.Len(t, exporter.StreamExports, exports-1, "%s's stream exports without %s", holder, live)
	require.Len(t, importer.StreamImports, imports-1, "%s's stream imports without %s", natslayout.ClientsAccount, live)
}

func TestTheLiveNamesHaveExactlyOneCrossing(t *testing.T) {
	const (
		live      = "envoy.live.session.>"
		liveA     = "envoy.live.session.ses_a.ctx"
		liveB     = "envoy.live.session.ses_b.ctx"
		answer    = "_INBOX_envoy.session.ses_a.ctx.catchup.x"
		elsewhere = "elsewhere.>"
	)
	clients, serving, fanout := natslayout.ClientsAccount, natslayout.ServingAccount, natslayout.FanoutAccount
	stream := func(to, from, subject string, local natslayout.Local) func(*testing.T, *Input) {
		return func(t *testing.T, in *Input) { importStream(t, &in.Layout, to, from, subject, local) }
	}
	service := func(to, from, subject, alias string) func(*testing.T, *Input) {
		return func(t *testing.T, in *Input) { importService(t, &in.Layout, to, from, subject, alias) }
	}
	for _, at := range []struct {
		step   natslayout.Step
		holder string
	}{{firstHold, natslayout.JetStreamAccount}, {containment, natslayout.MailboxesAccount}} {
		drop := func(t *testing.T, in *Input) { dropLiveCrossing(t, &in.Layout, at.holder, live) }
		instead := func(route func(*testing.T, *Input)) func(*testing.T, *Input) {
			return func(t *testing.T, in *Input) {
				drop(t, in)
				route(t, in)
			}
		}
		t.Run(string(at.step)+"/unchanged", func(t *testing.T) {
			require.Empty(t, Check(fixtureInput(t, at.step)))
		})
		for _, row := range []struct {
			name, account, subject string
			route                  func(*testing.T, *Input)
		}{
			{"stream-from-serving", clients, live, stream(clients, serving, live, natslayout.SameName())},
			{"service-from-serving-under-an-alias", serving, liveA, service(serving, clients, liveA, answer)},
			{"service-from-serving", serving, live, service(serving, clients, live, "")},
			{"service-from-fanout-into-the-holder", fanout, live, service(fanout, at.holder, live, "")},
			{"one-session-mapped-onto-another", clients, liveB, instead(stream(clients, at.holder, liveA, natslayout.MapTo(liveB)))},
			{"another-subject-mapped-onto-a-live-name", clients, liveA, stream(clients, at.holder, "ordinary.x", natslayout.MapTo(liveA))},
			{"no-crossing", clients, live, drop},
			{"stream-into-fanout-too", fanout, live, stream(fanout, at.holder, live, natslayout.SameName())},
			{"stream-into-fanout-instead", fanout, live, instead(stream(fanout, at.holder, live, natslayout.SameName()))},
			{"stream-into-fanout-under-another-name", fanout, elsewhere, stream(fanout, at.holder, live, natslayout.MapTo(elsewhere))},
			{"wider-stream-into-fanout", fanout, "envoy.live.>", stream(fanout, at.holder, "envoy.live.>", natslayout.SameName())},
			{"stream-from-serving-instead", clients, live, instead(stream(clients, serving, live, natslayout.SameName()))},
			{"other-subjects-mapped-onto-every-live-name", clients, live, instead(stream(clients, at.holder, "ordinary.>", natslayout.MapTo(live)))},
			{"crossing-under-another-name", clients, elsewhere, instead(stream(clients, at.holder, live, natslayout.MapTo(elsewhere)))},
			{"crossing-listed-twice", clients, live, stream(clients, at.holder, live, natslayout.SameName())},
			{"service-out-of-the-holder-under-a-live-name", at.holder, "ordinary.x", service(at.holder, fanout, "ordinary.x", liveA)},
		} {
			t.Run(string(at.step)+"/"+row.name, func(t *testing.T) {
				in := fixtureInput(t, at.step)
				row.route(t, &in)
				refusals := Check(in)
				requireDistinctLines(t, refusals)
				require.True(t, slices.ContainsFunc(refusals, func(r Refusal) bool {
					return r.Rule == RuleCatchupLiveExport && r.Account == row.account && r.Subject == row.subject
				}), "no %s refusal names %s in %s among %v", RuleCatchupLiveExport, row.subject, row.account, refusals)
			})
		}
	}
}
