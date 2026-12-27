package topology_test

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/topology"
)

func TestSenderBudgetFixedSettingsContract(t *testing.T) {
	t.Parallel()
	store := topology.SenderBudgetFixedSettings()
	want := nats.StreamConfig{
		Name:              "KV_envoy_sender_budget",
		Subjects:          []string{"$KV.envoy_sender_budget.>"},
		MaxMsgsPerSubject: 1,
		MaxBytes:          -1,
		MaxMsgSize:        -1,
		Storage:           nats.FileStorage,
		Replicas:          3,
		AllowRollup:       true,
		DenyDelete:        true,
		Duplicates:        2 * time.Minute,
		MaxMsgs:           -1,
		MaxConsumers:      -1,
		AllowDirect:       true,
		Discard:           nats.DiscardNew,
		AllowMsgTTL:       true,
	}
	if store.Stream == nil || !reflect.DeepEqual(*store.Stream, want) {
		t.Fatalf("the budget's fixed settings are %+v, want %+v", store.Stream, want)
	}
	if store.Bucket != nil || len(store.Consumers) != 0 || store.Limit != nil {
		t.Errorf("the budget's fixed settings name the bucket %+v, the consumers %+v and the limit %v, want the stream alone, with no sized limit", store.Bucket, store.Consumers, store.Limit)
	}
	if store.Owner != "dispatch://INFRA-8632" || !strings.HasPrefix(store.Source, "dispatch://") {
		t.Errorf("the budget's fixed settings have the owner %q and the source %q, want dispatch://INFRA-8632 and a dispatch:// source", store.Owner, store.Source)
	}
	for _, declared := range topology.Declared() {
		if declared.Name() == store.Name() {
			t.Errorf("the provisioned table names %s, whose byte limit is not sized", store.Name())
		}
	}
}
