package pmdoc

// The renderer takes its writer once, when it is built, so a render with no sources makes no call
// to the recorder for each character.
type textWriter interface {
	text(r *renderer, value string, kind sourceTextKind)
	spelling(r *renderer, value string, char rune)
	lineBreak(r *renderer, prefix string)
	autolink(r *renderer, address string)
}

func newRenderer(r renderer) *renderer {
	r.writer = plainWriter{}
	if r.sources != nil {
		r.writer = sourceWriter{}
	}
	return &r
}

type plainWriter struct{}

func (plainWriter) text(r *renderer, value string, _ sourceTextKind) {
	r.b.WriteString(value)
}

func (plainWriter) spelling(r *renderer, value string, _ rune) {
	r.b.WriteString(value)
}

// lineBreak writes the line feed of a hard break and the prefix of the line it opens. It joins them
// itself: a string built by the caller and passed through the interface would escape to the heap.
func (plainWriter) lineBreak(r *renderer, prefix string) {
	r.b.WriteString("\n" + prefix)
}

func (plainWriter) autolink(r *renderer, address string) {
	r.b.WriteString("<" + address + ">")
}

type sourceWriter struct{}

func (sourceWriter) text(r *renderer, value string, kind sourceTextKind) {
	r.writeSourceText(value, kind)
}

func (sourceWriter) spelling(r *renderer, value string, char rune) {
	r.writeSourceSpelling(value, char)
}

// lineBreak records a hard break as one character, drawn by its marker and the line feed, then
// writes the line feed and the prefix of the line it opens. The marker is the last thing written,
// two spaces or a backslash: endLine, which runs between them, moves bytes only inside the line and
// writes the line's end back last.
func (sourceWriter) lineBreak(r *renderer, prefix string) {
	marker := len(`\`)
	if r.endsWith(' ') {
		marker = len("  ")
	}
	end := r.b.Len()
	r.sources.character(1, end-marker, end+1)
	r.writeSyntax("\n" + prefix)
}

func (sourceWriter) autolink(r *renderer, address string) {
	r.sources.literal(address, r.b.Len()+1, sourceVerbatim)
	r.writeSyntax("<" + address + ">")
}
