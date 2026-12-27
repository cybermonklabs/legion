package pmdoc

import (
	"errors"
	"math"
	"sync/atomic"
	"time"

	"github.com/yuin/goldmark/parser"
)

// Place is the place a spelling runs within, which its caller holds from before the spelling's
// first search to its end: its deadline, the hold bound H counted from the moment the place was
// taken, at which the spelling stops searching and takes the hold path (HeldSpelling); and the
// path-wide check's hook, Searching, which a spelling calls as each search starts, the hold path's
// readings among them, and whose error the spellguard build records (SearchViolations). A nil
// Place has no deadline.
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

// Settling is f spelling a write the release before stored with no read-back of its whole
// rendering, as it versioned every capture of a room and stored every write but one whose parse
// read the caller's markdown back: where the hold path finds no rendering the reader takes, the
// write stores the release before's bytes for the tree with no read-back (BaseBytesWithOffsets),
// so it is never refused for them and reads nothing more past H, and the write's own judgements
// of what it stores judge them. Every In keeps it, and Spellings compares forms with it.
func (f Form) Settling() Form {
	f.settling = true
	return f
}

// CauseWorkBound is the cause of a node the work bound stopped before it read back (Spell): it
// takes its nearest spelling unread.
const CauseWorkBound = "work-bound"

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

// FirstChoice is d's rendering with every node of the five writers at its first choice, the
// empty-code form decided on it, reading nothing back: the base of a spelling's work bound
// (WorkBound), whose length a test sizes a document near the byte bound by.
func (d ValidDocument) FirstChoice() (string, error) {
	r, err := firstChoice(d.doc)
	if err != nil {
		return "", err
	}
	return r.b.String(), nil
}

func firstChoice(doc *Node) (r *renderer, err error) {
	defer recoverPanic(&r, &err, "rendering a document")
	if err := checkedDoc(doc, false); err != nil {
		return nil, err
	}
	return writeDocument(doc, maxSpanCells, false, renderSpelled, &spellRungs{})
}

// AtFirstChoices is tree with each node copied without the rung its markdown, or a stored
// version's equal block (Seeds), wrote it at, its attributes and marks shared, so a render with no
// search writes each node at its first choice whichever markdown, if any, it was read from.
func AtFirstChoices(tree *Node) *Node {
	if tree == nil {
		return nil
	}
	copied := *tree
	copied.source = sourceRungs{}
	if tree.Children != nil {
		copied.Children = make([]*Node, len(tree.Children))
		for index, child := range tree.Children {
			copied.Children[index] = AtFirstChoices(child)
		}
	}
	return &copied
}

// HeldSpelling is what the hold path stored of a spelling that reached its place's deadline: the
// top-level blocks whose stored parse differs from the written block, by block id (the block's
// index among the document's top-level blocks, in decimal, where it carries none), and the
// fallback passes it took (at most two). Base is whether no rendering of the hold path read back
// in both parses, so that the write took the release before's outcome for it (Form.Spell): its
// bytes, read back as that release read them (BaseOutcome) or, for a form that settles (Settling),
// unread. Every top-level block is then named, since past H no reading tells which of them reads
// otherwise, and no pass is counted.
type HeldSpelling struct {
	Blocks []string
	Passes int
	Base   bool
}

// HeldRefusal is Form.Spell's answer where no rendering of the hold path reads back and the release
// before refuses the write (BaseOutcome): that refusal as it stands, its words its own and its
// kinds through Unwrap, with Held naming every top-level block, as the release before's bytes do
// where it takes them (HeldSpelling.Base), so the write logs it as a stop at H. A form that
// settles never meets it: it takes those bytes unread (Form.Settling).
type HeldRefusal struct {
	Held *HeldSpelling
	err  error
}

func (e *HeldRefusal) Error() string { return e.err.Error() }

func (e *HeldRefusal) Unwrap() error { return e.err }

