package pmdoc

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"

	"github.com/yuin/goldmark/ast"
)

var errHoldUnreadable = errors.New("pmdoc: no rendering of the hold path reads back")

func holdSpelling(tree *Node, room int, budget *spellBudget) (DocumentSpelling, *documentSpeller, error) {
	budget.hold, budget.unread, budget.firstChoice = true, true, true
	budget.endFirstPass(0, false)
	s, err := spellWithinRoom(tree, room, budget)
	if err != nil {
		return DocumentSpelling{}, nil, err
	}
	var every []int
	for index, b := range s.blocks {
		if b != nil {
			every = append(every, index)
		}
	}
	stage, passes := 0, 0
	for {
		markdown := s.r.b.String()
		read, refusal, err := s.holdReading(markdown)
		if err != nil {
			return DocumentSpelling{}, nil, err
		}
		if planted := s.plantedRefusal(markdown, passes); planted != nil {
			refusal = planted
		}
		if refusal == nil {
			return s.held(markdown, read, passes), s, nil
		}
		moved := false
		for !moved && stage < 2 {
			stage++
			candidates := every
			if stage == 1 {
				if refused := s.refusedBlock(markdown, refusal); refused >= 0 {
					candidates = []int{refused}
				}
			}
			moved = s.toLastRungs(candidates)
		}
		if !moved {
			return DocumentSpelling{}, nil, errHoldUnreadable
		}
		passes++
		if err := s.writeDeciding(false); err != nil {
			return DocumentSpelling{}, nil, err
		}
		s.fits = room <= 0 || s.r.b.Len() <= room
	}
}

func baseHeld(tree *Node, settles bool, budget *spellBudget) (DocumentSpelling, error) {
	held := &HeldSpelling{Base: true}
	for index, block := range tree.Children {
		held.Blocks = append(held.Blocks, heldBlockID(block, index))
	}
	if settles {
		markdown, offsets, err := BaseBytesWithOffsets(tree)
		if err != nil {
			return DocumentSpelling{}, err
		}
		return DocumentSpelling{Tree: tree, Markdown: markdown, Offsets: offsets, Rendered: true, Fits: true, Held: held}, nil
	}
	if err := budget.searching(); err != nil {
		return DocumentSpelling{}, err
	}
	markdown, err := BaseOutcome(tree)
	if err != nil {
		return DocumentSpelling{}, &HeldRefusal{Held: held, err: err}
	}
	var offsets []BlockOffset
	if rendered, unsearched, renderErr := RenderUnsearched(tree); renderErr == nil && rendered == markdown {
		offsets = unsearched
	}
	return DocumentSpelling{Tree: tree, Markdown: markdown, Offsets: offsets, Rendered: true, Fits: true, Held: held}, nil
}

func heldBlockID(block *Node, index int) string {
	if id := block.ID(); id != "" {
		return id
	}
	return strconv.Itoa(index)
}

// PlantHoldRefusalForTest makes the hold path refuse each whole reading it makes of a document
// holding a top-level paragraph whose one text is text, after fewer than readings passes, or after
// any number where readings is negative, as the reader refuses a block no rendering lets it take.
// With namesLine the refusal names that paragraph's line, as a refusal of block HTML names its
// own, so the first pass takes the nearest block before it that holds a candidate and the second
// every candidate; without it the refusal names none, as the refusal of an id two blocks name
// does, so the first pass takes every candidate. A test so forces the hold path's passes, or, with
// every reading refused, its end in the release before's outcome (HeldSpelling.Base), on any write
// path, an upload's among them. restore puts the readings back. It is a test switch: no server path
// calls it.
func PlantHoldRefusalForTest(text string, readings int, namesLine bool) (restore func()) {
	previous := plantedHoldRefusal.Swap(&holdRefusalPlant{text: text, readings: readings, namesLine: namesLine})
	return func() { plantedHoldRefusal.Store(previous) }
}

type holdRefusalPlant struct {
	text      string
	readings  int
	namesLine bool
}

var plantedHoldRefusal atomic.Pointer[holdRefusalPlant]

var errPlantedRefusal = fmt.Errorf("%w: the test's planted block, which no rendering lets the reader take", ErrSchema)

