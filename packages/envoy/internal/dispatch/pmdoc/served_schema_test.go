package pmdoc

import (
	"context"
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

// UnderOneSchema runs work again as often as an install lands during it, and answers what the
// run that no install overtook made, with the schema of that run. Nothing that an overtaken run
// answers escapes, its error included.
//
//nolint:paralleltest // it installs block schemas for the whole process (installStoreManifest).
func TestUnderOneSchemaRunsWorkUntilNoInstallOvertakesIt(t *testing.T) {
	spellings := [2]BlockSchema{
		servedValueWithCalloutKindCreatableSince(t, BuiltSchemaVersion()+1),
		servedValueWithCalloutKindCreatableSince(t, 1),
	}
	if err := installStoreManifest(t, spellings[0]); err != nil {
		t.Fatal(err)
	}
	landed := 0
	for _, installs := range []int{0, 1, 2, 5} {
		runs := 0
		var ran Schema
		made, schema, err := UnderOneSchema(t.Context(), func(under Schema) (int, error) {
			runs++
			ran = under
			if runs > installs {
				return runs, nil
			}
			landed++
			if err := Install(spellings[landed%2]); err != nil {
				t.Fatal(err)
			}
			return runs, errors.New("refused under a schema the process no longer serves")
		})
		if err != nil || runs != installs+1 || made != runs || schema != ran || schema != ServedSchema() {
			t.Errorf("work %d installs overtook ran %d times and answered %d (%v), under its last run's schema %t and the served one %t; want %d runs and the last one's answer under both",
				installs, runs, made, err, schema == ran, schema == ServedSchema(), installs+1)
		}
	}
}

// Once its caller's context has ended, work that an install overtakes answers the context's
// error and does not run again; work that no install overtakes keeps its own answer.
//
//nolint:paralleltest // it installs block schemas for the whole process (installStoreManifest).
func TestUnderOneSchemaEndsAnOvertakenRunWithItsCaller(t *testing.T) {
	first := servedValueWithCalloutKindCreatableSince(t, BuiltSchemaVersion()+1)
	second := servedValueWithCalloutKindCreatableSince(t, 1)
	if err := installStoreManifest(t, first); err != nil {
		t.Fatal(err)
	}
	for _, overtaken := range []bool{false, true} {
		ctx, cancel := context.WithCancel(t.Context())
		runs := 0
		made, _, err := UnderOneSchema(ctx, func(Schema) (int, error) {
			runs++
			if overtaken && runs == 1 {
				if err := Install(second); err != nil {
					t.Fatal(err)
				}
			}
			cancel()
			return runs, nil
		})
		cancel()
		switch {
		case overtaken && (!errors.Is(err, context.Canceled) || made != 0 || runs != 1):
			t.Errorf("overtaken work whose caller ended ran %d times and answered %d, %v; want one run and %v", runs, made, err, context.Canceled)
		case !overtaken && (err != nil || made != 1 || runs != 1):
			t.Errorf("undisturbed work whose caller ended ran %d times and answered %d, %v; want its one run's answer", runs, made, err)
		}
	}
}

// A document whose callout names no kind declares the version of the kind that the writer writes for
// it, since its text holds it. A client reads the live document, which holds no kind, without it.
//
//nolint:paralleltest // it installs block schemas for the whole process (installStoreManifest).
func TestDocumentSinceCountsTheDefaultThatTheWriterWrites(t *testing.T) {
	version := SchemaVersion()
	bare := &Node{Type: "doc", Children: []*Node{{Type: "callout", Children: []*Node{{Type: "paragraph"}}}}}
	for _, test := range []struct {
		name     string
		fallback any
		counts   bool
	}{
		{name: "the writer writes a default kind", fallback: "note", counts: true},
		{name: "the callout has no default kind"},
	} {
		t.Run(test.name, func(t *testing.T) {
			var value BlockSchema
			if err := json.Unmarshal(SchemaJSON(), &value); err != nil {
				t.Fatalf("decode the served manifest: %v", err)
			}
			changeManifestAttribute(t, &value, "callout", "kind", func(attr *BlockAttributeSchema) {
				attr.Since, attr.CreatableSince, attr.Default = version, version, test.fallback
			})
			if err := installStoreManifest(t, value); err != nil {
				t.Fatal(err)
			}
			if got := DocumentSince(bare); (got == version) != test.counts {
				t.Errorf("DocumentSince(a callout without a kind) = %d; the kind is of version %d and counts: %t", got, version, test.counts)
			}
			if got := LiveDocumentSince(bare); got == version {
				t.Errorf("LiveDocumentSince(a callout without a kind) = %d, but the live document holds no kind", got)
			}
		})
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
			if served := encoded(t, servedManifest().schema); served != encoded(t, want) {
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
