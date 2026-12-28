//go:build natslive

package markcheck_test

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/marks/markstore"
)

func newID() string {
	id := make([]byte, 16)
	_, _ = rand.Read(id)
	return hex.EncodeToString(id)
}

type state string

const (
	isRunning    state = "running"
	isSuspending state = "suspending"
	isSuspended  state = "suspended"
	isStarting   state = "starting"
)

// entry is what an owner has recorded of one agent.
type entry struct {
	agent       *agent
	state       state
	id          string
	since       time.Time
	mail, roles markstore.Value
	wants       bool
	resumes     bool
	hasStarted  bool
	isEnded     bool
	ids         []string
	frozen      int
	refusals    int
}

// book is an owner's database. It outlives the owner's processes.
type book struct {
	mu sync.Mutex
	of map[string]*entry
}

func (b *book) sessions() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Sorted(maps.Keys(b.of))
}

// see returns a copy of one entry.
func (b *book) see(session string) entry {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.of[session] == nil {
		return entry{state: isRunning}
	}
	return *b.of[session]
}

// changes applies change where the entry still has the state and the id that its caller read.
func (b *book) changes(session string, read entry, change func(*entry)) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	now := b.of[session]
	if now == nil || now.state != read.state || now.id != read.id {
		return false
	}
	change(now)
	return true
}

// answers are what one service has answered to the owner's marks, as far as the owner's reader gave them.
// came holds the sessions whose value came with the last step, and isWhole is true where that step also
// proves each other one missing.
type answers struct {
	reader            *markstore.Reader
	values            map[string]markstore.Value
	came              map[string]bool
	isWhole, isShared bool
}

func (a *answers) readAll(ctx context.Context) error {
	keys, err := a.reader.ReadAll(ctx)
	if err != nil {
		return err
	}
	a.values, a.isShared, a.isWhole = map[string]markstore.Value{}, keys.IsShared, !keys.IsShared
	a.take(keys.Keys)
	return nil
}

func (a *answers) next(wait time.Duration) error {
	keys, err := a.reader.Next(wait)
	a.isWhole = false
	a.take(keys)
	return err
}

func (a *answers) take(keys []markstore.Key) {
	a.came = map[string]bool{}
	for _, key := range keys {
		name, ok := native.ParseMarkKey(key.Name)
		if !ok {
			continue
		}
		a.came[name.Session] = true
		if key.Data == nil {
			delete(a.values, name.Session)
			continue
		}
		a.values[name.Session] = key.Value
	}
}

// differs reports whether the answer to session is another one than kept, where this step says so.
func (a *answers) differs(session string, kept markstore.Value) bool {
	value := a.values[session]
	isSame := value.Revision == kept.Revision && string(value.Data) == string(kept.Data)
	return !isSame && (a.isWhole || a.came[session])
}

func (a *answers) to(session, id string) (markstore.Value, native.Answer) {
	value := a.values[session]
	answer, err := native.DecodeAnswer(value.Data)
	if err != nil || answer.ID != id {
		return value, native.Answer{}
	}
	return value, answer
}

// owner stands in for one process of an owner (INFRA-9380): it suspends and starts agents by the rules.
type owner struct {
	*process
	w           *world
	name        string
	owner       string
	conn        *nats.Conn
	side        *markstore.Owner
	marks       markstore.OwnMarks
	mail, roles *answers
	book        *book
	passed      time.Time
	passes      atomic.Int64
	unread      atomic.Int64
	shared      atomic.Int64
	isShared    atomic.Bool
	// isOff is the switch's position "off". hasNoRoom keeps every start back.
	isOff, hasNoRoom atomic.Bool
}

func newBook(agents ...*agent) *book {
	b := &book{of: map[string]*entry{}}
	for _, a := range agents {
		b.of[a.session] = &entry{agent: a, state: isRunning}
	}
	return b
}

func (w *world) startOwner(name, ownerName string, b *book) *owner {
	w.t.Helper()
	o := &owner{w: w, name: name, owner: ownerName, conn: w.connect(ownerName), book: b}
	var err error
	o.side, err = markstore.NewOwner(o.conn, ownerName)
	require.NoError(w.t, err)
	mail, err := markstore.NewReader(o.conn, native.FanoutBucket, ownerName)
	require.NoError(w.t, err)
	roles, err := markstore.NewReader(o.conn, "envoy_role_succession", ownerName)
	require.NoError(w.t, err)
	o.mail, o.roles = &answers{reader: mail, values: map[string]markstore.Value{}}, &answers{reader: roles, values: map[string]markstore.Value{}}
	o.process = w.start(w.ages.tick, o.step)
	return o
}

