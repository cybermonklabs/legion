//go:build unix

package wirerecord_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/testnats/wirerecord"
)

func TestNormalizeChangesOnlyTheMeasuredRequestRTT(t *testing.T) {
	t.Parallel()
	capture := func(value string) wirerecord.Capture {
		return wirerecord.Capture{Programs: map[string][]wirerecord.Operation{"program": {{Direction: "server", Verb: "HMSG", Subject: "envoy.catchup.v1.tail.session.wire.context", Header: []string{"NATS/1.0", "Nats-Request-Info: " + value}, Payload: `{"request_id":"fixed"}`}}}}
	}
	base := capture(`{"acc":"SESSION","rtt":955210,"requests":10}`)
	if differences := wirerecord.Compare(base, capture(`{"acc":"SESSION","rtt":898110,"requests":10}`), wirerecord.Deltas{}); len(differences) != 0 {
		t.Fatalf("a measured request duration differs: %v", differences)
	}
	if differences := wirerecord.Compare(base, capture(`{"acc":"SESSION","rtt":898110,"requests":11}`), wirerecord.Deltas{}); len(differences) == 0 {
		t.Fatal("a request count changed without a difference")
	}
}
