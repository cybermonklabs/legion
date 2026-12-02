//go:build testhooks

package pmdoc

import (
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/reearth/ygo/crdt"
)

// useTestBlockSchema makes value the block schema for the rest of t, restoring the one before by
// a t.Cleanup (pmdoctest.UseBlockSchema, which this package's tests cannot import). The schema is
// the whole process's, so a test that calls this runs alone (runsAlone).
func useTestBlockSchema(t testing.TB, value BlockSchema) {
	t.Helper()
	runsAlone(t)
	restore, err := SetBlockSchemaForTest(value)
	if err != nil {
		t.Fatalf("use test block schema: %v", err)
	}
	t.Cleanup(restore)
}

// A block[] attribute's name is the kind of the links it makes, so it is one `?kind=` can name and
// never a structural edge kind; its targets are types whose blocks the link graph holds; only it
// carries targets. The shipped schema declares four: a plan task's serves, needs and parent, the
// first of which a check shares, and the shaped a decision and an ask share.
func TestABlockPointerSchemaDeclaresANameAndTargets(t *testing.T) {
	if kinds := LinkKinds(); !slices.Equal(kinds, []string{"needs", "parent", "serves", "shaped"}) {
		t.Fatalf("the shipped schema's link kinds = %v, want needs, parent, serves and shaped", kinds)
	}
	if err := validateBlockSchema(blockPointerTestSchema(nil)); err != nil {
		t.Fatalf("validate the test schema: %v", err)
	}
	pointer := func(targets ...string) BlockAttributeSchema {
		return BlockAttributeSchema{Kind: BlockAttributeBlockList, Targets: targets}
	}
	for _, targets := range [][]string{nil, {}, {"requirement", "claim", "callout", "paragraph", "heading", "table", "blockquote", "bullet_list", "code_block"}} {
		if err := validateBlockSchema(blockPointerTestSchema(oneAttribute("serves", pointer(targets...)))); err != nil {
			t.Errorf("targets %v: %v, want valid", targets, err)
		}
	}
	refused := map[string]BlockAttributes{
		"a name that is not lower case":            oneAttribute("Serves", pointer("requirement")),
		"a name that is a structural kind":         oneAttribute("mentions", pointer("requirement")),
		"a name that is the blocks' own kind":      oneAttribute("part_of", pointer("requirement")),
		"a target the schema does not declare":     oneAttribute("serves", pointer("nope")),
		"a list item target":                       oneAttribute("serves", pointer("list_item")),
		"a table cell target":                      oneAttribute("serves", pointer("table_cell")),
		"targets on a string array":                oneAttribute("serves", BlockAttributeSchema{Kind: BlockAttributeStringList, Targets: []string{"requirement"}}),
		"a default pointing at a block":            oneAttribute("serves", BlockAttributeSchema{Kind: BlockAttributeBlockList, Default: []string{"dispatch://CORE-1/spec#b-x"}}),
		"a default that is not a block reference":  oneAttribute("serves", BlockAttributeSchema{Kind: BlockAttributeBlockList, Default: []string{"x"}}),
		"a default that is not an array of string": oneAttribute("serves", BlockAttributeSchema{Kind: BlockAttributeBlockList, Default: "dispatch://CORE-1/spec#b-x"}),
	}
	for name, attributes := range refused {
		if err := validateBlockSchema(blockPointerTestSchema(attributes)); err == nil {
			t.Errorf("%s: the schema validates, want it refused", name)
		}
	}
	if err := validateBlockSchema(blockPointerTestSchema(oneAttribute("serves", BlockAttributeSchema{Kind: BlockAttributeBlockList, Default: []string{}}))); err != nil {
		t.Errorf("an empty default: %v, want valid", err)
	}

	twice := blockPointerTestSchema(nil)
	twice.Types = append(twice.Types, BlockTypeSchema{Name: "proof", Content: BlockContentParagraphs, Render: "host", Attributes: BlockAttributes{
		{Name: "serves", BlockAttributeSchema: pointer()},
		{Name: "note", BlockAttributeSchema: BlockAttributeSchema{Kind: BlockAttributeString}},
	}})
	useTestBlockSchema(t, twice)
	if kinds := LinkKinds(); !slices.Equal(kinds, []string{"needs", "parent", "serves", "shaped"}) {
		t.Fatalf("link kinds of the types declaring serves = %v, want [needs parent serves shaped], serves once", kinds)
	}
	var served BlockSchema
	if err := json.Unmarshal(SchemaJSON(), &served); err != nil || len(served.Types) != len(twice.Types) {
		t.Fatalf("the served schema = %d types (%v), want the swapped schema's %d", len(served.Types), err, len(twice.Types))
	}
}

// A claim's pointers are written in its opening line as markdown reads them, refused by name when
// malformed, and kept through the browser's Yjs document.
func TestABlockPointerAttributeRoundTripsThroughMarkdownAndYjs(t *testing.T) {
	useTestBlockSchema(t, blockPointerTestSchema(nil))
	const (
		first  = "dispatch://CORE-1/spec#b-r1"
		second = "dispatch://CORE/artifact/handbook-md#b-d%C3%A9cision%3A1@v3"
	)
	for _, tc := range []struct {
		markdown string
		want     []string
	}{
		{":::claim{#c1 serves=\"" + first + " " + second + "\"}\nIt holds.\n:::\n", []string{first, second}},
		{":::claim{#c1 serves=\"\"}\nIt holds.\n:::\n", []string{}},
	} {
		tree, err := Parse(tc.markdown)
		if err != nil {
			t.Fatalf("parse %q: %v", tc.markdown, err)
		}
		if got := tree.Children[0].Attrs.Block["serves"]; !reflect.DeepEqual(got, tc.want) {
			t.Fatalf("parsed serves = %#v, want %#v", got, tc.want)
		}
		if rendered, err := Render(tree); err != nil || rendered != tc.markdown {
			t.Fatalf("render = %q, %v; want %q", rendered, err, tc.markdown)
		}
		doc := crdt.New()
		fragment := doc.GetXmlFragment("prosemirror")
		if err := doc.TransactE(func(txn *crdt.Transaction) error {
			return Update(txn, fragment, tree)
		}); err != nil {
			t.Fatalf("write claim to Yjs: %v", err)
		}
		reloaded := crdt.New()
		if err := crdt.ApplyUpdateV1(reloaded, crdt.EncodeStateAsUpdateV1(doc, nil), nil); err != nil {
			t.Fatalf("reload claim update: %v", err)
		}
		read, err := Read(reloaded.GetXmlFragment("prosemirror"))
		if err != nil {
			t.Fatalf("read claim from Yjs: %v", err)
		}
		if err := read.Validate(); err != nil {
			t.Fatalf("the claim read from Yjs is outside the schema: %v", err)
		}
		if rendered, err := Render(read); err != nil || rendered != tc.markdown {
			t.Fatalf("Yjs claim round-trip = %q, %v; want %q", rendered, err, tc.markdown)
		}
	}
	const malformed = "dispatch://CORE-1/artifact/spec#b-r1"
	_, err := Parse(":::claim{#c1 serves=\"" + malformed + "\"}\nIt holds.\n:::\n")
	if !errors.Is(err, ErrSchema) || !strings.Contains(err.Error(), `"serves"`) || !strings.Contains(err.Error(), malformed) {
		t.Fatalf("parse a malformed pointer = %v, want a schema refusal naming serves and %s", err, malformed)
	}
}
