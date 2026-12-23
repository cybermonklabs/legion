package pmdoc

import (
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/reearth/ygo/crdt"
)

// contentVersionsCorpus is the directory of the shapes a reader is shown and no writer stores
// (displayCorpusDocuments). For each node type that a manifest gives content_versions and each
// shape of contentVersionShapes, its content-versions-<type>-<shape>.md holds blocks of that type
// whose children keep the wider rule and break the type's own, each with a word late in it
// (late-<type>-<n>) that no other file holds, which a bounded reader cuts and a full-text reader
// keeps. A type that names parents stands under each of them in every file.
const contentVersionsCorpus = "testdata/corpus-display"

// contentVersionShapes is each shape of a widened block that its corpus holds: a paragraph then a
// bullet list; a list and nothing else; an ordered list nested in a bullet list beside a task
// item; a heading, a blockquote holding a list, and a code block; a paragraph then a table; and a
// paragraph, a callout and a paragraph after it.
var contentVersionShapes = []string{"paragraph-then-list", "list-only", "nested-list", "heading-quote-code", "table", "nested-typed-block"}

// contentCorpusElement is a node or typed block of a manifest as this inventory reads it, from
// the raw JSON: the generated types do not decide what it finds.
type contentCorpusElement struct {
	Name            string                     `json:"name"`
	Parents         []string                   `json:"parents"`
	ContentVersions map[string]json.RawMessage `json:"content_versions"`
}

// contentCorpusGaps names what corpus lacks for each node and typed block of manifest, a block
// schema manifest in blocks.json's format, that carries content_versions: each shape's file that
// is missing, and each file that holds no opener of the typed block, no opener of one of the
// parents it names, or no late word of its own type.
func contentCorpusGaps(t *testing.T, manifest []byte, corpus fs.FS) []string {
	t.Helper()
	var declared struct {
		Nodes []contentCorpusElement `json:"nodes"`
		Types []contentCorpusElement `json:"types"`
	}
	if err := json.Unmarshal(manifest, &declared); err != nil {
		t.Fatalf("decode the manifest: %v", err)
	}
	var gaps []string
	check := func(element contentCorpusElement, typed bool) {
		if len(element.ContentVersions) == 0 {
			return
		}
		late := regexp.MustCompile(`\blate-` + regexp.QuoteMeta(element.Name) + `-[0-9]+\b`)
		for _, shape := range contentVersionShapes {
			name := "content-versions-" + element.Name + "-" + shape + ".md"
			text, err := fs.ReadFile(corpus, name)
			if err != nil {
				gaps = append(gaps, fmt.Sprintf("%s: %v", name, err))
				continue
			}
			if typed && !opensBlock(text, element.Name) {
				gaps = append(gaps, fmt.Sprintf("%s: holds no %s", name, element.Name))
			}
			for _, parent := range element.Parents {
				if !opensBlock(text, parent) {
					gaps = append(gaps, fmt.Sprintf("%s: holds no %s under %s", name, element.Name, parent))
				}
			}
			if !late.Match(text) {
				gaps = append(gaps, fmt.Sprintf("%s: holds no word late-%s-<n>", name, element.Name))
			}
		}
	}
	for _, node := range declared.Nodes {
		check(node, false)
	}
	for _, typ := range declared.Types {
		check(typ, true)
	}
	return gaps
}

// opensBlock reports whether text holds a line that opens a typed block named name.
func opensBlock(text []byte, name string) bool {
	return regexp.MustCompile(`(?m)^:{3,}` + regexp.QuoteMeta(name) + `\{`).Match(text)
}

// withContentVersions is manifest with entries, a content_versions object in JSON, on each node
// and typed block named in names.
func withContentVersions(t *testing.T, manifest []byte, entries string, names ...string) []byte {
	t.Helper()
	var value map[string]json.RawMessage
	if err := json.Unmarshal(manifest, &value); err != nil {
		t.Fatal(err)
	}
	for _, member := range []string{"nodes", "types"} {
		var elements []map[string]json.RawMessage
		if err := json.Unmarshal(value[member], &elements); err != nil {
			t.Fatal(err)
		}
		for _, element := range elements {
			var name string
			if err := json.Unmarshal(element["name"], &name); err != nil {
				t.Fatal(err)
			}
			if slices.Contains(names, name) {
				element["content_versions"] = json.RawMessage(entries)
			}
		}
		encoded, err := json.Marshal(elements)
		if err != nil {
			t.Fatal(err)
		}
		value[member] = encoded
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return encoded
}

func TestEveryContentElementHasItsCorpus(t *testing.T) {
	t.Parallel()
	corpus := os.DirFS(contentVersionsCorpus)
	if gaps := contentCorpusGaps(t, blockSchemaJSON, corpus); len(gaps) > 0 {
		t.Errorf("schema/blocks.json gives content_versions to a node type whose corpus in %s is incomplete:\n%s",
			contentVersionsCorpus, strings.Join(gaps, "\n"))
	}
	var shipped struct {
		Types []contentCorpusElement `json:"types"`
	}
	if err := json.Unmarshal(blockSchemaJSON, &shipped); err != nil {
		t.Fatalf("decode schema/blocks.json: %v", err)
	}
	for _, name := range widenedTypes {
		index := slices.IndexFunc(shipped.Types, func(typ contentCorpusElement) bool { return typ.Name == name })
		if index < 0 {
			t.Errorf("schema/blocks.json declares no typed block %s", name)
			continue
		}
		if _, declared := shipped.Types[index].ContentVersions[string(BlockContentBlocks)]; !declared {
			t.Errorf("schema/blocks.json gives %s the content_versions %s, want an entry for %s, which this release reads", name, shipped.Types[index].ContentVersions, BlockContentBlocks)
		}
	}
	staged := fmt.Sprintf(`{"block+":{"since":%d,"creatable_since":null}}`, BuiltSchemaVersion()+1)

	t.Run("a manifest giving the four widened types an entry finds every file of theirs", func(t *testing.T) {
		manifest := withContentVersions(t, blockSchemaJSON, staged, "requirement", "check", "plan_task", "reading")
		if gaps := contentCorpusGaps(t, manifest, corpus); len(gaps) > 0 {
			t.Errorf("the corpus in %s is incomplete:\n%s", contentVersionsCorpus, strings.Join(gaps, "\n"))
		}
	})

	t.Run("an entry whose corpus lacks a file fails it", func(t *testing.T) {
		manifest := withContentVersions(t, blockSchemaJSON, staged, "callout", "list_item")
		gaps := contentCorpusGaps(t, manifest, corpus)
		for _, name := range []string{"list_item", "callout"} {
			for _, shape := range contentVersionShapes {
				file := "content-versions-" + name + "-" + shape + ".md"
				if !slices.ContainsFunc(gaps, func(gap string) bool { return strings.HasPrefix(gap, file+": ") }) {
					t.Errorf("the gaps do not name %s, which the corpus lacks: %q", file, gaps)
				}
			}
		}
		if len(gaps) != 2*len(contentVersionShapes) {
			t.Errorf("the gaps are %q, want one for each missing file", gaps)
		}
	})

	t.Run("a file without the type under each parent or without a late word fails it", func(t *testing.T) {
		manifest := contentManifest(t, BuiltSchemaVersion(), map[string]string{"reading": staged})
		under := map[string]string{
			"paragraph-then-list": "::::decision{#d}\nWords.\n\n:::reading{#r}\n- late-reading-1\n:::\n::::\n",
			"list-only":           "::::ask{#q}\nWords?\n\n:::reading{#r}\n- late-reading-2\n:::\n::::\n",
			"nested-list":         "::::decision{#d}\nWords.\n::::\n\n::::ask{#q}\nWords?\n::::\n",
			"heading-quote-code":  "::::decision{#d}\nWords.\n\n:::reading{#r}\n- late-check-1\n:::\n::::\n\n::::ask{#q}\nWords?\n\n:::reading{#s}\n- a\n:::\n::::\n",
			"table":               "::::decision{#d}\nWords.\n\n:::reading{#r}\n| late-reading-3 |\n| - |\n:::\n::::\n\n::::ask{#q}\nWords?\n\n:::reading{#s}\n| a |\n| - |\n:::\n::::\n",
			"nested-typed-block":  ":::::decision{#d}\nWords.\n\n::::reading{#r}\n:::callout{#c kind=\"note\"}\nlate-reading-4\n:::\n::::\n:::::\n\n:::::ask{#q}\nWords?\n\n::::reading{#s}\n:::callout{#e kind=\"note\"}\na\n:::\n::::\n:::::\n",
		}
		files := fstest.MapFS{}
		for shape, text := range under {
			files["content-versions-reading-"+shape+".md"] = &fstest.MapFile{Data: []byte(text)}
		}
		want := []string{
			"content-versions-reading-paragraph-then-list.md: holds no reading under ask",
			"content-versions-reading-list-only.md: holds no reading under decision",
			"content-versions-reading-nested-list.md: holds no reading",
			"content-versions-reading-nested-list.md: holds no word late-reading-<n>",
			"content-versions-reading-heading-quote-code.md: holds no word late-reading-<n>",
		}
		gaps := contentCorpusGaps(t, manifest, files)
		slices.Sort(gaps)
		slices.Sort(want)
		if !slices.Equal(gaps, want) {
			t.Errorf("the gaps are\n%s\nwant\n%s", strings.Join(gaps, "\n"), strings.Join(want, "\n"))
		}
	})
}

// contentVersionDecoders is each decoder that reads a content_versions entry: encoding/json, which
// reads the embedded file and every Install (compileManifest), and encoding/json/v2 as the store's
// read of a type node decodes it at this build's own version, refusing a member it does not know
// (graphstore's RejectUnknownMembers).
var contentVersionDecoders = []struct {
	name   string
	decode func([]byte, *BlockContentVersions) error
}{
	{"encoding/json", func(raw []byte, into *BlockContentVersions) error { return json.Unmarshal(raw, into) }},
	{"encoding/json/v2, strict", func(raw []byte, into *BlockContentVersions) error {
		return jsonv2.Unmarshal(raw, into, jsonv2.RejectUnknownMembers(true))
	}},
}

func TestAContentVersionWithoutCreatableSinceIsRefused(t *testing.T) {
	t.Parallel()
	since := BuiltSchemaVersion() + 1
	for _, row := range []struct {
		missing, entry, want string
	}{
		{"creatable_since", fmt.Sprintf(`{"since":%d}`, since), "creatable_since is required; null means creation is off"},
		{"since", `{"creatable_since":null}`, "since is required"},
		{"both", `{}`, "since is required"},
	} {
		for _, decoder := range contentVersionDecoders {
			t.Run(row.missing+"/"+decoder.name, func(t *testing.T) {
				var entry BlockContentVersions
				err := decoder.decode([]byte(row.entry), &entry)
				if err == nil || !strings.Contains(err.Error(), row.want) {
					t.Fatalf("decoding %s gives %+v and error %v, want an error saying %q", row.entry, entry, err, row.want)
				}
			})
		}
	}
	t.Run("in a manifest", func(t *testing.T) {
		manifest := withContentVersions(t, blockSchemaJSON, fmt.Sprintf(`{"block+":{"since":%d}}`, since), "requirement")
		_, err := compileManifest(manifest)
		if want := "creatable_since is required; null means creation is off"; err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("compiling a manifest whose requirement entry has no creatable_since gives %v, want an error saying %q", err, want)
		}
	})
}

