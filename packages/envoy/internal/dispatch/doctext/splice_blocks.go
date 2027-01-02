package doctext

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

type splice struct {
	before     *pmdoc.RenderedDocument
	old        []pmdoc.LaidOutBlock
	blocks     []splicedBlock
	labels     []string
	runs       []Run
	taken, put []Piece
	grew       Counts
	unsure     bool
	byEditor   bool
}

type splicedBlock struct {
	pmdoc.BlockShape
	second  bool
	old     int
	node    *pmdoc.Node
	given   *pmdoc.Stretch
	parts   []splicedPart
	written bool
	run     int
}

func (s *splice) layOut(changes []Change) {
	at := 0
	keep := func(to int) {
		for ; at < to; at++ {
			s.blocks = append(s.blocks, splicedBlock{BlockShape: s.old[at].BlockShape, second: s.old[at].Second, old: at})
		}
	}
	for _, change := range changes {
		s.unsure = s.unsure || change.Written != nil && !change.Written.Same
		if change.From < at {
			last := &s.blocks[len(s.blocks)-1]
			last.parts = append(last.parts, splicedPart{Change: change})
			continue
		}
		keep(change.From)
		at = change.To
		if change.Inside != nil {
			block := change.Blocks[0]
			s.blocks = append(s.blocks, splicedBlock{
				BlockShape: pmdoc.ShapeOf(block), second: s.old[change.From].Second, old: change.From, node: block,
				parts: []splicedPart{{Change: change}},
			})
			continue
		}
		var given []pmdoc.Stretch
		if change.Written != nil {
			given, _ = eachWritten(change.Blocks, *change.Written)
			s.grow(change.Grew, 1)
		} else {
			s.takeStored(change.From, change.To)
		}
		for index, block := range change.Blocks {
			next := splicedBlock{BlockShape: pmdoc.ShapeOf(block), old: -1, node: block, written: given == nil}
			if given != nil {
				next.given, next.second = &given[index], pmdoc.HasSecondMarker(next.List, given[index].Markdown)
			}
			s.blocks = append(s.blocks, next)
		}
	}
	keep(len(s.old))
	for _, block := range s.blocks {
		s.labels = append(s.labels, block.Labels...)
	}
}

func (s *splice) grow(by Counts, times int) {
	s.grew.Elements += times * by.Elements
	s.grew.Nodes += times * by.Nodes
	s.grew.Cells += times * by.Cells
}

func (s *splice) stored(old int) string { return s.before.Markdown[s.old[old].From:s.old[old].To] }

func (s *splice) takeStored(from, to int) {
	if from == to {
		return
	}
	piece := Piece{Markdown: s.before.Markdown[s.old[from].From:s.old[to-1].To], Source: Stored, Place: Inside}
	if from == 0 {
		piece.Place = Opening
	}
	var own []string
	for _, block := range s.old[from:to] {
		own = append(own, block.Labels...)
	}
	piece.Footnotes = labelsBeside(s.before.Layout.FootnoteLabels(), own)
	s.taken = appendText(s.taken, piece)
}

func appendText(pieces []Piece, piece Piece) []Piece {
	if strings.Trim(piece.Markdown, "\n") == "" {
		return pieces
	}
	return append(pieces, piece)
}

func (s *splice) writeStored(block *splicedBlock) {
	s.takeStored(block.old, block.old+1)
	block.written, block.parts = true, nil
}

func (s *splice) followFootnotes() {
	was := s.before.Layout.FootnoteLabels()
	changed := slices.Concat(labelsBeside(was, s.labels), labelsBeside(s.labels, was))
	if len(changed) == 0 {
		return
	}
	keys := pmdoc.KeyFootnoteLabels(changed)
	for index := range s.blocks {
		block := &s.blocks[index]
		if block.old >= 0 && strings.Contains(s.stored(block.old), "[^") && len(keys.Written(s.stored(block.old))) > 0 {
			s.writeStored(block)
		}
	}
}

func labelsBeside(labels, own []string) []string {
	if len(own) == 0 {
		return labels
	}
	held := make(map[string]bool, len(own))
	for _, label := range own {
		held[pmdoc.FootnoteLabelKey(label)] = true
	}
	return slices.DeleteFunc(slices.Clone(labels), func(label string) bool { return held[pmdoc.FootnoteLabelKey(label)] })
}

func (s *splice) followFrames() {
	for index := range s.blocks {
		if block := &s.blocks[index]; block.parts != nil && !s.partsStand(block) {
			s.writeStored(block)
		}
	}
}

func (s *splice) followLists() {
	for first := 0; first < len(s.blocks); first++ {
		if s.blocks[first].List == "" {
			continue
		}
		row, last := []int{first}, first
		for next := first + 1; next < len(s.blocks); next++ {
			if s.blocks[next].Unwritten {
				continue
			}
			if s.blocks[next].List != s.blocks[first].List {
				break
			}
			row, last = append(row, next), next
		}
		if !s.rowStood(row) {
			for at, index := range row {
				s.mark(&s.blocks[index], at%2 == 1)
			}
		}
		first = last
	}
}

func (s *splice) rowStood(row []int) bool {
	before := -1
	for _, index := range row {
		block := s.blocks[index]
		if block.old < 0 || block.written || s.listBefore(block.old) != before {
			return false
		}
		before = block.old
	}
	return true
}

func (s *splice) listBefore(old int) int {
	for index := old - 1; index >= 0; index-- {
		if s.old[index].Unwritten {
			continue
		}
		if s.old[index].List == s.old[old].List {
			return index
		}
		break
	}
	return -1
}

