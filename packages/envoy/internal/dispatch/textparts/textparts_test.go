package textparts_test

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/textparts"
)

func blocksOf(pieces ...string) []textparts.Block {
	if len(pieces) == 1 {
		pieces = strings.SplitAfter(pieces[0], "\n\n")
	}
	var blocks []textparts.Block
	start := 0
	for _, piece := range pieces {
		block := strings.TrimRight(piece, "\n")
		blocks = append(blocks, textparts.Block{Range: textparts.Range{Start: start, End: start + len(block)}, Kind: kindOf(block)})
		start += len(piece)
	}
	if start == 0 {
		return nil
	}
	return blocks
}

func kindOf(block string) string {
	switch {
	case block == "***" || block == "---":
		return "hr"
	case strings.HasPrefix(block, "---\n"):
		return "frontmatter"
	case strings.HasPrefix(block, "- ") || strings.HasPrefix(block, "* "):
		return "bullet_list"
	case strings.HasPrefix(block, "1. "):
		return "ordered_list"
	case strings.HasPrefix(block, "```") || strings.HasPrefix(block, "    "):
		return "code_block"
	case strings.HasPrefix(block, "[^"):
		return "footnote_definition"
	case strings.HasPrefix(block, ":::"):
		return "plan_task"
	case strings.HasPrefix(block, "| "):
		return "table"
	}
	return "paragraph"
}

func TestChangedAnswersTheBlocksThatDiffer(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, stored, text string
		parts              [][2]string
	}{
		{name: "equal texts", stored: "a\n\nb\n", text: "a\n\nb\n"},
		{name: "one block", stored: "a\n\nb\n\nc\n", text: "a\n\nx\n\nc\n", parts: [][2]string{{"b\n\n", "x\n\n"}}},
		{
			name: "two blocks far apart", stored: "a\n\nb\n\nc\n\nd\n\ne\n", text: "a\n\nx\n\nc\n\ny\n\ne\n",
			parts: [][2]string{{"b\n\n", "x\n\n"}, {"d\n\n", "y\n\n"}},
		},
		{name: "a block put between two", stored: "a\n\nb\n", text: "a\n\nbar\n\nb\n", parts: [][2]string{{"", "bar\n\n"}}},
		{name: "a block put at the end", stored: "a\n\nb\n", text: "a\n\nb\n\nc\n", parts: [][2]string{{"", "\nc\n"}}},
		{name: "a block that goes", stored: "a\n\nb\n\nc\n", text: "a\n\nc\n", parts: [][2]string{{"b\n\n", ""}}},
		{name: "a line that continues the last block", stored: "a\n\nb\n", text: "a\n\nb\nc\n", parts: [][2]string{{"b\n", "b\nc\n"}}},
		{name: "a letter before a block", stored: "a\n\nb\n\nc\n", text: "a\n\nxb\n\nc\n", parts: [][2]string{{"b\n\n", "xb\n\n"}}},
		{
			name: "a block that moves", stored: "a\n\nb\n\nc\n\nd\n\ne\n", text: "a\n\nc\n\nd\n\nb\n\ne\n",
			parts: [][2]string{{"b\n\n", ""}, {"", "b\n\n"}},
		},
		{
			name:   "changes in the copies of one text",
			stored: strings.Repeat("a\n\nb\n\nc\n\n", 4) + "end\n",
			text:   "a\n\nb\n\nc\n\na\n\nx\n\nc\n\na\n\nb\n\nc\n\na\n\ny\n\nc\n\nend\n",
			parts:  [][2]string{{"b\n\n", "x\n\n"}, {"b\n\n", "y\n\n"}},
		},
		{
			name: "a whole typed block put in", stored: "a\n\nb\n", text: "a\n\n:::plan_task{#n}\n- x\n:::\n\nb\n",
			parts: [][2]string{{"", ":::plan_task{#n}\n- x\n:::\n\n"}},
		},
		{
			name: "a whole fence put in", stored: "a\n\nb\n", text: "a\n\n```go\n\nx\n```\n\nb\n",
			parts: [][2]string{{"", "```go\n\nx\n```\n\n"}},
		},
		{
			name: "the text of a definition", stored: "a[^1]\n\n[^1]: n\n\nc\n", text: "a[^1]\n\n[^1]: m\n\nc\n",
			parts: [][2]string{{"[^1]: n\n\n", "[^1]: m\n\n"}},
		},
		{
			name: "a rule that stays second", stored: "a\n\n---\n\n- b\n\nc\n", text: "x\n\n---\n\n- b\n\nc\n",
			parts: [][2]string{{"a\n\n", "x\n\n"}},
		},
		{
			name: "three colons in the text of a row", stored: "| a |\n| - |\n| ::: x #b |\n\nb\n\nc\n",
			text:  "| a |\n| - |\n| ::: x #b |\n\n:::plan_task{#b}\n- y\n:::\n\nc\n",
			parts: [][2]string{{"b\n\n", ":::plan_task{#b}\n- y\n:::\n\n"}},
		},
		{
			name: "text between two lists of different kinds that goes", stored: "- a\n\nb\n\nc\n", text: "- a\n\nc\n",
			parts: [][2]string{{"b\n\n", ""}},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			requireParts(t, test.stored, blocksOf(test.stored), test.text, test.parts)
		})
	}
}