func TestAContentVersionKeepsAnExplicitNull(t *testing.T) {
	t.Parallel()
	since := BuiltSchemaVersion() + 1
	for _, row := range []struct {
		name, entry string
		creatable   *int
	}{
		{"null", fmt.Sprintf(`{"since":%d,"creatable_since":null}`, since), nil},
		{"a version", fmt.Sprintf(`{"since":%d,"creatable_since":%d}`, since, since+1), new(since + 1)},
	} {
		for _, decoder := range contentVersionDecoders {
			t.Run(row.name+"/"+decoder.name, func(t *testing.T) {
				var entry BlockContentVersions
				if err := decoder.decode([]byte(row.entry), &entry); err != nil {
					t.Fatalf("decode %s: %v", row.entry, err)
				}
				if entry.Since != since || (entry.CreatableSince == nil) != (row.creatable == nil) ||
					(entry.CreatableSince != nil && *entry.CreatableSince != *row.creatable) {
					t.Fatalf("decoding %s gives since %d and creatable_since %v", row.entry, entry.Since, entry.CreatableSince)
				}
				for name, encode := range map[string]func(any) ([]byte, error){
					"encoding/json":    func(v any) ([]byte, error) { return json.Marshal(v) },
					"encoding/json/v2": func(v any) ([]byte, error) { return jsonv2.Marshal(v) },
				} {
					encoded, err := encode(entry)
					if err != nil {
						t.Fatal(err)
					}
					if string(encoded) != row.entry {
						t.Errorf("%s encodes the entry as %s, want %s", name, encoded, row.entry)
					}
				}
			})
		}
	}
	t.Run("in a manifest", func(t *testing.T) {
		entries := fmt.Sprintf(`{"block+":{"since":%d,"creatable_since":null}}`, since)
		var value BlockSchema
		if err := json.Unmarshal(contentManifest(t, BuiltSchemaVersion(), map[string]string{"requirement": entries, "list_item": entries}), &value); err != nil {
			t.Fatal(err)
		}
		encoded, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		var again struct {
			Nodes []contentCorpusElement `json:"nodes"`
			Types []contentCorpusElement `json:"types"`
		}
		if err := json.Unmarshal(encoded, &again); err != nil {
			t.Fatal(err)
		}
		held := map[string]string{}
		for _, element := range append(again.Nodes, again.Types...) {
			for rule, entry := range element.ContentVersions {
				held[element.Name+" "+rule] = string(entry)
			}
		}
		want := map[string]string{
			"list_item block+":   fmt.Sprintf(`{"since":%d,"creatable_since":null}`, since),
			"requirement block+": fmt.Sprintf(`{"since":%d,"creatable_since":null}`, since),
		}
		if !maps.Equal(held, want) {
			t.Fatalf("the manifest encodes its entries as %v, want %v", held, want)
		}
	})
}

func TestAContentVersionIgnoresAMemberALaterReleaseAdds(t *testing.T) {
	t.Parallel()
	since := BuiltSchemaVersion() + 1
	raw := fmt.Sprintf(`{"since":%d,"kept_when_read":false,"creatable_since":null}`, since)
	for _, decoder := range contentVersionDecoders {
		t.Run(decoder.name, func(t *testing.T) {
			var entry BlockContentVersions
			if err := decoder.decode([]byte(raw), &entry); err != nil {
				t.Fatalf("decoding %s, whose kept_when_read a later release adds: %v", raw, err)
			}
			if entry.Since != since || entry.CreatableSince != nil {
				t.Fatalf("decoding %s gives since %d and creatable_since %v", raw, entry.Since, entry.CreatableSince)
			}
		})
	}
}

// widenedContentSince is E, the schema version from which a build reads a requirement, check, plan
// task or reading whose children break its own rule, paragraph+, and keep block+: the shipped
// manifest's own version, the release that reads and creates the shape.
func widenedContentSince() int { return BuiltSchemaVersion() }

// widenedTypes is each node type the shipped manifest widens to block+.
var widenedTypes = []string{"requirement", "check", "plan_task", "reading"}

