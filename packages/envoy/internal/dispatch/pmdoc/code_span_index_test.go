package pmdoc

import (
	"encoding/json"
	"math/rand/v2"
	"regexp"
	"strings"
	"testing"
)

// codeSpanGen writes one generated document: random inline fragments, and the constructs a
// context places, whose kinds and ranges it keeps. It counts the two kinds of run it writes on
// purpose: two backtick runs written next to each other, which the parser reads as one
// (touching), and an escaped backtick beside a run (escaped).
type codeSpanGen struct {
	rng                 *rand.Rand
	text                strings.Builder
	constructs          []codeSpanConstruct
	touching, escaped   int
	lastRun, lastEscape bool
}

// codeSpanConstruct is a construct a generated document holds, by kind, and its range.
type codeSpanConstruct struct {
	kind     string
	from, to int
}

// codeSpanTokens are the pieces a fragment is drawn from: backtick runs of several lengths,
// escaped backticks, text, delimiters, brackets, an autolink and inline HTML holding backticks.
var codeSpanTokens = []string{"`", "`", "``", "``", "```", "````", "a", "b ", " ", "\\`", "\\", "*", "_", "[", "]", "(u)",
	"<b>", "</b>", "<http://x.test/``y>", "<i title=\"`\">", "&#96;"}

func (g *codeSpanGen) write(piece string) {
	run := strings.Trim(piece, "`") == ""
	escape := piece == "\\`"
	switch {
	case run && g.lastRun:
		g.touching++
	case run && g.lastEscape, escape && g.lastRun:
		g.escaped++
	}
	g.lastRun, g.lastEscape = run, escape
	g.text.WriteString(piece)
}

// fragment writes a random inline fragment, with line feeds where lineFeeds allows them.
func (g *codeSpanGen) fragment(lineFeeds bool) {
	for range 2 + g.rng.IntN(14) {
		if lineFeeds && g.rng.IntN(9) == 0 {
			g.write("\n")
			continue
		}
		g.write(codeSpanTokens[g.rng.IntN(len(codeSpanTokens))])
	}
}

// codeSpanConstructKinds are the constructs construct writes, each holding backtick runs:
// goldmark's code-span parser reads the paragraph's text before the autolink, raw HTML and link
// parsers take it, so a span opened before one can close inside it.
var codeSpanConstructKinds = []string{"an autolink", "raw HTML", "a link destination", "a link title"}

// construct writes one of codeSpanConstructKinds and keeps its kind and range.
func (g *codeSpanGen) construct() {
	start := g.text.Len()
	run := strings.Repeat("`", 1+g.rng.IntN(3))
	kind := codeSpanConstructKinds[g.rng.IntN(len(codeSpanConstructKinds))]
	switch kind {
	case "an autolink":
		g.write("<http://a.test/" + run + "x" + run + ">")
	case "raw HTML":
		g.write("<span title=\"" + run + "x\">")
	case "a link destination":
		g.write("[x](/u" + run + "x)")
	default:
		g.write("[x](/u \"" + run + "x\")")
	}
	g.constructs = append(g.constructs, codeSpanConstruct{kind: kind, from: start, to: g.text.Len()})
}