func TestChangedReachesPastTheBlocksThatDiffer(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, stored, text string
		blocks             []string
		parts              [][2]string
	}{
		{
			name: "no empty line before the next block", stored: "a\n\nb\n\nc\n\nd\n", text: "a\n\nx\nc\n\nd\n",
			parts: [][2]string{{"b\n\nc\n\n", "x\nc\n\n"}},
		},
		{
			name: "an indented line after a list", stored: "z\n\n- a\n\nb\n\nc\n", text: "z\n\n- a\n\n  b\n\nc\n",
			parts: [][2]string{{"- a\n\nb\n\n", "- a\n\n  b\n\n"}},
		},
		{
			name: "an item after a list", stored: "z\n\n- a\n\nb\n\nc\n", text: "z\n\n- a\n\n- b\n\nc\n",
			parts: [][2]string{{"- a\n\nb\n\n", "- a\n\n- b\n\n"}},
		},
		{
			name: "an item before a list", stored: "z\n\nb\n\n- a\n\nc\n", text: "z\n\n- b\n\n- a\n\nc\n",
			parts: [][2]string{{"b\n\n- a\n\n", "- b\n\n- a\n\n"}},
		},
		{
			name: "the text between two lists that goes", stored: "z\n\n- a\n\nb\n\n- c\n\nd\n", text: "z\n\n- a\n\n- c\n\nd\n",
			parts: [][2]string{{"- a\n\nb\n\n- c\n\n", "- a\n\n- c\n\n"}},
		},
		{
			name: "text put between lists of one kind", stored: "z\n\n- a\n\n* b\n\n- c\n\nd\n", text: "z\n\n- a\n\nx\n\n* b\n\n- c\n\nd\n",
			parts: [][2]string{{"* b\n\n- c\n\n", "x\n\n* b\n\n- c\n\n"}},
		},
		{
			name: "an empty paragraph between lists of one kind", stored: "z\n\nb\n\n- a\n\n\n\n* c\n\nd\n", text: "z\n\n- b\n\n- a\n\n\n\n* c\n\nd\n",
			parts: [][2]string{{"b\n\n- a\n\n\n\n* c\n\n", "- b\n\n- a\n\n\n\n* c\n\n"}},
		},
		{
			name: "an indented block after an item", stored: "z\n\nb\n\n  c\n\nd\n", text: "z\n\n- b\n\n  c\n\nd\n",
			parts: [][2]string{{"b\n\n  c\n\n", "- b\n\n  c\n\n"}},
		},
		{
			name: "an empty line put before a quote", stored: "a\n\nb\n> 2. c\n\nd\n\ne\n", text: "a\n\nb\n\n> 2. c\n\nd\n\ne\n",
			blocks: []string{"a\n\n", "b\n", "> 2. c\n\n", "d\n\n", "e\n"}, parts: [][2]string{{"> 2. c\n\n", "\n> 2. c\n\n"}},
		},
		{
			name: "indented code that goes before a list", stored: "z\n\n    b\n\n2. c\n\nd\n", text: "z\n\n2. c\n\nd\n",
			parts: [][2]string{{"    b\n\n2. c\n\n", "2. c\n\n"}},
		},
		{
			name: "a block put between indented code and a quote", stored: "z\n\n    b\n\n> -\n\nd\n", text: "z\n\n    b\n\nx\n\n> -\n\nd\n",
			parts: [][2]string{{"> -\n\n", "x\n\n> -\n\n"}},
		},
		{
			name: "text that becomes indented code before a quote", stored: "z\n\nb\n\n> -\n\nd\n", text: "z\n\n    b\n\n> -\n\nd\n",
			parts: [][2]string{{"z\n\nb\n\n> -\n\n", "z\n\n    b\n\n> -\n\n"}},
		},
		{
			name: "text between indented code and a quote that goes", stored: "z\n\n    b\n\nc\n\n> -\n\nd\n", text: "z\n\n    b\n\n> -\n\nd\n",
			parts: [][2]string{{"c\n\n> -\n\n", "> -\n\n"}},
		},
		{
			name: "a block put before the first", stored: "&#xFEFF;a\n\nb\n\nc\n", text: "x\n\n&#xFEFF;a\n\nb\n\nc\n",
			parts: [][2]string{{"&#xFEFF;a\n\n", "x\n\n&#xFEFF;a\n\n"}},
		},
		{
			name: "the first block that goes", stored: "a\n\nb\n\nc\n", text: "b\n\nc\n",
			parts: [][2]string{{"a\n\nb\n\n", "b\n\n"}},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			blocks := blocksOf(test.stored)
			if test.blocks != nil {
				blocks = blocksOf(test.blocks...)
			}
			requireParts(t, test.stored, blocks, test.text, test.parts)
		})
	}
}

