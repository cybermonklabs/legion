package natsgrant_test

import (
	"testing"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
)

// If this test fails because it is brittle, delete it.
func TestTheReceiverGrantReadsNoCIStore(t *testing.T) {
	grant := natsgrant.IntakeReceiver()
	require.Equal(t, []string{bus.IntakeReceiverInbox + ".>"}, grant.Subscribe)
	for _, forbidden := range []string{
		"$KV.>", "$JS.API.STREAM.MSG.GET.KV_" + bus.CIStateBucket,
		"$JS.API.STREAM.INFO.KV_" + bus.CIStateBucket,
		"$JS.API.STREAM.MSG.GET.KV_envoy_intake_held",
		"$JS.API.STREAM.INFO.KV_envoy_intake_held",
		"$JS.API.STREAM.MSG.GET.KV_envoy_ci_evidence",
		"$JS.API.STREAM.INFO.KV_envoy_ci_evidence",
		"$JS.API.STREAM.MSG.GET." + bus.IntakeDeliveriesStream,
		"$JS.API.CONSUMER.CREATE.>", "$JS.API.CONSUMER.DURABLE.CREATE.>",
		"$JS.API.CONSUMER.MSG.NEXT.>", "$JS.API.DIRECT.GET.>",
		"$JS.API.STREAM.INFO." + bus.Stream,
		"envoy.ci.revisions.>", "notifications.>",
	} {
		for _, allow := range grant.Publish {
			require.False(t, natsserver.SubjectsCollide(allow, forbidden), "%s reaches %s", allow, forbidden)
		}
	}
	for _, allow := range grant.Publish {
		for _, bucket := range []string{bus.CIStateBucket, "envoy_ci_evidence", "envoy_intake_held", bus.WebhookRedeliveryBucket} {
			require.NotContains(t, allow, bucket, "receiver reaches bucket %s", bucket)
		}
	}
}
