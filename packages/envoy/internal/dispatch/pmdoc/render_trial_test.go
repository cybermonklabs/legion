package pmdoc

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
)

// trialGen writes generated inline runs whose backtick runs the trial map shortens: code text,
// link destinations and titles, image alt, sources and titles, inline HTML, footnote labels and
// autolink text holding runs of many lengths with gaps between them, code nodes side by side whose
// runs join, escaped backticks beside a fence, brackets whose distance the shortened fences between
// them would move across goldmark's bracket rules, and the marks and characters the writer
// respells beside, among them a bold text ending in punctuation before a letter, which only a
// later spelling writes so it reads back.
type trialGen struct {
	rng    *rand.Rand
	labels []string
}

func (g *trialGen) ticks() string {
	lengths := []int{1, 2, 3, 4, 5 + g.rng.IntN(40), 17 + g.rng.IntN(3), 60 + g.rng.IntN(20)}
	return strings.Repeat("`", lengths[g.rng.IntN(len(lengths))])
}

func (g *trialGen) piece(pieces ...string) string {
	return pieces[g.rng.IntN(len(pieces))]
}

func (g *trialGen) codeText() string {
	var text strings.Builder
	for range 1 + g.rng.IntN(4) {
		text.WriteString(g.piece("a", " ", "b c", "*", "_", "~", "|", "\\", "<i>", "\n", g.ticks(), g.ticks()))
	}
	return text.String()
}

func (g *trialGen) plainText() string {
	var text strings.Builder
	for range 1 + g.rng.IntN(4) {
		text.WriteString(g.piece("a", "b ", " ", "?", "*", "_", "~", "[", "]", "!", "<", "`", "\\", "\n", "\u0085", "é", "x.test"))
	}
	return text.String()
}

func (g *trialGen) marks() []Mark {
	var marks []Mark
	for _, kind := range []string{"strong", "emphasis", "strike_through"} {
		if g.rng.IntN(4) == 0 {
			marks = append(marks, Mark{Type: kind})
		}
	}
	if g.rng.IntN(6) == 0 {
		title := Null[string]()
		if g.rng.IntN(2) == 0 {
			title = Some("t" + g.ticks())
		}
		marks = append(marks, Mark{Type: "link", Attrs: MarkAttrs{Core: LinkAttrs{Href: Some("/u" + g.ticks() + "v"), Title: title}}})
	}
	return marks
}

func trialText(value string, marks ...Mark) *Node {
	return &Node{Type: "text", Text: value, Marks: marks}
}

func (g *trialGen) inline() []*Node {
	var nodes []*Node
	for range 1 + g.rng.IntN(8) {
		switch g.rng.IntN(12) {
		case 0, 1, 2:
			marks := append(g.marks(), Mark{Type: "inlineCode"})
			for range 1 + g.rng.IntN(3) {
				if g.rng.IntN(3) == 0 {
					marks = append(g.marks(), Mark{Type: "inlineCode"})
				}
				nodes = append(nodes, trialText(g.codeText(), marks...))
			}
		case 3, 4:
			nodes = append(nodes, trialText(g.plainText(), g.marks()...))
		case 5:
			url := "http://x.test/" + g.ticks() + "y"
			nodes = append(nodes, trialText(url, Mark{Type: "link", Attrs: MarkAttrs{Core: LinkAttrs{Href: Some(url)}}}))
		case 6:
			nodes = append(nodes, &Node{Type: "image", Attrs: Attrs{Core: ImageAttrs{
				Src:   Some("/i" + g.ticks() + ".png"),
				Alt:   Some(g.piece("", "a", "a "+g.ticks()+" b", g.ticks()+"x"+g.ticks(), "x"+g.ticks())),
				Title: Some(g.piece("", "t"+g.ticks())),
			}}})
		case 7:
			value := g.piece("<span title=\""+g.ticks()+"\">", "</span>", "<!-- "+g.ticks()+" -->", g.ticks()+"x", "x"+g.ticks())
			nodes = append(nodes, &Node{Type: "html", Attrs: Attrs{Core: HTMLAttrs{Value: Some(value)}}})
		case 9:
			nodes = append(nodes, trialText("x"+g.piece("?", "!", ")"), Mark{Type: "strong"}), trialText(g.piece("y", "é", "1")))
		case 10:
			nodes = append(nodes, trialText(g.piece("[", "a [", "]")))
			for index := range 10 + g.rng.IntN(20) {
				marks := []Mark{{Type: "inlineCode"}}
				if index%2 == 0 {
					marks = append(marks, Mark{Type: "strong"})
				}
				nodes = append(nodes, trialText(g.piece("a", " ", "`"), marks...))
			}
			nodes = append(nodes, trialText(strings.Repeat("`", 20+g.rng.IntN(60)), Mark{Type: "inlineCode"}),
				trialText(g.piece("[", "]", "b ["), g.marks()...),
				trialText("c", Mark{Type: "link", Attrs: MarkAttrs{Core: LinkAttrs{Href: Some("/u"), Title: Some("t" + g.ticks())}}}))
		case 8:
			label := "n" + g.ticks()
			g.labels = append(g.labels, label)
			nodes = append(nodes, &Node{Type: "footnote_reference", Attrs: Attrs{Core: FootnoteAttrs{Label: Some(label)}}})
		default:
			nodes = append(nodes, &Node{Type: "hardbreak"})
		}
	}
	return nodes
}

