package pmdoc

import (
	"math/rand/v2"
	"strings"
	"testing"
)

func frozenFreeDelimiterRuns(text string, delimiter byte) int {
	runs := 0
	for start := 0; start < len(text); start++ {
		if text[start] != delimiter {
			continue
		}
		end := start + 1
		for end < len(text) && text[end] == delimiter {
			end++
		}
		before, after := byte('!'), byte('!')
		if start > 0 {
			before = text[start-1]
		}
		if end < len(text) {
			after = text[end]
		}
		if !isASCIIAlphaNumeric(before) && !isASCIIAlphaNumeric(after) && !(isLineWhitespace(before) && isLineWhitespace(after)) {
			runs++
		}
		start = end - 1
	}
	return runs
}

func frozenWritesAddressSyntax(text string) (colons, dots, ats bool) {
	for offset := range len(text) {
		switch text[offset] {
		case ':':
			colons = colons || urlSchemeColon(text, offset)
		case '.':
			dots = dots || wwwDot(text, offset)
		case '@':
			ats = true
		}
	}
	return colons, dots, ats
}

func frozenLinkLabel(text string) string {
	var label strings.Builder
	scan := newForwardScan(text)
	for offset := 0; offset < len(text); offset++ {
		if text[offset] == '[' && linkOpener(text, offset, scan) {
			label.WriteByte(paragraphEscapedBracket)
			continue
		}
		label.WriteByte(text[offset])
	}
	return label.String()
}

func frozenEscapeDestination(href string, escapePipes bool, ampersand string) string {
	angle := strings.ContainsAny(href, " ()")
	var written strings.Builder
	if angle {
		written.WriteByte('<')
	}
	for index := range len(href) {
		char := href[index]
		switch {
		case char == '\\' && (index+1 == len(href) || isASCIIPunctuation(href[index+1]) || asciiControl(rune(href[index+1]))),
			char == '|' && escapePipes,
			char == '<' && (angle || index == 0),
			char == '>' && angle:
			written.WriteByte('\\')
		case char == '&':
			if _, _, ok := characterReferenceAt(href, index); ok {
				written.WriteString(ampersand)
				continue
			}
		case asciiControl(rune(char)):
			written.WriteString(numericEntity(rune(char)))
			continue
		}
		written.WriteByte(char)
	}
	if angle {
		written.WriteByte('>')
	}
	return written.String()
}

func TestTheRenderersScansAnswerAsTheFrozenOnesDo(t *testing.T) {
	t.Parallel()
	random := rand.New(rand.NewPCG(7430, 78))
	pieces := []string{"a", "word", "1", "é", " ", "\t", "\n", "\r", "\x00", "\x7f", "*", "**", "_", "__", "~", "[", "]", "[", "]", "[x]", "](", "[a](b)", "]:", "(", ")",
		"<", ">", "|", `\`, `\\`, "&", "&amp;", "&#9;", "http", "HTTPS", "http:", ":", "//", "www", "WwW", "www.", ".", "@", "-", "!"}
	seen := map[string]int{}
	for range 200_000 {
		var drawn strings.Builder
		for range random.IntN(9) {
			drawn.WriteString(pieces[random.IntN(len(pieces))])
		}
		text := drawn.String()
		for _, delimiter := range []byte("*_") {
			got, want := freeDelimiterRuns(text, delimiter), frozenFreeDelimiterRuns(text, delimiter)
			if got != want {
				t.Fatalf("freeDelimiterRuns(%q, %q) = %d, want %d", text, delimiter, got, want)
			}
			seen["free runs"] += want
		}
		colons, dots, ats := writesAddressSyntax([]*Node{typedText(text)})
		wantColons, wantDots, wantAts := frozenWritesAddressSyntax(text)
		if colons != wantColons || dots != wantDots || ats != wantAts {
			t.Fatalf("writesAddressSyntax(%q) = %t, %t, %t, want %t, %t, %t", text, colons, dots, ats, wantColons, wantDots, wantAts)
		}
		if wantColons || wantDots {
			seen["addresses"]++
		}
		link := typedLink(text, "https://x.test")
		got, want := linkLabelBrackets(bracketsInLinkLabel([]*Node{link}, 0, link.Marks[0])), linkLabelBrackets(frozenLinkLabel(text))
		if got != want {
			t.Fatalf("the brackets of the label %q are %d, want %d", text, got, want)
		}
		if want != labelBracketsWritten {
			seen["escaped brackets"]++
		}
		for _, escapePipes := range []bool{false, true} {
			got, want := escapeDestination(text, escapePipes, "&amp;"), frozenEscapeDestination(text, escapePipes, "&amp;")
			if got != want {
				t.Fatalf("escapeDestination(%q, %t) = %q, want %q", text, escapePipes, got, want)
			}
			if want == text {
				seen["plain destinations"]++
			}
		}
	}
	for _, kind := range []string{"free runs", "addresses", "escaped brackets", "plain destinations"} {
		if seen[kind] < 2_000 {
			t.Errorf("the draws hold %d %s, want at least 2,000", seen[kind], kind)
		}
	}
}