// suspends asks the owner to suspend the agent of session.
func (o *owner) suspends(session string) {
	o.book.mu.Lock()
	defer o.book.mu.Unlock()
	o.book.of[session].wants = true
}

// resumes asks the owner to start the agent of session again.
func (o *owner) resumes(session string) {
	o.book.mu.Lock()
	defer o.book.mu.Unlock()
	o.book.of[session].resumes = true
}

func (o *owner) step(ctx context.Context) error {
	isFull := time.Since(o.passed) >= o.w.ages.pass
	recorded := map[string]entry{}
	for _, session := range o.book.sessions() {
		recorded[session] = o.book.see(session)
	}
	before := o.marks.Marks
	if err := o.reads(ctx, isFull); err != nil {
		o.passed = time.Time{}
		return err
	}
	if isFull {
		o.passed = time.Now()
		o.passes.Add(1)
		o.unread.Store(int64(o.marks.Unread))
		isShared := o.marks.IsShared || o.mail.isShared || o.roles.isShared
		o.isShared.Store(isShared)
		if isShared {
			o.shared.Add(1)
		}
	}
	if isComplete, isKnown := o.marks.IsComplete(); isFull && isKnown && !isComplete {
		err := o.recovers(ctx)
		o.passed = time.Time{}
		return err
	}
	var failures []error
	for session, e := range recorded {
		isNew := isFull || o.marks.Marks[session].Revision != before[session].Revision
		if err := o.settles(ctx, session, e, isFull, isNew); err != nil {
			failures = append(failures, fmt.Errorf("%s: %w", session, err))
			o.passed = time.Time{}
		}
	}
	for _, session := range o.marks.Sessions() {
		if o.book.see(session).agent == nil && o.isStanding(session) {
			failures = append(failures, o.endsMark(ctx, session, native.MarkEndDeleted))
		}
	}
	return errors.Join(failures...)
}

func (o *owner) reads(ctx context.Context, isFull bool) error {
	if !isFull {
		wait := o.w.ages.tick / 2
		var err error
		o.marks, err = o.side.Next(wait)
		return errors.Join(err, o.mail.next(wait), o.roles.next(wait))
	}
	var err error
	if o.marks, err = o.side.ReadAll(ctx); err != nil {
		return err
	}
	return errors.Join(o.mail.readAll(ctx), o.roles.readAll(ctx))
}

func (o *owner) isComplete() bool {
	isComplete, _ := o.marks.IsComplete()
	return isComplete
}

// isStanding is true for a mark that stands or cannot be decoded.
func (o *owner) isStanding(session string) bool {
	value := o.marks.Marks[session]
	mark, err := native.DecodeMark(value.Data)
	return value.Data != nil && (err != nil || mark.State == native.MarkStateStands)
}

// settles compares what e says, which was recorded before the reading, with the reading. So an older
// reading starts no agent that another process of the owner has frozen since. isNew says that the last step
// tells of the mark.
func (o *owner) settles(ctx context.Context, session string, e entry, isFull, isNew bool) error {
	reading, isKnown := o.marks.Of(session)
	mark, err := native.DecodeMark(reading.Mark.Data)
	isSpoiled := reading.Mark.Data != nil && err != nil
	stands := reading.Mark.Data != nil && err == nil && mark.State == native.MarkStateStands && mark.ID == e.id
	isLost := isSpoiled || isFull && isKnown && reading.Mark.Data == nil
	if reading.Mark.Data != nil && err == nil && mark.State == native.MarkStateEnded && mark.ID == e.id {
		o.book.changes(session, e, func(e *entry) { e.isEnded = true })
		e.isEnded = true
	}
	mailValue, mail := o.mail.to(session, e.id)
	rolesValue, roles := o.roles.to(session, e.id)
	switch e.state {
	case isRunning:
		if e.wants && !o.isOff.Load() {
			if isKnown && o.isComplete() && !o.isStanding(session) {
				return o.begins(ctx, session, e)
			}
		}
		if o.isStanding(session) {
			return o.endsMark(ctx, session, native.MarkEndResumed)
		}
	case isSuspending:
		saysMore := mail.State == native.AnswerStateWaits || mail.State == native.AnswerStateRefused || roles.State == native.AnswerStateWaits
		if e.isEnded || saysMore || o.isOff.Load() || time.Since(e.since) > o.w.ages.giveUp || isLost && isFull {
			o.book.changes(session, e, func(e *entry) { e.state = isRunning })
			return nil
		}
		if !stands || mail.State != native.AnswerStateNone || roles.State != native.AnswerStateNone {
			return nil
		}
		if !o.isComplete() || o.marks.Unread > 0 || o.marks.IsShared || o.mail.isShared || o.roles.isShared {
			return nil
		}
		if err := o.w.holds.pass(ctx, o.name+" freezes "+session); err != nil {
			return err
		}
		o.book.changes(session, e, func(e *entry) {
			e.state, e.mail, e.roles = isSuspended, mailValue, rolesValue
			e.frozen++
			e.agent.freezes()
		})
	case isSuspended:
		isGone := !stands && isNew && (isKnown || !o.marks.IsShared)
		if !isGone && !o.mail.differs(session, e.mail) && !o.roles.differs(session, e.roles) && !o.isOff.Load() && !e.resumes {
			return nil
		}
		if isLost && !e.isEnded {
			if err := o.marksAgain(ctx, session, e); err != nil {
				return err
			}
			e = o.book.see(session)
		}
		o.book.changes(session, e, func(e *entry) { e.state, e.hasStarted, e.resumes = isStarting, false, false })
	case isStarting:
		if !e.hasStarted && !o.hasNoRoom.Load() {
			o.book.changes(session, e, func(e *entry) {
				e.hasStarted = true
				e.agent.startsAgain()
			})
			return nil
		}
		if e.hasStarted && e.agent.hasReportedBack() {
			o.book.changes(session, e, func(e *entry) { e.state = isRunning })
			return nil
		}
		if isLost && !e.isEnded {
			return o.marksAgain(ctx, session, e)
		}
	}
	return nil
}

