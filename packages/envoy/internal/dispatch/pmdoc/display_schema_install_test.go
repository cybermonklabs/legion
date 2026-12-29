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
	before := map[DisplayMode]json.RawMessage{}
	for _, mode := range []DisplayMode{DisplayLatest, DisplayVersion, DisplayBody} {
		before[mode] = DisplayJSON(calloutWithoutKind, mode)
	}
	installCalloutKindCreatableSince(t, 1)
	for _, mode := range []DisplayMode{DisplayLatest, DisplayVersion, DisplayBody} {
		want := encodeDisplayTree(calloutWithoutKind, mode)
		if bytes.Equal(before[mode], want) || !bytes.Contains(want, []byte(`"kind":"note"`)) {
			t.Fatalf("mode %d: the installed schema did not add the callout kind: %s", mode, want)
		}
		if got := DisplayJSON(calloutWithoutKind, mode); !bytes.Equal(got, want) {
			t.Errorf("mode %d: after the install answered %s, want %s", mode, got, want)
		}
	}
}

//nolint:paralleltest // it installs block schemas for the whole process (installStoreManifest).
func TestAnUnchangedSchemaInstallReusesEveryDisplayMode(t *testing.T) {
	installCalloutKindCreatableSince(t, 1)
	for _, mode := range []DisplayMode{DisplayLatest, DisplayVersion, DisplayBody} {
		before := DisplayJSON(calloutWithoutKind, mode)
		if err := Install(servedValueWithCalloutKindCreatableSince(t, 1)); err != nil {
			t.Fatal(err)
		}
		after := DisplayJSON(calloutWithoutKind, mode)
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
