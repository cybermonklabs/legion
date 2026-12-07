package main

import (
	"bytes"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/santhosh-tekuri/jsonschema/v6"
)

// octokitCommit is the commit of octokit/webhooks whose payload examples the recorded payloads
// are and whose schemas, under schemas/, the derived payloads are checked against.
const octokitCommit = "aa80c24a3f55354465b8b1438d33dd5602956d0d"

// A derivation makes the payload of a pair that has no recorded payload, or whose payload the
// scrub cannot clean: the scrubbed recorded payload of the nearest action of its event (From),
// its action changed, and the fields octokit's schema of the event and action requires added
// (Add), given the value it requires (Set) or, where the schema refuses a field of the nearest
// action's, taken out (Remove). Each value is a test value of the scrub's form.
type derivation struct {
	Event, Action, From string
	Add, Set            []field
	Remove              []string
}

// A field is a dotted path of object keys and its value as JSON text.
type field struct {
	Path  string
	Value string
}

func fieldPaths(fields []field) []string {
	paths := make([]string, 0, len(fields))
	for _, f := range fields {
		paths = append(paths, f.Path)
	}
	return paths
}

// derivations are the pairs of the 2026-12-07 reading with no octokit example (the first eight)
// and pull_request_review dismissed, whose example the scrub cannot clean, as the architect
// decided on 2026-12-07. issues status_changed is not among them: octokitCommit holds no schema
// for it, so no derivation of it could be checked.
var derivations = []derivation{
	{Event: "workflow_run", Action: "in_progress", From: "workflow_run-requested.json"},
	{
		Event: "pull_request", Action: "edited", From: "pull_request-synchronize.json",
		Add:    []field{{"changes", `{"title":{"from":"An earlier title of this pull request"}}`}},
		Remove: []string{"before", "after"},
	},
	{
		Event: "pull_request", Action: "dequeued", From: "pull_request-synchronize.json",
		Add:    []field{{"reason", `"MANUAL"`}},
		Remove: []string{"before", "after"},
	},
	{Event: "pull_request", Action: "enqueued", From: "pull_request-synchronize.json", Remove: []string{"before", "after"}},
	{Event: "merge_group", Action: "destroyed", From: "merge_group-checks_requested.json", Add: []field{{"reason", `"merged"`}}},
	{
		Event: "pull_request_review", Action: "edited", From: "pull_request_review-submitted.json",
		Add: []field{{"changes", `{"body":{"from":"An earlier text of this review"}}`}},
	},
	{Event: "pull_request_review", Action: "dismissed", From: "pull_request_review-submitted.json", Set: []field{{"review.state", `"dismissed"`}}},
	{
		Event: "issues", Action: "closed", From: "issues-edited.json",
		Set:    []field{{"issue.state", `"closed"`}, {"issue.closed_at", `"2019-05-15T15:20:18Z"`}},
		Remove: []string{"changes"},
	},
}

func findDerivationOf(event, action string) (derivation, bool) {
	for _, d := range derivations {
		if d.Event == event && d.Action == action {
			return d, true
		}
	}
	return derivation{}, false
}

// recordedName is the file of a pair's recorded GitHub payload: <event>-<action>.json, or
// <event>.json for an event with no action.
func recordedName(event, action string) string {
	if action == "" {
		return event + ".json"
	}
	return event + "-" + action + ".json"
}

// schemaPath is the file of a pair's schema under schemas/api.github.com, as octokit lays it out.
func schemaPath(event, action string) string {
	return event + "/" + action + ".schema.json"
}

// schemaBase roots the schemas' ids. octokit writes each $id relative to api.github.com
// (common/user.schema.json, pull_request$edited) and each $ref relative to its schema's id, so
// every schema is added under this base with its $id made absolute; the scheme names no loader,
// so the compiler reads nothing but these files.
const schemaBase = "octokit:///"

type schemaSet struct {
	dir      string
	compiler *jsonschema.Compiler
	ids      map[string]string // schemaPath → its absolute id
}

