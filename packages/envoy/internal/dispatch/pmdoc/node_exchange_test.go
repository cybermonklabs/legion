package pmdoc

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/contracts"
)

// The tests of the exchange form (ExchangeFormat). Two kinds of document go through it: every
// corpus document as the headless editor reads it (testdata/fixtures.json, the shared engine
// fixtures of testdata/corpus, and testdata/math-fixtures.json, the math documents of a build that
// creates math), and the schema fixture (exchangeSchemaFixture), Markdown in the shared grammar
// the parser reads, holding every block class, inline node and mark of the schema the head
// installs and every typed attribute in every state, with the shapes only a tree holds added to the
// tree the parser made of it. A tree read back is held to its document's canonical inline
// projection (roundTripExchange), and TestExchangeReadsInlineContentBackAsItsCanonicalProjection
// spells by hand what that projection does not carry. Their subtests rt.codec-inventory,
// rt.codec-bytes, rt.ids-all-structural and rt.metadata are supporting cases of c-round-trip: they
// prove the codec, not an import, which writes through a store.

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

// roundTripExchange writes doc as an exchange, reads it back and writes what it read again. It
// fails t where the tree read back holds a block otherwise than doc's canonical inline projection
// does (asWritten): each block with doc's type, id and attributes, and a paragraph's or a heading's
// inline content as the canonical rendering writes it. It fails t, too, where a block reads back
// with any revision but its own, and where the tree read back is written as other bytes. It
// returns the exchange and what was read from it; name names doc in a failure.
func roundTripExchange(t *testing.T, name string, doc *Node) (string, Exchange) {
	t.Helper()
	exchange := renderExchangeForTest(t, doc)
	read := parseExchangeForTest(t, exchange)
	if difference := exchangeDifference(asWritten(doc), read.Doc); difference != "" {
		t.Errorf("%s read back from its exchange differs: %s", name, difference)
		return exchange, read
	}
	ids := blockIDsIn(doc)
	if len(read.Revisions) != len(ids) {
		t.Errorf("%s: the exchange read back holds %d revisions for %d blocks", name, len(read.Revisions), len(ids))
	}
	for _, id := range ids {
		if got := read.Revisions[id]; got != exchangeRevisionOf(id) {
			t.Errorf("%s: block %q reads back with revision %q, want %q", name, id, got, exchangeRevisionOf(id))
		}
	}
	if again := renderExchangeForTest(t, read.Doc); again != exchange {
		t.Errorf("%s: the exchange read back is written again otherwise: %s", name, firstDifferentLine(exchange, again))
	}
	return exchange, read
}

var refusalLine = regexp.MustCompile(`\bline (\d+)\b`)

// refusedLine is the first line refusal names, the line of the exchange its reader refused, or 0
// where it names none.
func refusedLine(refusal error) int {
	match := refusalLine.FindStringSubmatch(refusal.Error())
	if match == nil {
		return 0
	}
	line, err := strconv.Atoi(match[1])
	if err != nil {
		return 0
	}
	return line
}

