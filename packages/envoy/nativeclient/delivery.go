package nativeclient

import (
	"context"
	"slices"
	"sync"
	"time"

	"github.com/sjawhar/envoy/clock"
)

const (
	// mostOpen is how many items of one role the host has at one time.
	mostOpen = 16
	// putOffPause is how long a role rests after the last answer that follows a "not now".
	putOffPause = 5 * time.Second
)

type entryState int

const (
	waiting entryState = iota
	open
	putOff
)

// entry is one item of a row, from the page that brought it until the host's last answer.
type entry struct {
	item  Item
	id    string // the copy's name, empty for a gap
	order uint64 // its place: twice a copy's place in the mailbox, and one more for a gap behind it
	run   uint64
	state entryState
	given uint64    // counts the calls that gave it to the host
	never bool      // the host has refused it, though it is a gap
	since time.Time // when the host first got it
}

// answered is a definite answer of the host.
type answered struct {
	entry  *entry
	answer Answer
}

// row hands the items of one role to the host, in order. mu is the one lock of everything the host's
// answers change, so the choice to start a call and the number that it carries are one step.
type row struct {
	host  Host
	clock clock.Clock
	// changed tells the role's loop that an answer came or that the row took its last waiting item.
	changed func()
	// refused tells it that the host refused a gap, once for each gap.
	refused func(time.Time)
	kick    chan struct{}

	mu      sync.Mutex
	entries []*entry
	words   []Word
	answers []answered
	putOffs uint64
	flows   bool   // items may start
	run     uint64 // counts the holds, connections and rights: an item of an earlier one never comes again from here
	// A row rests from a "not now" until every open item behind restFrom has its answer and the pause
	// after the last answer is over.
	rests      bool
	restFrom   uint64
	lastAnswer time.Time
	// anew says that an item of an earlier run was put off, so only a read from the start brings it.
	anew bool
}

func newRow(host Host, c clock.Clock, changed func(), refused func(time.Time)) *row {
	return &row{host: host, clock: c, changed: changed, refused: refused, kick: make(chan struct{}, 1)}
}

func (r *row) wake() {
	select {
	case r.kick <- struct{}{}:
	default:
	}
}

// serve calls the host until ctx ends: every word at once, and each item once the one before it was
// started.
func (r *row) serve(ctx context.Context) {
	for ctx.Err() == nil {
		word, next, given, rest := r.next()
		switch {
		case word != nil:
			r.host.Tell(*word)
			continue
		case next != nil:
			if err := r.host.Give(ctx, next.item, func(a Answer) uint64 { return r.answer(next, given, a) }); err != nil {
				r.answer(next, given, NotNow)
			}
			continue
		}
		if rest <= 0 {
			select {
			case <-r.kick:
			case <-ctx.Done():
			}
			continue
		}
		timer := r.clock.NewTimer(rest)
		select {
		case <-r.kick:
		case <-timer.C():
		case <-ctx.Done():
		}
		timer.Stop()
	}
}

// next is what the host gets now: a word, or an item that this starts, with the number of the call that
// gives it. With neither, rest is how long the row still rests, or 0.
func (r *row) next() (word *Word, started *entry, given uint64, rest time.Duration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.words) > 0 {
		first := r.words[0]
		r.words = r.words[1:]
		return &first, nil, 0, 0
	}
	if r.rests {
		if slices.ContainsFunc(r.entries, func(e *entry) bool { return e.state == open && e.order > r.restFrom }) {
			return nil, nil, 0, 0
		}
		if rest = r.lastAnswer.Add(putOffPause).Sub(r.clock.Now()); rest > 0 {
			return nil, nil, 0, rest
		}
		r.rests = false
		for _, e := range r.entries {
			if e.state == putOff {
				e.state = waiting
			}
		}
	}
	if !r.flows || r.anew {
		return nil, nil, 0, 0
	}
	calls := 0
	for _, e := range r.entries {
		if e.state == open {
			calls++
		}
	}
	at := slices.IndexFunc(r.entries, func(e *entry) bool { return e.state == waiting })
	if calls >= mostOpen || at < 0 {
		return nil, nil, 0, 0
	}
	e := r.entries[at]
	e.state = open
	e.given++
	if e.since.IsZero() {
		e.since = r.clock.Now()
	}
	e.item.PutOffs = r.putOffs
	r.changed()
	return nil, e, e.given, 0
}

