//go:build unix && intake_memory_proof

package held

import (
	"bytes"
	"errors"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/intake/delivery"
)

func TestProofBridgeWarmValidatesHeldRecordStructure(t *testing.T) {
	_, kv, _, _ := heldValidationStore(t)
	r, identity := smallestHeldRecord(t, delivery.Slack, "", false)
	key := Key(identity)
	data := routeDigestRecord179(t, r.Delivery.Digest)
	revision, err := kv.Put(key, data)
	if err != nil {
		t.Fatal(err)
	}
	if err := (ProofBridge{}).Warm(t.Context(), kv); err == nil || errors.Is(err, nats.ErrKeyNotFound) {
		t.Fatalf("179-byte corrupt record accepted or treated as absence by proof baseline: %v", err)
	}
	after, err := kv.GetFromLeader(t.Context(), key)
	if err != nil || after.Revision() != revision || !bytes.Equal(after.Value(), data) {
		t.Fatalf("proof baseline changed the corrupt record: %v", err)
	}
	for _, route := range delivery.Routes() {
		for _, sender := range []string{"a", ""} {
			if sender == "" && route != delivery.Slack {
				continue
			}
			for _, object := range []bool{false, true} {
				r, identity := smallestHeldRecord(t, route, sender, object)
				if key != Key(identity) {
					if err := kv.Delete(key); err != nil {
						t.Fatal(err)
					}
					key = Key(identity)
				}
				if _, err := kv.Put(key, trimmedHeldRecord(t, r)); err != nil {
					t.Fatal(err)
				}
				if err := (ProofBridge{}).Warm(t.Context(), kv); err != nil {
					t.Fatalf("valid %s sender=%q object=%t proof baseline: %v", route, sender, object, err)
				}
			}
		}
	}
}
