package listenerwire

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestDeliberateBrokerEnvelope(t *testing.T) {
	item := Envelope{
		EventID: "dispatch-7", Source: "dispatch", SourceEventID: "7",
		Topic: "notifications.agent.ses_deliberate", DedupeKey: "dispatch-7",
		IssuedAt: 1, PayloadSummary: "explicit delivery", TraceID: "dispatch-7",
	}
	encode := func(envelope Envelope) string {
		t.Helper()
		raw, err := json.Marshal(envelope)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	for _, class := range []string{"deliberate", "routine", "search", "architect"} {
		t.Run(class, func(t *testing.T) {
			item := item
			item.ControllerDelivery = class
			wire := encode(item.ForBroker())
			if class == "deliberate" {
				if !strings.Contains(wire, `"dispatch_deliberate":true`) || strings.Contains(wire, `"controller_delivery"`) {
					t.Fatalf("deliberate broker envelope = %s", wire)
				}
			} else if !strings.Contains(wire, `"controller_delivery":"`+class+`"`) || strings.Contains(wire, `"dispatch_deliberate"`) {
				t.Fatalf("guarded broker envelope = %s", wire)
			}
			decoded, err := DecodeEnvelope([]byte(wire))
			if err != nil || decoded.DispatchDeliveryClass() != class {
				t.Fatalf("decoded broker class = %q, %v, want %q", decoded.DispatchDeliveryClass(), err, class)
			}
		})
	}
	for _, fields := range []string{
		`"dispatch_deliberate":false`, `"dispatch_deliberate":null`, `"dispatch_deliberate":"true"`,
		`"dispatch_deliberate":true,"controller_delivery":"routine"`,
		`"dispatch_deliberate":true,"controller_delivery":"deliberate"`,
	} {
		wire := strings.TrimSuffix(encode(item), "}") + "," + fields + "}"
		if _, err := DecodeEnvelope([]byte(wire)); err == nil {
			t.Fatalf("decoded conflicting or malformed broker class %s", wire)
		}
	}
	item.ControllerDelivery = "deliberate"
	if legacy, err := DecodeEnvelope([]byte(encode(item))); err != nil || legacy.DispatchDeliveryClass() != "deliberate" {
		t.Fatalf("retained deliberate class = %q, %v", legacy.DispatchDeliveryClass(), err)
	}
}