func (s *splice) mark(block *splicedBlock, second bool) {
	if !block.written && block.second != second {
		if block.given == nil {
			s.writeStored(block)
		} else {
			s.taken = appendText(s.taken, Piece{
				Markdown: block.given.Markdown, Source: Stored, Place: Inside, Footnotes: labelsBeside(s.labels, block.Labels),
			})
			block.written, block.given = true, nil
		}
	}
	block.second = second
}

func (s *splice) followStart() {
	if first := &s.blocks[0]; first.old > 0 && !first.written && strings.HasPrefix(s.stored(first.old), text.ByteOrderMark) {
		s.writeStored(first)
	}
}

func (s *splice) readKept(read func(int) (*pmdoc.Node, error)) error {
	var missing NeedBlocks
	for index := range s.blocks {
		block := &s.blocks[index]
		if !block.written || block.node != nil {
			continue
		}
		node, err := read(index)
		switch {
		case errors.Is(err, ErrNeedBlocks):
			missing.Now = append(missing.Now, index)
		case err != nil:
			return err
		case node == nil:
			return fmt.Errorf("%w: the reader of the new document has no block %d", ErrRequest, index)
		}
		block.node = node
	}
	if len(missing.Now) > 0 {
		return &missing
	}
	return nil
}

func (s *splice) ask(run Run) int {
	s.runs = append(s.runs, run)
	return len(s.runs) - 1
}

func (s *splice) write(ctx context.Context, codec Codec) (*pmdoc.RenderedDocument, error) {
	s.askForBlocks()
	s.askForParts()
	var writings []Writing
	if len(s.runs) > 0 {
		var err error
		if writings, err = codec.Write(ctx, s.runs); err != nil {
			return nil, err
		}
	}
	for _, writing := range writings {
		if writing.Refused != nil && !readsOtherwise(writing.Refused) {
			return nil, writing.Refused
		}
		s.unsure = s.unsure || !writing.Same
		s.grow(writing.Counts, 1)
	}
	stretches, err := s.stretches(writings)
	if err != nil {
		return nil, err
	}
	after, err := s.before.Assembled(stretches)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrWriteWhole, err)
	}
	if err := s.measure(ctx, codec, after); err != nil {
		return nil, err
	}
	return after, nil
}

func (s *splice) askForBlocks() {
	for first := 0; first < len(s.blocks); first++ {
		if !s.blocks[first].written {
			continue
		}
		run := Run{Place: Inside, Before: s.listsBefore(first)}
		if first == 0 {
			run.Place = Opening
		}
		var own []string
		last := first
		for ; last < len(s.blocks) && s.blocks[last].written; last++ {
			run.Blocks, own = append(run.Blocks, s.blocks[last].node), append(own, s.blocks[last].Labels...)
		}
		run.Footnotes = labelsBeside(s.labels, own)
		s.blocks[first].run = s.ask(run)
		first = last
	}
}

func (s *splice) listsBefore(first int) []*pmdoc.Node {
	next := first
	for next < len(s.blocks)-1 && s.blocks[next].Unwritten {
		next++
	}
	last := first - 1
	for last > 0 && s.blocks[last].Unwritten {
		last--
	}
	if last < 0 || s.blocks[next].List == "" || s.blocks[last].List != s.blocks[next].List {
		return nil
	}
	return pmdoc.ListsBefore(s.blocks[last].List, s.blocks[last].second)
}

func (s *splice) stretches(writings []Writing) ([]pmdoc.Stretch, error) {
	var stretches []pmdoc.Stretch
	for index := 0; index < len(s.blocks); {
		block := &s.blocks[index]
		switch {
		case block.written:
			writing, blocks := writings[block.run], s.runs[block.run].Blocks
			stretches = append(stretches, pmdoc.Stretch{Blocks: blocks, Markdown: writing.Markdown, Starts: writing.Starts, Offsets: writing.Offsets, ByEditor: writtenBytes(s.byEditor && writing.Same, len(writing.Markdown))})
			index += len(blocks)
			continue
		case block.given != nil:
			given := *block.given
			if !s.byEditor {
				given.ByEditor = nil
			}
			stretches = append(stretches, given)
		case block.parts != nil:
			stretch, err := s.withParts(block, writings)
			if err != nil {
				return nil, err
			}
			stretches = append(stretches, stretch)
		default:
			if last := len(stretches) - 1; last >= 0 && stretches[last].Blocks == nil && stretches[last].To == block.old {
				stretches[last].To++
			} else {
				stretches = append(stretches, pmdoc.Stretch{From: block.old, To: block.old + 1})
			}
		}
		index++
	}
	return stretches, nil
}

func (s *splice) measure(ctx context.Context, codec Codec, after *pmdoc.RenderedDocument) error {
	reading := s.before.Layout.Reading()
	if s.unsure || !reading.Known() {
		return nil
	}
	if pieces := slices.Concat(s.taken, s.put); len(pieces) > 0 {
		readings, err := codec.Read(ctx, pieces)
		if err != nil {
			return err
		}
		for index, read := range readings {
			if read.Refused != nil {
				return nil
			}
			times := 1
			if index < len(s.taken) {
				times = -1
			}
			s.grow(read.Counts, times)
		}
	}
	after.Layout = after.Layout.WithReading(reading.Grown(after.Markdown, pmdoc.TextCounts(s.grew)))
	return nil
}
