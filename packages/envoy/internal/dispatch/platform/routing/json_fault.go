package routing

import (
	"encoding"
	"encoding/base64"
	"encoding/json"
	"errors"
	"reflect"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

// InvalidJSONBody refuses a JSON body for err, what its decode met.
func InvalidJSONBody(err error) error {
	return apicode.Refuse(apicode.InvalidJSON, "invalid JSON body: %s", JSONFaultText(err))
}

// JSONFaultText is the text that a client reads of err, the refusal of JSON that the client sent. The
// decoder's own words for a value of the wrong kind name Go types, so such a value is told by the path
// of its field, the kind that the field takes and the kind that was sent, never the value itself. Any
// other text is err's own, and so are the words that a wrapper put around the fault.
func JSONFaultText(err error) string {
	var mistyped *json.UnmarshalTypeError
	if !errors.As(err, &mistyped) {
		return err.Error()
	}
	return strings.Replace(err.Error(), mistyped.Error(), mistypedText(mistyped), 1)
}

func mistypedText(mistyped *json.UnmarshalTypeError) string {
	field := mistyped.Field
	if field == "" {
		field = "the value"
	}
	takes := field + " takes " + jsonKindOf(mistyped.Type)
	var corrupt base64.CorruptInputError
	if errors.As(mistyped.Err, &corrupt) {
		return takes + ": " + corrupt.Error()
	}
	sent, _, _ := strings.Cut(mistyped.Value, " ")
	switch sent {
	case "number":
		switch mistyped.Type.Kind() {
		case reflect.Float32, reflect.Float64:
			return takes + " in its range"
		case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
			reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
			return takes + " in its range, with no fraction and no exponent"
		}
		sent = "a number"
	case "string":
		sent = "a string"
	case "bool":
		sent = "true or false"
	case "array":
		sent = "a list"
	case "object":
		sent = "an object"
	}
	return takes + ", not " + sent
}

func jsonKindOf(typ reflect.Type) string {
	if reflect.PointerTo(typ).Implements(reflect.TypeFor[encoding.TextUnmarshaler]()) {
		return "a string"
	}
	switch typ.Kind() {
	case reflect.String:
		return "a string"
	case reflect.Bool:
		return "true or false"
	case reflect.Float32, reflect.Float64:
		return "a number"
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return "a whole number"
	case reflect.Slice:
		if typ.Elem().Kind() == reflect.Uint8 {
			return "base64 text"
		}
		return "a list"
	case reflect.Array:
		return "a list"
	default:
		return "an object"
	}
}
