package listenerwire_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/sjawhar/envoy/listenerwire"
)

// TestEnvelopeValidateTakesTheSharedBlankFieldVectors reads
// packages/contracts/fixtures/envelope-blank-fields.json, which the native TypeScript library's
// envelope reader reads too (packages/envoy-client/src/__tests__/native-envelope.test.ts): a text
// field the two native clients judge apart is a copy one of them refuses and the other hands a
// host with no text. Each case is the base envelope with its set fields decoded over it, as
// encoding/json writes only the fields a document names.
func TestEnvelopeValidateTakesTheSharedBlankFieldVectors(t *testing.T) {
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
	if len(vectors.Cases) < 18 {
		t.Fatalf("the shared blank-field vectors hold %d cases, want at least 18", len(vectors.Cases))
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
	}
}
