// Package editgen makes documents and agents' edits of them, for a test that compares two answers to
// one edit.
package editgen

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// Gen makes the same documents and edits for the same seed and texts.
type Gen struct {
	*rand.Rand
	texts []string
	named int
}

// New starts a generator. Each of texts is a Markdown text that a document can be made of.
func New(seed uint64, texts []string) *Gen {
	return &Gen{Rand: rand.New(rand.NewPCG(20270102, seed)), texts: texts}
}

func (g *Gen) one(from ...string) string { return from[g.IntN(len(from))] }

func (g *Gen) oneIn(count int) bool { return g.IntN(count) == 0 }

func (g *Gen) id() string {
	g.named++
	return fmt.Sprintf("b%d", g.named)
}

var placeholder = regexp.MustCompile(`§w|§id`)

// filled gives each §id of text a new id, and each §w a word that stands nowhere else, so that a
// quote of it names one place.
func (g *Gen) filled(text string) string {
	return placeholder.ReplaceAllStringFunc(text, func(found string) string {
		if found == "§id" {
			return g.id()
		}
		g.named++
		return fmt.Sprintf("w%d", g.named)
	})
}

func (g *Gen) words() string {
	return g.filled(g.one(
		"alpha", "beta §w", "é §w gamma", "**§w** end.", "`§w` alpha", "[§w](https://example.com/a)", "🎉 §w", "§w🎉", "cafe\u0301 §w",
		"**§w**🎉", "e\u0301**§w**e\u0301", "~~§w~~ up", "*§w* and **beta**", "![§w](https://example.com/p.png)", `§w \_beta\_`,
		"https://example.com/b §w", "x <span> §w", "§w & beta", "§w | beta",
	))
}

var plainBlocks = []string{
	"# alpha §w", "### §w", "## **§w** gamma", "alpha **§w beta** gamma `§w`", "§w [one §w](https://example.com/a) alpha *gamma* end.",
	"https://example.com/b §w ~~beta~~ é😀 up", "one", "§w one two", "§w🎉 **bold**🎉 then 🎉 §w", "e\u0301**§w**e\u0301 cafe\u0301 §w",
	"*§w **deep** §w* and ***both***", "first §w\\\nsecond §w", "```\nalpha\n§w\n```", "```go\nx := `§w`\n```", "- alpha\n- **beta** §w\n  - alpha §w", "- §w\n\n- beta\n\n  §w",
	"- [ ] one §w\n- [x] alpha", "1. alpha §w\n2. two\n\n   gamma", "3) §w\n4) beta", "> alpha §w\n>\n> beta one", "> - §w\n> - two",
	"| alpha | §w |\n| --- | --- |\n| **beta** §w | gamma |\n| one | alpha |", "| §w | b | c |\n| :-- | :-: | --: |\n| one | §w | three |\n| four | five | `a \\| b` |\n| | §w | |",
	"![§w](https://example.com/p.png)", "[![§w](https://example.com/p.png)](https://example.com/a)", "---", "foo <div>§w</div> bar", "A & B &amp; \\*C\\* §w",
}

var typedBlocks = []string{
	":::callout{#§id kind=\"note\" title=\"T\"}\nalpha §w\n\n*beta*\n:::",
	":::callout{#§id kind=\"warning\" title=\"\"}\n- §w\n- two\n\n| a | b |\n| --- | --- |\n| §w | c |\n:::",
	":::ask{#§id urgency=\"med\" multiple=\"false\"}\n§w?\n\n- one: alpha\n- two: beta\n:::",
	":::ask{#§id urgency=\"high\" multiple=\"true\"}\n§w?\n\nMore §w.\n:::",
	":::requirement{#§id}\nIt does §w.\n:::",
	":::plan_task{#§id}\nBuild §w.\n\nThen §w.\n:::",
	":::check{#§id when=\"before_merge\"}\nRun §w.\n:::",
	":::decision{#§id}\nTake §w.\n\n- because §w\n:::",
	":::plan_role{#§id type=\"implementation\" model=\"\"}\nYou build §w.\n\n## Then\n:::",
	":::component{#§id}\nThe part §w.\n:::",
	":::conclusion{#§id}\nSo §w.\n:::",
	"::::decision{#§id}\nTake §w.\n\n:::reading{#§id}\nIt says §w.\n:::\n::::",
}

