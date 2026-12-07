package pmdoc

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"
)

// The tests of the lossless exchange form (ExchangeFormat). Two kinds of document go through it:
// every corpus document as the headless editor reads it (testdata/fixtures.json, the shared engine
// fixtures of testdata/corpus), and the schema fixture (exchangeSchemaFixture), Markdown in the
// shared grammar the parser reads, holding every block class, inline node and mark of the schema
// the head installs and every typed attribute in every state, with the shapes only a tree holds
// added to the tree the parser made of it. Their subtests rt.codec-inventory, rt.codec-bytes,
// rt.ids-all-structural and rt.metadata are supporting cases of c-round-trip: they prove the codec,
// not an import, which writes through a store.

var exchangeTestHeader = ExchangeHeader{Base: "tx-41", Document: "CORE-1/spec"}

// exchangeRevisionOf is the base revision the tests give each block, so that a block's revision
// read back names the block it was written for.
func exchangeRevisionOf(blockID string) string { return "r:" + blockID }

func renderExchangeForTest(t *testing.T, doc *Node) string {
	t.Helper()
	exchange, err := RenderExchange(doc, exchangeTestHeader, exchangeRevisionOf)
	if err != nil {
		t.Fatalf("RenderExchange: %v", err)
	}
	return exchange
}

func parseExchangeForTest(t *testing.T, exchange string) Exchange {
	t.Helper()
	read, err := ParseExchange(exchange, exchangeTestHeader.Document, NewWriteBudget())
	if err != nil {
		t.Fatalf("ParseExchange: %v\n%s", err, exchange)
	}
	return read
}

// engineTrees is every corpus document as the headless editor reads it, with the id it gave each
// block.
func engineTrees(t *testing.T) []namedTree {
	t.Helper()
	fixtures := loadFixtures(t)
	trees := make([]namedTree, 0, len(fixtures))
	for _, fx := range fixtures {
		tree, err := FromJSON(fx.PMJSON)
		if err != nil {
			t.Fatalf("%s: %v", fx.Name, err)
		}
		trees = append(trees, namedTree{name: fx.Name, tree: tree})
	}
	return trees
}

// exchangeDifference is the first way got, an exchange read back, holds a block of want otherwise
// than want does, or "" where it holds every one as want does: a block of another type or id, an
// attribute lost, gained or of another value, each by its presence, so a null held is not an
// attribute left out, another count of blocks, or a textblock whose content differs. The trees are
// walked in step, so the answer names the block where they part.
func exchangeDifference(want, got *Node) string {
	name := "the document"
	if want.Type != "doc" {
		name = fmt.Sprintf("%s %q", want.Type, want.Attrs[BlockIDAttr])
	}
	if got.Type != want.Type || !reflect.DeepEqual(got.Attrs[BlockIDAttr], want.Attrs[BlockIDAttr]) {
		return fmt.Sprintf("%s reads back as %s %q", name, got.Type, got.Attrs[BlockIDAttr])
	}
	for _, key := range slices.Sorted(maps.Keys(want.Attrs)) {
		held, ok := got.Attrs[key]
		if !ok {
			return fmt.Sprintf("%s lost attribute %q, %#v", name, key, want.Attrs[key])
		}
		if !reflect.DeepEqual(normalizeJSON(held), normalizeJSON(want.Attrs[key])) {
			return fmt.Sprintf("attribute %q of %s is %#v, read back as %#v", key, name, want.Attrs[key], held)
		}
	}
	for _, key := range slices.Sorted(maps.Keys(got.Attrs)) {
		if _, ok := want.Attrs[key]; !ok {
			return fmt.Sprintf("%s gained attribute %q, %#v", name, key, got.Attrs[key])
		}
	}
	wantBlocks, wantContent := splitExchangeContent(want.Children)
	gotBlocks, gotContent := splitExchangeContent(got.Children)
	if !(&Node{Type: "doc", Children: wantContent}).Equal(&Node{Type: "doc", Children: gotContent}) {
		return fmt.Sprintf("the text of %s reads back otherwise: %s, read back as %s", name, inlineJSON(wantContent), inlineJSON(gotContent))
	}
	if len(gotBlocks) != len(wantBlocks) {
		return fmt.Sprintf("%s holds %d blocks, read back holding %d", name, len(wantBlocks), len(gotBlocks))
	}
	for index := range wantBlocks {
		if difference := exchangeDifference(wantBlocks[index], gotBlocks[index]); difference != "" {
			return difference
		}
	}
	return ""
}

func splitExchangeContent(children []*Node) (blocks, content []*Node) {
	for _, child := range children {
		if isInlineNodeType(child.Type) {
			content = append(content, child)
		} else {
			blocks = append(blocks, child)
		}
	}
	return blocks, content
}

func inlineJSON(nodes []*Node) string {
	encoded, err := json.Marshal((&Node{Type: "doc", Children: nodes}).toJSON().Content)
	if err != nil {
		return err.Error()
	}
	return string(encoded)
}

// firstDifferentLine names the first line where two exchanges part.
func firstDifferentLine(want, got string) string {
	wantLines, gotLines := strings.Split(want, "\n"), strings.Split(got, "\n")
	for index := range min(len(wantLines), len(gotLines)) {
		if wantLines[index] != gotLines[index] {
			return fmt.Sprintf("line %d is %q, written again as %q", index+1, wantLines[index], gotLines[index])
		}
	}
	return fmt.Sprintf("%d lines, written again as %d", len(wantLines), len(gotLines))
}

// exchangeBuiltInBlocks, exchangeInlineCompanions, exchangeTypedAttributes and exchangeMarks are
// the schema the exchange's fixtures are written for: the block classes an exchange writes an
// envelope for, the inline nodes it writes in a body, each typed block's attributes and the marks.
// TestExchangeInventoryCoversEverySchemaBlockAndAttribute holds them to the schema the head
// installs (SchemaJSON), so an element the schema adds or drops fails it until these lists, and the
// schema fixture that covers them, follow.
var (
	exchangeBuiltInBlocks = []string{
		"paragraph", "heading", "blockquote", "bullet_list", "ordered_list", "list_item", "code_block", "hr",
		"table", "table_header_row", "table_row", "table_cell", "table_header", "footnote_definition", "frontmatter",
	}
	exchangeInlineCompanions = []string{"text", "hardbreak", "image", "html", "footnote_reference"}
	exchangeTypedAttributes  = map[string][]string{
		"callout":     {"kind", "title"},
		"ask":         {"urgency", "multiple", "state", "answered_by", "answered_at", "selected", "answer", "invalid", "copied_from", "copied_from_document", "shaped"},
		"requirement": {},
		"plan_task":   {"serves", "needs", "steps", "parent", "owner", "merges"},
		"check":       {"serves", "surface", "run", "when", "negative_control", "ci_check", "subject", "program", "ci_repo"},
		"decision":    {"uncertainty", "uncertainty_reason", "shaped", "from_ask", "replaced", "decided_by", "kept_by", "kept_text_sum"},
		"reading":     {},
		"plan_role":   {"type", "model"},
	}
	exchangeMarks = []string{
		"strong", "emphasis", "inlineCode", "link", "strike_through",
		"proofSuggestion", "proofComment", "proofFlagged", "proofApproved", "proofAuthored", "dispatchAsk",
	}
)

// exchangeDelimiterText is a string attribute holding a line feed, both quotes, an ampersand, an
// angle bracket, a backslash, text outside ASCII and the exchange's own delimiters: JSON escapes the
// line feed, so the header stays one line, and the rest is written as it is.
const exchangeDelimiterText = "Ünïcödé “q” \"quoted\" & <b> \\ ::::dispatch-node {}\n::::dispatch-children"

