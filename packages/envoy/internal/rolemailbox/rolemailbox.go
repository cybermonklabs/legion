// Package rolemailbox keeps the messages of each role until a receipt, a refusal or their age ends
// them. A copy that is in the store is unread, so nothing records how far a reader got. The package
// knows no lease and no project: it asks a Reader and an Ender what only the role service can say. The
// Ender also decides which end of a copy stands, so a receipt and the age of one copy never both end it.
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

	"github.com/sjawhar/envoy/internal/contracts"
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
	// ErrThere is the answer of a Store to a put on a subject that holds a message already. Nothing was stored.
	ErrThere = errors.New("role mailbox: a message with this id is there already")
	// ErrCutOff is the answer of a Store to a put whose Cutoff is not the last one of its group any more, or that could
	// not be compared in time. Nothing was stored, and nothing of that put will be.
	ErrCutOff = errors.New("role mailbox: another cutoff stands, or is on its way")
	// ErrTooLarge says that a copy can never be stored, or never be handed out, at its size.
	ErrTooLarge = errors.New("role mailbox: the copy is too large")
	// ErrUnreadable says that a copy is stored and that the store cannot read it. Only a repair
	// of the store, or a release that knows its form, brings it back.
	ErrUnreadable = errors.New("role mailbox: the copy is stored but cannot be read")
	// ErrForeign says that a message is no copy: nothing that Put stores looks like it.
	ErrForeign = errors.New("role mailbox: the message is none of ours")
	// ErrInvalid says that a request names no single copy. Nothing was sent.
	ErrInvalid = errors.New("role mailbox: the request is not valid")
)

// Name is a mailbox: the subject of its copies without their last word.
type Name string

// ID is the last word of a copy's subject. It is the same for each try to store one message.
type ID string

// Parse splits the subject of a copy into its mailbox and its id. A copy has seven words,
// notifications.envoy.mailbox.role.<project>.<role>.<id>. Every other subject is no copy.
func Parse(subject string) (of Name, id ID, ok bool) {
	if !Literal(subject) || strings.Count(subject, ".") != 6 {
		return "", "", false
	}
	cut := strings.LastIndexByte(subject, '.')
	return Name(subject[:cut]), ID(subject[cut+1:]), true
}

