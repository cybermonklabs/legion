package pmdoc

import (
	"math/rand/v2"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestNoPlainByteHasAnEscapeRule(t *testing.T) {
	t.Parallel()
	ruled := 0
	for char := range byte(utf8.RuneSelf) {
		hasRule := false
		for _, before := range []string{"", "]", "1", "http", "www"} {
			for _, after := range []string{"", " ", "*", "a>", "amp;", "//x.test", "x.test"} {
				value := before + string(rune(char)) + after
				context := escapeContext{
					scan: newForwardScan(value), tableCell: true, schemeColons: true, wwwDots: true, ats: true,
					label: labelBracketsEscaped, beforeLabel: true, delimiters: delimitersAll, heading: true,
				}
				hasRule = hasRule || needsInlineEscape(value, len(before), rune(char), &context)
			}
		}
		if !hasRule {
			continue
		}
		ruled++
		if plainBytes[char] {
			t.Errorf("needsInlineEscape escapes %q, and plainBytes holds it", char)
		}
	}
	if ruled < 23 {
		t.Errorf("needsInlineEscape escapes %d of the ASCII characters, want at least 23", ruled)
	}
}

func freeDelimiterRunsByByte(text string, delimiter byte) int {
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
		if !isASCIIAlphaNumeric(before) && !isASCIIAlphaNumeric(after) && (!isLineWhitespace(before) || !isLineWhitespace(after)) {
			runs++
		}
		start = end - 1
	}
	return runs
}

