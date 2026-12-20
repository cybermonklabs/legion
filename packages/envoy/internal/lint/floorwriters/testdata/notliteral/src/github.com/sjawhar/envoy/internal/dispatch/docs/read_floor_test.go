package docs

import "testing"

func writers() map[string]string {
	return map[string]string{"AppendUpdateTx": "a server write's update"}
}

var historyWriters = writers()

func TestAWrite(t *testing.T) {
	var store VersionedStore
	if store != nil && len(historyWriters) > 0 {
		t.Fatal(plantedWrite(store))
	}
}
