package doctext

import (
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

type splicedPart struct {
	Change
	heading, filled bool
	run             int
}

func (s *splice) partsStand(block *splicedBlock) bool {
	stored := s.stored(block.old)
	if !pmdoc.KeepsItsFrame(block.node, stored) {
		return false
	}
	if block.node.Type == "table" && columnsOf(stored) != len(block.node.Children[0].Children) {
		return false
	}
	for _, offset := range s.storedOffsets(block) {
		for _, part := range block.parts {
			inside := part.Inside
			if inside.From < offset.From && offset.From < inside.To && inside.To < offset.To || offset.From < inside.From && inside.From < offset.To && offset.To < inside.To {
				return false
			}
		}
	}
	return true
}

func (s *splice) storedOffsets(block *splicedBlock) []pmdoc.BlockOffset {
	old := s.old[block.old]
	offsets := slices.Clone(pmdoc.OffsetsIn(s.before.Offsets, old.From, old.To))
	for index := range offsets {
		offsets[index] = moved(offsets[index], -old.From)
	}
	return offsets
}

func (s *splice) askForParts() {
	for index := range s.blocks {
		block := &s.blocks[index]
		for at := range block.parts {
			part := &block.parts[at]
			if part.Written != nil {
				s.grow(part.Grew, 1)
				continue
			}
			s.askForPart(block, part)
		}
	}
}

func (s *splice) askForPart(block *splicedBlock, part *splicedPart) {
	if block.node.Type == "table" {
		s.askForRows(block, part)
		return
	}
	s.taken = appendText(s.taken, Piece{
		Markdown: s.stored(block.old)[part.Inside.From:part.Inside.To], Source: Stored, Place: Inside, Parent: block.node.Type, Footnotes: s.before.Layout.FootnoteLabels(),
	})
	if len(part.Units) == 0 {
		return
	}
	run := Run{Place: Inside, Parent: block.node.Type}
	var own []string
	for _, unit := range part.Units {
		child := block.node.Children[unit]
		run.Blocks, own = append(run.Blocks, child), append(own, pmdoc.ShapeOf(child).Labels...)
	}
	run.Footnotes = labelsBeside(s.labels, own)
	part.run = s.ask(run)
}

func (s *splice) askForRows(block *splicedBlock, part *splicedPart) {
	stored := s.stored(block.old)
	heading := stored[:headingEnd(stored)]
	gone := strings.Trim(stored[part.Inside.From:part.Inside.To], "\n")
	rows := *block.node
	rows.SetID("")
	rows.Children = []*pmdoc.Node{block.node.Children[0]}
	if part.heading = len(part.Units) == 0 || part.Units[0] != 0; part.heading {
		gone = strings.TrimRight(heading+"\n"+gone, "\n")
	}
	for _, unit := range part.Units {
		if unit > 0 {
			rows.Children = append(rows.Children, block.node.Children[unit])
		}
	}
	filler, text := fillerRow(block.node.Children[0])
	if part.filled = len(rows.Children) == 1 || headingEnd(gone) == len(gone); part.filled {
		rows.Children, gone = append(rows.Children, filler), gone+"\n"+text
	}
	footnotes := s.before.Layout.FootnoteLabels()
	s.taken = append(s.taken, Piece{Markdown: gone, Source: Stored, Place: Inside, Footnotes: footnotes})
	if len(part.Units) == 0 {
		s.put = append(s.put, Piece{Markdown: heading + "\n" + text, Source: Stored, Place: Inside, Footnotes: footnotes})
		return
	}
	part.run = s.ask(Run{Blocks: []*pmdoc.Node{&rows}, Place: Inside, Footnotes: s.labels})
}

func fillerRow(heading *pmdoc.Node) (*pmdoc.Node, string) {
	row := &pmdoc.Node{Type: "table_row"}
	for _, over := range heading.Children {
		cell := &pmdoc.Node{Type: "table_cell", Attrs: over.Attrs, Children: []*pmdoc.Node{
			{Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: "x"}}},
		}}
		cell.SetID("")
		row.Children = append(row.Children, cell)
	}
	return row, "|" + strings.Repeat(" x |", len(heading.Children))
}

func columnsOf(table string) int {
	_, below, _ := strings.Cut(table[:headingEnd(table)], "\n")
	return 1 + strings.Count(strings.Trim(below, " \t|"), "|")
}

