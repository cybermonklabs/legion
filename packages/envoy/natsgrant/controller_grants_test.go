package natsgrant_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslevel"
	"github.com/sjawhar/envoy/topology"
)

func absentEntries(have, want []string) []string {
	var absent []string
	for _, entry := range want {
		if !slices.Contains(have, entry) {
			absent = append(absent, entry)
		}
	}
	return absent
}

// TestTheControllerGrantEntries holds each grant of the controller delivery and feed subjects by its
// rendered text: the listener grants take the calls and answers of the delivery service, the edge claim
// and the feed intake, a dispatch entry serves the delivery service and reads the feed receipts, writes
// the marked expiries and reads them and a mailbox's floor through DispatchStaged while Dispatch holds
// none of that, DispatchListener writes the marked expiries, the listener grants answer the question
// about a mailbox's floor, DispatchStaged reads no other service's consumer, and Edge publishes only its
// own machine's claim and intake and hears only its own answers.
func TestTheControllerGrantEntries(t *testing.T) {
	t.Parallel()
	listenerPublish := []string{
		"envoy.dispatch.marked-expiry.v1",
		"envoy.controller-feed.receipt.>",
		"$JS.API.STREAM.MSG.GET.ENVOY_CONTROLLER_FEED_RECEIPTS",
		"envoy.dispatch.controller-delivery.*",
		"envoy.dispatch.edge-controller-claim-reply.>",
		"envoy.controller-feed.intake-answers.>",
		"envoy.dispatch.historical-mail-floor-reply.*",
	}
	listenerSubscribe := []string{
		"envoy.dispatch.controller-delivery-reply.*",
		"envoy.dispatch.edge-controller-claim.*.* dispatch-edge-controller-claim",
		"envoy.controller-feed.intake.*.* controller-feed-intake",
		"envoy.dispatch.historical-mail-floor.v1 envoy-historical-mail-floor",
	}
	floorPublish, floorSubscribe := "envoy.dispatch.historical-mail-floor-reply.*", "envoy.dispatch.historical-mail-floor.v1 envoy-historical-mail-floor"
	intakePublish, intakeSubscribe := "envoy.controller-feed.intake-answers.>", "envoy.controller-feed.intake.*.* controller-feed-intake"
	hostPublish := slices.DeleteFunc(slices.Clone(listenerPublish), func(entry string) bool { return entry == floorPublish || entry == intakePublish })
	hostSubscribe := slices.DeleteFunc(slices.Clone(listenerSubscribe), func(entry string) bool { return entry == floorSubscribe || entry == intakeSubscribe })
	dispatchPublish := []string{
		"$JS.API.STREAM.MSG.GET.ENVOY_CONTROLLER_FEED_RECEIPTS",
		"envoy.dispatch.marked-expiry.v1",
		"envoy.dispatch.controller-delivery.*",
		"envoy.dispatch.controller-delivery-reply.*",
		"envoy.dispatch.controller-projection-reply.*",
		"$JS.API.CONSUMER.INFO.ENVOY_KEPT_NOTICES.dispatch-marked-expiries",
		"$JS.API.CONSUMER.MSG.NEXT.ENVOY_KEPT_NOTICES.dispatch-marked-expiries",
		"$JS.ACK.ENVOY_KEPT_NOTICES.dispatch-marked-expiries.>",
		"envoy.dispatch.historical-mail-floor.v1",
	}
	dispatchSubscribe := []string{
		"envoy.dispatch.controller-delivery.* dispatch-controller-delivery",
		"envoy.dispatch.controller-delivery-reply.*",
		"envoy.dispatch.controller-projection.*",
		"envoy.dispatch.historical-mail-floor-reply.*",
	}
	edgePublish := []string{
		"envoy.dispatch.edge-controller-claim.PRIV.m",
		"envoy.controller-feed.intake.PRIV.m",
		"envoy.dispatch.edge-controller-claim.state.m",
	}
	edgeSubscribe := []string{
		"envoy.dispatch.edge-controller-claim-reply.m.*",
		"envoy.controller-feed.intake-answers.m.*",
	}
	edgeGrant := edge(t, "m", "PRIV")
	dispatchEntry, err := natsgrant.ListenerEntry(natsgrant.KindDispatch, "m", storeWords, true, nil)
	require.NoError(t, err)
	for _, row := range []struct {
		name               string
		grant              natsgrant.Permissions
		publish, subscribe []string
	}{
		{"Listener", natsgrant.Listener("m", storeWords), listenerPublish, listenerSubscribe},
		{"ListenerHost", natsgrant.ListenerHost("m", storeWords), hostPublish, hostSubscribe},
		{"WebhookListenerHost", natsgrant.WebhookListenerHost("m", storeWords), hostPublish, hostSubscribe},
		{"dispatch entry", dispatchEntry, dispatchPublish, dispatchSubscribe},
		{"DispatchStaged", natsgrant.DispatchStaged(), dispatchPublish, dispatchSubscribe},
		{"DispatchListener", natsgrant.DispatchListener("m", storeWords),
			[]string{"envoy.dispatch.marked-expiry.v1", "envoy.dispatch.controller-delivery.*"}, []string{"envoy.dispatch.controller-delivery-reply.*"}},
		{"Edge", edgeGrant, edgePublish, edgeSubscribe},
	} {
		t.Run(row.name, func(t *testing.T) {
			require.Empty(t, absentEntries(row.grant.Publish, row.publish), "the publish entries that %s lacks", row.name)
			require.Empty(t, absentEntries(row.grant.Subscribe, row.subscribe), "the subscribe entries that %s lacks", row.name)
		})
	}
	for _, entry := range listenerPublish {
		require.NotContains(t, edgeGrant.Publish, entry, "Edge publishes a listener's controller entry")
	}
	for name, grant := range map[string]natsgrant.Permissions{
		"ListenerHost": natsgrant.ListenerHost("m", storeWords), "WebhookListenerHost": natsgrant.WebhookListenerHost("m", storeWords),
	} {
		require.NotContains(t, grant.Publish, floorPublish, "%s answers a question about a mailbox's floor, which a host listener does not serve", name)
		require.NotContains(t, grant.Subscribe, floorSubscribe, "%s takes a question about a mailbox's floor, which a host listener does not serve", name)
		require.NotContains(t, grant.Publish, intakePublish, "%s answers a feed intake, which a host listener does not take", name)
		require.NotContains(t, grant.Subscribe, intakeSubscribe, "%s takes a feed intake, which a host listener does not take", name)
	}
	for _, entry := range slices.Concat(listenerSubscribe, dispatchSubscribe) {
		require.NotContains(t, edgeGrant.Subscribe, entry, "Edge subscribes to a listener's or Dispatch's controller entry")
	}
	dispatch := natsgrant.Dispatch("m", storeWords)
	for _, entry := range dispatchPublish {
		require.NotContains(t, dispatch.Publish, entry, "Dispatch publishes a staged entry")
	}
	for _, entry := range dispatchSubscribe {
		require.NotContains(t, dispatch.Subscribe, entry, "Dispatch subscribes to a staged entry")
	}
	for _, entry := range []string{"$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.*", "$JS.API.STREAM.MSG.GET.KV_envoy_session_consumers"} {
		require.NotContains(t, natsgrant.DispatchStaged().Publish, entry, "DispatchStaged reads another service's consumer")
	}
}

