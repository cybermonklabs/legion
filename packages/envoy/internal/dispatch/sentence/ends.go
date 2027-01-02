package sentence

import (
	"regexp"
	"strings"
	"unicode/utf8"
)

// ClosingMarks are the quotation marks and brackets that can stand after the stop of a sentence and belong to it.
const ClosingMarks = "\"'\u201d\u2019)]"

// OpeningMarks are the quotation marks and brackets that can stand before the first word of a sentence.
const OpeningMarks = "\"'\u201c\u2018(["

var initialism = regexp.MustCompile(`^(?:\pL\.){2,}$`)

// Ends reports whether a sentence can end after word. It reads word alone: After goes on behind a closing mark where a
// small letter follows.
func Ends(word string) bool {
	last, _ := utf8.DecodeLastRuneInString(strings.TrimRight(word, ClosingMarks))
	return IsStop(last) && !IsInitialism(word)
}

// IsInitialism reports whether the stops of word belong to its letters, as in "U.S.".
func IsInitialism(word string) bool {
	return initialism.MatchString(strings.TrimRight(strings.TrimLeft(word, OpeningMarks), ClosingMarks+",:;"))
}

// IsStop reports whether letter is a sign that can end a sentence.
func IsStop(letter rune) bool {
	return letter == '.' || letter == '!' || letter == '?'
}