// engineTrees is every corpus document as the headless editor reads it, the math documents among
// them (mathFixtures), with the id it gave each block.
func engineTrees(t *testing.T) []namedTree {
	t.Helper()
	fixtures := slices.Concat(loadFixtures(t), mathFixtures(t))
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
// attribute lost, gained or of another value, each compared in the JSON form of the typed
// attributes (Attrs.asMap) by its presence, so a null held is not an attribute left out, though
// Equal reads the two alike, another count of blocks, or a textblock whose content differs. The
// trees are walked in step, so the answer names the block where they part.
func exchangeDifference(want, got *Node) string {
	wantAttrs, gotAttrs := want.Attrs.asMap(want.Type, false), got.Attrs.asMap(got.Type, false)
	name := "the document"
	if want.Type != "doc" {
		name = fmt.Sprintf("%s %q", want.Type, wantAttrs[BlockIDAttr])
	}
	if got.Type != want.Type || !reflect.DeepEqual(gotAttrs[BlockIDAttr], wantAttrs[BlockIDAttr]) {
		return fmt.Sprintf("%s reads back as %s %q", name, got.Type, gotAttrs[BlockIDAttr])
	}
	for _, key := range slices.Sorted(maps.Keys(wantAttrs)) {
		held, ok := gotAttrs[key]
		if !ok {
			return fmt.Sprintf("%s lost attribute %q, %#v", name, key, wantAttrs[key])
		}
		if !reflect.DeepEqual(held, wantAttrs[key]) {
			return fmt.Sprintf("attribute %q of %s is %#v, read back as %#v", key, name, wantAttrs[key], held)
		}
	}
	for _, key := range slices.Sorted(maps.Keys(gotAttrs)) {
		if _, ok := wantAttrs[key]; !ok {
			return fmt.Sprintf("%s gained attribute %q, %#v", name, key, gotAttrs[key])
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

// exchangeSchemaNames is the names the schema the head installs (SchemaJSON) declares, in its
// order, as the exchange's tests read them: its built-in blocks, each of which an exchange writes an
// envelope for, its inline nodes, which a body holds, its typed blocks and its marks. An element the
// schema adds is among them, so each test that covers every one of them fails until its fixture
// holds the new element.
type exchangeSchemaNames struct {
	builtIn, inline, typed, marks []string
}

func installedExchangeSchema(t *testing.T) (BlockSchema, exchangeSchemaNames) {
	t.Helper()
	schema := installedSchema(t)
	var names exchangeSchemaNames
	for _, node := range schema.Nodes {
		switch {
		case node.Name == "doc":
		case isInlineNodeType(node.Name):
			names.inline = append(names.inline, node.Name)
		default:
			names.builtIn = append(names.builtIn, node.Name)
		}
	}
	for _, typ := range schema.Types {
		names.typed = append(names.typed, typ.Name)
	}
	for _, mark := range schema.Marks {
		names.marks = append(names.marks, mark.Name)
	}
	return schema, names
}

// exchangeDelimiterText is a string attribute holding a line feed, both quotes, an ampersand, an
// angle bracket, a backslash, text outside ASCII and the exchange's own delimiters: JSON escapes the
// line feed, so the header stays one line, and the rest is written as it is.
const exchangeDelimiterText = "Ünïcödé “q” \"quoted\" & <b> \\ ::::dispatch-node {}\n::::dispatch-children"

// exchangeHeldValues is the values the schema fixture holds attribute, of the typed block named
// block, in: every choice of an enum, both bools, an empty and a marked-up string, an empty list and
// a full one, the least, a middle and the most whole minutes for a minutes attribute, and for an
// actor, a timestamp or an ask, values of that kind's form.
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
	case BlockAttributeMinutes:
		return []any{float64(1), float64(90), float64(contracts.MinutesAttributeMax)}
	case BlockAttributeAsk:
		return []any{"dispatch://CORE-1/ask/0b6f4c0e-3d1a-4f5e-9a7b-2c8d1e0f3a4b"}
	case BlockAttributeIssue:
		return []any{"dispatch://ACME-2"}
	}
	t.Fatalf("attribute %q of %s is of kind %q, which the schema fixture holds no value of", attribute.Name, block, attribute.Kind)
	return nil
}

// exchangeVariant is one block of a typed block's type in the schema fixture: the attributes it
// holds, under the name its id carries.
type exchangeVariant struct {
	name  string
	attrs BlockValues
}

// exchangeAttributeVariants is the blocks of typ the schema fixture holds: one holding no
// attribute, one holding null for each attribute a null reads as absent for (nullReadsAbsent), one
// holding each attribute that has a schema default at that default, and as many holding every
// attribute as the longest list of held values (exchangeHeldValues) has values, the i-th holding
// each attribute's i-th value, so each value of each attribute stands in one block.
func exchangeAttributeVariants(t *testing.T, typ BlockTypeSchema) []exchangeVariant {
	t.Helper()
	variants := []exchangeVariant{{name: "absent", attrs: BlockValues{}}}
	nulls, defaults := BlockValues{}, BlockValues{}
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
		attrs := BlockValues{}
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
	variants := map[string]BlockValues{}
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
		id := node.ID()
		if attrs, ok := variants[id]; ok {
			node.Attrs = Attrs{BlockID: Some(id), Block: maps.Clone(attrs)}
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

// addExchangeOnlyShapes adds to doc what a tree holds and the fixture's markdown does not make,
// which the exchange carries: two empty paragraphs side by side, an empty quote, an empty list
// item, an empty code block and code ending in two line feeds, an empty table row, a cell spanning
// two columns and two rows with its widths, a third-level heading holding a line break, the anchor
// marks no span of markdown writes, and an inline and a display formula, which ParseWithBlockIDs
// reads from no markdown on a build that creates no math. Each block's id is outside ASCII.
func addExchangeOnlyShapes(t *testing.T, doc *Node) {
	t.Helper()
	empty := func(id string) *Node { return &Node{Type: "paragraph", Attrs: Attrs{BlockID: Some(id)}} }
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
		Attrs:    Attrs{BlockID: Some("empty-item-∅"), Core: ListItemAttrs{Checked: Null[bool](), Label: Some("•"), ListType: Some("bullet"), Spread: Some(false)}},
		Children: []*Node{empty("empty-item-text-∅")},
	})
	spanned := table.Children[1].Children[0]
	cell := attrsOf[TableCellAttrs](spanned.Attrs.Core)
	cell.Colspan, cell.Rowspan, cell.Colwidth = Some(2.0), Some(2.0), Some([]float64{120, 80})
	spanned.Attrs.Core = cell
	table.Children = append(table.Children, &Node{Type: "table_row", Attrs: Attrs{BlockID: Some("empty-row-∅")}})
	quoted.Marks = append(quoted.Marks,
		Mark{Type: "proofFlagged", Attrs: MarkAttrs{Core: RecordMarkAttrs{ID: Some("f1"), By: Some("user:zoe")}}},
		Mark{Type: "proofApproved", Attrs: MarkAttrs{Core: RecordMarkAttrs{ID: Some("p1"), By: Some("user:zoe")}}},
		Mark{Type: "proofAuthored", Attrs: MarkAttrs{Core: RecordMarkAttrs{By: Some("user:zoe")}}},
	)
	sortMarks(quoted.Marks)
	doc.Children = slices.Insert(doc.Children, 2,
		empty("empty-1-∅"), empty("empty-2-∅"),
		&Node{Type: "blockquote", Attrs: Attrs{BlockID: Some("empty-quote-∅")}, Children: []*Node{empty("empty-quote-text-∅")}},
		&Node{Type: "code_block", Attrs: Attrs{BlockID: Some("empty-code-∅"), Core: CodeBlockAttrs{Language: Null[string]()}}},
		&Node{Type: "code_block", Attrs: Attrs{BlockID: Some("trailing-code-∅"), Core: CodeBlockAttrs{Language: Some("text")}}, Children: []*Node{{Type: "text", Text: "two line feeds end me\n\n"}}},
		&Node{Type: "heading", Attrs: Attrs{BlockID: Some("broken-heading-∅"), Core: HeadingAttrs{ID: Some(""), Level: Some(3.0)}}, Children: []*Node{
			{Type: "text", Text: "a third level"}, {Type: "hardbreak", Attrs: Attrs{Core: HardbreakAttrs{IsInline: Some(false)}}}, {Type: "text", Text: "on two lines"},
		}},
		&Node{Type: "paragraph", Attrs: Attrs{BlockID: Some("inline-formula-∑")}, Children: []*Node{
			{Type: "text", Text: "Euler ü: "}, {Type: "math_inline", Children: []*Node{{Type: "text", Text: `e^{i\pi}+1=0`}}}, {Type: "text", Text: "."},
		}},
		&Node{Type: "math_block", Attrs: Attrs{BlockID: Some("display-formula-∑")}, Children: []*Node{{Type: "text", Text: "\\begin{aligned}\nx &= \\$5 \\\\\ny &= \\text{ü}\n\\end{aligned}"}}},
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

func TestExchangeInventoryCoversEverySchemaBlockAndAttribute(t *testing.T) {
	t.Parallel()
	schema, names := installedExchangeSchema(t)

	t.Run("each element of the schema is written as its kind", func(t *testing.T) {
		t.Parallel()
		for _, name := range names.builtIn {
			if kind, ok := exchangeKind(name); !ok || kind != NodeElement {
				t.Errorf("an exchange writes %q as kind %q, want %q", name, kind, NodeElement)
			}
		}
		for _, name := range names.typed {
			if kind, ok := exchangeKind(name); !ok || kind != TypedBlockElement {
				t.Errorf("an exchange writes %q as kind %q, want %q", name, kind, TypedBlockElement)
			}
		}
		for _, name := range append([]string{"doc"}, names.inline...) {
			if kind, ok := exchangeKind(name); ok {
				t.Errorf("an exchange writes %q as a block of kind %q, which no block is", name, kind)
			}
		}
	})

	t.Run("rt.codec-inventory", func(t *testing.T) {
		t.Parallel()
		fixture := exchangeSchemaFixture(t)
		types, markTypes := map[string]bool{}, map[string]bool{}
		typedAttrs := map[string][]BlockValues{}
		var codeLines []string
		spans, adjacentEmpty, nestedLists, outsideASCII, trailingLineFeeds := false, false, false, false, false
		Walk(fixture, func(node *Node) bool {
			types[node.Type] = true
			for _, mark := range node.Marks {
				markTypes[mark.Type] = true
			}
			if IsTypedBlock(node.Type) {
				typedAttrs[node.Type] = append(typedAttrs[node.Type], node.Attrs.Block)
			}
			if strings.ContainsFunc(node.ID(), func(char rune) bool { return char >= utf8.RuneSelf }) {
				outsideASCII = true
			}
			switch node.Type {
			case "table_cell", "table_header":
				cell := attrsOf[TableCellAttrs](node.Attrs.Core)
				_, widths := cell.Colwidth.Get()
				spans = spans || cell.Colspan.Or(1) > 1 && cell.Rowspan.Or(1) > 1 && widths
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
		for _, name := range slices.Concat(names.builtIn, names.inline, names.typed) {
			if !types[name] {
				t.Errorf("the schema fixture holds no %q", name)
			}
		}
		for _, name := range names.marks {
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
						return present && reflect.DeepEqual(value, want)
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
				colons := colonRun(line)
				return colons > exchangeLeastColons && strings.HasPrefix(line[colons:], exchangeNodeMarker+" ")
			}),
			"a line shaped as a children line": slices.ContainsFunc(codeLines, func(line string) bool {
				colons := colonRun(line)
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

		exchange, _ := roundTripExchange(t, "the schema fixture", fixture)
		// The code's longest line of colons is seven, so N is eight and the document's blocks open
		// with nine.
		if _, rest, _ := strings.Cut(exchange, "\n"); colonRun(rest) != 9 {
			t.Errorf("the first block opens with %d colons, want 9: one more than N, which is one more than the longest run of colons opening a body's line", colonRun(rest))
		}
	})
}

func TestExchangePreservesAllIdentifiedStructuralNodes(t *testing.T) {
	t.Parallel()
	trees := engineTrees(t)
	_, names := installedExchangeSchema(t)

	t.Run("rt.ids-all-structural", func(t *testing.T) {
		t.Parallel()
		exchanged := map[string]bool{}
		for _, named := range trees {
			if holdsTextblockLedByHTML(named.tree) {
				requireBlockHTMLRefusal(t, named.name, renderExchangeForTest(t, named.tree))
				continue
			}
			_, read := roundTripExchange(t, named.name, named.tree)
			Walk(read.Doc, func(node *Node) bool {
				exchanged[node.Type] = true
				return true
			})
		}
		// The corpus holds every built-in class, list items, rows, cells and empty containers among
		// them (empty-containers.md) and display formulas (math-fixtures.json), so each is written
		// as an envelope and read back from one.
		for _, name := range names.builtIn {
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
		difference := exchangeDifference(asWritten(tree), parseExchangeForTest(t, changed).Doc)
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
		{Type: "paragraph", Attrs: Attrs{BlockID: Some("p-ü")}, Children: []*Node{{Type: "text", Text: "Grüße, 世界 😀"}}},
		{Type: "bullet_list", Attrs: Attrs{BlockID: Some("l1"), Core: BulletListAttrs{Spread: Some(false)}}, Children: []*Node{
			{Type: "list_item", Attrs: Attrs{BlockID: Some("i1"), Core: ListItemAttrs{Checked: Null[bool](), Label: Some("•"), ListType: Some("bullet"), Spread: Some(false)}}, Children: []*Node{
				{Type: "paragraph", Attrs: Attrs{BlockID: Some("p2")}, Children: []*Node{{Type: "text", Text: "item"}}},
			}},
		}},
		{Type: "code_block", Attrs: Attrs{BlockID: Some("c1"), Core: CodeBlockAttrs{Language: Some("go")}}, Children: []*Node{{Type: "text", Text: ":::\nx\n"}}},
		{Type: "paragraph", Attrs: Attrs{BlockID: Some("p3")}},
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

// The indexes in smallExchangeLines of the lines the refusal rows change, each named for what it
// holds. Each row names the line its refusal names too, so a row that changed another line fails.
const (
	smallHeader               = 0  // the document's header
	smallFirstBody            = 2  // the first paragraph's body
	smallFirstChildren        = 3  // the first paragraph's children line
	smallListOpening          = 5  // the list's opening line
	smallListBody             = 6  // the list's body, one empty line
	smallItemOpening          = 8  // the list item's opening line
	smallItemParagraph        = 11 // the opening line of the item's paragraph
	smallItemBody             = 12 // that paragraph's body
	smallItemParagraphClosing = 14 // that paragraph's closing line
	smallItemClosing          = 15 // the list item's closing line
	smallCodeFirst            = 18 // the code's first line, three colons
	smallLastOpening          = 23 // the empty paragraph's opening line
	smallLastBody             = 24 // the empty paragraph's body, one empty line
	smallLastClosing          = 26 // the empty paragraph's closing line, the exchange's last
)

func joinExchangeLines(lines []string) string {
	return strings.Join(lines, "\n") + "\n"
}

func TestExchangeRenderParseRenderIsByteStable(t *testing.T) {
	t.Parallel()

	t.Run("rt.codec-bytes", func(t *testing.T) {
		t.Parallel()
		want := joinExchangeLines(smallExchangeLines())
		if got := renderExchangeForTest(t, smallExchangeDoc()); got != want {
			t.Fatalf("RenderExchange wrote otherwise than the grammar spells: %s\n got: %q\nwant: %q", firstDifferentLine(want, got), got, want)
		}
		_, read := roundTripExchange(t, "the small document", smallExchangeDoc())
		if read.Header != exchangeTestHeader {
			t.Errorf("the header reads back as %+v, want %+v", read.Header, exchangeTestHeader)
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
			code := &Node{Type: "code_block", Attrs: Attrs{BlockID: Some("c"), Core: CodeBlockAttrs{Language: Null[string]()}}}
			if text != "" {
				code.Children = []*Node{{Type: "text", Text: text}}
			}
			fence := strings.Repeat(":", row.colons)
			want := ExchangeFormat + ` {"base":"tx-41","document":"CORE-1/spec"}` + "\n" +
				fence + `dispatch-node {"attrs":{"language":null},"id":"c","kind":"node","revision":"r:c","type":"code_block"}` + "\n" +
				text + "\n" +
				fence + "dispatch-children\n" +
				fence + "\n"
			exchange, read := roundTripExchange(t, fmt.Sprintf("code %q", text), &Node{Type: "doc", Children: []*Node{code}})
			if exchange != want {
				t.Errorf("code %q is written %q, want %q", text, exchange, want)
				continue
			}
			if got := TextContent(read.Doc.Children[0]); got != text {
				t.Errorf("code %q reads back as %q", text, got)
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
		small := joinExchangeLines(smallExchangeLines())
		for _, row := range []struct {
			name string
			// text is the exchange the row reads, or change makes it of smallExchangeLines.
			text   string
			change func([]string) []string
			want   error
			// line is the line the refusal names, and 0 for one that names none.
			line int
		}{
			{"another format version", "", replace(smallHeader, ExchangeFormat, "dispatch-exchange-v2"), ErrExchangeFormat, 0},
			{"ordinary markdown", "Grüße, 世界 😀\n", nil, ErrExchangeFormat, 0},
			{"no text", "", nil, ErrExchangeFormat, 0},
			{"a header and no block", "", func(lines []string) []string { return lines[:smallHeader+1] }, ErrExchange, 1},
			{"a header out of byte order", "", set(smallHeader, `dispatch-exchange-v1 {"document":"CORE-1/spec","base":"tx-41"}`), ErrExchange, 1},
			{"a header naming no document", "", replace(smallHeader, `"document":"CORE-1/spec"`, `"document":""`), ErrExchange, 1},
			{"an id on two blocks", "", replace(smallLastOpening, `"id":"p3"`, `"id":"p2"`), ErrExchange, 24},
			{"a block one level too deep", "", replace(smallItemOpening, "::::::dispatch-node", ":::::::dispatch-node"), ErrExchange, 9},
			{"a closing line left out", "", remove(smallItemClosing), ErrExchange, 16},
			{"a children line left out", "", remove(smallFirstChildren), ErrExchange, 4},
			{"a body's framing line feed left out", "", remove(smallLastBody), ErrExchange, 25},
			{"the last block left open", "", remove(smallLastClosing), ErrExchange, 26},
			{"no line feed after the last line", strings.TrimSuffix(small, "\n"), nil, ErrExchange, 27},
			{"text between two envelopes", "", insert(smallListOpening, "stray"), ErrExchange, 6},
			{"a body line opening with N colons", "", set(smallCodeFirst, "::::"), ErrExchange, 19},
			{"a header key the grammar does not name", "", replace(smallItemParagraph, `{"attrs"`, `{"a":1,"attrs"`), ErrExchange, 12},
			{"a header spaced", "", replace(smallItemParagraph, `"id":"p2"`, `"id": "p2"`), ErrExchange, 12},
			{"the id among the attributes", "", replace(smallItemParagraph, `"attrs":{}`, `"attrs":{"blockId":"p2"}`), ErrExchange, 12},
			{"null attributes", "", replace(smallItemParagraph, `"attrs":{}`, `"attrs":null`), ErrExchange, 12},
			{"a kind its type is not", "", replace(smallItemParagraph, `"kind":"node"`, `"kind":"typed block"`), ErrExchange, 12},
			{"a type this build does not know", "", replace(smallItemParagraph, `"kind":"node","revision":"r:p2","type":"paragraph"`, `"kind":"typed block","revision":"r:p2","type":"future_block"`), ErrUnknownElement, 12},
			{"an inline node as a block", "", replace(smallItemParagraph, `"type":"paragraph"`, `"type":"text"`), ErrExchange, 12},
			{"the document as a block", "", replace(smallItemParagraph, `"type":"paragraph"`, `"type":"doc"`), ErrExchange, 12},
			{"a body on a list", "", set(smallListBody, "stray"), ErrExchange, 7},
			{"a block under a paragraph", "", insert(smallItemParagraphClosing,
				`::::::::dispatch-node {"attrs":{},"id":"p9","kind":"node","revision":"","type":"paragraph"}`, ``, `::::::::dispatch-children`, `::::::::`,
			), ErrExchange, 15},
			{"a paragraph's body reading as a heading", "", set(smallItemBody, "# item"), ErrSchema, 13},
			// The schema's content rule refuses the whole tree, once every envelope is read, so the
			// refusal names the list and no line.
			{"a list holding a quote", "", set(smallItemOpening, `::::::dispatch-node {"attrs":{},"id":"i1","kind":"node","revision":"r:i1","type":"blockquote"}`), ErrSchema, 0},
			{"U+0000 in a body", "", set(smallFirstBody, "Grüße\x00"), ErrExchange, 3},
			{"a byte that is not UTF-8", "", set(smallFirstBody, "Gr\xffße"), ErrExchange, 3},
			{"U+0000 escaped in a header", "", replace(smallItemParagraph, `"id":"p2"`, `"id":"p\u00002"`), ErrExchange, 12},
			{"line feeds written CR LF", strings.ReplaceAll(small, "\n", "\r\n"), nil, ErrExchange, 1},
		} {
			text := row.text
			if row.change != nil {
				text = joinExchangeLines(row.change(smallExchangeLines()))
			}
			if text == small {
				t.Fatalf("%s: the row changes nothing in the exchange", row.name)
			}
			read, err := ParseExchange(text, exchangeTestHeader.Document, NewWriteBudget())
			if !errors.Is(err, row.want) {
				t.Errorf("%s: ParseExchange = %v, want a refusal that is %v", row.name, err, row.want)
				continue
			}
			if got := refusedLine(err); got != row.line {
				t.Errorf("%s: ParseExchange = %v, which names line %d, want line %d", row.name, err, got, row.line)
			}
			if read.Doc != nil || read.Revisions != nil {
				t.Errorf("%s: a refused exchange returns a tree or revisions", row.name)
			}
		}

		// An escape in the document's header that decodes to U+0000 is refused, naming line 1,
		// whether the exchange is read for its document or for none, as RenderExchange refuses to
		// write that header: the text holds the escape and no U+0000 of its own.
		escapedBase := joinExchangeLines(replace(smallHeader, `"base":"tx-41"`, `"base":"tx\u0000-41"`)(smallExchangeLines()))
		escapedDocument := joinExchangeLines(replace(smallHeader, `"document":"CORE-1/spec"`, `"document":"CORE-1/spec\u0000"`)(smallExchangeLines()))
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

		// The stand-in definition of a footnote a body calls stands before the body, and goldmark
		// continues a definition with a line indented four columns, across blank lines too. A body
		// opening with such a line is refused, naming the body's line, whether the stand-in takes in
		// all of it or only its first lines, which would be lost while the rest read as the
		// paragraph. The body is the exchange's third line.
		calling := renderExchangeForTest(t, &Node{Type: "doc", Children: []*Node{
			{Type: "paragraph", Attrs: Attrs{BlockID: Some("p")}, Children: []*Node{{Type: "text", Text: "a"}, {Type: "footnote_reference", Attrs: Attrs{Core: FootnoteAttrs{Label: Some("n")}}}}},
			{Type: "footnote_definition", Attrs: Attrs{BlockID: Some("d"), Core: FootnoteAttrs{Label: Some("n")}}, Children: []*Node{
				{Type: "paragraph", Attrs: Attrs{BlockID: Some("dp")}, Children: []*Node{{Type: "text", Text: "x"}}},
			}},
		}})
		indented := strings.Replace(calling, "\na[^n]\n", "\n    a[^n]\n", 1)
		if indented == calling {
			t.Fatalf("the paragraph calling the footnote is not written a[^n]:\n%s", calling)
		}
		partly := strings.Replace(calling, "\na[^n]\n", "\n    hello\n\na[^n]\n", 1)
		for _, row := range []struct{ name, text string }{
			{"a body a stand-in definition takes in", indented},
			{"a body whose first lines a stand-in definition takes in", partly},
		} {
			read, err := ParseExchange(row.text, exchangeTestHeader.Document, NewWriteBudget())
			if !errors.Is(err, ErrSchema) || refusedLine(err) != 3 {
				t.Errorf("%s: ParseExchange = %v, want ErrSchema naming line 3, the body's", row.name, err)
			}
			if read.Doc != nil {
				t.Errorf("%s: a refused exchange returns a tree", row.name)
			}
		}

		// Two trees of a textblock that starts with an html atom write one exchange, which the
		// reader cannot read back as either tree without misreading the other, and refuses as a
		// block of HTML: A, the atom `<div>`, a hard break and the text `WORDS`, and B, one atom
		// holding the two lines A writes; C, the comment `<!-- -->` alone, and D, the same comment
		// split across the atom `<!--` and the text ` -->`.
		atom := func(value string) *Node {
			return &Node{Type: "html", Attrs: Attrs{Core: HTMLAttrs{Value: Some(value)}}}
		}
		words := func(value string) *Node { return &Node{Type: "text", Text: value} }
		hardBreak := &Node{Type: "hardbreak", Attrs: Attrs{Core: HardbreakAttrs{IsInline: Some(false)}}}
		paragraph := func(children ...*Node) *Node {
			return &Node{Type: "doc", Children: []*Node{{Type: "paragraph", Attrs: Attrs{BlockID: Some("p")}, Children: children}}}
		}
		for _, pair := range []struct {
			name          string
			first, second *Node
		}{
			{"A and B", paragraph(atom("<div>"), hardBreak, words("WORDS")), paragraph(atom("<div>\\\nWORDS"))},
			{"C and D", paragraph(atom("<!-- -->")), paragraph(atom("<!--"), words(" -->"))},
		} {
			exchange := renderExchangeForTest(t, pair.first)
			if other := renderExchangeForTest(t, pair.second); other != exchange {
				t.Errorf("%s write two exchanges, so the pair shares no body: %s", pair.name, firstDifferentLine(exchange, other))
				continue
			}
			read, err := ParseExchange(exchange, exchangeTestHeader.Document, NewWriteBudget())
			if !errors.Is(err, ErrBlockHTML) || !strings.Contains(err.Error(), "block HTML is not accepted by Proof") {
				t.Errorf("%s: ParseExchange of the exchange both write = %v, want the refusal of block HTML", pair.name, err)
			}
			if read.Doc != nil || read.Revisions != nil {
				t.Errorf("%s: the exchange both write reads back as a tree, which one of the two is not", pair.name)
			}
		}
	})

	t.Run("render refusals", func(t *testing.T) {
		t.Parallel()
		paragraph := func(id, text string, marks ...Mark) *Node {
			node := &Node{Type: "paragraph", Children: []*Node{{Type: "text", Text: text, Marks: marks}}}
			if id != "" {
				node.Attrs = Attrs{BlockID: Some(id)}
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
			{"an attribute holding U+0000", &Node{Type: "doc", Children: []*Node{{Type: "code_block", Attrs: Attrs{BlockID: Some("c"), Core: CodeBlockAttrs{Language: Some("go\x00")}}}}}, exchangeTestHeader, ErrSchema},
			{"a header naming no document", smallExchangeDoc(), ExchangeHeader{Base: "tx-41"}, ErrExchange},
			{"a base holding U+0000", smallExchangeDoc(), ExchangeHeader{Base: "tx\x00-41", Document: exchangeTestHeader.Document}, ErrExchange},
			{"a document holding U+0000", smallExchangeDoc(), ExchangeHeader{Base: exchangeTestHeader.Base, Document: exchangeTestHeader.Document + "\x00"}, ErrExchange},
			{"a tree outside the schema", &Node{Type: "doc", Children: []*Node{{Type: "bullet_list", Attrs: Attrs{BlockID: Some("l")}, Children: []*Node{paragraph("p", "a")}}}}, exchangeTestHeader, ErrSchema},
			// Validate refuses such an object on a typed block, as an attribute its type does not
			// declare or a declared one of another kind, but not under a blockId key of its Block
			// map, which undeclaredAttributes passes and validateAttributeValue holds to no kind. No
			// writer outside tests builds that key (decodeBlockValues skips it), so the row puts the
			// object on a mark.
			{"a written mark's attribute holding U+0000 in a Y.Text attribute object", &Node{Type: "doc", Children: []*Node{paragraph("p", "a", Mark{
				Type: "link", Attrs: MarkAttrs{Core: LinkAttrs{Href: Some("https://example.com")}, carried: carriedAttrs{"extra": crdt.Attributes{"note": "a\x00b"}}},
			})}}, exchangeTestHeader, ErrSchema},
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
		doc.Children[0].Attrs = Attrs{BlockID: Some("q1"), Block: BlockValues{
			"urgency": "high", "multiple": false, "state": "answered", "answered_by": "user:zoë",
			"answered_at": "2026-12-07T03:48:11Z", "selected": []string{"REST"}, "answer": "Ship REST.",
			"invalid": "two option lists", "copied_from": "q0", "copied_from_document": "CORE-1/spec",
		}}
		doc.Children[1].Attrs = Attrs{BlockID: Some("d1"), Block: BlockValues{
			"from_ask": "dispatch://CORE-1/ask/0b6f4c0e-3d1a-4f5e-9a7b-2c8d1e0f3a4b", "replaced": false,
			"decided_by": "user:zoë", "kept_by": "user:zoë", "kept_text_sum": "e3b0c44298fc1c149afbf4c8996fb924",
		}}
		if err := doc.Validate(); err != nil {
			t.Fatal(err)
		}
		exchange, read := roundTripExchange(t, "the ask and the decision", doc)
		canonical, err := Render(read.Doc)
		if err != nil {
			t.Fatal(err)
		}
		for _, block := range read.Doc.Children {
			for _, attribute := range ServerAttributes(block.Type) {
				if _, held := block.Attrs.Block[attribute]; !held {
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
		_, read := roundTripExchange(t, "the staged elements", doc)
		canonical, err := Render(read.Doc)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := ParseForWrite(canonical, nil); !errors.Is(err, ErrSchema) || !strings.Contains(err.Error(), "cannot write it yet") {
			t.Errorf("a write of the staged elements read from an exchange: ParseForWrite = %v, want the refusal of an element this build cannot write yet", err)
		}
	})
}

// Each row's weight is what ParseExchange charges its exchange, counted by hand from the weights
// elementWeight gives; where the row's canonical Markdown makes the same blocks, it is also what
// that markdown weighs (MeasureDocument). Each row is read with exactly its weight left in the
// write, with one element less, and twice on one budget.
func TestExchangeSpendsTheWriteBudgetOnceForEachBlockAndInlineNode(t *testing.T) {
	t.Parallel()
	block := func(typeName, id string, children ...*Node) *Node {
		return &Node{Type: typeName, Attrs: Attrs{BlockID: Some(id)}, Children: children}
	}
	text := func(value string) *Node { return &Node{Type: "text", Text: value} }
	cell := func(typeName, id string, children ...*Node) *Node {
		return &Node{Type: typeName, Attrs: Attrs{BlockID: Some(id), Core: TableCellAttrs{Colspan: Some(1.0), Rowspan: Some(1.0), Colwidth: Null[[]float64](), Alignment: Null[string]()}}, Children: children}
	}
	list := &Node{Type: "bullet_list", Attrs: Attrs{BlockID: Some("l"), Core: BulletListAttrs{Spread: Some(false)}}, Children: []*Node{{
		Type:     "list_item",
		Attrs:    Attrs{BlockID: Some("i"), Core: ListItemAttrs{Checked: Null[bool](), Label: Some("•"), ListType: Some("bullet"), Spread: Some(false)}},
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
		block("paragraph", "p", text("a"), &Node{Type: "footnote_reference", Attrs: Attrs{Core: FootnoteAttrs{Label: Some("n")}}}),
		{Type: "footnote_definition", Attrs: Attrs{BlockID: Some("d"), Core: FootnoteAttrs{Label: Some("n")}}, Children: []*Node{block("paragraph", "dp", text("x"))}},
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
		{"code alone", []*Node{{Type: "code_block", Attrs: Attrs{BlockID: Some("c"), Core: CodeBlockAttrs{Language: Null[string]()}}, Children: []*Node{text(strings.Repeat("a line of code\n", 200))}}}, blockWeight, true},
		{"front matter and a rule", []*Node{{Type: "frontmatter", Attrs: Attrs{BlockID: Some("f")}, Children: []*Node{text("---\ntitle: t\n---")}}, block("hr", "r")}, 2 * blockWeight, false},
		{"an empty table", []*Node{emptyTable}, 3*blockWeight + tableCellWeight, false},
		{"a paragraph of text", []*Node{block("paragraph", "p", text("a"))}, blockWeight + inlineWeight, true},
		{"a heading of text", []*Node{{Type: "heading", Attrs: Attrs{BlockID: Some("h"), Core: HeadingAttrs{ID: Some(""), Level: Some(1.0)}}, Children: []*Node{text("Title")}}}, blockWeight + inlineWeight, true},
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
				markdown, math, err := RenderWritingMath(doc)
				if err != nil {
					t.Fatal(err)
				}
				if size := MeasureDocument(markdown, math); !size.Counted || size.Elements != row.weight {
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

// RenderExchange leaves the tree it writes as it was, so the tree's canonical rendering after an
// exchange is the one before it; the exchange read back renders to that canonical Markdown and
// those block offsets; and neither reader reads the other's form. That the canonical rendering's
// bytes are those of a build without the exchange is held by the rendering's own pinned tests. The
// exchange of a file holding a textblock that starts with an html atom opening a block of HTML
// (holdsTextblockLedByHTML) is held to its refusal rather than read back.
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
			if holdsTextblockLedByHTML(named.tree) {
				requireBlockHTMLRefusal(t, named.name, exchange)
			} else {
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

// holdsTextblockLedByHTML reports whether tree, a corpus file's, holds a textblock whose first
// child is an html atom that opens a block of HTML (ruledTextblockLead), whose exchange this build
// refuses for a defect of the exchange's written form. The exchange writes a textblock's inline
// content as the canonical rendering writes a paragraph, so the atom stands at the start of the
// textblock's body, where the block reader takes it as a block of HTML and refuses it
// (ErrBlockHTML). The reader cannot read such a body back instead: a textblock holding more nodes
// writes the same body, as the pairs of TestExchangeRenderParseRenderIsByteStable's refusals show,
// and only a change of the written form can tell the two apart. So each such file is held to
// the refusal (requireBlockHTMLRefusal) and every other file to its round trip; deleting the exchange
// removes this rule.
func holdsTextblockLedByHTML(tree *Node) bool {
	held := false
	Walk(tree, func(node *Node) bool {
		held = exchangeBodyOf(node.Type) == exchangeInlineBody && len(node.Children) > 0 && ruledTextblockLead(node.Children[0])
		return !held
	})
	return held
}

// ruledTextblockLead reports whether first, a textblock's first child, makes the textblock one
// holdsTextblockLedByHTML names: an html atom whose value, alone at the start of a line, the block
// reader refuses as a block of HTML. An atom that opens no such block, such as a complete tag a
// tab stands in, which a lone line holds as a paragraph's inline HTML to both readers, reads back
// from its body as at main.
func ruledTextblockLead(first *Node) bool {
	if first.Type != "html" {
		return false
	}
	_, err := Parse(attrsOf[HTMLAttrs](first.Attrs.Core).Value.Value() + "\n")
	return errors.Is(err, ErrBlockHTML)
}

// requireBlockHTMLRefusal fails t unless ParseExchange refuses exchange, the exchange of the
// corpus file name, which holdsTextblockLedByHTML names, with the refusal of block HTML and
// returns nothing it read.
func requireBlockHTMLRefusal(t *testing.T, name, exchange string) {
	t.Helper()
	read, err := ParseExchange(exchange, exchangeTestHeader.Document, NewWriteBudget())
	switch {
	case err == nil:
		t.Errorf("%s: the exchange reads it back: the rule no longer holds, remove it (holdsTextblockLedByHTML)", name)
	case !errors.Is(err, ErrBlockHTML) || !strings.Contains(err.Error(), "block HTML is not accepted by Proof"):
		t.Errorf("%s: ParseExchange = %v, want the refusal of a textblock that starts with an html atom opening a block of HTML, %q", name, err, "block HTML is not accepted by Proof")
	case read.Doc != nil || read.Revisions != nil:
		t.Errorf("%s: a refused exchange returns a tree or revisions", name)
	}
}

// A paragraph's or a heading's inline content travels as its canonical inline projection
// (ExchangeFormat), so each shape the browser editor writes that the projection does not tell
// apart reads back as the projection, spelled here by hand: the tree read back differs from the
// stored tree in that block's text alone, renders to the same canonical Markdown, and is written
// again to the same exchange.
func TestExchangeReadsInlineContentBackAsItsCanonicalProjection(t *testing.T) {
	t.Parallel()
	text := func(value string, marks ...Mark) *Node { return &Node{Type: "text", Text: value, Marks: marks} }
	comment := Mark{Type: "proofComment", Attrs: MarkAttrs{Core: RecordMarkAttrs{ID: Some("c1"), By: Some("user:zoë")}}}
	authored := Mark{Type: "proofAuthored", Attrs: MarkAttrs{Core: RecordMarkAttrs{By: Some("user:zoë")}}}
	for _, row := range []struct {
		name              string
		stored, projected []*Node
	}{
		{
			"a hard break marked isInline",
			[]*Node{text("a"), {Type: "hardbreak", Attrs: Attrs{Core: HardbreakAttrs{IsInline: Some(true)}}}, text("b")},
			[]*Node{text("a b")},
		},
		{
			"a line feed inside a text node",
			[]*Node{text("a\nb")},
			[]*Node{text("a"), {Type: "hardbreak", Attrs: Attrs{Core: HardbreakAttrs{IsInline: Some(false)}}}, text("b")},
		},
		{
			"adjacent text runs",
			[]*Node{text("a"), text("b")},
			[]*Node{text("ab")},
		},
		{
			"record marks",
			[]*Node{text("a", authored, comment), text("b")},
			[]*Node{text("ab")},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			paragraph := func(children []*Node) *Node {
				return &Node{Type: "doc", Children: []*Node{{Type: "paragraph", Attrs: Attrs{BlockID: Some("p")}, Children: children}}}
			}
			stored, projected := paragraph(row.stored), paragraph(row.projected)
			_, read := roundTripExchange(t, row.name, stored)
			if difference := exchangeDifference(projected, read.Doc); difference != "" {
				t.Errorf("the exchange reads back otherwise than the projection: %s", difference)
			}
			if difference := exchangeDifference(stored, read.Doc); !strings.Contains(difference, `the text of paragraph "p" reads back otherwise`) {
				t.Errorf("the tree read back compares with the stored tree as %q, want the paragraph's text named as what differs", difference)
			}
			want, err := Render(stored)
			if err != nil {
				t.Fatal(err)
			}
			if got, err := Render(read.Doc); err != nil || got != want {
				t.Errorf("the tree read back renders as %q (%v), want the stored tree's canonical Markdown %q", got, err, want)
			}
		})
	}
}

// An exchange's header says whether its document holds math, and that is what makes a pair of
// dollars in a body a formula. A document holding a formula, beside text whose dollars would pair
// in its paragraph and in a paragraph of its own, reads back to the same tree on this build, which
// creates no math: the formula is written bare and each text dollar that would pair escaped, in
// both paragraphs. Read without its math key, the same exchange reads the formula as text. A
// document holding no formula is written with no math key and its dollars bare, whatever its
// caller's header says.
func TestExchangeHeaderSaysWhetherItsDocumentHoldsMath(t *testing.T) {
	t.Parallel()
	text := func(value string) *Node { return &Node{Type: "text", Text: value} }
	paragraph := func(id string, children ...*Node) *Node {
		return &Node{Type: "paragraph", Attrs: Attrs{BlockID: Some(id)}, Children: children}
	}
	formula := &Node{Type: "math_inline", Children: []*Node{text("x^2")}}
	holding := &Node{Type: "doc", Children: []*Node{
		paragraph("f", text("Costs "), formula, text(" and $a$ as text.")),
		paragraph("t", text("Text $b$ alone.")),
	}}
	exchange, read := roundTripExchange(t, "a document holding math", holding)
	if want := (ExchangeHeader{Base: exchangeTestHeader.Base, Document: exchangeTestHeader.Document, Math: true}); read.Header != want {
		t.Errorf("the header reads back as %+v, want %+v", read.Header, want)
	}

	withoutKey := strings.Replace(exchange, `,"math":true}`, "}", 1)
	if withoutKey == exchange {
		t.Fatalf("the exchange of a document holding math has no math key:\n%s", exchange)
	}
	asText := &Node{Type: "doc", Children: []*Node{
		paragraph("f", text("Costs $x^2$ and $a$ as text.")),
		paragraph("t", text("Text $b$ alone.")),
	}}
	if difference := exchangeDifference(asText, parseExchangeForTest(t, withoutKey).Doc); difference != "" {
		t.Errorf("the exchange without its math key reads back otherwise than its formula as text: %s", difference)
	}

	none := &Node{Type: "doc", Children: []*Node{paragraph("t", text("Text $b$ alone."))}}
	written, err := RenderExchange(none, ExchangeHeader{Base: exchangeTestHeader.Base, Document: exchangeTestHeader.Document, Math: true}, exchangeRevisionOf)
	if err != nil {
		t.Fatal(err)
	}
	want := joinExchangeLines([]string{
		`dispatch-exchange-v1 {"base":"tx-41","document":"CORE-1/spec"}`,
		`::::dispatch-node {"attrs":{},"id":"t","kind":"node","revision":"r:t","type":"paragraph"}`,
		`Text $b$ alone.`,
		`::::dispatch-children`,
		`::::`,
	})
	if written != want {
		t.Errorf("a document holding no math is written otherwise: %s", firstDifferentLine(want, written))
	}
}

// An exchange reads back as the tree its writer wrote, whether or not the build that wrote it and
// the build that reads it create math. The header's Math alone decides whether a body's dollars
// read as formulas; the reader's build does not. A build that creates no math reads `Pay $b$
// now.` as text and exports that text with bare dollars and no math key. A build that creates
// math must read that exchange as the same text. Each document is a new document's write on the
// writer's build (writeOnMathBuild). A build that creates no math writes no formula, so in its
// rows the formula's dollars are text.
func TestExchangeReadsBackTheTreeItsWriterWroteWhetherOrNotEitherBuildCreatesMath(t *testing.T) {
	// Not parallel: a build that creates math is CreateStagedForTest's, which is process-wide.
	for _, writer := range mathBuilds {
		for _, reader := range mathBuilds {
			t.Run("written on the "+writer.name+", read on the "+reader.name, func(t *testing.T) {
				for _, document := range crossBuildDocuments {
					t.Run(document.name, func(t *testing.T) {
						tree, _ := writeOnMathBuild(t, writer.creating, document.markdown, document.formula)
						var exchange string
						onMathBuild(writer.creating, func() { exchange = renderExchangeForTest(t, tree) })
						var read Exchange
						onMathBuild(reader.creating, func() { read = parseExchangeForTest(t, exchange) })
						if read.Header.Math != holdsMath(tree) {
							t.Errorf("the header reads back with math %t for a document that holds math %t:\n%s", read.Header.Math, holdsMath(tree), exchange)
						}
						if difference := exchangeDifference(asWritten(tree), read.Doc); difference != "" {
							t.Errorf("the exchange reads back otherwise than the tree written: %s\n%s", difference, exchange)
						}
					})
				}
			})
		}
	}
}

// An exchange holding a formula whose open `\text{a` stands before a code span whose `}` would
// close its group on the written line, and display formulas whose sources hold a lone CR and a CR
// LF, reads back as the tree its writer wrote (asWritten), whether or not either build creates
// math. The inline body keeps the formula's bytes, `\text{a`, and writes the code span on the next
// line, where the space before it reads back, and each display body holds its source byte for
// byte, its CRs included: only the line feeds that frame a body are the exchange's. The tree read
// back holds those sources and writes the same exchange again.
func TestExchangeReadsBackAFormulaBoundaryAndDisplayCarriageReturnsAsItsWriterWroteThem(t *testing.T) {
	// Not parallel: a build that creates math is CreateStagedForTest's, which is process-wide.
	tree := &Node{Type: "doc", Children: []*Node{
		{Type: "paragraph", Attrs: Attrs{BlockID: Some("held")}, Children: []*Node{
			{Type: "math_inline", Children: mathText(`\text{a`)},
			{Type: "text", Text: " "},
			{Type: "text", Text: "}", Marks: []Mark{{Type: "inlineCode"}}},
		}},
		{Type: "math_block", Attrs: Attrs{BlockID: Some("cr")}, Children: mathText("a\rb")},
		{Type: "math_block", Attrs: Attrs{BlockID: Some("crlf")}, Children: mathText("a\r\nb")},
	}}
	want := joinExchangeLines([]string{
		`dispatch-exchange-v1 {"base":"tx-41","document":"CORE-1/spec","math":true}`,
		`::::dispatch-node {"attrs":{},"id":"held","kind":"node","revision":"r:held","type":"paragraph"}`,
		"$\\text{a$",
		"`}`",
		`::::dispatch-children`,
		`::::`,
		`::::dispatch-node {"attrs":{},"id":"cr","kind":"node","revision":"r:cr","type":"math_block"}`,
		"a\rb",
		`::::dispatch-children`,
		`::::`,
		`::::dispatch-node {"attrs":{},"id":"crlf","kind":"node","revision":"r:crlf","type":"math_block"}`,
		"a\r",
		"b",
		`::::dispatch-children`,
		`::::`,
	})
	for _, writer := range mathBuilds {
		for _, reader := range mathBuilds {
			t.Run("written on the "+writer.name+", read on the "+reader.name, func(t *testing.T) {
				var exchange string
				onMathBuild(writer.creating, func() { exchange = renderExchangeForTest(t, tree) })
				if exchange != want {
					t.Fatalf("the exchange is written otherwise: %s\n got: %q\nwant: %q", firstDifferentLine(want, exchange), exchange, want)
				}
				var read Exchange
				onMathBuild(reader.creating, func() { read = parseExchangeForTest(t, exchange) })
				if !read.Header.Math {
					t.Errorf("the header reads back with no math for a document holding formulas:\n%s", exchange)
				}
				if difference := exchangeDifference(asWritten(tree), read.Doc); difference != "" {
					t.Errorf("the exchange reads back otherwise than the tree written: %s", difference)
				}
				if got := formulaSources(read.Doc, "math_inline"); !slices.Equal(got, []string{`\text{a`}) {
					t.Errorf("the exchange reads back the inline sources %q, want the written %q", got, `\text{a`)
				}
				if got := formulaSources(read.Doc, "math_block"); !slices.Equal(got, []string{"a\rb", "a\r\nb"}) {
					t.Errorf("the exchange reads back the display sources %q, want %q", got, []string{"a\rb", "a\r\nb"})
				}
				var again string
				onMathBuild(writer.creating, func() { again = renderExchangeForTest(t, read.Doc) })
				if again != exchange {
					t.Errorf("the tree read back is written again otherwise: %s", firstDifferentLine(exchange, again))
				}
			})
		}
	}
}

// An exchange writes each inline body from the tree its writer writes (asWritten), whose formulas
// hold their canonical and contextual sources, and not from the tree as given: a source typed with
// an edge space is written in its canonical form, and an open `\text{a` right before raw HTML whose
// `}` no line slot can keep off the formula's line is written `\text {a`, as the document's own
// rendering writes both. The inline writer writes each formula's source as the tree holds it, so
// only asWritten gives these bodies; the exchange reads back those sources.
func TestExchangeWritesEachInlineFormulaAsTheDocumentsRenderingDoes(t *testing.T) {
	// Not parallel: a build that creates math is CreateStagedForTest's, which is process-wide.
	tree := &Node{Type: "doc", Children: []*Node{
		{Type: "paragraph", Attrs: Attrs{BlockID: Some("typed")}, Children: []*Node{
			{Type: "text", Text: "Before "},
			{Type: "math_inline", Children: mathText("a ")},
			{Type: "text", Text: " after."},
		}},
		{Type: "paragraph", Attrs: Attrs{BlockID: Some("apart")}, Children: []*Node{
			{Type: "math_inline", Children: mathText(`\text{a`)},
			{Type: "html", Attrs: Attrs{Core: HTMLAttrs{Value: Some(`<i data-x="}">`)}}},
		}},
	}}
	want := joinExchangeLines([]string{
		`dispatch-exchange-v1 {"base":"tx-41","document":"CORE-1/spec","math":true}`,
		`::::dispatch-node {"attrs":{},"id":"typed","kind":"node","revision":"r:typed","type":"paragraph"}`,
		"Before $a$ after.",
		`::::dispatch-children`,
		`::::`,
		`::::dispatch-node {"attrs":{},"id":"apart","kind":"node","revision":"r:apart","type":"paragraph"}`,
		"$\\text {a$<i data-x=\"}\">",
		`::::dispatch-children`,
		`::::`,
	})
	var exchange string
	onMathBuild(true, func() { exchange = renderExchangeForTest(t, tree) })
	if exchange != want {
		t.Fatalf("the exchange is written otherwise: %s\n got: %q\nwant: %q", firstDifferentLine(want, exchange), exchange, want)
	}
	var read Exchange
	onMathBuild(true, func() { read = parseExchangeForTest(t, exchange) })
	if got := formulaSources(read.Doc, "math_inline"); !slices.Equal(got, []string{"a", `\text {a`}) {
		t.Errorf("the exchange reads back the inline sources %q, want %q", got, []string{"a", `\text {a`})
	}
}

// Inline HTML on the line a hard break of the written tree opens, in each inline body, a heading's
// included, reads back from an exchange as the written tree, and the tree read back writes the same
// exchange (roundTripExchange).
func TestExchangeKeepsAHardBreakBeforeInlineHTML(t *testing.T) {
	t.Parallel()
	text := func(value string) *Node { return &Node{Type: "text", Text: value} }
	html := func(value string) *Node {
		return &Node{Type: "html", Attrs: Attrs{Core: HTMLAttrs{Value: Some(value)}}}
	}
	onBreak := func(value string) []*Node {
		return []*Node{text("x"), {Type: "hardbreak", Attrs: Attrs{Core: HardbreakAttrs{IsInline: Some(false)}}}, html(value)}
	}
	var rows []namedTree
	for _, container := range hardBreakGridContainers {
		for _, shape := range []struct {
			name     string
			children []*Node
		}{
			{"a block-level tag", onBreak("<div>")},
			{"a comment", onBreak("<!-- c -->")},
			{"HTML whose second line opens a list", onBreak("<span a=\"\n- y\n\">")},
			{"a block-level tag after a line feed in text", []*Node{text("x\n"), html("<div>")}},
		} {
			rows = append(rows, namedTree{shape.name + " " + container.name, hardBreakRowTree(t, container.before, shape.children...)})
		}
	}
	rows = append(rows, namedTree{"a block-level tag in a heading of level 1", &Node{Type: "doc", Children: []*Node{
		{Type: "heading", Attrs: Attrs{BlockID: Some("h"), Core: HeadingAttrs{ID: Some(""), Level: Some(1.0)}}, Children: onBreak("<div>")},
	}}})
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			roundTripExchange(t, row.name, row.tree)
		})
	}
}

// withCore is a setter of a node's core attributes of type T: set changes a copy of them, which
// the node then holds.
func withCore[T CoreAttrs](set func(*T)) func(*Node) {
	return func(node *Node) {
		core := attrsOf[T](node.Attrs.Core)
		set(&core)
		node.Attrs.Core = core
	}
}

// A built-in block's attributes are held to the names and shapes its writers give them
// (exchangeBuiltInAttributes). Values only the browser editor writes, an ordered item's label and
// type, a heading's slug and a column's width, read back as the exchange holds them; every other
// value is refused (ErrSchema), naming the line of its block's header, before anything renders it.
// RenderExchange refuses each value in a stored tree too, naming the block, so no export writes an
// exchange its import refuses. The first row is a level a heading's typed field does not hold
// (coreHeadingLevel), which the tree carries as written and the rendering reads as 1, and the
// second a value whose rendering would write blocks the tree does not hold. A value Go code sets
// on a typed field itself, as SetHeadingLevel sets a level, reaches that field's own rule in
// RenderExchange (the level, order, width and span rules), which refuses it, naming the block and
// the value. No decode leaves such a level or order there (coreHeadingLevel, coreListOrder).
func TestExchangeHoldsEachBuiltInBlockAttributeToItsShape(t *testing.T) {
	t.Parallel()
	paragraph := func(id, text string) *Node {
		return &Node{Type: "paragraph", Attrs: Attrs{BlockID: Some(id)}, Children: []*Node{{Type: "text", Text: text}}}
	}
	doc := &Node{Type: "doc", Children: []*Node{
		{Type: "heading", Attrs: Attrs{BlockID: Some("h"), Core: HeadingAttrs{ID: Some("a-title"), Level: Some(2.0)}}, Children: []*Node{{Type: "text", Text: "A title"}}},
		{Type: "code_block", Attrs: Attrs{BlockID: Some("c"), Core: CodeBlockAttrs{Language: Some("go")}}, Children: []*Node{{Type: "text", Text: "x := 1"}}},
		{Type: "ordered_list", Attrs: Attrs{BlockID: Some("o"), Core: OrderedListAttrs{Order: Some(3.0), Spread: Some(false)}}, Children: []*Node{
			{Type: "list_item", Attrs: Attrs{BlockID: Some("i"), Core: ListItemAttrs{Checked: Null[bool](), Label: Some("3."), ListType: Some("ordered"), Spread: Some(false)}}, Children: []*Node{paragraph("ip", "third")}},
		}},
		{Type: "table", Attrs: Attrs{BlockID: Some("t")}, Children: []*Node{
			{Type: "table_header_row", Attrs: Attrs{BlockID: Some("th-row")}, Children: []*Node{
				{Type: "table_header", Attrs: Attrs{BlockID: Some("th"), Core: TableCellAttrs{Alignment: Some("center"), Colspan: Some(1.0), Colwidth: Some([]float64{120}), Rowspan: Some(1.0)}}, Children: []*Node{paragraph("th-p", "head")}},
			}},
			{Type: "table_row", Attrs: Attrs{BlockID: Some("td-row")}, Children: []*Node{
				{Type: "table_cell", Attrs: Attrs{BlockID: Some("td"), Core: TableCellAttrs{Alignment: Null[string](), Colspan: Some(1.0), Colwidth: Null[[]float64](), Rowspan: Some(1.0)}}, Children: []*Node{paragraph("td-p", "cell")}},
			}},
		}},
		{Type: "footnote_definition", Attrs: Attrs{BlockID: Some("d"), Core: FootnoteAttrs{Label: Some("n")}}, Children: []*Node{paragraph("d-p", "note")}},
	}}
	exchange, _ := roundTripExchange(t, "the editor's attribute values", doc)
	lines := strings.Split(exchange, "\n")
	// refusedStored fails t unless RenderExchange refuses doc with set applied to block id
	// (ErrSchema), naming the block and holding words.
	refusedStored := func(name, id string, set func(*Node), words string) {
		t.Helper()
		stored := cloneNode(doc)
		Walk(stored, func(node *Node) bool {
			if node.ID() == id {
				set(node)
			}
			return true
		})
		_, err := RenderExchange(stored, exchangeTestHeader, exchangeRevisionOf)
		if !errors.Is(err, ErrSchema) || !strings.Contains(err.Error(), fmt.Sprintf("block %q: ", id)) || !strings.Contains(err.Error(), words) {
			t.Errorf("%s: RenderExchange of a stored tree holding it = %v, want ErrSchema naming block %q with %q", name, err, id, words)
		}
	}
	for _, row := range []struct {
		name, id, old, with string
	}{
		{"a heading level of 10^12", "h", `"level":2`, `"level":1000000000000`},
		{"a code language holding a line feed and a typed block's opening line", "c", `"language":"go"`, `"language":"go\n:::ask{#x}"`},
		{"a heading level past six", "h", `"level":2`, `"level":7`},
		{"a heading level of 0", "h", `"level":2`, `"level":0`},
		{"a heading level that is no whole number", "h", `"level":2`, `"level":2.5`},
		{"a heading level written as a string", "h", `"level":2`, `"level":"2"`},
		{"a heading slug that is no string", "h", `"id":"a-title"`, `"id":null`},
		{"an attribute no heading holds", "h", `{"id":"a-title"`, `{"href":"x","id":"a-title"`},
		{"a code language holding a carriage return", "c", `"language":"go"`, `"language":"go\r"`},
		{"a code language that is no string", "c", `"language":"go"`, `"language":1`},
		{"a code language of two words, which its fence reads back as the first", "c", `"language":"go"`, `"language":"go extra"`},
		{"a code language holding a backslash escape", "c", `"language":"go"`, `"language":"a\\*b"`},
		{"a code language holding a character reference", "c", `"language":"go"`, `"language":"a&amp;b"`},
		{"a code language opening with a space", "c", `"language":"go"`, `"language":" go"`},
		{"a code language ending in a tab", "c", `"language":"go"`, `"language":"go\t"`},
		{"a code language opening with a tilde and holding a backtick", "c", `"language":"go"`, "\"language\":\"~a`b\""},
		{"an ordered list's first number past nine digits", "o", `"order":3`, `"order":1000000000`},
		{"a negative first number", "o", `"order":3`, `"order":-1`},
		{"a list's spread written as a string", "o", `"spread":false`, `"spread":"false"`},
		{"a task state that is no bool", "i", `"checked":null`, `"checked":"yes"`},
		{"an item label that is no string", "i", `"label":"3."`, `"label":3`},
		{"a column span of 0", "th", `"colspan":1`, `"colspan":0`},
		{"a row span that is no whole number", "td", `"rowspan":1`, `"rowspan":1.5`},
		{"column widths that are no numbers", "th", `"colwidth":[120]`, `"colwidth":["120"]`},
		{"an alignment that is no string", "td", `"alignment":null`, `"alignment":1`},
		{"an empty footnote label", "d", `"label":"n"`, `"label":""`},
		{"an attribute no paragraph holds", "d-p", `"attrs":{}`, `"attrs":{"level":1}`},
		{"an attribute no table holds", "t", `"attrs":{}`, `"attrs":{"spread":false}`},
	} {
		opening := slices.IndexFunc(lines, func(line string) bool {
			return strings.Contains(line, exchangeNodeMarker+" ") && strings.Contains(line, `"id":"`+row.id+`"`)
		})
		if opening < 0 {
			t.Fatalf("%s: the exchange holds no block %q:\n%s", row.name, row.id, exchange)
		}
		changed := slices.Clone(lines)
		changed[opening] = strings.Replace(lines[opening], row.old, row.with, 1)
		if changed[opening] == lines[opening] {
			t.Fatalf("%s: the header of block %q holds no %s: %s", row.name, row.id, row.old, lines[opening])
		}
		read, err := ParseExchange(strings.Join(changed, "\n"), exchangeTestHeader.Document, NewWriteBudget())
		if !errors.Is(err, ErrSchema) || refusedLine(err) != opening+1 {
			t.Errorf("%s: ParseExchange = %v, want ErrSchema naming line %d, the block's header", row.name, err, opening+1)
		}
		if read.Doc != nil {
			t.Errorf("%s: a refused exchange returns a tree", row.name)
		}
		// The stored tree holding the value, as the typed attributes hold it once decoded as its JSON
		// form is, as open decodes it: RenderExchange refuses it, naming the block, before it writes
		// anything.
		_, value, _ := strings.Cut(changed[opening], exchangeNodeMarker+" ")
		var header exchangeEnvelopeHeader
		if err := json.Unmarshal([]byte(value), &header); err != nil {
			t.Fatalf("%s: the changed header is no JSON: %v", row.name, err)
		}
		refusedStored(row.name, row.id, func(node *Node) {
			node.Attrs = decodeNodeAttrs(node.Type, header.Attributes, false, false)
			node.SetID(row.id)
		}, "")
	}
	for _, row := range []struct {
		name, id string
		set      func(*Node)
		words    string
	}{
		{"a typed heading level of 7", "h", withCore(func(h *HeadingAttrs) { h.Level = Some(7.0) }), `holds 7 as its "level", which is a whole number from 1 to 6`},
		{"a typed heading level of 0", "h", withCore(func(h *HeadingAttrs) { h.Level = Some(0.0) }), `holds 0 as its "level", which is a whole number from 1 to 6`},
		{"a typed heading level of 2.5", "h", withCore(func(h *HeadingAttrs) { h.Level = Some(2.5) }), `holds 2.5 as its "level", which is a whole number from 1 to 6`},
		{"a typed first number past nine digits", "o", withCore(func(o *OrderedListAttrs) { o.Order = Some(1e9) }), `holds 1000000000 as its "order", which is a whole number from 0 to 999999999`},
		{"a typed negative first number", "o", withCore(func(o *OrderedListAttrs) { o.Order = Some(-1.0) }), `holds -1 as its "order", which is a whole number from 0 to 999999999`},
		{"a typed column width that is NaN", "th", withCore(func(c *TableCellAttrs) { c.Colwidth = Some([]float64{math.NaN()}) }), `holds [NaN] as its "colwidth", which is null or a list of numbers`},
		{"a typed column width that is infinite", "th", withCore(func(c *TableCellAttrs) { c.Colwidth = Some([]float64{math.Inf(1)}) }), `holds [+Inf] as its "colwidth", which is null or a list of numbers`},
		{"a typed column span that is infinite", "td", withCore(func(c *TableCellAttrs) { c.Colspan = Some(math.Inf(1)) }), `holds +Inf as its "colspan", which is a whole number of 1 or more`},
	} {
		refusedStored(row.name, row.id, row.set, row.words)
	}
}

// exchangeAttributeFault names the first faulty attribute in byte order, whatever order the map
// gives the attributes in: the empty name, which sorts first and which no block holds, before any
// other, and otherwise the least of several faults, of a name or of a shape. Each row's attributes
// are decoded into the typed attributes as their JSON form is, as open decodes them, which carries
// a value its typed field does not hold, a level of 7 or an id of 1, as written. Each refusal is
// held to naming that attribute and no other the block holds, whatever its wording.
func TestExchangeNamesTheFirstFaultyAttributeInByteOrder(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		attrs  map[string]any
		faulty string
	}{
		{"an empty name beside other faults", map[string]any{"": true, "href": "x", "id": "a", "level": 7.0}, ""},
		{"three faults", map[string]any{"href": "x", "id": "a", "level": 0.0, "zoom": 1.0}, "href"},
		{"a fault of shape before one of name", map[string]any{"id": 1.0, "level": 2.0, "slug": "x"}, "id"},
	} {
		attrs := decodeNodeAttrs("heading", row.attrs, false, false)
		// Go ranges over a map's keys in another order each time, so each row is asked many times.
		for range 64 {
			fault := exchangeAttributeFault("heading", attrs)
			for name := range row.attrs {
				if named := strings.Contains(fault, strconv.Quote(name)); named != (name == row.faulty) {
					t.Fatalf("%s: exchangeAttributeFault = %q, want it to name attribute %q and no other", row.name, fault, row.faulty)
				}
			}
		}
	}
	if fault := exchangeAttributeFault("heading", Attrs{Core: HeadingAttrs{ID: Some("a"), Level: Some(2.0)}}); fault != "" {
		t.Errorf("a heading holding its attributes in their shapes: exchangeAttributeFault = %q, want none", fault)
	}
}

// A code language is read from an exchange, and written to one, only where the canonical Markdown
// reads it back as written (fenceLanguageReadsBack). Each language taken is read back so: words
// holding the characters the parser keeps as written, a backslash before a letter and an ampersand
// that opens no character reference, one holding the other fence's character, and the empty
// language the editor gives a bare fence, which the parser reads as null. Each language refused is
// read back as another word by Parse, or refused.
func TestExchangeTakesOnlyACodeLanguageTheCanonicalMarkdownReadsBack(t *testing.T) {
	t.Parallel()
	code := func(language string) *Node {
		return &Node{Type: "doc", Children: []*Node{
			{Type: "code_block", Attrs: Attrs{BlockID: Some("c"), Core: CodeBlockAttrs{Language: Some(language)}}, Children: []*Node{{Type: "text", Text: "x"}}},
		}}
	}
	readBack := func(language string) (Attr[string], error) {
		markdown, err := Render(code(language))
		if err != nil {
			return Attr[string]{}, err
		}
		doc, err := Parse(markdown)
		if err != nil {
			return Attr[string]{}, err
		}
		return attrsOf[CodeBlockAttrs](doc.Children[0].Attrs.Core).Language, nil
	}
	for _, language := range []string{"go", "c++", `a\qb`, "a&bogus;b", "~x", "a`b", ""} {
		roundTripExchange(t, fmt.Sprintf("code in %q", language), code(language))
		want := Some(language)
		if language == "" {
			want = Null[string]()
		}
		if got, err := readBack(language); err != nil || got != want {
			t.Errorf("the canonical Markdown of code in %q reads its language back as %#v (%v), want %#v", language, got, err, want)
		}
	}
	for _, language := range []string{"go extra", `a\*b`, "a&amp;b", " go", "go\t", "~a`b"} {
		if got, err := readBack(language); err == nil && got == Some(language) {
			t.Errorf("the canonical Markdown of code in %q reads it back as written, which the exchange refuses", language)
		}
	}
}

// A cell's spans and widths are carried as the editor stores them, whatever the canonical
// rendering writes of them: a colspan of 2000, which the editor keeps from a pasted table and the
// rendering writes as maxColspan columns, with one width for each column it spans, as the editor's
// column resizing writes them, over a body row of 2000 cells; and a rowspan of 65535 in a table of
// one body row, which the rendering writes as the rows the table has left and the editor's table
// plugin cuts to them on the table's next edit (fixTables). A cell's widths are carried too where
// they are fewer or more than the columns it spans: a merge of two cells and a resize of their
// column, made at once, store a colspan of 2 holding one width.
func TestExchangeCarriesTheSpansTheEditorStores(t *testing.T) {
	t.Parallel()
	cell := func(typeName, id string, colspan, rowspan float64, colwidth Attr[[]float64]) *Node {
		return &Node{
			Type:     typeName,
			Attrs:    Attrs{BlockID: Some(id), Core: TableCellAttrs{Alignment: Null[string](), Colspan: Some(colspan), Colwidth: colwidth, Rowspan: Some(rowspan)}},
			Children: []*Node{{Type: "paragraph", Attrs: Attrs{BlockID: Some(id + "-p")}}},
		}
	}
	row := func(typeName, id string, cells ...*Node) *Node {
		return &Node{Type: typeName, Attrs: Attrs{BlockID: Some(id)}, Children: cells}
	}
	widths := make([]float64, 2000)
	widths[0] = 120
	body := make([]*Node, 2000)
	for index := range body {
		body[index] = cell("table_cell", fmt.Sprintf("wide-%d", index), 1, 1, Null[[]float64]())
	}
	wide := &Node{Type: "table", Attrs: Attrs{BlockID: Some("wide")}, Children: []*Node{
		row("table_header_row", "wide-head", cell("table_header", "wide-spanning", 2000, 1, Some(widths))),
		row("table_row", "wide-body", body...),
	}}
	tall := &Node{Type: "table", Attrs: Attrs{BlockID: Some("tall")}, Children: []*Node{
		row("table_header_row", "tall-head", cell("table_header", "tall-head-1", 1, 1, Null[[]float64]())),
		row("table_row", "tall-body", cell("table_cell", "tall-spanning", 1, 65535, Null[[]float64]())),
	}}
	roundTripExchange(t, "the spans the editor stores", &Node{Type: "doc", Children: []*Node{wide, tall}})
	for _, stored := range []struct {
		name     string
		colspan  int
		colwidth []float64
	}{
		{"column widths fewer than the columns the cell spans", 1, []float64{}},
		{"column widths more than the columns the cell spans", 1, []float64{120, 80}},
		{"a column span its widths do not cover", 2, []float64{120}},
	} {
		t.Run(stored.name, func(t *testing.T) {
			t.Parallel()
			cells := make([]*Node, stored.colspan)
			for index := range cells {
				cells[index] = cell("table_cell", fmt.Sprintf("under-%d", index), 1, 1, Null[[]float64]())
			}
			table := &Node{Type: "table", Attrs: Attrs{BlockID: Some("t")}, Children: []*Node{
				row("table_header_row", "head", cell("table_header", "spanning", float64(stored.colspan), 1, Some(stored.colwidth))),
				row("table_row", "body", cells...),
			}}
			roundTripExchange(t, stored.name, &Node{Type: "doc", Children: []*Node{table}})
		})
	}
}

// A character reference can put a carriage return in text. An exchange keeps that character
// and the literal delimiters beside it.
func TestExchangeKeepsCarriageReturnText(t *testing.T) {
	t.Parallel()
	for name, markdown := range map[string]string{
		"after a hard break":      "a\\\n&#13;b\n",
		"beside a delimiter pair": "a&#13; \\*!\\*\n",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			doc, err := Parse(markdown)
			if err != nil {
				t.Fatal(err)
			}
			doc.Children[0].Attrs.BlockID = Some("p")
			roundTripExchange(t, name, doc)
		})
	}
}

// A character reference can put a carriage return in a link or image title, in an image alt and
// in a destination, where a backslash can stand right before it. Each of those places has a writer
// of its own (titleSuffix, imageAlt, escapeDestination), and imageAlt writes an alt in one of three
// forms (its fast path, its written form and its fallback), each with a case of its own. Each case
// is one writer's: the document's rendering reads back through ParseForWrite, which reads a raw
// carriage return as a line feed (LineFeeds), and through an exchange with the carriage return in
// its place. The fallback reads the written form's alt back as well, so that case also holds the
// rendering to its bytes (rendered).
func TestWriteBackKeepsCarriageReturnsInLinksAndImages(t *testing.T) {
	t.Parallel()
	linked := func(href string, title Attr[string]) *Node {
		return &Node{Type: "text", Text: "x", Marks: []Mark{{Type: "link", Attrs: MarkAttrs{Core: LinkAttrs{Href: Some(href), Title: title}}}}}
	}
	for _, test := range []struct {
		name   string
		inline *Node
		// place is the value of an inline node of inline's type that the carriage return stands in.
		place func(inline *Node) string
		// rendered, where it is set, is the rendering the document must have: a round trip alone
		// cannot tell two forms of a writer apart where both read back as the value.
		rendered string
	}{
		{
			name:   "a link title (titleSuffix)",
			inline: linked("u", Some("a\rb")),
			place:  func(inline *Node) string { return linkOf(inline.Marks).title },
		},
		{
			name:   "an image alt (imageAlt)",
			inline: &Node{Type: "image", Attrs: Attrs{Core: ImageAttrs{Src: Some("u"), Alt: Some("a\rb"), Title: Null[string]()}}},
			place:  func(inline *Node) string { return attrsOf[ImageAttrs](inline.Attrs.Core).Alt.Value() },
		},
		{
			name:   "an image alt with a bracket (imageAlt's written form)",
			inline: &Node{Type: "image", Attrs: Attrs{Core: ImageAttrs{Src: Some("u"), Alt: Some("a].\rb"), Title: Null[string]()}}},
			place:  func(inline *Node) string { return attrsOf[ImageAttrs](inline.Attrs.Core).Alt.Value() },
			// The written form escapes the bracket alone, where the fallback, `a\]\.&#13;b`, escapes
			// the full stop too.
			rendered: "![a\\].&#13;b](u)\n",
		},
		{
			name:   "an image alt with a backslash before the carriage return (imageAlt's fallback)",
			inline: &Node{Type: "image", Attrs: Attrs{Core: ImageAttrs{Src: Some("u"), Alt: Some("a\\\rb"), Title: Null[string]()}}},
			place:  func(inline *Node) string { return attrsOf[ImageAttrs](inline.Attrs.Core).Alt.Value() },
		},
		{
			name:   "a link destination after a backslash (escapeDestination)",
			inline: linked("a\\\rb", Null[string]()),
			place:  func(inline *Node) string { return linkOf(inline.Marks).href },
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			want := test.place(test.inline)
			// placed is the place in read, a document read back, and false where read does not hold
			// one paragraph of one inline node of the case's type.
			placed := func(read *Node) (string, bool) {
				if len(read.Children) != 1 || len(read.Children[0].Children) != 1 || read.Children[0].Children[0].Type != test.inline.Type {
					return "", false
				}
				return test.place(read.Children[0].Children[0]), true
			}
			doc := &Node{Type: "doc", Children: []*Node{{Type: "paragraph", Attrs: Attrs{BlockID: Some("p")}, Children: []*Node{test.inline}}}}
			markdown := mustRender(t, doc)
			if test.rendered != "" && markdown != test.rendered {
				t.Errorf("Render() = %q, want %q", markdown, test.rendered)
			}
			written, err := ParseForWrite(markdown, nil)
			if err != nil {
				t.Fatalf("ParseForWrite(%q) = %v", markdown, err)
			}
			if got, ok := placed(written); !ok || got != want {
				t.Errorf("ParseForWrite(%q) reads back %q (as one %s: %v), want %q", markdown, got, test.inline.Type, ok, want)
			}
			exchange, read := roundTripExchange(t, test.name, doc)
			if got, ok := placed(read.Doc); !ok || got != want {
				t.Errorf("the exchange %q reads back %q (as one %s: %v), want %q", exchange, got, test.inline.Type, ok, want)
			}
		})
	}
}

// A footnote label holding a backslash right before white space, which the label writes as a
// reference, reads back as written wherever the label is written (escapeFootnoteLabel): in the
// reference, in a definition opening on its marker's line, in one opening on the line after it,
// as the only block a spread list item writes does (definitionOpensOnALaterLine), and in an
// exchange, in the reference's body and in the stand-in definition that body is read beside
// (writeStandInDefinition). Each case writes a reference and its definition and reads both labels
// back through ParseForWrite and through an exchange.
func TestWriteBackKeepsABackslashBeforeWhiteSpaceInAFootnoteLabel(t *testing.T) {
	t.Parallel()
	paragraph := func(id string, children ...*Node) *Node {
		return &Node{Type: "paragraph", Attrs: Attrs{BlockID: Some(id)}, Children: children}
	}
	alone := func(definition *Node) *Node { return definition }
	// inItem holds definition in a spread list item that writes nothing else: the item opens with
	// the empty paragraph its schema asks for, which writes nothing.
	inItem := func(definition *Node) *Node {
		item := &Node{
			Type:     "list_item",
			Attrs:    Attrs{BlockID: Some("i"), Core: ListItemAttrs{Checked: Null[bool](), Label: Some("•"), ListType: Some("bullet"), Spread: Some(true)}},
			Children: []*Node{paragraph("i-p"), definition},
		}
		return &Node{Type: "bullet_list", Attrs: Attrs{BlockID: Some("l"), Core: BulletListAttrs{Spread: Some(true)}}, Children: []*Node{item}}
	}
	for _, test := range []struct {
		name, label string
		// place is the block the definition is written in.
		place func(definition *Node) *Node
		// laterLine is whether the rendering opens the definition on the line after its marker.
		laterLine bool
	}{
		{"a backslash before a space (escapeFootnoteLabel)", "a\\ b", alone, false},
		{"a backslash before a carriage return (escapeFootnoteLabel)", "a\\\rb", alone, false},
		{"a backslash before a space, defined on a later line (escapeFootnoteLabel)", "a\\ b", inItem, true},
		{"a backslash before a carriage return, defined on a later line (escapeFootnoteLabel)", "a\\\rb", inItem, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			label := FootnoteAttrs{Label: Some(test.label)}
			reference := &Node{Type: "footnote_reference", Attrs: Attrs{Core: label}}
			definition := &Node{Type: "footnote_definition", Attrs: Attrs{BlockID: Some("d"), Core: label}, Children: []*Node{
				paragraph("d-p", &Node{Type: "text", Text: "d"}),
			}}
			doc := &Node{Type: "doc", Children: []*Node{paragraph("p", &Node{Type: "text", Text: "x"}, reference), test.place(definition)}}
			want := []string{test.label, test.label}
			markdown := mustRender(t, doc)
			if later := strings.Contains(markdown, "]:\n"); later != test.laterLine {
				t.Fatalf("Render() = %q opens the definition on the line after its marker: %v, want %v", markdown, later, test.laterLine)
			}
			written, err := ParseForWrite(markdown, nil)
			if err != nil {
				t.Fatalf("ParseForWrite(%q) = %v", markdown, err)
			}
			if got := footnoteLabelsInDocument(written); !slices.Equal(got, want) {
				t.Errorf("ParseForWrite(%q) reads back the labels %q, want %q", markdown, got, want)
			}
			exchange, read := roundTripExchange(t, test.name, doc)
			if got := footnoteLabelsInDocument(read.Doc); !slices.Equal(got, want) {
				t.Errorf("the exchange %q reads back the labels %q, want %q", exchange, got, want)
			}
		})
	}
}