// Literal says whether a subject names one subject alone: it has no wildcard and no empty word.
func Literal(subject string) bool {
	for word := range strings.SplitSeq(subject, ".") {
		if word == "" || strings.ContainsAny(word, "*> \t\r\n") {
			return false
		}
	}
	return true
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
// store can add fields of its own. It is empty for a message that no client surely wrote, whatever its
// header says, so such a message is never taken for a copy.
type Copy struct {
	Ref
	First time.Time
	Meta  map[string]string
	Body  []byte
}

// Cutoff is the last cutoff of a group of roles in the part of a mailbox. Number is the one of the move that wrote
// it, 0 for an empty one, for a message that no mover wrote, and where none stands. Sequence is where it is stored, 0
// where none stands.
type Cutoff struct {
	Group    contracts.CutoffGroup
	Number   uint64
	Sequence uint64
}

// Page holds copies in stored order. Next is the sequence of the last copy that it looked at, hidden ones
// included. More is false only where the page reached the end.
type Page struct {
	Copies []Copy
	Next   uint64
	More   bool
}

// Waits is what the box remembers of a copy.
type Waits struct {
	Ref
	First time.Time
	Note  string
}

// Mailbox is a mailbox that holds a copy. Due says that Expire or FinishEnds can have work in it. Foreign
// counts the messages that were no copies, which are deleted already.
type Mailbox struct {
	Name       Name
	Copies     []Waits
	Due        bool
	Unreadable int
	Foreign    int
}

// Strays counts the messages of a store that lie outside every mailbox: those that All deleted, and those that
// cannot be read or have a note.
type Strays struct{ Foreign, Unreadable int }

// End is how a copy ended: by its receipt, by its age, or refused for the reason of its reader. Sequence is
// the copy that the end was decided for, and At is when it was decided.
type End struct {
	Confirmed bool
	Expired   bool
	Reason    string
	Sequence  uint64
	At        time.Time
}

func (e End) sameAs(o End) bool { return e.Confirmed == o.Confirmed && e.Expired == o.Expired }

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

// Reader answers for one request. The caller makes one for each request, so it knows who asks. MayAct is nil if
// the request may read or end copies now, and its error comes back as it is.
type Reader interface {
	MayAct(ctx context.Context) error
	MaySee(ctx context.Context, c Copy) Answer
}

// Ender decides how a copy ends and does what has to happen before the copy is deleted. An error keeps the
// copy. An error that is ErrUnreadable says that the owner cannot read its own record of the copy.
//
// Decide records an end for a copy unless an end stands for it already, and returns the end that stands.
// It is the one place where a receipt, a refusal and the copy's age meet, so the first of them to record
// its end decides, and the sender is told only the end that stands. It records an end only for a copy
// that is stored at its sequence when the end is recorded, and it is ErrGone for a copy that is not. An
// end that stands for a copy with a lower sequence stands for this one too: this copy was stored again
// after that end, by a send that had started before it. Stands returns the end that stands for a copy,
// and records none. Tell tells the sender of a copy that ended without a receipt, and NoteGap notes
// that a copy expired.
//
// Each method can be called more than once for one copy. None writes into the store
// whose copies it ends: once that is full, nothing could end there any more, and only an
// end makes room.
type Ender interface {
	Decide(ctx context.Context, c Copy, e End) (End, error)
	Stands(ctx context.Context, c Ref) (End, bool, error)
	Tell(ctx context.Context, c Copy, e End) error
	NoteGap(ctx context.Context, c Copy, e End) error
}

// Store holds the copies in one or more parts, all copies of a mailbox in the same one. Every answer comes from
// the leader of the part, and a call ends within five seconds while there is none. A part that stands still for
// three seconds makes a call late and does nothing twice. rolemailboxtest holds the cases that each Store passes.
//
// Identity is a random value that names the mailbox's part since it was made or restored. Cutoff reads the last cutoff
// of a group in the mailbox's part. Put stores a message if its subject holds none, and is ErrThere if it holds one,
// which stays as it is. It stores none once the cutoff is another one than the caller has read, however late the put
// arrives, and that is ErrCutOff. Subjects lists the copies of a
// mailbox, and Parts all copies and all strays, each list in the order of the text. End deletes the message of one
// subject, unless the message there now has a higher sequence. It is ErrGone if there was nothing to delete. A
// subject that Parse refuses is ErrInvalid, and so is an End with a sequence of 0: that request could empty every
// mailbox. EndStray deletes one stray of a part unless keep says yes to it, which is ErrUnreadable. It is ErrGone
// if there is none.
type Store interface {
	Identity(ctx context.Context, of Name) (string, error)
	Cutoff(ctx context.Context, of Name, group contracts.CutoffGroup) (Cutoff, error)
	Put(ctx context.Context, subject string, meta map[string]string, body []byte, read Cutoff) error
	Read(ctx context.Context, subject string) (Copy, error)
	Subjects(ctx context.Context, of Name) ([]string, error)
	Parts(ctx context.Context) []Part
	End(ctx context.Context, subject string, sequence uint64) error
	EndStray(ctx context.Context, part int, subject string, keep func(c Copy) bool) error
}

// Part is the list of one part of a Store, or why there is none. A stray is a message that lies there where no copy
// of this release does, so it would never end. It has the subject under which the part keeps it. The barrier of an
// operator's hold is none, and neither is a message of a cutoff.
type Part struct {
	Subjects []string
	Strays   []string
	Err      error
}

// Box stores, reads and ends the copies of one Store. Set each exported field before the first call.
//
// PageBytes is the most that the copies of one page take, each counted by Fits with its sequence and its time
// at their longest. Put refuses a copy that takes more alone. Note says what the caller has to know of a copy
// that waits, and copies with the same note share it in memory. A copy whose Note is an error counts as
// unreadable, and one whose error is ErrForeign is deleted, since it stands in the way of the copy with its
// id. So is each stray, but for one with a note: another release can have stored it, and it counts as unreadable.
// Skew is how far the clock of each caller of Expire and Page may be from the store's. Lead is how long
// before MaxAge Expire looks for an end that was decided for a copy and not finished: the Ender may keep
// an end for no longer than MaxAge after it decided it. Ended, if it is set, hears the end of each copy
// that a call deleted, once for each copy that its end was decided for.
type Box struct {
	Store     Store
	Now       func() time.Time
	MaxAge    time.Duration
	Skew      time.Duration
	Lead      time.Duration
	PageBytes int
	Fits      func(c Copy) int
	Note      func(c Copy) (string, error)
	Ended     func(e End)

	mu    sync.Mutex
	known map[Name]map[ID]memo
}

type memo struct {
	sequence uint64
	first    int64
	note     unique.Handle[string]
	checked  bool
}

const (
	pageCopies         = 100
	readsAtOncePerPart = 16
)

// Identity is the random value that names the part of the store with this mailbox since it was made or restored.
func (b *Box) Identity(ctx context.Context, of Name) (string, error) {
	return b.Store.Identity(ctx, of)
}

// Put stores a copy once. A copy with the same id that is still there stays as it is, and that is a success if Find
// reads it: Put gives it back, since its text can be another one. It is ErrTryAgain while a message that is no copy
// stands there, until Waiting has deleted it.
func (b *Box) Put(ctx context.Context, to Name, id ID, meta map[string]string, body []byte, read Cutoff) (there *Copy, err error) {
	subject, err := subjectOf(to, id)
	if err != nil {
		return nil, err
	}
	if size := b.Fits(Copy{Ref: Ref{ID: id}, Meta: meta, Body: body}); size > b.PageBytes {
		return nil, fmt.Errorf("%w: it takes %d bytes of a page of %d", ErrTooLarge, size, b.PageBytes)
	}
	if err := b.Store.Put(ctx, subject, meta, body, read); !errors.Is(err, ErrThere) {
		return nil, err
	}
	found, err := b.Find(ctx, to, id)
	switch {
	case errors.Is(err, ErrGone):
		return nil, fmt.Errorf("%w: the copy on %s ended during the put", ErrTryAgain, subject)
	case err != nil:
		return nil, err
	}
	return &found, nil
}

// Find reads the copy with this id, also one whose Note is an error, since its message is stored all the same. A
// caller asks before it refuses a message that may have been stored already. It is ErrTryAgain while a message that
// is no copy stands there, as Put is.
func (b *Box) Find(ctx context.Context, of Name, id ID) (Copy, error) {
	subject, err := subjectOf(of, id)
	if err != nil {
		return Copy{}, err
	}
	c, err := b.Store.Read(ctx, subject)
	if err != nil {
		return Copy{}, err
	}
	if _, err := b.Note(c); errors.Is(err, ErrForeign) {
		return Copy{}, fmt.Errorf("%w: %w", ErrTryAgain, err)
	}
	return c, nil
}

// Page reads the copies after a sequence, in stored order. It looks at no more than 100 and hands
// out those that the reader may see, so it can be empty with More set. It stops before a copy that nobody can
// judge now, with More set, and is ErrTryAgain where that is the first one. The order comes from what the
// box remembers, and only those 100 are read. A copy that ended and was stored again keeps its old
// place until a page reads it, so a page that starts after that place leaves it out. A page passes over
// each copy that Expire may end now by another clock, MaxAge less twice Skew after it was stored: the age
// decides that copy, and a reader that took it would take a copy whose sender is told that it expired. It
// judges that age again as it answers, and it passes over each copy for which the Ender says that an end
// stands, and each copy whose end the Ender cannot read (ErrUnreadable): nobody knows how that copy ended.
//
// A limit above 0 takes the place of the 100 where it is lower.
func (b *Box) Page(ctx context.Context, of Name, r Reader, e Ender, after, limit uint64) (Page, error) {
	if err := r.MayAct(ctx); err != nil {
		return Page{}, err
	}
	boxes, err := b.waiting(ctx, of, false)
	if err != nil {
		return Page{}, err
	}
	looks := pageCopies
	if limit > 0 {
		looks = int(min(limit, pageCopies))
	}
	var rest, chosen []Waits
	for _, box := range boxes {
		rest = box.Copies
	}
	var copies []Copy
	for moved := true; moved; {
		rest = slices.DeleteFunc(rest, func(w Waits) bool { return w.Sequence <= after })
		slices.SortFunc(rest, inStoredOrder)
		chosen = rest[:min(len(rest), looks)]
		subjects := make([]string, len(chosen))
		for i, w := range chosen {
			subjects[i] = string(of) + "." + string(w.ID)
		}
		moved, copies = false, make([]Copy, len(chosen))
		err := b.read(ctx, subjects, func(i int, c Copy, _ memo, err error) {
			if err != nil {
				return
			}
			copies[i] = c
			if c.Sequence != chosen[i].Sequence {
				chosen[i].Sequence, moved = c.Sequence, true
			}
		})
		if err != nil {
			return Page{}, err
		}
	}
	page, bytes := Page{Next: after, More: len(rest) > len(chosen)}, 0
	late := b.Now().Add(2 * b.Skew)
judge:
	for i, c := range copies {
		answer := No
		if c.Sequence > 0 && !b.due(c.First, late) {
			answer = r.MaySee(ctx, c)
		}
		if answer == Yes {
			switch _, ended, err := e.Stands(ctx, c.Ref); {
			case errors.Is(err, ErrUnreadable):
				answer = No
			case err != nil:
				return Page{}, fmt.Errorf("%w: the end of copy %s: %w", ErrTryAgain, c.ID, err)
			case ended:
				answer = No
			}
		}
		switch answer {
		case Yes:
			bytes += b.Fits(c)
			if bytes > b.PageBytes && len(page.Copies) > 0 {
				page.More = true
				break judge
			}
			page.Copies = append(page.Copies, c)
		case No:
		default:
			if page.Next == after {
				return Page{}, fmt.Errorf("%w: nobody can say whether the reader may see copy %s", ErrTryAgain, c.ID)
			}
			page.More = true
			break judge
		}
		page.Next = chosen[i].Sequence
	}
	late = b.Now().Add(2 * b.Skew)
	page.Copies = slices.DeleteFunc(page.Copies, func(c Copy) bool { return b.due(c.First, late) })
	return page, nil
}

func inStoredOrder(a, b Waits) int { return cmp.Compare(a.Sequence, b.Sequence) }

// Waiting lists the mailbox of a name if it holds a copy. A copy never changes, so each one is read once
// and then remembered: a call reads only what is new, what it could not read before, and what looks due.
// Nothing may be ended by what Waiting says. No call takes from another one a copy that it listed: the
// memory saves reads, and each call answers from what it listed itself. It deletes each message that is no
// copy.
func (b *Box) Waiting(ctx context.Context, of Name) ([]Mailbox, error) {
	return b.waiting(ctx, of, true)
}

// All lists every mailbox that holds a copy, as Waiting does for one, and ends the strays. The parts of the
// store are read side by side, and an error can come beside mailboxes: then those of a part that gave no
// answer are missing.
func (b *Box) All(ctx context.Context) ([]Mailbox, Strays, error) {
	parts := b.Store.Parts(ctx)
	if !slices.ContainsFunc(parts, func(p Part) bool { return p.Err != nil }) {
		b.forget("", parts...)
	}
	found, strays, failed := make([][]Mailbox, len(parts)), make([]Strays, len(parts)), make([]error, len(parts))
	var group sync.WaitGroup
	for i, part := range parts {
		if failed[i] = part.Err; part.Err == nil {
			group.Go(func() {
				found[i], failed[i] = b.look(ctx, part.Subjects, true)
				strays[i] = b.endStrays(ctx, i, part.Strays)
			})
		}
	}
	group.Wait()
	var all Strays
	for _, s := range strays {
		all.Foreign, all.Unreadable = all.Foreign+s.Foreign, all.Unreadable+s.Unreadable
	}
	return slices.Concat(found...), all, errors.Join(failed...)
}

func (b *Box) waiting(ctx context.Context, of Name, cleans bool) ([]Mailbox, error) {
	subjects, err := b.Store.Subjects(ctx, of)
	if err != nil {
		return nil, err
	}
	b.forget(of, Part{Subjects: subjects})
	return b.look(ctx, subjects, cleans)
}

func (b *Box) forget(of Name, listed ...Part) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for name, box := range b.known {
		if of != "" && of != name {
			continue
		}
		maps.DeleteFunc(box, func(id ID, _ memo) bool {
			subject := string(name) + "." + string(id)
			return !slices.ContainsFunc(listed, func(p Part) bool {
				_, stays := slices.BinarySearch(p.Subjects, subject)
				return stays
			})
		})
		if len(box) == 0 {
			delete(b.known, name)
		}
	}
}