// stagedBlockPlus is the content_versions entry of a widened type in the test manifests that hold
// the rule of a null creatable_since (manifestWithEntries): block+, read from widenedContentSince
// and created by no version. The shipped manifest creates the shape from that version
// (TestTheFourTypesCreateTheirBlockContentAtThisRelease).
func stagedBlockPlus() string {
	return fmt.Sprintf(`{"block+":{"since":%d,"creatable_since":null}}`, widenedContentSince())
}

// widenedEntries gives each of widenedTypes the entry stagedBlockPlus.
func widenedEntries() map[string]string {
	entries := make(map[string]string, len(widenedTypes))
	for _, name := range widenedTypes {
		entries[name] = stagedBlockPlus()
	}
	return entries
}

// contentManifest is the shipped manifest at version, in blocks.json's format, whose nodes and typed
// blocks carry the content_versions entries gives them, a content_versions object in JSON by node
// type, and no other entry.
func contentManifest(t *testing.T, version int, entries map[string]string) []byte {
	t.Helper()
	var value map[string]json.RawMessage
	if err := json.Unmarshal(blockSchemaJSON, &value); err != nil {
		t.Fatal(err)
	}
	value["version"] = json.RawMessage(strconv.Itoa(version))
	for _, member := range []string{"nodes", "types"} {
		var elements []map[string]json.RawMessage
		if err := json.Unmarshal(value[member], &elements); err != nil {
			t.Fatal(err)
		}
		for _, element := range elements {
			var name string
			if err := json.Unmarshal(element["name"], &name); err != nil {
				t.Fatal(err)
			}
			delete(element, "content_versions")
			if entry, given := entries[name]; given {
				element["content_versions"] = json.RawMessage(entry)
			}
		}
		encoded, err := json.Marshal(elements)
		if err != nil {
			t.Fatal(err)
		}
		value[member] = encoded
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return encoded
}

// manifestWithEntries installs the shipped manifest at widenedContentSince with entries
// (contentManifest) through UseManifestForTest, until t ends. The manifest is the whole process's,
// so t runs alone (runsAlone).
func manifestWithEntries(t *testing.T, entries map[string]string) {
	t.Helper()
	runsAlone(t)
	restore, err := UseManifestForTest(contentManifest(t, widenedContentSince(), entries))
	if err != nil {
		t.Fatalf("install the shipped manifest at version %d with the entries %v: %v", widenedContentSince(), entries, err)
	}
	t.Cleanup(restore)
}

// contentCorpusFile is one file of contentVersionsCorpus: the node type it widens, its shape and its
// Markdown.
type contentCorpusFile struct {
	name, typ, shape, markdown string
}

// widenedCorpus is the corpus of each of widenedTypes, every shape of contentVersionShapes.
func widenedCorpus(t *testing.T) []contentCorpusFile {
	t.Helper()
	var files []contentCorpusFile
	for _, typ := range widenedTypes {
		for _, shape := range contentVersionShapes {
			name := "content-versions-" + typ + "-" + shape + ".md"
			markdown, err := os.ReadFile(contentVersionsCorpus + "/" + name)
			if err != nil {
				t.Fatal(err)
			}
			files = append(files, contentCorpusFile{name: name, typ: typ, shape: shape, markdown: string(markdown)})
		}
	}
	return files
}

// widenedElement is the content element of a block of typ whose children keep block+ and break its
// own rule.
func widenedElement(typ string) Element {
	return Element{Kind: ContentElement, Block: typ, Name: string(BlockContentBlocks)}
}

func mustParse(t *testing.T, markdown string) *Node {
	t.Helper()
	doc, err := Parse(markdown)
	if err != nil {
		t.Fatalf("parse %q: %v", markdown, err)
	}
	return doc
}

// The shipped manifest's content_versions entries widen what a block of each of their node types
// may hold: every corpus file reads and validates. What the wider rule does not keep is still
// refused: a list item standing bare in a requirement, which block+ refuses as no block, and a list
// in a typed block whose type has no entry.
//
//nolint:paralleltest // a subtest installs a manifest of its own.
func TestAContentVersionWidensTheReadOfItsNodeType(t *testing.T) {
	for _, file := range widenedCorpus(t) {
		t.Run(file.name, func(t *testing.T) {
			doc, err := Parse(file.markdown)
			if err != nil {
				t.Fatalf("parse: %v", err)
			}
			if err := doc.Validate(); err != nil {
				t.Fatalf("validate: %v", err)
			}
		})
	}

	t.Run("a bare list item in a requirement", func(t *testing.T) {
		doc := mustParse(t, ":::requirement{#r}\nThe rule.\n:::\n")
		item := mustParse(t, "- an item\n").Children[0].Children[0]
		doc.Children[0].Children = []*Node{item}
		if err := doc.Validate(); !errors.Is(err, ErrSchema) || !strings.Contains(err.Error(), `typed block "requirement"`) {
			t.Fatalf("a requirement holding a bare list item validates as %v, want the requirement's refusal", err)
		}
	})

	t.Run("a list in a typed block with no entry", func(t *testing.T) {
		manifestWithEntries(t, map[string]string{"requirement": stagedBlockPlus()})
		if _, err := Parse(":::requirement{#r}\n- one\n:::\n"); err != nil {
			t.Fatalf("a requirement holding a list where requirement has an entry: %v", err)
		}
		if _, err := Parse(":::check{#c}\n- one\n:::\n"); !errors.Is(err, ErrSchema) || !strings.Contains(err.Error(), `typed block "check"`) {
			t.Fatalf("a check holding a list where check has no entry parses as %v, want the check's refusal", err)
		}
	})
}

// A list-only body, and every other corpus body whose first block is no paragraph, keeps its exact
// tree once the manifest reads a wider rule that takes it, as a decision's block+ does: Parse puts no
// empty paragraph ahead of the first block, Render writes it back, the Markdown reads back to the
// same tree, and the write's read-back of that rendering (WrittenReadBack) finds no misread.
func TestAListOnlyBodyKeepsItsExactTree(t *testing.T) {
	t.Parallel()
	for _, file := range widenedCorpus(t) {
		t.Run(file.name, func(t *testing.T) {
			doc := mustParse(t, file.markdown)
			Walk(doc, func(node *Node) bool {
				if node.Type != file.typ {
					return true
				}
				if first := node.Children[0]; first.Type == "paragraph" && len(first.Children) == 0 {
					t.Errorf("the %s %q reads holding an empty paragraph ahead of its %s", node.Type, node.ID(), BlockNoun(node.Children[1].Type))
				}
				return true
			})
			rendered, err := Render(doc)
			if err != nil {
				t.Fatalf("render: %v", err)
			}
			back, err := Parse(rendered)
			if err != nil {
				t.Fatalf("parse the rendering %q: %v", rendered, err)
			}
			if !back.Equal(doc) {
				t.Fatalf("the rendering %q reads back to another tree", rendered)
			}
			if _, _, err := ParseWrittenAsReplacement(file.markdown); err != nil {
				t.Fatalf("the write's read-back of the rendering: %v", err)
			}
		})
	}
}

// A paragraph-only block of a widened type renders the bytes a manifest with no entry renders, so a
// process of this build and one of the build before it write one tree alike under one renderer
// version: an empty paragraph the editor splits off ahead of the block's words (Enter at their
// start) is written as nothing, as the type's own paragraph+ writes it, and the rendering of a
// requirement is pinned as the build before this one writes it.
//
//nolint:paralleltest // it installs a manifest of its own.
func TestAParagraphOnlyBlockOpeningWithAnEmptyParagraphRendersAsWithNoEntry(t *testing.T) {
	blocks := map[string]string{
		"requirement": ":::requirement{#r}\nThe words.\n:::\n",
		"check":       ":::check{#c}\nThe words.\n:::\n",
		"plan_task":   ":::plan_task{#t}\nThe words.\n:::\n",
		"reading":     "::::decision{#d}\nThe decision.\n\n:::reading{#rd}\nThe words.\n:::\n::::\n",
	}
	trees := make(map[string]*Node, len(blocks))
	shipped := make(map[string]string, len(blocks))
	for _, typ := range widenedTypes {
		doc := mustParse(t, blocks[typ])
		Walk(doc, func(node *Node) bool {
			if node.Type == typ {
				node.Children = append([]*Node{{Type: "paragraph"}}, node.Children...)
			}
			return true
		})
		rendered, err := Render(doc)
		if err != nil {
			t.Fatalf("render the %s: %v", typ, err)
		}
		trees[typ], shipped[typ] = doc, rendered
	}
	if want := ":::requirement{#r}\nThe words.\n:::\n"; shipped["requirement"] != want {
		t.Errorf("the requirement renders %q, want %q", shipped["requirement"], want)
	}
	manifestWithEntries(t, map[string]string{})
	for _, typ := range widenedTypes {
		before, err := Render(trees[typ])
		if err != nil {
			t.Fatalf("render the %s with no entry: %v", typ, err)
		}
		if shipped[typ] != before {
			t.Errorf("the %s renders %q, and %q with no entry", typ, shipped[typ], before)
		}
	}
}

// The browser editor's engine reads each corpus file to the tree Go reads: gen.ts's headless
// engine, built with the shipped manifest, keeps each widened block typed with every block of its
// body, puts no empty paragraph ahead of a list-only body, and names each block as Go does. Each
// file is asked as a named-markdown question under its file name.
func TestContentVersionsReadAsTheBrowserEngineReadsThem(t *testing.T) {
	t.Parallel()
	files := widenedCorpus(t)
	names := make([]string, len(files))
	markdowns := make([]string, len(files))
	for index, file := range files {
		names[index], markdowns[index] = file.name, file.markdown
	}
	readings := engineNamedReadings(t, names, markdowns)
	for index, file := range files {
		t.Run(file.name, func(t *testing.T) {
			doc, err := ParseWithBlockIDs(file.markdown, counterBlockIDs())
			if err != nil {
				t.Fatalf("parse: %v", err)
			}
			engine := readings[index]
			if engine == nil {
				t.Fatal("the engine reads no tree Go's schema takes")
			}
			if !doc.EqualWithBlockIDs(engine) {
				goJSON, _ := doc.JSON()
				engineJSON, _ := engine.JSON()
				t.Errorf("Go reads\n%s\nthe engine\n%s", goJSON, engineJSON)
			}
		})
	}
}

// A content element is counted, read, refused as created and kept through the machinery every
// element has, for a core node as for a typed block: a test manifest gives list_item the wider rule
// block+. DocumentSince counts an item whose first child is a list, the read takes it, and the read
// of a manifest with no entry refuses it by the list item's fixed rule. A write that introduces it
// into a document without one is refused as the creation of that element, not by the fixed rule.
//
//nolint:paralleltest // it installs the process-wide manifest (manifestWithEntries).
func TestAContentVersionOnACoreNodeIsCountedWithNoNewCode(t *testing.T) {
	manifestWithEntries(t, map[string]string{"list_item": stagedBlockPlus()})
	const fixedRule = "list item requires a paragraph followed by blocks"
	tree := mustParse(t, "- - a nested item\n")
	outer := tree.Children[0].Children[0]
	if len(outer.Children) != 2 || outer.Children[1].Type != "bullet_list" {
		t.Fatalf("the outer item holds %s, want an empty paragraph and its list", BlockNames(outer.Children))
	}
	outer.Children = outer.Children[1:]

	if got := DocumentSince(tree); got != widenedContentSince() {
		t.Errorf("DocumentSince of an item opening with its list = %d, want %d", got, widenedContentSince())
	}
	if err := tree.Validate(); err != nil {
		t.Fatalf("the read of an item opening with its list: %v", err)
	}
	empty := crdt.New()
	emptyFragment := empty.GetXmlFragment("prosemirror")
	err := empty.TransactE(func(txn *crdt.Transaction) error {
		return Update(txn, emptyFragment, tree)
	})
	want := "this Dispatch build reads " + Element{Kind: ContentElement, Block: "list_item", Name: "block+"}.String() + " but cannot write it yet"
	if !errors.Is(err, ErrSchema) || !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), fixedRule) {
		t.Fatalf("a write of an item opening with its list into a document without one = %v, want ErrSchema saying %q", err, want)
	}

	stored := crdt.New()
	fragment := stored.GetXmlFragment("prosemirror")
	restore := CreateStagedForTest()
	err = stored.TransactE(func(txn *crdt.Transaction) error {
		return Update(txn, fragment, tree)
	})
	restore()
	if err != nil {
		t.Fatalf("a process told to create staged elements stores the item: %v", err)
	}
	read, err := Read(fragment)
	if err != nil {
		t.Fatalf("read the stored item: %v", err)
	}
	if !read.EqualWithBlockIDs(tree) {
		t.Fatalf("the stored item reads back otherwise")
	}

	t.Run("with no entry", func(t *testing.T) {
		manifestWithEntries(t, nil)
		if err := tree.Validate(); !errors.Is(err, ErrSchema) || !strings.Contains(err.Error(), fixedRule) {
			t.Errorf("validate an item opening with its list where list_item has no entry = %v, want %q", err, fixedRule)
		}
		if _, err := Read(fragment); !errors.Is(err, ErrSchema) || !strings.Contains(err.Error(), fixedRule) {
			t.Errorf("read the stored item where list_item has no entry = %v, want %q", err, fixedRule)
		}
	})
}

