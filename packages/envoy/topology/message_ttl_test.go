package topology_test

import (
	"slices"
	"testing"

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
	}
	return declared, faults
}

func TestTheFanoutStateAloneTakesAPerMessageTTL(t *testing.T) {
	t.Parallel()
	declared, faults := messageTTLFaults(topology.Declared())
	if len(faults) > 0 {
		t.Fatalf("per-message TTL declarations break the rule: %v", faults)
	}
	if want := []string{"KV_" + topology.FanoutStateBucket}; !slices.Equal(declared, want) {
		t.Fatalf("the rows that take a per-message TTL are %v, want %v", declared, want)
	}
	stores := topology.Declared()
	i := rowIndex(t, stores, topology.MailboxStream)
	stream := *stores[i].Stream
	stream.AllowMsgTTL = true
	stores[i].Stream = &stream
	if changed, faults := messageTTLFaults(stores); len(faults) == 0 && slices.Equal(changed, declared) {
		t.Errorf("control: a per-message TTL on ENVOY_MAILBOXES reads as the table's declarations")
	}
}