// trialSkeleton holds a textblock in each container a run stands in: a paragraph, a heading, list
// items, a quote and table cells.
const trialSkeleton = "p\n\n# p\n\n- p\n- p\n\n  p\n\n> p\n> - p\n\n| p | p |\n| --- | --- |\n| p | p |\n"

func (g *trialGen) doc(t *testing.T) *Node {
	t.Helper()
	doc, err := Parse(trialSkeleton)
	if err != nil {
		t.Fatalf("parse the skeleton: %v", err)
	}
	g.labels = nil
	var fill func(node *Node)
	fill = func(node *Node) {
		if node.Type == "paragraph" || node.Type == "heading" {
			node.Children = g.inline()
			return
		}
		for _, child := range node.Children {
			fill(child)
		}
	}
	fill(doc)
	for _, label := range g.labels {
		doc.Children = append(doc.Children, &Node{Type: "footnote_definition", Attrs: Attrs{Core: FootnoteAttrs{Label: Some(label)}},
			Children: []*Node{{Type: "paragraph", Children: []*Node{trialText("d")}}}})
	}
	sortNodeMarks(doc)
	return doc
}

func renderIn(mode trialMode, doc *Node) (string, error) {
	runTrials = mode
	defer func() { runTrials = trialsAsNeeded }()
	return Render(doc)
}

// A run searched in trials keeps the writing the search at true lengths keeps, byte for byte, in
// every container a run stands in, where its map shortens lengths, where its writings join runs
// into a length the map lacks and it is searched again, where a writing pins a length to keep how
// far apart two brackets stand, and where the map is the identity. The generator must reach maps
// that shorten a length, trials searched again, lengths pinned and trials read back, or the
// comparison would not test them.
func TestATrialSearchKeepsTheWritingTheTrueSearchKeeps(t *testing.T) {
	// Not parallel: it switches the package's search mode.
	g := &trialGen{rng: rand.New(rand.NewPCG(3829, 0x2406))}
	var searched, shortened, missed, pinned, respelled int
	trialSearched = func(trial *runTrial, kept keptWriting) {
		searched++
		if trial.shortened > 0 || !slices.Equal(trial.lengths, trial.trial) {
			shortened++
			if kept.spelling != (runSpelling{}) || kept.segments != nil {
				respelled++
			}
		}
		if len(trial.missed) > 0 {
			missed++
		}
		if trial.repinned {
			pinned++
		}
	}
	var readBack int
	defer func() { trialSearched, readBackObserver = nil, nil }()
	for sample := range 1000 {
		doc := g.doc(t)
		want, wantErr := renderIn(trialsNever, doc)
		for _, mode := range []trialMode{trialsAlways, trialsAsNeeded} {
			readBackObserver = func(string, inlineReader) {
				if mode == trialsAlways {
					readBack++
				}
			}
			got, err := renderIn(mode, doc)
			if got != want || (err == nil) != (wantErr == nil) {
				encoded, _ := doc.JSON()
				t.Fatalf("sample %d in mode %d writes\n%q (%v), the search at true lengths\n%q (%v)\ntree %s", sample, mode, got, err, want, wantErr, encoded)
			}
		}
	}
	t.Logf("%d trial searches, %d under a map that shortens a length, %d of them keeping a writing other than the first; %d searched again for a length missed and %d for one pinned; %d trials read back", searched, shortened, respelled, missed, pinned, readBack)
	if shortened == 0 || respelled == 0 || missed == 0 || pinned == 0 || readBack == 0 {
		t.Errorf("the generator reached %d trials under a map that shortens a length, %d of them respelled, %d searched again for a length missed, %d for one pinned and %d read back, want some of each", shortened, respelled, missed, pinned, readBack)
	}
}