// exchangeHeldValues is the values the schema fixture holds attribute, of the typed block named
// block, in: every choice of an enum, both bools, an empty and a marked-up string, an empty list and
// a full one, and for an actor, a timestamp or an ask, values of that kind's form.
func exchangeHeldValues(t *testing.T, block string, attribute BlockAttribute) []any {
	t.Helper()
	switch attribute.Kind {
	case BlockAttributeEnum:
		values := make([]any, len(attribute.Choices))
		for index, choice := range attribute.Choices {
			values[index] = choice
		}
		return values
	case BlockAttributeBool:
		return []any{true, false}
	case BlockAttributeString:
		return []any{"", exchangeDelimiterText}
	case BlockAttributeActor:
		return []any{"user:zoë", "session:01a0"}
	case BlockAttributeTimestamp:
		return []any{"2026-12-07T03:48:11Z", "2026-12-07T04:48:11.5+01:00"}
	case BlockAttributeStringList:
		return []any{[]string{}, []string{"REST", "gRPC ✓"}}
	case BlockAttributeBlockList:
		if attribute.Name == ParentAttribute {
			return []any{[]string{}, []string{"dispatch://CORE-1/artifact/plan-md#b-t1"}}
		}
		return []any{[]string{}, []string{"dispatch://CORE-1/spec#b-r1", "dispatch://CORE-1/artifact/plan-md#b-t1"}}
	case BlockAttributeAsk:
		return []any{"dispatch://CORE-1/ask/0b6f4c0e-3d1a-4f5e-9a7b-2c8d1e0f3a4b"}
	}
	t.Fatalf("attribute %q of %s is of kind %q, which the schema fixture holds no value of", attribute.Name, block, attribute.Kind)
	return nil
}

// exchangeVariant is one block of a typed block's type in the schema fixture: the attributes it
// holds, under the name its id carries.
type exchangeVariant struct {
	name  string
	attrs Attrs
}

// exchangeAttributeVariants is the blocks of typ the schema fixture holds: one holding no
// attribute, one holding null for each attribute a null reads as absent for (nullReadsAbsent), one
// holding each attribute that has a schema default at that default, and as many holding every
// attribute as the longest list of held values (exchangeHeldValues) has values, the i-th holding
// each attribute's i-th value, so each value of each attribute stands in one block.
func exchangeAttributeVariants(t *testing.T, typ BlockTypeSchema) []exchangeVariant {
	t.Helper()
	variants := []exchangeVariant{{name: "absent", attrs: Attrs{}}}
	nulls, defaults := Attrs{}, Attrs{}
	held := 0
	for _, attribute := range typ.Attributes {
		if nullReadsAbsent(typ, attribute, nil) {
			nulls[attribute.Name] = nil
		}
		if attribute.Default != nil {
			defaults[attribute.Name] = attribute.Default
		}
		held = max(held, len(exchangeHeldValues(t, typ.Name, attribute)))
	}
	if len(nulls) > 0 {
		variants = append(variants, exchangeVariant{name: "null", attrs: nulls})
	}
	if len(defaults) > 0 {
		variants = append(variants, exchangeVariant{name: "default", attrs: defaults})
	}
	for index := range held {
		attrs := Attrs{}
		for _, attribute := range typ.Attributes {
			values := exchangeHeldValues(t, typ.Name, attribute)
			attrs[attribute.Name] = values[index%len(values)]
		}
		variants = append(variants, exchangeVariant{name: fmt.Sprintf("held-%d", index), attrs: attrs})
	}
	return variants
}

// exchangeTypedContent is what a typed block of the type named name holds in the schema fixture: a
// paragraph, which every content rule of the schema admits, with an ask's options after it and a
// plan role's heading before it.
func exchangeTypedContent(name string) string {
	switch name {
	case "ask":
		return "Which one, ü?\n\n- REST\n- gRPC ✓"
	case "plan_role":
		return "## Rôle ✓\n\nProbe the change."
	}
	return "Text of " + name + " ✓."
}

func exchangeTypedMarkdown(name, id, fence string) string {
	return fence + name + "{" + TypedBlockIDAttribute(id) + "}\n" + exchangeTypedContent(name) + "\n" + fence
}

// exchangeBuiltInMarkdown is, in the shared grammar the parser reads, front matter, a block of
// every built-in class, every inline node, every mark a span writes, nested quotes and lists, task
// items, a table whose columns are aligned, footnotes, text outside ASCII, and code and front
// matter whose lines are shaped as every line of the exchange's grammar: its first line, an opening
// line, a children line and a closing line, the longest of seven colons.
const exchangeBuiltInMarkdown = "---\n" +
	"title: Exchange ü\n" +
	"::::dispatch-node {\"attrs\":{}}\n" +
	"---\n" +
	"\n" +
	"## Heading ünïcode 漢字\n" +
	"\n" +
	"Text with **strong**, *emphasis*, `code`, [a link](https://example.com/path \"tïtle\"), ~~struck~~, <b>html</b>, " +
	"![alt ü](https://example.com/i.png \"t\"), a hard\\\n" +
	"break and a note[^n1]. <span data-proof=\"comment\" data-id=\"c1\" data-by=\"user:zoe\">Commented</span>, " +
	"<span data-proof=\"suggestion\" data-id=\"s1\" data-by=\"user:zoe\" data-kind=\"replace\">suggested</span> and " +
	"<span data-dispatch=\"ask\" data-id=\"a1\" data-by=\"user:zoe\">asked</span> 😀.\n" +
	"\n" +
	"> Quoted ✓\n" +
	">\n" +
	"> > Nested quote\n" +
	"\n" +
	"- one\n" +
	"  - nested\n" +
	"    - deeper\n" +
	"- [x] done\n" +
	"- [ ] open\n" +
	"\n" +
	"1. first\n" +
	"2. second\n" +
	"\n" +
	"| Left | Right ü |\n" +
	"| :--- | ---: |\n" +
	"| a | b |\n" +
	"| c | d |\n" +
	"\n" +
	"```go\n" +
	"dispatch-exchange-v1 {\"base\":\"\",\"document\":\"x\"}\n" +
	"::::dispatch-node {\"attrs\":{},\"id\":\"x\",\"kind\":\"node\",\"revision\":\"\",\"type\":\"paragraph\"}\n" +
	"::::dispatch-children\n" +
	"::::\n" +
	":::::::\n" +
	"```\n" +
	"\n" +
	"***\n" +
	"\n" +
	"[^n1]: The note ✓.\n"

// exchangeSchemaFixture is the schema fixture: exchangeBuiltInMarkdown and, for each typed block of
// the schema the head installs, a block of each of its variants (exchangeAttributeVariants), one
// whose type names parents standing in a block of each, parsed by the shared parser with an id
// outside ASCII minted for every block its markdown names none for, each typed block then given its
// variant's attributes, and the shapes only a tree holds added (addExchangeOnlyShapes).
func exchangeSchemaFixture(t *testing.T) *Node {
	t.Helper()
	variants := map[string]Attrs{}
	var markdown strings.Builder
	markdown.WriteString(exchangeBuiltInMarkdown)
	for _, typ := range installedSchema(t).Types {
		for _, variant := range exchangeAttributeVariants(t, typ) {
			id := typ.Name + "-" + variant.name + "-ü"
			if len(typ.Parents) == 0 {
				variants[id] = variant.attrs
				markdown.WriteString("\n" + exchangeTypedMarkdown(typ.Name, id, ":::") + "\n")
				continue
			}
			for _, parent := range typ.Parents {
				placed := id + "-in-" + parent
				variants[placed] = variant.attrs
				markdown.WriteString("\n::::" + parent + "{" + TypedBlockIDAttribute(parent+"-holding-"+placed) + "}\n" +
					exchangeTypedContent(parent) + "\n\n" + exchangeTypedMarkdown(typ.Name, placed, ":::") + "\n::::\n")
			}
		}
	}
	minted := 0
	doc, err := ParseWithBlockIDs(markdown.String(), func() string {
		minted++
		return fmt.Sprintf("blöck-%d-✓", minted)
	})
	if err != nil {
		t.Fatalf("parse the schema fixture: %v\n%s", err, markdown.String())
	}
	Walk(doc, func(node *Node) bool {
		id, _ := node.Attrs[BlockIDAttr].(string)
		if attrs, ok := variants[id]; ok {
			node.Attrs = maps.Clone(attrs)
			node.Attrs[BlockIDAttr] = id
			delete(variants, id)
		}
		return true
	})
	if len(variants) > 0 {
		t.Fatalf("the schema fixture's markdown holds no block of id %q", slices.Sorted(maps.Keys(variants)))
	}
	addExchangeOnlyShapes(t, doc)
	if err := doc.Validate(); err != nil {
		t.Fatalf("the schema fixture is outside the schema: %v", err)
	}
	return doc
}

