package doctext

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/poolguard"
)

// DisplayCodec is one copy of the code that reads Markdown to show it. Only a Display calls it.
// Answer i belongs to text i, and an empty text has none. It refuses no text: what the strict reading
// refuses stands as its lines. Writer says which copy answers, as Codec's does, and the errors are a
// Codec's.
type DisplayCodec interface {
	Writer() int
	Trees(ctx context.Context, texts []DisplayText) ([]json.RawMessage, error)
}

// DisplayText is one text to show. Mode says what kind of text it is.
type DisplayText struct {
	Markdown string
	Mode     pmdoc.DisplayMode
}

// DisplayLimits is what the texts that are only shown may take of the document editor's own code, so
// that an edit, an upload or a saving always finds it free. Calls is how many calls run at one time.
// Wait is how long one answer to a reader waits for its turns, all its calls together. Text is the
// longest text that such an answer reads, and Bytes the most Markdown that it reads in all.
type DisplayLimits struct {
	Calls int
	Wait  time.Duration
	Text  int
	Bytes int
}

// Display reads the texts that are only shown. A process has one. It has no method that reads: a
// caller first says who asks, and so which limits hold. The limits hold for the document editor's own
// code alone. A nil Display reads with the server's Go code.
type Display struct {
	codec  Codec
	shown  DisplayCodec
	limits DisplayLimits
	turns  displayTurns
	later  displayTurns
	trees  runningTrees
	held   heldConnections
}

// NewDisplay is the Display of a process whose documents codec reads and whose trees shown makes.
func NewDisplay(codec Codec, shown DisplayCodec, limits DisplayLimits) *Display {
	return &Display{
		codec: codec, shown: shown, limits: limits,
		turns: make(displayTurns, max(limits.Calls, 1)), later: make(displayTurns, max(limits.Calls-1, 1)),
	}
}

var goReads = NewDisplay(Go(), GoDisplay(), DisplayLimits{})

type displayAsker uint8

const (
	askedByReader displayAsker = iota
	askedInSnapshot
	askedLater
	askedByWrite
)

// DisplayReads is the reads of one asker. One goroutine uses it.
type DisplayReads struct {
	display *Display
	asker   displayAsker
	wait    time.Duration
	bytes   int
	ended   error
}

// ForAnswer is the reads of one answer to a reader. Its calls take turns, and after one that brought no
// answer it makes no more. An answer that holds a database connection gets ErrUnavailable from either
// copy, because the call would keep the locks of its transaction.
func (d *Display) ForAnswer() *DisplayReads { return d.readsOf(askedByReader) }

// InSnapshot is ForAnswer for a reader in an open read-only snapshot, which locks nothing.
func (d *Display) InSnapshot() *DisplayReads { return d.readsOf(askedInSnapshot) }

// Later is the reads of work in the background. It waits as long as its context, leaves one of the turns
// to the readers, and asks again where the editor's code is not available. Trees leaves out a text whose
// reading passes the limit of a call.
func (d *Display) Later() *DisplayReads { return d.readsOf(askedLater) }

// InWrite is the reads of a write that stores what it is answered. It takes no turn, as the other calls
// of a write take none, and its error is the write's own.
func (d *Display) InWrite() *DisplayReads { return d.readsOf(askedByWrite) }

func (d *Display) readsOf(asker displayAsker) *DisplayReads {
	if d == nil {
		d = goReads
	}
	return &DisplayReads{display: d, asker: asker, wait: d.limits.Wait, bytes: d.limits.Bytes}
}

// Trees answers the tree of each text, as the JSON that text_trees holds. A caller calls it inside
// pmdoc.UnderOneSchema. The trees that came stand beside an error, and each other text has none.
func (r *DisplayReads) Trees(ctx context.Context, texts []DisplayText) ([]json.RawMessage, error) {
	trees := make([]json.RawMessage, len(texts))
	if err := r.holdsNoConnection(ctx); err != nil {
		return trees, err
	}
	schema, limited := pmdoc.ServedSchema(), r.display.shown.Writer() == EditorWriter
	asked := askedTrees(schema, texts)
	fits, err := within(r, limited, asked, (*askedTree).size)
	for _, call := range callsOf(limited, fits, (*askedTree).size) {
		if failed := r.treesOf(ctx, schema, limited, call); failed != nil {
			err = failed
			break
		}
	}
	for _, text := range asked {
		for _, index := range text.at {
			trees[index] = text.tree
		}
	}
	return trees, err
}

// Read is Codec.Read. An error answers for no piece.
func (r *DisplayReads) Read(ctx context.Context, pieces []Piece) ([]Reading, error) {
	if err := r.holdsNoConnection(ctx); err != nil {
		return nil, err
	}
	limited := r.display.codec.Writer() == EditorWriter
	size := func(piece Piece) int { return len(piece.Markdown) }
	fits, err := within(r, limited, pieces, size)
	if err != nil {
		return nil, err
	}
	readings := make([]Reading, 0, len(pieces))
	for _, call := range callsOf(limited, fits, size) {
		read, err := inTurn(ctx, r, limited, func(ctx context.Context) ([]Reading, error) { return r.display.codec.Read(ctx, call) })
		if err != nil {
			return nil, err
		}
		readings = append(readings, read...)
	}
	return readings, nil
}

