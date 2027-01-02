import os
D=os.environ['TMPDIR']+'/x5/packages/envoy/internal/dispatch/'
def ed(p,*reps):
    s=open(D+p).read()
    for a,b,*n in reps:
        n=n[0] if n else 1; c=s.count(a)
        assert c==n,(p,a[:100],c)
        s=s.replace(a,b)
    open(D+p,'w').write(s)
ed('text/mentions/runes.go',
('''func HeadRefs(value string, limit int, ellipsis string, origins text.Origins) string {
	keep := max(''','''func HeadRefs(value string, limit int, ellipsis string, origins text.Origins) string {
	window, over := headWindowOf(value, limit, ellipsis)
	if !over {
		return value
	}
	return keptHead(window, ellipsis, origins) + ellipsis
}

// headWindow is what the head of a text is cut from: the text's first runes, whether the text runs
// past them, where the cut by length falls, and where a head's text starts.
type headWindow struct {
	text       string
	truncated  bool
	cut, floor int
}

// headWindowOf is the window of value that HeadRefs cuts at limit, or false where value fits it.
func headWindowOf(value string, limit int, ellipsis string) (headWindow, bool) {
	keep := max('''),
('''	if !over {
		return value
	}
	_, mark := text.WithoutLeadingMark(value)
	return keptHead(value[:window], window < len(value), cut, mark, ellipsis, origins) + ellipsis
}
''','''	if !over {
		return headWindow{}, false
	}
	_, mark := text.WithoutLeadingMark(value)
	return headWindow{text: value[:window], truncated: window < len(value), cut: cut, floor: mark}, true
}
'''),
('func headOf(window string, truncated bool, cut, floor int, ellipsis string, origins text.Origins) string {\n\twritten := cutReferences(window, origins)\n',
 'func headOf(marks markReader, window string, truncated bool, cut, floor int, ellipsis string, origins text.Origins) string {\n\twritten := cutReferences(marks, window, origins)\n'),
('	spans := windowSpans(window, truncated)\n	if end := headEnd(window,','	spans := windowSpans(marks, window, truncated)\n	if end := headEnd(marks, window,'),
('	return closeCut(window, written, spans, cut, floor, origins)\n','	return closeCut(marks, window, written, spans, cut, floor, origins)\n'),
('func headEnd(window string,','func headEnd(marks markReader, window string,'),
('read := cutReferences(window[:head]+ellipsis, origins)','read := cutReferences(marks, window[:head]+ellipsis, origins)'),
('func closeCut(window string,','func closeCut(marks markReader, window string,'),
('closed := closeLink(window,','closed := closeLink(marks, window,'),
('func closeLink(window string,','func closeLink(marks markReader, window string,'),
('range LinkRanges(window) {','range marks.links(window) {'),
('head := headOf(window[:link.Words],','head := headOf(marks, window[:link.Words],'),
('slices.ContainsFunc(LinkRanges(head),','slices.ContainsFunc(marks.links(head),'),
('func windowSpans(window string,','func windowSpans(marks markReader, window string,'),
('slices.DeleteFunc(text.CodeRanges(read),','slices.DeleteFunc(marks.code(read),'),
('func cutReferences(body string,','func cutReferences(marks markReader, body string,'),
('	links := LinkRanges(body)\n','	links := marks.links(body)\n'),
('type cutReference struct {','''// markReader is where a cut reads code and links: in the text that it is given, in offsets of that
// text.
type markReader interface {
	code(body string) []text.CodeRange
	links(body string) []text.LinkRange
}

// goMarks reads them with the server's Go code.
type goMarks struct{}

func (goMarks) code(body string) []text.CodeRange { return text.CodeRanges(body) }

func (goMarks) links(body string) []text.LinkRange { return LinkRanges(body) }

type cutReference struct {'''))
ed('text/mentions/heads_kept.go',
('// headKey is everything headOf\'s cut of a window reads: the window,','// headKey is everything headOf\'s cut of a window reads: what reads its code and links (Marks.Name, and\n// "" for the server\'s Go code), whether the window is a piece of a text, the window,'),
('type headKey struct {\n	window     string\n	truncated  bool\n	cut, floor int\n	ellipsis   string\n	origins    string\n}\n','''type headKey struct {
	reader   string
	piece    bool
	window   headWindow
	ellipsis string
	origins  string
}
'''),
('''func keptHead(window string, truncated bool, cut, floor int, ellipsis string, origins text.Origins) string {
	key := headKey{window: window, truncated: truncated, cut: cut, floor: floor, ellipsis: ellipsis, origins: origins.Key()}
	if head, kept := keptHeads.Get(key); kept {
		afterHeadRead(len(window))
		return head
	}
	head := headOf(window, truncated, cut, floor, ellipsis, origins)
''','''func keptHead(window headWindow, ellipsis string, origins text.Origins) string {
	key := headKey{window: window, ellipsis: ellipsis, origins: origins.Key()}
	if head, kept := keptHeads.Get(key); kept {
		afterHeadRead(len(window.text))
		return head
	}
	head := headOf(goMarks{}, window.text, window.truncated, window.cut, window.floor, ellipsis, origins)
	keepHead(key, head)
	return head
}

func keepHead(key headKey, head string) {
'''),
('''	key.window, head = strings.Clone(window), strings.Clone(head)
	keptHeads.PutSize(key, head, int64(len(key.window)+len(head)+len(key.ellipsis)+len(key.origins)+keptHeadEntryBytes))
	return head
}''','''	key.window.text, head = strings.Clone(key.window.text), strings.Clone(head)
	keptHeads.PutSize(key, head, int64(len(key.reader)+len(key.window.text)+len(head)+len(key.ellipsis)+len(key.origins)+keptHeadEntryBytes))
}'''))
ed('text/mentions/heads_kept_test.go',('return headOf(window,','return headOf(goMarks{}, window,'))
open(D+'text/mentions/heads_read.go','w').write('''package mentions

import (
	"strings"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// headRounds is how many times Heads asks for Marks. One round serves a text whose cut by length
// stands, and each further one a cut that moved to where the earlier answers did not reach.
const headRounds = 3

// Cut is a text to cut to Limit runes, Ellipsis included, as HeadRefs cuts it, or as HeadRefsOfPiece
// does where it is a Piece.
type Cut struct {
	Text     string
	Limit    int
	Ellipsis string
	Piece    bool
}

// Window is a text that Heads asks about. A Piece stands inside another text.
type Window struct {
	Text  string
	Piece bool
}

// Marks is where code and links stand in a Window, in bytes of it.
type Marks struct {
	Code  []text.CodeRange
	Links []text.LinkRange
}

// MarksReader reads the Marks of windows. Read answers nil for a window that it has no answer for.
// Name tells its answers from those of another reader.
type MarksReader struct {
	Name string
	Read func(windows []Window) []*Marks
}

// Heads is the head of each of cuts, with the code and the links that reader finds. It asks reader for
// the windows of all cuts together. A text that reader has no answer for is cut by length alone.
func Heads(cuts []Cut, origins text.Origins, reader MarksReader) []string {
	heads := make([]string, len(cuts))
	var waiting []waitingCut
	for index, cut := range cuts {
		open := waitingCut{index: index}
		value, limit := cut.Text, cut.Limit
		if cut.Piece && strings.HasPrefix(value, text.ByteOrderMark) && limit >= utf8.RuneCountInString(cut.Ellipsis) {
			value, limit, open.mark = text.ByteOrderMark+value, limit+1, len(text.ByteOrderMark)
		}
		window, over := headWindowOf(value, limit, cut.Ellipsis)
		if !over {
			heads[index] = cut.Text
			continue
		}
		open.key = headKey{reader: reader.Name, piece: cut.Piece, window: window, ellipsis: cut.Ellipsis, origins: origins.Key()}
		if head, kept := keptHeads.Get(open.key); kept {
			heads[index] = open.shown(head)
			continue
		}
		waiting = append(waiting, open)
	}
	known := map[Window]*Marks{}
	for round := 0; len(waiting) > 0; round++ {
		asking := &windowsAsked{known: known}
		left := waiting[:0]
		for _, open := range waiting {
			marks := &readMarks{piece: open.key.piece, asking: asking}
			window := open.key.window
			head := headOf(marks, window.text, window.truncated, window.cut, window.floor, open.key.ellipsis, origins)
			switch {
			case marks.unanswered || marks.unknown && round == headRounds:
				heads[open.index] = open.shown(window.text[:window.cut])
			case marks.unknown:
				left = append(left, open)
			default:
				keepHead(open.key, head)
				heads[open.index] = open.shown(head)
			}
		}
		waiting = left
		if len(waiting) == 0 {
			break
		}
		for at, marks := range reader.Read(asking.windows) {
			known[asking.windows[at]] = marks
		}
	}
	return heads
}

// waitingCut is a cut of Heads whose head is not known yet. mark is the length of the byte order mark
// that HeadRefsOfPiece puts before a piece that starts with one.
type waitingCut struct {
	index, mark int
	key         headKey
}

func (c waitingCut) shown(head string) string { return head[c.mark:] + c.key.ellipsis }

// windowsAsked is the Marks that are known, and the windows that a round of Heads found unknown.
type windowsAsked struct {
	known   map[Window]*Marks
	windows []Window
	asked   map[Window]struct{}
}

func (w *windowsAsked) ask(window Window) {
	if _, asked := w.asked[window]; asked {
		return
	}
	if w.asked == nil {
		w.asked = map[Window]struct{}{}
	}
	w.asked[window] = struct{}{}
	w.windows = append(w.windows, window)
}

// readMarks is a markReader of answers that Heads holds. Where it holds none, it asks for the window and
// says that there is no code and no link, so that the cut goes on and asks for what it reads next. That
// head counts for nothing.
type readMarks struct {
	piece               bool
	asking              *windowsAsked
	unknown, unanswered bool
}

func (r *readMarks) read(body string) Marks {
	window := Window{Text: body, Piece: r.piece}
	marks, known := r.asking.known[window]
	switch {
	case !known:
		r.unknown = true
		r.asking.ask(window)
	case marks == nil:
		r.unanswered = true
	default:
		return *marks
	}
	return Marks{}
}

func (r *readMarks) code(body string) []text.CodeRange { return r.read(body).Code }

func (r *readMarks) links(body string) []text.LinkRange {
	if !strings.Contains(body, "[") {
		return nil
	}
	return r.read(body).Links
}
''')
