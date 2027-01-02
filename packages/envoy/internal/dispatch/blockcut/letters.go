package blockcut

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// letters are the letters and digits of a block's nodes, without its signs and blanks, and those of
// the values beside its text.
//
// A stretch's stored text reads as the stretch's nodes. A text elsewhere in the block that reads as the
// same nodes has the same letters, whatever signs stand around it there. So if the letters of the
// stretch stand once in the block, its text is the one at its place.
type letters struct{ text, values *seeker }

var isLetter = func() (out [256]bool) {
	for char := range out {
		sign := char < utf8.RuneSelf && (unicode.IsPunct(rune(char)) || unicode.IsSymbol(rune(char)))
		out[char] = char >= utf8.RuneSelf || !sign && char > ' ' && char < 127
	}
	return out
}()

func onlyLetters(out []byte, text string) []byte {
	for index := range len(text) {
		if isLetter[text[index]] {
			out = append(out, text[index])
		}
	}
	return out
}

func (s *search) standOnce(stretch string) bool {
	if s.letters == nil {
		var text, values []byte
		pmdoc.Walk(s.block, func(node *pmdoc.Node) bool {
			text = onlyLetters(text, node.Text)
			return true
		})
		for value := range strings.SplitSeq(s.valuesOf().text, between) {
			values = append(onlyLetters(values, value), ' ')
		}
		s.letters = &letters{&seeker{text: string(text)}, &seeker{text: string(values)}}
	}
	own := string(onlyLetters(nil, strings.ReplaceAll(stretch, leaf, "")))
	_, lone := s.letters.text.once(own)
	return lone && own != "" && !s.letters.values.holds(own)
}

func (s *search) valuesOf() *seeker {
	if s.values != nil {
		return s.values
	}
	var values []string
	var walk func(node *pmdoc.Node, inParagraph bool)
	walk = func(node *pmdoc.Node, inParagraph bool) {
		if node.Type == "text" && !inParagraph {
			values = append(values, node.Text)
		}
		for value := range node.Strings() {
			values = append(values, value)
		}
		for _, mark := range node.Marks {
			for value := range mark.Strings() {
				values = append(values, value)
			}
		}
		for _, child := range node.Children {
			walk(child, inParagraph || node.Type == "paragraph")
		}
	}
	walk(s.block, false)
	s.values = &seeker{text: strings.Join(values, between)}
	return s.values
}
