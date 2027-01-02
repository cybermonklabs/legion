package doctext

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

// DisplayReads is the reads of one answer. One goroutine uses it. A nil DisplayReads reads with the
// server's Go code.
type DisplayReads struct {
	display    *Display
	wait       time.Duration
	bytes      int
	inSnapshot bool
	ended      bool
}

// ForAnswer is the reads of one answer to a reader.
func (d *Display) ForAnswer() *DisplayReads {
	if d == nil {
		return &DisplayReads{}
	}
	return &DisplayReads{display: d, wait: d.limits.Wait, bytes: d.limits.Bytes}
}

// InSnapshot is ForAnswer for an answer that cuts its texts while its snapshot is open. Only such an
// answer waits for the editor's own code with a database connection in its hands.
func (d *Display) InSnapshot() *DisplayReads {
	reads := d.ForAnswer()
	reads.inSnapshot = true
	return reads
}

// Heads cuts each of cuts to the head that a reader is shown, at a place no reference crosses
// (mentions.HeadRefs). A text that nothing reads in time is cut by length alone.
func (r *DisplayReads) Heads(ctx context.Context, cuts []mentions.Cut, origins text.Origins) []string {
	if r == nil || r.display == nil || r.display.codec.Writer() != EditorWriter {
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