// Each breaks the rule for the content of its type, or for one of its attributes.
var brokenTypedBlocks = []string{
	":::ask{#§id urgency=\"med\" multiple=\"false\"}\n- §w\n:::", ":::ask{#§id urgency=\"med\" multiple=\"false\"}\n§w?\n\n- one\n\nAfter.\n:::",
	":::requirement{#§id}\n- §w\n:::", ":::plan_task{#§id}\n# §w\n:::", ":::check{#§id}\n> §w\n:::", ":::component{#§id}\n- §w\n:::", ":::conclusion{#§id}\n```\n§w\n```\n:::",
	":::callout{#§id kind=\"note\" title=\"T\"}\n:::", ":::reading{#§id}\n§w alone.\n:::", ":::decision{#§id}\n:::",
	":::callout{#§id kind=\"loud\" title=\"T\"}\n§w\n:::", ":::check{#§id when=\"never\"}\n§w\n:::", ":::ask{#§id urgency=\"soon\"}\n§w?\n:::", ":::unheard{#§id}\n§w\n:::",
}

// Each holds what only the server writes into a block.
var forgedTypedBlocks = []string{
	":::ask{#§id urgency=\"med\" multiple=\"false\" state=\"answered\" answered_by=\"alice\" answered_at=\"2026-10-02T10:00:00Z\"}\n§w?\n:::",
	":::ask{#§id urgency=\"med\" multiple=\"false\" answer=\"Yes\" selected=\"one\"}\n§w?\n\n- one\n- two\n:::",
}

func (g *Gen) block() string {
	switch g.IntN(12) {
	case 0, 1, 2:
		return g.filled(g.one(typedBlocks...))
	case 3:
		return g.long()
	}
	return g.filled(g.one(plainBlocks...))
}

// long is a block of more than 1,024 bytes.
func (g *Gen) long() string {
	prose := func() string {
		return g.filled(strings.TrimSpace(strings.Repeat("alpha §w **beta** gamma `§w` and [a link](https://example.com/a), ", 12+g.IntN(8))))
	}
	rows := func() string {
		return g.filled("| alpha | beta | gamma |\n| :-- | --- | --: |\n" + strings.Repeat("| alpha §w | **§w** | one 🎉 |\n", 25+g.IntN(20)))
	}
	switch g.IntN(4) {
	case 0:
		return prose()
	case 1:
		return strings.TrimSpace(rows())
	case 2:
		return g.filled(":::callout{#§id kind=\"note\" title=\"T\"}\n") + prose() + g.filled("\n\n- §w\n\n") + prose() + "\n:::"
	}
	return g.filled("::::decision{#§id}\n") + prose() + "\n\n" + rows() + "\n" + prose() + "\n::::"
}

func (g *Gen) blocks(count int) string {
	blocks := make([]string, count)
	for index := range blocks {
		blocks[index] = g.block()
	}
	return strings.Join(blocks, "\n\n") + "\n"
}

func (g *Gen) source() string {
	switch g.IntN(10) {
	case 0:
		return g.parted()
	case 1:
		return g.footnoted()
	case 2, 3:
		if len(g.texts) > 0 {
			return g.one(g.texts...)
		}
	}
	return g.blocks(3 + g.IntN(7))
}

// parted is a document with rules between its parts.
func (g *Gen) parted() string {
	parts := []string{g.one("", "---\n\n") + g.filled("# §w")}
	for range 2 + g.IntN(3) {
		parts = append(parts, g.filled("## §w\n\n")+g.block())
	}
	return strings.Join(parts, "\n\n---\n\n") + "\n"
}

// footnoted is a document whose notes stand far from the words that refer to them.
func (g *Gen) footnoted() string {
	return g.filled("§w first[^1] and **second[^two]**.\n\n") + g.blocks(2+g.IntN(4)) + g.filled("\n§w third[^1].\n\n[^1]: note §w\n\n[^two]: note §w\n\n    more §w\n")
}

const mostBlocks = 14

// Document is a document that the schema allows, as it can stand before an edit: also with comments,
// suggestions, answered questions, blocks that Markdown cannot say and blocks without an id of their own.
func (g *Gen) Document() (*pmdoc.Node, error) {
	var refused error
	for range 20 {
		tree, err := pmdoc.ParseWithBlockIDs(g.source(), g.id)
		if err != nil {
			refused = err
			continue
		}
		if len(tree.Children) > mostBlocks {
			from := g.IntN(len(tree.Children) - mostBlocks)
			tree.Children = tree.Children[from : from+mostBlocks]
		}
		lived := tree.Clone()
		g.live(lived)
		if _, refused = pmdoc.ValidateDocument(lived, "a generated document"); refused == nil {
			return lived, nil
		}
		if _, refused = pmdoc.ValidateDocument(tree, "a generated document"); refused == nil {
			return tree, nil
		}
	}
	return nil, fmt.Errorf("no generated text makes a document: %w", refused)
}