// addExchangeOnlyShapes adds to doc what a tree holds and no markdown writes, which the exchange
// carries: two empty paragraphs side by side, an empty quote, an empty list item, an empty code
// block and code ending in two line feeds, an empty table row, a cell spanning two columns and two
// rows with its widths, a third-level heading holding a line break, and the anchor marks no span
// of markdown writes. Each block's id is outside ASCII.
func addExchangeOnlyShapes(t *testing.T, doc *Node) {
	t.Helper()
	empty := func(id string) *Node { return &Node{Type: "paragraph", Attrs: Attrs{BlockIDAttr: id}} }
	var list, table, quoted *Node
	Walk(doc, func(node *Node) bool {
		switch {
		case node.Type == "bullet_list" && list == nil:
			list = node
		case node.Type == "table" && table == nil:
			table = node
		case node.Type == "text" && node.Text == "Quoted ✓":
			quoted = node
		}
		return true
	})
	if list == nil || table == nil || quoted == nil {
		t.Fatal("the schema fixture's markdown holds no bullet list, table or quote to add to")
	}
	list.Children = append(list.Children, &Node{
		Type:     "list_item",
		Attrs:    Attrs{BlockIDAttr: "empty-item-∅", "checked": nil, "label": "•", "listType": "bullet", "spread": false},
		Children: []*Node{empty("empty-item-text-∅")},
	})
	spanned := table.Children[1].Children[0]
	spanned.Attrs["colspan"], spanned.Attrs["rowspan"], spanned.Attrs["colwidth"] = 2, 2, []any{120, 80}
	table.Children = append(table.Children, &Node{Type: "table_row", Attrs: Attrs{BlockIDAttr: "empty-row-∅"}})
	quoted.Marks = append(quoted.Marks,
		Mark{Type: "proofFlagged", Attrs: Attrs{"id": "f1", "by": "user:zoe"}},
		Mark{Type: "proofApproved", Attrs: Attrs{"id": "p1", "by": "user:zoe"}},
		Mark{Type: "proofAuthored", Attrs: Attrs{"by": "user:zoe"}},
	)
	sortMarks(quoted.Marks)
	doc.Children = slices.Insert(doc.Children, 2,
		empty("empty-1-∅"), empty("empty-2-∅"),
		&Node{Type: "blockquote", Attrs: Attrs{BlockIDAttr: "empty-quote-∅"}, Children: []*Node{empty("empty-quote-text-∅")}},
		&Node{Type: "code_block", Attrs: Attrs{BlockIDAttr: "empty-code-∅", "language": nil}},
		&Node{Type: "code_block", Attrs: Attrs{BlockIDAttr: "trailing-code-∅", "language": "text"}, Children: []*Node{{Type: "text", Text: "two line feeds end me\n\n"}}},
		&Node{Type: "heading", Attrs: Attrs{BlockIDAttr: "broken-heading-∅", "level": 3, "id": ""}, Children: []*Node{
			{Type: "text", Text: "a third level"}, {Type: "hardbreak", Attrs: Attrs{"isInline": false}}, {Type: "text", Text: "on two lines"},
		}},
	)
}

func installedSchema(t *testing.T) BlockSchema {
	t.Helper()
	var schema BlockSchema
	if err := json.Unmarshal(SchemaJSON(), &schema); err != nil {
		t.Fatalf("decode the installed schema: %v", err)
	}
	return schema
}

// sameNames fails t for each name the schema declares that the exchange's list leaves out, and each
// the list names that the schema no longer declares.
func sameNames(t *testing.T, what string, listed, declared []string) {
	t.Helper()
	for _, name := range declared {
		if !slices.Contains(listed, name) {
			t.Errorf("the schema declares %s %q, which the exchange's fixture lists leave out", what, name)
		}
	}
	for _, name := range listed {
		if !slices.Contains(declared, name) {
			t.Errorf("the exchange's fixture lists name %s %q, which the schema does not declare", what, name)
		}
	}
}

func TestExchangeInventoryCoversEverySchemaBlockAndAttribute(t *testing.T) {
	t.Parallel()
	schema := installedSchema(t)
	var builtIn, inline, typed, marks []string
	for _, node := range schema.Nodes {
		switch {
		case node.Name == "doc":
		case isInlineNodeType(node.Name):
			inline = append(inline, node.Name)
		default:
			builtIn = append(builtIn, node.Name)
		}
	}
	for _, typ := range schema.Types {
		typed = append(typed, typ.Name)
	}
	for _, mark := range schema.Marks {
		marks = append(marks, mark.Name)
	}

	t.Run("the lists name the schema", func(t *testing.T) {
		t.Parallel()
		sameNames(t, "the built-in block", exchangeBuiltInBlocks, builtIn)
		sameNames(t, "the inline node", exchangeInlineCompanions, inline)
		sameNames(t, "the typed block", slices.Sorted(maps.Keys(exchangeTypedAttributes)), typed)
		sameNames(t, "the mark", exchangeMarks, marks)
		for _, typ := range schema.Types {
			declared := make([]string, 0, len(typ.Attributes))
			for _, attribute := range typ.Attributes {
				declared = append(declared, attribute.Name)
			}
			sameNames(t, "an attribute of "+typ.Name+",", exchangeTypedAttributes[typ.Name], declared)
		}
		for _, name := range exchangeBuiltInBlocks {
			if kind, ok := exchangeKind(name); !ok || kind != NodeElement {
				t.Errorf("an exchange writes %q as kind %q, want %q", name, kind, NodeElement)
			}
		}
		for _, name := range typed {
			if kind, ok := exchangeKind(name); !ok || kind != TypedBlockElement {
				t.Errorf("an exchange writes %q as kind %q, want %q", name, kind, TypedBlockElement)
			}
		}
		for _, name := range append([]string{"doc"}, exchangeInlineCompanions...) {
			if kind, ok := exchangeKind(name); ok {
				t.Errorf("an exchange writes %q as a block of kind %q, which no block is", name, kind)
			}
		}
	})

	t.Run("rt.codec-inventory", func(t *testing.T) {
		t.Parallel()
		fixture := exchangeSchemaFixture(t)
		types, markTypes := map[string]bool{}, map[string]bool{}
		typedAttrs := map[string][]Attrs{}
		var codeLines []string
		spans, adjacentEmpty, nestedLists, outsideASCII, trailingLineFeeds := false, false, false, false, false
		Walk(fixture, func(node *Node) bool {
			types[node.Type] = true
			for _, mark := range node.Marks {
				markTypes[mark.Type] = true
			}
			if IsTypedBlock(node.Type) {
				typedAttrs[node.Type] = append(typedAttrs[node.Type], node.Attrs)
			}
			if id, _ := node.Attrs[BlockIDAttr].(string); strings.ContainsFunc(id, func(char rune) bool { return char >= utf8.RuneSelf }) {
				outsideASCII = true
			}
			switch node.Type {
			case "table_cell", "table_header":
				spans = spans || num(node.Attrs["colspan"], 1) > 1 && num(node.Attrs["rowspan"], 1) > 1 && node.Attrs["colwidth"] != nil
			case "code_block", "frontmatter":
				text := TextContent(node)
				codeLines = append(codeLines, strings.Split(text, "\n")...)
				trailingLineFeeds = trailingLineFeeds || strings.HasSuffix(text, "\n\n")
			case "bullet_list", "ordered_list":
				for _, item := range node.Children {
					for _, inner := range item.Children {
						if isList(inner) && slices.ContainsFunc(inner.Children, func(deeper *Node) bool { return slices.ContainsFunc(deeper.Children, isList) }) {
							nestedLists = true
						}
					}
				}
			}
			for index := 1; index < len(node.Children); index++ {
				before, after := node.Children[index-1], node.Children[index]
				if before.Type == "paragraph" && after.Type == "paragraph" && len(before.Children) == 0 && len(after.Children) == 0 {
					adjacentEmpty = true
				}
			}
			return true
		})
		for _, name := range slices.Concat(exchangeBuiltInBlocks, exchangeInlineCompanions, typed) {
			if !types[name] {
				t.Errorf("the schema fixture holds no %q", name)
			}
		}
		for _, name := range marks {
			if !markTypes[name] {
				t.Errorf("the schema fixture holds no mark %q", name)
			}
		}
		for _, typ := range schema.Types {
			for _, attribute := range typ.Attributes {
				holds := func(state string, test func(value any, present bool) bool) {
					for _, attrs := range typedAttrs[typ.Name] {
						if value, present := attrs[attribute.Name]; test(value, present) {
							return
						}
					}
					t.Errorf("no %s block of the schema fixture holds attribute %q %s", typ.Name, attribute.Name, state)
				}
				equal := func(want any) func(any, bool) bool {
					return func(value any, present bool) bool {
						return present && reflect.DeepEqual(normalizeJSON(value), normalizeJSON(want))
					}
				}
				holds("left out", func(_ any, present bool) bool { return !present })
				if nullReadsAbsent(typ, attribute, nil) {
					holds("as null", func(value any, present bool) bool { return present && value == nil })
				}
				if attribute.Default != nil {
					holds(fmt.Sprintf("at its default, %#v", attribute.Default), equal(attribute.Default))
				}
				for _, choice := range attribute.Choices {
					holds(fmt.Sprintf("as its choice %q", choice), equal(choice))
				}
				for _, value := range exchangeHeldValues(t, typ.Name, attribute) {
					holds(fmt.Sprintf("as %#v", value), equal(value))
				}
			}
		}
		for shape, held := range map[string]bool{
			"a cell spanning columns and rows, with its widths": spans,
			"two empty paragraphs side by side":                 adjacentEmpty,
			"a list in a list in a list":                        nestedLists,
			"a block id outside ASCII":                          outsideASCII,
			"code ending in two line feeds":                     trailingLineFeeds,
			"a line shaped as an exchange's first line": slices.ContainsFunc(codeLines, func(line string) bool {
				return strings.HasPrefix(line, ExchangeFormat+" ")
			}),
			"a line shaped as an opening line": slices.ContainsFunc(codeLines, func(line string) bool {
				colons := leadingColons(line)
				return colons > exchangeLeastColons && strings.HasPrefix(line[colons:], exchangeNodeMarker+" ")
			}),
			"a line shaped as a children line": slices.ContainsFunc(codeLines, func(line string) bool {
				colons := leadingColons(line)
				return colons > exchangeLeastColons && line[colons:] == exchangeChildrenMarker
			}),
			"a line shaped as a closing line": slices.ContainsFunc(codeLines, func(line string) bool {
				return colonLine(line) > exchangeLeastColons
			}),
		} {
			if !held {
				t.Errorf("the schema fixture holds no %s", shape)
			}
		}

		exchange := renderExchangeForTest(t, fixture)
		read := parseExchangeForTest(t, exchange)
		if difference := exchangeDifference(StripAnchorMarks(fixture), read.Doc); difference != "" {
			t.Fatalf("the schema fixture read back from its exchange differs: %s\n%s", difference, exchange)
		}
		if again := renderExchangeForTest(t, read.Doc); again != exchange {
			t.Errorf("the schema fixture's exchange read back is written again otherwise: %s", firstDifferentLine(exchange, again))
		}
		ids := blockIDsIn(fixture)
		if len(read.Revisions) != len(ids) {
			t.Errorf("the exchange read back holds %d revisions for %d blocks", len(read.Revisions), len(ids))
		}
		for _, id := range ids {
			if got := read.Revisions[id]; got != exchangeRevisionOf(id) {
				t.Errorf("block %q reads back with revision %q, want %q", id, got, exchangeRevisionOf(id))
			}
		}
		// The code's longest line of colons is seven, so N is eight and the document's blocks open
		// with nine.
		if _, rest, _ := strings.Cut(exchange, "\n"); leadingColons(rest) != 9 {
			t.Errorf("the first block opens with %d colons, want 9: one more than N, which is one more than the longest run of colons opening a body's line", leadingColons(rest))
		}
	})
}

