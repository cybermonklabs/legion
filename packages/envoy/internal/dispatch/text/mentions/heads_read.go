package mentions

import (
	"strings"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/dispatch/text"
)

const headRounds = 3

// Cut is a text to cut to Limit runes, Ellipsis included, as HeadRefs cuts it, or as HeadRefsOfPiece
// does where it is a Piece.
type Cut struct {
	Text     string
	Limit    int
	Ellipsis string
	Piece    bool
}

// Head is the head of c, with the code and the links that the server's Go code finds.
func (c Cut) Head(origins text.Origins) string {
	if c.Piece {
		return HeadRefsOfPiece(c.Text, c.Limit, c.Ellipsis, origins)
	}
	return HeadRefs(c.Text, c.Limit, c.Ellipsis, origins)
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
// the windows of all cuts together. Most cuts need one round of that. A cut that moves back to where
// no window of it ends needs one more, and after headRounds rounds it stays a cut by length. So does
// one that reader has no answer for.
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

type waitingCut struct {
	index, mark int
	key         headKey
}

func (c waitingCut) shown(head string) string { return head[c.mark:] + c.key.ellipsis }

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
