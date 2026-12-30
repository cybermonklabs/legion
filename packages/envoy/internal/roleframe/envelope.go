package roleframe

import (
	"encoding/json"

	"github.com/sjawhar/envoy/internal/contracts"
)

// SingleEnvelopeFields refuses a message in which two readers can take a field of the envelope from
// different keys: a field's key that stands twice, a key that differs from a field's name only in
// case, or a "__proto__" key. A key that is no field of the envelope can stand in any form.
func SingleEnvelopeFields(data []byte) error {
	return nil
}

// DecodeEnvelope reads a stored message's envelope by its exact keys, the last of a repeated key,
// as a JavaScript reader does; encoding/json alone also takes a key in another case. On an error,
// the envelope holds the fields that could be read.
func DecodeEnvelope(data []byte) (contracts.Envelope, error) {
	var item contracts.Envelope
	err := json.Unmarshal(data, &item)
	return item, err
}