func TestExchangePreservesAllIdentifiedStructuralNodes(t *testing.T) {
	t.Parallel()
	trees := engineTrees(t)

	t.Run("rt.ids-all-structural", func(t *testing.T) {
		t.Parallel()
		exchanged := map[string]bool{}
		for _, named := range trees {
			exchange := renderExchangeForTest(t, named.tree)
			read := parseExchangeForTest(t, exchange)
			if difference := exchangeDifference(StripAnchorMarks(named.tree), read.Doc); difference != "" {
				t.Errorf("%s read back from its exchange differs: %s", named.name, difference)
				continue
			}
			ids := blockIDsIn(named.tree)
			if len(read.Revisions) != len(ids) {
				t.Errorf("%s: the exchange read back holds %d revisions for %d blocks", named.name, len(read.Revisions), len(ids))
			}
			for _, id := range ids {
				if got := read.Revisions[id]; got != exchangeRevisionOf(id) {
					t.Errorf("%s: block %q reads back with revision %q, want %q", named.name, id, got, exchangeRevisionOf(id))
				}
			}
			Walk(read.Doc, func(node *Node) bool {
				exchanged[node.Type] = true
				return true
			})
		}
		// The corpus holds every built-in class, list items, rows, cells and empty containers among
		// them (empty-containers.md), so each is written as an envelope and read back from one.
		for _, name := range exchangeBuiltInBlocks {
			if !exchanged[name] {
				t.Errorf("no corpus document's exchange holds a %q", name)
			}
		}
	})

	t.Run("each block's revision is asked once, in document order", func(t *testing.T) {
		t.Parallel()
		fixture := exchangeSchemaFixture(t)
		var asked []string
		if _, err := RenderExchange(fixture, exchangeTestHeader, func(id string) string {
			asked = append(asked, id)
			return ""
		}); err != nil {
			t.Fatal(err)
		}
		if want := blockIDsIn(fixture); !slices.Equal(asked, want) {
			t.Errorf("RenderExchange asked for the revisions of %q, want %q", asked, want)
		}
	})

	// The two controls change an exchange as a faulty codec would, and the comparison every case
	// above rests on must name what changed; a control whose change does not take is a failure,
	// not a pass.
	byName := map[string]*Node{}
	for _, named := range trees {
		byName[named.name] = named.tree
	}
	control := func(t *testing.T, fixture string, change func(string) string, named ...string) {
		t.Helper()
		tree := cloneNode(byName[fixture])
		if tree == nil {
			t.Fatalf("the corpus holds no %s", fixture)
		}
		exchange := renderExchangeForTest(t, tree)
		changed := change(exchange)
		if changed == exchange {
			t.Fatalf("the control changes nothing in the exchange of %s", fixture)
		}
		difference := exchangeDifference(StripAnchorMarks(tree), parseExchangeForTest(t, changed).Doc)
		for _, want := range named {
			if !strings.Contains(difference, want) {
				t.Errorf("the comparison of %s's changed exchange reads %q, which does not name %q", fixture, difference, want)
			}
		}
	}
	t.Run("control/dropped-attribute", func(t *testing.T) {
		t.Parallel()
		control(t, "table", func(exchange string) string {
			return strings.Replace(exchange, `"alignment":"left",`, "", 1)
		}, "table_header", `"alignment"`)
	})
	t.Run("control/moved-id", func(t *testing.T) {
		t.Parallel()
		control(t, "lists", func(exchange string) string {
			return strings.NewReplacer(`"id":"b-000003"`, `"id":"b-000006"`, `"id":"b-000006"`, `"id":"b-000003"`).Replace(exchange)
		}, `"b-000003"`)
	})
}

// smallExchangeDoc is a document of a paragraph outside ASCII, a list of one item, code holding a
// line of three colons and ending in a line feed, and an empty paragraph, whose exchange
// smallExchangeLines spells out byte for byte.
func smallExchangeDoc() *Node {
	return &Node{Type: "doc", Children: []*Node{
		{Type: "paragraph", Attrs: Attrs{BlockIDAttr: "p-ü"}, Children: []*Node{{Type: "text", Text: "Grüße, 世界 😀"}}},
		{Type: "bullet_list", Attrs: Attrs{BlockIDAttr: "l1", "spread": false}, Children: []*Node{
			{Type: "list_item", Attrs: Attrs{BlockIDAttr: "i1", "checked": nil, "label": "•", "listType": "bullet", "spread": false}, Children: []*Node{
				{Type: "paragraph", Attrs: Attrs{BlockIDAttr: "p2"}, Children: []*Node{{Type: "text", Text: "item"}}},
			}},
		}},
		{Type: "code_block", Attrs: Attrs{BlockIDAttr: "c1", "language": "go"}, Children: []*Node{{Type: "text", Text: ":::\nx\n"}}},
		{Type: "paragraph", Attrs: Attrs{BlockIDAttr: "p3"}},
	}}
}

