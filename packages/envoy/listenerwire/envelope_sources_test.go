package listenerwire_test

import (
	"encoding/json"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
)

// TestEverySourceIsTheWordThatAnEnvelopeCarries: the listener labels a metric with these words, and a
// word in another spelling would count a real source as an unknown one, with no error.
func TestEverySourceIsTheWordThatAnEnvelopeCarries(t *testing.T) {
	t.Parallel()
	sources := listenerwire.EnvelopeSources()
	if len(sources) == 0 {
		t.Fatal("an envelope can carry no source")
	}
	for _, source := range sources {
		body, err := json.Marshal(map[string]any{
			"event_id": "e", "source": source, "source_event_id": "s", "topic": "notifications.agent.INFRA.ses_b",
			"dedupe_key": "d", "issued_at": 1, "payload_summary": "text", "trace_id": "t",
		})
		if err != nil {
			t.Fatal(err)
		}
		if item, err := listenerwire.DecodeEnvelope(body); err != nil || string(item.Source) != source {
			t.Errorf("an envelope with the source %s decodes to %q, %v", source, item.Source, err)
		}
	}
}
