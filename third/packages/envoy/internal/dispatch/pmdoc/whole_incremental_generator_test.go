package pmdoc

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
)

func parityMint(prefix string) func() string {
	minted := 0
	return func() string {
		minted++
		return fmt.Sprintf("%s-%d", prefix, minted)
	}
}

func generateParityCase(t *testing.T, schemas [2]BlockSchema, seed uint64, index int) (parityCase, error) {
	t.Helper()
	rng := rand.New(rand.NewPCG(seed, uint64(index)))
	SetBlockIDGenerator(parityMint("g"))
	c := parityCase{name: fmt.Sprintf("generated case %d of seed %d", index, seed), creatable: rng.IntN(2) == 0}
	if err := Install(schemas[boolInt(c.creatable)]); err != nil {
		return c, err
	}
	tree, err := parityDocument(rng)
	if err != nil {
		return c, err
	}
	c.attrs, c.blocks = tree.Attrs, tree.Children
	facts, err := parityFactsOf(tree)
	if err != nil {
		return c, err
	}
	creatable := c.creatable
	for count := 1 + rng.IntN(6); len(c.ops) < count || c.ops[len(c.ops)-1].kind == "install"; {
		op, ok := facts.operation(rng)
		if !ok {
			continue
		}
		if op.kind == "install" {
			op.creatable = !creatable
			creatable = op.creatable
		}
		c.ops = append(c.ops, op)
	}
	return c, nil
}

func parityDocument(rng *rand.Rand) (*Node, error) {
	var pieces []string
	placed := map[string]*Node{}
	place := func(node *Node) {
		key := fmt.Sprintf("Placeholder %d.", len(placed))
		placed[key] = node
		pieces = append(pieces, key)
	}
	if rng.IntN(5) == 0 {
		pieces = append(pieces, "---\ntitle: Generated\n---")
	}
	blocks := 3 + rng.IntN(9)
	task := rng.IntN(blocks)
	verbatim := -1
	if rng.IntN(3) == 0 {
		verbatim = rng.IntN(blocks)
	}
	tasked := false
	for k := 0; len(pieces) < blocks || !tasked; k++ {
		switch {
		case !tasked && (k == task || len(pieces) >= blocks-1):
			tasked = true
			pieces = append(pieces, fmt.Sprintf(":::plan_task{#task}\nWork %d.\n:::", k))
			continue
		case k == verbatim:
			place(&Node{Type: "paragraph", Children: []*Node{
				{Type: "text", Text: "A paragraph whose html writes the fixture."},
				{Type: "html", Attrs: Attrs{Core: HTMLAttrs{Value: Some("\n\n~~~")}}},
			}})
			continue
		}
		switch rng.IntN(20) {
		case 0:
			pieces = append(pieces, fmt.Sprintf("Ship it %d.&#32;", k))
		case 1:
			pieces = append(pieces, fmt.Sprintf("Plain %d with **strong %d** and _emphasis %d_ and [a link %d](https://example.com/%d) and `code %d`.", k, k, k, k, k, k))
		case 2:
			pieces = append(pieces, fmt.Sprintf("Fence `~~~` in code %d.", k))
		case 3:
			pieces = append(pieces, fmt.Sprintf("## Heading %d", k))
		case 4:
			pieces = append(pieces, fmt.Sprintf(":::ask{#ask%d urgency=\"low\" multiple=\"false\" state=\"open\"}\nWhich day %d?\n\n- Friday %d\n- Monday %d\n:::", k, k, k, k))
		case 5:
			pieces = append(pieces, fmt.Sprintf(":::callout{#callout%d kind=\"note\" title=\"Note %d\"}\nCallout body %d.\n:::", k, k, k))
		case 6:
			pieces = append(pieces, fmt.Sprintf("- one %d\n- two %d\n- three %d", k, k, k))
		case 7:
			pieces = append(pieces, fmt.Sprintf("* loose %d\n\n* spread %d\n\n* apart %d", k, k, k))
		case 8:
			pieces = append(pieces, fmt.Sprintf("1. first %d\n2. second %d", k, k))
		case 9:
			pieces = append(pieces, fmt.Sprintf("- [ ] open %d\n- [x] done %d", k, k))
		case 10:
			pieces = append(pieces, fmt.Sprintf("+ item %d\n\n  more %d\n\n+ other %d", k, k, k))
		case 11:
			pieces = append(pieces, fmt.Sprintf("| head %d | col |\n| --- | --- |\n| x%d | y%d |\n| z%d | w%d |", k, k, k, k, k))
		case 12:
			place(paritySpannedTable(2, 1, 2, fmt.Sprintf("spans %d", k)))
		case 13:
			pieces = append(pieces, fmt.Sprintf("Text[^a] here %d.", k), fmt.Sprintf("[^a]: Note %d.", k))
		case 14:
			pieces = append(pieces, fmt.Sprintf("[^a]: Repeated %d.", k))
		case 15:
			place(paragraph(fmt.Sprintf("\ufeffMarked %d.", k)))
		case 16:
			pieces = append(pieces, fmt.Sprintf("- lone %d\n\n  second paragraph %d", k, k))
		case 17:
			place(&Node{Type: "paragraph", Children: []*Node{{Type: "hardbreak"}}})
		case 18:
			place(&Node{Type: "paragraph", Children: []*Node{{
				Type: "text", Text: fmt.Sprintf("%smarked %d.", parityTwice, k),
				Marks: []Mark{{Type: []string{"strike_through", "strong", "emphasis", "inlineCode"}[rng.IntN(4)]}},
			}}})
		default:
			end := ""
			if rng.IntN(2) == 0 {
				end = "&#32;"
			}
			pieces = append(pieces, fmt.Sprintf("Words %d as they stand.%s", k, end))
		}
	}
	tree, err := ParseRendering(strings.Join(pieces, "\n\n") + "\n")
	if err != nil {
		return nil, err
	}
	for index, block := range tree.Children {
		if block.Type == "paragraph" && len(block.Children) == 1 {
			if node, ok := placed[block.Children[0].Text]; ok {
				tree.Children[index] = node
			}
		}
		if block.Type == "plan_task" {
			if block.Attrs.Block == nil {
				block.Attrs.Block = BlockValues{}
			}
			block.Attrs.Block["size"] = float64(30)
		}
	}
	ensureBlockIDs(tree, parityMint("b"))
	return tree, nil
}

