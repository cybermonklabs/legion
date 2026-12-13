package plain

import "strings"

// ByteOrderMark is U+FEFF, which a reader of a whole text drops where the text starts with it, as
// the browser's reader does (micromark's preprocess): one, before the text's first line. A second
// after it, and one anywhere else, is text.
const ByteOrderMark = "\ufeff"

// WithoutLeadingMark is text without the one byte order mark it may start with, and mark, how many
// bytes that dropped: 3, or 0 where text does not start with it. It reads text's first bytes alone
// and answers a slice of text, so a text without the mark costs nothing.
func WithoutLeadingMark(text string) (rest string, mark int) {
	rest, found := strings.CutPrefix(text, ByteOrderMark)
	if found {
		mark = len(ByteOrderMark)
	}
	return rest, mark
}
