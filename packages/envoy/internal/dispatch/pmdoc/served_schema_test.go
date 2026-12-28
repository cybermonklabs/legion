package pmdoc

import (
	"encoding/json"
	"testing"
)

func servedValueWithCalloutKindCreatableSince(t *testing.T, since int) BlockSchema {
	t.Helper()
	var value BlockSchema
	if err := json.Unmarshal(SchemaJSON(), &value); err != nil {
		t.Fatalf("decode the served manifest: %v", err)
	}
	changeManifestAttribute(t, &value, "callout", "kind", func(attr *BlockAttributeSchema) {
		attr.CreatableSince = since
	})
	return value
}

// An install of the schema the process serves keeps the served manifest, and an install of any
// other schema serves a new one with a higher serial, the schema served two installs before
// included: no install serves a manifest the process served before.
func TestAnInstallServesANewSchemaUnlessItsContentIsTheServedOnes(t *testing.T) {
	first := servedValueWithCalloutKindCreatableSince(t, BuiltSchemaVersion()+1)
	second := servedValueWithCalloutKindCreatableSince(t, 1)
	if err := installStoreManifest(t, first); err != nil {
		t.Fatal(err)
	}
	a := ServedSchema()
	if err := Install(first); err != nil {
		t.Fatal(err)
	}
	if again := ServedSchema(); again != a {
		t.Errorf("an install of the served schema served serial %d, want the served one, serial %d", again.Serial(), a.Serial())
	}
	if err := Install(second); err != nil {
		t.Fatal(err)
	}
	b := ServedSchema()
	if err := Install(first); err != nil {
		t.Fatal(err)
	}
	c := ServedSchema()
	if b == a || c == a || c == b {
		t.Fatalf("installs of A, B and A again served serials %d, %d and %d, want three schemas", a.Serial(), b.Serial(), c.Serial())
	}
	if !(a.Serial() < b.Serial() && b.Serial() < c.Serial()) {
		t.Errorf("installs of A, B and A again served serials %d, %d and %d, want each above the one before", a.Serial(), b.Serial(), c.Serial())
	}
}
