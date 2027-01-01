package natsgrant_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/natsgrant"
)

// The listener beside envoy-dispatch runs the webhook redelivery sweep (ENVOY_WEBHOOK_REDELIVERY).
// Today it signs in as Dispatch's user, whose grant (Dispatch) gives it what the sweep uses. Under an
// entry of its own kind (DispatchListener) it holds the same: the writes of the sweep's bucket, which
// redeliver.OpenState makes, the request to Dispatch (bus.Client.RequestDispatchRedelivery), and the
// answers on that request's own reply prefix. It holds no other redelivery entry: Dispatch's side of
// the request, the queue that serves it and the publish of the answers, stays Dispatch's.
func TestTheListenerBesideDispatchHoldsTheSweepsRedeliveryRightsAlone(t *testing.T) {
	t.Parallel()
	const machine = "example-dispatch"
	sweepPublish := append(natsgrant.KVWrite(bus.WebhookRedeliveryBucket), bus.DispatchRedeliverySubject)
	sweepSubscribe := []string{bus.DispatchRedeliveryReplyPrefix + ">"}
	servedPublish := []string{bus.DispatchRedeliveryReplyPrefix + ">"}
	servedSubscribe := []string{bus.DispatchRedeliverySubject + " " + bus.DispatchRedeliveryQueue}

	dispatch := natsgrant.Dispatch(machine, storeWords)
	require.Subset(t, dispatch.Publish, sweepPublish, "Dispatch's grant, which the listener signs in under today, publishes what the sweep does")
	require.Subset(t, dispatch.Subscribe, sweepSubscribe, "Dispatch's grant hears the sweep's answers")
	require.Subset(t, dispatch.Publish, servedPublish, "Dispatch answers the sweep")
	require.Subset(t, dispatch.Subscribe, servedSubscribe, "Dispatch serves the sweep's requests")

	listener := natsgrant.DispatchListener(machine, storeWords)
	require.ElementsMatch(t, sweepPublish, redeliveryEntries(listener.Publish), "DispatchListener's redelivery publishes")
	require.ElementsMatch(t, sweepSubscribe, redeliveryEntries(listener.Subscribe), "DispatchListener's redelivery subscribes")
}

// The webhook listener runs the same sweep where no Dispatch is beside it, and its grant
// (WebhookListener, and WebhookListenerHost on a host) holds the same redelivery rights as
// DispatchListener: the writes of the sweep's bucket, the request to Dispatch, and the answers on
// that request's own reply prefix, and no other redelivery entry.
func TestTheWebhookListenerHoldsTheSweepsRedeliveryRightsAlone(t *testing.T) {
	t.Parallel()
	const machine = "example-webhook"
	sweepPublish := append(natsgrant.KVWrite(bus.WebhookRedeliveryBucket), bus.DispatchRedeliverySubject)
	sweepSubscribe := []string{bus.DispatchRedeliveryReplyPrefix + ">"}
	for _, row := range []struct {
		name  string
		grant natsgrant.Permissions
	}{
		{"WebhookListener", natsgrant.WebhookListener(machine, storeWords)},
		{"WebhookListenerHost", natsgrant.WebhookListenerHost(machine, storeWords)},
	} {
		require.ElementsMatch(t, sweepPublish, redeliveryEntries(row.grant.Publish), row.name+"'s redelivery publishes")
		require.ElementsMatch(t, sweepSubscribe, redeliveryEntries(row.grant.Subscribe), row.name+"'s redelivery subscribes")
	}
}

// redeliveryEntries is each entry of a grant's list that names the webhook redelivery sweep's
// bucket, request or reply prefix.
func redeliveryEntries(entries []string) []string {
	return slices.DeleteFunc(slices.Clone(entries), func(entry string) bool {
		return !strings.Contains(entry, "webhook_redelivery") && !strings.Contains(entry, "webhook-redelivery")
	})
}
