package listenerwire_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
)

// TestTheEnvelopeReadersTakeTheSharedBlankFieldVectors reads
// packages/contracts/fixtures/envelope-blank-fields.json, which the TypeScript readers run too: a
// text field that two readers judge apart is a copy one of them refuses and the other hands a host
// with no text. Validate judges a typed message, and DecodeEnvelope a stored one.
func TestTheEnvelopeReadersTakeTheSharedBlankFieldVectors(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(filepath.Join("..", "..", "contracts", "fixtures", "envelope-blank-fields.json"))
	if err != nil {
		t.Fatalf("read the shared blank-field vectors: %v", err)
	}
	var vectors struct {
		Base  json.RawMessage `json:"base"`
		Cases []struct {
			Name  string          `json:"name"`
			Set   json.RawMessage `json:"set"`
			Valid bool            `json:"valid"`
		} `json:"cases"`
	}
	if err := json.Unmarshal(raw, &vectors); err != nil {
		t.Fatalf("decode the shared blank-field vectors: %v", err)
	}
	for _, vector := range vectors.Cases {
		var envelope listenerwire.Envelope
		if err := json.Unmarshal(vectors.Base, &envelope); err != nil {
			t.Fatalf("%s: decode the base envelope: %v", vector.Name, err)
		}
		if err := json.Unmarshal(vector.Set, &envelope); err != nil {
			t.Fatalf("%s: decode its fields over the base envelope: %v", vector.Name, err)
		}
		if err := envelope.Validate(); (err == nil) != vector.Valid {
			t.Errorf("%s: Validate() = %v, want valid %v", vector.Name, err, vector.Valid)
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(vectors.Base, &fields); err != nil {
			t.Fatalf("%s: read the base envelope's fields: %v", vector.Name, err)
		}
		if err := json.Unmarshal(vector.Set, &fields); err != nil {
			t.Fatalf("%s: read its fields over the base envelope's: %v", vector.Name, err)
		}
		body, err := json.Marshal(fields)
		if err != nil {
			t.Fatalf("%s: write the body: %v", vector.Name, err)
		}
		if _, err := listenerwire.DecodeEnvelope(body); (err == nil) != vector.Valid {
			t.Errorf("%s: DecodeEnvelope() = %v, want valid %v", vector.Name, err, vector.Valid)
		}
	}
}