func (g *Gen) live(tree *pmdoc.Node) {
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		switch {
		case node.Type == "paragraph" && g.oneIn(40):
			node.SetID("repeated")
		case node.ID() != "" && !pmdoc.IsTypedBlock(node.Type) && g.oneIn(40):
			node.Attrs.BlockID = pmdoc.Attr[string]{}
		case node.Type == "ask" && g.oneIn(3):
			node.Attrs.Block["state"], node.Attrs.Block["answered_by"], node.Attrs.Block["answered_at"] = "answered", "alice", "2026-10-02T10:00:00.123456Z"
			node.Attrs.Block["answer"] = g.one("Yes.", "one")
		case node.Type == "list_item" && g.oneIn(25):
			if item, held := node.Attrs.Core.(pmdoc.ListItemAttrs); held {
				item.Spread = pmdoc.Some(!item.Spread.Value())
				node.Attrs.Core = item
			}
		}
		if node.Type != "code_block" {
			node.Children = g.marked(node.Children)
		}
		if node.Type == "paragraph" && g.oneIn(30) {
			node.Children = withoutTextBeforeHTML(node.Children)
		}
		return true
	})
	for index := 0; index <= len(tree.Children); index++ {
		if g.oneIn(15) {
			empty := &pmdoc.Node{Type: "paragraph"}
			empty.SetID(g.id())
			tree.Children = slices.Insert(tree.Children, index, empty)
			index++
		}
	}
}

// withoutTextBeforeHTML leaves the HTML of a paragraph at the start of its line, where Markdown reads
// no paragraph.
func withoutTextBeforeHTML(children []*pmdoc.Node) []*pmdoc.Node {
	if at := slices.IndexFunc(children, func(child *pmdoc.Node) bool { return child.Type == "html" }); at > 0 {
		return children[at:]
	}
	return children
}

// marked lays a comment or a suggestion over a part of some of the texts.
func (g *Gen) marked(children []*pmdoc.Node) []*pmdoc.Node {
	var out []*pmdoc.Node
	for _, child := range children {
		if child.Type != "text" || !g.oneIn(8) {
			out = append(out, child)
			continue
		}
		mark := pmdoc.Mark{Type: "proofComment", Attrs: pmdoc.MarkAttrs{Core: pmdoc.RecordMarkAttrs{ID: pmdoc.Some(g.one("m1", "m2", "m3")), By: pmdoc.Some("user:alice")}}}
		if g.oneIn(3) {
			mark = pmdoc.Mark{Type: "proofSuggestion", Attrs: pmdoc.MarkAttrs{Core: pmdoc.SuggestionMarkAttrs{
				ID: pmdoc.Some(g.one("s1", "s2")), By: pmdoc.Some("user:alice"), Kind: pmdoc.Some(g.one("replace", "insert", "delete")), Content: pmdoc.Some("other"),
			}}}
		}
		characters := []rune(child.Text)
		from := g.IntN(len(characters))
		to := from + 1 + g.IntN(len(characters)-from)
		if g.oneIn(3) {
			from, to = 0, len(characters)
		}
		for index, text := range []string{string(characters[:from]), string(characters[from:to]), string(characters[to:])} {
			if text == "" {
				continue
			}
			part := child.Clone()
			if part.Text = text; index == 1 {
				part.Marks = append(part.Marks, mark)
			}
			out = append(out, part)
		}
	}
	return out
}

var minted = regexp.MustCompile(`^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$`)

// idOf is the id of a block that holds, or one that no block has. It leaves out an id that an edit
// gave a block, since the next answer to the same edit gives it another.
func (g *Gen) idOf(tree *pmdoc.Node, holds func(*pmdoc.Node) bool) string {
	var ids []string
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		if id := node.ID(); id != "" && !minted.MatchString(id) && holds(node) {
			ids = append(ids, id)
		}
		return true
	})
	if len(ids) == 0 || g.oneIn(40) {
		return "absent"
	}
	return g.one(ids...)
}

