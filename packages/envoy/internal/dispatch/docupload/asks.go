package docupload

import (
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

type heldAsk struct {
	block  *pmdoc.Node
	prefix string
	inside string
}

func (r reader) withoutBrokenAsks(text string) (string, []heldAsk) {
	var held []heldAsk
	text = "\n" + text + "\n"
	pmdoc.Walk(r.stored.Tree, func(block *pmdoc.Node) bool {
		if !pmdoc.TypeWaitsOnPerson(block.Type) || pmdoc.AskWrittenContentError(block) == nil {
			return true
		}
		lines, ok := r.linesOf(block)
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
		held = append(held, heldAsk{block: block, prefix: prefix, inside: lines[first:last]})
		text = text[:at+first] + prefix + "z\n" + text[at+last:]
		return false
	})
	return text[1 : len(text)-1], held
}

func (r reader) linesOf(block *pmdoc.Node) (string, bool) {
	for _, offset := range r.stored.Offsets {
		if offset.ID != block.ID() {
			continue
		}
		text := "\n" + strings.TrimRight(r.stored.Markdown, "\n") + "\n"
		from := strings.LastIndexByte(text[:offset.From+1], '\n')
		to := 1 + offset.From + len(strings.TrimRight(r.stored.Markdown[offset.From:offset.To], "\n "))
		if to >= len(text) || text[to] != '\n' {
			return "", false
		}
		return text[from : to+1], true
	}
	return "", false
}

func (a heldAsk) putBack(reading *doctext.Reading) {
	for _, block := range reading.Blocks {
		pmdoc.Walk(block, func(node *pmdoc.Node) bool {
			if node.Type == a.block.Type && node.ID() == a.block.ID() {
				*node = *a.block
			}
			return true
		})
	}
	written := reading.Written
	if written == nil {
		return
	}
	named := strings.Index(written.Markdown, "{#"+a.block.ID())
	if named < 0 {
		return
	}
	at := named + strings.IndexByte(written.Markdown[named:], '\n') + 1
	line, rest, _ := strings.Cut(written.Markdown[at:], "\n")
	prefix, isStandIn := strings.CutSuffix(line, "z")
	if !isStandIn {
		return
	}
	inside := strings.ReplaceAll("\n"+strings.TrimSuffix(a.inside, "\n"), "\n"+a.prefix, "\n"+prefix)[1:] + "\n"
	longer := len(inside) - len(line) - 1
	written.Markdown = written.Markdown[:at] + inside + rest
	for index, start := range written.Starts {
		if start > at {
			written.Starts[index] = start + longer
		}
	}
	for index, offset := range written.Offsets {
		if offset.From > at {
			written.Offsets[index].From += longer
		}
		if offset.To > at {
			written.Offsets[index].To += longer
		}
	}
}