func headingEnd(table string) int {
	first := strings.IndexByte(table, '\n') + 1
	if second := strings.IndexByte(table[first:], '\n'); second >= 0 {
		return first + second
	}
	return len(table)
}

type placedPart struct {
	from, to, grew int
	offsets        []pmdoc.BlockOffset
	byEditor       bool
}

func (s *splice) withParts(block *splicedBlock, writings []Writing) (pmdoc.Stretch, error) {
	stored := s.stored(block.old)
	table := block.node.Type == "table"
	made := make([]byte, 0, len(stored)+256)
	placed := make([]placedPart, 0, len(block.parts))
	refusal := ErrWriteWhole
	at := 0
	for _, part := range block.parts {
		from, to := max(part.Inside.From, at), max(part.Inside.To, at)
		made = append(made, stored[at:from]...)
		var writing Writing
		switch {
		case part.Written != nil:
			writing, refusal = *part.Written, ErrRequest
		case len(part.Units) == 0:
			right := lineEndsAfter(stored[to:])
			if rest := stored[to+right:]; rest != "" && (table || strings.Contains(rest, "\n")) {
				to += right
			} else {
				left := min(lineEndsBefore(string(made)), from-at)
				made, from = made[:len(made)-left], from-left
			}
		default:
			writing = writings[part.run]
			if part.filled {
				writing.Markdown = writing.Markdown[:strings.LastIndexByte(strings.TrimSuffix(writing.Markdown, "\n"), '\n')]
			}
			if part.heading {
				writing = withoutHeading(writing)
			}
			before, after := lineEndsMissing(string(made), stored[to:], table)
			writing.Markdown = before + strings.TrimSuffix(writing.Markdown, "\n") + after
			writing.Offsets = movedAll(writing.Offsets, len(before))
		}
		placed = append(placed, placedPart{
			from: from, to: to, grew: len(writing.Markdown) - (to - from), offsets: movedAll(writing.Offsets, len(made)),
			byEditor: s.byEditor && (writing.Same || writing.Markdown == ""),
		})
		made, at = append(made, writing.Markdown...), to
	}
	offsets, ok := offsetsWithParts(s.storedOffsets(block), block.node, placed)
	if !ok {
		return pmdoc.Stretch{}, fmt.Errorf("%w: the parts of block %d do not say where its blocks stand", refusal, block.old)
	}
	return pmdoc.Stretch{
		Blocks: []*pmdoc.Node{block.node}, Markdown: string(append(made, stored[at:]...)), Starts: []int{0}, Offsets: offsets,
		ByEditor: byEditorWithParts(s.old[block.old].ByEditor, placed),
	}, nil
}

func writtenBytes(byEditor bool, size int) []pmdoc.Bytes {
	if !byEditor {
		return nil
	}
	return []pmdoc.Bytes{{From: 0, To: size}}
}

func byEditorWithParts(stored []pmdoc.Bytes, parts []placedPart) []pmdoc.Bytes {
	var wrote []pmdoc.Bytes
	for _, old := range stored {
		now, stands := old, true
		for _, part := range parts {
			switch {
			case part.to <= old.From:
				now.From, now.To = now.From+part.grew, now.To+part.grew
			case part.from >= old.To:
			case part.byEditor && old.Hold(pmdoc.Bytes{From: part.from, To: part.to}):
				now.To += part.grew
			default:
				stands = false
			}
		}
		if stands {
			wrote = append(wrote, now)
		}
	}
	grew := 0
	for _, part := range parts {
		now := pmdoc.Bytes{From: part.from + grew, To: part.to + grew + part.grew}
		grew += part.grew
		if part.byEditor && now.From < now.To && !slices.ContainsFunc(wrote, func(other pmdoc.Bytes) bool { return other.Hold(now) }) {
			wrote = append(wrote, now)
		}
	}
	return wrote
}

func lineEndsBefore(text string) int { return len(text) - len(strings.TrimRight(text, "\n")) }

func lineEndsAfter(text string) int { return len(text) - len(strings.TrimLeft(text, "\n")) }

