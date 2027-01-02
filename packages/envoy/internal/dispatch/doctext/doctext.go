// Package doctext is the interface between Markdown and the blocks of a document. A process has one
// Codec: the server's Go code, or the document editor's own code. A caller is given the Codec and
// never chooses one.
package doctext

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// EditorWriter is the Writer of the document editor's own code.
const EditorWriter = 1001

// EveryEscapeBytes is the size from which the editor's own code writes a paragraph, a heading or a
// table cell with every backslash. It counts the UTF-8 bytes of the text with them, without what the
// blocks around it add to its lines.
const EveryEscapeBytes = 4096

// The errors of a Codec's method. The method then answers for no piece and no run, so a caller stores
// nothing and passes the error on. ErrNoAnswer holds for both others. ErrLimit says that the call
// passed its limit of time or memory: the same call can pass it again, and a busy machine can also be
// the cause. A call that ends in ErrUnavailable can be made again later.
var (
	ErrNoAnswer    = errors.New("the code that reads and writes Markdown gave no answer")
	ErrLimit       = fmt.Errorf("%w: the call passed its limit of time or memory", ErrNoAnswer)
	ErrUnavailable = fmt.Errorf("%w: it is not available now", ErrNoAnswer)
)

// ErrRequest refuses a piece or a run that a caller put together wrongly, such as one without a
// Place. It says nothing about the text.
var ErrRequest = errors.New("doctext: the caller's request cannot be read")

// Codec is one copy of the code that reads, writes and edits Markdown. Answer i of Read and Write
// belongs to piece or run i. A refusal of one text stands in the Refused of its answer, and the other
// answers stay good. The error of a method is ErrLimit, ErrUnavailable or the error of ctx.
//
// Writer is the number that a stored version keeps of the code that wrote it. Two copies never share
// one: compare it by equality alone. Editor answers false for a copy that has no rules for an
// agent's edit.
type Codec interface {
	Writer() int
	Read(ctx context.Context, pieces []Piece) ([]Reading, error)
	Write(ctx context.Context, runs []Run) ([]Writing, error)
	Editor() (Editor, bool)
}

// Editor is the document editor's rules for an agent's edit. The request and the answer are JSON that
// the caller and the editor's code agree on.
type Editor interface {
	Edit(ctx context.Context, request []byte) ([]byte, error)
}

// Source says where a text comes from. Its zero value is refused.
type Source uint8

// A Sent text is one that somebody sends now: the rules for new text apply. A Stored text is one that
// Dispatch stored before.
const (
	Sent Source = iota + 1
	Stored
)

// Place says where in a document a piece or a run stands. Its zero value is refused.
type Place uint8

// Whole is a whole document. Opening is a piece that starts at the document's first byte, where `---`
// can open front matter. Inside is every other piece.
const (
	Whole Place = iota + 1
	Opening
	Inside
)

// Piece is one text to read. Parent is the type of the block that the piece stands in, or empty for
// the document. Footnotes are the labels that the document defines outside the piece, as they are read: a
// reference in the piece names one of them whatever escapes it is written with. WriteBack asks for the
// blocks' Markdown too, in the same call.
type Piece struct {
	Markdown  string
	Source    Source
	Place     Place
	Parent    string
	Footnotes []string
	WriteBack bool
}

// Reading is what a Codec reads in a piece.
//
// A block of Blocks has an id only where its Markdown carries one: the caller gives the others. The
// checks that need the live document are the caller's too: pmdoc.RepeatedBlockID, and for a piece that
// goes into a document pmdoc.RefuseUncreatable. Starts holds the byte of Piece.Markdown where each of
// Blocks starts, or -1 for a block that no byte stands for. Open says that a code block, a typed block
// or front matter at the end of the piece is not closed in it, so that the caller hands over more. It
// is never set for a whole document. In a text that is nested too deep to read, only front matter sets
// it. Links says that the piece held a link definition. Source lists each block of the piece, nested
// ones too, with its place, and a typed block's attributes as written. Broken lists each typed block
// whose content breaks the rule of its type, such as a question with text after its options. A copy can
// read such a block as paragraphs and refuse nothing, so look here before you look for the block in
// Blocks: each path that takes a Sent text refuses it, and no Stored text is refused for it.
//
// Written is the answer for WriteBack. It is nil where the piece is refused, and where a typed block
// has no id: its Markdown holds the id, so the caller gives the ids and calls Write. A copy can leave
// it nil where Open is set too. Its Offsets hold the blocks without an id too, each under its path in
// Blocks with a slash before it, such as /2.0.1 (pmdoc.SourceBlock.Path). The caller puts the ids
// there that it gives these blocks.
//
// A refused Stored piece keeps its Counts, and in Blocks what can be read without the refused blocks: a
// list, a quote and a footnote stay around what they hold, and a typed block gives its content alone.
// Source lists the blocks of a refused piece where the Codec can place them all, and is nil otherwise.
// A text that is nested too deep to read has no Blocks and no Source. Where its links would add more
// than pmdoc.MaxDocumentBytes of addresses, Blocks holds its lists alone, without text.
type Reading struct {
	Blocks  []*pmdoc.Node
	Starts  []int
	Open    bool
	Links   bool
	Written *Writing
	Refused error
	Counts  Counts
	Source  []pmdoc.SourceBlock
	Broken  []BrokenBlock
}