// BaseOutcome is what the release before this change stores for a write of tree, or its refusal of
// that write, in that release's words: the write's outcome where the hold path finds no rendering
// that reads back (HeldSpelling.Base). That release stored its bytes (BaseBytes) and refused a
// whole document whose bytes its read-back refuses or reads as another document, as an upload's
// parse refused it (RefuseMisreadDocument's words, ErrRenderingRefused and ErrMisreadRendering). A
// settlement, which that release versioned with no such read-back, stores BaseBytes whatever this
// answers.
func BaseOutcome(tree *Node) (string, error) {
	markdown, err := BaseBytes(tree)
	if err != nil {
		return "", err
	}
	reading, refused, err := storedMisread(BaseForm.Tree(tree), markdown)
	if err := refuseMisread(reading.misread(), refused, err); err != nil {
		return "", err
	}
	return markdown, nil
}

// SlowSpellingsForTest makes each spelling within a place (Form.In) wait d at its first reading,
// once its first pass has written the document, so a test can bring it past its place's deadline
// or hold a lock for longer; restore puts the spellings back to the wait they had. A real slow
// spelling spends its time in its readings and searches, which check the deadline: a wait before
// the first pass would leave that whole pass, a write of every block, to run past the deadline,
// which no real spelling does. The wait ends at the place's deadline. A spelling with no place
// does not wait. It is a test switch: no server path calls it.
func SlowSpellingsForTest(d time.Duration) (restore func()) {
	previous := slowSpellings.Swap(int64(d))
	return func() { slowSpellings.Store(previous) }
}

var slowSpellings atomic.Int64

// FitSearchesAfterStopForTest is how many searches the room's fit (documentSpeller.fit) made in this
// process after the work bound stopped its spelling, which none should: each reading of a block
// beyond its first, and each trial of its halving (fewestThatFit), which after the stop would write
// the blocks again for nothing, since no block is read. It is a test switch: no server path calls
// it.
func FitSearchesAfterStopForTest() uint64 { return fitSearchesAfterStop.Load() }

var fitSearchesAfterStop atomic.Uint64

// ReadingsPastDeadlineForTest is how many readings the spellings of this process made past their
// places' deadlines, once their hold path began: each whole reading of the hold path, the release
// before's read-back of its bytes where the write takes its outcome (baseHeld), and any search or
// block reading such a spelling makes there. A test reads it before and after one write. It is a
// test switch: no server path calls it.
func ReadingsPastDeadlineForTest() uint64 { return readingsPastDeadline.Load() }

var readingsPastDeadline atomic.Uint64

// ReadingsForTest is how many readings the spellings and searches of this process made, within
// their places or past their deadlines: each block's first reading, each search and each whole
// reading. A test that reads it and ReadingsPastDeadlineForTest before and after one write whose
// spelling took the hold path tells whether that write read anything beyond the hold path's. It is
// a test switch: no server path calls it.
func ReadingsForTest() uint64 { return readings.Load() }

var readings atomic.Uint64

var errHoldBound = errors.New("pmdoc: the spelling's place reached its deadline")

type spellBudget struct {
	spellGuard
	place                                      Place
	deadline                                   time.Time
	bound, work, excluded, atStop, under       uint64
	stopped                                    bool
	seen                                       map[int]bool
	unread, firstChoice, hold, stopsAtDeadline bool
	readings, searches                         int
	fitting                                    bool
	tree                                       *Node
	prefix                                     uint64
	blocks                                     int
	inexact, firstPassDone                     bool
	measured                                   bool
	err                                        error
	slowPending                                bool
	write                                      *writeMemo
}

func (u *spellBudget) boundFrom(tree *Node) *spellBudget {
	u.tree = tree
	return u
}

func (u *spellBudget) measuresFirstPass() bool {
	return u != nil && u.tree != nil && !u.firstPassDone
}

func (u *spellBudget) firstWrite(length int, asFirstChoice bool) {
	if u == nil || u.tree == nil || u.firstPassDone {
		return
	}
	if !asFirstChoice {
		u.inexact = true
	}
	if u.blocks > 0 {
		u.prefix += uint64(len("\n\n"))
	}
	u.prefix += uint64(length)
	u.blocks++
}

func (u *spellBudget) endFirstPass(blocks int, exact bool) {
	if u == nil || u.firstPassDone {
		return
	}
	u.firstPassDone = true
	if !exact || u.blocks != blocks {
		u.inexact = true
	}
}

func (u *spellBudget) floor() uint64 {
	if u.inexact {
		return WorkBound(0)
	}
	return WorkBound(int(u.prefix))
}

