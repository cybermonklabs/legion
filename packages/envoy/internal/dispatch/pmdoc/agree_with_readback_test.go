package pmdoc

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/logtest"
)

var blocksAroundAReplacement = []string{
	"%",
	"## %",
	"- %\n- %",
	"* %\n\n* %",
	"- %\n\n  %\n- %\n- %",
	"- %\n  - %\n  - %\n\n  %\n- %",
	"1. %\n2. %",
	"- [ ] %\n- [x] %",
	"> %\n>\n> %",
	"> - %\n> - %\n>\n> %",
	"> %\n>\n> 1. %\n>\n>    %\n> 2. %",
	"| % |\n| --- |\n| % |",
}

var blocksOfAReplacement = []string{
	"%",
	"## %",
	"- %\n- %",
	"- %\n\n- %",
	"* %\n\n  %\n* %",
	"1. %\n2. %",
	"> %",
	"> - %\n> - %\n>\n> %",
	"```\n%\n```",
}

type generatedReplacement struct {
	before, after *Node
	first, last   int
	halves        bool
}

func (g generatedReplacement) String() string {
	before, beforeErr := Render(g.before)
	after, afterErr := Render(g.after)
	return fmt.Sprintf("%q (%v) edited to %q (%v), blocks %d to %d, halves %v", before, beforeErr, after, afterErr, g.first, g.last, g.halves)
}

func generateReplacement(t *testing.T, seed uint64) (replacement generatedReplacement, fits bool) {
	t.Helper()
	random := rand.New(rand.NewPCG(20261229, seed))
	texts := 0
	write := func(kinds []string, count int) string {
		blocks := make([]string, count)
		for index := range blocks {
			pieces := strings.Split(kinds[random.IntN(len(kinds))], "%")
			blocks[index] = pieces[0]
			for _, piece := range pieces[1:] {
				texts++
				blocks[index] += fmt.Sprintf("text%d one two", texts) + piece
			}
		}
		return strings.Join(blocks, "\n\n") + "\n"
	}
	before, err := Parse(write(blocksAroundAReplacement, 1+random.IntN(4)))
	if err != nil {
		t.Fatalf("seed %d: %v", seed, err)
	}
	EnsureBlockIDs(before)
	var spaced, paragraphs []*Node
	Walk(before, func(node *Node) bool {
		switch {
		case isList(node) || node.Type == "list_item":
			spaced = append(spaced, node)
		case node.Type == "paragraph":
			paragraphs = append(paragraphs, node)
		}
		return true
	})
	if len(paragraphs) == 0 {
		return generatedReplacement{}, false
	}
	replaced := random.IntN(len(paragraphs))
	r, err := FindQuote(before, TextContent(paragraphs[replaced]), nil)
	if err != nil {
		t.Fatalf("seed %d: %v", seed, err)
	}
	if random.IntN(3) == 0 {
		r.From += len("text")
	}
	if random.IntN(3) == 0 {
		r.To -= len(" two")
	}
	if len(spaced) > 0 && random.IntN(2) == 0 {
		node := spaced[random.IntN(len(spaced))]
		setListSpread(node, Some(!listSpread(node).Value()))
	}
	if emptied := random.IntN(len(paragraphs)); emptied != replaced && random.IntN(8) == 0 {
		size := Size(before)
		paragraphs[emptied].Children = nil
		if emptied < replaced {
			r.From, r.To = r.From-size+Size(before), r.To-size+Size(before)
		}
	}
	valid, err := ValidateDocument(before, "Splice")
	if err != nil {
		t.Fatalf("seed %d: %v", seed, err)
	}
	fragment, err := ParseFragment(write(blocksOfAReplacement, 1+random.IntN(3)), NewWriteBudget())
	if err != nil {
		t.Fatalf("seed %d: %v", seed, err)
	}
	after, err := valid.Splice(r, fragment)
	if err != nil {
		return generatedReplacement{}, false
	}
	first, last, err := valid.BlockIndexes(r)
	if err != nil {
		t.Fatalf("seed %d: %v", seed, err)
	}
	return generatedReplacement{
		before: before, after: after,
		first: first, last: max(first, last+len(after.Children)-len(before.Children)),
		halves: random.IntN(4) > 0,
	}, true
}