// smallExchangeLines is smallExchangeDoc's exchange under exchangeTestHeader, one string a line,
// written from the grammar rather than by the codec: the code's line of three colons makes N four,
// so the document's blocks open with five colons, the list item with six and its paragraph with
// seven; the list's and the empty paragraph's bodies are each one empty line, and the code's body is
// its text, line feed and all, and the framing line feed after it.
func smallExchangeLines() []string {
	return []string{
		`dispatch-exchange-v1 {"base":"tx-41","document":"CORE-1/spec"}`,
		`:::::dispatch-node {"attrs":{},"id":"p-ü","kind":"node","revision":"r:p-ü","type":"paragraph"}`,
		`Grüße, 世界 😀`,
		`:::::dispatch-children`,
		`:::::`,
		`:::::dispatch-node {"attrs":{"spread":false},"id":"l1","kind":"node","revision":"r:l1","type":"bullet_list"}`,
		``,
		`:::::dispatch-children`,
		`::::::dispatch-node {"attrs":{"checked":null,"label":"•","listType":"bullet","spread":false},"id":"i1","kind":"node","revision":"r:i1","type":"list_item"}`,
		``,
		`::::::dispatch-children`,
		`:::::::dispatch-node {"attrs":{},"id":"p2","kind":"node","revision":"r:p2","type":"paragraph"}`,
		`item`,
		`:::::::dispatch-children`,
		`:::::::`,
		`::::::`,
		`:::::`,
		`:::::dispatch-node {"attrs":{"language":"go"},"id":"c1","kind":"node","revision":"r:c1","type":"code_block"}`,
		`:::`,
		`x`,
		``,
		`:::::dispatch-children`,
		`:::::`,
		`:::::dispatch-node {"attrs":{},"id":"p3","kind":"node","revision":"r:p3","type":"paragraph"}`,
		``,
		`:::::dispatch-children`,
		`:::::`,
	}
}

func joinExchangeLines(lines []string) string {
	return strings.Join(lines, "\n") + "\n"
}