func (b *Box) look(ctx context.Context, subjects []string, cleans bool) ([]Mailbox, error) {
	now := b.Now()
	sights := make([]memo, len(subjects))
	var unknown []string
	var places []int
	b.mu.Lock()
	for i, subject := range subjects {
		name, id, _ := Parse(subject)
		sights[i] = b.known[name][id]
		if sights[i].sequence == 0 || cleans && b.due(time.Unix(0, sights[i].first), now) {
			unknown, places = append(unknown, subject), append(places, i)
		}
	}
	b.mu.Unlock()
	unreadable, foreign := map[int]bool{}, map[int]uint64{}
	err := b.read(ctx, unknown, func(i int, c Copy, m memo, err error) {
		sights[places[i]] = m
		unreadable[places[i]] = errors.Is(err, ErrUnreadable)
		if cleans && errors.Is(err, ErrForeign) {
			foreign[places[i]] = c.Sequence
		}
	})
	if err != nil {
		return nil, err
	}
	var boxes []Mailbox
	for i, subject := range subjects {
		m := sights[i]
		if m.sequence == 0 && !unreadable[i] {
			continue
		}
		name, id, _ := Parse(subject)
		if len(boxes) == 0 || boxes[len(boxes)-1].Name != name {
			boxes = append(boxes, Mailbox{Name: name})
		}
		box := &boxes[len(boxes)-1]
		if sequence := foreign[i]; sequence > 0 && b.Store.End(ctx, subject, sequence) == nil {
			box.Foreign++
			continue
		}
		if m.sequence == 0 {
			box.Unreadable++
			continue
		}
		first := time.Unix(0, m.first).UTC()
		box.Copies = append(box.Copies, Waits{Ref{id, m.sequence}, first, m.note.Value()})
		box.Due = box.Due || !m.checked || b.due(first, now.Add(b.Lead))
	}
	for _, box := range boxes {
		slices.SortFunc(box.Copies, inStoredOrder)
	}
	return boxes, nil
}

