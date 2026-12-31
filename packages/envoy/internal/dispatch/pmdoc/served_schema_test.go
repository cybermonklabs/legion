package pmdoc

import (
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"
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

// A build creates an element from the later of two versions: the one that the store gives and the
// one that this build's manifest gives. A store that gives an earlier one opens no creation, so a
// migration leaves alone each number that a running build serves, and a store that gives a later
// one still puts the creation off.
func TestAnElementIsCreatedFromTheLaterOfTheStoresVersionAndThisBuilds(t *testing.T) {
	built := BuiltSchemaVersion()
	own := func(_, own int) int { return own }
	later := func(int, int) int { return built + 2 }
	creating := func(t *testing.T, creatableSince func(since, own int) int) BlockSchema {
		t.Helper()
		var value BlockSchema
		if err := json.Unmarshal(blockSchemaJSON, &value); err != nil {
			t.Fatalf("decode the embedded manifest: %v", err)
		}
		normalizeVersions(&value)
		for index := range value.Types {
			typ := &value.Types[index]
			typ.CreatableSince = creatableSince(typ.Since, typ.CreatableSince)
			for index := range typ.Attributes {
				attr := &typ.Attributes[index]
				attr.CreatableSince = creatableSince(attr.Since, attr.CreatableSince)
				if attr.IssueTreeCreatableSince > 0 {
					attr.IssueTreeCreatableSince = creatableSince(1, attr.IssueTreeCreatableSince)
				}
				for choice, versions := range attr.ChoiceVersions {
					versions.CreatableSince = creatableSince(versions.Since, versions.CreatableSince)
					attr.ChoiceVersions[choice] = versions
				}
			}
		}
		return value
	}
	encoded := func(t *testing.T, value BlockSchema) string {
		t.Helper()
		text, err := json.Marshal(value)
		if err != nil {
			t.Fatalf("encode a block schema: %v", err)
		}
		return string(text)
	}
	for _, row := range []struct {
		name         string
		stored, want func(since, own int) int
	}{
		{"the store creates each element as soon as it is read", func(since, _ int) int { return since }, own},
		{"the store creates each element from this build's version", own, own},
		{"the store creates each element from a later version", later, later},
	} {
		t.Run(row.name, func(t *testing.T) {
			stored := creating(t, row.stored)
			before := encoded(t, stored)
			if err := installStoreManifest(t, stored); err != nil {
				t.Fatalf("install the store's schema: %v", err)
			}
			if after := encoded(t, stored); after != before {
				t.Errorf("the install changed its caller's value to\n%s\nfrom\n%s", after, before)
			}
			want := creating(t, row.want)
			if served := encoded(t, active.Load().schema); served != encoded(t, want) {
				t.Errorf("the installed schema is\n%s\nwant\n%s", served, encoded(t, want))
			}
			for _, typ := range want.Types {
				created := typ.CreatableSince <= built
				if got := creatable(Element{Kind: TypedBlockElement, Name: typ.Name}); got != created {
					t.Errorf("typed block %s is creatable: %t, want %t", typ.Name, got, created)
				}
				if !created && len(typ.Parents) == 0 {
					if _, err := ParseForWrite(":::"+typ.Name+"{#staged}\nBody.\n:::\n", nil); !errors.Is(err, ErrSchema) || !strings.Contains(err.Error(), "but cannot write it yet") {
						t.Errorf("a write that makes the staged typed block %s = %v, want it refused", typ.Name, err)
					}
				}
				for _, attr := range typ.Attributes {
					element := Element{Kind: AttributeElement, Block: typ.Name, Name: attr.Name}
					if got, want := creatable(element), attr.CreatableSince <= built; got != want {
						t.Errorf("%s is creatable: %t, want %t", element, got, want)
					}
					if attr.IssueTreeCreatableSince > 0 {
						if got, want := CanIntroduceQualifiedPlanNeed(), attr.IssueTreeCreatableSince <= built; got != want {
							t.Errorf("a need into another issue can be introduced: %t, want %t", got, want)
						}
					}
				}
			}
		})
	}
}

func TestAnEnumsChoiceIsCreatedFromTheLaterOfTheStoresVersionAndThisBuilds(t *testing.T) {
	t.Parallel()
	own := BlockAttributeSchema{Choices: []string{"low", "high"}, ChoiceVersions: map[string]BlockElementVersions{"high": {Since: 3, CreatableSince: 5}}}
	for _, row := range []struct {
		name         string
		stored, want map[string]BlockElementVersions
	}{
		{"the store gives no choice a version", nil, map[string]BlockElementVersions{"high": {CreatableSince: 5}}},
		{"the store creates the choice as soon as it is read", map[string]BlockElementVersions{"high": {Since: 3, CreatableSince: 3}}, map[string]BlockElementVersions{"high": {Since: 3, CreatableSince: 5}}},
		{"the store creates the choice from this build's version", map[string]BlockElementVersions{"high": {Since: 3, CreatableSince: 5}}, map[string]BlockElementVersions{"high": {Since: 3, CreatableSince: 5}}},
		{"the store creates the choice from a later version", map[string]BlockElementVersions{"high": {Since: 3, CreatableSince: 7}}, map[string]BlockElementVersions{"high": {Since: 3, CreatableSince: 7}}},
		{"the store has a choice that this build does not declare", map[string]BlockElementVersions{"high": {Since: 3, CreatableSince: 5}, "newest": {Since: 6, CreatableSince: 7}}, map[string]BlockElementVersions{"high": {Since: 3, CreatableSince: 5}, "newest": {Since: 6, CreatableSince: 7}}},
	} {
		t.Run(row.name, func(t *testing.T) {
			choices := append(slices.Clone(own.Choices), slices.Sorted(maps.Keys(row.stored))...)
			before := maps.Clone(row.stored)
			served := BlockAttributeSchema{Choices: slices.Compact(slices.Sorted(slices.Values(choices))), ChoiceVersions: row.stored}
			holdBackAttribute(&served, own)
			if !maps.Equal(served.ChoiceVersions, row.want) {
				t.Errorf("the choices are created from %+v, want %+v", served.ChoiceVersions, row.want)
			}
			if !maps.Equal(row.stored, before) {
				t.Errorf("the store's own versions changed to %+v from %+v", row.stored, before)
			}
		})
	}
}