func ofType(types ...string) func(*pmdoc.Node) bool {
	return func(node *pmdoc.Node) bool { return len(types) == 0 || slices.Contains(types, node.Type) }
}

func isTyped(node *pmdoc.Node) bool { return pmdoc.IsTypedBlock(node.Type) }

// quoteOf is a quote of tree, and what it names.
func (g *Gen) quoteOf(tree *pmdoc.Node) (quote, shape string) {
	var holders []*pmdoc.Node
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		if strings.TrimSpace(pmdoc.TextContent(node)) != "" && slices.ContainsFunc(node.Children, func(child *pmdoc.Node) bool { return child.Type == "text" }) {
			holders = append(holders, node)
		}
		return true
	})
	if len(holders) == 0 || g.oneIn(30) {
		return g.words(), "absent"
	}
	at := g.IntN(len(holders))
	holder := holders[at]
	whole := pmdoc.TextContent(holder)
	switch g.IntN(12) {
	case 0, 1:
		if crossing := g.crossing(holder); crossing != "" {
			return crossing, "crossing"
		}
	case 2, 3:
		if spelled := g.spelled(holder); spelled != "" {
			return spelled, "marked"
		}
	case 4:
		if at+1 < len(holders) {
			return g.part(whole) + g.one(" ", "\n\n", " | ", " |\n| ") + firstWord(pmdoc.TextContent(holders[at+1])), "spanning"
		}
	case 5:
		return g.one("- ", "1. ", "- [ ] ", "- [x] ") + whole, "item"
	case 6:
		return g.one("# ", "## ", "### ") + whole, "heading"
	case 7, 8:
		return whole, "whole"
	}
	return g.part(whole), "words"
}

func firstWord(text string) string {
	word, _, _ := strings.Cut(strings.TrimSpace(text), " ")
	return word
}

// part is a part of text, more often from one word to another than from one character to another.
func (g *Gen) part(text string) string {
	if words := strings.Fields(text); len(words) > 0 && !g.oneIn(3) {
		from := g.IntN(len(words))
		return strings.Join(words[from:min(len(words), from+1+g.IntN(3))], " ")
	}
	characters := []rune(text)
	from := g.IntN(len(characters))
	return string(characters[from:min(len(characters), from+1+g.IntN(12))])
}

// crossing is a quote that begins in one text of holder and ends in the next, whose marks are others.
func (g *Gen) crossing(holder *pmdoc.Node) string {
	var edges []int
	for index := 1; index < len(holder.Children); index++ {
		if holder.Children[index-1].Type == "text" && holder.Children[index].Type == "text" {
			edges = append(edges, index)
		}
	}
	if len(edges) == 0 {
		return ""
	}
	edge := edges[g.IntN(len(edges))]
	before, after := []rune(holder.Children[edge-1].Text), []rune(holder.Children[edge].Text)
	return string(before[g.IntN(len(before)):]) + string(after[:1+g.IntN(len(after))])
}

// spelled is a quote that writes the markup of one text of holder.
func (g *Gen) spelled(holder *pmdoc.Node) string {
	var texts []*pmdoc.Node
	for _, child := range holder.Children {
		if child.Type == "text" && len(child.Marks) > 0 {
			texts = append(texts, child)
		}
	}
	if len(texts) == 0 {
		return ""
	}
	text := texts[g.IntN(len(texts))]
	quote := text.Text
	for _, mark := range text.Marks {
		switch mark.Type {
		case "strong":
			quote = "**" + quote + "**"
		case "emphasis":
			quote = "*" + quote + "*"
		case "strike_through":
			quote = "~~" + quote + "~~"
		case "inlineCode":
			quote = "`" + quote + "`"
		case "link":
			quote = "[" + quote + "](" + g.one("https://example.com/a", "https://example.com/a", "https://example.com/other") + ")"
		}
	}
	return quote
}