// codeSpanContexts are the places a generated inline fragment stands in a generated document,
// each a context where goldmark reads code spans. inline says the context must reach matched,
// unmatched, touching and escaped runs; constructs says it places constructs before an opener
// (before) or after one (after), whose cases it must reach instead.
var codeSpanContexts = []struct {
	name       string
	inline     bool
	constructs string
	write      func(g *codeSpanGen)
}{
	{"a paragraph", true, "", func(g *codeSpanGen) { g.fragment(true) }},
	{"several paragraphs", true, "", func(g *codeSpanGen) {
		g.fragment(true)
		g.write("\n\n")
		g.fragment(true)
		g.write("\n\n")
		g.fragment(true)
	}},
	{"an image's alt text", true, "", func(g *codeSpanGen) {
		g.write("![")
		g.fragment(true)
		g.write("](u) ")
		g.fragment(true)
	}},
	{"nested emphasis", true, "", func(g *codeSpanGen) {
		g.write("*")
		g.fragment(true)
		g.write(" **")
		g.fragment(true)
		g.write("** ")
		g.fragment(true)
		g.write("*")
	}},
	{"soft and hard breaks", true, "", func(g *codeSpanGen) {
		for _, br := range []string{"\n", "  \n", "\\\n", ""} {
			g.fragment(true)
			g.write(br)
		}
	}},
	{"link text", true, "", func(g *codeSpanGen) {
		g.write("[")
		g.fragment(true)
		g.write("](u) ")
		g.fragment(true)
	}},
	{"table cells", true, "", func(g *codeSpanGen) {
		g.write("| a | b |\n| --- | --- |\n")
		for range 2 {
			g.write("| ")
			g.fragment(false)
			g.write(" | ")
			g.fragment(false)
			g.write(" |\n")
		}
	}},
	{"headings", true, "", func(g *codeSpanGen) {
		g.write("# ")
		g.fragment(false)
		g.write("\n\n")
		g.fragment(true)
	}},
	{"list items", true, "", func(g *codeSpanGen) {
		g.write("- ")
		g.fragment(true)
		g.write("\n- ")
		g.fragment(true)
		g.write("\n\n  ")
		g.fragment(true)
	}},
	{"container prefixes", true, "", func(g *codeSpanGen) {
		g.write("> ")
		g.fragment(false)
		g.write("\n> ")
		g.fragment(false)
		g.write("\n>\n> - ")
		g.fragment(false)
		g.write("\n>   ")
		g.fragment(false)
	}},
	{"link reference definitions", false, "before", func(g *codeSpanGen) {
		start := g.text.Len()
		run := strings.Repeat("`", 1+g.rng.IntN(3))
		g.write("[ref]: /u" + run + " \"" + run + "\"")
		g.constructs = append(g.constructs, codeSpanConstruct{kind: "a link reference definition", from: start, to: g.text.Len()})
		g.write("\n\n" + run + "a ")
		g.fragment(true)
		g.write(" [ref] ")
		g.fragment(true)
	}},
	{"autolinks, raw HTML and link destinations and titles on their own", false, "before", func(g *codeSpanGen) {
		g.construct()
		g.write(" ")
		g.write(strings.Repeat("`", 1+g.rng.IntN(3)) + "a ")
		g.fragment(true)
	}},
	{"autolinks, raw HTML and link destinations and titles after an opener", false, "after", func(g *codeSpanGen) {
		g.write(strings.Repeat("`", 1+g.rng.IntN(3)) + "a ")
		g.fragment(false)
		g.construct()
		g.fragment(true)
	}},
}

var blockIDsInJSON = regexp.MustCompile(`"blockId":"[^"]*"`)

// codeSpanReadings is what every reader this package exports answers for markdown: Parse,
// ParseWritten over no live document, the display read in the latest and the version mode, and
// the version read's block places, each tree with its minted block ids left out, and each refusal.
func codeSpanReadings(markdown string) string {
	tree := func(doc *Node, err error) string {
		if err != nil {
			return "refused: " + err.Error()
		}
		encoded, err := doc.JSON()
		if err != nil {
			return "unencodable: " + err.Error()
		}
		return blockIDsInJSON.ReplaceAllString(string(encoded), `"blockId":""`)
	}
	var readings []string
	readings = append(readings, tree(Parse(markdown)))
	written, _, err := ParseWritten(markdown, nil)
	readings = append(readings, tree(written, err))
	for _, mode := range []DisplayMode{DisplayLatest, DisplayVersion} {
		readings = append(readings, tree(ReadForDisplay(markdown, mode), nil))
	}
	if read, err := ReadVersion(markdown); err != nil {
		readings = append(readings, "refused: "+err.Error())
	} else {
		places, _ := json.Marshal(read.Blocks)
		readings = append(readings, string(places))
	}
	return strings.Join(readings, "\n")
}

