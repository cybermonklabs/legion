package pmdoc

import (
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"

	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/parser"
	gmtext "github.com/yuin/goldmark/text"
	"github.com/yuin/goldmark/util"
)

func TestLinkifyReadsWhatTheEngineReads(t *testing.T) {
	t.Parallel()
	for _, test := range []struct{ markdown, want string }{
		{"mail alice@example.com now", `text "mail " | text "alice@example.com" link mailto:alice@example.com | text " now"`},
		{"(bob@example.org)", `text "(" | text "bob@example.org" link mailto:bob@example.org | text ")"`},
		{"a_a_a@b.c", `text "a_a_a@b.c" link mailto:a_a_a@b.c`},
		{"a_a_a@b.c_", `text "a_a_a@b.c_"`},
		{"x@y and a@@b.c", `text "x@y and a@@b.c"`},
		{"see https://example.com/a_b and www.example.org/x", `text "see " | text "https://example.com/a_b" link https://example.com/a_b | text " and " | text "www.example.org/x" link http://www.example.org/x`},
		{"@start of a line", `text "@start of a line"`},
		{"end.@dot", `text "end.@dot"`},
		{"x;https://x.test/a_ b", `text "x;" | text "https://x.test/a" link https://x.test/a | text "_ b"`},
		{"see http\\://x.test/a_ b", `text "see " | text "http://x.test/a_" link http://x.test/a_ | text " b"`},
		{"x;https://a.test/*b* c", `text "x;" | text "https://a.test/*b" link https://a.test/*b | text "* c"`},
		{"\"www.a.test/?u=https://b.test\"", `text "\"" | text "www.a.test/?u=" link http://www.a.test/?u= | text "https://b.test" link https://b.test | text "\""`},
	} {
		doc, err := Parse(test.markdown)
		if err != nil {
			t.Fatalf("%q: %v", test.markdown, err)
		}
		if got := inlineSummary(doc.Children[0]); got != test.want {
			t.Errorf("%q:\n got %s\nwant %s", test.markdown, got, test.want)
		}
	}
}

func TestLiteralURLReadsEachOffsetAsAFreshRead(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		line string
		want map[int]int
	}{
		{"_www.a_www.a_www.ab", map[int]int{1: 0, 7: 0, 13: 6}},
		{"www.a_b.c.d www.d", map[int]int{0: 11, 12: 5}},
		{"www.x_y.z.com/q", map[int]int{0: 15}},
		{"www.a.b_c.d", map[int]int{0: 0}},
		{"https://x.test/a)\"; b", map[int]int{0: 16}},
		{"https://x.test/(a)) b", map[int]int{0: 18}},
		{"https://x.test/a&amp;&amp;) b", map[int]int{0: 16}},
		{"https://x.test/a&amp;x b", map[int]int{0: 22}},
		{"https://x.test/a.,;:!?'\"_~*)x b", map[int]int{0: 29}},
		{"https://x.test/a.,;:!?'\"_~*) b", map[int]int{0: 16}},
		{"https://x.test/a](b) https://x.test/c]x", map[int]int{0: 16, 21: 18}},
		{"HTTPS://X.TEST/Y www.", map[int]int{0: 16, 17: 0}},
	} {
		line := []byte(test.line)
		shared := &literalDomains{from: -1, end: -1}
		for offset := range len(line) {
			if !literalURLPrefix(line[offset:]) {
				continue
			}
			shared.base = offset
			got, _ := literalURL(line[offset:], shared)
			fresh, _ := literalURL(line[offset:], &literalDomains{from: -1, end: -1, base: offset})
			if got != fresh {
				t.Errorf("%q at %d: %d with the line's record, %d read fresh", test.line, offset, got, fresh)
			}
			if want, ok := test.want[offset]; ok && got != want {
				t.Errorf("%q at %d: length %d, want %d", test.line, offset, got, want)
			}
		}
	}
}

var addressLinePieces = []string{
	"a", "ß", "é", "h", "w", "ww", "www", "www.", "WWW.", "http", "http:", "HTTPS:", "https://", "http://", "x.test", "a@b.c", "@", "@b.c", "a.b", "://", "/", "//",
	":", ".", "-", "_", "+", " ", " ", "  ", "\t", "\u00a0", "(", ")", "[", "]", "<", ">", "{", "}", "\"", "'", "`", "*", "~", "|", "&", "&amp;", "&colon;", "&#64;", "&#119;",
	"\\", "\\:", "\\/", "\\@", "\\.", "\\_", "\ufeff", "1", "\n", "  \n",
}

