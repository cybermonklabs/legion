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
// and the feed intake, a dispatch entry serves the delivery service and reads the feed receipts, the
// marked expiries and a mailbox's floor through DispatchStaged while Dispatch holds none of that, the
// listener grants answer the question about a mailbox's floor, DispatchStaged reads no other service's
// consumer, and Edge publishes only its own machine's claim and intake and hears only its own answers.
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
	dispatchPublish := []string{
		"$JS.API.STREAM.MSG.GET.ENVOY_CONTROLLER_FEED_RECEIPTS",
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
		{"ListenerHost", natsgrant.ListenerHost("m", storeWords), listenerPublish, listenerSubscribe},
		{"dispatch entry", dispatchEntry, dispatchPublish, dispatchSubscribe},
		{"DispatchStaged", natsgrant.DispatchStaged(), dispatchPublish, dispatchSubscribe},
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

// Dispatch reads the marked expiry notices through its durable and writes none: the listeners alone
// write one (dispatch://INFRA-7052/spec line 384), so neither Dispatch's grant nor its staged rights
// publish the marked subject. The listener's grant publishes it, as the control.
func TestDispatchWritesNoMarkedExpiryNotice(t *testing.T) {
	t.Parallel()
	marked := []string{topology.MarkedExpirySubject}
	require.Empty(t, collisions(natsgrant.Dispatch("m", storeWords), marked), "Dispatch's grant publishes the marked notice")
	require.Empty(t, collisions(natsgrant.DispatchStaged(), marked), "Dispatch's staged rights publish the marked notice")
	require.NotEmpty(t, collisions(natsgrant.Listener("m", storeWords), marked), "control: the listener's grant does not publish the marked notice")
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
