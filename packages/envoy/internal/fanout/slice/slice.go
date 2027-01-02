// Package slice runs one slice of fan-out: it reads the log in order, sends each copy, stores each row
// and moves the slice's place. See README.md for its rules.
package slice

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/fanout/copywrite"
	"github.com/sjawhar/envoy/internal/fanout/logread"
	"github.com/sjawhar/envoy/internal/fanout/look"
	"github.com/sjawhar/envoy/internal/fanout/route"
	"github.com/sjawhar/envoy/internal/fanout/state"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// ErrClaimLost ends Run once another process owns the slice, or nobody does.
var ErrClaimLost = errors.New("slice: another claim stands on the slice")

// ErrStoreChanged ends Run once the log or the mailboxes carry another identity than the slice's place.
var ErrStoreChanged = errors.New("slice: the log or the mailboxes have a new identity")

// ErrOwedAgain says that the slice stored nothing of an owed message, or not all of it: the session's mail
// is owed again from its mark, under the higher turn that Marked has told or is about to tell.
var ErrOwedAgain = errors.New("slice: the session's mail is owed again from its mark")

// ErrNotBehind refuses a new position for a mark that does not stand, or that is about to end.
var ErrNotBehind = errors.New("slice: the session has no standing mark")

// Config names a slice and sets its bounds, each zero field to its default.
type Config struct {
	Slice int
	// RecordsID is the identity of the session records under which list entries are accepted.
	RecordsID string
	// Window is how many log messages above its place the slice reads: 10,000.
	Window int
	// FullFor is how long the slice has read as far ahead as it may while nothing was completed at its place,
	// before it sets the sessions aside that hold it there: 5 s.
	FullFor time.Duration
	// RowWrites is how many sessions' rows are written at once: 64.
	RowWrites int
	// QuietReads is how many quiet sessions' newest copies are read at once before their first row write, and how
	// many rows that the start changed are stored at once without mail for their sessions: 1.
	QuietReads int
	// Hold is how long after the claim the mailbox place stays at or below what the slice has read of the
	// mailboxes, since a former owner's copy can still land: 1,180 s.
	Hold time.Duration
	// PlaceEvery is the least time between two writes of a moving place: 1 s.
	PlaceEvery time.Duration
	// EmptyEvery is the time after which a place with nothing left to read is written again: 1 h.
	EmptyEvery time.Duration
	// AgesEvery is how often the slice reads when each of the eight places was last written: 1 h.
	AgesEvery time.Duration
	// RetryEvery is the wait before a failed read, write or stopped copy is tried again: 1 s.
	RetryEvery time.Duration
	// LossMargin is how long before the first lost entry a store counts as whole after a recovery: 10 min.
	LossMargin time.Duration
}

func (c Config) withDefaults() Config {
	if c.Window <= 0 {
		c.Window = logread.DefaultWindow
	}
	if c.FullFor <= 0 {
		c.FullFor = 5 * time.Second
	}
	if c.RowWrites <= 0 {
		c.RowWrites = 64
	}
	if c.QuietReads <= 0 {
		c.QuietReads = 1
	}
	if c.Hold <= 0 {
		c.Hold = 1180 * time.Second
	}
	if c.PlaceEvery <= 0 {
		c.PlaceEvery = time.Second
	}
	if c.EmptyEvery <= 0 {
		c.EmptyEvery = time.Hour
	}
	if c.AgesEvery <= 0 {
		c.AgesEvery = time.Hour
	}
	if c.RetryEvery <= 0 {
		c.RetryEvery = time.Second
	}
	if c.LossMargin <= 0 {
		c.LossMargin = look.LossMargin
	}
	return c
}

// State reads and writes the slice's keys; *state.State is one.
type State interface {
	Signs
	PlaceTimes
	ReadOwner(ctx context.Context, slice int) (state.Owner, error)
	WritePlace(ctx context.Context, slice int, place native.FanoutPlace, owner state.Owner) (state.Answer, error)
	ReadRow(ctx context.Context, slice int, session string) (native.FanoutRow, uint64, error)
	WriteRow(ctx context.Context, slice int, session string, row native.FanoutRow, revision uint64) (state.Answer, error)
	WriteBehind(ctx context.Context, slice int, session string, mark native.FanoutBehind, owner state.Owner) (state.Answer, error)
	EndBehind(ctx context.Context, slice int, session string, owner state.Owner) (state.Answer, error)
}

