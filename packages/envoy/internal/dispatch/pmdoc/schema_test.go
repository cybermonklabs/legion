//go:build testhooks

package pmdoc

import (
	"encoding/json"
	"testing"
)

func manifestAheadForTest(t *testing.T, change func(value *BlockSchema, ahead int)) []byte {
	t.Helper()
	encoded, err := json.Marshal(storeManifestAhead(t, change))
	if err != nil {
		t.Fatalf("encode the manifest of the version after this one: %v", err)
	}
	return encoded
}
