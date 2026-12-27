// Package rolemailbox keeps the messages of each role until a receipt, a refusal or their age ends
// them. A copy that is in the store is unread, so nothing records how far a reader got. The package
// knows no lease and no project: it asks a Reader and an Ender what only the role service can say.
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
	"unique"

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
	// ErrInvalid says that a request names no single copy. Nothing was sent.
	ErrInvalid = errors.New("role mailbox: the request is not valid")
)

// Name is a mailbox: the subject of its copies without their last word.
type Name string

// ID is the last word of a copy's subject. It is the same for each try to store one message.
type ID string

// Parse splits the subject of a copy into its mailbox and its id. A copy has seven words,
// notifications.envoy.mailbox.role.<project>.<role>.<id>. Every other subject is no copy, such as
// the operator's message notifications.envoy.mailbox.role.hold.barrier, which stands in the same
// stream during a maintenance stop.
func Parse(subject string) (of Name, id ID, ok bool) {
	words := 0
	for word := range strings.SplitSeq(subject, ".") {
		if word == "" || strings.ContainsAny(word, "*> \t\r\n") {
			return "", "", false
		}
		words++
	}
	if words != 7 {
		return "", "", false
	}
	cut := strings.LastIndexByte(subject, '.')
	return Name(subject[:cut]), ID(subject[cut+1:]), true
}

func subjectOf(of Name, id ID) (string, error) {
	subject := string(of) + "." + string(id)
	if _, _, ok := Parse(subject); !ok {
		return "", fmt.Errorf("%w: %q is not the subject of one copy", ErrInvalid, subject)
	}
	return subject, nil
}

// Ref names one stored copy. A receipt gives it back.
type Ref struct {
	ID       ID
	Sequence uint64
}

// Copy is a stored copy. First is the store's time. Meta is what Put stored beside the body, and the
// store can add fields of its own.
type Copy struct {
	Ref
	First time.Time
	Meta  map[string]string
	Body  []byte
}

// Page holds copies in stored order.
type Page struct {
	Copies []Copy
	// Next is where the next page starts: the sequence of the last copy that this page looked
	// at, hidden ones included.
	Next uint64
	// More says that the page stopped before the end and that reading on at once makes sense. It is
	// false before a copy that nobody can judge now, since the same question at once would get the
	// same answer. No later copy has overtaken that one.
	More bool
}

// Waits is what the box remembers of a copy.
type Waits struct {
	Ref
	First time.Time
	Note  string
}

// Mailbox is a mailbox that holds a copy.
type Mailbox struct {
	Name Name
	// Copies are those that can be read, in stored order.
	Copies []Waits
	// Due says that a copy is over the age limit, so that Expire has work.
	Due        bool
	Unreadable int
}

// End is how a copy ended without a receipt: by its age, or refused for the reason of its reader.
type End struct {
	Expired bool
	Reason  string
}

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
	// MayAct returns nil if the request may read or end copies now. The package hands every error
	// back as it is.
	MayAct(ctx context.Context) error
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
	// Put stores a message if its subject holds none. One that is there stays as it is, and that is
	// a success if it can be read.
	Put(ctx context.Context, subject string, meta map[string]string, body []byte) error
	// Read reads the message of one subject.
	Read(ctx context.Context, subject string) (Copy, error)
	// Subjects lists the subjects one word below a name, or every subject for an empty name.
	Subjects(ctx context.Context, of Name) ([]string, error)
	// End deletes the message of one subject, unless the message there now has a higher
	// sequence. It returns ErrGone if there was nothing to delete, and ErrInvalid for a subject
	// that Parse refuses or a sequence of 0: that request could empty every mailbox.
	End(ctx context.Context, subject string, sequence uint64) error
}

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
	// Fits is the number of bytes that a copy takes in the caller's answer, its sequence and its
	// time counted at their longest.
	Fits func(c Copy) int
	// Note says what the caller has to know of a copy that waits. Copies with the same note share it in
	// memory. An error counts the copy as unreadable.
	Note func(c Copy) (string, error)

	mu   sync.Mutex
	seen map[Name]map[ID]seen
}

// seen is what the box remembers of a copy. A copy never changes. One that ended and was stored again has
// a new sequence, which the box learns when a page reads it.
type seen struct {
	sequence uint64
	first    time.Time
	note     unique.Handle[string]
}

const (
	pageCopies  = 100
	readsAtOnce = 16
)

