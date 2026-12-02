// Package keyordertest reads the order a JSON value lists its keys in, for the tests in
// internal/dispatch/api and internal/dispatch/outbox that hold a read about a session its reader
// may not learn of to list its keys as the same read about a session id that does not exist
// does. It is an ordinary package rather than a _test.go file because Go cannot share test-only
// code across packages (see internal/ordertest).
package keyordertest

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

// Of is every key of raw, one JSON value, in the order raw lists it, nested keys included: each
// object as {key,key{...},...} and each array as [...], with no scalar, so two values read the
// same exactly where they list their keys alike at every depth.
func Of(t testing.TB, raw json.RawMessage) string {
	t.Helper()
	raw = bytes.TrimSpace(raw)
	switch {
	case len(raw) > 0 && raw[0] == '[':
		var items []json.RawMessage
		if err := json.Unmarshal(raw, &items); err != nil {
			t.Fatalf("decode %s: %v", raw, err)
		}
		orders := make([]string, len(items))
		for index, item := range items {
			orders[index] = Of(t, item)
		}
		return "[" + strings.Join(orders, ",") + "]"
	case len(raw) > 0 && raw[0] == '{':
		decoder := json.NewDecoder(bytes.NewReader(raw))
		if _, err := decoder.Token(); err != nil {
			t.Fatalf("decode %s: %v", raw, err)
		}
		keys := []string{}
		for decoder.More() {
			key, err := decoder.Token()
			var value json.RawMessage
			if err == nil {
				err = decoder.Decode(&value)
			}
			if err != nil {
				t.Fatalf("decode %s: %v", raw, err)
			}
			keys = append(keys, fmt.Sprint(key)+Of(t, value))
		}
		return "{" + strings.Join(keys, ",") + "}"
	}
	return ""
}