func paritySpannedTable(colspan, rowspan, rows int, text string) *Node {
	cell := func(kind, value string, columns, rows int) *Node {
		return &Node{Type: kind, Attrs: Attrs{Core: TableCellAttrs{
			Alignment: Null[string](), Colspan: Some(float64(columns)), Colwidth: Null[[]float64](), Rowspan: Some(float64(rows)),
		}}, Children: []*Node{paragraph(value)}}
	}
	children := []*Node{
		{Type: "table_header_row", Children: []*Node{cell("table_header", "h", 1, 1)}},
		{Type: "table_row", Children: []*Node{cell("table_cell", text, colspan, rowspan)}},
	}
	for range rows - 1 {
		children = append(children, &Node{Type: "table_row", Children: []*Node{cell("table_cell", "c", 1, 1)}})
	}
	return &Node{Type: "table", Children: children}
}

type parityFacts struct {
	texts, lines, headings          []string
	tops, items, typed, tables, all []string
	lists                           [][]parityListItem
	markers, retypable, removable   []string
}

type parityListItem struct{ id, text string }

func parityFactsOf(tree *Node) (parityFacts, error) {
	var facts parityFacts
	for _, block := range tree.Children {
		if id := block.ID(); id != "" {
			facts.tops = append(facts.tops, id)
			if block.Type != "plan_task" {
				facts.retypable = append(facts.retypable, id)
			}
			if block.Type == "table" {
				facts.tables = append(facts.tables, id)
			}
			if IsTypedBlock(block.Type) {
				facts.typed = append(facts.typed, id)
			}
		}
		if block.Type != "bullet_list" && block.Type != "ordered_list" {
			continue
		}
		var items []parityListItem
		for _, item := range block.Children {
			if item.ID() == "" || len(item.Children) == 0 {
				continue
			}
			var text strings.Builder
			for _, child := range item.Children[0].Children {
				text.WriteString(child.Text)
			}
			if text.Len() > 0 {
				items = append(items, parityListItem{id: item.ID(), text: text.String()})
			}
		}
		if len(items) > 0 {
			facts.lists = append(facts.lists, items)
		}
	}
	Walk(tree, func(node *Node) bool {
		if node.Type == "list_item" && node.ID() != "" {
			facts.items = append(facts.items, node.ID())
		}
		if !isTextblock(node.Type) {
			return true
		}
		var text strings.Builder
		for _, child := range node.Children {
			text.WriteString(child.Text)
		}
		if text.Len() > 0 {
			facts.texts = append(facts.texts, text.String())
			if node.Type == "heading" {
				facts.headings = append(facts.headings, text.String())
			}
		}
		return true
	})
	markdown, err := Render(tree)
	if err != nil {
		return facts, err
	}
	for line := range strings.SplitSeq(markdown, "\n") {
		if line = strings.TrimSpace(line); line != "" && !strings.HasPrefix(line, ":::") && !strings.HasPrefix(line, "| -") {
			facts.lines = append(facts.lines, line)
			if ParseListItemQuote(line).Text != "" {
				facts.markers = append(facts.markers, line)
			}
		}
	}
	if len(facts.texts) == 0 || len(facts.retypable) == 0 {
		return facts, fmt.Errorf("the document holds no text or no block id beside its task:\n%s", markdown)
	}
	facts.all = slices.Concat(facts.tops, facts.items)
	facts.removable = slices.Concat(facts.retypable, facts.items)
	return facts, nil
}