// loadSchemas adds every schema under dir/api.github.com.
func loadSchemas(dir string) (*schemaSet, error) {
	c := jsonschema.NewCompiler()
	// A draft-07 schema asserts its formats, and the module's uri-template check splits the
	// template at each "/", so it refuses RFC 6570's {/var} expansion, which every GitHub
	// *_url template uses (repos/x/y/commits{/sha}). The format is left unchecked; the others
	// are checked. Reproduced 2026-12-07T14:08:30Z, from packages/envoy:
	//
	//	go test -count=1 -v -run '^TestTheModulesURITemplateCheckRefusesGitHubsURLTemplates$' ./loadtest/cmd/webhook-corpus
	//
	// which checks push.json's sender.following_url against common/user.schema.json's property
	// { "type": "string", "format": "uri-template" } with the module's own check, and answered:
	//
	//	- at '': 'https://example.invalid/users/scrubbed-login-1/following{/other_user}' is not valid uri-template: no matching closing brace
	//
	// That test fails once the module accepts such a template, and then the format goes back on.
	c.RegisterFormat(&jsonschema.Format{Name: "uri-template", Validate: func(any) error { return nil }})
	s := &schemaSet{dir: dir, compiler: c, ids: map[string]string{}}
	root := filepath.Join(dir, "api.github.com")
	err := filepath.WalkDir(root, func(at string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() || !strings.HasSuffix(at, ".schema.json") {
			return err
		}
		b, err := os.ReadFile(at)
		if err != nil {
			return err
		}
		doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(b))
		if err != nil {
			return fmt.Errorf("%s: %w", at, err)
		}
		obj, ok := doc.(map[string]any)
		id, _ := obj["$id"].(string)
		if !ok || id == "" {
			return fmt.Errorf("%s: no $id", at)
		}
		obj["$id"] = schemaBase + id
		if err := c.AddResource(schemaBase+id, doc); err != nil {
			return fmt.Errorf("%s: %w", at, err)
		}
		rel, err := filepath.Rel(root, at)
		s.ids[filepath.ToSlash(rel)] = schemaBase + id
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("the schemas: %w", err)
	}
	return s, nil
}

// validate checks body against octokit's schema of the event and action at octokitCommit.
func (s *schemaSet) validate(event, action string, body []byte) error {
	rel := schemaPath(event, action)
	id, ok := s.ids[rel]
	if !ok {
		return fmt.Errorf("octokit/webhooks holds no schema of %s %s at %s: %s is not there", event, action, octokitCommit, path.Join(filepath.ToSlash(s.dir), "api.github.com", rel))
	}
	schema, err := s.compiler.Compile(id)
	if err != nil {
		return fmt.Errorf("the schema %s: %w", rel, err)
	}
	inst, err := jsonschema.UnmarshalJSON(bytes.NewReader(body))
	if err != nil {
		return err
	}
	if err := schema.Validate(inst); err != nil {
		return fmt.Errorf("it fails octokit/webhooks' schema %s at %s:\n%v", rel, octokitCommit, err)
	}
	return nil
}

// derivePayload makes d's payload from its recorded source in recordedDir, compact, and checks
// it against its schema.
func derivePayload(d derivation, recordedDir string, schemas *schemaSet) ([]byte, error) {
	name := fmt.Sprintf("the derived payload %s (from %s)", recordedName(d.Event, d.Action), d.From)
	b, err := os.ReadFile(filepath.Join(recordedDir, d.From))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	doc, err := decodeJSON(b)
	if err != nil {
		return nil, fmt.Errorf("%s: %s: %w", name, d.From, err)
	}
	if err := setField(doc, "action", d.Action); err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	for _, f := range d.Add {
		v, err := decodeJSON([]byte(f.Value))
		if err == nil {
			err = addField(doc, f.Path, v)
		}
		if err != nil {
			return nil, fmt.Errorf("%s: %s: %w", name, f.Path, err)
		}
	}
	for _, f := range d.Set {
		v, err := decodeJSON([]byte(f.Value))
		if err == nil {
			err = setField(doc, f.Path, v)
		}
		if err != nil {
			return nil, fmt.Errorf("%s: %s: %w", name, f.Path, err)
		}
	}
	for _, p := range d.Remove {
		if err := removeField(doc, p); err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
	}
	body := compact(doc)
	if err := schemas.validate(d.Event, d.Action, body); err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	return body, nil
}
