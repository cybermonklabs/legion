package pmdoc

import (
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
)

// contentVersionsCorpus holds the Markdown of each node type that a manifest gives
// content_versions: for each shape of contentVersionShapes, content-versions-<type>-<shape>.md
// holds blocks of that type whose children keep the wider rule and break the type's own, each
// with a word late in its lists (late-<type>-<n>) that no other file holds, which a bounded
// reader cuts and a full-text reader keeps. A type that names parents stands under each of
// them in every file.
const contentVersionsCorpus = "testdata/content-versions"

// contentVersionShapes is each shape of a widened block that its corpus holds: a paragraph then a
// bullet list; a list and nothing else; an ordered list nested in a bullet list beside a task
// item; and a heading, a blockquote holding a list, and a code block.
var contentVersionShapes = []string{"paragraph-then-list", "list-only", "nested-list", "heading-quote-code"}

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
		manifest := withContentVersions(t, blockSchemaJSON, staged, "reading")
		under := map[string]string{
			"paragraph-then-list": "::::decision{#d}\nWords.\n\n:::reading{#r}\n- late-reading-1\n:::\n::::\n",
			"list-only":           "::::ask{#q}\nWords?\n\n:::reading{#r}\n- late-reading-2\n:::\n::::\n",
			"nested-list":         "::::decision{#d}\nWords.\n::::\n\n::::ask{#q}\nWords?\n::::\n",
			"heading-quote-code":  "::::decision{#d}\nWords.\n\n:::reading{#r}\n- late-check-1\n:::\n::::\n\n::::ask{#q}\nWords?\n\n:::reading{#s}\n- a\n:::\n::::\n",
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
		if err := json.Unmarshal(withContentVersions(t, blockSchemaJSON, entries, "requirement", "list_item"), &value); err != nil {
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
