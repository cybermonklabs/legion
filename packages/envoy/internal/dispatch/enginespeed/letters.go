package main

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// letters are the letters and digits of a block's tree, without its signs and blanks, and those of
// the values beside its text.
//
// A window's stored text reads as the window's tree. A text elsewhere in the block that reads as the
// same tree has the same letters, whatever signs stand around it there. So if the window's letters
// stand once in the block, its text is the one at its place.
type letters struct{ text, values *seeker }

// isLetter says for each byte whether it belongs to a letter or a digit, or to a character beyond
// ASCII.
var isLetter = func() (out [256]bool) {
	for char := range out {
		out[char] = char >= utf8.RuneSelf || !isSign[char] && char > ' ' && char < 127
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

func lettersOf(block *pmdoc.Node) letters {
	var text, values []byte
	var walk func(node *pmdoc.Node)
	walk = func(node *pmdoc.Node) {
		text = onlyLetters(text, node.Text)
		for _, mark := range node.Marks {
			for value := range mark.Strings() {
				values = append(onlyLetters(values, value), ' ')
			}
		}
		if html, ok := node.Attrs.Core.(pmdoc.HTMLAttrs); ok {
			values = append(onlyLetters(values, html.Value.Value()), ' ')
		} else if len(node.Attrs.Block) > 0 || node.Type != "text" && node.Type != "hardbreak" && len(node.Children) == 0 {
			for _, value := range attributesOf(node) {
				values = append(onlyLetters(values, fmt.Sprint(value)), ' ')
			}
		}
		for _, child := range node.Children {
			walk(child)
		}
	}
	walk(block)
	return letters{seekerOf(string(text)), seekerOf(string(values))}
}

// holdOnce says whether the letters of a paragraph's stretch stand in the block once.
func (l letters) holdOnce(stretch string) bool {
	own := string(onlyLetters(nil, strings.ReplaceAll(stretch, leaf, "")))
	_, lone := l.text.once(own)
	return lone && own != "" && !l.values.holds(own)
}