func addressLines(t *testing.T) []string {
	t.Helper()
	var lines []string
	for _, address := range []string{"https://x.test/a", "HTTP://x.test", "www.x.test", "a.b@x.test", "_a@x.test"} {
		lines = append(lines, address, "see "+address, address+" and "+address, address+"  ", "| "+address+" | b |", "é"+address+"é", "a\\"+address, strings.Replace(address, ":", "\\:", 1), strings.Replace(address, "/", "\\/", 1), strings.Replace(address, "@", "&#64;", 1))
		for _, around := range []string{"()", "[]", "<>", "{}", `""`, "''", "``", "**", "__", "~~", "||", "“”", "«»"} {
			pair := []rune(around)
			lines = append(lines, string(pair[0])+address+string(pair[1]), "a"+string(pair[0])+address+string(pair[1])+"b "+address)
		}
	}
	for _, document := range corpusMarkdown(t) {
		lines = append(lines, strings.SplitAfter(document.markdown, "\n")...)
	}
	random := rand.New(rand.NewPCG(7366, 1))
	for range 40_000 {
		var line strings.Builder
		for range 1 + random.IntN(9) {
			line.WriteString(addressLinePieces[random.IntN(len(addressLinePieces))])
		}
		lines = append(lines, line.String())
	}
	return lines
}

func TestNoWordThatHoldsAnAddressIsPassedOver(t *testing.T) {
	t.Parallel()
	words, passed, found := 0, 0, 0
	for _, line := range addressLines(t) {
		source := []byte(line)
		var sign addressSign
		pc := parser.NewContext()
		for index := range 2 * len(source) {
			asked := min(index, 2*len(source)-1-index)
			if c := source[asked]; asked > 0 && !util.IsPunct(c) && !util.IsSpace(c) {
				continue
			}
			words++
			if sign.inWordAt(source, asked, len(source)) {
				continue
			}
			passed++
			for at := asked; at < len(source) && (at == asked || !util.IsSpace(source[at])); at++ {
				if length, _, _ := literalAddress(source[at:], ' ', pc, at); length != 0 {
					t.Fatalf("the word at %d of %q is passed over and holds the address %q", asked, line, line[at:at+length])
				}
			}
		}
		for at := range source {
			if length, _, _ := literalAddress(source[at:], ' ', pc, at); length != 0 {
				found++
				break
			}
		}
	}
	if found < 1_000 || 2*passed < words {
		t.Errorf("%d lines hold an address and %d of %d words are passed over, want at least 1000 lines and half the words", found, passed, words)
	}
	for _, line := range []string{"no address: none at all, http or www", "a word before www.x.test", "12:30"} {
		var sign addressSign
		if sign.inWordAt([]byte(line), 0, len(line)) {
			t.Errorf("the first word of %q is read for an address", line)
		}
	}
}

func TestNoRunThatHoldsAnAddressIsPassedOver(t *testing.T) {
	t.Parallel()
	random := rand.New(rand.NewPCG(7366, 2))
	passed, found := 0, 0
	for _, line := range addressLines(t) {
		source, cut := []byte(line), 0
		for index := 1; index < len(source); index++ {
			if util.IsPunct(source[index]) && source[index-1] != '\\' && random.IntN(3) == 0 {
				cut = index
				break
			}
		}
		run := []ast.Node{ast.NewTextSegment(gmtext.NewSegment(0, cut)), ast.NewTextSegment(gmtext.NewSegment(cut, len(source)))}
		value, _ := runText(run, source, true)
		links := len(findURLs(value)) + len(findEmails(nil, value, 0, len(value)))
		if mayHoldAddress(source[:cut]) || mayHoldAddress(source[cut:]) {
			found += min(links, 1)
			continue
		}
		passed++
		if links != 0 {
			t.Fatalf("the run %q, cut at %d, is passed over and its text %q holds %d addresses", line, cut, value, links)
		}
	}
	if found < 1_000 || passed < 1_000 {
		t.Errorf("%d runs hold an address and %d are passed over, want at least 1000 of each", found, passed)
	}
	for _, raw := range []string{"no address: none at all", "a w ww", "12:30"} {
		if mayHoldAddress([]byte(raw)) {
			t.Errorf("the run %q is read for addresses", raw)
		}
	}
}

func inlineSummary(paragraph *Node) string {
	var parts []string
	for _, node := range paragraph.Children {
		part := fmt.Sprintf("%s %q", node.Type, node.Text)
		for _, mark := range node.Marks {
			if mark.Type == "link" {
				part += " link " + attrsOf[LinkAttrs](mark.Attrs.Core).Href.Value()
			}
		}
		parts = append(parts, part)
	}
	return strings.Join(parts, " | ")
}