func TestExchangeRenderParseRenderIsByteStable(t *testing.T) {
	t.Parallel()

	t.Run("rt.codec-bytes", func(t *testing.T) {
		t.Parallel()
		want := joinExchangeLines(smallExchangeLines())
		doc := smallExchangeDoc()
		if got := renderExchangeForTest(t, doc); got != want {
			t.Fatalf("RenderExchange wrote otherwise than the grammar spells: %s\n got: %q\nwant: %q", firstDifferentLine(want, got), got, want)
		}
		read := parseExchangeForTest(t, want)
		if difference := exchangeDifference(doc, read.Doc); difference != "" {
			t.Fatalf("the exchange reads back otherwise: %s", difference)
		}
		if read.Header != exchangeTestHeader {
			t.Errorf("the header reads back as %+v, want %+v", read.Header, exchangeTestHeader)
		}
		if again := renderExchangeForTest(t, read.Doc); again != want {
			t.Errorf("the exchange read back is written again otherwise: %s", firstDifferentLine(want, again))
		}
	})

	t.Run("every corpus document", func(t *testing.T) {
		t.Parallel()
		for _, named := range engineTrees(t) {
			exchange := renderExchangeForTest(t, named.tree)
			if again := renderExchangeForTest(t, parseExchangeForTest(t, exchange).Doc); again != exchange {
				t.Errorf("%s: the exchange read back is written again otherwise: %s", named.name, firstDifferentLine(exchange, again))
			}
		}
	})

	// A body is framed by one line feed and nothing else: each of these code texts is written
	// between its opening line and its children line as it is, and read back to the same bytes, its
	// real line feeds kept, while N grows past every run of colons opening one of its lines. Each
	// row's delimiters hold colons counted by hand: N+1, where N is three, or one more than the
	// longest run of colons opening a line of the text where that is more.
	t.Run("framing", func(t *testing.T) {
		t.Parallel()
		for _, row := range []struct {
			text   string
			colons int
		}{
			{"", 4}, {"\n", 4}, {"\n\n", 4}, {"x", 4}, {"x\n", 4}, {"x\n\n", 4}, {"\n\nx", 4}, {"Grüße 😀\n", 4},
			{":::\n::::\n", 6},
			{"dispatch-exchange-v1 {}\n:::::dispatch-node {}\n:::::dispatch-children\n:::::", 7},
		} {
			text := row.text
			code := &Node{Type: "code_block", Attrs: Attrs{BlockIDAttr: "c", "language": nil}}
			if text != "" {
				code.Children = []*Node{{Type: "text", Text: text}}
			}
			fence := strings.Repeat(":", row.colons)
			want := ExchangeFormat + ` {"base":"tx-41","document":"CORE-1/spec"}` + "\n" +
				fence + `dispatch-node {"attrs":{"language":null},"id":"c","kind":"node","revision":"r:c","type":"code_block"}` + "\n" +
				text + "\n" +
				fence + "dispatch-children\n" +
				fence + "\n"
			exchange := renderExchangeForTest(t, &Node{Type: "doc", Children: []*Node{code}})
			if exchange != want {
				t.Errorf("code %q is written %q, want %q", text, exchange, want)
				continue
			}
			read := parseExchangeForTest(t, exchange)
			if got := TextContent(read.Doc.Children[0]); got != text {
				t.Errorf("code %q reads back as %q", text, got)
			}
			if again := renderExchangeForTest(t, read.Doc); again != exchange {
				t.Errorf("code %q read back is written again otherwise: %s", text, firstDifferentLine(exchange, again))
			}
		}
	})

	t.Run("refusals", func(t *testing.T) {
		t.Parallel()
		replace := func(index int, old, with string) func([]string) []string {
			return func(lines []string) []string {
				lines[index] = strings.Replace(lines[index], old, with, 1)
				return lines
			}
		}
		set := func(index int, line string) func([]string) []string {
			return func(lines []string) []string {
				lines[index] = line
				return lines
			}
		}
		remove := func(index int) func([]string) []string {
			return func(lines []string) []string { return slices.Delete(lines, index, index+1) }
		}
		insert := func(index int, added ...string) func([]string) []string {
			return func(lines []string) []string { return slices.Insert(lines, index, added...) }
		}
		const p2 = 11 // the item paragraph's opening line
		small := joinExchangeLines(smallExchangeLines())
		for _, row := range []struct {
			name string
			text string
			want error
		}{
			{"another format version", joinExchangeLines(replace(0, ExchangeFormat, "dispatch-exchange-v2")(smallExchangeLines())), ErrExchangeFormat},
			{"ordinary markdown", "Grüße, 世界 😀\n", ErrExchangeFormat},
			{"no text", "", ErrExchangeFormat},
			{"a header and no block", joinExchangeLines(smallExchangeLines()[:1]), ErrExchange},
			{"a header out of byte order", joinExchangeLines(set(0, `dispatch-exchange-v1 {"document":"CORE-1/spec","base":"tx-41"}`)(smallExchangeLines())), ErrExchange},
			{"a header naming no document", joinExchangeLines(replace(0, `"document":"CORE-1/spec"`, `"document":""`)(smallExchangeLines())), ErrExchange},
			{"an id on two blocks", joinExchangeLines(replace(23, `"id":"p3"`, `"id":"p2"`)(smallExchangeLines())), ErrExchange},
			{"a block one level too deep", joinExchangeLines(replace(8, "::::::dispatch-node", ":::::::dispatch-node")(smallExchangeLines())), ErrExchange},
			{"a closing line left out", joinExchangeLines(remove(15)(smallExchangeLines())), ErrExchange},
			{"a children line left out", joinExchangeLines(remove(3)(smallExchangeLines())), ErrExchange},
			{"a body's framing line feed left out", joinExchangeLines(remove(24)(smallExchangeLines())), ErrExchange},
			{"the last block left open", joinExchangeLines(smallExchangeLines()[:26]), ErrExchange},
			{"no line feed after the last line", strings.TrimSuffix(small, "\n"), ErrExchange},
			{"text between two envelopes", joinExchangeLines(insert(5, "stray")(smallExchangeLines())), ErrExchange},
			{"a body line opening with N colons", joinExchangeLines(set(18, "::::")(smallExchangeLines())), ErrExchange},
			{"a header key the grammar does not name", joinExchangeLines(replace(p2, `{"attrs"`, `{"a":1,"attrs"`)(smallExchangeLines())), ErrExchange},
			{"a header spaced", joinExchangeLines(replace(p2, `"id":"p2"`, `"id": "p2"`)(smallExchangeLines())), ErrExchange},
			{"the id among the attributes", joinExchangeLines(replace(p2, `"attrs":{}`, `"attrs":{"blockId":"p2"}`)(smallExchangeLines())), ErrExchange},
			{"null attributes", joinExchangeLines(replace(p2, `"attrs":{}`, `"attrs":null`)(smallExchangeLines())), ErrExchange},
			{"a kind its type is not", joinExchangeLines(replace(p2, `"kind":"node"`, `"kind":"typed block"`)(smallExchangeLines())), ErrExchange},
			{"a type this build does not know", joinExchangeLines(replace(p2, `"kind":"node","revision":"r:p2","type":"paragraph"`, `"kind":"typed block","revision":"r:p2","type":"future_block"`)(smallExchangeLines())), ErrUnknownElement},
			{"an inline node as a block", joinExchangeLines(replace(p2, `"type":"paragraph"`, `"type":"text"`)(smallExchangeLines())), ErrExchange},
			{"the document as a block", joinExchangeLines(replace(p2, `"type":"paragraph"`, `"type":"doc"`)(smallExchangeLines())), ErrExchange},
			{"a body on a list", joinExchangeLines(set(6, "stray")(smallExchangeLines())), ErrExchange},
			{"a block under a paragraph", joinExchangeLines(insert(14,
				`::::::::dispatch-node {"attrs":{},"id":"p9","kind":"node","revision":"","type":"paragraph"}`, ``, `::::::::dispatch-children`, `::::::::`,
			)(smallExchangeLines())), ErrExchange},
			{"a paragraph's body reading as a heading", joinExchangeLines(set(12, "# item")(smallExchangeLines())), ErrSchema},
			{"a list holding a quote", joinExchangeLines(replace(8, `"type":"list_item"`, `"type":"blockquote"`)(smallExchangeLines())), ErrSchema},
			{"U+0000 in a body", joinExchangeLines(set(2, "Grüße\x00")(smallExchangeLines())), ErrExchange},
			{"a byte that is not UTF-8", joinExchangeLines(set(2, "Gr\xffße")(smallExchangeLines())), ErrExchange},
			{"U+0000 escaped in a header", joinExchangeLines(replace(p2, `"id":"p2"`, `"id":"p\u00002"`)(smallExchangeLines())), ErrExchange},
			{"line feeds written CR LF", strings.ReplaceAll(small, "\n", "\r\n"), ErrExchange},
		} {
			if row.text == small {
				t.Fatalf("%s: the row changes nothing in the exchange", row.name)
			}
			read, err := ParseExchange(row.text, exchangeTestHeader.Document, NewWriteBudget())
			if !errors.Is(err, row.want) {
				t.Errorf("%s: ParseExchange = %v, want a refusal that is %v", row.name, err, row.want)
			}
			if read.Doc != nil || read.Revisions != nil {
				t.Errorf("%s: a refused exchange returns a tree or revisions", row.name)
			}
		}

		// An escape in the document's header that decodes to U+0000 is refused, naming line 1,
		// whether the exchange is read for its document or for none, as RenderExchange refuses to
		// write that header: the text holds the escape and no U+0000 of its own.
		escapedBase := joinExchangeLines(replace(0, `"base":"tx-41"`, `"base":"tx\u0000-41"`)(smallExchangeLines()))
		escapedDocument := joinExchangeLines(replace(0, `"document":"CORE-1/spec"`, `"document":"CORE-1/spec\u0000"`)(smallExchangeLines()))
		for _, row := range []struct {
			name     string
			text     string
			document string
		}{
			{"U+0000 escaped in the base, read for its document", escapedBase, exchangeTestHeader.Document},
			{"U+0000 escaped in the base, read for no document", escapedBase, ""},
			{"U+0000 escaped in the document, read for no document", escapedDocument, ""},
			{"U+0000 escaped in the document, read for that document", escapedDocument, exchangeTestHeader.Document + "\x00"},
		} {
			read, err := ParseExchange(row.text, row.document, NewWriteBudget())
			if !errors.Is(err, ErrExchange) || errors.Is(err, ErrExchangeDocument) || !strings.Contains(err.Error(), ": line 1: ") {
				t.Errorf("%s: ParseExchange = %v, want an ErrExchange refusal naming line 1", row.name, err)
			}
			if read.Doc != nil || read.Revisions != nil {
				t.Errorf("%s: a refused exchange returns a tree or revisions", row.name)
			}
		}

		// A body whose first line is indented four columns, after the stand-in definition of the
		// footnote it calls, is taken into that definition and reads as nothing of its own, which
		// the refusal says.
		calling := renderExchangeForTest(t, &Node{Type: "doc", Children: []*Node{
			{Type: "paragraph", Attrs: Attrs{BlockIDAttr: "p"}, Children: []*Node{{Type: "text", Text: "a"}, {Type: "footnote_reference", Attrs: Attrs{"label": "n"}}}},
			{Type: "footnote_definition", Attrs: Attrs{BlockIDAttr: "d", "label": "n"}, Children: []*Node{
				{Type: "paragraph", Attrs: Attrs{BlockIDAttr: "dp"}, Children: []*Node{{Type: "text", Text: "x"}}},
			}},
		}})
		indented := strings.Replace(calling, "\na[^n]\n", "\n    a[^n]\n", 1)
		if indented == calling {
			t.Fatalf("the paragraph calling the footnote is not written a[^n]:\n%s", calling)
		}
		if _, err := ParseExchange(indented, exchangeTestHeader.Document, NewWriteBudget()); !errors.Is(err, ErrSchema) || !strings.Contains(err.Error(), "it reads as nothing, not as one paragraph's text") {
			t.Errorf("a body a stand-in definition takes in: ParseExchange = %v, want the refusal of a body that reads as nothing", err)
		}
	})

	t.Run("render refusals", func(t *testing.T) {
		t.Parallel()
		paragraph := func(id, text string) *Node {
			node := &Node{Type: "paragraph", Children: []*Node{{Type: "text", Text: text}}}
			if id != "" {
				node.Attrs = Attrs{BlockIDAttr: id}
			}
			return node
		}
		for _, row := range []struct {
			name   string
			doc    *Node
			header ExchangeHeader
			want   error
		}{
			{"a block with no id", &Node{Type: "doc", Children: []*Node{paragraph("", "a")}}, exchangeTestHeader, ErrSchema},
			{"an id on two blocks", &Node{Type: "doc", Children: []*Node{paragraph("p", "a"), paragraph("p", "b")}}, exchangeTestHeader, ErrSchema},
			{"text holding U+0000", &Node{Type: "doc", Children: []*Node{paragraph("p", "a\x00b")}}, exchangeTestHeader, ErrSchema},
			{"text that is not UTF-8", &Node{Type: "doc", Children: []*Node{paragraph("p", "a\xffb")}}, exchangeTestHeader, ErrSchema},
			{"an attribute holding U+0000", &Node{Type: "doc", Children: []*Node{{Type: "code_block", Attrs: Attrs{BlockIDAttr: "c", "language": "go\x00"}}}}, exchangeTestHeader, ErrSchema},
			{"a header naming no document", smallExchangeDoc(), ExchangeHeader{Base: "tx-41"}, ErrExchange},
			{"a base holding U+0000", smallExchangeDoc(), ExchangeHeader{Base: "tx\x00-41", Document: exchangeTestHeader.Document}, ErrExchange},
			{"a document holding U+0000", smallExchangeDoc(), ExchangeHeader{Base: exchangeTestHeader.Base, Document: exchangeTestHeader.Document + "\x00"}, ErrExchange},
			{"a tree outside the schema", &Node{Type: "doc", Children: []*Node{{Type: "bullet_list", Attrs: Attrs{BlockIDAttr: "l"}, Children: []*Node{paragraph("p", "a")}}}}, exchangeTestHeader, ErrSchema},
		} {
			if _, err := RenderExchange(row.doc, row.header, exchangeRevisionOf); !errors.Is(err, row.want) {
				t.Errorf("%s: RenderExchange = %v, want a refusal that is %v", row.name, err, row.want)
			}
		}
		if _, err := RenderExchange(smallExchangeDoc(), exchangeTestHeader, nil); err == nil {
			t.Error("RenderExchange with no revisions wrote an exchange")
		}
	})
}