// No grant that holds a controller right asks JetStream for a stored controller feed receipt or
// for the marked expiries on Dispatch's durable, until INFRA-9600's test clears these calls. The
// topology service keeps the info read of the durable that it creates, and the JetStream reader
// keeps the info reads of every consumer that it holds on main.
func TestNoControllerGrantCallsJetStreamOnTheControllerStores(t *testing.T) {
	t.Parallel()
	receiptRead := "$JS.API.STREAM.MSG.GET." + topology.ControllerFeedReceiptsStream
	marked := topology.KeptNoticesStream + "." + topology.MarkedExpiryDurable
	markedCalls := []string{
		"$JS.API.CONSUMER.INFO." + marked,
		"$JS.API.CONSUMER.MSG.NEXT." + marked,
		"$JS.ACK." + marked + ".1.1.1.1.0",
	}
	dispatchEntry, err := natsgrant.ListenerEntry(natsgrant.KindDispatch, "m", storeWords, true, nil)
	require.NoError(t, err)
	all := append([]string{receiptRead}, markedCalls...)
	for _, row := range []struct {
		name     string
		grant    natsgrant.Permissions
		subjects []string
	}{
		{"Listener", natsgrant.Listener("m", storeWords), all},
		{"ListenerHost", natsgrant.ListenerHost("m", storeWords), all},
		{"WebhookListener", natsgrant.WebhookListener("m", storeWords), all},
		{"WebhookListenerHost", natsgrant.WebhookListenerHost("m", storeWords), all},
		{"DispatchListener", natsgrant.DispatchListener("m", storeWords), all},
		{"Host", natsgrant.Host("m"), all},
		{"Dispatch", natsgrant.Dispatch("m", storeWords), all},
		{"DispatchStaged", natsgrant.DispatchStaged(), all},
		{"dispatch entry", dispatchEntry, all},
		{"Edge", edge(t, "m", "PRIV"), all},
		{"JSRead", natsgrant.JSRead(), []string{receiptRead}},
		{"ControllerCutoverOperator", natsgrant.ControllerCutoverOperator(), all},
		{"Topology", natsgrant.Topology(), []string{receiptRead}},
	} {
		for _, subject := range row.subjects {
			require.False(t, publishes(row.grant, subject), "%s publishes %s", row.name, subject)
		}
	}
	require.True(t, publishes(natsgrant.Topology(), markedCalls[0]), "control: the topology service reads the info of the durable that it creates")
}