func (b *Box) endStrays(ctx context.Context, part int, subjects []string) (ended Strays) {
	var mu sync.Mutex
	var group errgroup.Group
	group.SetLimit(readsAtOncePerPart)
	for _, subject := range subjects {
		group.Go(func() error {
			err := b.Store.EndStray(ctx, part, subject, func(c Copy) bool {
				_, err := b.Note(c)
				return !errors.Is(err, ErrForeign)
			})
			mu.Lock()
			defer mu.Unlock()
			if err == nil {
				ended.Foreign++
			} else if !errors.Is(err, ErrGone) {
				ended.Unreadable++
			}
			return nil
		})
	}
	_ = group.Wait()
	return ended
}

func (b *Box) read(ctx context.Context, subjects []string, take func(i int, c Copy, m memo, err error)) error {
	group, reading := errgroup.WithContext(ctx)
	group.SetLimit(readsAtOncePerPart)
	for i, subject := range subjects {
		if reading.Err() != nil {
			break
		}
		group.Go(func() error {
			c, err := b.Store.Read(reading, subject)
			var note string
			if err == nil {
				if note, err = b.Note(c); err != nil {
					err = fmt.Errorf("%w: %w", ErrUnreadable, err)
				}
			}
			if err != nil && !errors.Is(err, ErrGone) && !errors.Is(err, ErrUnreadable) {
				return err
			}
			b.mu.Lock()
			defer b.mu.Unlock()
			take(i, c, b.remember(subject, c, note, err), err)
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

func (b *Box) remember(subject string, c Copy, note string, unread error) memo {
	of, id, _ := Parse(subject)
	if unread != nil {
		delete(b.known[of], id)
		return memo{}
	}
	if b.known == nil {
		b.known = map[Name]map[ID]memo{}
	}
	if b.known[of] == nil {
		b.known[Name(strings.Clone(string(of)))] = map[ID]memo{}
	}
	m := memo{sequence: c.Sequence, first: c.First.UnixNano(), note: unique.Make(note)}
	if old, known := b.known[of][id]; known && old.sequence == c.Sequence {
		m.checked = old.checked
	}
	b.known[of][ID(strings.Clone(string(id)))] = m
	return m
}

func (b *Box) memoOf(subject string) (memo, bool) {
	of, id, _ := Parse(subject)
	b.mu.Lock()
	defer b.mu.Unlock()
	m, known := b.known[of][id]
	return m, known
}

func (b *Box) check(subject string, sequence uint64) {
	of, id, _ := Parse(subject)
	b.mu.Lock()
	defer b.mu.Unlock()
	if m, known := b.known[of][id]; known && m.sequence == sequence {
		m.checked = true
		b.known[of][id] = m
	}
}

// Confirm ends a copy by its receipt. It is true only where the receipt decides the end: where an end of
// its age or a refusal stands already, it finishes that end instead. It is false without an error for a
// copy that is gone, and for one that the reader may not see, which stays.
func (b *Box) Confirm(ctx context.Context, of Name, r Reader, e Ender, c Ref) (ended bool, err error) {
	return b.settle(ctx, of, r, e, c, End{Confirmed: true})
}

// Refuse ends a copy that its reader can never take, and tells its sender. It answers as Confirm.
func (b *Box) Refuse(ctx context.Context, of Name, r Reader, e Ender, c Ref, why string) (ended bool, err error) {
	return b.settle(ctx, of, r, e, c, End{Reason: why})
}

func (b *Box) settle(ctx context.Context, of Name, r Reader, e Ender, c Ref, how End) (bool, error) {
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
			var stands End
			if stands, err = b.end(ctx, e, subject, stored, how); err == nil {
				return stands.sameAs(how) && stands.Sequence == stored.Sequence, nil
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

func (b *Box) end(ctx context.Context, e Ender, subject string, c Copy, how End) (End, error) {
	stands, err := e.Decide(ctx, c, how)
	switch {
	case errors.Is(err, ErrGone):
		return End{}, err
	case err != nil:
		return End{}, fmt.Errorf("%w: the end of copy %s was not recorded: %w", ErrTryAgain, c.ID, err)
	}
	return stands, b.finish(ctx, e, subject, c, stands)
}

func (b *Box) finish(ctx context.Context, e Ender, subject string, c Copy, stands End) error {
	decided := stands.Sequence == c.Sequence
	if decided && !stands.Confirmed {
		if err := e.Tell(ctx, c, stands); err != nil {
			return fmt.Errorf("%w: the sender of copy %s was not told: %w", ErrTryAgain, c.ID, err)
		}
	}
	if decided && stands.Expired {
		if err := e.NoteGap(ctx, c, stands); err != nil {
			return fmt.Errorf("%w: the gap of copy %s was not noted: %w", ErrTryAgain, c.ID, err)
		}
	}
	err := b.Store.End(ctx, subject, c.Sequence)
	switch {
	case err == nil && decided && b.Ended != nil:
		b.Ended(stands)
	case errors.Is(err, ErrGone):
		return nil
	}
	return err
}

// Finish finishes the end that stands for the copy with this id, if the copy is still stored. A send that
// finds its message ended asks for it: the call that decided the end may have stopped before it deleted the
// copy, and a send that started before that end may have stored the copy again.
func (b *Box) Finish(ctx context.Context, of Name, e Ender, id ID) error {
	subject, err := subjectOf(of, id)
	if err != nil {
		return err
	}
	c, err := b.Store.Read(ctx, subject)
	if err == nil {
		err = b.finishStanding(ctx, e, subject, c)
	}
	if errors.Is(err, ErrGone) {
		return nil
	}
	return err
}

func (b *Box) finishStanding(ctx context.Context, e Ender, subject string, c Copy) error {
	stands, ended, err := e.Stands(ctx, c.Ref)
	if err != nil || !ended {
		return err
	}
	return b.finish(ctx, e, subject, c, stands)
}

// Expire ends each copy of a mailbox that has reached MaxAge: it records the end, tells the sender,
// notes the gap, then deletes. A copy whose receipt or refusal was recorded first ends as that one did.
// It also finishes the end that stands for a copy that this box has not asked about since it started,
// and for each copy within Lead of MaxAge: the call that decided that end may have stopped before it
// deleted the copy, and the Ender keeps the end for no longer than MaxAge. It goes on after a copy that
// fails, and returns the first error at the end. A copy that the store or its owner cannot read stays and
// counts as unreadable: nobody knows whom to tell.
func (b *Box) Expire(ctx context.Context, of Name, e Ender) (unreadable int, err error) {
	return b.ExpireBut(ctx, of, e, func(Copy) bool { return false })
}

// FinishEnds is Expire for a time at which no age counts: it finishes each end that Expire would finish, and a copy
// without an end stays, however old it is.
func (b *Box) FinishEnds(ctx context.Context, of Name, e Ender) (unreadable int, err error) {
	return b.pass(ctx, of, e, nil)
}

// ExpireBut is Expire for a mailbox with copies whose age does not count now. Those that spared names are left as
// FinishEnds leaves them.
func (b *Box) ExpireBut(ctx context.Context, of Name, e Ender, spared func(c Copy) bool) (unreadable int, err error) {
	return b.pass(ctx, of, e, func(c Copy) bool { return !spared(c) })
}

func (b *Box) pass(ctx context.Context, of Name, e Ender, ages func(c Copy) bool) (unreadable int, err error) {
	subjects, err := b.Store.Subjects(ctx, of)
	if err != nil {
		return 0, err
	}
	now := b.Now()
	for _, subject := range subjects {
		switch failed := b.passCopy(ctx, e, subject, now, ages); {
		case failed == nil || errors.Is(failed, ErrGone):
		case errors.Is(failed, ErrUnreadable):
			unreadable++
		case err == nil:
			err = failed
		}
	}
	return unreadable, err
}

func (b *Box) passCopy(ctx context.Context, e Ender, subject string, now time.Time, ages func(c Copy) bool) error {
	if m, known := b.memoOf(subject); known && !(ages != nil && b.due(time.Unix(0, m.first), now)) {
		if m.checked && !b.due(time.Unix(0, m.first), now.Add(b.Lead)) {
			return nil
		}
		_, id, _ := Parse(subject)
		if _, ended, err := e.Stands(ctx, Ref{id, m.sequence}); err != nil || !ended {
			if err == nil {
				b.check(subject, m.sequence)
			}
			return err
		}
	}
	c, err := b.Store.Read(ctx, subject)
	switch {
	case err != nil:
		return err
	case ages == nil || !b.due(c.First, now) || !ages(c):
		return b.finishStanding(ctx, e, subject, c)
	}
	_, err = b.end(ctx, e, subject, c, End{Expired: true})
	return err
}

func (b *Box) due(first, now time.Time) bool { return !now.Before(first.Add(b.MaxAge)) }
