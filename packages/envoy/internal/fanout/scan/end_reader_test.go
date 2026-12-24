//go:build natslive

package scan_test

import (
	"reflect"
	"testing"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/topology"
)

// A partition's end durable is its reader durable of envoy_session_ends,
// envoy-fanout-envoy_session_ends-p<partition>, delivering all, taking no acknowledgement and never
// removed for inactivity, with its filter narrowed to the end keys, so the held read's barrier key
// is never read.
func TestTheEndReaderDurableReadsOnlyTheEndKeys(t *testing.T) {
	t.Parallel()
	for _, partition := range []uint32{0, 7} {
		got := scan.EndReaderConsumerConfig(partition)
		want := scan.ReaderConsumerConfig(topology.SessionEndsBucket, partition)
		want.FilterSubject = "$KV.envoy_session_ends.end.>"
		if !reflect.DeepEqual(got, want) {
			t.Errorf("EndReaderConsumerConfig(%d) = %+v, want %+v", partition, got, want)
		}
		if got.Durable != "envoy-fanout-envoy_session_ends-p"+map[uint32]string{0: "0", 7: "7"}[partition] ||
			got.AckPolicy != jetstream.AckNonePolicy || got.DeliverPolicy != jetstream.DeliverAllPolicy || got.InactiveThreshold != 0 {
			t.Errorf("EndReaderConsumerConfig(%d) = %+v, want the durable envoy-fanout-envoy_session_ends-p%d, delivering all, acknowledging none and never inactive", partition, got, partition)
		}
	}
}