func lineEndsMissing(left, right string, table bool) (before, after string) {
	hadLeft, hadRight := lineEndsBefore(left), lineEndsAfter(right)
	needLeft, needRight := 2, 2
	switch rest := right[hadRight:]; {
	case table && rest == "":
		needRight = 0
	case table || !strings.Contains(rest, "\n"):
		needRight = 1
	}
	switch {
	case left == "":
		needLeft = 0
	case table || !strings.Contains(left[:len(left)-hadLeft], "\n"):
		needLeft = 1
	}
	return strings.Repeat("\n", max(0, needLeft-hadLeft)), strings.Repeat("\n", max(0, needRight-hadRight))
}

func withoutHeading(rows Writing) Writing {
	cut := min(headingEnd(rows.Markdown)+1, len(rows.Markdown))
	rows.Markdown = rows.Markdown[cut:]
	kept := slices.DeleteFunc(slices.Clone(rows.Offsets), func(offset pmdoc.BlockOffset) bool { return offset.From < cut })
	rows.Offsets = movedAll(kept, -cut)
	return rows
}

func movedAll(offsets []pmdoc.BlockOffset, by int) []pmdoc.BlockOffset {
	all := make([]pmdoc.BlockOffset, len(offsets))
	for index, offset := range offsets {
		all[index] = moved(offset, by)
	}
	return all
}

type order struct{ first, last int }

func (o order) holds(inner order) bool { return o.first <= inner.first && inner.last <= o.last }

func orderOf(block *pmdoc.Node) (map[string]order, bool) {
	orders, count, once := map[string]order{}, 0, true
	var visit func(node *pmdoc.Node)
	visit = func(node *pmdoc.Node) {
		first := count
		count++
		for _, child := range node.Children {
			if child.Type != "text" {
				visit(child)
			}
		}
		if id := node.ID(); id != "" {
			_, twice := orders[id]
			once = once && !twice
			orders[id] = order{first, count - 1}
		}
	}
	visit(block)
	return orders, once
}

func offsetsWithParts(stored []pmdoc.BlockOffset, block *pmdoc.Node, parts []placedPart) ([]pmdoc.BlockOffset, bool) {
	orders, once := orderOf(block)
	if !once {
		return nil, false
	}
	var after []pmdoc.BlockOffset
	anew := map[string]bool{}
	for _, part := range parts {
		for _, offset := range part.offsets {
			if _, stands := orders[offset.ID]; !stands || anew[offset.ID] {
				return nil, false
			}
			anew[offset.ID] = true
			after = append(after, offset)
		}
	}
	for _, offset := range stored {
		if anew[offset.ID] {
			continue
		}
		own, stays := orders[offset.ID]
		if !stays {
			if !slices.ContainsFunc(parts, func(part placedPart) bool { return part.from <= offset.From && offset.To <= part.to }) {
				return nil, false
			}
			continue
		}
		from, to := offset.From, offset.To
		for _, part := range parts {
			switch part.against(offset, own, orders) {
			case standsBefore:
				from, to = from+part.grew, to+part.grew
			case standsInside:
				to += part.grew
			case cutsAcross:
				return nil, false
			}
		}
		offset.From, offset.To = from, to
		after = append(after, offset)
	}
	slices.SortFunc(after, func(one, other pmdoc.BlockOffset) int { return orders[one.ID].first - orders[other.ID].first })
	return after, true
}

type standing uint8

const (
	standsBefore standing = iota + 1
	standsInside
	standsAfter
	cutsAcross
)

func (p placedPart) against(offset pmdoc.BlockOffset, own order, orders map[string]order) standing {
	if p.from == p.to && (p.from == offset.From || p.from == offset.To) {
		return p.besideOrInside(offset, own, orders)
	}
	switch {
	case p.to <= offset.From:
		return standsBefore
	case p.from >= offset.To:
		return standsAfter
	case offset.From <= p.from && p.to <= offset.To:
		return standsInside
	}
	return cutsAcross
}

func (p placedPart) besideOrInside(offset pmdoc.BlockOffset, own order, orders map[string]order) standing {
	if !slices.ContainsFunc(p.offsets, func(inner pmdoc.BlockOffset) bool { return !own.holds(orders[inner.ID]) }) {
		return standsInside
	}
	if p.from == offset.To && (offset.From < offset.To || orders[p.offsets[0].ID].first > own.first) {
		return standsAfter
	}
	return standsBefore
}