// Writer writes copies into the mailboxes; *copywrite.Writer is one, and slices can share it.
type Writer interface {
	Known(session string, seq uint64, at int64) bool
	Recover(session string, before uint64, at int64, condition uint64) bool
	Send(c route.Copy, m route.Message, done func(copywrite.Result))
	TakeBack(session string)
	Missing(seq uint64)
}

// OwnCopies judges a session's own copy where the mailboxes name a lower number; *look.Mailboxes is one.
type OwnCopies interface {
	Search(ctx context.Context, own look.Copy, newest func(context.Context) (uint64, error), wrong func()) (uint64, look.Verdict, error)
	Tail(ctx context.Context, own look.Copy) (look.Verdict, error)
}

// Dependencies are what a slice works with. Mailboxes carries only leader reads of single entries. Without Wakes
// the slice wakes nobody and owes no delivery_ready.
type Dependencies struct {
	// Stands is how long the present connection of Log still stands. Without it that has no end.
	Stands    func() time.Duration
	Log       jetstream.JetStream
	Mailboxes jetstream.JetStream
	State     State
	Writer    Writer
	OwnCopies OwnCopies
	Look      Look
	Lists     ListDecoder
	Visible   route.Visibility
	Routing   []route.Option
	// Renew writes the slice's claim anew, so that a mark write without an answer is refused where it lands
	// late. It is the owning process's own renewal: a claim renewed behind its back looks lost to it.
	Renew func(ctx context.Context, slice int) (state.Owner, error)
	// Marked tells the old-log pass that a session is owed its mail from mark.LogSeq on. It is called again,
	// with a higher turn, where owed copies could not be stored: the pass then starts again from the mark and
	// gives the new turn, so that what it gave before counts for nothing. It runs on the slice's own
	// goroutine and must not block.
	Marked func(session string, mark native.FanoutBehind, turn uint64)
	Wakes  *Wakes
	// History is asked for the lists behind a handover that leads to a name of which the slice has read no list.
	// Without one, such a handover leads nowhere until the log brings that name's next list.
	History History
}

// Row is a stored row and its revision; revision zero is a session without one.
type Row struct {
	Row      native.FanoutRow
	Revision uint64
}

// StoredList is an entry on a session's list subject: as route reads it, and as the log stores it.
type StoredList struct {
	Entry  route.ListEntry
	Raw    json.RawMessage
	Origin ListOrigin

	from uint64
}

// ownSeq is the number at which the log holds the list. An entry of History counts from another one, at which another
// message can stand.
func (l StoredList) ownSeq() uint64 { return cmp.Or(l.Entry.OwnSeq, l.Entry.Seq) }

// ListOrigin is what an entry says of its own origin, and route has no use for: the number in its
// Envoy-List-Before, its first_write, the number of the list in its rests_on, and its from, the log number
// from which a moved session is owed its mail. Zero stands for none.
type ListOrigin struct {
	Before     uint64
	FirstWrite string
	RestsOn    uint64
	From       look.Known
}

// ListDecoder reads a stored list entry as route does, and its ListOrigin.
type ListDecoder interface {
	route.ListDecoder
	ListOrigin(subject string, header map[string][]string, body []byte) (ListOrigin, error)
}

// Start is what a takeover hands to Run, which reads none of it itself. Take fills it.
type Start struct {
	// Owner is the answered claim. All the rest has to be read after its answer.
	Owner state.Owner
	// Taken is when the claim was answered. The hold counts from it, and from the start of Run where it is zero.
	Taken time.Time
	// LogTime is the log leader's clock at Taken, by which the age of a list counts; zero is this machine's.
	LogTime time.Time
	// Place is where the slice goes on, under the stores' present identities. Its Began is nil only where the
	// stored place has none that can be read: every list entry then counts as passed.
	Place native.FanoutPlace
	// Stores are the log and the mailboxes under their complete identities.
	Stores Stores
	// Unread are the log numbers above the place that ended by their age before the slice read them.
	Unread look.Range
	// Rows are the slice's rows by session, as they are stored.
	Rows map[string]Row
	// Behind are the standing marks of the sessions' present stays.
	Behind map[string]native.FanoutBehind
	// Lists are the entries in force at the place and those above it. They cover each session of the slice
	// and each name of another slice whose replacement chain can lead into this one: a name that is missing
	// here has no list until the log brings its next entry.
	Lists []StoredList
	// NotReadable are the sessions of the slice for which Lists lacks an entry that could not be read.
	NotReadable []string

	placed      bool
	fresh       bool
	lost        bool
	written     time.Time
	markWritten map[string]time.Time
	ages        agesRead
	next        int64
	bucket      string
	entries     *entries
	copies      []readMessage
	missing     []uint64
	copiesRead  uint64
	stoodAt     map[string]uint64
	right       int
	limit       *look.Known
	compared    []readMessage
	logLast     uint64
	steps       steps
}