// compileManifest keeps an entry's rule itself, since the entries bypass the checks of the other
// elements' versions, and a store row reaches it with no JSON Schema check. Each invalid entry is
// refused naming the field or the node; a valid one compiles on a typed block and on list_item.
func TestACompiledContentVersionRefusesAnInvalidEntry(t *testing.T) {
	t.Parallel()
	e := widenedContentSince()
	entry := func(rule string, since int, creatable string) string {
		return fmt.Sprintf(`{%q:{"since":%d,"creatable_since":%s}}`, rule, since, creatable)
	}
	for _, row := range []struct {
		name, node, entries string
		says                []string
	}{
		{"since 0 and creatable_since null", "requirement", entry("block+", 0, "null"), []string{`content_versions "block+"`, "since 0"}},
		{"since 0 and creatable_since 0", "requirement", entry("block+", 0, "0"), []string{`content_versions "block+"`, "since 0"}},
		{"creatable_since 0", "requirement", entry("block+", e, "0"), []string{`content_versions "block+"`, "creatable_since 0"}},
		{"creatable_since before since", "requirement", entry("block+", e, strconv.Itoa(e-1)), []string{`content_versions "block+"`, fmt.Sprintf("creatable_since %d", e-1), fmt.Sprintf("since %d", e)}},
		{"since after the manifest's version", "requirement", entry("block+", e+1, "null"), []string{`content_versions "block+"`, fmt.Sprintf("since %d", e+1), fmt.Sprintf("version %d", e)}},
		{"a key that is no content rule", "requirement", entry("list+", e, "null"), []string{`content_versions`, `"list+"`, "no content rule"}},
		{"a key that is the type's own rule", "requirement", entry("paragraph+", e, "null"), []string{`content_versions`, `"paragraph+"`, "own content rule"}},
		{"an entry on the core node paragraph", "paragraph", entry("block+", e, "null"), []string{`node "paragraph"`, "content_versions"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			_, err := compileManifest(contentManifest(t, e, map[string]string{row.node: row.entries}))
			if err == nil {
				t.Fatalf("a manifest whose %s carries %s compiles, want it refused", row.node, row.entries)
			}
			for _, says := range row.says {
				if !strings.Contains(err.Error(), says) {
					t.Errorf("the refusal of %s on %s = %q, want it to say %q", row.entries, row.node, err, says)
				}
			}
		})
	}
	for _, node := range []string{"requirement", "list_item"} {
		if _, err := compileManifest(contentManifest(t, e, map[string]string{node: stagedBlockPlus()})); err != nil {
			t.Errorf("a manifest whose %s carries %s = %v, want it compiled", node, stagedBlockPlus(), err)
		}
	}
}

