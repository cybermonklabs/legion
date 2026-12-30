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

func servedValueWithCalloutKindDefault(t *testing.T, value any) BlockSchema {
	t.Helper()
	var schema BlockSchema
	if err := json.Unmarshal(SchemaJSON(), &schema); err != nil {
		t.Fatalf("decode the served manifest: %v", err)
	}
	changeManifestAttribute(t, &schema, "callout", "kind", func(attr *BlockAttributeSchema) {
		attr.Default = value
	})
	return schema
}

// A schema's defaults are kept through an install that adds one, and not through one that moves or
// withdraws one, a default that an install between the two added included.
//
//nolint:paralleltest // it installs block schemas for the whole process (installStoreManifest).
func TestKeptDefaultsSinceFollowsEachInstall(t *testing.T) {
	if err := installStoreManifest(t, servedValueWithCalloutKindDefault(t, nil)); err != nil {
		t.Fatal(err)
	}
	served := map[string]Schema{"no default": ServedSchema()}
	for _, step := range []struct {
		name  string
		value func() BlockSchema
		kept  map[string]bool
	}{
		{"note", func() BlockSchema { return servedValueWithCalloutKindDefault(t, "note") },
			map[string]bool{"no default": true}},
		{"warning", func() BlockSchema { return servedValueWithCalloutKindDefault(t, "warning") },
			map[string]bool{"no default": false, "note": false}},
		{"not creatable", func() BlockSchema { return servedValueWithCalloutKindCreatableSince(t, BuiltSchemaVersion()+1) },
			map[string]bool{"note": false, "warning": false}},
		{"creatable again", func() BlockSchema { return servedValueWithCalloutKindCreatableSince(t, 1) },
			map[string]bool{"warning": false, "not creatable": true}},
		{"no default again", func() BlockSchema { return servedValueWithCalloutKindDefault(t, nil) },
			map[string]bool{"not creatable": false, "creatable again": false}},
	} {
		if err := Install(step.value()); err != nil {
			t.Fatalf("install %q: %v", step.name, err)
		}
		served[step.name] = ServedSchema()
		if !KeptDefaultsSince(ServedSchema()) {
			t.Errorf("after the install of %q the served schema's own defaults are not kept", step.name)
		}
		for earlier, want := range step.kept {
			if got := KeptDefaultsSince(served[earlier]); got != want {
				t.Errorf("after the install of %q the defaults since %q are kept: %t, want %t", step.name, earlier, got, want)
			}
		}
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