// TestAnEmptiedStagedGrantHoldsNoDeny: the staged grant that a release leaves once it moves each entry
// into Dispatch holds no allow and no deny, and DispatchStaged holds no deny.
func TestAnEmptiedStagedGrantHoldsNoDeny(t *testing.T) {
	t.Parallel()
	require.Equal(t, natsgrant.Permissions{}, natsgrant.Staged(nil, nil))
	staged := natsgrant.DispatchStaged()
	require.Empty(t, staged.PublishDeny)
	require.Empty(t, staged.SubscribeDeny)
}

// TestTheTopologyServiceMakesTheControllerStreams: the topology service's grant creates, updates and
// reads the streams of the marked expiries and of the controller feed receipts, and creates and reads
// the marked expiries' durable consumer.
func TestTheTopologyServiceMakesTheControllerStreams(t *testing.T) {
	t.Parallel()
	require.Empty(t, absentEntries(natsgrant.Topology().Publish, []string{
		"$JS.API.STREAM.CREATE.ENVOY_KEPT_NOTICES",
		"$JS.API.STREAM.UPDATE.ENVOY_KEPT_NOTICES",
		"$JS.API.STREAM.INFO.ENVOY_KEPT_NOTICES",
		"$JS.API.CONSUMER.CREATE.ENVOY_KEPT_NOTICES.dispatch-marked-expiries",
		"$JS.API.CONSUMER.CREATE.ENVOY_KEPT_NOTICES.dispatch-marked-expiries.>",
		"$JS.API.CONSUMER.INFO.ENVOY_KEPT_NOTICES.dispatch-marked-expiries",
		"$JS.API.STREAM.CREATE.ENVOY_CONTROLLER_FEED_RECEIPTS",
		"$JS.API.STREAM.UPDATE.ENVOY_CONTROLLER_FEED_RECEIPTS",
		"$JS.API.STREAM.INFO.ENVOY_CONTROLLER_FEED_RECEIPTS",
	}), "the topology service's grant lacks these")
}

