//go:build natslive

package fanouttest_test

import (
	"testing"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/nativeaccounts"
	"github.com/sjawhar/envoy/internal/testnats"
)

// Fan-out creates no consumer of envoy_presence or envoy_session_positions: its storage user's
// grant holds no consumer create on either bucket's stream, so the server refuses each create as a
// permissions violation, an ordered consumer's create, a named consumer's with its filter and a
// durable's alike, while the user reads each partition's provisioned reader durable.
func TestTheFanoutUserCreatesNoConsumerOnEitherBucket(t *testing.T) {
	rig := fanouttest.StartRig(t, fanouttest.RigConfig{Partitions: 1})
	fanouttest.Stores(t, rig.ConnectOperators(t, 0), fanouttest.Options{Partitions: 1})
	conn, _ := rig.ConnectFanout(t, 0)
	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	for _, bucket := range nativeaccounts.ReaderBuckets {
		stream := "KV_" + bucket
		for _, subject := range []string{
			"$JS.API.CONSUMER.CREATE." + stream,
			"$JS.API.CONSUMER.CREATE." + stream + ".fanout-made.$KV." + bucket + ".key",
			"$JS.API.CONSUMER.DURABLE.CREATE." + stream + ".fanout-made",
		} {
			requirePublishRefused(t, conn, subject)
		}
		if _, err := js.Consumer(testnats.Context(t), stream, scan.ReaderDurable(bucket, 0)); err != nil {
			t.Errorf("fan-out's user cannot read partition 0's reader durable of %s: %v", bucket, err)
		}
	}
}