func dropUnwrittenHalves(node *Node) {
	if isTextblock(node.Type) {
		return
	}
	written := writtenChildren(node)
	kept := node.Children[:0]
	for _, child := range node.Children {
		if !slices.Contains(written, child) && child.ID() == "" {
			continue
		}
		dropUnwrittenHalves(child)
		kept = append(kept, child)
	}
	node.Children = kept
}

type wholeReadBackSpreads struct {
	settled, keptWrong int
}

func agreeByTheWholeReadBack(before, doc *Node, first, last int, halves bool) (*Node, wholeReadBackSpreads) {
	var spreads wholeReadBackSpreads
	out := &Node{Type: doc.Type, Attrs: doc.Attrs, Children: slices.Clone(doc.Children)}
	for index := first; index <= last; index++ {
		out.Children[index] = cloneNode(doc.Children[index])
	}
	if halves {
		kept := make([]*Node, 0, len(out.Children))
		written := writtenChildren(out)
		dropped := 0
		for index, child := range out.Children {
			changed := index >= first && index <= last
			if changed {
				dropUnwrittenHalves(child)
			}
			if changed && !slices.Contains(written, child) && child.ID() == "" {
				dropped++
				continue
			}
			kept = append(kept, child)
		}
		out.Children = kept
		last -= dropped
	}
	back, err := ReadBack(out)
	if err != nil {
		return out, spreads
	}
	held := map[string]*Node{}
	Walk(before, func(node *Node) bool {
		if id := node.ID(); id != "" {
			held[id] = node
		}
		return true
	})
	stale, known := map[string]bool{}, false
	if backBefore, err := ReadBack(before); err == nil {
		stale, known = spreadIDs(before, backBefore), true
	}
	spreadDifferences(out, back, first, last, func(node, read *Node) {
		id := node.ID()
		if previous, ok := held[id]; ok && previous.Equal(node) && (!known || stale[id]) {
			spreads.keptWrong++
			return
		}
		spreads.settled++
		setListSpread(node, listSpread(read))
	})
	return out, spreads
}

const generatedReplacements = 3000

func TestListSpreadsSettleAsByTheWholeReadBack(t *testing.T) {
	t.Parallel()
	cases, settled, keptWrong := 0, 0, 0
	for seed := range uint64(generatedReplacements) {
		edit, fits := generateReplacement(t, seed)
		if !fits {
			continue
		}
		cases++
		want, spreads := agreeByTheWholeReadBack(edit.before, edit.after, edit.first, edit.last, edit.halves)
		if spreads.settled > 0 {
			settled++
		}
		if spreads.keptWrong > 0 {
			keptWrong++
		}
		got := AgreeWithReadBack(edit.before, edit.after, edit.first, edit.last, edit.halves, nil)
		if !got.EqualWithBlockIDs(want) {
			gotJSON, _ := got.JSON()
			wantJSON, _ := want.JSON()
			t.Fatalf("seed %d: %v settles as\n%s\nwant, by the read-back of the whole document,\n%s", seed, edit, gotJSON, wantJSON)
		}
		gotMisread, gotErr := newMisread(edit.before, got, 0, nil)
		wantMisread, wantErr := newMisread(edit.before, want, 0, nil)
		if gotMisread != wantMisread || fmt.Sprint(gotErr) != fmt.Sprint(wantErr) {
			t.Fatalf("seed %d: %v is judged %+v, %v; want %+v, %v", seed, edit, gotMisread, gotErr, wantMisread, wantErr)
		}
	}
	t.Logf("%d edits: %d settle a list's spacing, %d keep one that was wrong before the edit", cases, settled, keptWrong)
	if cases*10 < generatedReplacements*9 || settled*10 < cases || keptWrong*100 < cases {
		t.Errorf("of %d edits %d were made, %d settle a list's spacing and %d keep one that was wrong before the edit; want nine tenths, a tenth and a hundredth",
			generatedReplacements, cases, settled, keptWrong)
	}
}