// The writers of the marked expiry notices and of the controller feed receipts are the logins whose
// program reaches the publish, and no other. The kept role sweep, which every listener but an edge one
// runs, writes a marked notice: the listener beside Dispatch runs it too, as a dispatch entry on
// production and as a dispatch-listener entry (DispatchListener) elsewhere. A
// receipt is written by a listener that relays a session or takes the feed intake, which the listener
// beside Dispatch does not. Each answer of a controller service is written by the logins that serve
// it alone: Dispatch answers the delivery service and the cutover operator, a listener that is not an
// edge one answers an edge's claim, and a listener that is not a host's answers the feed intake and the
// question about a mailbox's floor. So each family's writers, level 9's exemption and the builders whose
// grant publishes the subject (a dispatch entry's for Dispatch) are one set.
func TestTheControllerNoticeWritersAreTheLoginsThatWriteThem(t *testing.T) {
	t.Parallel()
	dispatchEntry, err := natsgrant.ListenerEntry(natsgrant.KindDispatch, "m", storeWords, true, nil)
	require.NoError(t, err)
	var record []natslevel.Deny
	for _, r := range natslevel.Records() {
		if r.Level == 9 {
			record = r.Denies
		}
	}
	for _, row := range []struct {
		subject string
		want    []string
	}{
		{topology.MarkedExpirySubject, []string{"Dispatch", "DispatchListener", "Listener", "ListenerHost", "WebhookListener", "WebhookListenerHost"}},
		{topology.ControllerFeedReceiptSubjects, []string{"Listener", "ListenerHost", "WebhookListener", "WebhookListenerHost"}},
		{"envoy.dispatch.controller-delivery-reply.*", []string{"Dispatch"}},
		{"envoy.dispatch.edge-controller-claim-reply.>", []string{"Listener", "ListenerHost", "WebhookListener", "WebhookListenerHost"}},
		{"envoy.controller-feed.intake-answers.>", []string{"Listener", "WebhookListener"}},
		{"envoy.dispatch.controller-projection-reply.*", []string{"Dispatch"}},
		{"envoy.dispatch.historical-mail-floor-reply.*", []string{"Listener", "WebhookListener"}},
	} {
		t.Run(row.subject, func(t *testing.T) {
			var writers []string
			for _, family := range natsgrant.ProtectedFamilies() {
				if family.Capture == row.subject {
					writers = slices.DeleteFunc(slices.Clone(family.Writers), func(w string) bool { return strings.HasPrefix(w, "static:") })
				}
			}
			require.ElementsMatch(t, row.want, writers, "the family's writers")
			var exempt []string
			for _, deny := range record {
				if deny.Subject == row.subject {
					exempt = deny.Exempt
				}
			}
			require.ElementsMatch(t, row.want, exempt, "level 9's exemption")
			var holders []string
			for _, builder := range natsgrant.Builders() {
				grant := builder.Grant
				if builder.Name == "Dispatch" {
					grant = dispatchEntry
				}
				if !natsgrant.PassesFamily(grant, row.subject) && !slices.Contains(holders, builder.Name) {
					holders = append(holders, builder.Name)
				}
			}
			require.ElementsMatch(t, row.want, holders, "the builders whose grant publishes the subject")
		})
	}
}

// Level 9 protects Dispatch's reader of the marked expiry notices, dispatch-marked-expiries on
// ENVOY_KEPT_NOTICES, as it protects dispatch-ci-receipts: the topology service alone creates it,
// Dispatch alone pulls and acknowledges on it, and no grant deletes, pauses or resets it.
func TestTheMarkedExpiryReaderIsAProtectedConsumer(t *testing.T) {
	t.Parallel()
	want := func(durable string) map[string][]string {
		return map[string][]string{
			"$JS.API.CONSUMER.CREATE." + durable:         {"Topology"},
			"$JS.API.CONSUMER.CREATE." + durable + ".>":  {"Topology"},
			"$JS.API.CONSUMER.DURABLE.CREATE." + durable: {"Topology"},
			"$JS.API.CONSUMER.DELETE." + durable:         nil,
			"$JS.API.CONSUMER.PAUSE." + durable:          nil,
			"$JS.API.CONSUMER.RESET." + durable:          nil,
			"$JS.API.CONSUMER.MSG.NEXT." + durable:       {"Dispatch"},
			"$JS.ACK." + durable + ".>":                  {"Dispatch"},
			"$JS.ACK._.*." + durable + ".>":              {"Dispatch"},
		}
	}
	held := func(denies []natslevel.Deny, durable string) map[string][]string {
		got := map[string][]string{}
		for _, deny := range denies {
			if strings.HasSuffix(deny.Subject, "."+durable) || strings.Contains(deny.Subject, "."+durable+".") {
				got[deny.Subject] = deny.Exempt
			}
		}
		return got
	}
	denies := natsgrant.LevelDenies(natsgrant.LevelExample())
	ciReceipts := topology.CIReceiptsStream + ".dispatch-ci-receipts"
	require.Equal(t, want(ciReceipts), held(denies, ciReceipts), "control: dispatch-ci-receipts")
	marked := topology.KeptNoticesStream + "." + topology.MarkedExpiryDurable
	require.Equal(t, want(marked), held(denies, marked), "what this build denies")
	var record []natslevel.Deny
	for _, r := range natslevel.Records() {
		if r.Level == 9 {
			record = r.Denies
		}
	}
	require.Equal(t, want(marked), held(record, marked), "level 9's record")
}
