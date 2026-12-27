// Package rolemailbox keeps messages for an owner until a receipt, a refusal or their age ends them.
// A copy that is in the store is unread, so nothing records how far a reader got. The package
// knows no kind of owner: it asks a Reader and an Ender what only the owner can say.
package rolemailbox

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/errgroup"
)

// The errors of a Box and of a Store. Each error of a Store is one of them.
var (
	// ErrTryAgain says that nobody knows the answer now. A write that ended so may have
	// happened, and may still happen. The same call again is safe.
	ErrTryAgain = errors.New("role mailbox: no certain answer now, try again")
	// ErrFull says that the store has no room. Nothing was stored, and nothing was dropped.
	ErrFull = errors.New("role mailbox: the store is full")
	// ErrGone says that no copy with this id is stored.
	ErrGone = errors.New("role mailbox: the copy is gone")
	// ErrTooLarge says that a copy can never be stored, or never be handed out, at its size.
	ErrTooLarge = errors.New("role mailbox: the copy is too large")
	// ErrUnreadable says that a copy is stored and that the store cannot read it. Only a repair
	// of the store, or a release that knows its form, brings it back.
	ErrUnreadable = errors.New("role mailbox: the copy is stored but cannot be read")
	// ErrInvalid says that a request names no single copy, or a record that cannot be stored as
	// it is. Nothing was sent.
	ErrInvalid = errors.New("role mailbox: the request is not valid")
)

// Name is a mailbox: the subject of its copies without their last word.
type Name string

// ID is the last word of a copy's subject. The owner makes it, and it is the same for each try
// to store one message.
type ID string

// New is a copy to store. Meta is the owner's record of it, which the package stores and never
// reads.
type New struct {
	ID ID
	// First is zero for a new message, whose age counts from the store's time. A copy that a
	// move brings keeps the time that it had.
	First time.Time
	Meta  map[string]string
	Body  []byte
}

// Ref names one stored copy. A receipt gives it back.
type Ref struct {
	ID       ID
	Sequence uint64
}

// Copy is a stored copy. First is the store's time, or the time that a move kept.
type Copy struct {
	Ref
	First time.Time
	Meta  map[string]string
	Body  []byte
}

// Stored is the copy that Put wrote, or the one that it found.
type Stored struct {
	Ref
	Found bool
}

// Page holds copies in stored order.
type Page struct {
	Copies []Copy
	// Next is where the next page starts: the sequence of the last copy that this page looked
	// at, hidden ones included.
	Next uint64
	// More says that the page stopped before the end and that reading on at once makes sense.
	// Next is then above the sequence that this page started after.
	More bool
	// Unsure says that the page ended before a copy that nobody can judge now. More is false
	// then, since the same question at once would get the same answer. The reader comes back
	// later, and no later copy has overtaken this one.
	Unsure bool
	// Hidden counts the copies that the reader may not see. Unreadable counts those of the whole
	// mailbox that cannot be read: their place in the order is not known.
	Hidden, Unreadable int
}

// Mailbox is a mailbox that holds a copy.
type Mailbox struct {
	Name Name
	// First is the copy with the lowest sequence, and zero if no copy can be read.
	First Ref
	// Due says that a copy is over the age limit, so that Expire has work.
	Due        bool
	Unreadable int
}

// Reason is the reader's own text of a refusal, handed on unread.
type Reason string

// End is how a copy ended without a receipt: by its age, or refused with a reason.
type End struct {
	Expired bool
	Reason  Reason
}

// Outcome is what a receipt or a refusal did.
type Outcome uint8

const (
	// Ended says that this call ended the copy.
	Ended Outcome = iota + 1
	// Gone says that the copy had ended before.
	Gone
	// NotAllowed says that the reader may not see the copy, which stays.
	NotAllowed
)

// Act is what a request wants to do.
type Act uint8

const (
	// Read is a page.
	Read Act = iota + 1
	// ConfirmCopy is a receipt.
	ConfirmCopy
	// RefuseCopy is a refusal.
	RefuseCopy
)

