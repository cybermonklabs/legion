package pmdoc

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/parser"
)

type oracleFence struct {
	open, close, width int
}

type oraclePairing uint8

const (
	oracleUnresolved oraclePairing = iota
	oraclePaired
	oracleMispair
)

func unescapedAt(written []byte, at int) bool {
	slashes := 0
	for before := at - 1; before >= 0 && written[before] == '\\'; before-- {
		slashes++
	}
	return slashes%2 == 0
}

// symbolicFencePairing models code-span pairing independently of the inline parsers: equal-length
// maximal backtick runs, with a backslash-escaped first backtick shortening an opener but not a
// closer. It declines HTML, autolinks, destinations and footnote labels that could consume a
// backtick first. A paired verdict concerns fences only, not whether the rest reads back.
func symbolicFencePairing(written []byte, fences []oracleFence) oraclePairing {
	for i, char := range written {
		if !unescapedAt(written, i) {
			continue
		}
		switch {
		case char == '<':
			if end := bytes.IndexByte(written[i:], '>'); end >= 0 && bytes.IndexByte(written[i:i+end], '`') >= 0 {
				return oracleUnresolved
			}
		case char == ']' && i+1 < len(written) && written[i+1] == '(':
			depth := 1
			for at := i + 2; at < len(written) && depth > 0; at++ {
				switch next := written[at]; {
				case next == '`':
					return oracleUnresolved
				case next == '\\':
					at++
				case next == '(':
					depth++
				case next == ')':
					depth--
				}
			}
		case char == '[' && i+1 < len(written) && written[i+1] == '^':
			if end := bytes.IndexByte(written[i:], ']'); end >= 0 && bytes.IndexByte(written[i:i+end], '`') >= 0 {
				return oracleUnresolved
			}
		}
	}
	type tickRun struct {
		start, width int
		escaped      bool
		next, short  int
	}
	var runs []tickRun
	for i := 0; i < len(written); {
		if written[i] != '`' {
			i++
			continue
		}
		start := i
		for i < len(written) && written[i] == '`' {
			i++
		}
		runs = append(runs, tickRun{start: start, width: i - start, escaped: !unescapedAt(written, start)})
	}
	next := make(map[int]int)
	for i := len(runs) - 1; i >= 0; i-- {
		runs[i].next, runs[i].short = -1, -1
		if at, found := next[runs[i].width]; found {
			runs[i].next = at
		}
		if at, found := next[runs[i].width-1]; found {
			runs[i].short = at
		}
		next[runs[i].width] = i
	}
	openers := make(map[int]int, len(fences))
	for i, fence := range fences {
		openers[fence.open] = i
	}
	paired := make([]bool, len(fences))
	for i := 0; i < len(runs); i++ {
		run := runs[i]
		start, width, close := run.start, run.width, run.next
		if run.escaped {
			start, width, close = start+1, width-1, run.short
		}
		if width == 0 || close < 0 {
			continue
		}
		if index, found := openers[start]; found {
			fence := fences[index]
			paired[index] = width == fence.width && runs[close].start == fence.close
		}
		i = close
	}
	for _, pair := range paired {
		if !pair {
			return oracleMispair
		}
	}
	return oraclePaired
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

// goldmarkPairsFences reports whether the inline reader's own parse holds a code span delimited by
// each fence pair, with or without the one space each side its rule trims.
func goldmarkPairsFences(written []byte, fences []oracleFence) bool {
	root, err := parseSource(inlineMarkdown.run, written, parser.NewContext())
	if err != nil {
		return false
	}
	spans := map[[2]int]bool{}
	_ = ast.Walk(root, func(node ast.Node, entering bool) (ast.WalkStatus, error) {
		if span, ok := node.(*ast.CodeSpan); ok && entering && span.FirstChild() != nil {
			spans[[2]int{span.FirstChild().(*ast.Text).Segment.Start, span.LastChild().(*ast.Text).Segment.Stop}] = true
		}
		return ast.WalkContinue, nil
	})
	for _, fence := range fences {
		start, stop := fence.open+fence.width, fence.close
		if !spans[[2]int{start, stop}] && !spans[[2]int{start + 1, stop - 1}] {
			return false
		}
	}
	return true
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

func TestSymbolicFencePairingFollowsStrayOpenersAndEscapes(t *testing.T) {
	tree := `{"type":"doc","content":[{"type":"paragraph","content":[` +
		`{"type":"image","attrs":{"src":"x","alt":"a` + "```" + `b"}},` +
		`{"type":"text","text":"p` + "``" + `q","marks":[{"type":"inlineCode"},{"type":"strong"}]},` +
		`{"type":"text","text":"` + "````" + `x","marks":[{"type":"inlineCode"}]}]}]}`
	doc, err := FromJSON([]byte(tree))
	if err != nil {
		t.Fatal(err)
	}
	nodes := doc.Children[0].Children
	prefix := "![a```b](x)**"
	fence := strings.Repeat("`", 5)
	full := prefix + fence + "p``q" + fence + "**" + fence + " ````x " + fence
	if rendered, err := Render(doc); err != nil || rendered != full+"\n" {
		t.Fatalf("Render = %q, %v; want %q", rendered, err, full)
	}
	first := oracleFence{open: len(prefix), close: len(prefix) + 5 + len("p``q"), width: 5}
	second := oracleFence{open: first.close + 5 + 2, width: 5}
	second.close = second.open + 5 + len(" ````x ")
	if got := symbolicFencePairing([]byte(full), []oracleFence{first, second}); got != oraclePaired {
		t.Fatalf("full fences = %d, want paired", got)
	}
	if depth := readsBackUnder([]byte(full), "", nil, inlineSignature(nodes)); depth != readBackReaderCount {
		t.Fatalf("the full writing reads back under %d readers, want all", depth)
	}
	compact := prefix + "```p``q```**" + fence + " ````x " + fence
	first.width = 3
	first.close = first.open + 3 + len("p``q")
	second.open = first.close + 3 + 2
	second.close = second.open + 5 + len(" ````x ")
	if got := symbolicFencePairing([]byte(compact), []oracleFence{first, second}); got != oracleMispair {
		t.Fatalf("shortened fences beside the alt's stray opener = %d, want mispaired", got)
	}
	if depth := readsBackUnder([]byte(compact), "", nil, inlineSignature(nodes)); depth != 0 {
		t.Fatalf("the shortened writing reads back under %d readers, want none", depth)
	}
	for _, before := range []string{"\\`", "\\\\`"} {
		written := before + "`x`"
		want := oraclePaired
		if before == "\\\\`" {
			want = oracleMispair
		}
		if got := symbolicFencePairing([]byte(written), []oracleFence{{open: len(before), close: len(before) + 2, width: 1}}); got != want {
			t.Errorf("fences after %q = %d, want %d", before, got, want)
		}
	}
	if got := symbolicFencePairing([]byte("<x `a`>"), []oracleFence{{open: 3, close: 5, width: 1}}); got != oracleUnresolved {
		t.Errorf("HTML swallowing a fence = %d, want unresolved", got)
	}
}

// Over the recorded sample set, every writing oracleWritings makes is located and given the
// oracle's verdict. A paired verdict must agree with goldmark's own code spans; a mispaired one must
// also be refused by all three readers, the design's lemma. Head Render's bytes equal the old
// renderer's on this set (the recorded cross-commit run), so these are the old writings.
func TestSymbolicFencePairingAgainstTheReaders(t *testing.T) {
	counts := map[string]int{}
	for _, sample := range renderSamples(t) {
		counts["samples"]++
		encoded, err := sample.doc.JSON()
		if err != nil {
			t.Fatal(err)
		}
		doc, err := FromJSON(encoded)
		if err != nil {
			counts["refused_by_decoder"]++
			continue
		}
		doc = asWritten(doc)
		labels := definedFootnoteLabels(doc)
		decided := true
		for _, block := range doc.Children {
			if block.Type != "paragraph" || len(block.Children) == 0 {
				continue
			}
			nodes := block.Children
			for _, writing := range oracleWritings(nodes, labels) {
				counts["writings"]++
				fences, located := oracleSpans(nodes, writing.spelling, writing.written)
				if !located {
					counts["unlocated"]++
					decided = false
					continue
				}
				counts["fences"] += len(fences)
				verdict := symbolicFencePairing(writing.written, fences)
				if verdict == oracleUnresolved {
					counts["unresolved"]++
					decided = false
					continue
				}
				goldmark := goldmarkPairsFences(writing.written, fences)
				if goldmark != (verdict == oraclePaired) {
					counts["model_disagreements"]++
					t.Errorf("%s: oracle %d, goldmark pairs every fence %t: %.400q", sample.name, verdict, goldmark, writing.written)
				}
				if verdict == oraclePaired {
					counts["paired"]++
					continue
				}
				counts["mispaired"]++
				if depth := readsBackUnder(writing.written, "", referencedLabels(nodes), inlineSignature(nodes)); depth != 0 {
					counts["lemma_violations"]++
					t.Errorf("%s: mispaired fences read back under %d readers: %.400q", sample.name, depth, writing.written)
				}
			}
		}
		if decided {
			counts["decided_samples"]++
		}
	}
	recorded, _ := json.Marshal(counts)
	fmt.Println("PAIRING_ORACLE_COUNTS=" + string(recorded))
	if counts["samples"] != 3475 {
		t.Errorf("the recorded set holds %d samples, want 3475", counts["samples"])
	}
}
