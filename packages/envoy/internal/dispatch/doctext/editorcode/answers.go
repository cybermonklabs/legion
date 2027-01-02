package editorcode

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/dispatch/blockwire"
	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

type bytesOf string

func (markdown bytesOf) startsAt(at int) bool {
	return at >= 0 && at <= len(markdown) && (at == len(markdown) || utf8.RuneStart(markdown[at]))
}

func (markdown bytesOf) holds(from, to int) error {
	if from == -1 && to == -1 || from <= to && markdown.startsAt(from) && markdown.startsAt(to) {
		return nil
	}
	return fmt.Errorf("a block stands at %d to %d of %d bytes", from, to, len(markdown))
}

func (markdown bytesOf) holdsStarts(starts []int, blocks int) error {
	if len(starts) != blocks {
		return fmt.Errorf("%d starts came for %d blocks", len(starts), blocks)
	}
	last := 0
	for _, start := range starts {
		if start == -1 {
			continue
		}
		if start < last || !markdown.startsAt(start) {
			return fmt.Errorf("a block starts at %d of %d bytes, after one at %d", start, len(markdown), last)
		}
		last = start
	}
	return nil
}

func (markdown bytesOf) lineOf(at int) int {
	return 1 + strings.Count(pmdoc.LineFeeds(string(markdown[:at])), "\n")
}

func onLine(err error, line int) error {
	if errors.Is(err, pmdoc.ErrBlockPointer) {
		return fmt.Errorf("line %d: %w", line, err)
	}
	return err
}

func (c *wireCounts) counts() (doctext.Counts, error) {
	if c == nil || c.Elements < 0 || c.Nodes < 0 || c.Cells < 0 {
		return doctext.Counts{}, errors.New("the counts are absent or negative")
	}
	return doctext.Counts(*c), nil
}

func (r wireReading) reading(piece doctext.Piece) (doctext.Reading, error) {
	reading := doctext.Reading{Links: r.Links, Open: r.Kind == "open"}
	sent, markdown := piece.Source == doctext.Sent, bytesOf(piece.Markdown)
	switch {
	case r.Kind == "answered" && r.Refused == nil:
	case r.Kind == "open" && r.Written == nil && piece.Place != doctext.Whole:
	case r.Kind == "refused" && r.Refused != nil && r.Written == nil:
	default:
		return reading, fmt.Errorf("the parts of an answer of the kind %q do not belong together", r.Kind)
	}
	var err error
	if reading.Counts, err = r.Counts.counts(); err != nil {
		return reading, err
	}
	if reading.Blocks, err = blocksOf(r.Blocks); err != nil {
		return reading, err
	}
	if err = markdown.holdsStarts(r.Starts, len(reading.Blocks)); err != nil {
		return reading, err
	}
	reading.Starts = r.Starts
	source, err := r.sourceOf(markdown, sent)
	if err != nil {
		return reading, err
	}
	reading.Source = source.blocks
	for _, broken := range r.Broken {
		if broken.Line < 1 || broken.Broke == "" || !pmdoc.IsTypedBlock(broken.Type) {
			return reading, fmt.Errorf("a broken block of the type %q on line %d is no broken block", broken.Type, broken.Line)
		}
		reading.Broken = append(reading.Broken, doctext.BrokenBlock{
			Type: broken.Type, ID: valueOf(broken.ID), Line: broken.Line, Rule: broken.Rule, Broke: broken.Broke,
		})
	}
	if r.Refused != nil {
		if reading.Refused, err = r.Refused.refusal(sent); err != nil {
			return reading, err
		}
	} else if reading.Refused = source.refusal(r.Broken, reading.Blocks, piece); reading.Refused != nil && !sent {
		reading.Blocks, reading.Starts = source.readable(reading.Blocks, reading.Starts)
	}
	if reading.Refused != nil {
		if sent {
			reading.Blocks, reading.Starts = nil, nil
		}
		return reading, nil
	}
	if wanted := piece.WriteBack && !reading.Open && !r.lacksTypedID(); wanted != (r.Written != nil) {
		return reading, fmt.Errorf("the text of the blocks came: %t, and was due: %t", !wanted, wanted)
	}
	if r.Written != nil {
		written, err := r.Written.writing(reading.Blocks)
		if err != nil {
			return reading, fmt.Errorf("the text of the blocks: %w", err)
		}
		reading.Written = &written
	}
	return reading, nil
}

