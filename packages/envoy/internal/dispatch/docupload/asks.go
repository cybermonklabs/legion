package docupload

import (
	"context"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

const standIn = "z"

type heldAsk struct {
	block   *pmdoc.Node
	prefix  string
	inside  string
	offsets []pmdoc.BlockOffset
}

func (r *reader) withoutBrokenAsks(text string) (string, []heldAsk) {
	var held []heldAsk
	text = "\n" + text + "\n"
	pmdoc.Walk(r.stored.Tree, func(block *pmdoc.Node) bool {
		if !pmdoc.TypeWaitsOnPerson(block.Type) || pmdoc.AskWrittenContentError(block) == nil {
			return true
		}
		lines, start, ok := r.linesOf(block)
		if !ok {
			return true
		}
		at := strings.Index(text, lines)
		if at < 0 {
			return true
		}
		first := strings.IndexByte(lines[1:], '\n') + 2
		last := strings.LastIndexByte(lines[:len(lines)-1], '\n') + 1
		prefix, _, fenced := strings.Cut(lines[last:], ":::")
		if !fenced || first > last {
			return true
		}
		held = append(held, heldAsk{block: block, prefix: prefix, inside: lines[first:last], offsets: r.offsetsIn(block, start+first, start+last)})
		text = text[:at+first] + prefix + standIn + "\n" + text[at+last:]
		return false
	})
	return text[1 : len(text)-1], held
}

func (r *reader) offsetsIn(block *pmdoc.Node, from, to int) []pmdoc.BlockOffset {
	paths := map[string]string{}
	var name func(blocks []*pmdoc.Node, above string)
	name = func(blocks []*pmdoc.Node, above string) {
		for index, block := range blocks {
			path := above + "." + strconv.Itoa(index)
			paths[block.ID()] = path
			name(block.Children, path)
		}
	}
	name(block.Children, "")
	var inside []pmdoc.BlockOffset
	for _, offset := range r.stored.Offsets {
		if path := paths[offset.ID]; path != "" && offset.From >= from && offset.From < to {
			offset.ID, offset.From, offset.To = path, offset.From-from, min(offset.To, to)-from
			inside = append(inside, offset)
		}
	}
	return inside
}

func (r *reader) linesOf(block *pmdoc.Node) (string, int, bool) {
	for _, offset := range r.stored.Offsets {
		if offset.ID != block.ID() {
			continue
		}
		text := "\n" + strings.TrimRight(r.stored.Markdown, "\n") + "\n"
		from := strings.LastIndexByte(text[:offset.From+1], '\n')
		to := 1 + offset.From + len(strings.TrimRight(r.stored.Markdown[offset.From:offset.To], "\n "))
		if to >= len(text) || text[to] != '\n' {
			return "", 0, false
		}
		return text[from : to+1], from - 1, true
	}
	return "", 0, false
}

func putBack(ctx context.Context, codec doctext.Codec, held []heldAsk, whole *doctext.Reading) error {
	for _, ask := range held {
		ask.putBack(whole)
	}
	if len(held) == 0 || whole.Written == nil {
		return nil
	}
	counted, err := codec.Read(ctx, []doctext.Piece{{Markdown: whole.Written.Markdown, Source: doctext.Stored, Place: doctext.Whole}})
	if err != nil {
		return err
	}
	whole.Written.Counts = counted[0].Counts
	return nil
}

func withStandIns(blocks []*pmdoc.Node, held []heldAsk) []*pmdoc.Node {
	if len(held) == 0 {
		return blocks
	}
	document := (&pmdoc.Node{Type: "doc", Children: blocks}).Clone()
	pmdoc.Walk(document, func(block *pmdoc.Node) bool {
		stands := slices.ContainsFunc(held, func(ask heldAsk) bool { return ask.block.Type == block.Type && ask.block.ID() == block.ID() })
		if stands && len(block.Children) > 0 {
			block.Children = []*pmdoc.Node{{
				Type: "paragraph", Attrs: pmdoc.Attrs{BlockID: block.Children[0].Attrs.BlockID},
				Children: []*pmdoc.Node{{Type: "text", Text: standIn}},
			}}
		}
		return !stands
	})
	return document.Children
}

func (a heldAsk) putBack(reading *doctext.Reading) {
	path := ""
	var place func(blocks []*pmdoc.Node, above string)
	place = func(blocks []*pmdoc.Node, above string) {
		for index, block := range blocks {
			at := above + strconv.Itoa(index)
			if block.Type == a.block.Type && block.ID() == a.block.ID() {
				*block, path = *a.block, at
				return
			}
			place(block.Children, at+".")
		}
	}
	place(reading.Blocks, "/")
	written := reading.Written
	if written == nil || path == "" {
		return
	}
	named := strings.Index(written.Markdown, "{#"+a.block.ID())
	if named < 0 {
		return
	}
	at := named + strings.IndexByte(written.Markdown[named:], '\n') + 1
	line, rest, _ := strings.Cut(written.Markdown[at:], "\n")
	prefix, isStandIn := strings.CutSuffix(line, standIn)
	if !isStandIn {
		return
	}
	inside, ends := a.behind(prefix)
	longer := len(inside) - len(line) - 1
	written.Markdown = written.Markdown[:at] + inside + rest
	for index, start := range written.Starts {
		if start > at {
			written.Starts[index] = start + longer
		}
	}
	var offsets []pmdoc.BlockOffset
	for _, offset := range written.Offsets {
		if offset.From >= at && offset.From <= at+len(line) {
			for _, held := range a.offsets {
				held.ID = path + held.ID
				held.From, held.To = at+moved(held.From, ends), at+moved(held.To, ends)
				offsets = append(offsets, held)
			}
			continue
		}
		if offset.From > at {
			offset.From += longer
		}
		if offset.To > at {
			offset.To += longer
		}
		offsets = append(offsets, offset)
	}
	written.Offsets = offsets
}

func (a heldAsk) behind(prefix string) (string, []lineEnd) {
	var out strings.Builder
	var ends []lineEnd
	at := 0
	for line := range strings.Lines(a.inside) {
		at += len(line)
		if rest, prefixed := strings.CutPrefix(line, a.prefix); prefixed {
			line = prefix + rest
		}
		out.WriteString(line)
		ends = append(ends, lineEnd{stored: at, written: out.Len()})
	}
	return out.String(), ends
}

type lineEnd struct{ stored, written int }

func moved(at int, ends []lineEnd) int {
	for _, end := range ends {
		if at < end.stored {
			return end.written - (end.stored - at)
		}
	}
	return ends[len(ends)-1].written
}