func addressSyntaxByByte(text string) (colons, dots, ats bool) {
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

func wholeLinkLabel(text string) string {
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

func linkLabelBrackets(brackets string) labelBrackets {
	if bracketsBalance(brackets, false) {
		return labelBracketsWritten
	}
	if bracketsBalance(brackets, true) {
		return labelBracketsParagraph
	}
	return labelBracketsEscaped
}

func bracketsBalance(value string, paragraphRule bool) bool {
	depth := 0
	for offset := 0; offset < len(value); offset++ {
		switch value[offset] {
		case '[':
			depth++
		case paragraphEscapedBracket:
			if !paragraphRule {
				depth++
			}
		case ']':
			depth--
			if depth < 0 {
				return false
			}
		}
	}
	return depth == 0
}

func labelByWalk(nodes []*Node, link Mark) string {
	var label strings.Builder
	for _, node := range nodes {
		marks := visibleMarks(node.Marks)
		if node.Type != "text" || len(marks) == 0 || !sameMark(marks[0], link) {
			break
		}
		if !HasMark(node, "inlineCode") {
			label.WriteString(wholeLinkLabel(node.Text))
		}
	}
	return label.String()
}

func destinationByByte(href string, escapePipes bool, ampersand string) string {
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

func TestTheRenderersScansAnswerAsAReadingOfEachByte(t *testing.T) {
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
			got, want := freeDelimiterRuns(text, delimiter), freeDelimiterRunsByByte(text, delimiter)
			if got != want {
				t.Fatalf("freeDelimiterRuns(%q, %q) = %d, want %d", text, delimiter, got, want)
			}
			seen["free runs"] += want
		}
		colons, dots, ats := writesAddressSyntax([]*Node{typedText(text)})
		wantColons, wantDots, wantAts := addressSyntaxByByte(text)
		if colons != wantColons || dots != wantDots || ats != wantAts {
			t.Fatalf("writesAddressSyntax(%q) = %t, %t, %t, want %t, %t, %t", text, colons, dots, ats, wantColons, wantDots, wantAts)
		}
		if wantColons || wantDots {
			seen["addresses"]++
		}
		link := typedLink(text, "https://x.test")
		got, want := (&linkLabels{nodes: []*Node{link}}).bracketsFrom(0, link.Marks[0]), linkLabelBrackets(wholeLinkLabel(text))
		if got != want {
			t.Fatalf("the brackets of the label %q are %d, want %d", text, got, want)
		}
		if want != labelBracketsWritten {
			seen["escaped brackets"]++
		}
		for _, escapePipes := range []bool{false, true} {
			got, want := escapeDestination(text, escapePipes, "&amp;"), destinationByByte(text, escapePipes, "&amp;")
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

func TestEachLinksBracketsAreThoseOfAWalkOverItsLabel(t *testing.T) {
	t.Parallel()
	random := rand.New(rand.NewPCG(7430, 79))
	pieces := []string{"a", "[", "]", "[]", "][", "[x](y)", "x", "\x00", " "}
	links := []Mark{typedLink("", "https://a.test").Marks[0], typedLink("", "https://b.test").Marks[0], typedLink("", "https://c.test").Marks[0]}
	seen := map[labelBrackets]int{}
	for range 20_000 {
		nodes := make([]*Node, 1+random.IntN(8))
		for at := range nodes {
			if random.IntN(12) == 0 {
				nodes[at] = &Node{Type: "hardbreak"}
				continue
			}
			nodes[at] = typedText(pieces[random.IntN(len(pieces))] + pieces[random.IntN(len(pieces))])
			for _, mark := range append([]Mark{{Type: "strong"}, {Type: "inlineCode"}}, links...) {
				if random.IntN(3) == 0 || mark.Type == "link" && random.IntN(2) == 0 {
					nodes[at].Marks = append(nodes[at].Marks, mark)
				}
			}
		}
		labels := &linkLabels{nodes: nodes}
		for index := range nodes {
			for _, link := range links {
				got, want := labels.bracketsFrom(index, link), linkLabelBrackets(labelByWalk(nodes[index:], link))
				if got != want {
					t.Fatalf("the brackets of %v from text %d are %d, want %d", link, index, got, want)
				}
				seen[want]++
			}
		}
	}
	for _, kind := range []labelBrackets{labelBracketsWritten, labelBracketsParagraph, labelBracketsEscaped} {
		if seen[kind] < 2_000 {
			t.Errorf("the draws hold %d labels of kind %d, want at least 2,000", seen[kind], kind)
		}
	}
}

func TestEachCodeTextsFenceIsThatOfTheJoinedCode(t *testing.T) {
	t.Parallel()
	random := rand.New(rand.NewPCG(7430, 80))
	pieces := []string{"", "", "a", "`", "``", " ", "\n", "a`", "`a", " a", "a ", "\u00a0"}
	type answer struct{ padded, joined, split bool }
	seen := map[answer]int{}
	for range 20_000 {
		nodes := make([]*Node, 1+random.IntN(6))
		for at := range nodes {
			switch random.IntN(12) {
			case 0:
				nodes[at] = &Node{Type: "hardbreak"}
			case 1:
				nodes[at] = typedText("`")
			default:
				nodes[at] = typedText(pieces[random.IntN(len(pieces))]+pieces[random.IntN(len(pieces))], Mark{Type: "inlineCode"})
			}
		}
		codes, split := &codeContents{nodes: nodes}, false
		for index, node := range nodes {
			if !isCodeText(node) {
				continue
			}
			ownFence, ownPadded := codeFenceByJoining(nodes[index : index+1])
			fence, padded := codeFenceByJoining(nodes[index:])
			split = split || fence != ownFence || padded != ownPadded
			if own := codes.contentFrom(index, true); own.fence() != ownFence || own.padded() != ownPadded {
				t.Fatalf("code text %d of %q alone has the fence %q, padded %t, want %q, %t", index, textsOf(nodes), own.fence(), own.padded(), ownFence, ownPadded)
			}
			if all := codes.contentFrom(index, false); all.fence() != fence || all.padded() != padded {
				t.Fatalf("code text %d of %q has the fence %q, padded %t, want %q, %t", index, textsOf(nodes), all.fence(), all.padded(), fence, padded)
			}
			seen[answer{padded: padded, joined: index+1 < len(nodes) && isCodeText(nodes[index+1]), split: split}]++
		}
		if got := splitsCodeFence(nodes); got != split {
			t.Fatalf("splitsCodeFence of %q is %t, want %t", textsOf(nodes), got, split)
		}
	}
	for _, padded := range []bool{false, true} {
		for _, split := range []bool{false, true} {
			if count := seen[answer{padded: padded, joined: true, split: split}]; count < 1_000 {
				t.Errorf("the draws hold %d joined code texts with padded %t and split %t, want at least 1,000", count, padded, split)
			}
		}
	}
}

func textsOf(nodes []*Node) []string {
	var texts []string
	for _, node := range nodes {
		texts = append(texts, node.Type+" "+node.Text)
	}
	return texts
}

func codeFenceByJoining(nodes []*Node) (fence string, padded bool) {
	var content strings.Builder
	for _, node := range nodes {
		if !isCodeText(node) {
			break
		}
		content.WriteString(node.Text)
	}
	value := content.String()
	return strings.Repeat("`", longestRun(value, '`')+1),
		strings.HasPrefix(value, "`") || strings.HasSuffix(value, "`") || CodeSpanPadded(value)
}
