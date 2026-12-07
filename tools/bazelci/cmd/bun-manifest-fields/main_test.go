package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// treeRoot is the repository's root, from this package's directory: go test runs a test there, and
// Bazel runs it in the same directory of its runfiles tree, which holds the files the go_test's
// data names.
var treeRoot = filepath.Join("..", "..", "..", "..")

// writeFile writes text to name under dir and returns its path.
func writeFile(t *testing.T, dir, name, text string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// fieldsOf runs the command on manifest with the linked field files and returns what it wrote.
func fieldsOf(t *testing.T, manifest string, linked ...string) string {
	t.Helper()
	dir := t.TempDir()
	in := writeFile(t, dir, "package.json", manifest)
	out := filepath.Join(dir, "package_fields.json")
	var stderr bytes.Buffer
	if status := run(append([]string{in, out}, linked...), &stderr); status != 0 {
		t.Fatalf("exit %d, stderr: %s", status, stderr.String())
	}
	data, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestKeepsOnlyTheReadFieldsInTheFixedOrder(t *testing.T) {
	t.Parallel()
	got := fieldsOf(t, `{
  "//": ["a note"],
  "exports": {"./b": {"types": "./b.ts", "bun": "./b.ts"}, ".": "./index.ts"},
  "scripts": {"test": "bun test"},
  "description": "not read",
  "type": "module",
  "devDependencies": {"typescript": "^5"},
  "name": "@legion/example",
  "omp": {"extensions": ["x.ts"]},
  "version": "1.2.3",
  "files": ["dist"],
  "bin": {"example": "bin/example.ts"}
}`)
	want := `{
  "name": "@legion/example",
  "version": "1.2.3",
  "devDependencies": {
    "typescript": "^5"
  },
  "type": "module",
  "exports": {
    "./b": {
      "types": "./b.ts",
      "bun": "./b.ts"
    },
    ".": "./index.ts"
  },
  "bin": {
    "example": "bin/example.ts"
  }
}
`
	if got != want {
		t.Fatalf("field file:\n%s\nwant:\n%s", got, want)
	}
}

func TestAChangeToAnUnreadFieldWritesTheSameFile(t *testing.T) {
	t.Parallel()
	before := fieldsOf(t, `{"name": "a", "scripts": {"test": "bun test"}, "exports": {".": "./a.ts"}}`)
	after := fieldsOf(t, `{"name":"a","exports":{".":"./a.ts"},"scripts":{"test":"bun test","lint":"biome"},"//":"x"}`)
	if before != after {
		t.Fatalf("a scripts change moved the field file:\n%s\nthen:\n%s", before, after)
	}
	moved := fieldsOf(t, `{"name": "a", "scripts": {"test": "bun test"}, "exports": {".": "./a.ts", "./b": "./b.ts"}}`)
	if moved == before {
		t.Fatalf("an exports change left the field file as it was:\n%s", moved)
	}
}

func TestEveryReadFieldIsKept(t *testing.T) {
	t.Parallel()
	// Each field, written last to first, holds an object with a key that names it: a link field's
	// value is an object in every manifest bun install reads.
	var manifest strings.Builder
	manifest.WriteString("{")
	for i, field := range slices.Backward(fields) {
		if i != len(fields)-1 {
			manifest.WriteString(",")
		}
		manifest.WriteString(`"` + field + `": {"of-` + field + `": "x"}`)
	}
	manifest.WriteString(`, "scripts": {"of-scripts": "x"}}`)
	got := fieldsOf(t, manifest.String())
	last := -1
	for _, field := range fields {
		at := strings.Index(got, `"`+field+`": {`+"\n"+`    "of-`+field+`": "x"`)
		if at < 0 {
			t.Fatalf("field %s is missing from:\n%s", field, got)
		}
		if at < last {
			t.Fatalf("field %s is out of the fixed order in:\n%s", field, got)
		}
		last = at
	}
	if strings.Contains(got, "scripts") {
		t.Fatalf("scripts kept in:\n%s", got)
	}
}

// Bun reads the root manifest's catalog and named catalogs at install: each `catalog:` or
// `catalog:<name>` version of a workspace takes its range from them, and an install with a
// `catalog:` version and no catalog fails. A change to a range changes the install.
func TestKeepsTheRootCatalogs(t *testing.T) {
	t.Parallel()
	root := `{
  "name": "legion",
  "scripts": {"test": "bun test"},
  "workspaces": ["packages/a"],
  "catalogs": {"editor": {"yjs": "^13.6.32"}},
  "catalog": {"react": "^19.2.8"},
  "devDependencies": {"prosemirror-model": "catalog:"}
}`
	got := fieldsOf(t, root)
	want := `{
  "name": "legion",
  "workspaces": [
    "packages/a"
  ],
  "catalog": {
    "react": "^19.2.8"
  },
  "catalogs": {
    "editor": {
      "yjs": "^13.6.32"
    }
  },
  "devDependencies": {
    "prosemirror-model": "catalog:"
  }
}
`
	if got != want {
		t.Fatalf("field file:\n%s\nwant:\n%s", got, want)
	}
	for _, change := range [][2]string{{"^19.2.8", "^19.3.0"}, {"^13.6.32", "^13.7.0"}} {
		if moved := fieldsOf(t, strings.Replace(root, change[0], change[1], 1)); moved == got {
			t.Fatalf("a catalog range change from %s to %s left the field file as it was:\n%s", change[0], change[1], moved)
		}
	}
}

func TestTheLinkedFieldFilesMustBeExactlyTheWorkspacesTheManifestLinks(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	contracts := writeFile(t, dir, "contracts/package_fields.json", `{"name": "@legion/contracts"}`)
	fixtures := writeFile(t, dir, "test-fixtures/package_fields.json", `{"name": "@legion/test-fixtures"}`)
	editor := writeFile(t, dir, "proof-editor/package_fields.json", `{"name": "@legion/proof-editor"}`)
	manifest := `{
  "name": "@legion/example",
  "dependencies": {"@legion/contracts": "workspace:*", "zod": "4.3.6"},
  "devDependencies": {"@legion/test-fixtures": "workspace:^"}
}`

	fieldsOf(t, manifest, contracts, fixtures)

	for _, tc := range []struct {
		name   string
		linked []string
		says   []string
	}{
		{"one missing", []string{contracts}, []string{"the rule lacks @legion/test-fixtures"}},
		{"one too many", []string{contracts, fixtures, editor}, []string{"the manifest does not link @legion/proof-editor"}},
		{"none given", nil, []string{"the rule lacks @legion/contracts, @legion/test-fixtures", "its rule names none"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			work := t.TempDir()
			in := writeFile(t, work, "package.json", manifest)
			out := filepath.Join(work, "package_fields.json")
			var stderr bytes.Buffer
			if status := run(append([]string{in, out}, tc.linked...), &stderr); status != 1 {
				t.Fatalf("exit %d, want 1; stderr: %s", status, stderr.String())
			}
			for _, says := range tc.says {
				if !strings.Contains(stderr.String(), says) {
					t.Fatalf("stderr %q does not say %q", stderr.String(), says)
				}
			}
			if _, err := os.Stat(out); !os.IsNotExist(err) {
				t.Fatalf("a refused run wrote %s (stat: %v)", out, err)
			}
		})
	}
}

func TestRefusesWhatItCannotRead(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	for _, tc := range []struct {
		name, manifest string
	}{
		{"no JSON", `{"name": `},
		{"an array", `["name"]`},
		{"null", `null`},
		{"dependencies that are no object", `{"name": "a", "dependencies": ["zod"]}`},
	} {
		in := writeFile(t, dir, tc.name+"/package.json", tc.manifest)
		var stderr bytes.Buffer
		if status := run([]string{in, filepath.Join(dir, tc.name, "out.json")}, &stderr); status != 1 {
			t.Errorf("%s: exit %d, want 1", tc.name, status)
		}
	}
	nameless := writeFile(t, dir, "nameless/package_fields.json", `{"version": "1.0.0"}`)
	in := writeFile(t, dir, "linker/package.json", `{"name": "a", "dependencies": {"b": "workspace:*"}}`)
	var stderr bytes.Buffer
	if status := run([]string{in, filepath.Join(dir, "linker", "out.json"), nameless}, &stderr); status != 1 ||
		!strings.Contains(stderr.String(), "names no package") {
		t.Errorf("a linked field file with no name: exit %d, stderr %q", status, stderr.String())
	}
}

func TestUsage(t *testing.T) {
	t.Parallel()
	var stderr bytes.Buffer
	if status := run([]string{"package.json"}, &stderr); status != 2 || !strings.Contains(stderr.String(), "usage:") {
		t.Fatalf("one argument: exit %d, stderr %q", status, stderr.String())
	}
}

// bun_install writes the root's install_fields.json in Starlark from its own list of the fields,
// since a repository rule runs no built tool: the two lists must be one.
func TestTheFieldsAreBunInstallsFields(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile(filepath.Join(treeRoot, "bazel", "bun", "repositories.bzl"))
	if err != nil {
		t.Fatal(err)
	}
	block := regexp.MustCompile(`(?s)\n_MANIFEST_FIELDS = \[\n(.*?)\n\]`).FindSubmatch(data)
	if block == nil {
		t.Fatal("bazel/bun/repositories.bzl holds no _MANIFEST_FIELDS list")
	}
	var listed []string
	for _, match := range regexp.MustCompile(`"([^"]+)"`).FindAllSubmatch(block[1], -1) {
		listed = append(listed, string(match[1]))
	}
	if !slices.Equal(listed, fields) {
		t.Fatalf("bazel/bun/repositories.bzl's _MANIFEST_FIELDS is %q, and this command writes %q", listed, fields)
	}
}

// Bun's bundler reads a linked workspace's sideEffects (a module it does not list leaves a bundle
// that uses none of the module's exports, and under `false` every module does) and its browser
// map, and the install reads peerDependenciesMeta and bundleDependencies (or its other spelling,
// bundledDependencies): the field file keeps each, so a change to one moves it.
func TestKeepsTheFieldsTheBundlerAndTheInstallRead(t *testing.T) {
	t.Parallel()
	manifest := `{
  "name": "@legion/proof-editor",
  "scripts": {"build": "bun build"},
  "sideEffects": ["./src/lib.css"],
  "browser": {"./src/node.ts": "./src/browser.ts"},
  "peerDependencies": {"react": "^19"},
  "peerDependenciesMeta": {"react": {"optional": true}},
  "bundleDependencies": ["yjs"],
  "bundledDependencies": ["y-protocols"]
}`
	got := fieldsOf(t, manifest)
	for _, field := range []string{"sideEffects", "browser", "peerDependenciesMeta", "bundleDependencies", "bundledDependencies"} {
		if !strings.Contains(got, `"`+field+`": `) {
			t.Errorf("field %s is missing from:\n%s", field, got)
		}
	}
	for _, change := range [][2]string{
		{`["./src/lib.css"]`, `false`},
		{`"./src/browser.ts"`, `false`},
		{`{"optional": true}`, `{"optional": false}`},
		{`["yjs"]`, `true`},
		{`["y-protocols"]`, `[]`},
	} {
		if moved := fieldsOf(t, strings.Replace(manifest, change[0], change[1], 1)); moved == got {
			t.Errorf("a change from %s to %s left the field file as it was:\n%s", change[0], change[1], moved)
		}
	}
}

// The dashboard's build (packages/dispatch/web/vite.config.ts) writes the notices of every
// licensed workspace it bundles from that workspace's manifest (scripts/third-party-notices.ts):
// its license, licenses, repository and homepage. The field file keeps each, so a change to one
// moves it.
func TestKeepsTheFieldsTheNoticesRead(t *testing.T) {
	t.Parallel()
	manifest := `{
  "name": "@legion/proof-editor",
  "version": "0.1.0",
  "description": "not read",
  "license": "Apache-2.0",
  "licenses": [{"type": "MIT"}],
  "repository": {"type": "git", "url": "https://github.com/example/legion"},
  "homepage": "https://example.com/legion"
}`
	got := fieldsOf(t, manifest)
	for _, field := range []string{"license", "licenses", "repository", "homepage"} {
		if !strings.Contains(got, `"`+field+`": `) {
			t.Errorf("field %s is missing from:\n%s", field, got)
		}
	}
	for _, change := range [][2]string{
		{`"Apache-2.0"`, `"MIT"`},
		{`[{"type": "MIT"}]`, `[{"type": "ISC"}]`},
		{`"https://github.com/example/legion"`, `"https://github.com/example/other"`},
		{`"https://example.com/legion"`, `"https://example.com/other"`},
	} {
		if moved := fieldsOf(t, strings.Replace(manifest, change[0], change[1], 1)); moved == got {
			t.Errorf("a change from %s to %s left the field file as it was:\n%s", change[0], change[1], moved)
		}
	}
}

// droppedFields are the top-level fields of a manifest that the field file leaves out, each with
// what reads it: no command of a Bun target reads one of them of a workspace other than the
// target's own, but where WHOLE_MANIFEST_READS of .github/scripts/ci-bazel-jobs.test.sh names the
// target, and that target holds the manifest whole.
var droppedFields = map[string]string{
	"//":          "a note, which nothing reads",
	"description": "the registry's text for the package, which a publish alone reads",
	"private":     "the refusal of a publish of the package, which a publish alone reads",
	"files":       "what a pack ships, which a pack of this workspace reads; WHOLE_MANIFEST_READS names each target that packs another workspace",
	"scripts":     "what `bun run` runs in this workspace, whose own targets hold its manifest whole; the install runs none (--ignore-scripts), and WHOLE_MANIFEST_READS names each target that runs another workspace's script, `bun run --filter` included",
	"omp":         "Oh My Pi's plugin manifest, which Oh My Pi reads of a plugin it loads; WHOLE_MANIFEST_READS names each target that packs another workspace's plugin",
}

// Every top-level field of the root manifest and of each workspace manifest it lists is kept
// (fields) or dropped with its reader (droppedFields): a field a manifest gains fails here until
// it joins one of the two lists, so leaving a field out of the key of every Bun target outside
// its workspace is a decision.
func TestEveryWorkspaceManifestFieldIsKeptOrDropped(t *testing.T) {
	t.Parallel()
	root, err := readObject(filepath.Join(treeRoot, "package.json"))
	if err != nil {
		t.Fatal(err)
	}
	var workspaces []string
	if err := json.Unmarshal(root["workspaces"], &workspaces); err != nil || len(workspaces) == 0 {
		t.Fatalf("the root package.json lists no workspaces: %v", err)
	}
	manifests := []string{"package.json"}
	for _, workspace := range workspaces {
		manifests = append(manifests, workspace+"/package.json")
	}
	for _, manifest := range manifests {
		object, err := readObject(filepath.Join(treeRoot, filepath.FromSlash(manifest)))
		if err != nil {
			t.Error(err)
			continue
		}
		for field := range object {
			if !slices.Contains(fields, field) && droppedFields[field] == "" {
				t.Errorf("%s: its field %q is neither kept nor dropped: add it to fields here and to _MANIFEST_FIELDS of bazel/bun/repositories.bzl where a Bun target's command reads it of a workspace other than its own (bun install, Bun's resolution or bundler, tsc, the dashboard's build), and to this test's droppedFields, with what reads it, where none does",
					manifest, field)
			}
		}
	}
	for field := range droppedFields {
		if slices.Contains(fields, field) {
			t.Errorf("%q is both kept and dropped", field)
		}
	}
}
