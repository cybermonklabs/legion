//go:build testhooks

package apitest

import (
	"encoding/json"
	"testing"
)

func MarshalRead(t *testing.T, read any) json.RawMessage {
	t.Helper()
	encoded, err := json.Marshal(read)
	if err != nil {
		t.Fatalf("encode a shaped read: %v", err)
	}
	return encoded
}