// answer takes in the host's answer to the call given of e and returns how many "not now"s the role has
// had. A gap has no sender to hear a refusal, so nothing but Handled ends it.
func (r *row) answer(e *entry, given uint64, a Answer) uint64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	at := slices.Index(r.entries, e)
	if at < 0 || e.state != open || e.given != given {
		return r.putOffs
	}
	if e.item.Copy == nil && !a.handled && a != NotNow {
		a = NotNow
		if !e.never {
			e.never = true
			r.refused(e.item.Gap)
		}
	}
	r.lastAnswer = r.clock.Now()
	switch {
	case a != NotNow:
		r.entries = slices.Delete(r.entries, at, at+1)
		r.answers = append(r.answers, answered{e, a})
	default:
		r.putOffs++
		if !r.rests || e.order < r.restFrom {
			r.rests, r.restFrom = true, e.order
		}
		if e.run == r.run && r.flows {
			e.state = putOff
			break
		}
		r.entries = slices.Delete(r.entries, at, at+1)
		if r.flows {
			// The read that brings e again can need several pages to reach it, so whatever the host puts off
			// from here on comes by that read too.
			r.keepOpenLocked()
			r.run++
			r.anew = true
		}
	}
	r.wake()
	r.changed()
	return r.putOffs
}

// keepOpenLocked drops what the host does not have.
func (r *row) keepOpenLocked() {
	r.entries = slices.DeleteFunc(r.entries, func(e *entry) bool { return e.state != open })
}

// say gives the host a word before any item that starts after it.
func (r *row) say(w Word) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.words = append(r.words, w)
	r.wake()
}

// stop starts no item any more and drops what the host does not have. What the host has goes on.
func (r *row) stop() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.flows, r.anew = false, false
	r.run++
	r.keepOpenLocked()
}

// flow lets items start again. They come from reads after it.
func (r *row) flow() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.flows = true
	r.wake()
}

// add takes the items of one page, and the role's gap before them where the page names a new one. A
// copy that the host has is passed over. anew says that the page answers what taken asked for: until it
// comes, no other page counts.
func (r *row) add(gap *Item, copies []*entry, anew bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.anew && !anew {
		return
	}
	knows := func(like func(*entry) bool) bool {
		return slices.ContainsFunc(r.entries, like) || slices.ContainsFunc(r.answers, func(a answered) bool { return like(a.entry) })
	}
	if gap != nil && !knows(func(e *entry) bool { return e.id == "" && !e.item.Gap.Before(gap.Gap) }) {
		var last uint64
		if n := len(r.entries); n > 0 {
			last = r.entries[n-1].order | 1
		}
		r.entries = append(r.entries, &entry{item: *gap, order: last, run: r.run})
	}
	for _, c := range copies {
		if knows(func(e *entry) bool { return e.id == c.id }) {
			continue
		}
		c.run = r.run
		at, _ := slices.BinarySearchFunc(r.entries, c.order+1, func(e *entry, order uint64) int {
			if e.order < order {
				return -1
			}
			return 1
		})
		r.entries = slices.Insert(r.entries, at, c)
	}
	if anew {
		r.anew = false
	}
	r.wake()
}

// taken returns the definite answers since the last call, and whether the role has to be read from
// the start.
func (r *row) taken() (answers []answered, anew bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	answers, r.answers = r.answers, nil
	return answers, r.anew
}

// holds reports whether the row still has an item to start, so no further page is needed.
func (r *row) holds() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.holdsLocked()
}

func (r *row) holdsLocked() bool {
	return slices.ContainsFunc(r.entries, func(e *entry) bool { return e.state != open })
}

// busy reports whether the host has an item, or an answer of it is not taken in yet.
func (r *row) busy() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.answers) > 0 || slices.ContainsFunc(r.entries, func(e *entry) bool { return e.state == open })
}

// opened reports how many items the host has.
func (r *row) opened() (n int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, e := range r.entries {
		if e.state == open {
			n++
		}
	}
	return n
}

// oldest is when the host first got the item that it has kept, or has put off, for longest, or the
// zero time.
func (r *row) oldest() (since time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, e := range r.entries {
		if !e.since.IsZero() && (since.IsZero() || e.since.Before(since)) {
			since = e.since
		}
	}
	return since
}
