import os,re
D=os.environ['TMPDIR']+'/x5/packages/envoy/internal/dispatch/'
p=D+'text/mentions/heads_read.go'; s=open(p).read()
def cut(a,b=''):
    global s
    assert s.count(a)==1,a[:60]; s=s.replace(a,b)
cut('''// headRounds is how many times Heads asks for Marks. One round serves a text whose cut by length
// stands, and each further one a cut that moved to where the earlier answers did not reach.
''')
cut('''// waitingCut is a cut of Heads whose head is not known yet. mark is the length of the byte order mark
// that HeadRefsOfPiece puts before a piece that starts with one.
''')
cut('''// windowsAsked is the Marks that are known, and the windows that a round of Heads found unknown.
''')
cut('''// readMarks is a markReader of answers that Heads holds. Where it holds none, it asks for the window and
// says that there is no code and no link, so that the cut goes on and asks for what it reads next. That
// head counts for nothing.
''')
cut('''// Heads is the head of each of cuts, with the code and the links that reader finds. It asks reader for
// the windows of all cuts together. A text that reader has no answer for is cut by length alone.
''','''// Heads is the head of each of cuts, with the code and the links that reader finds. It asks reader for
// the windows of all cuts together. Most cuts need one round of that. A cut that moves back to where
// no window of it ends needs one more, and after headRounds rounds it stays a cut by length. So does
// one that reader has no answer for.
''')
open(p,'w').write(s)
p=D+'text/mentions/runes.go'; s=open(p).read()
cut('''// headWindow is what the head of a text is cut from: the text's first runes, whether the text runs
// past them, where the cut by length falls, and where a head's text starts.
''')
cut('''// headWindowOf is the window of value that HeadRefs cuts at limit, or false where value fits it.
''')
cut('''// markReader is where a cut reads code and links: in the text that it is given, in offsets of that
// text.
''')
cut('''// goMarks reads them with the server's Go code.
''')
open(p,'w').write(s)
open(D+'doctext/display.go','w').write('''package doctext

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/text/mentions"
)

const displayCallBytes = 64 << 10

// DisplayLimits is what the texts that are only shown may take of the document editor's own code, so
// that an edit or an upload always finds it free. Calls is how many calls run at one time, and Wait how
// long one answer waits for its turns, all its calls together. Text is the longest text that an answer
// reads, and Bytes the most Markdown that it reads in all.
type DisplayLimits struct {
	Calls int
	Wait  time.Duration
	Text  int
	Bytes int
}

// Display reads the texts that are only shown, with the Codec of the process. A caller first says who
// asks. The server's Go code has no limit, and a nil Display reads with it.
type Display struct {
	codec  Codec
	limits DisplayLimits
	turns  displayTurns
}

// NewDisplay is the Display of a process that reads with codec. limits hold where Writer is
// EditorWriter.
func NewDisplay(codec Codec, limits DisplayLimits) *Display {
	return &Display{codec: codec, limits: limits, turns: make(displayTurns, limits.Calls)}
}

// DisplayReads is the reads of one answer. One goroutine uses it.
type DisplayReads struct {
	display *Display
	wait    time.Duration
	bytes   int
	ended   bool
}

// ForAnswer is the reads of one answer to a reader.
func (d *Display) ForAnswer() *DisplayReads {
	if d == nil {
		return &DisplayReads{}
	}
	return &DisplayReads{display: d, wait: d.limits.Wait, bytes: d.limits.Bytes}
}

// Heads cuts each of cuts to the head that a reader is shown, at a place no reference crosses
// (mentions.HeadRefs). A text that nothing reads in time is cut by length alone.
func (r *DisplayReads) Heads(ctx context.Context, cuts []mentions.Cut, origins text.Origins) []string {
	if r.display == nil || r.display.codec.Writer() != EditorWriter {
		heads := make([]string, len(cuts))
		for index, cut := range cuts {
			heads[index] = cut.Head(origins)
		}
		return heads
	}
	return mentions.Heads(cuts, origins, mentions.MarksReader{
		Name: fmt.Sprintf("%d of schema %d", EditorWriter, pmdoc.ServedSchema().Serial()),
		Read: func(windows []mentions.Window) []*mentions.Marks {
			pieces := make([]Piece, len(windows))
			for index, window := range windows {
				pieces[index] = Piece{Markdown: window.Text, Source: Stored, Place: Whole}
				if window.Piece {
					pieces[index].Place = Inside
				}
			}
			marks := make([]*mentions.Marks, len(windows))
			for index, places := range r.places(ctx, pieces) {
				if places != nil {
					marks[index] = &mentions.Marks{Code: places.Code, Links: places.Links}
				}
			}
			return marks
		},
	})
}

func (r *DisplayReads) places(ctx context.Context, pieces []Piece) []*Places {
	answers := make([]*Places, len(pieces))
	var call []Piece
	var of []int
	size := 0
	send := func() {
		if len(call) == 0 || r.ended {
			return
		}
		read, err := inTurn(ctx, r, func(ctx context.Context) ([]Places, error) { return r.display.codec.Places(ctx, call) })
		if err != nil {
			slog.Warn("dispatch: texts are shown without the references that nothing read in them", "texts", len(pieces), "error", err)
		}
		for at := range read {
			answers[of[at]] = &read[at]
		}
		call, of, size = nil, nil, 0
	}
	for index, piece := range pieces {
		length := len(piece.Markdown)
		if length > r.display.limits.Text || length > r.bytes {
			continue
		}
		r.bytes -= length
		if size > 0 && size+length > displayCallBytes {
			send()
		}
		call, of, size = append(call, piece), append(of, index), size+length
	}
	send()
	return answers
}
''')
open(D+'doctext/display_turns.go','w').write('''package doctext

import (
	"context"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/poolguard"
)

type displayTurns chan struct{}

func (t displayTurns) take(ctx context.Context, wait time.Duration) bool {
	select {
	case t <- struct{}{}:
		return true
	default:
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case t <- struct{}{}:
		return true
	case <-timer.C:
	case <-ctx.Done():
	}
	return false
}

func (t displayTurns) give() { <-t }

func inTurn[Answer any](ctx context.Context, reads *DisplayReads, call func(ctx context.Context) (Answer, error)) (Answer, error) {
	var none Answer
	if poolguard.HoldsPooledConnection(ctx) {
		reads.ended = true
		return none, fmt.Errorf("%w: the answer holds a database connection", ErrUnavailable)
	}
	began := time.Now()
	taken := reads.display.turns.take(ctx, reads.wait)
	reads.wait = max(reads.wait-time.Since(began), 0)
	if !taken {
		reads.ended = true
		return none, fmt.Errorf("%w: no turn came in time", ErrUnavailable)
	}
	defer reads.display.turns.give()
	answer, err := call(context.WithoutCancel(ctx))
	if err != nil {
		reads.ended = true
		return none, err
	}
	return answer, nil
}
''')
p=D+'text/mentions/heads_read.go'; s=open(p).read()
cut('''// Window is a text that Heads asks about.''','''// Head is the head of c, with the code and the links that the server's Go code finds.
func (c Cut) Head(origins text.Origins) string {
	if c.Piece {
		return HeadRefsOfPiece(c.Text, c.Limit, c.Ellipsis, origins)
	}
	return HeadRefs(c.Text, c.Limit, c.Ellipsis, origins)
}

// Window is a text that Heads asks about.''')
open(p,'w').write(s)
