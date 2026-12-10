package natsgrant_test

import (
	"testing"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/natsgrant"
)

func TestTheReceiverGrantReadsNoCIStore(t *testing.T) {
	grant := natsgrant.IntakeReceiver()
	require.Equal(t, []string{bus.IntakeReceiverInbox + ".>"}, grant.Subscribe)
	for _, forbidden := range []string{
		"$KV.>", "$JS.API.STREAM.MSG.GET.KV_" + bus.CIStateBucket,
		"$JS.API.STREAM.INFO.KV_" + bus.CIStateBucket,
		"$JS.API.STREAM.MSG.GET.KV_" + bus.IntakeHeldBucket,
		"$JS.API.STREAM.INFO.KV_" + bus.IntakeHeldBucket,
		"$JS.API.STREAM.MSG.GET." + bus.IntakeDeliveriesStream,
		"$JS.API.CONSUMER.CREATE.>", "$JS.API.CONSUMER.DURABLE.CREATE.>",
		"$JS.API.CONSUMER.MSG.NEXT.>", "$JS.API.DIRECT.GET.>",
		"$JS.API.STREAM.INFO." + bus.Stream,
		bus.CIRevisionSubjectPrefix + ">", "notifications.>",
	} {
		for _, allow := range grant.Publish {
			require.False(t, natsserver.SubjectsCollide(allow, forbidden), "%s reaches %s", allow, forbidden)
		}
	}
	for _, allow := range grant.Publish {
		for _, bucket := range []string{bus.CIStateBucket, bus.IntakeHeldBucket, bus.IntakeStateBucket, bus.WebhookRedeliveryBucket} {
			require.NotContains(t, allow, bucket, "receiver reaches bucket %s", bucket)
		}
	}
}
