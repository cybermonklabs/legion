package pmdoc

import (
	"encoding/json"
	"testing"
)

// manifestAheadForTest is storeManifestAhead encoded: the embedded manifest at the version after
// it, with change applied, as UseManifestForTest takes it.
func manifestAheadForTest(t *testing.T, change func(value *BlockSchema, ahead int)) []byte {
	t.Helper()
	encoded, err := json.Marshal(storeManifestAhead(t, change))
	if err != nil {
		t.Fatalf("encode the manifest of the version after this one: %v", err)
	}
	return encoded
}
