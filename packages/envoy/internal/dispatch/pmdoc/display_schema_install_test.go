//go:build testhooks

package pmdoc

import (
	"bytes"
	"encoding/json"
	"testing"
)

const calloutWithoutKind = ":::callout{#c1}\nInside the callout.\n:::\n\nA paragraph.\n"

func installCalloutKindCreatableSince(t *testing.T, since int) {
	t.Helper()
	if err := installStoreManifest(t, servedValueWithCalloutKindCreatableSince(t, since)); err != nil {
		t.Fatalf("install callout's kind creatable from %d: %v", since, err)
	}
}

//nolint:paralleltest // it installs block schemas for the whole process (installStoreManifest).
func TestADisplayReadAfterASchemaInstallAnswersTheInstalledSchemasTree(t *testing.T) {
	installCalloutKindCreatableSince(t, BuiltSchemaVersion()+1)
	before, bounded := map[DisplayMode]json.RawMessage{}, map[DisplayMode]json.RawMessage{}
	for _, mode := range []DisplayMode{DisplayLatest, DisplayVersion, DisplayBody} {
		before[mode] = DisplayJSONWithout(calloutWithoutKind, mode, nil)
		bounded[mode], _ = DisplayJSONBounded(calloutWithoutKind, mode, 1<<20)
	}
	installCalloutKindCreatableSince(t, 1)
	for _, mode := range []DisplayMode{DisplayLatest, DisplayVersion, DisplayBody} {
		want := encodeDisplayTree(calloutWithoutKind, mode)
		if bytes.Equal(before[mode], want) || !bytes.Contains(want, []byte(`"kind":"note"`)) {
			t.Fatalf("mode %d: the installed schema did not add the callout kind: %s", mode, want)
		}
		if got := DisplayJSONWithout(calloutWithoutKind, mode, nil); !bytes.Equal(got, want) {
			t.Errorf("mode %d: after the install answered %s, want %s", mode, got, want)
		}
		if got, fits := DisplayJSONBounded(calloutWithoutKind, mode, 1<<20); !fits || !bytes.Equal(got, want) || bytes.Equal(bounded[mode], want) {
			t.Errorf("mode %d: a bounded read after the install answered %s (fits %t), want %s", mode, got, fits, want)
		}
	}
}

//nolint:paralleltest // it installs block schemas for the whole process (installStoreManifest).
func TestAnUnchangedSchemaInstallReusesEveryDisplayMode(t *testing.T) {
	installCalloutKindCreatableSince(t, 1)
	for _, mode := range []DisplayMode{DisplayLatest, DisplayVersion, DisplayBody} {
		before := DisplayJSONWithout(calloutWithoutKind, mode, nil)
		if err := Install(servedValueWithCalloutKindCreatableSince(t, 1)); err != nil {
			t.Fatal(err)
		}
		after := DisplayJSONWithout(calloutWithoutKind, mode, nil)
		if len(after) == 0 || &before[0] != &after[0] {
			t.Errorf("mode %d: an unchanged install rebuilt the cached tree", mode)
		}
	}
}

func TestTheEffectiveSchemaDigestIgnoresJSONFormatting(t *testing.T) {
	t.Parallel()
	var value BlockSchema
	if err := json.Unmarshal(blockSchemaJSON, &value); err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	compact, err := compileManifest(encoded)
	if err != nil {
		t.Fatal(err)
	}
	if compact.digest != embedded.digest {
		t.Fatalf("the embedded schema and its compact encoding have different effective digests: %s, %s", embedded.digest, compact.digest)
	}
}

func TestEffectiveSchemaIdentityPreservesSpellingOrderAndDefaults(t *testing.T) {
	t.Parallel()
	compile := func(value BlockSchema) string {
		t.Helper()
		encoded, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		manifest, err := compileManifest(encoded)
		if err != nil {
			t.Fatal(err)
		}
		return manifest.digest
	}
	var value BlockSchema
	if err := json.Unmarshal(blockSchemaJSON, &value); err != nil {
		t.Fatal(err)
	}
	before := compile(value)
	for index := range value.Types {
		if value.Types[index].Name != "callout" {
			continue
		}
		attributes := value.Types[index].Attributes
		shown := true
		attributes[0].Markdown = &shown
		if compile(value) != before {
			t.Fatal("an explicit markdown=true changed the effective identity of its omitted default")
		}
		attributes[0].Markdown = nil
		attributes[0], attributes[1] = attributes[1], attributes[0]
		if compile(value) == before {
			t.Fatal("reordering rendered attributes kept the effective schema identity")
		}
		attributes[0], attributes[1] = attributes[1], attributes[0]
		for attribute := range attributes {
			if attributes[attribute].Name == "kind" {
				attributes[attribute].Default = "warning"
			}
		}
		if compile(value) == before {
			t.Fatal("changing a rendered default kept the effective schema identity")
		}
		return
	}
	t.Fatal("the fixture has no callout type")
}

// Once an install overtakes a captured schema, a read under it answers no tree and its keep stores
// nothing.
//
//nolint:paralleltest // it installs block schemas for the whole process and replaces its display cache (useEmptyDisplayCache).
func TestADisplayReadUnderACapturedSchemaLeavesTheKeepToItsCaller(t *testing.T) {
	installCalloutKindCreatableSince(t, BuiltSchemaVersion()+1)
	useEmptyDisplayCache(t, 1<<20)
	captured := ServedSchema()
	sum := TextSum(calloutWithoutKind)
	modes := []DisplayMode{DisplayLatest, DisplayVersion, DisplayBody}
	made := map[DisplayMode]json.RawMessage{}
	for _, mode := range modes {
		made[mode] = DisplayJSONUnder(captured, sum, calloutWithoutKind, mode)
		if _, held := HeldDisplayTreeUnder(captured, sum, mode); held || len(made[mode]) == 0 {
			t.Fatalf("mode %d: the captured read answered %s and kept it: %t", mode, made[mode], held)
		}
		PutStoredDisplayTreeUnder(captured, sum, mode, made[mode])
		if again := DisplayJSONUnder(captured, sum, calloutWithoutKind, mode); len(again) == 0 || &again[0] != &made[mode][0] {
			t.Errorf("mode %d: the accepted tree was not reused under its schema", mode)
		}
	}
	installCalloutKindCreatableSince(t, 1)
	for _, mode := range modes {
		if tree := DisplayJSONUnder(captured, sum, calloutWithoutKind, mode); tree != nil {
			t.Errorf("mode %d: a read under the overtaken schema answered %s", mode, tree)
		}
		PutStoredDisplayTreeUnder(captured, sum, mode, made[mode])
		if held, ok := HeldDisplayTreeUnder(ServedSchema(), sum, mode); ok {
			t.Errorf("mode %d: the overtaken schema's keep reached the installed schema: %s", mode, held)
		}
		if current := DisplayJSONUnder(ServedSchema(), sum, calloutWithoutKind, mode); !bytes.Contains(current, []byte(`"kind":"note"`)) {
			t.Errorf("mode %d: the installed schema's read answered %s", mode, current)
		}
	}
}