// Answer is an owner's word. The zero value refuses nothing and ends nothing.
type Answer uint8

const (
	// Unknown says that nobody can say now.
	Unknown Answer = iota
	// Yes allows it.
	Yes
	// No refuses it.
	No
)

// Reader answers for one request. The caller makes one for each request, so it knows who asks.
type Reader interface {
	// MayAct returns nil if the request may do this now. The package hands every error back as
	// it is.
	MayAct(ctx context.Context, do Act) error
	// MaySee says whether the request may see this copy.
	MaySee(ctx context.Context, c Copy) Answer
}

// Ender does what has to happen before a copy without a receipt is deleted. An error keeps the
// copy. An error that is ErrUnreadable says that the owner cannot read its own record of the copy.
// Each method can be called more than once for one copy. Neither writes into the stream
// whose copies it ends: once that stream is full, nothing could end there any more, and only an
// end makes room.
type Ender interface {
	// Tell tells the sender how the copy ended.
	Tell(ctx context.Context, c Copy, e End) error
	// NoteGap notes for the owner that a copy ended unread.
	NoteGap(ctx context.Context, c Copy) error
}

// Store is the stream that holds the copies. Every answer comes from its leader, and a call ends
// within five seconds while there is none. A stream that stands still for three seconds makes a
// call late and does nothing twice. rolemailboxtest holds the cases that each Store passes.
type Store interface {
	// Identity is the random value that names the stream since it was made or restored.
	Identity(ctx context.Context) (string, error)
	// Put stores a message if its subject holds none, and else returns the one that is there.
	Put(ctx context.Context, subject string, header map[string]string, body []byte) (Stored, error)
	// Read reads the message of one subject.
	Read(ctx context.Context, subject string) (Copy, error)
	// Subjects lists the subjects one word below a name, or every subject for an empty name.
	Subjects(ctx context.Context, of Name) ([]string, error)
	// End deletes the message of one subject, unless the message there now has a higher
	// sequence. It returns ErrGone if there was nothing to delete, and ErrInvalid for a subject
	// that Parse refuses or a sequence of 0: that request could empty every mailbox.
	End(ctx context.Context, subject string, sequence uint64) error
}

// Fits is the number of bytes that a copy takes in the caller's answer, its sequence and its time
// counted at their longest.
type Fits func(c Copy) int

// Box stores, reads and ends the copies of one Store. Set each exported field before the first
// call.
type Box struct {
	Store Store
	Now   func() time.Time
	// MaxAge is the age at which Expire ends a copy.
	MaxAge time.Duration
	// PageBytes is the most that the copies of one page take, by Fits. Put refuses a copy that
	// takes more alone.
	PageBytes int
	Fits      Fits

	mu   sync.Mutex
	seen map[string]seen
}

const (
	pageCopies  = 100
	readsAtOnce = 16
)

type seen struct {
	sequence uint64
	first    time.Time
}

// Identity is the random value that names this stream since it was made or restored.
func (b *Box) Identity(ctx context.Context) (string, error) {
	return b.Store.Identity(ctx)
}

// Put stores a copy once. If a copy with the same id is still there, that copy is the answer.
func (b *Box) Put(ctx context.Context, to Name, c New) (Stored, error) {
	subject, err := Subject(to, c.ID)
	if err != nil {
		return Stored{}, err
	}
	header, err := Header(c)
	if err != nil {
		return Stored{}, err
	}
	if size := b.Fits(Copy{Ref: Ref{ID: c.ID}, First: c.First, Meta: c.Meta, Body: c.Body}); size > b.PageBytes {
		return Stored{}, fmt.Errorf("%w: it takes %d bytes of a page of %d", ErrTooLarge, size, b.PageBytes)
	}
	return b.Store.Put(ctx, subject, header, c.Body)
}

// Find reads the copy with this id. A caller asks before it refuses a message that may have been
// stored already.
func (b *Box) Find(ctx context.Context, of Name, id ID) (Copy, error) {
	subject, err := Subject(of, id)
	if err != nil {
		return Copy{}, err
	}
	return b.Store.Read(ctx, subject)
}