func TestExchangeMetadataIsDataNotAuthority(t *testing.T) {
	t.Parallel()

	t.Run("rt.metadata", func(t *testing.T) {
		t.Parallel()
		exchange := joinExchangeLines(smallExchangeLines())

		// The header binds the exchange to its document: read for another, it is refused before
		// anything else of it is read; read for none, its document is data the caller gets.
		if _, err := ParseExchange(exchange, "CORE-2/spec", NewWriteBudget()); !errors.Is(err, ErrExchangeDocument) {
			t.Errorf("an exchange of CORE-1/spec read for CORE-2/spec: ParseExchange = %v, want ErrExchangeDocument", err)
		}
		unbound, err := ParseExchange(exchange, "", NewWriteBudget())
		if err != nil {
			t.Fatalf("an exchange read for no document: %v", err)
		}
		if unbound.Header != exchangeTestHeader {
			t.Errorf("an exchange read for no document names %+v, want %+v", unbound.Header, exchangeTestHeader)
		}

		// The base transaction and each revision are what the exchange says, checked against
		// nothing and changing nothing the tree holds: every block of the exchanged document reads
		// back with the revision its envelope writes, and no other.
		bound := parseExchangeForTest(t, exchange)
		stale := strings.NewReplacer(`"revision":"r:`, `"revision":"stale:`, `"base":"tx-41"`, `"base":"tx-1"`).Replace(exchange)
		read := parseExchangeForTest(t, stale)
		if difference := exchangeDifference(bound.Doc, read.Doc); difference != "" {
			t.Errorf("other revisions read back as another tree: %s", difference)
		}
		if read.Header.Base != "tx-1" {
			t.Errorf("the base reads back as %q, want %q", read.Header.Base, "tx-1")
		}
		wantBound, wantStale := map[string]string{}, map[string]string{}
		for _, id := range blockIDsIn(smallExchangeDoc()) {
			wantBound[id] = exchangeRevisionOf(id)
			wantStale[id] = "stale:" + id
		}
		if !maps.Equal(bound.Revisions, wantBound) {
			t.Errorf("the revisions read back are %q, want %q", bound.Revisions, wantBound)
		}
		if !maps.Equal(read.Revisions, wantStale) {
			t.Errorf("the other revisions read back are %q, want %q", read.Revisions, wantStale)
		}

		// A kind is the schema's to say: a header naming another is refused, never read as a
		// reclassification of the block.
		if _, err := ParseExchange(strings.Replace(exchange, `"kind":"node","revision":"r:p2"`, `"kind":"typed block","revision":"r:p2"`, 1), "", NewWriteBudget()); !errors.Is(err, ErrExchange) {
			t.Errorf("a paragraph named a typed block: ParseExchange = %v, want ErrExchange", err)
		}
	})

	// The server's attributes, the ones markdown never carries among them, read back as the exchange
	// holds them: the codec neither takes them off (StripServerOwnedAttrs) nor writes them into the
	// canonical rendering, so which of them an import may keep is the importer's to judge.
	t.Run("server attributes are values the exchange carries", func(t *testing.T) {
		t.Parallel()
		minted := 0
		doc, err := ParseWithBlockIDs(":::ask{#q1}\nWhich one?\n\n- REST\n:::\n\n:::decision{#d1}\nWe chose REST.\n:::\n", func() string {
			minted++
			return fmt.Sprintf("b-%d", minted)
		})
		if err != nil {
			t.Fatal(err)
		}
		doc.Children[0].Attrs = Attrs{
			BlockIDAttr: "q1", "urgency": "high", "multiple": false, "state": "answered", "answered_by": "user:zoë",
			"answered_at": "2026-12-07T03:48:11Z", "selected": []string{"REST"}, "answer": "Ship REST.",
			"invalid": "two option lists", "copied_from": "q0", "copied_from_document": "CORE-1/spec",
		}
		doc.Children[1].Attrs = Attrs{
			BlockIDAttr: "d1", "from_ask": "dispatch://CORE-1/ask/0b6f4c0e-3d1a-4f5e-9a7b-2c8d1e0f3a4b", "replaced": false,
			"decided_by": "user:zoë", "kept_by": "user:zoë", "kept_text_sum": "e3b0c44298fc1c149afbf4c8996fb924",
		}
		if err := doc.Validate(); err != nil {
			t.Fatal(err)
		}
		exchange := renderExchangeForTest(t, doc)
		read := parseExchangeForTest(t, exchange)
		if difference := exchangeDifference(doc, read.Doc); difference != "" {
			t.Fatalf("the server's attributes read back otherwise: %s", difference)
		}
		canonical, err := Render(read.Doc)
		if err != nil {
			t.Fatal(err)
		}
		for _, block := range read.Doc.Children {
			for _, attribute := range ServerAttributes(block.Type) {
				if _, held := block.Attrs[attribute]; !held {
					t.Errorf("server attribute %q of the %s reads back as left out", attribute, block.Type)
				}
			}
			declared, _ := BlockTypeAttributes(block.Type)
			for _, attribute := range declared {
				if attribute.InMarkdown() {
					continue
				}
				if !strings.Contains(exchange, `"`+attribute.Name+`":`) {
					t.Errorf("the exchange does not carry %s attribute %q", block.Type, attribute.Name)
				}
				if strings.Contains(canonical, attribute.Name+`="`) {
					t.Errorf("the canonical rendering of the exchange read back writes %s attribute %q, which only the block's node holds", block.Type, attribute.Name)
				}
			}
		}
	})

	// A staged element this build reads but may not create is read from an exchange as the tree
	// holds it; the write path, not the codec, refuses to create it.
	t.Run("a staged element is data, and creating it is the writer's", func(t *testing.T) {
		t.Parallel()
		minted := 0
		doc, err := ParseWithBlockIDs(":::plan_role{#prober type=\"testing\" model=\"listed-model\"}\nProbe the change.\n:::\n\n:::check{#k1 ci_repo=\"acme/widgets\"}\nRuns in CI.\n:::\n", func() string {
			minted++
			return fmt.Sprintf("b-%d", minted)
		})
		if err != nil {
			t.Fatal(err)
		}
		read := parseExchangeForTest(t, renderExchangeForTest(t, doc))
		if difference := exchangeDifference(doc, read.Doc); difference != "" {
			t.Fatalf("the staged elements read back otherwise: %s", difference)
		}
		canonical, err := Render(read.Doc)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := ParseForWrite(canonical, nil); !errors.Is(err, ErrSchema) || !strings.Contains(err.Error(), "cannot write it yet") {
			t.Errorf("a write of the staged elements read from an exchange: ParseForWrite = %v, want the refusal of an element this build cannot write yet", err)
		}
	})
}