func parityPick(rng *rand.Rand, values []string) string { return values[rng.IntN(len(values))] }

func parityWords(rng *rand.Rand, text string) string {
	words := strings.Fields(text)
	if len(words) < 2 {
		return text
	}
	from := rng.IntN(len(words))
	return strings.Join(words[from:from+1+rng.IntN(len(words)-from)], " ")
}

func (f parityFacts) quote(rng *rand.Rand) string {
	text := parityPick(rng, f.texts)
	switch rng.IntN(6) {
	case 0:
		return text
	case 1:
		return parityWords(rng, text)
	case 2:
		return strings.TrimRight(text, " ") + "\n"
	case 3:
		if words := strings.Fields(text); len(words) > 0 {
			return parityPick(rng, words)
		}
		return text
	case 4:
		if len(f.markers) > 0 {
			line := parityPick(rng, f.markers)
			return parityPick(rng, []string{line, "- " + ParseListItemQuote(line).Text, "1. " + ParseListItemQuote(line).Text})
		}
		fallthrough
	default:
		return parityWords(rng, parityPick(rng, f.lines))
	}
}

func parityOccurrence(rng *rand.Rand) *int {
	if rng.IntN(2) == 0 {
		return nil
	}
	occurrence := rng.IntN(3)
	return &occurrence
}

func (f parityFacts) anchor(rng *rand.Rand) (string, bool) {
	if len(f.headings) > 0 && rng.IntN(4) == 0 {
		return parityPick(rng, f.headings), true
	}
	return f.quote(rng), false
}

func (f parityFacts) listItemMove(rng *rand.Rand) (block, quote string, ok bool) {
	if len(f.lists) < 2 || rng.IntN(2) == 0 {
		return "", "", false
	}
	from := rng.IntN(len(f.lists))
	to := (from + 1 + rng.IntN(len(f.lists)-1)) % len(f.lists)
	moved := f.lists[from][rng.IntN(len(f.lists[from]))]
	quote = f.lists[to][rng.IntN(len(f.lists[to]))].text
	if rng.IntN(2) == 0 {
		quote = strings.TrimRight(quote, " ") + "\n"
	}
	return moved.id, quote, true
}

func (f parityFacts) operation(rng *rand.Rand) (parityOp, bool) {
	kinds := []string{"replace", "replace", "insert", "insert", "insert_into", "delete_block", "delete_text", "move", "move", "retype", "delete_row", "delete_column", "install"}
	op := parityOp{kind: kinds[rng.IntN(len(kinds))], after: rng.IntN(2) == 0}
	switch op.kind {
	case "replace":
		op.quote = f.quote(rng)
		op.with = parityPick(rng, []string{"Shipped", "**bold** words", "`code`", "[a link](https://example.com/x)", "_emphasis_", "two words"})
	case "insert":
		op.quote, op.heading = f.anchor(rng)
		op.with = parityPick(rng, []string{"## New heading", "New paragraph.", "- new item", "| a | b |\n| --- | --- |\n| 1 | 2 |", "[^a]: Added.", "> Quoted.", ":::callout{kind=\"note\" title=\"T\"}\nInserted callout.\n:::", "Ship it.&#32;"})
	case "insert_into":
		if len(f.typed) == 0 {
			return op, false
		}
		op.block = parityPick(rng, f.typed)
		op.with = parityPick(rng, []string{"Inserted into.", "- Option"})
	case "delete_block":
		op.block = parityPick(rng, f.removable)
	case "delete_text":
		op.quote = f.quote(rng)
	case "move":
		if block, quote, ok := f.listItemMove(rng); ok {
			op.block, op.quote = block, quote
			break
		}
		op.block = parityPick(rng, f.all)
		op.quote, op.heading = f.anchor(rng)
	case "retype":
		op.block = parityPick(rng, f.retypable)
		op.retype, op.attrs = "callout", map[string]any{"kind": "warning", "title": "Retyped"}
	case "delete_row", "delete_column":
		if len(f.tables) == 0 {
			return op, false
		}
		op.block, op.index = parityPick(rng, f.tables), rng.IntN(3)
	case "install":
		op.mid = rng.IntN(2) == 0
	}
	if op.quote != "" {
		op.occurrence = parityOccurrence(rng)
	}
	return op, true
}
