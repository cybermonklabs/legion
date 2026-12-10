package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/santhosh-tekuri/jsonschema/v6"
)

// The module's own uri-template check, on as draft-07 has it, refuses a URL template GitHub
// sends: the following_url of a recorded payload's sender, against the property of
// common/user.schema.json that declares the format. loadSchemas leaves that format unchecked for
// this reason, and its schemas take the same sender.
func TestTheModulesURITemplateCheckRefusesGitHubsURLTemplates(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile(filepath.Join(recordedDir, "push.json"))
	if err != nil {
		t.Fatal(err)
	}
	var push struct {
		Sender struct {
			FollowingURL string `json:"following_url"`
		} `json:"sender"`
	}
	if err := json.Unmarshal(b, &push); err != nil {
		t.Fatal(err)
	}
	template := push.Sender.FollowingURL
	if !strings.HasSuffix(template, "{/other_user}") {
		t.Fatalf("push.json's sender.following_url is %q, not a {/var} template", template)
	}
	userSchema, err := os.ReadFile(filepath.Join(schemasDir, "api.github.com", "common", "user.schema.json"))
	if err != nil {
		t.Fatal(err)
	}
	var user struct {
		Schema     string                     `json:"$schema"`
		Properties map[string]json.RawMessage `json:"properties"`
	}
	if err := json.Unmarshal(userSchema, &user); err != nil {
		t.Fatal(err)
	}
	property, err := jsonschema.UnmarshalJSON(bytes.NewReader(user.Properties["following_url"]))
	if err != nil {
		t.Fatal(err)
	}
	property.(map[string]any)["$schema"] = user.Schema
	c := jsonschema.NewCompiler()
	if err := c.AddResource("octokit:///following_url", property); err != nil {
		t.Fatal(err)
	}
	schema, err := c.Compile("octokit:///following_url")
	if err != nil {
		t.Fatal(err)
	}
	err = schema.Validate(template)
	t.Logf("the module's check of %q against %s: %v", template, user.Properties["following_url"], err)
	if err == nil || !strings.Contains(err.Error(), "is not valid uri-template") {
		t.Errorf("the module's own check accepts %q; turn the format back on in loadSchemas", template)
	}

	schemas, err := loadSchemas(schemasDir)
	if err != nil {
		t.Fatal(err)
	}
	sender, err := json.Marshal(map[string]any{"following_url": template})
	if err != nil {
		t.Fatal(err)
	}
	inst, err := jsonschema.UnmarshalJSON(bytes.NewReader(sender))
	if err != nil {
		t.Fatal(err)
	}
	lenient, err := schemas.compiler.Compile(schemas.ids["common/user.schema.json"])
	if err != nil {
		t.Fatal(err)
	}
	if err := lenient.Validate(inst); err != nil && strings.Contains(err.Error(), "uri-template") {
		t.Errorf("loadSchemas's schemas still check the uri-template format: %v", err)
	}
}

// derivedPairs are the pairs of the provisional mix that take a derived payload, as the architect
// decided on 2026-12-07: the eight with no octokit example and pull_request_review dismissed,
// whose example the scrub cannot clean, less issues status_changed, which has no schema.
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
	for _, d := range derivations {
		if d.Event == event && d.Action == action {
			return d
		}
	}
	t.Fatalf("no derivation of %s %s", event, action)
	return derivation{}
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
// the sha256 the manifest gives, and it passes that schema. A pair with a recorded payload is
// named by that payload's file.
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
