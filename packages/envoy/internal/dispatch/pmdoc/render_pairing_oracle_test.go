package pmdoc

import (
	"bytes"
	"fmt"
	"strings"
)

type oracleFence struct {
	open, close, width int
}

// oracleSpans finds the fences a writing of nodes in spelling holds, sized as openInlineMark sizes
// them, by each span's fence, padding and text in order. A span here is a stretch of code nodes
// with the same visible marks; a writing that does not hold that pattern is not located.
func oracleSpans(nodes []*Node, spelling runSpelling, written []byte) ([]oracleFence, bool) {
	suffixes := codeSuffixes(nodes)
	markKey := func(node *Node) string {
		var keys []string
		for _, mark := range visibleMarks(node.Marks) {
			link := attrsOf[LinkAttrs](mark.Attrs.Core)
			keys = append(keys, fmt.Sprint(mark.Type, link.Href.Value(), link.Title.Value(), mark.Attrs.Core))
		}
		return strings.Join(keys, ",")
	}
	var fences []oracleFence
	from := 0
	for index := 0; index < len(nodes); {
		if nodes[index].Type != "text" || !HasMark(nodes[index], "inlineCode") {
			index++
			continue
		}
		first, key := index, markKey(nodes[index])
		var content strings.Builder
		for index < len(nodes) && nodes[index].Type == "text" && HasMark(nodes[index], "inlineCode") && markKey(nodes[index]) == key {
			content.WriteString(nodes[index].Text)
			index++
		}
		text := suffixes[first]
		if spelling.codeAlone {
			text = codeSuffix{}.after(nodes[first].Text)
		}
		fence, pad := text.fence(), ""
		if text.padded() {
			pad = " "
		}
		pattern := []byte(fence + pad + content.String() + pad + fence)
		found := bytes.Index(written[from:], pattern)
		if found < 0 {
			return nil, false
		}
		open := from + found
		fences = append(fences, oracleFence{open: open, close: open + len(pattern) - len(fence), width: len(fence)})
		from = open + len(pattern)
	}
	return fences, true
}

type oracleWriting struct {
	spelling runSpelling
	written  []byte
}

// oracleWritings is the first writing of a paragraph of nodes and its writing in each spelling of
// runSpellings, lastResorts and finalResorts. The search's segment groups and its writing by
// segment are left out.
func oracleWritings(nodes []*Node, labels footnoteLabelSet) []oracleWriting {
	r := &renderer{spanBudget: maxSpanCells, footnoteLabels: labels}
	context := inlineContext{startsLine: true, paragraph: true}
	fused := r.writeInlineRun(nodes, "", context, runSpelling{})
	if r.err != nil {
		return nil
	}
	writings := []oracleWriting{{written: bytes.Clone(r.b.Bytes())}}
	needs := runNeedsOf(nodes, context, fused, r.misflanked(0))
	if needs == (runNeeds{}) {
		return writings
	}
	spellings := runSpellings(needs)
	all := append(append(spellings, lastResorts(needs, spellings)...), finalResorts(needs, nestsMarks(nodes))...)
	for _, spelling := range all {
		r.b.Truncate(0)
		r.err = nil
		r.writeInlineRun(nodes, "", context, spelling)
		if r.err == nil {
			writings = append(writings, oracleWriting{spelling: spelling, written: bytes.Clone(r.b.Bytes())})
		}
	}
	return writings
}