// An exchange spends the write's element budget as the markdown making the same tree spends an
// upload's (elementWeight): every block once, a table cell its cell's weight with the paragraph it
// holds, and every inline node once, as the parse of its body weighs it, and nothing for the
// stand-in definitions a body is read beside. Each row's weight is counted by hand from those
// constants, and where the row's canonical Markdown makes the same blocks it is also what that
// markdown weighs (MeasureDocument). Blocks that hold no text cost a block each all the same, so no
// exchange of empty or text-free blocks passes a write's bound, and one budget counts every exchange
// a write reads.
func TestExchangeSpendsTheWriteBudgetOnceForEachBlockAndInlineNode(t *testing.T) {
	t.Parallel()
	block := func(typeName, id string, children ...*Node) *Node {
		return &Node{Type: typeName, Attrs: Attrs{BlockIDAttr: id}, Children: children}
	}
	text := func(value string) *Node { return &Node{Type: "text", Text: value} }
	cell := func(typeName, id string, children ...*Node) *Node {
		return &Node{Type: typeName, Attrs: Attrs{BlockIDAttr: id, "colspan": 1, "rowspan": 1, "colwidth": nil, "alignment": nil}, Children: children}
	}
	list := &Node{Type: "bullet_list", Attrs: Attrs{BlockIDAttr: "l", "spread": false}, Children: []*Node{{
		Type:     "list_item",
		Attrs:    Attrs{BlockIDAttr: "i", "checked": nil, "label": "•", "listType": "bullet", "spread": false},
		Children: []*Node{block("paragraph", "p")},
	}}}
	emptyTable := block("table", "t",
		block("table_header_row", "h", cell("table_header", "hc", block("paragraph", "hp"))),
		block("table_row", "r"),
	)
	textTable := block("table", "t",
		block("table_header_row", "h", cell("table_header", "hc", block("paragraph", "hp", text("h")))),
		block("table_row", "r", cell("table_cell", "rc", block("paragraph", "rp", text("c")))),
	)
	calling := []*Node{
		block("paragraph", "p", text("a"), &Node{Type: "footnote_reference", Attrs: Attrs{"label": "n"}}),
		{Type: "footnote_definition", Attrs: Attrs{BlockIDAttr: "d", "label": "n"}, Children: []*Node{block("paragraph", "dp", text("x"))}},
	}
	for _, row := range []struct {
		name   string
		blocks []*Node
		weight int
		// canonical says the row's canonical Markdown makes the same blocks, so it weighs what an
		// upload of that markdown weighs.
		canonical bool
	}{
		{"two empty paragraphs", []*Node{block("paragraph", "p1"), block("paragraph", "p2")}, 2 * blockWeight, false},
		{"an empty quote", []*Node{block("blockquote", "q", block("paragraph", "p"))}, 2 * blockWeight, true},
		{"an empty list item", []*Node{list}, 3 * blockWeight, true},
		{"a callout holding an empty paragraph", []*Node{block("callout", "k", block("paragraph", "p"))}, 2 * blockWeight, true},
		{"code alone", []*Node{{Type: "code_block", Attrs: Attrs{BlockIDAttr: "c", "language": nil}, Children: []*Node{text(strings.Repeat("a line of code\n", 200))}}}, blockWeight, true},
		{"front matter and a rule", []*Node{{Type: "frontmatter", Attrs: Attrs{BlockIDAttr: "f"}, Children: []*Node{text("---\ntitle: t\n---")}}, block("hr", "r")}, 2 * blockWeight, false},
		{"an empty table", []*Node{emptyTable}, 3*blockWeight + tableCellWeight, false},
		{"a paragraph of text", []*Node{block("paragraph", "p", text("a"))}, blockWeight + inlineWeight, true},
		{"a heading of text", []*Node{{Type: "heading", Attrs: Attrs{BlockIDAttr: "h", "level": 1, "id": ""}, Children: []*Node{text("Title")}}}, blockWeight + inlineWeight, true},
		{"a table of text", []*Node{textTable}, 3*blockWeight + 2*(tableCellWeight+inlineWeight), true},
		{"a paragraph calling a footnote", calling, (blockWeight + inlineWeight + footnoteReferenceWeight) + blockWeight + (blockWeight + inlineWeight), false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			doc := &Node{Type: "doc", Children: row.blocks}
			exchange := renderExchangeForTest(t, doc)
			fresh := NewWriteBudget()
			if _, err := ParseExchange(exchange, exchangeTestHeader.Document, fresh); err != nil {
				t.Fatalf("ParseExchange: %v\n%s", err, exchange)
			}
			if fresh.elements.made != row.weight {
				t.Errorf("the exchange costs the write %d elements, want %d", fresh.elements.made, row.weight)
			}
			if row.canonical {
				markdown, err := Render(doc)
				if err != nil {
					t.Fatal(err)
				}
				if size := MeasureDocument(markdown); !size.Counted || size.Elements != row.weight {
					t.Errorf("the canonical Markdown %q weighs %+v, want %d elements, what its exchange costs", markdown, size, row.weight)
				}
			}
			atTheBound := NewWriteBudget()
			atTheBound.elements.made = MaxDocumentElements - row.weight
			if _, err := ParseExchange(exchange, exchangeTestHeader.Document, atTheBound); err != nil {
				t.Errorf("with exactly the exchange's elements left in the write: ParseExchange = %v, want it read", err)
			}
			past := NewWriteBudget()
			past.elements.made = MaxDocumentElements - row.weight + 1
			read, err := ParseExchange(exchange, exchangeTestHeader.Document, past)
			if !errors.Is(err, ErrTooManyElements) {
				t.Errorf("with one element too few left in the write: ParseExchange = %v, want ErrTooManyElements", err)
			}
			if read.Doc != nil {
				t.Error("an exchange refused for its elements returns a tree")
			}
			// One budget counts every exchange a write reads: the first of two fits, and the second
			// takes the write one element past its bound.
			shared := NewWriteBudget()
			shared.elements.made = MaxDocumentElements - 2*row.weight + 1
			if _, err := ParseExchange(exchange, exchangeTestHeader.Document, shared); err != nil {
				t.Fatalf("the first exchange of a write with room for it: ParseExchange = %v, want it read", err)
			}
			if _, err := ParseExchange(exchange, exchangeTestHeader.Document, shared); !errors.Is(err, ErrTooManyElements) {
				t.Errorf("the second exchange of a write the first took to within one element of its bound short of it: ParseExchange = %v, want ErrTooManyElements", err)
			}
		})
	}

	// Two envelopes of empty paragraphs, with one block's weight left in the write, are refused,
	// though nothing in them is parsed.
	t.Run("control/two-empty-paragraphs-past-the-last-block", func(t *testing.T) {
		t.Parallel()
		exchange := renderExchangeForTest(t, &Node{Type: "doc", Children: []*Node{block("paragraph", "p1"), block("paragraph", "p2")}})
		budget := NewWriteBudget()
		budget.elements.made = MaxDocumentElements - blockWeight
		if _, err := ParseExchange(exchange, exchangeTestHeader.Document, budget); !errors.Is(err, ErrTooManyElements) {
			t.Fatalf("two empty structural envelopes with one block left in the shared write budget: got %v, want ErrTooManyElements", err)
		}
	})

	// A body of blank lines, from which the parser reads no block, reads as an empty paragraph and
	// costs a block, as an empty body does.
	t.Run("a body of blank lines", func(t *testing.T) {
		t.Parallel()
		lines := []string{
			`dispatch-exchange-v1 {"base":"tx-41","document":"CORE-1/spec"}`,
			`::::dispatch-node {"attrs":{},"id":"p","kind":"node","revision":"","type":"paragraph"}`,
			"  \t",
			``,
			`::::dispatch-children`,
			`::::`,
		}
		exchange := joinExchangeLines(lines)
		fresh := NewWriteBudget()
		read, err := ParseExchange(exchange, exchangeTestHeader.Document, fresh)
		if err != nil {
			t.Fatal(err)
		}
		if paragraph := read.Doc.Children[0]; paragraph.Type != "paragraph" || len(paragraph.Children) != 0 {
			t.Errorf("a body of blank lines reads as %s holding %d nodes, want an empty paragraph", paragraph.Type, len(paragraph.Children))
		}
		if fresh.elements.made != blockWeight {
			t.Errorf("a body of blank lines costs the write %d elements, want %d", fresh.elements.made, blockWeight)
		}
		past := NewWriteBudget()
		past.elements.made = MaxDocumentElements - blockWeight + 1
		if _, err := ParseExchange(exchange, exchangeTestHeader.Document, past); !errors.Is(err, ErrTooManyElements) {
			t.Errorf("a body of blank lines with less than a block left in the write: ParseExchange = %v, want ErrTooManyElements", err)
		}
	})

	t.Run("a write's budget is required", func(t *testing.T) {
		t.Parallel()
		if _, err := ParseExchange(joinExchangeLines(smallExchangeLines()), exchangeTestHeader.Document, nil); err == nil || errors.Is(err, ErrPanic) {
			t.Errorf("ParseExchange with no budget = %v, want its refusal", err)
		}
	})
}

func TestCanonicalRenderingIsUnchangedByExchangeSupport(t *testing.T) {
	t.Parallel()
	for _, named := range engineTrees(t) {
		t.Run(named.name, func(t *testing.T) {
			t.Parallel()
			source := cloneNode(named.tree)
			markdown, offsets, err := RenderWithBlockOffsets(named.tree)
			if err != nil {
				t.Fatal(err)
			}
			exchange := renderExchangeForTest(t, named.tree)
			if difference := exchangeDifference(source, named.tree); difference != "" {
				t.Fatalf("RenderExchange changed the tree it wrote: %s", difference)
			}
			again, againOffsets, err := RenderWithBlockOffsets(named.tree)
			if err != nil {
				t.Fatal(err)
			}
			if again != markdown || !reflect.DeepEqual(againOffsets, offsets) {
				t.Errorf("the canonical rendering after an exchange differs from the one before it")
			}
			read := parseExchangeForTest(t, exchange)
			readMarkdown, readOffsets, err := RenderWithBlockOffsets(read.Doc)
			if err != nil {
				t.Fatal(err)
			}
			if readMarkdown != markdown {
				t.Errorf("the canonical rendering of the exchange read back differs:\n got: %q\nwant: %q", readMarkdown, markdown)
			}
			if !reflect.DeepEqual(readOffsets, offsets) {
				t.Errorf("the block offsets of the exchange read back differ:\n got: %+v\nwant: %+v", readOffsets, offsets)
			}
			// Neither reader reads the other's form: the default parser refuses an exchange, whose
			// delimiter lines are no typed block's, and the exchange's reader refuses canonical
			// Markdown.
			if _, err := Parse(exchange); !errors.Is(err, ErrSchema) {
				t.Errorf("Parse of an exchange = %v, want a refusal of the schema", err)
			}
			if _, err := ParseExchange(markdown, "", NewWriteBudget()); !errors.Is(err, ErrExchangeFormat) {
				t.Errorf("ParseExchange of canonical Markdown = %v, want ErrExchangeFormat", err)
			}
		})
	}
}