// Write is Codec.Write, in one call. An error answers for no run.
func (r *DisplayReads) Write(ctx context.Context, runs []Run) ([]Writing, error) {
	if err := r.holdsNoConnection(ctx); err != nil {
		return nil, err
	}
	return inTurn(ctx, r, r.display.codec.Writer() == EditorWriter, func(ctx context.Context) ([]Writing, error) {
		return r.display.codec.Write(ctx, runs)
	})
}

func (r *DisplayReads) holdsNoConnection(ctx context.Context) error {
	if r.asker != askedByReader || !poolguard.HoldsPooledConnection(ctx) {
		return nil
	}
	r.display.held.log()
	return fmt.Errorf("%w: the answer holds a database connection", ErrUnavailable)
}

func (r *DisplayReads) answers() bool { return r.asker == askedByReader || r.asker == askedInSnapshot }

const displayCallBytes = 64 << 10

var errTooMuchToShow = fmt.Errorf("%w: the answer reads no more Markdown", ErrUnavailable)

func within[Text any](r *DisplayReads, limited bool, asked []Text, size func(Text) int) ([]Text, error) {
	if !limited || !r.answers() {
		return asked, nil
	}
	var err error
	fits := make([]Text, 0, len(asked))
	for _, text := range asked {
		length := size(text)
		if length > r.display.limits.Text || length > r.bytes {
			err = errTooMuchToShow
			continue
		}
		r.bytes -= length
		fits = append(fits, text)
	}
	return fits, err
}

func callsOf[Text any](limited bool, asked []Text, size func(Text) int) [][]Text {
	if len(asked) == 0 {
		return nil
	}
	if !limited {
		return [][]Text{asked}
	}
	var calls [][]Text
	from, held := 0, 0
	for index, text := range asked {
		length := size(text)
		if index > from && held+length > displayCallBytes {
			calls = append(calls, asked[from:index])
			from, held = index, 0
		}
		held += length
	}
	return append(calls, asked[from:])
}

const (
	laterRest     = time.Second
	laterRestMost = time.Minute
)

func (r *DisplayReads) treesOf(ctx context.Context, schema pmdoc.Schema, limited bool, call []*askedTree) error {
	err := r.askTrees(ctx, schema, limited, call)
	if r.asker != askedLater {
		return err
	}
	for rest := laterRest; errors.Is(err, ErrUnavailable) && pmdoc.ServedSchema() == schema; rest = min(2*rest, laterRestMost) {
		slog.Warn("dispatch: the display trees of some texts wait for the code that reads Markdown", "texts", len(call), "rest", rest, "error", err)
		select {
		case <-ctx.Done():
			return err
		case <-time.After(rest):
		}
		err = r.askTrees(ctx, schema, limited, call)
	}
	if !errors.Is(err, ErrLimit) {
		return err
	}
	if len(call) == 1 {
		slog.Warn("dispatch: a text has no display tree, because reading it passes the limit of a call", "sum", fmt.Sprintf("%x", call[0].key.sum), "bytes", call[0].size())
		return nil
	}
	for index := range call {
		if err := r.treesOf(ctx, schema, limited, call[index:index+1]); err != nil {
			return err
		}
	}
	return nil
}

func (r *DisplayReads) askTrees(ctx context.Context, schema pmdoc.Schema, limited bool, texts []*askedTree) error {
	var failed error
	if left := r.join(texts, nil); len(left) > 0 {
		_, failed = inTurn(ctx, r, limited, func(ctx context.Context) (struct{}, error) {
			return struct{}{}, r.readTrees(ctx, schema, left)
		})
	}
	for _, text := range texts {
		if err := r.awaitTree(ctx, schema, limited, text); err != nil && failed == nil {
			failed = err
		}
	}
	return failed
}

func (r *DisplayReads) readTrees(ctx context.Context, schema pmdoc.Schema, texts []*askedTree) error {
	for _, text := range texts {
		text.tree, _ = pmdoc.HeldDisplayTreeUnder(schema, text.key.sum, text.key.mode)
	}
	call := newTreeCall()
	texts = r.join(texts, call)
	if len(texts) == 0 {
		return nil
	}
	defer r.display.trees.end(call, texts)
	asked := make([]DisplayText, len(texts))
	for index, text := range texts {
		asked[index] = text.text
	}
	trees, err := r.display.shown.Trees(ctx, asked)
	call.err = err
	if err != nil {
		return err
	}
	for index, text := range texts {
		call.trees[text.key] = trees[index]
		r.keep(schema, text, trees[index])
	}
	return nil
}

func (r *DisplayReads) awaitTree(ctx context.Context, schema pmdoc.Schema, limited bool, text *askedTree) error {
	call := text.from
	if call == nil {
		return nil
	}
	text.from = nil
	if !limited {
		<-call.done
	} else if err := r.await(ctx, call.ended); err != nil {
		return r.end(err)
	}
	if call.err != nil {
		return r.end(call.err)
	}
	r.keep(schema, text, call.trees[text.key])
	return nil
}