// Page reads the copies after a sequence, in stored order. It looks at no more than 100 and hands
// out those that the reader may see, so it can be empty with More set.
func (b *Box) Page(ctx context.Context, of Name, r Reader, after uint64) (Page, error) {
	if err := r.MayAct(ctx, Read); err != nil {
		return Page{}, err
	}
	page := Page{Next: after}
	var lowest []Copy
	err := b.Each(ctx, of, func(c Copy, unreadable error) {
		if unreadable != nil {
			page.Unreadable++
			return
		}
		if c.Sequence <= after {
			return
		}
		at, _ := slices.BinarySearchFunc(lowest, c.Sequence, func(c Copy, sequence uint64) int { return cmp.Compare(c.Sequence, sequence) })
		lowest = slices.Insert(lowest, at, c)
		if len(lowest) > pageCopies {
			lowest = slices.Delete(lowest, pageCopies, len(lowest))
			page.More = true
		}
	})
	if err != nil {
		return Page{}, err
	}
	bytes := 0
	for _, c := range lowest {
		switch r.MaySee(ctx, c) {
		case Yes:
			bytes += b.Fits(c)
			if bytes > b.PageBytes && len(page.Copies) > 0 {
				page.More = true
				return page, nil
			}
			page.Copies = append(page.Copies, c)
		case No:
			page.Hidden++
		default:
			page.More, page.Unsure = false, true
			return page, nil
		}
		page.Next = c.Sequence
	}
	return page, nil
}

// Each gives every copy of a mailbox once, in no order, or the error of one that cannot be read. It
// calls take for one copy at a time. After an error, take may have missed copies. It is for the
// owner of the box, so it asks no Reader.
func (b *Box) Each(ctx context.Context, of Name, take func(c Copy, unreadable error)) error {
	subjects, err := b.list(ctx, of)
	if err != nil {
		return err
	}
	return b.readEach(ctx, subjects, func(_ string, c Copy, err error) { take(c, err) })
}

func (b *Box) list(ctx context.Context, of Name) ([]string, error) {
	subjects, err := b.Store.Subjects(ctx, of)
	return slices.DeleteFunc(subjects, func(subject string) bool {
		_, _, ok := Parse(subject)
		return !ok
	}), err
}

func (b *Box) readEach(ctx context.Context, subjects []string, take func(subject string, c Copy, unreadable error)) error {
	var mu sync.Mutex
	group, reading := errgroup.WithContext(ctx)
	group.SetLimit(readsAtOnce)
	for _, subject := range subjects {
		if reading.Err() != nil {
			break
		}
		group.Go(func() error {
			c, err := b.Store.Read(reading, subject)
			switch {
			case errors.Is(err, ErrGone):
				return nil
			case err != nil && !errors.Is(err, ErrUnreadable):
				return err
			}
			mu.Lock()
			defer mu.Unlock()
			take(subject, c, err)
			return nil
		})
	}
	if err := group.Wait(); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("%w: %w", ErrTryAgain, err)
	}
	return nil
}

// Confirm ends a copy by its receipt.
func (b *Box) Confirm(ctx context.Context, of Name, r Reader, c Ref) (Outcome, error) {
	return b.settle(ctx, of, r, ConfirmCopy, c, func(subject string, c Copy) error {
		return b.Store.End(ctx, subject, c.Sequence)
	})
}

// Refuse ends a copy that its reader can never take. It tells the sender first.
func (b *Box) Refuse(ctx context.Context, of Name, r Reader, e Ender, c Ref, why Reason) (Outcome, error) {
	return b.settle(ctx, of, r, RefuseCopy, c, func(subject string, c Copy) error {
		return b.end(ctx, e, subject, c, End{Reason: why})
	})
}