func (u *spellBudget) measure() {
	u.measured = true
	first, err := firstChoice(u.tree)
	u.tree = nil
	if err != nil {
		u.err, u.bound = err, math.MaxUint64
		return
	}
	u.bound = WorkBound(first.b.Len())
}

func (u *spellBudget) finishBound() error {
	if u.tree != nil {
		if u.firstPassDone && !u.inexact {
			u.bound, u.tree = WorkBound(int(u.prefix)+len("\n")), nil
		} else {
			u.measure()
		}
	}
	return u.err
}

func newSpellBudget(place Place) *spellBudget {
	u := &spellBudget{place: place}
	if place != nil {
		u.deadline = place.Deadline()
	}
	return u
}

func (u *spellBudget) unit() uint64 { return u.work - u.excluded }

func (u *spellBudget) reported() uint64 {
	if u.stopped {
		return u.atStop
	}
	return u.unit()
}

func (u *spellBudget) count(bytes int) {
	if u != nil {
		u.work += uint64(bytes)
	}
}

func (u *spellBudget) firstSeen(index int) bool {
	if u == nil || u.seen[index] {
		return false
	}
	if u.seen == nil {
		u.seen = make(map[int]bool)
	}
	u.seen[index] = true
	return true
}

func (u *spellBudget) mark() uint64 {
	if u == nil {
		return 0
	}
	return u.work
}

func (u *spellBudget) exclude(mark uint64) {
	if u != nil {
		u.excluded += u.work - mark
	}
}

func (u *spellBudget) over() bool {
	if u == nil {
		return false
	}
	if !u.stopped && u.tree != nil {
		if unit := u.unit(); unit <= u.floor() {
			u.under = unit
		} else {
			u.measure()
		}
	}
	if !u.stopped && u.tree == nil && u.bound > 0 {
		if unit := u.unit(); unit > u.bound {
			u.stopped, u.atStop = true, unit
		} else {
			u.under = unit
		}
	}
	if !u.stopped && u.stopsAtDeadline && u.pastDeadline() {
		u.stopped, u.atStop = true, u.unit()
	}
	return u.stopped
}

func (u *spellBudget) pastDeadline() bool {
	return !u.deadline.IsZero() && !time.Now().Before(u.deadline)
}

func (u *spellBudget) isUnread() bool { return u != nil && u.unread }

func (u *spellBudget) atDeadline() error {
	if u != nil && !u.hold && !u.stopsAtDeadline && u.pastDeadline() {
		return errHoldBound
	}
	return nil
}

func (u *spellBudget) judges() bool {
	return u == nil || !u.pastDeadline() && !u.over()
}

func (u *spellBudget) reading(budget *WriteBudget) *WriteBudget {
	budget.spelling = u
	return budget
}

func withSpelling(context parser.Context, u *spellBudget) parser.Context {
	if u != nil {
		context.Set(spellingKey, u)
	}
	return context
}

func (u *spellBudget) firstReading() error {
	if u == nil {
		return nil
	}
	u.waitIfSlowed()
	if err := u.atDeadline(); err != nil {
		return err
	}
	u.read()
	return nil
}

func (u *spellBudget) searching() error {
	if u == nil {
		return nil
	}
	u.waitIfSlowed()
	if err := u.atDeadline(); err != nil {
		return err
	}
	u.read()
	u.searches++
	if u.fitting && u.stopped {
		fitSearchesAfterStop.Add(1)
	}
	if u.place == nil {
		u.guardWithoutPlace()
	} else if err := u.place.Searching(); err != nil {
		u.recordRefusal(err)
	}
	return nil
}

func (u *spellBudget) read() {
	u.readings++
	readings.Add(1)
	if u.hold {
		readingsPastDeadline.Add(1)
	}
}

func (u *spellBudget) waitIfSlowed() {
	if !u.slowPending {
		return
	}
	u.slowPending = false
	wait := time.Duration(slowSpellings.Load())
	if wait <= 0 || u.place == nil {
		return
	}
	if !u.deadline.IsZero() {
		wait = min(wait, time.Until(u.deadline))
	}
	if wait > 0 {
		time.Sleep(wait)
	}
}