// Change is one operation on doc. Its shape is the operation and what it is given, such as
// insert:quote or replace:crossing.
func (g *Gen) Change(doc *pmdoc.Node) (change model.EditOp, shape string) {
	op := model.EditOp{Op: g.one("replace", "replace", "replace", "insert", "insert", "delete", "delete", "move", "move", "retype", "delete_row", "delete_column")}
	if op.Op == "delete_row" || op.Op == "delete_column" {
		if !slices.ContainsFunc(doc.Children, func(block *pmdoc.Node) bool { return holds(block, ofType("table")) }) && !g.oneIn(20) {
			return g.Change(doc)
		}
	}
	switch op.Op {
	case "replace":
		op.Find, shape = g.quoteOf(doc)
		op.With = g.replacement(doc)
	case "insert":
		op.Markdown = g.inserted(doc)
		shape = g.anchored(doc, &op)
	case "delete":
		if op.Find, shape = g.quoteOf(doc); g.oneIn(2) {
			of := [...]func(*pmdoc.Node) bool{ofType(), ofType("paragraph"), ofType("list_item"), ofType("footnote_definition"), ofType("hr", "table", "heading"), isTyped}
			op.Find, op.Block, shape = "", g.idOf(doc, of[g.IntN(len(of))]), "block"
			if len(doc.Children) > 0 && doc.Children[0].ID() != "" && !minted.MatchString(doc.Children[0].ID()) && g.oneIn(8) {
				op.Block = doc.Children[0].ID()
			}
		}
	case "move":
		of := [...]func(*pmdoc.Node) bool{ofType(), ofType("paragraph"), ofType("list_item"), isTyped}
		op.Block = g.idOf(doc, of[g.IntN(len(of))])
		shape = g.anchored(doc, &op)
	case "retype":
		of := [...]func(*pmdoc.Node) bool{ofType("paragraph"), ofType("paragraph"), isTyped, ofType()}
		at := g.IntN(len(of))
		op.Block, shape = g.idOf(doc, of[at]), [...]string{"paragraph", "paragraph", "typed", "any"}[at]
		op.Type, op.Attributes = g.retyped()
	default:
		op.Block = g.idOf(doc, ofType("table"))
		if g.oneIn(15) {
			op.Block = g.idOf(doc, ofType())
		}
		at := g.IntN(5)
		op.Index, shape = json.RawMessage(strconv.Itoa(at)), "inner"
		switch {
		case at == 0:
			shape = "first"
		case g.oneIn(12):
			op.Index, shape = g.index(), "malformed"
		}
	}
	if (op.Find != "" || op.After+op.Before != "") && g.oneIn(4) {
		op.Occurrence = new(g.IntN(3))
	}
	return op, op.Op + ":" + shape
}

func holds(block *pmdoc.Node, wanted func(*pmdoc.Node) bool) (found bool) {
	pmdoc.Walk(block, func(node *pmdoc.Node) bool {
		found = found || wanted(node)
		return !found
	})
	return found
}

func (g *Gen) index() json.RawMessage {
	return [...]json.RawMessage{nil, json.RawMessage("-1"), json.RawMessage("1.5"), json.RawMessage(`"1"`), json.RawMessage("99")}[g.IntN(5)]
}

func (g *Gen) retyped() (string, model.EditAttributes) {
	typ := g.one("callout", "callout", "ask", "requirement", "plan_task", "check", "decision", "plan_role", "component", "conclusion", "reading", "unheard")
	attributes := map[string][]string{
		"callout": {`{"kind":"note"}`, `{"kind":"warning","title":"T"}`, `{"kind":"loud"}`, `{"title":1}`, `{"tint":"red"}`, `{"id":"other"}`},
		"ask":     {`{"urgency":"low"}`, `{"urgency":"high","multiple":true}`, `{"urgency":"soon"}`, `{"state":"answered"}`},
		"check":   {`{"when":"before_merge"}`, `{"when":"never"}`, `{"run":"go test"}`},
	}[typ]
	var given model.EditAttributes
	if encoded := g.one(append(attributes, `{}`)...); encoded != `{}` {
		if err := json.Unmarshal([]byte(encoded), &given); err != nil {
			panic(err)
		}
	}
	return typ, given
}

// anchored gives an insert or a move its place.
func (g *Gen) anchored(doc *pmdoc.Node, op *model.EditOp) (shape string) {
	if op.Op == "insert" && g.oneIn(5) {
		op.Into = "block:" + g.idOf(doc, isTyped)
		return "into"
	}
	var anchor string
	switch g.IntN(7) {
	case 0:
		anchor, shape = "start", "start"
	case 1:
		anchor, shape = "end", "end"
	case 2, 3, 4:
		of := [...]func(*pmdoc.Node) bool{ofType(), ofType("list_item"), ofType("paragraph"), ofType("table_row", "hr")}
		anchor, shape = "block:"+g.idOf(doc, of[g.IntN(len(of))]), "block"
	case 5:
		title := g.words()
		pmdoc.Walk(doc, func(node *pmdoc.Node) bool {
			if node.Type == "heading" && g.oneIn(2) {
				title = pmdoc.TextContent(node)
			}
			return true
		})
		anchor, shape = "heading:"+title, "heading"
	default:
		quote, _ := g.quoteOf(doc)
		anchor, shape = quote, "quote"
	}
	if g.oneIn(2) {
		op.Before = anchor
	} else {
		op.After = anchor
	}
	return shape
}