// BrokenBlock is a typed block of a wrong shape. Line is the line of Piece.Markdown that it opens on,
// from 1. Rule is what its type may hold, and Broke what stands there instead, in the words of the
// refusal.
type BrokenBlock struct {
	Type, ID    string
	Line        int
	Rule, Broke string
}

// Counts is what the limits on a document's size count. A difference of two can be negative. Counts
// of two Codecs do not add up. Each line end counts, a lone carriage return too, which
// pmdoc.MeasureDocument leaves out.
type Counts struct{ Elements, Nodes, Cells int }

// Run is blocks to write that stand one after the other. Before holds the lists right before Blocks,
// with the empty paragraphs between them. They decide the marker of a list that Blocks starts with, and
// are not written.
//
// A rule that an Opening run starts with is written as ***. What follows the run can hold a ---, and
// the text up to there would read as front matter.
type Run struct {
	Blocks    []*pmdoc.Node
	Place     Place
	Parent    string
	Footnotes []string
	Before    []*pmdoc.Node
}

// Writing is the Markdown of a run. Starts holds the byte of Markdown where each of the run's blocks
// starts, and Offsets each block with an id, nested ones too, but no list item and nothing inside a
// table. An empty paragraph that writes nothing has an empty range where its text would stand. Markdown
// ends with a line feed, but that of one empty paragraph alone is empty.
//
// Counts are what the size limits count in Markdown, where it was read back: always where Same is true.
// A run that stands in a document adds them to the document's.
//
// Same says that Markdown reads back as the same blocks. Where it does not, Refused is
// pmdoc.ErrMisreadRendering or pmdoc.ErrRenderingRefused, and the text stands beside it. A Writing
// with any other refusal holds no text.
type Writing struct {
	Markdown string
	Starts   []int
	Offsets  []pmdoc.BlockOffset
	Counts   Counts
	Same     bool
	Refused  error
}

// Check refuses a piece that a caller put together wrongly (ErrRequest). Each Codec makes it before
// it reads.
func (p Piece) Check() error {
	if p.Source != Sent && p.Source != Stored {
		return fmt.Errorf("%w: a piece names its Source, Sent or Stored", ErrRequest)
	}
	return checkPlace(p.Place, p.Parent, p.Footnotes, nil)
}

// Check refuses a run that a caller put together wrongly (ErrRequest). Each Codec makes it before it
// writes.
func (r Run) Check() error { return checkPlace(r.Place, r.Parent, r.Footnotes, r.Before) }

func checkPlace(place Place, parent string, footnotes []string, before []*pmdoc.Node) error {
	switch {
	case place != Whole && place != Opening && place != Inside:
		return fmt.Errorf("%w: a piece or a run names its Place: Whole, Opening or Inside", ErrRequest)
	case place != Inside && parent != "":
		return fmt.Errorf("%w: what stands in a %s block does not start the document", ErrRequest, parent)
	case place != Inside && len(before) > 0:
		return fmt.Errorf("%w: no block stands before the start of the document", ErrRequest)
	case place == Whole && len(footnotes) > 0:
		return fmt.Errorf("%w: a whole document has no footnotes outside it", ErrRequest)
	case slices.Contains(before, nil):
		return fmt.Errorf("%w: one of the blocks before a run is absent", ErrRequest)
	}
	return nil
}