func TestRowsAnswersTheRowsThatDiffer(t *testing.T) {
	t.Parallel()
	const head = "| a |\n| - |\n"
	const four = head + "| 1 |\n| 2 |\n| 3 |\n| 4 |\n"
	for _, test := range []struct {
		name, stored, next string
		parts              [][2]string
	}{
		{name: "equal tables", stored: four, next: four},
		{"a row", four + "\n", head + "| 1 |\n| 2 |\n| x |\n| 4 |\n\n", [][2]string{{"| 2 |\n| 3 |\n| 4 |\n", "| 2 |\n| x |\n| 4 |\n"}}},
		{"the first row", four, head + "| x |\n| 2 |\n| 3 |\n| 4 |\n", [][2]string{{"| 1 |\n| 2 |\n", "| x |\n| 2 |\n"}}},
		{"the last row", four, head + "| 1 |\n| 2 |\n| 3 |\n| x |\n", [][2]string{{"| 3 |\n| 4 |\n", "| 3 |\n| x |\n"}}},
		{"every row", head + "| 1 |\n| 2 |\n", head + "| x |\n| y |\n| z |\n", [][2]string{{"| 1 |\n| 2 |\n", "| x |\n| y |\n| z |\n"}}},
		{"a row put in", four, head + "| 1 |\n| 2 |\n| x |\n| 3 |\n| 4 |\n", [][2]string{{"| 2 |\n| 3 |\n", "| 2 |\n| x |\n| 3 |\n"}}},
		{"a row put at the end", four, four + "| x |\n", [][2]string{{"| 4 |\n", "| 4 |\n| x |\n"}}},
		{"a row that goes", four, head + "| 1 |\n| 2 |\n| 4 |\n", [][2]string{{"| 2 |\n| 3 |\n| 4 |\n", "| 2 |\n| 4 |\n"}}},
		{"all rows but one that go", four, head + "| 1 |\n", [][2]string{{"| 1 |\n| 2 |\n| 3 |\n| 4 |\n", "| 1 |\n"}}},
		{"a cell put before a row", four, head + "| 1 |\n| x | 2 |\n| 3 |\n| 4 |\n", [][2]string{{"| 1 |\n| 2 |\n| 3 |\n", "| 1 |\n| x | 2 |\n| 3 |\n"}}},
		{
			"rows with one row between them", four, head + "| x |\n| 2 |\n| y |\n| 4 |\n",
			[][2]string{{"| 1 |\n| 2 |\n| 3 |\n| 4 |\n", "| x |\n| 2 |\n| y |\n| 4 |\n"}},
		},
		{
			"rows far apart", four + "| 5 |\n| 6 |\n", head + "| x |\n| 2 |\n| 3 |\n| 4 |\n| 5 |\n| y |\n",
			[][2]string{{"| 1 |\n| 2 |\n", "| x |\n| 2 |\n"}, {"| 5 |\n| 6 |\n", "| 5 |\n| y |\n"}},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			parts, ok := textparts.Rows(test.stored, test.next)
			if !ok {
				t.Fatal("Rows asks for the whole table; want parts")
			}
			requireTexts(t, test.stored, test.next, parts, test.parts)
		})
	}
}

