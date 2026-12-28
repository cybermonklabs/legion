package launcherwire

import (
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"fmt"
	"slices"
	"strings"
)

// UnsupportedVersionError is the error for a request, or a saved request, in a version that this
// build does not know. The launcher answers such a request with a VersionRefused for ID.
type UnsupportedVersionError struct {
	ID      string
	Version int
}

func (e *UnsupportedVersionError) Error() string {
	return fmt.Sprintf("launcherwire: unsupported version %d", e.Version)
}

// decode reads only the fields with exactly the names of into. json.Unmarshal also takes a name in
// other capitals, which is a field that this build does not know.
func decode(data []byte, into any) error {
	return jsonv2.Unmarshal(data, into, json.DefaultOptionsV1(), jsonv2.MatchCaseInsensitiveNames(false))
}

type member struct {
	key      string
	required bool
	least    float64
	values   []any
}

func (m member) takes(raw json.RawMessage) bool {
	var value any
	if json.Unmarshal(raw, &value) != nil || value == nil {
		return false
	}
	if number, ok := value.(float64); ok && m.least != 0 && number < m.least {
		return false
	}
	return m.values == nil || slices.Contains(m.values, value)
}

func readObject(name string, data []byte, members []member, into any) error {
	var object map[string]json.RawMessage
	if err := json.Unmarshal(data, &object); err != nil {
		return fmt.Errorf("launcherwire: %s: %w", name, err)
	}
	for _, m := range members {
		raw, present := object[m.key]
		if !present && m.required {
			return fmt.Errorf("launcherwire: %s has no %s", name, m.key)
		}
		if present && !m.takes(raw) {
			return fmt.Errorf("launcherwire: %s has the %s %s", name, m.key, raw)
		}
	}
	if err := decode(data, into); err != nil {
		return fmt.Errorf("launcherwire: %s: %w", name, err)
	}
	return nil
}

type choice[T any] struct {
	members []member
	read    func([]byte) (T, error)
}

func readAs[T, V any](data []byte) (T, error) {
	var value V
	if err := json.Unmarshal(data, &value); err != nil {
		var none T
		return none, err
	}
	return any(value).(T), nil
}

func (c choice[T]) matches(object map[string]json.RawMessage, keys []string) bool {
	for _, m := range c.members {
		if slices.Contains(keys, m.key) && !m.takes(object[m.key]) {
			return false
		}
	}
	return true
}

func readOneOf[T any](name string, data []byte, version int, keys []string, choices ...choice[T]) (T, error) {
	var none T
	var object map[string]json.RawMessage
	if err := json.Unmarshal(data, &object); err != nil {
		return none, fmt.Errorf("launcherwire: %s: %w", name, err)
	}
	if version != 0 {
		var head struct {
			V  int    `json:"v"`
			ID string `json:"id"`
		}
		if err := decode(data, &head); err != nil {
			return none, fmt.Errorf("launcherwire: %s: %w", name, err)
		}
		if _, stated := object["v"]; stated && head.V != version {
			return none, &UnsupportedVersionError{ID: head.ID, Version: head.V}
		}
	}
	for _, c := range choices {
		if c.matches(object, keys) {
			return c.read(data)
		}
	}
	var has []string
	for _, key := range keys {
		has = append(has, fmt.Sprintf("the %s %s", key, object[key]))
	}
	return none, fmt.Errorf("launcherwire: no %s has %s", name, strings.Join(has, " and "))
}