// Counts are what a Runner has done since New. Refused are the copies that the mailboxes refused, each time
// again. Ended are the log messages that ended by their age before they were read: once for the slice, or once
// for each session behind.
type Counts struct {
	Read, Copies, Covered, Rows, OlderRows, Places, Marks, MarksEnded int64
	// RowReads are the reads of a session's newest copy before its first row write, RowsLost the rows found
	// lost, and PassedNewer the rows that named an older list entry than the slice had passed.
	RowReads, RowsLost, PassedNewer int64
	// Looks are the looks at the place and at the notes of loss signs.
	Looks int64
	// HeldBack are the messages that the copy writer held back, since a later one of their session stands.
	HeldBack int64
	// CopiesMissing are the messages of which a session's mailbox holds no copy although a later one of its
	// stay stands there, and CopiesImpossible those of which no copy can be made. The session gets a gap for each.
	CopiesMissing, CopiesImpossible int64
	// MissingCopies are the numbers between the mailboxes' first and last at which their leader gave out no
	// entry in twenty tries.
	MissingCopies  int64
	Refused, Ended int64
	// Forged are the messages refused as forged, by route's reason. Each of the eight slices reads every
	// message, so only the one whose number is the message's number modulo eight counts it: the sum over the
	// slices is the number of messages.
	Forged map[string]int64
	// FormsRefused are the rows, marks and places that could not be written because their own form refused
	// them, each time again.
	FormsRefused int64
	// SearchesUnanswered are the searches for a new session's waiting mail that ended without an answer.
	SearchesUnanswered int64
	// SetAside are the sessions that the slice set aside, each time again, by one of SetAsideCauses.
	SetAside map[string]int64
	// NoBorder are the daemon instructions that no session got because no border of instructions is set.
	NoBorder int64
}

type counters struct {
	read, copies, covered, rows, olderRows, places, marks, marksEnded                      atomic.Int64
	rowReads, rowsLost, passedNewer, looks, heldBack, missing, copyMissing, copyImpossible atomic.Int64
	refused, ended, formsRefused, searchesUnanswered, noBorder                             atomic.Int64
	forged, setAside                                                                       countByReason
}

func (c *counters) endedByAge(first, last uint64) {
	if first <= last {
		c.ended.Add(int64(last - first + 1))
	}
}

// Runner runs one slice for one claim.
type Runner struct {
	cfg   Config
	d     Dependencies
	queue *queue
	count counters
	holds holds
	own   *OwnMail
	core  *core

	done chan struct{}
}

// New prepares a slice. It reads and writes nothing.
func New(cfg Config, d Dependencies) *Runner {
	r := &Runner{cfg: cfg.withDefaults(), d: d, queue: newQueue(), own: &OwnMail{js: d.Log, waiting: make(map[string][]uint64)}, done: make(chan struct{})}
	r.core = newCore(r)
	return r
}

// Run runs the slice until ctx ends, the slice is given back (ErrGiven) or it cannot go on, and returns the reason: ErrClaimLost,
// ErrStoreChanged, ErrRowContradicts, ErrReadOtherwise or state.ErrOwnerNumberLowered, each of which needs a new claim. It ends
// at once: a copy that is under way can still land, and the next owner finds it. A Runner runs once.
func (r *Runner) Run(ctx context.Context, start Start) error {
	defer close(r.done)
	return r.core.run(ctx, start)
}

