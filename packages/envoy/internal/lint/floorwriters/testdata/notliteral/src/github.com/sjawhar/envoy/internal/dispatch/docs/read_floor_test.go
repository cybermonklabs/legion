package docs

import "testing"

func writers() map[string]string {
	return map[string]string{"AppendUpdateTx": "a server write's update"}
}

var historyWriters = writers() // want `^floorwriters: historyWriters is no composite literal, so the rule cannot read the writers of a document's history it names$`

func TestAWrite(t *testing.T) {
	var store VersionedStore
	if store != nil && len(historyWriters) > 0 {
		t.Fatal(plantedWrite(store))
	}
}
