package pmdoc

import (
	"slices"
	"strings"
)

const maxMultiblockUnits = 240

func MultiblockRange(doc *Node, r Range) (Range, bool) {
	var blocks []Range
	units := 0
	walk(doc, func(node *Node, _ []int, pos, end int) bool {
		if !isTextblock(node.Type) {
			return true
		}
		from, to := pos+1, end-2
		if r.To <= from || r.From >= to {
			return true
		}
		blocks = append(blocks, Range{From: from, To: end - 1})
		units += max(to-from, 0)
		return len(blocks) <= 2
	})
	if len(blocks) != 2 || units > maxMultiblockUnits {
		return Range{}, false
	}
	return Range{From: blocks[0].From, To: blocks[1].To}, true
}

type QuoteParagraphSelection struct {
	Blockquotes []string              `json:"blockquotes"`
	Paragraphs  []QuoteParagraphRange `json:"paragraphs"`
}

type QuoteParagraphRange struct {
	BlockID string              `json:"block_id"`
	From    *int                `json:"from"`
	To      *int                `json:"to"`
	Runs    []quoteParagraphRun `json:"runs"`
}

type quoteParagraphRun struct {
	Text  string `json:"text"`
	Marks string `json:"marks"`
	Href  string `json:"href"`
	Title string `json:"title"`
}

func (d ValidDocument) VerifyQuoteParagraphs(selection QuoteParagraphSelection) error {
	if d.doc == nil {
		return wantsDocument("VerifyQuoteParagraphs")
	}
	if selection.Blockquotes == nil || len(selection.Paragraphs) < 2 {
		return ErrTargetNotFound
	}
	ids := make(map[string]int, len(selection.Blockquotes)+len(selection.Paragraphs))
	parent := d.doc
	for _, id := range selection.Blockquotes {
		index := quoteChildIndex(parent, id)
		if index < 0 || parent.Children[index].Type != "blockquote" {
			return ErrTargetNotFound
		}
		parent = parent.Children[index]
		ids[id] = 0
	}
	start := quoteChildIndex(parent, selection.Paragraphs[0].BlockID)
	if start < 0 || len(selection.Paragraphs) > len(parent.Children)-start {
		return ErrTargetNotFound
	}
	last := len(selection.Paragraphs) - 1
	for index, expected := range selection.Paragraphs {
		block := parent.Children[start+index]
		if block.Type != "paragraph" || block.ID() != expected.BlockID ||
			expected.From == nil || expected.To == nil || expected.Runs == nil {
			return ErrTargetNotFound
		}
		from, to := *expected.From, *expected.To
		size := nodeSize(block) - 2
		if from < 0 || to < from || to > size ||
			(index != 0 && from != 0) || (index != last && to != size) ||
			(from == to && (index == 0 || index == last)) {
			return ErrTargetNotFound
		}
		runs, err := quoteParagraphRuns(block, from, to)
		if err != nil || !slices.Equal(runs, expected.Runs) {
			return ErrTargetNotFound
		}
		ids[expected.BlockID] = 0
	}
	if len(ids) != len(selection.Blockquotes)+len(selection.Paragraphs) {
		return ErrTargetNotFound
	}
	walkBlockIDs(d.doc, func(id string) bool {
		if count, selected := ids[id]; selected {
			ids[id] = count + 1
		}
		return true
	})
	for _, count := range ids {
		if count != 1 {
			return ErrTargetNotFound
		}
	}
	return nil
}

func quoteChildIndex(parent *Node, id string) int {
	if id == "" {
		return -1
	}
	return slices.IndexFunc(parent.Children, func(child *Node) bool { return child.ID() == id })
}

func quoteParagraphRuns(block *Node, from, to int) ([]quoteParagraphRun, error) {
	children, err := inlineRange(block, 0, from+1, to+1)
	if err != nil {
		return nil, err
	}
	var runs []quoteParagraphRun
	var current quoteParagraphRun
	var text strings.Builder
	flush := func() {
		if text.Len() > 0 {
			current.Text = text.String()
			runs = append(runs, current)
			text.Reset()
		}
	}
	for _, child := range children {
		if child.Type != "text" {
			return nil, ErrTargetNotFound
		}
		var names []string
		for _, mark := range child.Marks {
			if renderedMarkTypes[mark.Type] {
				names = append(names, mark.Type)
				continue
			}
			switch mark.Type {
			case "dispatchAsk", "proofApproved", "proofAuthored", "proofComment", "proofFlagged", "proofSuggestion":
			default:
				return nil, ErrTargetNotFound
			}
		}
		slices.Sort(names)
		link := linkOf(child.Marks)
		run := quoteParagraphRun{
			Marks: strings.Join(names, " "),
			Href:  link.href,
			Title: link.title,
		}
		if current != run {
			flush()
			current = run
		}
		text.WriteString(nulAsReplacement(child.Text))
	}
	flush()
	return runs, nil
}