func (s *documentSpeller) plantedRefusal(markdown string, passes int) error {
	plant := plantedHoldRefusal.Load()
	if plant == nil || (plant.readings >= 0 && passes >= plant.readings) {
		return nil
	}
	for index, block := range s.doc.Children {
		if block.Type != "paragraph" || len(block.Children) != 1 || block.Children[0].Type != "text" || block.Children[0].Text != plant.text {
			continue
		}
		if at := s.rendered[index]; plant.namesLine && at >= 0 {
			return fmt.Errorf("%w at line %d", errPlantedRefusal, strings.Count(markdown[:s.r.tops[at].from], "\n")+1)
		}
		return errPlantedRefusal
	}
	return nil
}

type holdRead struct {
	rendering, tree *Node
	starts          []int
}

func (s *documentSpeller) holdReading(markdown string) (read holdRead, refusal, err error) {
	if err := s.budget.searching(); err != nil {
		return holdRead{}, nil, err
	}
	if read.rendering, refusal = parseRenderingOn(markdown, mintBlockID, s.budget.reading(readBackBudget())); refusal != nil {
		return holdRead{}, refusal, nil
	}
	read.tree, refusal = parseForWriteReading(writtenReader, markdown, nil, nil, true, "", dropLeadingMark, s.budget.reading(NewWriteBudget()), func(doc *Node, root ast.Node, _ []byte, rest int, offsets markdownOffsets) {
		read.starts = startsInMarkdown(sourceStarts(doc, root, rest), offsets)
	})
	if refusal != nil {
		return holdRead{}, refusal, nil
	}
	return read, nil, nil
}

var refusedLinePattern = regexp.MustCompile(`\bline (\d+)\b`)

func (s *documentSpeller) refusedBlock(markdown string, refusal error) int {
	match := refusedLinePattern.FindStringSubmatch(refusal.Error())
	if match == nil {
		return -1
	}
	line, err := strconv.Atoi(match[1])
	if err != nil || line < 1 {
		return -1
	}
	offset := 0
	for range line - 1 {
		next := strings.IndexByte(markdown[offset:], '\n')
		if next < 0 {
			return -1
		}
		offset += next + 1
	}
	at := sort.Search(len(s.r.tops), func(index int) bool { return s.r.tops[index].from > offset }) - 1
	for index := len(s.blocks) - 1; index >= 0; index-- {
		if b := s.blocks[index]; b != nil && !b.removed && s.rendered[index] >= 0 && s.rendered[index] <= at {
			return index
		}
	}
	return -1
}

func (s *documentSpeller) toLastRungs(indexes []int) bool {
	moved := false
	for _, index := range indexes {
		b, took := s.blocks[index], false
		for _, n := range b.nodes {
			if last := len(n.ladder) - 1; n.at < last {
				n.at, took = last, true
			}
		}
		if took {
			b.build()
			moved = true
		}
	}
	return moved
}

func (s *documentSpeller) held(markdown string, read holdRead, passes int) DocumentSpelling {
	tops := s.r.tops
	if strings.IndexByte(markdown, '\r') >= 0 {
		tops = lineFeedRanges(markdown, tops)
	}
	var blocks []string
	for index, block := range s.doc.Children {
		if !s.heldReadsBack(index, read, tops) {
			blocks = append(blocks, heldBlockID(block, index))
		}
	}
	var losses []Loss
	for _, loss := range s.losses() {
		if loss.Cause == CauseBound {
			losses = append(losses, loss)
		}
	}
	return DocumentSpelling{Tree: read.tree, Losses: losses, Rendered: true, Markdown: markdown, Offsets: s.r.blockOffsets, Layout: s.r.layout,
		Fits: s.fits, ReadBack: WrittenReadBack{Markdown: markdown, Tree: read.rendering}, Held: &HeldSpelling{Blocks: blocks, Passes: passes}}
}

func (s *documentSpeller) heldReadsBack(index int, read holdRead, tops []topRange) bool {
	at := s.rendered[index]
	if at < 0 || at >= len(tops) {
		return markerClass(s.written[index]) == blockEmptyParagraph
	}
	if !judgeReading(s.written[index], read.tree, read.starts, tops[at].from, tops[at].to, -1).readsBack {
		return false
	}
	for next := at + 1; next < len(tops); next++ {
		if tops[next].to > tops[next].from {
			_, holds := slices.BinarySearch(read.starts, tops[next].from)
			return holds
		}
	}
	return true
}