// Identity is the random value that names this stream since it was made or restored.
func (b *Box) Identity(ctx context.Context) (string, error) {
	return b.Store.Identity(ctx)
}

// Put stores a copy once. A copy with the same id that is still there stays as it is.
func (b *Box) Put(ctx context.Context, to Name, id ID, meta map[string]string, body []byte) error {
	subject, err := subjectOf(to, id)
	if err != nil {
		return err
	}
	if size := b.Fits(Copy{Ref: Ref{ID: id}, Meta: meta, Body: body}); size > b.PageBytes {
		return fmt.Errorf("%w: it takes %d bytes of a page of %d", ErrTooLarge, size, b.PageBytes)
	}
	return b.Store.Put(ctx, subject, meta, body)
}

// Find reads the copy with this id. A caller asks before it refuses a message that may have been
// stored already.
func (b *Box) Find(ctx context.Context, of Name, id ID) (Copy, error) {
	subject, err := subjectOf(of, id)
	if err != nil {
		return Copy{}, err
	}
	return b.Store.Read(ctx, subject)
}

// Page reads the copies after a sequence, in stored order. It looks at no more than 100 and hands
// out those that the reader may see, so it can be empty with More set. The order comes from memory, and
// each copy is read again before it is handed out.
func (b *Box) Page(ctx context.Context, of Name, r Reader, after uint64) (Page, error) {
	if err := r.MayAct(ctx); err != nil {
		return Page{}, err
	}
	page := Page{Next: after}
	var copies []Copy
	var next []Waits
	for changed := true; changed; {
		boxes, err := b.Waiting(ctx, of)
		if err != nil {
			return Page{}, err
		}
		next = nil
		for _, box := range boxes {
			at, _ := slices.BinarySearchFunc(box.Copies, after+1, func(w Waits, sequence uint64) int { return cmp.Compare(w.Sequence, sequence) })
			next = box.Copies[at:]
		}
		page.More = len(next) > pageCopies
		next = next[:min(len(next), pageCopies)]
		copies, changed, err = b.readPage(ctx, of, next)
		if err != nil {
			return Page{}, err
		}
	}
	bytes := 0
	for _, c := range copies {
		switch r.MaySee(ctx, c) {
		case Yes:
			bytes += b.Fits(c)
			if bytes > b.PageBytes && len(page.Copies) > 0 {
				page.More = true
				return page, nil
			}
			page.Copies = append(page.Copies, c)
		case No:
		default:
			page.More = false
			return page, nil
		}
		page.Next = c.Sequence
	}
	if len(next) > 0 {
		page.Next = next[len(next)-1].Sequence
	}
	return page, nil
}

// readPage reads these copies, in their order. It says whether one of them is another one than the box
// remembered, which it corrects.
func (b *Box) readPage(ctx context.Context, of Name, waits []Waits) (copies []Copy, changed bool, err error) {
	remembered := make(map[ID]uint64, len(waits))
	subjects := make([]string, len(waits))
	for i, w := range waits {
		remembered[w.ID], subjects[i] = w.Sequence, string(of)+"."+string(w.ID)
	}
	err = b.readEach(ctx, subjects, func(_ string, c Copy, unreadable error) {
		if unreadable == nil {
			copies = append(copies, c)
			changed = changed || c.Sequence != remembered[c.ID]
		}
	})
	slices.SortFunc(copies, func(a, b Copy) int { return cmp.Compare(a.Sequence, b.Sequence) })
	return copies, changed, err
}

func (b *Box) list(ctx context.Context, of Name) ([]string, error) {
	subjects, err := b.Store.Subjects(ctx, of)
	return slices.DeleteFunc(subjects, func(subject string) bool {
		_, _, ok := Parse(subject)
		return !ok
	}), err
}

// readEach reads these copies, and remembers each one that it can read. It calls take for one copy at a
// time, with the error of one that cannot be read, and not for one that is gone. After an error, take may
// have missed copies.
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
			case err == nil:
				err = b.remember(subject, c)
			case !errors.Is(err, ErrUnreadable):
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

func (b *Box) remember(subject string, c Copy) error {
	note, err := b.Note(c)
	if err != nil {
		return err
	}
	of, id, _ := Parse(subject)
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.seen[of] == nil {
		if b.seen == nil {
			b.seen = map[Name]map[ID]seen{}
		}
		b.seen[Name(strings.Clone(string(of)))] = map[ID]seen{}
	}
	b.seen[of][ID(strings.Clone(string(id)))] = seen{c.Sequence, c.First, unique.Make(note)}
	return nil
}

