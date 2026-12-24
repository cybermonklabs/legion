package topology_test

import (
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/topology"
)

func declaresMessageTTL(store topology.Store) bool {
	if store.Stream != nil {
		return store.Stream.AllowMsgTTL
	}
	return store.AllowMsgTTL
}

func messageTTLFaults(stores []topology.Store) (declared, faults []string) {
	for _, store := range stores {
		config := store.Config()
		if config.AllowMsgTTL != declaresMessageTTL(store) {
			faults = append(faults, store.Name()+" renders a per-message TTL other than its row declares")
		}
		if config.SubjectDeleteMarkerTTL != 0 {
			faults = append(faults, store.Name()+" renders a subject delete-marker TTL")
		}
		if config.AllowMsgTTL {
			declared = append(declared, store.Name())
		}
		if store.Name() == "KV_"+topology.SessionConsumersBucket && (!config.AllowMsgTTL || config.MaxAge != 0) {
			faults = append(faults, store.Name()+" takes no key TTL alone: per-message TTL "+strconv.FormatBool(config.AllowMsgTTL)+", age "+config.MaxAge.String())
		}
	}
	return declared, faults
}

func TestTheSessionConsumersRowTakesAThirtyDayKeyTTL(t *testing.T) {
	t.Parallel()
	rows := func() []topology.Store {
		return append(topology.Declared(), topology.SessionConsumersInput(), topology.MailboxFixedSettings(), topology.TransfersFixedSettings())
	}
	declared, faults := messageTTLFaults(rows())
	if len(faults) > 0 {
		t.Fatalf("per-message TTL declarations break the rule: %v", faults)
	}
	sessions := "KV_" + topology.SessionConsumersBucket
	if want := []string{"KV_" + topology.FanoutStateBucket, sessions, topology.MailboxStream}; !slices.Equal(declared, want) {
		t.Fatalf("the rows that take a per-message TTL are %v, want %v", declared, want)
	}
	keyTTL := bus.KnownSessionBucketMaxAge
	if keyTTL != 30*24*time.Hour {
		t.Fatalf("a known session lives %s, want the 30 days the session consumers' keys live", keyTTL)
	}
	key := len("durable.") + len("listener-") + 3*223
	header := len("NATS/1.0\r\n") + len("Nats-Expected-Last-Subject-Sequence: ") + 20 + len("\r\n") + len("Nats-TTL: "+keyTTL.String()+"\r\n") + len("\r\n")
	want := strconv.Itoa(topology.RecordBytes(len("$KV."+topology.SessionConsumersBucket+".")+key, header, 8<<10))
	if got := topology.SessionConsumersInput().Sizing.Terms[0].Size.Value; got != want {
		t.Errorf("the session consumers' record is %s B, want %s B with a Nats-TTL of %s", got, want, keyTTL)
	}
	for _, control := range []struct {
		name   string
		change func([]topology.Store) []topology.Store
	}{
		{"the session consumers' row without its key TTL", func(stores []topology.Store) []topology.Store {
			stores[rowIndex(t, stores, sessions)].AllowMsgTTL = false
			return stores
		}},
		{"an age beside the session consumers' key TTL", func(stores []topology.Store) []topology.Store {
			i := rowIndex(t, stores, sessions)
			bucket := *stores[i].Bucket
			bucket.TTL = time.Hour
			stores[i].Bucket = &bucket
			return stores
		}},
		{"a per-message TTL on ENVOY_CONTROL", func(stores []topology.Store) []topology.Store {
			i := rowIndex(t, stores, topology.ControlStream)
			stream := *stores[i].Stream
			stream.AllowMsgTTL = true
			stores[i].Stream = &stream
			return stores
		}},
	} {
		changed, faults := messageTTLFaults(control.change(rows()))
		if len(faults) == 0 && slices.Equal(changed, declared) {
			t.Errorf("control: %s reads as the table's declarations", control.name)
		}
	}
}