// The indexed code-span parser changes no reading of any text: every reader this package exports
// answers each generated document, in each context goldmark reads code spans in, as it answers it
// with goldmark's own code-span parser in the indexed one's place. The generator must reach the
// cases the index decides, or the comparison would not test them: in an inline context, openers
// that a run of their length follows and openers that none follows, touching runs and escaped
// backticks beside a run; for each kind of construct before an opener, a run inside the construct
// and an opener of that length after it; for each kind after an opener, an opener whose closer
// lies inside the construct and one whose run has no closer.
func TestTheIndexedCodeSpanParserChangesNoReading(t *testing.T) {
	// Not parallel: it switches the package's code-span parser while it reads.
	rng := rand.New(rand.NewPCG(3829, 0x9324))
	for _, context := range codeSpanContexts {
		var matched, unmatched, touching, escaped int
		before, closedInside, unclosed := map[string]int{}, map[string]int{}, map[string]int{}
		kinds := map[string]bool{}
		for sample := range 1500 {
			g := &codeSpanGen{rng: rng}
			context.write(g)
			markdown := g.text.String()
			touching, escaped = touching+g.touching, escaped+g.escaped
			for _, construct := range g.constructs {
				kinds[construct.kind] = true
			}
			codeSpanOpened = func(opener, closer int) {
				if closer < 0 {
					unmatched++
				} else {
					matched++
				}
				length := len(markdown[opener:]) - len(strings.TrimLeft(markdown[opener:], "`"))
				for _, construct := range g.constructs {
					inside := markdown[construct.from:construct.to]
					switch {
					case opener >= construct.to && holdsRunOf(inside, length):
						before[construct.kind]++
					case opener < construct.from && closer >= construct.from && closer < construct.to:
						closedInside[construct.kind]++
					case opener < construct.from && closer < 0:
						unclosed[construct.kind]++
					}
				}
			}
			_, _ = Parse(markdown)
			codeSpanOpened = nil
			indexed := codeSpanReadings(markdown)
			nativeCodeSpans.Store(true)
			native := codeSpanReadings(markdown)
			nativeCodeSpans.Store(false)
			if indexed != native {
				t.Fatalf("%s, sample %d %q reads otherwise with the indexed code-span parser:\nindexed: %s\nnative:  %s", context.name, sample, markdown, indexed, native)
			}
		}
		t.Logf("%s: openers %d matched, %d unmatched; %d touching runs, %d escaped beside a run; after a construct %v, closed inside one %v, unclosed before one %v",
			context.name, matched, unmatched, touching, escaped, before, closedInside, unclosed)
		if context.inline && (matched == 0 || unmatched == 0 || touching == 0 || escaped == 0) {
			t.Errorf("%s reached %d matched, %d unmatched, %d touching and %d escaped runs, want some of each", context.name, matched, unmatched, touching, escaped)
		}
		for kind := range kinds {
			switch {
			case context.constructs == "before" && before[kind] == 0:
				t.Errorf("%s reached no opener after %s holding a run of its length", context.name, kind)
			case context.constructs == "after" && (closedInside[kind] == 0 || unclosed[kind] == 0):
				t.Errorf("%s reached %d openers closed inside %s and %d unclosed before one, want some of each", context.name, closedInside[kind], kind, unclosed[kind])
			}
		}
		if !context.inline && len(kinds) == 0 {
			t.Errorf("%s placed no construct", context.name)
		}
	}
}

// holdsRunOf reports whether text holds a maximal backtick run of exactly length backticks.
func holdsRunOf(text string, length int) bool {
	for at := 0; at < len(text); {
		if text[at] != '`' {
			at++
			continue
		}
		start := at
		for at < len(text) && text[at] == '`' {
			at++
		}
		if at-start == length {
			return true
		}
	}
	return false
}

// The indexed code-span parser reads each block's lines a bounded number of times, where
// goldmark's own parser reads the rest of the block from each unmatched opener: a paragraph of
// unmatched backtick runs of every length 1 to k is about k*k/2 bytes, and goldmark reads about k
// times that. Each rung doubles the paragraph; the indexed parser reads at most three times its
// bytes on each, and goldmark's, the control, reads more than that at the largest.
func TestTheIndexedCodeSpanParserReadsEachBlockInLinearBytes(t *testing.T) {
	// Not parallel: it counts through package hooks.
	var scanned int
	codeSpanScanned = func(bytes int) { scanned += bytes }
	defer func() { codeSpanScanned = nil }()
	read := func(markdown string, native bool) int {
		scanned = 0
		nativeCodeSpans.Store(native)
		defer nativeCodeSpans.Store(false)
		if _, err := Parse(markdown); err != nil {
			t.Fatalf("parse %d bytes of unmatched runs: %v", len(markdown), err)
		}
		return scanned
	}
	var nativeLast, sizeLast int
	for _, k := range []int{64, 91, 128, 181, 256, 362} {
		var paragraph strings.Builder
		for length := 1; length <= k; length++ {
			paragraph.WriteString(strings.Repeat("`", length))
			paragraph.WriteString("a ")
		}
		markdown := paragraph.String()
		indexed := read(markdown, false)
		nativeLast, sizeLast = read(markdown, true), len(markdown)
		t.Logf("k=%d: %d bytes, indexed read %d, goldmark read %d", k, len(markdown), indexed, nativeLast)
		if indexed > 3*len(markdown) {
			t.Errorf("k=%d: the indexed parser read %d bytes of a %d-byte paragraph, want at most %d", k, indexed, len(markdown), 3*len(markdown))
		}
	}
	if nativeLast <= 3*sizeLast {
		t.Errorf("the control, goldmark's parser, read %d bytes of a %d-byte paragraph, within the bound the test holds the indexed one to", nativeLast, sizeLast)
	}
}