// Confirm ends a copy by its receipt. It is false without an error for a copy that is gone, and for
// one that the reader may not see, which stays.
func (b *Box) Confirm(ctx context.Context, of Name, r Reader, c Ref) (ended bool, err error) {
	return b.settle(ctx, of, r, c, func(subject string, c Copy) error {
		return b.Store.End(ctx, subject, c.Sequence)
	})
}

// Refuse ends a copy that its reader can never take. It tells the sender first, and answers as Confirm.
func (b *Box) Refuse(ctx context.Context, of Name, r Reader, e Ender, c Ref, why string) (ended bool, err error) {
	return b.settle(ctx, of, r, c, func(subject string, c Copy) error {
		return b.end(ctx, e, subject, c, End{Reason: why})
	})
}

func (b *Box) settle(ctx context.Context, of Name, r Reader, c Ref, end func(subject string, c Copy) error) (bool, error) {
	if err := r.MayAct(ctx); err != nil {
		return false, err
	}
	subject, err := subjectOf(of, c.ID)
	if err != nil {
		return false, err
	}
	stored, err := b.Store.Read(ctx, subject)
	if err == nil && stored.Sequence == c.Sequence {
		switch r.MaySee(ctx, stored) {
		case Yes:
			err = end(subject, stored)
			if err == nil {
				return true, nil
			}
		case No:
		default:
			err = fmt.Errorf("%w: nobody can say whether the reader may see copy %s", ErrTryAgain, c.ID)
		}
	}
	if errors.Is(err, ErrGone) {
		return false, nil
	}
	return false, err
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

// Waiting lists the mailboxes that hold a copy, in the order of their names, or the one of this name. A
// copy never changes, so each one is read once and then remembered: a call reads only what is new, what it
// could not read before, and what looks due. Nothing may be ended by what Waiting says. A copy that ended
// and was stored again between two calls is given as it was.
func (b *Box) Waiting(ctx context.Context, of Name) ([]Mailbox, error) {
	subjects, err := b.list(ctx, of)
	if err != nil {
		return nil, err
	}
	now := b.Now()
	unknown := b.unknown(subjects, now)
	missing := make(map[string]bool, len(unknown))
	for _, subject := range unknown {
		missing[subject] = true
	}
	unreadable := map[Name]int{}
	err = b.readEach(ctx, unknown, func(subject string, _ Copy, err error) {
		if err == nil {
			delete(missing, subject)
			return
		}
		name, _, _ := Parse(subject)
		unreadable[name]++
	})
	if err != nil {
		return nil, err
	}
	boxes := map[Name]Mailbox{}
	for name, n := range unreadable {
		boxes[name] = Mailbox{Name: name, Unreadable: n}
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	listed := map[Name]map[ID]bool{}
	for _, subject := range subjects {
		name, id, _ := Parse(subject)
		s, known := b.seen[name][id]
		if !known || missing[subject] {
			continue
		}
		if listed[name] == nil {
			listed[name] = map[ID]bool{}
		}
		listed[name][id] = true
		box := boxes[name]
		box.Name, box.Due = name, box.Due || b.due(s.first, now)
		box.Copies = append(box.Copies, Waits{Ref{id, s.sequence}, s.first, s.note.Value()})
		boxes[name] = box
	}
	for name, copies := range b.seen {
		if of == "" || of == name {
			maps.DeleteFunc(copies, func(id ID, _ seen) bool { return !listed[name][id] })
			if len(copies) == 0 {
				delete(b.seen, name)
			}
		}
	}
	waiting := slices.SortedFunc(maps.Values(boxes), func(a, b Mailbox) int { return cmp.Compare(a.Name, b.Name) })
	for _, box := range waiting {
		slices.SortFunc(box.Copies, func(a, b Waits) int { return cmp.Compare(a.Sequence, b.Sequence) })
	}
	return waiting, nil
}

// unknown are the subjects that the box has to read: it does not remember them, or they look due.
func (b *Box) unknown(subjects []string, now time.Time) []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.DeleteFunc(slices.Clone(subjects), func(subject string) bool {
		name, id, _ := Parse(subject)
		s, known := b.seen[name][id]
		return known && !b.due(s.first, now)
	})
}
