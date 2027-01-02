// Package strictjson reads JSON that a reader takes exactly as written: one value with nothing
// after it, no object naming a member twice, and the members the reader names, no others.
// It imports only the standard library, since the broker and the infra module's census share it
// through natsholdwire.
package strictjson

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
)

// Unique refuses raw unless it is one JSON value, with nothing after it, in which no object names
// a member twice.
func Unique(raw []byte) error {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if err := uniqueValue(decoder); err != nil {
		return err
	}
	if _, err := decoder.Token(); err != io.EOF {
		return errors.New("text follows JSON value")
	}
	return nil
}

func uniqueValue(decoder *json.Decoder) error {
	token, err := decoder.Token()
	if err != nil {
		return errors.New("invalid JSON")
	}
	delim, ok := token.(json.Delim)
	if !ok {
		return nil
	}
	switch delim {
	case '{':
		seen := map[string]bool{}
		for decoder.More() {
			key, err := decoder.Token()
			if err != nil {
				return errors.New("invalid JSON object")
			}
			name, ok := key.(string)
			if !ok || seen[name] {
				return fmt.Errorf("duplicate JSON field %q", name)
			}
			seen[name] = true
			if err := uniqueValue(decoder); err != nil {
				return err
			}
		}
	case '[':
		for decoder.More() {
			if err := uniqueValue(decoder); err != nil {
				return err
			}
		}
	default:
		return errors.New("invalid JSON delimiter")
	}
	_, err = decoder.Token()
	return err
}

// Fields requires raw to be a JSON object whose members are exactly required, none null unless
// nullable names it, and returns its members.
func Fields(raw []byte, required []string, nullable ...string) (map[string]json.RawMessage, error) {
	var object map[string]json.RawMessage
	if err := json.Unmarshal(raw, &object); err != nil || object == nil {
		return nil, errors.New("expected JSON object")
	}
	if len(object) != len(required) {
		return nil, errors.New("missing or unknown JSON field")
	}
	for _, key := range required {
		value, ok := object[key]
		if !ok {
			return nil, errors.New("missing JSON field")
		}
		if bytes.Equal(value, []byte("null")) && !slices.Contains(nullable, key) {
			return nil, errors.New("null required JSON field")
		}
	}
	return object, nil
}

// Decode decodes raw into dest once Unique and Fields accept it, and refuses a member dest has no
// field for.
func Decode(raw []byte, dest any, required []string, nullable ...string) error {
	if err := Unique(raw); err != nil {
		return err
	}
	if _, err := Fields(raw, required, nullable...); err != nil {
		return err
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(dest); err != nil {
		return errors.New("invalid JSON field type")
	}
	return nil
}
