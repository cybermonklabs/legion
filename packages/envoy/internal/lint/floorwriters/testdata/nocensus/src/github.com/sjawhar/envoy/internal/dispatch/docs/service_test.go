package docs

import "testing"

func TestAWrite(t *testing.T) {
	var store VersionedStore
	if store != nil {
		t.Fatal(plantedWrite(store))
	}
}
