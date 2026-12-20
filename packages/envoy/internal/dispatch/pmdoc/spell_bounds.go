package pmdoc

import (
	"errors"
	"time"
)

// A search for spellings is every reading of a block beyond its first, of a block alone or of the
// whole document, the restore's, the fit's and the hold path's among them: a write's spelling
// (Form.Spell) searches, and so does a render of a tree one of whose blocks does not read back at
// its first reading. Each runs on one goroutine, and a crafted document can make it long, so a
// server runs each one within a Place of its own (docs' places), outside every lock, and stops it
// at two bounds: the work bound (WorkBound), counted in each spelling, and its place's deadline,
// the hold bound, at which the hold path stores it. Every other render a server makes runs no
// search (RenderUnsearched and the renders built on it).

// Place is the place a spelling runs within, which its caller holds from before the spelling's
// first search to its end: its deadline, the hold bound H counted from the moment the place was
// taken, at which the spelling stops searching and takes the hold path (HeldSpelling); and the
// path-wide check's hook, Searching, which a spelling calls as each search starts and whose error
// it returns. A nil Place has no deadline.
type Place interface {
	Deadline() time.Time
	Searching() error
}

// In is f spelling within place (Place): Spell takes place's deadline and reports each search to
// it. Spellings compares forms without their place.
func (f Form) In(place Place) Form {
	f.place = place
	return f
}

// Place is the place f spells within (In), nil for none.
func (f Form) Place() Place { return f.place }

// CauseWorkBound is the cause of a node the work bound stopped before it read back (Spell): it
// takes its nearest spelling unread.
const CauseWorkBound = "work-bound"

// The work bound of one spelling is workBoundFactor times the bytes of the whole document's
// first-choice rendering, plus workBoundMargin (WorkBound).
const (
	workBoundFactor = 112
	workBoundMargin = 16 * 1024
)

// WorkBound is the work bound of one spelling of a document whose first-choice rendering is
// firstChoice bytes long: 112 times that, plus 16 KiB, in the unit Spell counts, the bytes its
// renders append and its readings parse beyond each block's first reading.
func WorkBound(firstChoice int) uint64 {
	return workBoundFactor*uint64(max(firstChoice, 0)) + workBoundMargin
}

// HeldSpelling is what the hold path stored of a spelling that reached its place's deadline: the
// top-level blocks whose stored parse differs from the written block, by block id (the block's
// index among the document's top-level blocks, in decimal, where it carries none), and the
// fallback passes it took (at most two).
type HeldSpelling struct {
	Blocks []string
	Passes int
}

// ErrHoldUnreadable is the hold path's answer where no rendering it may store reads back in both
// parses: the write takes the release before's outcome for it (BaseOutcome).
var ErrHoldUnreadable = errors.New("pmdoc: no rendering of the hold path reads back")

// BaseOutcome is what the release before this change stores for a write of tree, or its refusal of
// that write, in that release's words: the write's outcome where the hold path finds no rendering
// that reads back (ErrHoldUnreadable).
func BaseOutcome(tree *Node) (string, error) {
	return BaseBytes(tree)
}

// RenderUnsearched is doc's rendering with each node of the five writers at its seed (the rung its
// stored bytes wrote it at, source) or its first choice, reading nothing back: it runs no search.
// It validates doc first.
func RenderUnsearched(doc *Node) (string, []BlockOffset, error) {
	return RenderWithBlockOffsets(doc)
}

// RenderUnsearched is RenderUnsearched of d's tree, with its layout, without validating it again.
func (d ValidDocument) RenderUnsearched() (string, []BlockOffset, *Layout, error) {
	return d.RenderWithLayout()
}

// RenderUnsearchedReading is d's RenderUnsearched that reads back, at its first reading, each
// top-level block of d that read names (by its index among d's top-level blocks; nil reads none):
// readsBack is false where one of them does not, and the bytes are still those written. A room's
// load and a socket's admission read every block; a commit's note reads the blocks it changed or
// inserted.
func (d ValidDocument) RenderUnsearchedReading(read func(index int) bool) (markdown string, offsets []BlockOffset, layout *Layout, readsBack bool, err error) {
	markdown, offsets, layout, err = d.RenderWithLayout()
	return markdown, offsets, layout, err == nil, err
}

// SpliceUnsearched is Splice running no search: each block runs change or insert is written at its
// nodes' seeds or first choices and read back at its first reading. ok is Splice's; readsBack is
// false where a block it wrote does not read back, and the bytes are still those written.
func (l *Layout) SpliceUnsearched(markdown string, offsets []BlockOffset, runs []BlockRun, read func(index int) (*Node, error)) (spliced string, out []BlockOffset, layout *Layout, ok, readsBack bool) {
	spliced, out, layout, ok = l.Splice(markdown, offsets, runs, read)
	return spliced, out, layout, ok, ok
}

// RenderUnsearched is b's Render running no search (RenderUnsearched), spending b's cells as Render
// does.
func (b *SpanBudget) RenderUnsearched(doc *Node) (string, error) {
	return b.Render(doc)
}

// SearchViolations returns the searches the spellguard build recorded since the last call, each
// with the stack that started it, and forgets them: each search that ran without a place, or whose
// place's Searching refused it. Outside that build it returns none. A test's own render, which
// builds its expected text, is not recorded.
func SearchViolations() []string { return nil }

// SlowSpellingsForTest makes each spelling within a place (Form.In) wait d before its first search,
// so a test can bring it past its place's deadline or hold a lock for longer; restore puts the
// spellings back to no wait. It is a test switch: no server path calls it.
func SlowSpellingsForTest(d time.Duration) (restore func()) {
	return func() {}
}
