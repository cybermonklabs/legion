//go:build testhooks

package pmdoc

import (
	"bytes"
	"encoding/json"
	"math"
	"testing"
)

const calloutWithoutKind = ":::callout{#c1}\nInside the callout.\n:::\n\nA paragraph.\n"

// keptBoundedDisplay reads markdown under the served schema within maxBytes and keeps the tree, as a
// caller does whose schema still stands at the end of its answer.
func keptBoundedDisplay(markdown string, mode DisplayMode, maxBytes int) (json.RawMessage, bool) {
	schema, sum := ServedSchema(), TextSum(markdown)
	tree, fits := DisplayJSONBoundedUnder(schema, sum, markdown, mode, maxBytes)
	if fits {
		PutStoredDisplayTreeUnder(schema, sum, mode, tree)
	}
	return tree, fits
}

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
		before[mode] = DisplayJSONWithout(calloutWithoutKind, mode, nil)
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

// The deployment baseline keeps a bounded read's tree under its legacy key, and an unchanged
// install reuses it. After a later install, a bounded read answers the installed schema's tree,
// refusing one byte short of it although the baseline's shorter tree still fits that limit.
//
//nolint:paralleltest // it installs block schemas for the whole process and replaces its display cache (useEmptyDisplayCache).
func TestABoundedDisplayReadAfterASchemaInstallAnswersTheInstalledSchemasTree(t *testing.T) {
	runsAlone(t)
	t.Cleanup(active.Load().install)
	useEmptyDisplayCache(t, 1<<20)
	uncreatable := servedValueWithCalloutKindCreatableSince(t, BuiltSchemaVersion()+1)
	if err := InstallWithBaseline(uncreatable, uncreatable); err != nil {
		t.Fatal(err)
	}
	if ServedSchema().StorageIdentity() != "" {
		t.Fatal("the deployment baseline does not keep the legacy display keys")
	}
	sum := TextSum(calloutWithoutKind)
	modes := []DisplayMode{DisplayLatest, DisplayVersion, DisplayBody}
	before := map[DisplayMode]json.RawMessage{}
	for _, mode := range modes {
		tree, fits := keptBoundedDisplay(calloutWithoutKind, mode, math.MaxInt)
		if !fits || bytes.Contains(tree, []byte(`"kind":"note"`)) {
			t.Fatalf("mode %d: the baseline answered %s, fits %v; want a callout with no kind", mode, tree, fits)
		}
		if legacy, held := displayCache().Get(displayCacheKey{sum: sum, mode: mode}); !held || &legacy[0] != &tree[0] {
			t.Fatalf("mode %d: the baseline did not keep its bounded tree under the legacy key", mode)
		}
		before[mode] = tree
	}
	builds := DisplayTreeBuilds()
	if err := InstallWithBaseline(uncreatable, uncreatable); err != nil {
		t.Fatal(err)
	}
	for _, mode := range modes {
		if again, fits := keptBoundedDisplay(calloutWithoutKind, mode, len(before[mode])); !fits || &again[0] != &before[mode][0] {
			t.Errorf("mode %d: an unchanged install did not reuse the kept bounded tree", mode)
		}
	}
	if DisplayTreeBuilds() != builds {
		t.Errorf("an unchanged install built %d bounded trees again", DisplayTreeBuilds()-builds)
	}
	if err := Install(servedValueWithCalloutKindCreatableSince(t, 1)); err != nil {
		t.Fatal(err)
	}
	if ServedSchema().StorageIdentity() == "" {
		t.Fatal("the later schema claimed the baseline's legacy display keys")
	}
	for _, mode := range modes {
		want := encodeDisplayTree(calloutWithoutKind, mode)
		if !bytes.Contains(want, []byte(`"kind":"note"`)) || len(want) <= len(before[mode]) {
			t.Fatalf("mode %d: the installed schema did not add the callout's kind: %s", mode, want)
		}
		if got, fits := keptBoundedDisplay(calloutWithoutKind, mode, len(want)-1); fits || got != nil {
			t.Errorf("mode %d: one byte short of the installed tree answered %s, fits %v", mode, got, fits)
		}
		got, fits := keptBoundedDisplay(calloutWithoutKind, mode, len(want))
		if !fits || !bytes.Equal(got, want) {
			t.Errorf("mode %d: after the install answered %s, fits %v; want %s", mode, got, fits, want)
			continue
		}
		if held, ok := HeldDisplayTreeUnder(ServedSchema(), sum, mode); !ok || &held[0] != &got[0] {
			t.Errorf("mode %d: the installed schema's bounded tree was not kept under its own key", mode)
		}
		stale, held := displayCache().Get(displayCacheKey{sum: sum, mode: mode})
		if !held || !bytes.Equal(stale, before[mode]) {
			t.Errorf("negative control, mode %d: the legacy key holds %s, want the baseline's %s", mode, stale, before[mode])
		}
		t.Logf("mode %d: installed %s; legacy key still holds %s", mode, got, stale)
	}
}

// A bounded read under a captured schema keeps nothing until its caller accepts the tree. Once
// an install overtakes that schema, a read under it answers no tree and its keep stores nothing.
//
//nolint:paralleltest // it installs block schemas for the whole process and replaces its display cache (useEmptyDisplayCache).
func TestABoundedDisplayReadUnderACapturedSchemaLeavesTheKeepToItsCaller(t *testing.T) {
	installCalloutKindCreatableSince(t, BuiltSchemaVersion()+1)
	useEmptyDisplayCache(t, 1<<20)
	captured := ServedSchema()
	sum := TextSum(calloutWithoutKind)
	modes := []DisplayMode{DisplayLatest, DisplayVersion, DisplayBody}
	made := map[DisplayMode]json.RawMessage{}
	for _, mode := range modes {
		tree, fits := DisplayJSONBoundedUnder(captured, sum, calloutWithoutKind, mode, math.MaxInt)
		if !fits || len(tree) == 0 {
			t.Fatalf("mode %d: the captured read answered %s, fits %v", mode, tree, fits)
		}
		if _, held := HeldDisplayTreeUnder(captured, sum, mode); held {
			t.Errorf("mode %d: the captured read kept its tree before its caller accepted it", mode)
		}
		PutStoredDisplayTreeUnder(captured, sum, mode, tree)
		builds := DisplayTreeBuilds()
		if again, fits := DisplayJSONBoundedUnder(captured, sum, calloutWithoutKind, mode, len(tree)); !fits || &again[0] != &tree[0] || DisplayTreeBuilds() != builds {
			t.Errorf("mode %d: the accepted tree was not reused under its schema", mode)
		}
		made[mode] = tree
	}
	installCalloutKindCreatableSince(t, 1)
	for _, mode := range modes {
		if tree, fits := DisplayJSONBoundedUnder(captured, sum, calloutWithoutKind, mode, math.MaxInt); fits || tree != nil {
			t.Errorf("mode %d: a read under the overtaken schema answered %s, fits %v", mode, tree, fits)
		}
		PutStoredDisplayTreeUnder(captured, sum, mode, made[mode])
		if held, ok := HeldDisplayTreeUnder(ServedSchema(), sum, mode); ok {
			t.Errorf("mode %d: the overtaken schema's keep reached the installed schema: %s", mode, held)
		}
		current, fits := DisplayJSONBoundedUnder(ServedSchema(), sum, calloutWithoutKind, mode, math.MaxInt)
		if !fits || bytes.Equal(current, made[mode]) || !bytes.Contains(current, []byte(`"kind":"note"`)) {
			t.Errorf("mode %d: the installed schema's read answered %s, fits %v", mode, current, fits)
		}
	}
}