func changedAgain(random *rand.Rand, settled *Node) *Node {
	changed := cloneNode(settled)
	var texts, spaced []*Node
	Walk(changed, func(node *Node) bool {
		switch {
		case node.Type == "text":
			texts = append(texts, node)
		case isList(node) || node.Type == "list_item":
			spaced = append(spaced, node)
		}
		return true
	})
	switch random.IntN(3) {
	case 0:
		texts[random.IntN(len(texts))].Text = "changed again"
	case 1:
		if len(spaced) > 0 {
			node := spaced[random.IntN(len(spaced))]
			setListSpread(node, Some(!listSpread(node).Value()))
			break
		}
		fallthrough
	default:
		changed.Children = append(changed.Children, &Node{Type: "paragraph", Children: []*Node{{Type: "text", Text: "Added again."}}})
	}
	return changed
}

//nolint:paralleltest // it replaces the default logger with logtest.SetDefault.
func TestAKeptReadBackAnswersAsANewOne(t *testing.T) {
	logtest.SetDefault(t, &logtest.Recorder{})
	cases, shared, changed, refused, byBlocks := 0, 0, 0, 0, 0
	for seed := range uint64(generatedReplacements) {
		edit, fits := generateReplacement(t, seed)
		if !fits {
			continue
		}
		cases++
		var kept WrittenReadBack
		settled := AgreeWithReadBack(edit.before, edit.after, edit.first, edit.last, edit.halves, &kept)
		if want := AgreeWithReadBack(edit.before, edit.after, edit.first, edit.last, edit.halves, nil); !settled.EqualWithBlockIDs(want) {
			gotJSON, _ := settled.JSON()
			wantJSON, _ := want.JSON()
			t.Fatalf("seed %d: %v settles with a kept read-back as\n%s\nwant, with none,\n%s", seed, edit, gotJSON, wantJSON)
		}
		got, want := RefuseMisreadWrite(edit.before, settled, &kept), RefuseMisreadWrite(edit.before, settled, nil)
		if fmt.Sprint(got) != fmt.Sprint(want) {
			t.Fatalf("seed %d: %v is refused with a kept read-back as %v, want, with none, %v", seed, edit, got, want)
		}
		rendered, _ := readWhole(t, "the document before the edit", edit.before)
		known := readsBlocksOfAnyLengthOf(edit.before, rendered)
		if fromBlocks := AgreeWithReadBack(edit.before, edit.after, edit.first, edit.last, edit.halves, known); !fromBlocks.EqualWithBlockIDs(settled) {
			gotJSON, _ := fromBlocks.JSON()
			wantJSON, _ := settled.JSON()
			t.Fatalf("seed %d: %v settles by its changed blocks as\n%s\nwant\n%s", seed, edit, gotJSON, wantJSON)
		} else if got := RefuseMisreadWrite(edit.before, fromBlocks, known); fmt.Sprint(got) != fmt.Sprint(want) {
			t.Fatalf("seed %d: %v is refused by its changed blocks as %v, want %v", seed, edit, got, want)
		}
		if want == nil && known.Tree == nil {
			byBlocks++
		}
		stored := settled
		if random := rand.New(rand.NewPCG(seed, 20261229)); random.IntN(3) == 0 {
			changed++
			stored = changedAgain(random, settled)
		}
		previous, markdown := renderedMarkdown(t, edit.before), renderedMarkdown(t, stored)
		if kept.Markdown == markdown {
			shared++
		}
		gotVerdict, gotErr := RefuseMisreadStored(edit.before, previous, stored, markdown, &kept)
		wantVerdict, wantErr := RefuseMisreadStored(edit.before, previous, stored, markdown, nil)
		if fmt.Sprint(gotVerdict, gotErr) != fmt.Sprint(wantVerdict, wantErr) {
			t.Fatalf("seed %d: %v, stored as %q, is judged with a kept read-back %+v, %v; want, with none, %+v, %v", seed, edit, markdown, gotVerdict, gotErr, wantVerdict, wantErr)
		}
		if want != nil || wantVerdict.Refusal != nil {
			refused++
		}
	}
	t.Logf("%d edits: the stored text of %d is the kept one, %d change after the read-back, %d are refused, the changed blocks answer for %d", cases, shared, changed, refused, byBlocks)
	if shared*2 < cases || changed*4 < cases || refused == 0 || byBlocks*5 < cases {
		t.Errorf("of %d edits %d store the kept text, %d change after the read-back, %d are refused and the changed blocks answer for %d; want half, a quarter, one and a fifth", cases, shared, changed, refused, byBlocks)
	}
}