// Counts is what the slice has done so far.
func (r *Runner) Counts() Counts {
	return Counts{
		Read: r.count.read.Load(), Copies: r.count.copies.Load(), Covered: r.count.covered.Load(),
		Rows: r.count.rows.Load(), OlderRows: r.count.olderRows.Load(), Places: r.count.places.Load(),
		Marks: r.count.marks.Load(), MarksEnded: r.count.marksEnded.Load(),
		RowReads: r.count.rowReads.Load(), RowsLost: r.count.rowsLost.Load(), PassedNewer: r.count.passedNewer.Load(), Looks: r.count.looks.Load(),
		HeldBack: r.count.heldBack.Load(), CopiesMissing: r.count.copyMissing.Load(), CopiesImpossible: r.count.copyImpossible.Load(), MissingCopies: r.count.missing.Load(),
		Refused: r.count.refused.Load(), Ended: r.count.ended.Load(), Forged: r.count.forged.all(),
		FormsRefused: r.count.formsRefused.Load(), SearchesUnanswered: r.count.searchesUnanswered.Load(), SetAside: r.count.setAside.all(), NoBorder: r.count.noBorder.Load(),
	}
}

// Owed takes from the old-log pass every copy that one owed message gives a session that is behind, and none
// where no copy of it can be made: the session then gets a gap in its place. The
// calls for a session come in the log's order. The slice skips a copy that the session already has. It
// calls done once, on its own goroutine, which done must not block: with nil once every copy of the message
// has its stored row, and with ErrOwedAgain where the message is owed again. Once Run ends, done may never
// be called.
func (r *Runner) Owed(session string, turn uint64, m route.Message, copies []route.Copy, done func(error)) {
	r.queue.put(func() { r.core.owed(session, turn, m, copies, done) })
}

// Read takes each message that the old-log pass reads, before any copy of it, so that the look at the log
// compares it too. It does not block.
func (r *Runner) Read(m route.Message) {
	known := look.Known{LogID: m.LogID, Seq: m.Seq, StoredAt: m.StoredAt}
	digest := digestOf(known, &m)
	r.queue.put(func() { r.core.reads.add(readMessage{Known: known, digest: digest}) })
}

// CaughtUp says that the pass gave a session everything it is owed through log number through. Where that
// is all the slice has read, the session gets its mail live again and joined is true; its mark ends after
// the last owed copy and its row are stored. Otherwise the pass goes on up to read and asks again. A slice
// that has not read the mark's list yet takes no session back: it counts that list only from its own number,
// and the mark can count it from an earlier one. An older turn gets ErrOwedAgain.
func (r *Runner) CaughtUp(ctx context.Context, session string, turn, through uint64) (joined bool, read uint64, err error) {
	type answer struct {
		joined bool
		read   uint64
		err    error
	}
	answered := make(chan answer, 1)
	r.queue.put(func() {
		joined, read, err := r.core.caughtUp(session, turn, through)
		answered <- answer{joined, read, err}
	})
	select {
	case a := <-answered:
		return a.joined, a.read, a.err
	case <-ctx.Done():
		return false, 0, ctx.Err()
	}
}

// Standing gives the end of the log's completed prefix, which can be above the stored place, and the stored
// marks of the sessions that are behind. The slice's own goroutine answers, so a slice that hangs or has
// ended gives no answer before ctx ends.
func (r *Runner) Standing(ctx context.Context) (place uint64, behind map[string]native.FanoutBehind, err error) {
	type answer struct {
		place  uint64
		behind map[string]native.FanoutBehind
	}
	answered := make(chan answer, 1)
	r.queue.put(func() {
		place, behind := r.core.standing()
		answered <- answer{place, behind}
	})
	select {
	case a := <-answered:
		return a.place, a.behind, nil
	case <-ctx.Done():
		return 0, nil, ctx.Err()
	}
}

// RewriteBehind stores a later position of a session's standing mark and returns once it is stored. The
// position must not pass a message for which Owed has not called done with nil: a new owner starts there.
func (r *Runner) RewriteBehind(ctx context.Context, session string, mark native.FanoutBehind) error {
	answered := make(chan error, 1)
	r.queue.put(func() { r.core.rewriteMark(session, mark, func(err error) { answered <- err }) })
	select {
	case err := <-answered:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}
