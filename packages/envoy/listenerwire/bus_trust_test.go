package listenerwire

import (
	"encoding/json"
	"os"
	"reflect"
	"testing"
)

// The trust a registration answers is packages/contracts/fixtures/bus-signatures/trust-answer.json,
// which the TypeScript client decodes too.
func TestTheTrustAnswerRoundTripsTheSharedShape(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile("../../contracts/fixtures/bus-signatures/trust-answer.json")
	if err != nil {
		t.Fatalf("read the shared trust answer: %v", err)
	}
	var want map[string]any
	if err := json.Unmarshal(raw, &want); err != nil {
		t.Fatalf("decode the shared trust answer: %v", err)
	}
	var trust BusTrust
	if err := json.Unmarshal(raw, &trust); err != nil {
		t.Fatalf("decode the shared trust answer as BusTrust: %v", err)
	}
	if trust.Revision == "" || len(trust.Lanes) == 0 {
		t.Fatalf("decoded %+v: no revision or no lane", trust)
	}
	answer, err := json.Marshal(DeliveryAnswer{Mode: "consumer", BusTrust: &trust})
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		BusTrust map[string]any `json:"bus_trust"`
	}
	if err := json.Unmarshal(answer, &got); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got.BusTrust, want) {
		t.Fatalf("an answer's bus_trust is %v, want the shared %v", got.BusTrust, want)
	}
	bare, err := json.Marshal(DeliveryAnswer{Mode: "consumer"})
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if err := json.Unmarshal(bare, &fields); err != nil {
		t.Fatal(err)
	}
	if _, held := fields["bus_trust"]; held {
		t.Fatalf("an answer with no trust carries bus_trust: %s", bare)
	}
}