// begins records the suspend first, and then writes the mark.
func (o *owner) begins(ctx context.Context, session string, e entry) error {
	id := newID()
	if !o.book.changes(session, e, func(e *entry) {
		e.state, e.id, e.since, e.wants, e.isEnded = isSuspending, id, time.Now(), false, false
		e.ids = append(e.ids, id)
	}) {
		return nil
	}
	err := o.sets(ctx, session, id)
	if err != nil {
		o.book.changes(session, o.book.see(session), func(e *entry) {
			if e.id == id {
				e.state = isRunning
				e.refusals++
			}
		})
	}
	return err
}

func (o *owner) marksAgain(ctx context.Context, session string, e entry) error {
	id := newID()
	if !o.book.changes(session, e, func(e *entry) {
		e.id = id
		e.ids = append(e.ids, id)
	}) {
		return nil
	}
	return o.sets(ctx, session, id)
}

func (o *owner) sets(ctx context.Context, session, id string) error {
	if err := o.w.holds.pass(ctx, o.name+" sets the mark of "+session); err != nil {
		return err
	}
	mark := native.Mark{State: native.MarkStateStands, ID: id, At: time.Now().UTC().Truncate(time.Millisecond), Host: "host", Title: "title of " + session}
	revision, err := o.side.Set(ctx, o.marks, session, mark)
	if err != nil {
		return err
	}
	value, err := native.EncodeMark(mark)
	o.marks.Marks[session] = markstore.Value{Data: value, Revision: revision}
	return err
}

// ends reads the key, then the record, and then writes on the revision that it read.
func (o *owner) endsMark(ctx context.Context, session, reason string) error {
	reading, err := o.side.Read(ctx, session)
	if err != nil {
		return err
	}
	if err := o.w.holds.pass(ctx, o.name+" has read the key of "+session); err != nil {
		return err
	}
	if e := o.book.see(session); e.agent != nil && e.state != isRunning {
		return nil
	}
	if err := o.w.holds.pass(ctx, o.name+" ends "+session); err != nil {
		return err
	}
	if mark, err := native.DecodeMark(reading.Mark.Data); reading.Mark.Data == nil || err == nil && mark.State == native.MarkStateEnded {
		return nil
	}
	_, err = o.side.End(ctx, reading, reason, time.Now())
	return err
}

// recovers writes every mark again in a new store, ends each other one, and then writes complete.
func (o *owner) recovers(ctx context.Context) error {
	for _, session := range o.book.sessions() {
		if e := o.book.see(session); e.state != isRunning {
			if err := o.marksAgain(ctx, session, e); err != nil {
				return err
			}
		}
	}
	for _, session := range o.marks.Sessions() {
		if e := o.book.see(session); e.state == isRunning && o.isStanding(session) {
			if err := o.endsMark(ctx, session, native.MarkEndResumed); err != nil {
				return err
			}
		}
	}
	if err := o.w.holds.pass(ctx, o.name+" writes complete"); err != nil {
		return err
	}
	if _, err := o.side.SetComplete(ctx, o.marks); err != nil {
		return err
	}
	return o.w.holds.pass(ctx, o.name+" has written complete")
}