func (r wireReading) lacksTypedID() bool {
	return slices.ContainsFunc(r.Source, func(block wireSourceBlock) bool {
		return block.Attributes != nil && block.ID == nil
	})
}

func blocksOf(encoded []json.RawMessage) ([]*pmdoc.Node, error) {
	var blocks []*pmdoc.Node
	for _, block := range encoded {
		decoded, err := doctext.EditorBlock(block)
		if err != nil {
			return nil, err
		}
		blocks = append(blocks, decoded)
	}
	return blocks, nil
}

func valueOf(id *string) string {
	if id == nil {
		return ""
	}
	return *id
}

type readSource struct {
	blocks  []pmdoc.SourceBlock
	refused []string
	first   error
}

func (r wireReading) sourceOf(markdown bytesOf, sent bool) (readSource, error) {
	var source readSource
	for _, block := range r.Source {
		if err := markdown.holds(block.From, block.To); err != nil {
			return source, err
		}
		listed := pmdoc.SourceBlock{Path: block.Path, Type: block.Type, SavedID: valueOf(block.ID), From: block.From, To: block.To}
		if block.Attributes != nil {
			if block.From < 0 {
				return source, fmt.Errorf("the %q at %s has attributes and no place", block.Type, block.Path)
			}
			attributes, err := pmdoc.AuthoredAttributes(block.Type, block.Attributes, sent)
			if err != nil {
				source.refused = append(source.refused, block.Path)
				if source.first == nil {
					source.first = onLine(err, markdown.lineOf(block.From))
				}
			}
			listed.Typed = &pmdoc.TypedSource{From: block.From, To: block.To, Attributes: attributes}
		}
		source.blocks = append(source.blocks, listed)
	}
	return source, nil
}

func (s readSource) refusal(broken []wireBrokenBlock, blocks []*pmdoc.Node, piece doctext.Piece) error {
	if s.first != nil {
		return s.first
	}
	for _, block := range broken {
		if err := pmdoc.BrokenContentRefusal(block.Type, piece.Source == doctext.Sent); err != nil {
			return err
		}
	}
	return pmdoc.ValidateBlocks(blocks, piece.Parent)
}

func (s readSource) readable(blocks []*pmdoc.Node, starts []int) ([]*pmdoc.Node, []int) {
	var kept []*pmdoc.Node
	var at []int
	for index, block := range blocks {
		if starts[index] < 0 {
			continue
		}
		for _, own := range s.readableIn(block, strconv.Itoa(index)) {
			kept, at = append(kept, own), append(at, starts[index])
		}
	}
	return kept, at
}

func (s readSource) readableIn(block *pmdoc.Node, path string) []*pmdoc.Node {
	refused := slices.ContainsFunc(s.refused, func(own string) bool {
		return own == path || strings.HasPrefix(own, path+".")
	})
	if !refused && block.Validate() == nil {
		return []*pmdoc.Node{block}
	}
	var inside []*pmdoc.Node
	for index, child := range block.Children {
		if child.Type != "text" {
			inside = append(inside, s.readableIn(child, path+"."+strconv.Itoa(index))...)
		}
	}
	switch block.Type {
	case "bullet_list", "ordered_list", "list_item":
	case "blockquote", "footnote_definition":
		if len(inside) == 0 {
			return nil
		}
	default:
		return inside
	}
	return []*pmdoc.Node{{Type: block.Type, Attrs: block.Attrs, Children: inside}}
}