func (g *Gen) replacement(doc *pmdoc.Node) string {
	switch g.IntN(16) {
	case 0:
		return ""
	case 1:
		return " " + g.words() + " "
	case 2:
		return g.words() + "\\\n" + g.words()
	case 3:
		return g.words() + "\n\n" + g.block()
	case 4:
		return g.inserted(doc)
	case 5:
		return g.one("- ", "1. ", "- [x] ", "[x] ", "## ", "> ") + g.words()
	case 6:
		return g.words() + g.one("[^1]", "[^two]", "[^new]")
	}
	return g.words()
}

func (g *Gen) inserted(doc *pmdoc.Node) string {
	switch g.IntN(16) {
	case 0:
		return g.filled(g.one(brokenTypedBlocks...))
	case 1:
		return g.filled(g.one(forgedTypedBlocks...))
	case 2:
		return strings.Replace(g.one(typedBlocks...), "§id", g.idOf(doc, ofType()), 1)
	case 3:
		return g.filled(g.one("| x | §w |", "| x | §w |\n| y | z |", "| a | §w |\n| :-: | --- |\n| b | c |", "| a | b | §w |"))
	case 4:
		return g.filled(g.one("[^1]: §w", "[^new]: §w\n\nsee §w[^new]", "[^two]: again §w"))
	case 5:
		return g.filled(g.one("§w\n\n[unused]: https://example.com/u", "[used]: https://example.com/u\n\nsee [used] §w", "[^new]: §w\n\n[used]: https://example.com/u\n\nsee [used][^new]"))
	case 6:
		return g.one("---", "---\n\n---")
	case 7:
		return g.one("- ", "1. ", "- [ ] ") + g.words()
	case 8:
		return g.one("<div>", "", "  ", "# ", "```\nopen", "-")
	case 9:
		return g.blocks(2)
	}
	return g.block()
}

// Guard is what an edit of doc says about the document that its caller read: nothing, a token of it, or
// one that is no longer right.
func (g *Gen) Guard(doc *pmdoc.Node) model.EditPrecondition {
	document, blocks := tokens(doc)
	guard := model.EditPrecondition{DeleteCount: new(int64)}
	if g.oneIn(4) {
		guard.Removal = model.RemovalNeedsToken
	}
	switch g.IntN(20) {
	case 0, 1, 2:
		guard.Document = document
	case 3, 4:
		guard.Blocks = blocks
	case 5, 6, 7:
		for _, block := range blocks {
			if g.oneIn(2) {
				guard.Blocks = append(guard.Blocks, block)
			}
		}
	case 8:
		guard.Blocks = append(slices.Clone(blocks), model.EditBlockPrecondition{ID: "gone", Token: document})
	case 9:
		guard.Document = "sha256:" + strings.Repeat("0", 2*sha256.Size)
	case 10:
		if len(blocks) > 0 {
			guard.Blocks = slices.Clone(blocks)
			guard.Blocks[g.IntN(len(blocks))].Token = document
		}
	case 11:
		guard.Document, guard.Blocks = document, blocks
	}
	return guard
}

// tokens is the token of doc and one for each of its ids.
func tokens(doc *pmdoc.Node) (document string, blocks []model.EditBlockPrecondition) {
	valid, err := pmdoc.ValidateDocument(doc, "a guarded document")
	if err != nil {
		return "", nil
	}
	var spans []pmdoc.TokenSpan
	encoded, err := valid.TokenJSON(&spans)
	if err != nil {
		return "", nil
	}
	token := func(encoded []byte) string {
		sum := sha256.Sum256(encoded)
		return "sha256:" + hex.EncodeToString(sum[:])
	}
	named := map[string]struct{}{}
	for _, span := range spans {
		if _, again := named[span.ID]; again {
			continue
		}
		named[span.ID] = struct{}{}
		blocks = append(blocks, model.EditBlockPrecondition{ID: span.ID, Token: token(encoded[span.Start:span.End])})
	}
	return token(encoded), blocks
}
