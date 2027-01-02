// Package doctext reads and writes the Markdown of documents, with one of two copies of the code
// that does it: the Go copy, or the editor's own.
package doctext

import (
	"context"
	"errors"
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// Codec is one copy of the code that reads and writes Markdown.
type Codec interface {
	Writer() int
	Read(ctx context.Context, pieces []Piece) ([]Reading, error)
	Write(ctx context.Context, runs []Run) ([]Writing, error)
	Editor() (Editor, bool)
}

// Editor answers requests that only the editor's own code has an answer for.
type Editor interface {
	Edit(ctx context.Context, request []byte) ([]byte, error)
}

// Source says who made a text. The zero value is refused.
type Source int

const (
	// Sent is a text that somebody sends now: the rules for new text apply.
	Sent Source = iota + 1
	// Stored is a text that Dispatch stored before: only the rules for stored text apply.
	Stored
)

// Place says where a piece stands in its document. The zero value is refused.
type Place int

const (
	// Whole is a whole document.
	Whole Place = iota + 1
	// Opening is a piece that starts at the first byte of its document.
	Opening
	// Inside is every other piece.
	Inside
)

// Piece is a text to read.
type Piece struct {
	Markdown  string
	Source    Source
	Place     Place
	Parent    string
	Footnotes []string
	WriteBack bool
}

// Counts is what the limits on the size of a document count.
type Counts struct{ Elements, Nodes, Cells int }

// Reading is what a piece reads as, or its refusal.
type Reading struct {
	Blocks  []*pmdoc.Node
	Starts  []int
	Open    bool
	Links   bool
	Counts  Counts
	Broken  []BrokenBlock
	Written *Writing
	Refused error
}

// BrokenBlock is a typed block whose content breaks the rule of its type.
type BrokenBlock struct {
	Type, ID string
	Line     int
	Rule     string
	Broke    string
}

// Run is the blocks to write next to each other.
type Run struct {
	Blocks    []*pmdoc.Node
	Place     Place
	Parent    string
	Footnotes []string
	Before    []*pmdoc.Node
}

// Writing is the Markdown of a run, or its refusal.
type Writing struct {
	Markdown string
	Starts   []int
	Offsets  []pmdoc.BlockOffset
	Same     bool
	Refused  error
}

// Within is the bytes of a block's stored text that a change replaces.
type Within struct{ From, To int }

// Change is the blocks that stand in place of stored ones.
type Change struct {
	From, To int
	Blocks   []*pmdoc.Node
	Written  Writing
	Inside   *Within
	Grew     Counts
}

// ErrNoAnswer is every error of a Codec's methods: no piece and no run has an answer.
var ErrNoAnswer = errors.New("the code that reads and writes documents gave no answer")

// ErrUnplaced refuses a piece or a run that does not say where it stands or who made it.
var ErrUnplaced = fmt.Errorf("%w: a piece says neither where it stands nor who made it", pmdoc.ErrSchema)