func (r wireRefusal) refusal(sent bool) (error, error) {
	switch {
	case (r.Row != nil) != (r.Kind == "row") || (r.Typed != nil) != (r.Kind == "typed"):
		return nil, fmt.Errorf("the parts of a refusal of the kind %q do not belong together", r.Kind)
	case r.Row != nil:
		return pmdoc.WideRowRefusal(r.Row.Cells, r.Row.Width, r.Row.Opening), nil
	case r.Typed != nil:
		_, refused := pmdoc.AuthoredAttributes(r.Typed.Name, r.Typed.Attributes, sent)
		if refused == nil {
			return worded(pmdoc.ErrSchema, r.Reason), nil
		}
		return onLine(refused, r.Typed.Line), nil
	}
	sentinel, known := refusalKinds[r.Kind]
	if !known || r.Reason == "" {
		return nil, fmt.Errorf("a refusal of the kind %q is not complete", r.Kind)
	}
	return worded(sentinel, r.Reason), nil
}

var refusalKinds = map[string]error{
	"html":     pmdoc.ErrBlockHTML,
	"schema":   pmdoc.ErrSchema,
	"elements": pmdoc.ErrTooManyElements,
	"cells":    pmdoc.ErrTablePadding,
}

func worded(sentinel error, reason string) error {
	own := strings.TrimPrefix(sentinel.Error(), pmdoc.ErrSchema.Error()+": ")
	rest, holds := strings.CutPrefix(reason, own)
	switch {
	case !holds:
		return fmt.Errorf("%w: %s", sentinel, reason)
	case rest == "":
		return sentinel
	}
	return fmt.Errorf("%w%s", sentinel, rest)
}

func (w wireWriting) writing(blocks []*pmdoc.Node) (doctext.Writing, error) {
	if w.Kind == "refused" && w.Reason != "" && w.Markdown == "" {
		return doctext.Writing{Refused: worded(pmdoc.ErrSchema, w.Reason)}, nil
	}
	writing := doctext.Writing{Markdown: w.Markdown, Starts: w.Starts, Same: w.Same}
	switch {
	case w.Kind != "written":
		return writing, fmt.Errorf("the kind %q is none of a text", w.Kind)
	case w.Same && w.Misread == "" && w.Unreadable == "":
	case !w.Same && w.Misread != "" && w.Unreadable == "":
		writing.Refused = fmt.Errorf("%w (%s)", pmdoc.ErrMisreadRendering, w.Misread)
	case !w.Same && w.Unreadable != "" && w.Misread == "":
		writing.Refused = fmt.Errorf("%w: %s", pmdoc.ErrRenderingRefused, w.Unreadable)
	default:
		return writing, errors.New("a text reads back as the same blocks and does not")
	}
	var err error
	if w.Unreadable == "" {
		if writing.Counts, err = w.Counts.counts(); err != nil {
			return writing, err
		}
	}
	markdown := bytesOf(w.Markdown)
	if err := markdown.holdsStarts(w.Starts, len(blocks)); err != nil {
		return writing, err
	}
	typed := typedBlocksOf(blocks)
	for _, offset := range w.Offsets {
		if offset.ID == "" || offset.From < 0 {
			return writing, fmt.Errorf("a %q has no id or no place", offset.Type)
		}
		if err := markdown.holds(offset.From, offset.To); err != nil {
			return writing, err
		}
		placed := pmdoc.BlockOffset{ID: offset.ID, Type: offset.Type, From: offset.From, To: offset.To}
		if pmdoc.IsTypedBlock(offset.Type) {
			if placed.Attributes, err = typed.attributesOf(offset); err != nil {
				return writing, err
			}
		}
		writing.Offsets = append(writing.Offsets, placed)
	}
	return writing, nil
}

type typedBlocks map[string]*pmdoc.Node

func typedBlocksOf(blocks []*pmdoc.Node) typedBlocks {
	typed := typedBlocks{}
	for _, block := range blocks {
		pmdoc.Walk(block, func(node *pmdoc.Node) bool {
			if pmdoc.IsTypedBlock(node.Type) {
				typed[node.ID()] = node
			}
			return true
		})
	}
	return typed
}

func (t typedBlocks) attributesOf(offset wireBlockOffset) ([]blockwire.BlockAttributeValue, error) {
	block := t[offset.ID]
	if block == nil || block.Type != offset.Type {
		return nil, fmt.Errorf("a %q named %q is none of the blocks", offset.Type, offset.ID)
	}
	return pmdoc.WrittenAttributes(block)
}