// denseCodeTree is spans code spans of one letter, alternately bold, before a code text holding a
// backtick run of every length 1 to k.
func denseCodeTree(spans, k int) *Node {
	doc := codeSpanWorkTree(spans+1, 1, false, false)
	paragraph := doc.Children[0]
	var last strings.Builder
	for length := 1; length <= k; length++ {
		last.WriteString("x" + strings.Repeat("`", length))
	}
	last.WriteString("x")
	paragraph.Children[len(paragraph.Children)-1].Text = last.String()
	return doc
}

// Two families whose writings at true lengths size every fence by the last span and so are about
// N times its runs long are written as the search at true lengths writes them, and no trial the
// search reads back is longer than the run's text plus 64 bytes a span: N code spans before one
// of B backticks, with and without the leading span of spaces that makes a later writing the one
// kept, and N code spans before a code text holding a run of every length 1 to k, whose runs
// stand inside that text and constrain only its own fence. The search at true lengths, the
// control, reads back a writing longer than that.
func TestTheCodeSpanFamilyIsWrittenAsTheTrueSearchWritesIt(t *testing.T) {
	// Not parallel: it switches the package's search mode and reads its writings.
	var longest int
	readBackObserver = func(markdown string, _ inlineReader) { longest = max(longest, len(markdown)) }
	defer func() { readBackObserver = nil }()
	type shape struct {
		name          string
		doc           *Node
		bound         int
		checksControl bool
	}
	var shapes []shape
	for _, spans := range []int{5, 20, 40} {
		for _, tail := range []int{100, 2_000} {
			for _, leading := range []bool{false, true} {
				shapes = append(shapes, shape{
					name:          fmt.Sprintf("%d spans before %d backticks, leading spaces %t", spans, tail, leading),
					doc:           codeSpanWorkTree(spans, tail, true, leading),
					bound:         tail + 64*spans,
					checksControl: spans == 40 && tail == 2_000,
				})
			}
		}
	}
	for _, spans := range []int{20, 100, 400} {
		k := spans / 4
		shapes = append(shapes, shape{
			name:          fmt.Sprintf("%d spans before a code text of every run 1 to %d", spans, k),
			doc:           denseCodeTree(spans, k),
			bound:         k*(k+3)/2 + 64*spans,
			checksControl: spans == 400,
		})
	}
	for _, shape := range shapes {
		longest = 0
		want, wantErr := renderIn(trialsNever, shape.doc)
		control := longest
		longest = 0
		got, err := renderIn(trialsAsNeeded, shape.doc)
		if got != want || (err == nil) != (wantErr == nil) {
			t.Fatalf("%s: wrote %d bytes (%v), the search at true lengths %d (%v)", shape.name, len(got), err, len(want), wantErr)
		}
		if longest > shape.bound {
			t.Errorf("%s: a trial read back is %d bytes, want at most %d", shape.name, longest, shape.bound)
		}
		if shape.checksControl && control <= shape.bound {
			t.Errorf("%s: the control read back at most %d bytes, within the bound %d", shape.name, control, shape.bound)
		}
	}
}