// A null creatable_since keeps the shape uncreatable at every manifest version, in a test manifest
// that gives the four widened types that entry (widenedEntries): no raise of the version for
// another element makes it creatable, and it raises nothing a reader is told it may be sent
// (SchemaCreatable). A number makes it creatable from that version, as any element's does.
//
//nolint:paralleltest // it installs the process-wide manifest at each version it reads (UseManifestForTest).
func TestAContentVersionIsNeverCreatableAtAnyVersion(t *testing.T) {
	runsAlone(t)
	requirement := widenedElement("requirement")
	install := func(t *testing.T, manifest []byte) {
		t.Helper()
		restore, err := UseManifestForTest(manifest)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(restore)
	}
	for _, version := range []int{widenedContentSince(), widenedContentSince() + 1, widenedContentSince() + 6} {
		t.Run(fmt.Sprintf("version %d", version), func(t *testing.T) {
			install(t, contentManifest(t, version, nil))
			without := SchemaCreatable()
			install(t, contentManifest(t, version, widenedEntries()))
			if ContentCreatable(requirement) {
				t.Errorf("ContentCreatable(%s) at version %d with creatable_since null = true", requirement, version)
			}
			if got := SchemaCreatable(); got != without {
				t.Errorf("SchemaCreatable() at version %d = %d with the null entries, %d without them", version, got, without)
			}
			if _, err := ParseForWrite(":::requirement{#r}\n- one\n:::\n", nil); !errors.Is(err, ErrSchema) || !strings.Contains(err.Error(), requirement.String()) {
				t.Errorf("a write of a requirement holding a list at version %d = %v, want it refused naming %s", version, err, requirement)
			}
		})
	}
	t.Run("creatable from the next version", func(t *testing.T) {
		next := widenedContentSince() + 1
		install(t, contentManifest(t, next, map[string]string{
			"requirement": fmt.Sprintf(`{"block+":{"since":%d,"creatable_since":%d}}`, widenedContentSince(), next),
		}))
		if !ContentCreatable(requirement) {
			t.Errorf("ContentCreatable(%s) at version %d with creatable_since %d = false", requirement, next, next)
		}
		if _, err := ParseForWrite(":::requirement{#r}\n- one\n:::\n", nil); err != nil {
			t.Errorf("a write of a requirement holding a list where the entry is creatable: %v", err)
		}
	})
}

// This release creates the content it reads: the shipped manifest gives each of the four widened
// types the entry block+, read and created from widenedContentSince, with no element versions of
// its own, so SchemaCreatable, the version a reader needs to read all this build writes, is that
// version. Each corpus file is written into no document and into a document that holds no such
// shape, and stored over an empty one, and a write beside one stored is taken.
func TestTheFourTypesCreateTheirBlockContentAtThisRelease(t *testing.T) {
	t.Parallel()
	if got := SchemaCreatable(); got != widenedContentSince() {
		t.Errorf("SchemaCreatable() = %d, want %d", got, widenedContentSince())
	}
	for _, typ := range widenedTypes {
		element := widenedElement(typ)
		entry, declared := element.ContentVersions()
		if since := widenedContentSince(); !declared || entry.Since != since || entry.CreatableSince == nil || *entry.CreatableSince != since {
			t.Errorf("%s.ContentVersions() = %+v, %t; want it read and created from version %d", element, entry, declared, since)
		}
		if !ContentCreatable(element) {
			t.Errorf("ContentCreatable(%s) = false at version %d", element, SchemaVersion())
		}
		if versions, declared := element.Versions(); declared {
			t.Errorf("%s.Versions() = %+v, true; want none, since its versions are its content_versions entry", element, versions)
		}
	}
	plain := mustParse(t, ":::ask{#a1}\nWhich day?\n\n- Friday\n- Monday\n:::\n")
	for _, file := range widenedCorpus(t) {
		t.Run(file.name, func(t *testing.T) {
			if _, err := ParseForWrite(file.markdown, nil); err != nil {
				t.Errorf("write it into no document: %v", err)
			}
			if _, err := ParseForWrite(file.markdown, plain); err != nil {
				t.Errorf("write it into a document that holds no such shape: %v", err)
			}
			stored := mustParse(t, file.markdown)
			empty := crdt.New()
			fragment := empty.GetXmlFragment("prosemirror")
			if err := empty.TransactE(func(txn *crdt.Transaction) error { return Update(txn, fragment, stored) }); err != nil {
				t.Errorf("store it over an empty document: %v", err)
			}
			if _, err := ParseForWrite(file.markdown+"\nMore.\n", stored); err != nil {
				t.Errorf("write beside it in a document that holds it: %v", err)
			}
		})
	}
}

