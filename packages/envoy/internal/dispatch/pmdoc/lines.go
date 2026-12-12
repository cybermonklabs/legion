package pmdoc

// origin is where a parsed source stands in what the caller wrote: line is the number its first
// line has there, which a refusal names its line from, and server is how many bytes it opens with
// that the server wrote ahead of the caller's text (parseTableRows's header), which charge the
// write's elements nothing.
type origin struct{ line, server int }

var fromStart = origin{line: 1}

// isCodePadding reports whether char is a space or a line feed, what a code span sheds at each end.
func isCodePadding(char byte) bool { return char == ' ' || char == '\n' }

func lineStart(source []byte, position int) int {
	for position > 0 && source[position-1] != '\n' {
		position--
	}
	return position
}