func (b *Box) settle(ctx context.Context, of Name, r Reader, do Act, c Ref, end func(subject string, c Copy) error) (Outcome, error) {
	if err := r.MayAct(ctx, do); err != nil {
		return 0, err
	}
	subject, err := Subject(of, c.ID)
	if err != nil {
		return 0, err
	}
	stored, err := b.Store.Read(ctx, subject)
	switch {
	case errors.Is(err, ErrGone) || err == nil && stored.Sequence != c.Sequence:
		return Gone, nil
	case err != nil:
		return 0, err
	}
	switch r.MaySee(ctx, stored) {
	case Yes:
	case No:
		return NotAllowed, nil
	default:
		return 0, fmt.Errorf("%w: nobody can say whether the reader may see copy %s", ErrTryAgain, c.ID)
	}
	err = end(subject, stored)
	switch {
	case errors.Is(err, ErrGone):
		return Gone, nil
	case err != nil:
		return 0, err
	}
	return Ended, nil
}

func (b *Box) end(ctx context.Context, e Ender, subject string, c Copy, how End) error {
	if err := e.Tell(ctx, c, how); err != nil {
		return fmt.Errorf("%w: the sender of copy %s was not told: %w", ErrTryAgain, c.ID, err)
	}
	if how.Expired {
		if err := e.NoteGap(ctx, c); err != nil {
			return fmt.Errorf("%w: the gap of copy %s was not noted: %w", ErrTryAgain, c.ID, err)
		}
	}
	return b.Store.End(ctx, subject, c.Sequence)
}

// Expire ends each copy of a mailbox that has reached MaxAge: it tells the sender, notes the gap,
// then deletes. It goes on after a copy that fails, and returns the first error at the end. A copy
// that the store or its owner cannot read stays and counts as unreadable: nobody knows whom to tell.
func (b *Box) Expire(ctx context.Context, of Name, e Ender) (ended, unreadable int, err error) {
	subjects, err := b.list(ctx, of)
	if err != nil {
		return 0, 0, err
	}
	now := b.Now()
	for _, subject := range subjects {
		c, failed := b.Store.Read(ctx, subject)
		if failed == nil && b.due(c.First, now) {
			if failed = b.end(ctx, e, subject, c, End{Expired: true}); failed == nil {
				ended++
			}
		}
		switch {
		case failed == nil || errors.Is(failed, ErrGone):
		case errors.Is(failed, ErrUnreadable):
			unreadable++
		case err == nil:
			err = failed
		}
	}
	return ended, unreadable, err
}

func (b *Box) due(first, now time.Time) bool { return !now.Before(first.Add(b.MaxAge)) }

// Waiting lists the mailboxes that hold a copy, in the order of their names. It reads each copy
// once and remembers its age, so a pass that runs each minute does not read all waiting mail each
// time. A copy that looks due by that memory is read again before its mailbox is Due.
func (b *Box) Waiting(ctx context.Context) ([]Mailbox, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	subjects, err := b.list(ctx, "")
	if err != nil {
		return nil, err
	}
	now := b.Now()
	known := make(map[string]seen, len(subjects))
	var unknown []string
	for _, subject := range subjects {
		if was, ok := b.seen[subject]; ok && !b.due(was.first, now) {
			known[subject] = was
		} else {
			unknown = append(unknown, subject)
		}
	}
	b.seen = known
	unreadable := map[string]bool{}
	err = b.readEach(ctx, unknown, func(subject string, c Copy, err error) {
		if err != nil {
			unreadable[subject] = true
			return
		}
		known[subject] = seen{c.Sequence, c.First}
	})
	if err != nil {
		return nil, err
	}
	boxes := map[Name]Mailbox{}
	for _, subject := range subjects {
		of, id, _ := Parse(subject)
		box := boxes[of]
		box.Name = of
		if c, ok := known[subject]; ok {
			if box.First.Sequence == 0 || c.sequence < box.First.Sequence {
				box.First = Ref{id, c.sequence}
			}
			box.Due = box.Due || b.due(c.first, now)
		} else if unreadable[subject] {
			box.Unreadable++
		} else {
			continue
		}
		boxes[of] = box
	}
	return slices.SortedFunc(maps.Values(boxes), func(a, b Mailbox) int { return strings.Compare(string(a.Name), string(b.Name)) }), nil
}