// A move and an anchored insert, the transforms behind the edits route, hold the block they land
// in to the wider rule of its type where this build creates that shape (IntroducedContentBreak),
// as the browser editor's rule for such a type is the wider one. A list moved beside the paragraph
// of a requirement, or of a reading under a decision, a list inserted anchored on a requirement's
// paragraph, as the edits route weighs and writes it (insertDoesNotFit and landInsert in
// docs/edits.go), and one inserted into a requirement (InsertInto) are each taken into a document
// that holds no such shape. Each leaves the tree the browser editor reads from the corpus file the
// list came from (engineNamedReadings): the whole file for the requirement, its decision for the
// reading.
func TestAMoveAndAnAnchoredInsertReadTheWidenedRule(t *testing.T) {
	t.Parallel()
	names := []string{"content-versions-requirement-paragraph-then-list.md", "content-versions-reading-paragraph-then-list.md"}
	markdowns := make([]string, len(names))
	for index, name := range names {
		markdown, err := os.ReadFile(filepath.Join(contentVersionsCorpus, name))
		if err != nil {
			t.Fatal(err)
		}
		markdowns[index] = string(markdown)
	}
	editor := engineNamedReadings(t, names, markdowns)
	// unlisted is the corpus file at index read as Go reads it, with the list that its block of
	// type typ holds after that block's paragraph taken out: the tree, the block and the list.
	unlisted := func(t *testing.T, index int, typ string) (tree, block, list *Node) {
		t.Helper()
		tree, err := ParseWithBlockIDs(markdowns[index], counterBlockIDs())
		if err != nil {
			t.Fatalf("parse %s: %v", names[index], err)
		}
		Walk(tree, func(node *Node) bool {
			if block == nil && node.Type == typ {
				block = node
			}
			return block == nil
		})
		if block == nil || len(block.Children) != 2 || block.Children[0].Type != "paragraph" || block.Children[1].Type != "bullet_list" {
			t.Fatalf("%s holds no %s of a paragraph then a list", names[index], typ)
		}
		list = block.Children[1]
		block.Children = block.Children[:1]
		return tree, block, list
	}
	held := func(t *testing.T, tree *Node) {
		t.Helper()
		if got := ContentSince(tree); got != 0 {
			t.Fatalf("the document the write starts from holds widened content (ContentSince %d)", got)
		}
	}
	rendered := func(t *testing.T, list *Node) string {
		t.Helper()
		markdown, err := Render(&Node{Type: "doc", Children: []*Node{list}})
		if err != nil {
			t.Fatalf("render the list: %v", err)
		}
		return markdown
	}
	paragraphRange := func(t *testing.T, tree, block *Node) Range {
		t.Helper()
		r, err := blockRange(tree, block.Children[0].ID())
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	same := func(t *testing.T, what string, out, want *Node) {
		t.Helper()
		if !out.Equal(want) {
			outJSON, _ := out.JSON()
			wantJSON, _ := want.JSON()
			t.Errorf("%s leaves\n%s\nthe browser editor reads\n%s", what, outJSON, wantJSON)
		}
	}

	t.Run("a list moved into a requirement", func(t *testing.T) {
		tree, requirement, list := unlisted(t, 0, "requirement")
		tree.Children = append(tree.Children, list)
		held(t, tree)
		out, err := MoveBlock(tree, list.ID(), paragraphRange(t, tree, requirement), true)
		if err != nil {
			t.Fatalf("move the list beside the requirement's paragraph: %v", err)
		}
		same(t, "the move", out, editor[0])
	})

	t.Run("a list moved into a reading under a decision", func(t *testing.T) {
		tree, reading, list := unlisted(t, 1, "reading")
		tree.Children = []*Node{tree.Children[0], list}
		held(t, tree)
		out, err := MoveBlock(tree, list.ID(), paragraphRange(t, tree, reading), true)
		if err != nil {
			t.Fatalf("move the list beside the reading's paragraph: %v", err)
		}
		decision := *editor[1]
		decision.Children = editor[1].Children[:1]
		same(t, "the move", out, &decision)
	})

	t.Run("a list inserted anchored on a requirement's paragraph", func(t *testing.T) {
		tree, requirement, list := unlisted(t, 0, "requirement")
		held(t, tree)
		valid, err := ValidateDocument(tree, "test")
		if err != nil {
			t.Fatal(err)
		}
		boundary, err := valid.ListBoundary(paragraphRange(t, tree, requirement), true)
		if err != nil {
			t.Fatal(err)
		}
		if boundary.Holder == nil || boundary.Holder.Type != "requirement" || boundary.Holder.ID() != requirement.ID() {
			t.Fatalf("the boundary after the requirement's paragraph lands in %v, want the requirement", boundary.Holder)
		}
		with, err := ParseFragmentInto(rendered(t, list), boundary.Holder.Type, NewWriteBudget(), tree)
		if err != nil {
			t.Fatalf("read the list as a requirement's content: %v", err)
		}
		holder := boundary.Holder
		if rule, broken := IntroducedContentBreak(holder, func() []*Node {
			return slices.Concat(holder.Children[:boundary.Index], with.Children, holder.Children[boundary.Index:])
		}); broken != "" {
			t.Fatalf("the insert breaks the requirement's rule %s with %s", rule, broken)
		}
		out, err := valid.Splice(Range{From: boundary.Position, To: boundary.Position}, with)
		if err != nil {
			t.Fatalf("write the list at the boundary: %v", err)
		}
		same(t, "the insert", out, editor[0])
	})

	t.Run("a list inserted into a requirement", func(t *testing.T) {
		tree, requirement, list := unlisted(t, 0, "requirement")
		held(t, tree)
		valid, err := ValidateDocument(tree, "test")
		if err != nil {
			t.Fatal(err)
		}
		out, _, err := valid.InsertInto(requirement.ID(), func(parent string) (*Node, error) {
			return ParseFragmentInto(rendered(t, list), parent, NewWriteBudget(), tree)
		})
		if err != nil {
			t.Fatalf("insert the list into the requirement: %v", err)
		}
		same(t, "the insert", out, editor[0])
	})
}

// ContentSince is the highest since among the content elements a document holds, and 0 where it
// holds none: a paragraph-only requirement is no such element.
func TestContentSinceIsTheHighestSinceOfAHeldShape(t *testing.T) {
	t.Parallel()
	if got := ContentSince(mustParse(t, ":::requirement{#r}\nThe rule.\n:::\n")); got != 0 {
		t.Errorf("ContentSince of a paragraph-only requirement = %d, want 0", got)
	}
	if got := ContentSince(mustParse(t, "Intro.\n\n:::requirement{#r}\nThe rule.\n\n- one\n:::\n")); got != widenedContentSince() {
		t.Errorf("ContentSince of a requirement holding a list = %d, want %d", got, widenedContentSince())
	}
	if got := ContentSince(nil); got != 0 {
		t.Errorf("ContentSince(nil) = %d, want 0", got)
	}
}

// BlockFacts is one walk of one block: the content elements it holds, each once. A paragraph-only
// requirement gives no shape, a requirement holding a list gives its element, a decision whose two
// readings hold lists gives the reading's element once, and a block holding an attribute of a later
// version gives no shape.
func TestBlockFactsIsTheShapesOfOneBlock(t *testing.T) {
	t.Parallel()
	reading := mustParse(t, "::::decision{#d}\nThe call.\n\n:::reading{#a}\n- one\n:::\n\n:::reading{#b}\n- two\n:::\n::::\n")
	for _, row := range []struct {
		name   string
		block  *Node
		shapes []Element
	}{
		{"a paragraph-only requirement", mustParse(t, ":::requirement{#r}\nThe rule.\n:::\n").Children[0], nil},
		{"a requirement holding a list", mustParse(t, ":::requirement{#r}\n- one\n:::\n").Children[0], []Element{widenedElement("requirement")}},
		{"a decision whose readings hold lists", reading.Children[0], []Element{widenedElement("reading")}},
		{"a plan task holding a size", mustParse(t, ":::plan_task{#t size=\"90\"}\nDo it.\n:::\n").Children[0], nil},
	} {
		if shapes := BlockFacts(row.block); !slices.Equal(shapes, row.shapes) {
			t.Errorf("BlockFacts(%s) = %v; want %v", row.name, shapes, row.shapes)
		}
	}
	if shapes := BlockFacts(nil); shapes != nil {
		t.Errorf("BlockFacts(nil) = %v; want no shape", shapes)
	}
}

// WidenedBlocks is the id of each block whose own children break its type's own rule and keep a
// wider one, in document order, each once. Each corpus file, with a paragraph-only block of its
// type after its own, lists each of its widened blocks and nothing else: not the paragraph-only
// block, and not the decision or the ask a reading of a list stands in, which holds a shape only in
// its reading.
func TestWidenedBlocksAreTheBlocksPastTheirBaseRule(t *testing.T) {
	t.Parallel()
	widened := map[string][]string{
		"content-versions-requirement-paragraph-then-list.md": {"r-paragraph-then-list"},
		"content-versions-requirement-list-only.md":           {"r-list-only"},
		"content-versions-requirement-nested-list.md":         {"r-nested-list"},
		"content-versions-requirement-heading-quote-code.md":  {"r-heading-quote-code"},
		"content-versions-check-paragraph-then-list.md":       {"c-paragraph-then-list"},
		"content-versions-check-list-only.md":                 {"c-list-only"},
		"content-versions-check-nested-list.md":               {"c-nested-list"},
		"content-versions-check-heading-quote-code.md":        {"c-heading-quote-code"},
		"content-versions-plan_task-paragraph-then-list.md":   {"t-paragraph-then-list"},
		"content-versions-plan_task-list-only.md":             {"t-list-only"},
		"content-versions-plan_task-nested-list.md":           {"t-nested-list"},
		"content-versions-plan_task-heading-quote-code.md":    {"t-heading-quote-code"},
		"content-versions-reading-paragraph-then-list.md":     {"rd-paragraph-then-list-decision", "rd-paragraph-then-list-ask"},
		"content-versions-reading-list-only.md":               {"rd-list-only-decision", "rd-list-only-ask"},
		"content-versions-reading-nested-list.md":             {"rd-nested-list-decision", "rd-nested-list-ask"},
		"content-versions-reading-heading-quote-code.md":      {"rd-heading-quote-code-decision", "rd-heading-quote-code-ask"},
		"content-versions-requirement-table.md":               {"r-table"},
		"content-versions-check-table.md":                     {"c-table"},
		"content-versions-plan_task-table.md":                 {"t-table"},
		"content-versions-reading-table.md":                   {"rd-table-decision", "rd-table-ask"},
		"content-versions-requirement-nested-typed-block.md":  {"r-nested-typed-block"},
		"content-versions-check-nested-typed-block.md":        {"c-nested-typed-block"},
		"content-versions-plan_task-nested-typed-block.md":    {"t-nested-typed-block"},
		"content-versions-reading-nested-typed-block.md":      {"rd-nested-typed-block-decision", "rd-nested-typed-block-ask"},
	}
	plain := map[string]string{
		"requirement": ":::requirement{#plain}\nA paragraph-only requirement.\n:::\n",
		"check":       ":::check{#plain}\nA paragraph-only check.\n:::\n",
		"plan_task":   ":::plan_task{#plain}\nA paragraph-only plan task.\n:::\n",
		"reading":     "::::decision{#plain-decision}\nA decision.\n\n:::reading{#plain}\nA paragraph-only reading.\n:::\n::::\n",
	}
	for _, file := range widenedCorpus(t) {
		want, written := widened[file.name]
		if !written {
			t.Errorf("%s has no expected ids in this row", file.name)
			continue
		}
		got := WidenedBlocks(mustParse(t, file.markdown+"\n"+plain[file.typ]))
		if slices.Contains(got, "plain") {
			t.Errorf("WidenedBlocks of %s lists its paragraph-only %s, plain", file.name, file.typ)
		}
		if file.typ == "reading" {
			for _, holder := range []string{"d-" + file.shape, "q-" + file.shape} {
				if slices.Contains(got, holder) {
					t.Errorf("WidenedBlocks of %s lists %s, whose own children are no list: only its reading holds one", file.name, holder)
				}
			}
		}
		if !slices.Equal(got, want) {
			t.Errorf("WidenedBlocks of %s = %v; want %v", file.name, got, want)
		}
	}
	if got := WidenedBlocks(nil); got != nil {
		t.Errorf("WidenedBlocks(nil) = %v; want none", got)
	}
}

// A store a later release migrated (two versions on, the entry created there) installed on a
// build of widenedContentSince keeps the entry with its creatable_since as stored, so this build
// reads the shape and creates none; an entry read only from a later version goes.
// ManifestAsOfForTest, the same projection for a test, keeps the entry alike. The store here gives
// requirement and check an entry and no other type one.
//
//nolint:paralleltest // it installs the process-wide manifest of a later release (UseManifestForTest).
func TestAStoreOfALaterReleaseKeepsTheEntryUncreatable(t *testing.T) {
	runsAlone(t)
	since := widenedContentSince()
	later := since + 2
	var value BlockSchema
	if err := json.Unmarshal(blockSchemaJSON, &value); err != nil {
		t.Fatal(err)
	}
	value.Version = later
	value.Types = slices.Clone(value.Types)
	for index := range value.Types {
		switch value.Types[index].Name {
		case "requirement":
			value.Types[index].ContentVersions = map[string]BlockContentVersions{"block+": {Since: since, CreatableSince: new(later)}}
		case "check":
			value.Types[index].ContentVersions = map[string]BlockContentVersions{"block+": {Since: later, CreatableSince: new(later)}}
		default:
			value.Types[index].ContentVersions = nil
		}
	}
	held := func(t *testing.T, manifest BlockSchema) {
		t.Helper()
		entries := map[string]map[string]BlockContentVersions{}
		for _, typ := range manifest.Types {
			if len(typ.ContentVersions) > 0 {
				entries[typ.Name] = typ.ContentVersions
			}
		}
		entry, kept := entries["requirement"]["block+"]
		if len(entries) != 1 || !kept || entry.Since != since || entry.CreatableSince == nil || *entry.CreatableSince != later {
			t.Errorf("the manifest as of version %d holds the entries %v, want requirement's block+ alone, since %d and creatable_since %d", since, entries, since, later)
		}
	}

	read := asOfVersion(value, since)
	held(t, read)
	encoded, err := json.Marshal(read)
	if err != nil {
		t.Fatal(err)
	}
	restore, err := UseManifestForTest(encoded)
	if err != nil {
		t.Fatalf("install the store as of version %d: %v", since, err)
	}
	t.Cleanup(restore)
	requirement := widenedElement("requirement")
	if ContentCreatable(requirement) {
		t.Errorf("ContentCreatable(%s) as of version %d with creatable_since %d = true", requirement, since, later)
	}
	if entry, declared := requirement.ContentVersions(); !declared || entry.Since != since || entry.CreatableSince == nil || *entry.CreatableSince != later {
		t.Errorf("%s.ContentVersions() = %+v, %t", requirement, entry, declared)
	}
	if _, declared := widenedElement("check").ContentVersions(); declared {
		t.Errorf("the manifest as of version %d declares check's entry, which version %d adds", since, later)
	}
	const markdown = ":::requirement{#r}\n- one\n:::\n"
	if _, err := Parse(markdown); err != nil {
		t.Errorf("read a requirement holding a list: %v", err)
	}
	if _, err := ParseForWrite(markdown, nil); !errors.Is(err, ErrSchema) || !strings.Contains(err.Error(), requirement.String()) {
		t.Errorf("a write of a requirement holding a list = %v, want it refused naming %s", err, requirement)
	}

	restoreSchema, err := SetBlockSchemaForTest(value)
	if err != nil {
		t.Fatalf("install the store of version %d: %v", later, err)
	}
	t.Cleanup(restoreSchema)
	var asOf BlockSchema
	if err := json.Unmarshal(manifestAsOf(t, since), &asOf); err != nil {
		t.Fatal(err)
	}
	held(t, asOf)
}

// Under a test manifest whose four entries keep creatable_since null (widenedEntries), the content
// element is an element this build reads but may not create (the shared test above): a requirement
// holding a list reads, and no writer introduces one into a document that holds none, while each
// writer takes one beside a requirement that holds one already. A move never introduces one, since
// a move is held to the base rule where this build creates no wider shape, and a deletion or a
// replacement that leaves one out is taken, the document's last one included. A paragraph-only
// requirement is still created and edited.
func contentElementIsReadAndNeverCreated(t *testing.T) {
	manifestWithEntries(t, widenedEntries())
	const instruction = "but cannot write it yet, and no block schema version creates it yet. Remove it from your markdown"
	refused := func(t *testing.T, what string, err error) {
		t.Helper()
		if want := widenedElement("requirement").String(); !errors.Is(err, ErrSchema) || !strings.Contains(err.Error(), want) || !strings.Contains(err.Error(), instruction) {
			t.Errorf("%s: error = %v, want ErrSchema naming %s and saying %q", what, err, want, instruction)
		}
	}
	taken := func(t *testing.T, what string, err error) {
		t.Helper()
		if err != nil {
			t.Errorf("%s: %v", what, err)
		}
	}
	const plain = ":::requirement{#r-one}\nThe rule.\n:::\n"
	const widened = ":::requirement{#r-list}\nThe rule.\n\n- one\n- two\n:::\n"
	const besideWidened = widened + "\n:::requirement{#r-two}\nAnother rule.\n:::\n"
	valid := func(t *testing.T, markdown string) ValidDocument {
		t.Helper()
		doc, err := ValidateDocument(mustParse(t, markdown), "test")
		if err != nil {
			t.Fatal(err)
		}
		return doc
	}
	quote := func(t *testing.T, doc ValidDocument, text string) Range {
		t.Helper()
		r, err := FindQuote(doc.doc, text, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	holdsList := func(doc *Node, id string) bool {
		path, _, found := findBlock(doc, id)
		return found && slices.ContainsFunc(nodeAtPath(doc, path).Children, func(child *Node) bool { return child.Type == "bullet_list" })
	}
	list := func(t *testing.T) *Node { return mustParse(t, "- three\n- four\n") }

	if _, err := Parse(widened); err != nil {
		t.Fatalf("read a requirement holding a list: %v", err)
	}

	t.Run("ParseForWrite", func(t *testing.T) {
		_, err := ParseForWrite(widened, nil)
		refused(t, "write a requirement holding a list", err)
		_, err = ParseForWrite(besideWidened+"\n:::requirement{#r-three}\n- five\n:::\n", mustParse(t, besideWidened))
		taken(t, "write a second list beside a held one", err)
	})

	t.Run("Update", func(t *testing.T) {
		empty := crdt.New()
		emptyFragment := empty.GetXmlFragment("prosemirror")
		err := empty.TransactE(func(txn *crdt.Transaction) error {
			return Update(txn, emptyFragment, mustParse(t, widened))
		})
		refused(t, "write a tree holding a requirement with a list over a document without one", err)
		stored := crdt.New()
		fragment := stored.GetXmlFragment("prosemirror")
		held := mustParse(t, besideWidened)
		if err := stored.TransactE(func(txn *crdt.Transaction) error { return UpdateHolding(txn, fragment, held, held) }); err != nil {
			t.Fatalf("seed a document holding a requirement with a list: %v", err)
		}
		next := mustParse(t, besideWidened+"\n:::requirement{#r-three}\n- five\n:::\n")
		taken(t, "write a second list beside a held one", stored.TransactE(func(txn *crdt.Transaction) error { return Update(txn, fragment, next) }))
	})

	t.Run("Splice", func(t *testing.T) {
		doc := valid(t, plain)
		with := mustParse(t, ":::requirement{#r-new}\n- three\n:::\n")
		_, err := doc.Splice(quote(t, doc, "The rule."), with)
		refused(t, "splice a requirement holding a list into a document without one", err)
		held := valid(t, besideWidened)
		_, err = held.Splice(quote(t, held, "Another rule."), with)
		taken(t, "splice a requirement holding a list beside a held one", err)
	})

	t.Run("the splice fit", func(t *testing.T) {
		replace := func(t *testing.T, markdown, text string) (*Node, error) {
			t.Helper()
			doc := valid(t, markdown)
			return doc.Splice(quote(t, doc, text), list(t))
		}
		var mainOut *Node
		var mainErr error
		t.Run("main", func(t *testing.T) {
			manifestWithEntries(t, nil)
			mainOut, mainErr = replace(t, plain, "The rule.")
		})
		out, err := replace(t, plain, "The rule.")
		if (err == nil) != (mainErr == nil) || err == nil && !out.Equal(mainOut) {
			t.Errorf("a list replacing a one-paragraph requirement's text = %v (%v), want main's %v (%v)", out, err, mainOut, mainErr)
		}
		if err == nil && holdsList(out, "r-one") {
			t.Errorf("a list replacing a one-paragraph requirement's text lands inside it, in a document that holds no such shape")
		}
		out, err = replace(t, besideWidened, "Another rule.")
		if err != nil || !holdsList(out, "r-two") {
			t.Errorf("a list replacing a requirement's text beside a held one = %v, want it inside the requirement", err)
		}
	})

	t.Run("InsertInto", func(t *testing.T) {
		insert := func(t *testing.T, markdown, into string) (*Node, error) {
			t.Helper()
			doc := valid(t, markdown)
			out, _, err := doc.InsertInto(into, func(parent string) (*Node, error) {
				return ParseFragmentInto("- three\n- four\n", parent, NewWriteBudget(), doc.doc)
			})
			return out, err
		}
		_, err := insert(t, plain, "r-one")
		refused(t, "insert a list into a requirement in a document without one", err)
		out, err := insert(t, besideWidened, "r-two")
		taken(t, "insert a list into a requirement beside a held one", err)
		if err == nil && !holdsList(out, "r-two") {
			t.Errorf("the insert beside a held one left r-two without the list")
		}
	})

	t.Run("InsertAt", func(t *testing.T) {
		insert := func(t *testing.T, markdown, text string) (*Node, error) {
			t.Helper()
			doc := valid(t, markdown)
			boundary, err := doc.BlockBoundary(quote(t, doc, text), true)
			if err != nil {
				t.Fatal(err)
			}
			if boundary.Holder == nil || boundary.Holder.Type != "requirement" {
				t.Fatalf("the boundary after %q lands in %v, want its requirement", text, boundary.Holder)
			}
			return doc.InsertAt(boundary, list(t))
		}
		_, err := insert(t, plain, "The rule.")
		refused(t, "insert a list at a requirement's paragraph in a document without one", err)
		out, err := insert(t, besideWidened, "Another rule.")
		taken(t, "insert a list at a requirement's paragraph beside a held one", err)
		if err == nil && !holdsList(out, "r-two") {
			t.Errorf("the insert beside a held one left r-two without the list")
		}
	})

	t.Run("SetBlockBody", func(t *testing.T) {
		body := mustParse(t, "The rule.\n\n- three\n").Children
		_, err := SetBlockBody(mustParse(t, plain), "r-one", body, nil)
		refused(t, "set a requirement's body to a paragraph and a list in a document without one", err)
		_, err = SetBlockBody(mustParse(t, besideWidened), "r-two", body, nil)
		taken(t, "set a requirement's body to a paragraph and a list beside a held one", err)
	})

	t.Run("RetypeBlock", func(t *testing.T) {
		const decision = ":::decision{#d}\nThe call.\n\n- one\n- two\n:::\n"
		_, err := RetypeBlock(mustParse(t, decision), "d", "requirement", nil)
		refused(t, "retype a decision holding a list as a requirement in a document without one", err)
		_, err = RetypeBlock(mustParse(t, decision+"\n"+widened), "d", "requirement", nil)
		taken(t, "retype a decision holding a list as a requirement beside a held one", err)
	})

	t.Run("MoveBlock", func(t *testing.T) {
		doc := mustParse(t, plain+"\n- three\n- four\n")
		into := quote(t, valid(t, plain+"\n- three\n- four\n"), "The rule.")
		var misfit *MoveDoesNotFitError
		if _, err := MoveBlock(doc, doc.Children[1].ID(), into, true); !errors.As(err, &misfit) {
			t.Errorf("move a list into a paragraph-only requirement = %v, want MoveDoesNotFitError", err)
		}
		const around = "Intro.\n\n" + widened + "\nOutro.\n"
		out, err := MoveBlock(mustParse(t, around), "r-list", quote(t, valid(t, around), "Outro."), true)
		if err != nil {
			t.Fatalf("move the document's only requirement holding a list to another top-level place: %v", err)
		}
		if last := out.Children[len(out.Children)-1]; last.Type != "requirement" || last.ID() != "r-list" || !holdsList(out, "r-list") {
			t.Errorf("the moved requirement stands as %s %q, want r-list with its list last", last.Type, last.ID())
		}
	})

	t.Run("a deletion", func(t *testing.T) {
		const around = "Intro.\n\n" + widened + "\nOutro.\n"
		out, err := DeleteBlock(mustParse(t, around), "r-list")
		taken(t, "delete the document's last requirement holding a list", err)
		if err == nil && ContentSince(out) != 0 {
			t.Errorf("the deletion left a content shape")
		}
		stored := crdt.New()
		fragment := stored.GetXmlFragment("prosemirror")
		held := mustParse(t, around)
		if err := stored.TransactE(func(txn *crdt.Transaction) error { return UpdateHolding(txn, fragment, held, held) }); err != nil {
			t.Fatalf("seed a document holding a requirement with a list: %v", err)
		}
		without, err := ParseForWrite("Intro.\n\nOutro.\n", held)
		taken(t, "write Markdown that leaves the requirement out", err)
		taken(t, "store Markdown that leaves the requirement out", stored.TransactE(func(txn *crdt.Transaction) error { return Update(txn, fragment, without) }))
	})

	t.Run("a paragraph-only requirement", func(t *testing.T) {
		doc, err := ParseForWrite(plain, nil)
		taken(t, "write a paragraph-only requirement", err)
		if err == nil {
			_, err = SetBlockBody(doc, "r-one", mustParse(t, "The new rule.\n\nIts second paragraph.\n").Children, nil)
			taken(t, "edit a paragraph-only requirement", err)
		}
	})
}
