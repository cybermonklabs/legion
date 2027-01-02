package docupload

import (
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/textparts"
)

type list struct {
	textparts.List
	kind string
}

func isList(block *pmdoc.Node) bool {
	return block.Type == "bullet_list" || block.Type == "ordered_list"
}

func itemsInside(s *stretch) []*stretch {
	l := s.in
	block, place := l.blocks[s.from], l.places[s.from]
	if !isList(block) {
		return nil
	}
	stored, next := l.text[place.Start:place.End], strings.Trim(s.text, "\n")
	found, parts, ok := textparts.ItemsAlone(stored, next)
	if !ok || !strings.Contains("-.", found.Sign) || len(found.Starts) != len(block.Children) {
		return nil
	}
	within := l.base + place.Start
	if s.outer == nil {
		within = 0
	}
	items := &level{
		blocks: block.Children, places: make([]textparts.Block, len(found.Starts)), text: stored + found.Gap,
		first: l.first + place.Start, base: within, parent: l.parent, gap: found.Gap, list: &list{found, block.Type},
	}
	for index, start := range found.Starts {
		end := len(stored)
		if index+1 < len(found.Starts) {
			end = found.Starts[index+1] - len(found.Gap)
		}
		items.places[index] = textparts.Block{Range: textparts.Range{Start: start, End: end}, Kind: "list_item"}
	}
	return items.stretches(parts, next+found.Gap, s.inside(), s)
}

// itemsOf answers the items of a reading whose first one stands for the item first of the stored list.
func (l *list) itemsOf(reading doctext.Reading, first int) (items []*pmdoc.Node, starts []int, ok bool) {
	if reading.Written == nil || len(reading.Blocks) != 1 || reading.Blocks[0].Type != l.kind {
		return nil, nil, false
	}
	written, ok := textparts.Items(strings.TrimRight(reading.Written.Markdown, "\n"))
	if l.kind == "ordered_list" {
		first += l.First
	} else {
		first = 0
	}
	if !ok || written.Sign != l.Sign || written.First != first || written.Gap != l.Gap && written.Gap != "" || len(written.Starts) != len(reading.Blocks[0].Children) {
		return nil, nil, false
	}
	return reading.Blocks[0].Children, written.Starts, true
}

// offsetsOf answers the places of what the items of a list hold, by their paths from the list.
func (l *list) offsetsOf(written doctext.Writing) []pmdoc.BlockOffset {
	var out []pmdoc.BlockOffset
	for _, offset := range written.Offsets {
		path, unnamed := strings.CutPrefix(offset.ID, "/")
		if unnamed {
			if _, path, unnamed = strings.Cut(path, "."); !unnamed {
				continue
			}
			offset.ID = "/" + path
		}
		out = append(out, offset)
	}
	return out
}
