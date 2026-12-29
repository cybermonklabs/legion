package pmdoc

import (
	"encoding/json"
	"errors"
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

// Two installs of one schema's content give it one Digest, though the second serves a new
// manifest with another serial, and a schema of other content has another Digest.
//
//nolint:paralleltest // it installs block schemas for the whole process (installStoreManifest).
func TestASchemasDigestNamesItsContent(t *testing.T) {
	first := servedValueWithCalloutKindCreatableSince(t, BuiltSchemaVersion()+1)
	second := servedValueWithCalloutKindCreatableSince(t, 1)
	if err := installStoreManifest(t, first); err != nil {
		t.Fatal(err)
	}
	a := ServedSchema()
	if err := Install(second); err != nil {
		t.Fatal(err)
	}
	b := ServedSchema()
	if err := Install(first); err != nil {
		t.Fatal(err)
	}
	again := ServedSchema()
	if a.Digest() == "" || a.Digest() == b.Digest() {
		t.Errorf("schemas of two contents have digests %q and %q, want two digests", a.Digest(), b.Digest())
	}
	if again.Digest() != a.Digest() || again.Serial() == a.Serial() {
		t.Errorf("the second install of one content has digest %q and serial %d, want the first's digest %q under a new serial than %d", again.Digest(), again.Serial(), a.Digest(), a.Serial())
	}
}

// UnderOneSchema runs work once more where an install landed during it, answers what the second
// run made with the schema it ran under, and answers ErrSchemaChangedTwice where a second install
// landed during that run.
//
//nolint:paralleltest // it installs block schemas for the whole process (installStoreManifest).
func TestUnderOneSchemaRunsWorkOnceMoreAfterAnInstall(t *testing.T) {
	first := servedValueWithCalloutKindCreatableSince(t, BuiltSchemaVersion()+1)
	second := servedValueWithCalloutKindCreatableSince(t, 1)
	if err := installStoreManifest(t, first); err != nil {
		t.Fatal(err)
	}
	runs := 0
	made, schema, err := UnderOneSchema(func(Schema) (int, error) {
		runs++
		if runs == 1 {
			if err := Install(second); err != nil {
				t.Fatal(err)
			}
		}
		return runs, nil
	})
	if err != nil || runs != 2 || made != 2 || schema != ServedSchema() {
		t.Errorf("work an install overtook once ran %d times and answered %d under the served schema %t, %v; want a second run's answer under it", runs, made, schema == ServedSchema(), err)
	}
	runs = 0
	_, _, err = UnderOneSchema(func(Schema) (int, error) {
		runs++
		value := first
		if runs == 2 {
			value = second
		}
		if err := Install(value); err != nil {
			t.Fatal(err)
		}
		return runs, nil
	})
	if !errors.Is(err, ErrSchemaChangedTwice) || runs != 2 {
		t.Errorf("work two installs overtook ran %d times and answered %v, want two runs and %v", runs, err, ErrSchemaChangedTwice)
	}
}
