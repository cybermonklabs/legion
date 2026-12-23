package api

import (
	"encoding/json"
	"strings"
)

// decodeTriState returns (nil, false, nil) for an absent field. For JSON null, it returns
// the result of null (nil if no function was supplied), true, and no error. Otherwise it
// returns the parser's value or error with provided set to true, discarding any refused value.
func decodeTriState[T any](raw json.RawMessage, null func() *T, parse func(json.RawMessage) (*T, error)) (*T, bool, error) {
	if len(raw) == 0 {
		return nil, false, nil
	}
	if strings.TrimSpace(string(raw)) == "null" {
		if null == nil {
			return nil, true, nil
		}
		return null(), true, nil
	}
	value, err := parse(raw)
	if err != nil {
		return nil, true, err
	}
	return value, true, nil
}
