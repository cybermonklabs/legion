package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// derivedPairs are the provisional mix's eight derived pairs, which the corpus derives whether or
// not the recorded directory holds a file of the pair's name.
var derivedPairs = []pairKey{
	{"github", "workflow_run", "in_progress"},
	{"github", "pull_request", "edited"},
	{"github", "pull_request", "dequeued"},
	{"github", "pull_request", "enqueued"},
	{"github", "merge_group", "destroyed"},
	{"github", "pull_request_review", "edited"},
	{"github", "pull_request_review", "dismissed"},
	{"github", "issues", "closed"},
}

func findDerivation(t *testing.T, event, action string) derivation {
	t.Helper()
	d, ok := findDerivationOf(event, action)
	if !ok {
		t.Fatalf("no derivation of %s %s", event, action)
	}
	return d
}

// A derived payload with a field its schema requires left out is refused, naming the field and
// the schema, and so is a derivation whose event and action have no schema at the pinned commit;
// the derivation as committed passes.
func TestADerivedPayloadThatFailsItsSchemaIsRefused(t *testing.T) {
	t.Parallel()
	schemas, err := loadSchemas(schemasDir)
	if err != nil {
		t.Fatal(err)
	}
	edited := findDerivation(t, "pull_request", "edited")
	if _, err := derivePayload(edited, recordedDir, schemas); err != nil {
		t.Fatalf("the committed derivation of pull_request edited: %v", err)
	}
	withoutChanges := edited
	withoutChanges.Add = slices.DeleteFunc(slices.Clone(edited.Add), func(f field) bool { return f.Path == "changes" })
	if len(withoutChanges.Add) == len(edited.Add) {
		t.Fatal("the derivation of pull_request edited adds no changes field to leave out")
	}
	_, err = derivePayload(withoutChanges, recordedDir, schemas)
	if err == nil || !strings.Contains(err.Error(), "'changes'") || !strings.Contains(err.Error(), "pull_request/edited.schema.json") {
		t.Errorf("pull_request edited without changes: err = %v, want a refusal naming 'changes' and pull_request/edited.schema.json", err)
	}

	noSchema := derivation{Event: "issues", Action: "status_changed", From: "issues-edited.json"}
	_, err = derivePayload(noSchema, recordedDir, schemas)
	if err == nil || !strings.Contains(err.Error(), "issues/status_changed.schema.json") || !strings.Contains(err.Error(), octokitCommit) {
		t.Errorf("issues status_changed: err = %v, want a refusal naming the schema it lacks and the pinned commit", err)
	}
}

// The manifest names each derived payload of the mix as derived, with the file it came from,
// the fields added, changed and removed, and the schema it passed; the corpus holds it, with
// the sha256 the manifest gives, and it passes that schema, also where the recorded directory
// holds a file of its pair's name. A pair with no derivation is named by its recorded payload.
func TestTheManifestNamesEachDerivedPayload(t *testing.T) {
	t.Parallel()
	dir := sharedCorpus(t)
	m := readManifest(t, dir)
	schemas, err := loadSchemas(schemasDir)
	if err != nil {
		t.Fatal(err)
	}
	byPair := map[pairKey]manifestPayload{}
	for _, p := range m.Payloads {
		byPair[pairKey{p.Route, p.Event, p.Action}] = p
	}
	var derived []pairKey
	for key, p := range byPair {
		if p.Derived == nil {
			if key.Route == "github" {
				if _, err := os.Stat(filepath.Join(recordedDir, p.File)); err != nil || p.File != recordedName(key.Event, key.Action) {
					t.Errorf("%s: names the recorded payload %q (stat: %v)", key, p.File, err)
				}
			}
			continue
		}
		derived = append(derived, key)
		d := findDerivation(t, key.Event, key.Action)
		got := p.Derived
		if got.From != d.From || got.Schema != schemaPath(key.Event, key.Action) ||
			!slices.Equal(got.FieldsAdded, fieldPaths(d.Add)) || !slices.Equal(got.FieldsChanged, append([]string{"action"}, fieldPaths(d.Set)...)) || !slices.Equal(got.FieldsRemoved, d.Remove) {
			t.Errorf("%s: the manifest names %+v, want from %s with the fields of %+v", key, *got, d.From, d)
		}
		if got.FromSHA256 != fileSHA256(t, filepath.Join(recordedDir, d.From)) {
			t.Errorf("%s: the source's sha256 %s is not %s's", key, got.FromSHA256, d.From)
		}
		path := filepath.Join(dir, filepath.FromSlash(p.File))
		if fileSHA256(t, path) != p.SHA256 {
			t.Errorf("%s: %s does not have the sha256 the manifest gives", key, p.File)
		}
		body, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := schemas.validate(key.Event, key.Action, body); err != nil {
			t.Errorf("%s: the corpus's derived payload fails its schema: %v", key, err)
		}
	}
	slices.SortFunc(derived, comparePairs)
	want := slices.SortedFunc(slices.Values(derivedPairs), comparePairs)
	if !slices.Equal(derived, want) {
		t.Errorf("the manifest names %v as derived, want %v", derived, want)
	}
}

// A missing local schema is not evidence that the pinned upstream commit lacks it.
func TestThePinnedInventoryDistinguishesMissingAndUnvendoredSchemas(t *testing.T) {
	t.Parallel()
	if got := sha256Hex([]byte(upstreamInventory)); got != "31289a12332a7b25d28b661cef283d2d2277c36414a7535e79ce2af3de615ccb" {
		t.Fatalf("inventory sha256 %s differs from the complete pinned-tree extraction", got)
	}
	count := 0
	for _, names := range upstreamSchemas {
		count += len(names)
	}
	if count != 291 || !hasUpstreamSchema("push", "none") || !hasUpstreamSchema("workflow_job", "completed") ||
		hasUpstreamSchema("issues", "status_changed") {
		t.Fatalf("pinned inventory: %d schemas, push %v, workflow_job completed %v, issues status_changed %v",
			count, hasUpstreamSchema("push", "none"), hasUpstreamSchema("workflow_job", "completed"), hasUpstreamSchema("issues", "status_changed"))
	}
	if _, err := os.Stat(filepath.Join(schemasDir, "api.github.com", "workflow_job", "completed.schema.json")); !os.IsNotExist(err) {
		t.Fatalf("workflow_job completed must exercise an unvendored upstream schema, stat: %v", err)
	}
	schemas, err := loadSchemas(schemasDir)
	if err != nil {
		t.Fatal(err)
	}
	err = schemas.validate("workflow_job", "completed", []byte(`{}`))
	if err == nil || !strings.Contains(err.Error(), "exists at "+octokitCommit) ||
		!strings.Contains(err.Error(), "not vendored") || strings.Contains(err.Error(), "holds no schema") {
		t.Errorf("unvendored workflow_job schema: %v, want exists upstream but not vendored", err)
	}
	err = schemas.validate("issues", "status_changed", []byte(`{}`))
	if err == nil || !strings.Contains(err.Error(), "holds no schema") ||
		!strings.Contains(err.Error(), "issues/status_changed.schema.json") || !strings.Contains(err.Error(), octokitCommit) {
		t.Errorf("absent upstream issues schema: %v", err)
	}
}
