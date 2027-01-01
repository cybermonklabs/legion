package natsgrant_test

import (
	"slices"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/natsgrant"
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
// and the feed intake, Dispatch serves the delivery service and reads the feed receipts and the marked
// expiries, and Edge publishes only its own machine's claim and intake and hears only its own answers.
func TestTheControllerGrantEntries(t *testing.T) {
	t.Parallel()
	listenerPublish := []string{
		"envoy.dispatch.marked-expiry.v1",
		"envoy.controller-feed.receipt.>",
		"$JS.API.STREAM.MSG.GET.ENVOY_CONTROLLER_FEED_RECEIPTS",
		"envoy.dispatch.controller-delivery.*",
		"envoy.dispatch.edge-controller-claim-reply.>",
		"envoy.controller-feed.intake-answers.>",
	}
	listenerSubscribe := []string{
		"envoy.dispatch.controller-delivery-reply.*",
		"envoy.dispatch.edge-controller-claim.*.* dispatch-edge-controller-claim",
		"envoy.controller-feed.intake.*.* controller-feed-intake",
	}
	dispatchPublish := []string{
		"$JS.API.STREAM.MSG.GET.ENVOY_CONTROLLER_FEED_RECEIPTS",
		"envoy.dispatch.controller-delivery.*",
		"envoy.dispatch.controller-delivery-reply.*",
		"$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.*",
		"$JS.API.STREAM.MSG.GET.KV_envoy_session_consumers",
		"envoy.dispatch.marked-expiry.v1",
		"$JS.API.CONSUMER.INFO.DISPATCH_MARKED_EXPIRIES.dispatch-marked-expiries",
		"$JS.API.CONSUMER.MSG.NEXT.DISPATCH_MARKED_EXPIRIES.dispatch-marked-expiries",
		"$JS.ACK.DISPATCH_MARKED_EXPIRIES.dispatch-marked-expiries.>",
	}
	dispatchSubscribe := []string{
		"envoy.dispatch.controller-delivery.* dispatch-controller-delivery",
		"envoy.dispatch.controller-delivery-reply.*",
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
	for _, row := range []struct {
		name               string
		grant              natsgrant.Permissions
		publish, subscribe []string
	}{
		{"Listener", natsgrant.Listener("m", storeWords), listenerPublish, listenerSubscribe},
		{"ListenerHost", natsgrant.ListenerHost("m", storeWords), listenerPublish, listenerSubscribe},
		{"Dispatch", natsgrant.Dispatch("m", storeWords), dispatchPublish, dispatchSubscribe},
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
}
