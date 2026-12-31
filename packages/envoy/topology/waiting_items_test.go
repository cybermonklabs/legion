package topology_test

import (
	"reflect"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/topology"
)

func TestTheWaitingItemsRowIsABucketThatGivesNoItemUp(t *testing.T) {
	t.Parallel()
	want := nats.StreamConfig{
		Name:                 "KV_envoy_waiting_items",
		Subjects:             []string{"$KV.envoy_waiting_items.>"},
		Retention:            nats.LimitsPolicy,
		Storage:              nats.FileStorage,
		Replicas:             3,
		MaxAge:               0,
		MaxBytes:             4 << 30,
		MaxMsgs:              -1,
		MaxMsgSize:           -1,
		MaxConsumers:         -1,
		MaxMsgsPerSubject:    1,
		Discard:              nats.DiscardNew,
		DiscardNewPerSubject: true,
		DenyPurge:            true,
		Duplicates:           2 * time.Minute,
	}
	if got := rowNamed(t, "KV_"+topology.WaitingItemsBucket).Config(); !reflect.DeepEqual(got, want) {
		t.Errorf("the waiting-items row declares\n%+v\nwant\n%+v", got, want)
	}
}