func TestRowsAloneAnswersTheRowsThatDifferAlone(t *testing.T) {
	t.Parallel()
	const head = "| a |\n| - |\n"
	const four = head + "| 1 |\n| 2 |\n| 3 |\n| 4 |\n"
	for _, test := range []struct {
		name, next string
		parts      [][2]string
	}{
		{"the same table", four, nil},
		{"one row", head + "| 1 |\n| x |\n| 3 |\n| 4 |\n", [][2]string{{"| 2 |\n", "| x |\n"}}},
		{"rows with one row between them", head + "| x |\n| 2 |\n| y |\n| 4 |\n", [][2]string{{"| 1 |\n", "| x |\n"}, {"| 3 |\n", "| y |\n"}}},
		{"a row put in", head + "| 1 |\n| x |\n| 2 |\n| 3 |\n| 4 |\n", [][2]string{{"", "| x |\n"}}},
		{"a row put at the end", four + "| x |\n", [][2]string{{"", "| x |\n"}}},
		{"a row less", head + "| 1 |\n| 3 |\n| 4 |\n", [][2]string{{"| 2 |\n", ""}}},
		{"every row", head + "| x |\n", [][2]string{{"| 1 |\n| 2 |\n| 3 |\n| 4 |\n", "| x |\n"}}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			parts, ok := textparts.RowsAlone(four, test.next)
			if !ok {
				t.Fatal("RowsAlone asks for the whole table; want parts")
			}
			requireTexts(t, four, test.next, parts, test.parts)
		})
	}
	for _, next := range []string{head, "| x |\n| - |\n| 1 |\n", head + "| 1 |\n\n| 2 |\n"} {
		if parts, ok := textparts.RowsAlone(four, next); ok {
			t.Errorf("RowsAlone = %v for %q, want the whole table", parts, next)
		}
	}
}

func TestRowsAsksForTheWholeTable(t *testing.T) {
	t.Parallel()
	const head = "| a |\n| - |\n"
	const two = head + "| 1 |\n| 2 |\n"
	for _, test := range []struct{ name, stored, next string }{
		{"another header", two, "| x |\n| - |\n| 1 |\n| 2 |\n"},
		{"another alignment", two, "| a |\n| :- |\n| 1 |\n| 2 |\n"},
		{"a line that is no row any more", two, head + "# x\n| 2 |\n"},
		{"an empty line between two rows", two, head + "| 1 |\n\n| 2 |\n"},
		{"a block after the table", two + "\n", two + "\nx\n\n"},
		{"a last row without a line end", two, head + "| 1 |\n| x |"},
		{"a stored row without a line end", head + "| 1 |\n| 2 |", head + "| x |\n| 2 |"},
		{"no row left", two, head},
		{"no row before", head, two},
		{"nothing left", two, ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			if parts, ok := textparts.Rows(test.stored, test.next); ok || parts != nil {
				t.Errorf("Rows = %v, %t; want the whole table", parts, ok)
			}
		})
	}
}

