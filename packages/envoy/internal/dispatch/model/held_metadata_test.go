package model

import (
	"encoding/json"
	"testing"
)

func TestClearedDeliveryHeldMetadataIsExplicitlyNull(t *testing.T) {
	t.Parallel()
	body, err := json.Marshal(MessageDelivery{})
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(body, &fields); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"held_reason", "held_at"} {
		if string(fields[name]) != "null" {
			t.Fatalf("cleared %s = %s, want explicit JSON null; body=%s", name, fields[name], body)
		}
	}
}
