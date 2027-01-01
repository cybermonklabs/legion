package roleframe

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
)

var envelopeFields, foldedEnvelopeFields = declaredEnvelopeFields()

func declaredEnvelopeFields() (byName map[string]int, byFold map[string]string) {
	byName, byFold = map[string]int{}, map[string]string{}
	envelope := reflect.TypeFor[contracts.Envelope]()
	for i := range envelope.NumField() {
		field := envelope.Field(i)
		name, _, _ := strings.Cut(field.Tag.Get("json"), ",")
		if field.Type.Size() == 0 || name == "" || name == "-" {
			continue
		}
		byName[name], byFold[FoldedKey(name)] = i, name
	}
	return byName, byFold
}

// SingleEnvelopeFields refuses a message in which two readers can take a field of the envelope from
// different keys: a field's key that stands twice, a key that differs from a field's name only in
// case, or a "__proto__" key. A key that is no field of the envelope can stand in any form.
func SingleEnvelopeFields(data []byte) error {
	seen := map[string]bool{}
	ambiguous, prototype := false, false
	_, err := topLevelJSONFields(TrimBOM(data), func(token, _ []byte) {
		key := JSONKey(token)
		if key == "__proto__" {
			prototype = true
			return
		}
		name, declared := foldedEnvelopeFields[FoldedKey(key)]
		if !declared {
			return
		}
		ambiguous = ambiguous || key != name || seen[name]
		seen[name] = true
	})
	switch {
	case err != nil:
		return err
	case prototype:
		return ErrPrototypeKey
	case ambiguous:
		return ErrAmbiguousKey
	}
	return nil
}

// DecodeEnvelope reads a stored message's envelope by its exact keys, the last of a repeated key,
// as JavaScript's JSON.parse does; encoding/json alone also takes a key in another case. On an
// error, the envelope holds the fields that could be read, and the error quotes nothing of the message.
func DecodeEnvelope(data []byte) (contracts.Envelope, error) {
	var item contracts.Envelope
	if err := json.Unmarshal(data, &struct{}{}); err != nil {
		return item, contracts.DecodeFault(err)
	}
	raw := make([]json.RawMessage, reflect.TypeFor[contracts.Envelope]().NumField())
	if err := EachTopLevelField(data, func(token, value []byte) {
		if i, declared := envelopeFields[JSONKey(token)]; declared {
			raw[i] = value
		}
	}); err != nil {
		return item, err
	}
	fields := reflect.ValueOf(&item).Elem()
	var first error
	for i, value := range raw {
		if value == nil {
			continue
		}
		if err := json.Unmarshal(value, fields.Field(i).Addr().Interface()); err != nil && first == nil {
			first = fmt.Errorf("envelope field %s: %w", fields.Type().Field(i).Name, contracts.DecodeFault(err))
		}
	}
	return item, first
}