func TestInEveryBlockAnswersThePartsWhereNoBlockStays(t *testing.T) {
	t.Parallel()
	block := func(from, to int) []textparts.Block {
		return []textparts.Block{{Range: textparts.Range{Start: from, End: to}, Kind: "paragraph"}}
	}
	for _, test := range []struct {
		name, stored, text string
		blocks             []textparts.Block
		ok                 bool
	}{
		{"one block", "a b\n", "a c\n", block(0, 3), true},
		{"no stored block", "", "a\n", nil, false},
		{"an empty text", "a b\n", "\n", block(0, 3), false},
		{"a fence left open", "a b\n", "```\nc\n", block(0, 3), false},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			if _, whole := textparts.Changed(test.stored, test.blocks, test.text); whole != textparts.EveryBlock {
				t.Errorf("Changed answers %q", whole)
			}
			parts, ok := textparts.InEveryBlock(test.stored, test.blocks, test.text)
			if want := (textparts.Part{Stored: textparts.Range{End: len(test.stored)}, New: textparts.Range{End: len(test.text)}}); ok != test.ok || ok && (len(parts) != 1 || parts[0] != want) {
				t.Errorf("InEveryBlock = %v, %t", parts, ok)
			}
		})
	}
}

func TestChangedAsksForTheWholeText(t *testing.T) {
	t.Parallel()
	for _, test := range []struct{ name, stored, text, whole string }{
		{"no block", "", "a\n", "every block changed"},
		{"every block", "a\n\nb\n", "c\n\nd\n", "every block changed"},
		{"an empty text", "a\n\nb\n", "", "every block changed"},
		{"a carriage return", "a\n\nb\n\nc\n", "a\n\nx\r\n\r\nc\n", "line ends or a leading mark that the store does not write"},
		{"a leading mark", "a\n\nb\n\nc\n", "\ufeffa\n\nb\n\nc\n", "line ends or a leading mark that the store does not write"},
		{"a fence left open", "a\n\nb\n\nc\n", "a\n\n```\nx\n\nc\n", "a fence or a typed block stays open"},
		{"a typed block left open", "a\n\nb\n\nc\n", "a\n\n:::callout{}\nx\n\nc\n", "a fence or a typed block stays open"},
		{"a fence open in the item before", "a\n\n- b\n  ```\n  c\n\nd\n\ne\n", "a\n\n- b\n  ```\n  c\n\n\nd\n\ne\n", "a fence or a typed block stays open"},
		{"text after a last fence that stays open", "a\n\n```\nb\n", "a\n\n```\nb\n\nc\n", "a fence or a typed block stays open"},
		{"a closing line with fewer colons", "a\n\nb\n\nc\n", "a\n\n::::callout{}\nx\n:::\n\nc\n", "a fence or a typed block stays open"},
		{"a fence in an item that the next line ends", "a\n\nb\n\nc\n", "a\n\n- x\n  ```\n  y\n```\n\nc\n", "a fence or a typed block that its own indentation does not close"},
		{"a closing line deeper than its fence in an item", "a[^1]\n\nb\n\nc\n", "a[^1]\n\n- ```\n  x\n    ```\n  [^1]: n\n  ```\n\nc\n", "a fence or a typed block that its own indentation does not close"},
		{"a typed block in an item that the next line ends", "a\n\nb\n\nc\n", "a\n\n- :::callout{}\n  x\n\n::::callout{}\n  :::\n\nc\n", "a fence or a typed block that its own indentation does not close"},
		{"a definition that goes", "a[^1]\n\n[^1]: n\n\nc\n", "a[^1]\n\nc\n", "a footnote definition changed"},
		{"a definition put in", "a[^1]\n\nb\n\nc\n", "a[^1]\n\n[^1]: n\n\nc\n", "a footnote definition changed"},
		{"a definition that becomes code", "a[^1]\n\n[^1]: n\n\nc\n", "a[^1]\n\n```\n[^1]: n\n```\n\nc\n", "a footnote definition changed"},
		{"a definition inside a quote", "a[^1]\n\nb\n\nc\n", "a[^1]\n\n> [^1]: n\n\nc\n", "a footnote definition inside another block"},
		{"a definition inside an item", "a[^1]\n\nb\n\nc\n", "a[^1]\n\n- b\n\n    [^1]: n\n\nc\n", "a footnote definition inside another block"},
		{"a definition that opens a fence", "a[^1]\n\n[^1]: n\n\nc\n", "a[^1]\n\n[^1]: ```\n    b\n    ```\n\nc\n", "a footnote definition inside another block"},
		{"a link definition put in", "[a]\n\nb\n\nc\n", "[a]\n\n[a]: /x\n\nc\n", "a link definition"},
		{"a link definition whose label has two lines", "[a b]\n\nb\n\nc\n", "[a b]\n\n[a\nb]: /x\n\nc\n", "a link definition"},
		{"a link definition that stays", "[a]: /x\n\nb\n\nc\n", "[a]: /x\n\n[a]\n\nc\n", "a link definition"},
		{"a stored text that opens as front matter does", "---\n\nroad their gate warm\n", "---\n\n- road their gate warm\n", "a text that opens with a horizontal rule"},
		{"a rule that becomes the first block", "#### A heading\n\n---\n\n[^one]: A note.\n", "\n---\n\n[^one]: A note.\n", "a text that opens with a horizontal rule"},
		{"a block put before a leading rule", "***\n\n- a\n\nb\n", "x\n\n***\n\n- a\n\nb\n", "a text that opens with a horizontal rule"},
		{"a rule with spaces in it", "a\n\nb\n\nc\n", "* * *\n\nb\n\nc\n", "a text that opens with a horizontal rule"},
		{
			"an id that an unchanged block has", ":::plan_task{#n}\n- x\n:::\n\nb\n\nc\n\nd\n",
			":::plan_task{#n}\n- x\n:::\n\nb\n\n:::plan_task{id=\"n\"}\n- y\n:::\n\nd\n", "a block id stands twice",
		},
		{
			"an id that the stored text repeats in an unchanged block", "a\n\n:::plan_task{#n}\n- x\n:::\n\nb\n\n:::plan_task{#n}\n- y\n:::\n",
			"a\n\nb\n\n:::plan_task{#n}\n- y\n:::\n", "a block id stands twice",
		},
		{
			"an id that the stored text repeats in two parts", "a\n\n:::plan_task{#n}\n- x\n:::\n\nb\n\n:::plan_task{#n}\n- y\n:::\n",
			"a\n\nb\n\n:::plan_task{#n}\n- z\n:::\n", "a block id stands twice",
		},
		{
			"an id in two parts", "a\n\nb\n\nc\n\nd\n\ne\n",
			"a\n\n:::plan_task{#n}\n- x\n:::\n\nc\n\n:::plan_task{#n}\n- y\n:::\n\ne\n", "a block id stands twice",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			parts, whole := textparts.Changed(test.stored, blocksOf(test.stored), test.text)
			if whole != test.whole || parts != nil {
				t.Errorf("Changed = %v, %q; want the whole text because of %q", parts, whole, test.whole)
			}
		})
	}
}

func requireParts(t *testing.T, stored string, blocks []textparts.Block, text string, want [][2]string) {
	t.Helper()
	parts, whole := textparts.Changed(stored, blocks, text)
	if whole != "" {
		t.Fatalf("Changed asks for the whole text because of %q; want parts", whole)
	}
	requireTexts(t, stored, text, parts, want)
}

func requireTexts(t *testing.T, stored, text string, parts []textparts.Part, want [][2]string) {
	t.Helper()
	var got [][2]string
	for _, part := range parts {
		got = append(got, [2]string{stored[part.Stored.Start:part.Stored.End], text[part.New.Start:part.New.End]})
	}
	if len(got) != len(want) {
		t.Fatalf("parts = %q; want %q", got, want)
	}
	for index := range got {
		if got[index] != want[index] {
			t.Errorf("part %d = %q; want %q", index, got[index], want[index])
		}
	}
}
