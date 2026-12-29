package markowner

import (
	"cmp"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/marks"
	"github.com/sjawhar/envoy/marks/markstore"
)

// PassEvery is how often an owner looks at the keys of each agent that is not at rest.
const PassEvery = 30 * time.Second

const workers = 32

const endAtOnceWithin = time.Second

const failuresNamed = 10

var agentKinds = []string{native.MarkKindMark, native.MarkKindMail, native.MarkKindRoles}

// Options are what a program can set of a Loop. Each field may be left out.
type Options struct {
	// PassEvery and SecondLookAfter replace PassEvery and marks.SecondLookAfter, for a test.
	PassEvery, SecondLookAfter time.Duration
	// Passed is told of each pass, with what failed in it or nil, and Failed of each failure between two passes.
	// What another process of the owner did first is no failure. A pass that could not put every mark right after a
	// loss of the store names the sessions, for complete stays unwritten until it can.
	Passed, Failed func(error)
	// Stalled is told of the owner's reader of the keys of kind that stands still: three waits have brought nothing although
	// values were left, and it has neither come further than before nor had none left in between. A reader that is set
	// back brings its first values again, which says nothing. From then on it is told after each such wait, and once
	// with nil when the reader has nothing left to bring. A healthy reader that several processes of the owner share can
	// look so for a moment, and then the next wait that finds nothing left ends the report.
	Stalled func(kind string, at *markstore.Behind)
	// Unreadable is told of a mark that nobody can read. For a value that cannot be decoded that is at each look. A key
	// that no server reads looks like a missing one, so there it is once the store has refused the write a second time,
	// of a mark or of the end of one, or, for an agent that is suspending, once a second look has found nothing again. A
	// mark that was lost in between can look the same.
	Unreadable func(session string)
}

// Loop is the loop of one process of an owner.
type Loop struct {
	keys    Keys
	records Records
	options Options

	next map[string]string

	mu      sync.Mutex
	store   string
	turns   map[string]chan struct{}
	first   map[native.MarkKeyName]note
	refused map[string]note
	written map[string]write
	// sighted is the newest number that this process has seen of each mark and answer in the last two passes, for as long as a
	// first look at both answers is kept. The numbers of marks are those of the store sightedIn.
	sighted   map[native.MarkKeyName]sighting
	sightedIn string
	// unheard holds the sessions of answers that the owner's reader has brought, for as long as their record cannot be read or
	// written. The reader brings each once, and a pass goes through no agent at rest, so the record has to say that one is left.
	unheard map[string]bool

	// mayRestart says that the reader of the marks has nothing left to bring, or stands still. That is over with the first value
	// that it brings before others, to this process or to another. advances counts those.
	mayRestart atomic.Bool
	advances   atomic.Uint64
}

type seen struct {
	markstore.Look
	began time.Time
}

type note struct {
	found marks.Found
	left  *marks.Left
	// isAsked says that the second look at both answers has been asked for.
	isAsked bool
	at      time.Time
	markID  string
	store   string
}

func (n *note) isAbout(markID, store string) bool {
	return n != nil && n.markID == markID && n.store == store
}

func (n *note) about(markID, store string) *marks.Found {
	if !n.isAbout(markID, store) || n.left != nil {
		return nil
	}
	return &n.found
}

type sighting struct {
	revision uint64
	at       time.Time
}

type write struct {
	store    string
	revision uint64
	at       time.Time
}

// New returns a loop over the keys and the record of one owner.
func New(keys Keys, records Records, options Options) *Loop {
	options.PassEvery = cmp.Or(options.PassEvery, PassEvery)
	options.SecondLookAfter = cmp.Or(options.SecondLookAfter, marks.SecondLookAfter)
	if options.Passed == nil {
		options.Passed = func(error) {}
	}
	if options.Failed == nil {
		options.Failed = func(error) {}
	}
	if options.Unreadable == nil {
		options.Unreadable = func(string) {}
	}
	if options.Stalled == nil {
		options.Stalled = func(string, *markstore.Behind) {}
	}
	l := &Loop{keys: keys, records: bounded{records}, options: options, next: map[string]string{}, turns: map[string]chan struct{}{},
		first: map[native.MarkKeyName]note{}, sighted: map[native.MarkKeyName]sighting{}, unheard: map[string]bool{}, refused: map[string]note{}, written: map[string]write{}}
	l.mayRestart.Store(true)
	return l
}

// Run makes the passes, follows the owner's readers and takes each second look, until ctx ends.
func (l *Loop) Run(ctx context.Context) {
	var parts sync.WaitGroup
	defer parts.Wait()
	for _, kind := range agentKinds {
		parts.Go(func() {
			var at standstill
			for ctx.Err() == nil {
				if err := l.hears(ctx, kind, &at); err != nil {
					l.fails(ctx, err)
					rests(ctx, l.options.PassEvery/30)
				}
			}
		})
		parts.Go(func() {
			for rests(ctx, l.options.SecondLookAfter/10) {
				l.fails(ctx, l.looksAgain(ctx, kind))
			}
		})
	}
	next := time.NewTicker(l.options.PassEvery)
	defer next.Stop()
	for ctx.Err() == nil {
		if err := l.pass(ctx); ctx.Err() == nil {
			l.options.Passed(err)
		}
		select {
		case <-next.C:
		case <-ctx.Done():
		}
	}
}

// Look looks at the mark of session and does at once what is due there. A program calls it after a write of its
// record that asked for something: without it, the next pass does the same.
func (l *Loop) Look(ctx context.Context, session string) error {
	return l.looks(ctx, native.MarkKindMark, session, nil, nil)
}

func (l *Loop) finds(ctx context.Context, kind, session string) (seen, error) {
	began := time.Now()
	look, err := l.keys.Look(ctx, kind, session)
	if err == nil {
		l.sees(look)
	}
	return seen{look, began}, err
}

func rests(ctx context.Context, wait time.Duration) bool {
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-timer.C:
		return true
	case <-ctx.Done():
		return false
	}
}

func (l *Loop) fails(ctx context.Context, err error) {
	if err != nil && ctx.Err() == nil {
		l.options.Failed(err)
	}
}

type silence struct{ inARow atomic.Int64 }

const silentAt = 2

func (s *silence) hears(err error) {
	if outage := (*markstore.Outage)(nil); errors.As(err, &outage) || errors.Is(err, errNoAnswer) {
		s.inARow.Add(1)
	} else if !s.isNoted() {
		s.inARow.Store(0)
	}
}

func (s *silence) isNoted() bool { return s.inARow.Load() >= silentAt }

func never() bool { return false }

func sideBySide[T any](ctx context.Context, items []T, isOver func() bool, act func(T) error) (int, error) {
	begun := 0
	slots := make(chan struct{}, workers)
	var mu sync.Mutex
	var failures []error
	var group sync.WaitGroup
	for _, item := range items {
		slots <- struct{}{}
		if ctx.Err() != nil || isOver() {
			break
		}
		begun++
		group.Go(func() {
			defer func() { <-slots }()
			if err := act(item); err != nil {
				mu.Lock()
				defer mu.Unlock()
				failures = append(failures, err)
			}
		})
	}
	group.Wait()
	if more := len(failures) - failuresNamed; more > 0 {
		failures = append(failures[:failuresNamed], fmt.Errorf("and %d more", more))
	}
	return begun, errors.Join(failures...)
}

func (l *Loop) inTurn(ctx context.Context, session string, act func() error) error {
	done := make(chan struct{})
	for {
		l.mu.Lock()
		other, isTaken := l.turns[session]
		if !isTaken {
			l.turns[session] = done
		}
		l.mu.Unlock()
		if !isTaken {
			break
		}
		select {
		case <-other:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	defer func() {
		l.mu.Lock()
		delete(l.turns, session)
		l.mu.Unlock()
		close(done)
	}()
	return act()
}

// unlessFirst leaves out what another process has done first, and keeps each other failure that is joined with it.
func unlessFirst(err error) error {
	if joined, isJoined := err.(interface{ Unwrap() []error }); isJoined {
		var left []error
		for _, one := range joined.Unwrap() {
			left = append(left, unlessFirst(one))
		}
		return errors.Join(left...)
	}
	if errors.Is(err, ErrChanged) || errors.Is(err, markstore.ErrChanged) {
		return nil
	}
	return err
}

func (l *Loop) pass(ctx context.Context) error {
	store, err := l.keys.Store(ctx)
	l.mu.Lock()
	l.isIn(store)
	maps.DeleteFunc(l.first, func(_ native.MarkKeyName, first note) bool {
		return first.left != nil && time.Since(first.at) >= 2*l.options.PassEvery
	})
	maps.DeleteFunc(l.sighted, func(_ native.MarkKeyName, last sighting) bool { return time.Since(last.at) >= 2*l.options.PassEvery })
	maps.DeleteFunc(l.written, func(_ string, last write) bool { return time.Since(last.at) >= l.options.SecondLookAfter })
	l.mu.Unlock()
	failures := []error{err}
	complete, isNamed, err := l.findsComplete(ctx, store)
	failures = append(failures, err)
	sessions, err := l.records.Sessions(ctx)
	failures = append(failures, err)
	sessions = slices.Sorted(slices.Values(sessions))
	if err == nil || errors.Is(err, ErrUnknownState) {
		failures = append(failures, l.looksAtMarks(ctx, store, sessions, complete, isNamed))
	}
	for _, kind := range []string{native.MarkKindMail, native.MarkKindRoles} {
		failures = append(failures, l.looksAtEach(ctx, kind, sessions, func(session string, unanswered *silence) error {
			return l.looks(ctx, kind, session, nil, unanswered)
		}))
	}
	return errors.Join(append(failures, l.admitsUnheard(ctx, sessions), l.restarts(ctx))...)
}

// admitsUnheard notes the answers that the owner's reader has brought and whose record could not be read or written then. The
// pass has just tried each of sessions by itself. Those stay unheard all the same: that a pass has gone through a session
// does not say that its record could be read or saved, and a later pass may leave it out.
func (l *Loop) admitsUnheard(ctx context.Context, sessions []string) error {
	l.mu.Lock()
	unheard := slices.Sorted(maps.Keys(l.unheard))
	l.mu.Unlock()
	unheard = slices.DeleteFunc(unheard, func(session string) bool {
		_, isTried := slices.BinarySearch(sessions, session)
		return isTried
	})
	var unanswered silence
	_, err := sideBySide(ctx, unheard, unanswered.isNoted, func(session string) error {
		err := l.inTurn(ctx, session, func() error {
			if err := l.admits(ctx, session); err != nil {
				return err
			}
			return l.hearsOfAnswer(ctx, session)
		})
		unanswered.hears(err)
		return unlessFirst(err)
	})
	return err
}

// admits notes in the record of an agent at rest that an answer can be left. From then on each pass of each process looks at both
// answers, until two looks have found none. A session without a row gets one for that.
func (l *Loop) admits(ctx context.Context, session string) error {
	row, isKnown, err := l.records.Load(ctx, session)
	if err != nil {
		return fmt.Errorf("markowner: load the record of %s: %w", session, err)
	}
	agent := marks.Agent{IsDeleted: true}
	if isKnown {
		agent = row.Agent()
	}
	if agent.IsAtRest() {
		if err := row.Save(ctx, agent.Owes("", false), ""); err != nil {
			return err
		}
	}
	l.isUnheard(session, false)
	return nil
}

func (l *Loop) isUnheard(session string, is bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if is {
		l.unheard[session] = true
	} else {
		delete(l.unheard, session)
	}
}

// restarts sets the reader of the marks back, once it has come through since the last time: to its last value, or to one
// behind which it stands still for every process. Were one set back that still goes on, for this process or for another,
// it would never come past its first values, and nobody would hear of a mark behind them.
func (l *Loop) restarts(ctx context.Context) error {
	if !l.mayRestart.CompareAndSwap(true, false) {
		return nil
	}
	before := l.advances.Load()
	err := l.keys.Restart(ctx)
	if err != nil && l.advances.Load() == before {
		l.mayRestart.Store(true)
	}
	return err
}

// findsComplete looks at the owner's complete key. isNamed says that this pass has no store to write there. An
// operator's word that the owner is gone is over with this pass, whatever the records say: the store stays the one that
// he named, and in that store a missing mark has counted as ended since.
func (l *Loop) findsComplete(ctx context.Context, store string) (complete markstore.Look, isNamed bool, err error) {
	if store == "" {
		return complete, true, nil
	}
	complete, err = l.keys.Look(ctx, native.MarkKindComplete, "")
	if err == nil && marks.IsOwnerGoneIn(store, complete.Data) {
		err = l.names(ctx, store, complete)
	}
	return complete, err != nil || marks.IsCompleteIn(store, complete.Data), err
}

func (l *Loop) names(ctx context.Context, store string, complete markstore.Look) error {
	if err := l.isStillIn(ctx, store); err != nil {
		return err
	}
	_, err := l.keys.SetComplete(ctx, store, complete)
	return unlessFirst(err)
}

func (l *Loop) looksAtMarks(ctx context.Context, store string, sessions []string, complete markstore.Look, isNamed bool) error {
	if isNamed {
		return l.looksAtEach(ctx, native.MarkKindMark, sessions, func(session string, unanswered *silence) error {
			return l.looks(ctx, native.MarkKindMark, session, nil, unanswered)
		})
	}
	err := l.looksAtEach(ctx, native.MarkKindMark, sessions, func(session string, unanswered *silence) error {
		return l.putsRight(ctx, session, unanswered)
	})
	return errors.Join(err, l.completes(ctx, store, complete))
}

func (l *Loop) completes(ctx context.Context, store string, complete markstore.Look) error {
	sessions, err := l.records.Sessions(ctx)
	if err != nil {
		return err
	}
	var unanswered silence
	_, err = sideBySide(ctx, sessions, unanswered.isNoted, func(session string) error {
		_, agent, err := l.loads(ctx, session)
		unanswered.hears(err)
		if err == nil && !agent.AllowsComplete(store) {
			err = fmt.Errorf("the mark of %s was set in another store", session)
		}
		return err
	})
	if err != nil {
		return fmt.Errorf("markowner: complete cannot name the store %s yet: %w", store, err)
	}
	return l.names(ctx, store, complete)
}

// isIn keeps the store of marks that is there. The numbers of the last one say nothing about its keys. The caller holds l.mu.
func (l *Loop) isIn(store string) {
	if l.store = store; store == "" || store == l.sightedIn {
		return
	}
	l.sightedIn = store
	maps.DeleteFunc(l.sighted, func(key native.MarkKeyName, _ sighting) bool { return key.Kind == native.MarkKindMark })
}

func (l *Loop) isStillIn(ctx context.Context, store string) error {
	now, err := l.keys.Store(ctx)
	if err != nil || now == store {
		return errors.Join(err, ctx.Err())
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.isIn(now)
	return fmt.Errorf("markowner: the store of marks is %s by now: %w", now, ErrChanged)
}

func (l *Loop) looksAtEach(ctx context.Context, kind string, sessions []string, look func(string, *silence) error) error {
	at, _ := slices.BinarySearch(sessions, l.next[kind])
	sessions = slices.Concat(sessions[at:], sessions[:at])
	var unanswered silence
	begun, err := sideBySide(ctx, sessions, unanswered.isNoted, func(session string) error { return look(session, &unanswered) })
	l.next[kind] = ""
	if begun < len(sessions) {
		l.next[kind] = sessions[begun]
	}
	return err
}

func (l *Loop) putsRight(ctx context.Context, session string, unanswered *silence) error {
	for range 3 {
		look, err := l.finds(ctx, native.MarkKindMark, session)
		if err == nil {
			err = l.inTurn(ctx, session, func() error { return l.judgesMark(ctx, look, nil) })
		}
		unanswered.hears(err)
		if err == nil || unlessFirst(err) != nil {
			return err
		}
	}
	return nil
}

const standstillWaits = 3

// standstill counts the waits that brought nothing although values were left, since the reader last had none left or
// brought one past at. One that is set back brings the first ones again, which says nothing. A wait of
// another process can end so right after that process has set the reader back, but between two of those the reader has
// none left.
//
// last and rests are the number at which the reader stood at the last such wait, and how many have found it there since. A
// reader that was set back can go on below at, for this process or for another, and is not set back again while it does.
type standstill struct {
	at      uint64
	created time.Time
	waits   int
	isTold  bool
	last    uint64
	rests   int
}

func (l *Loop) follows(kind string, still *standstill, brought markstore.Brought, err error) error {
	var behind *markstore.Behind
	switch isBehind := errors.As(err, &behind); {
	case isBehind:
		if behind.Delivered != still.last || !behind.Created.Equal(still.created) {
			still.last = behind.Delivered
			l.goesOn(kind, still)
		}
		if behind.Delivered > still.at || !behind.Created.Equal(still.created) {
			still.at, still.created, still.waits = behind.Delivered, behind.Created, 0
		}
		still.waits, still.rests = still.waits+1, still.rests+1
		if still.isTold = still.isTold || still.waits >= standstillWaits; still.isTold {
			l.options.Stalled(kind, behind)
		}
		if kind == native.MarkKindMark && still.rests >= standstillWaits {
			l.mayRestart.Store(true)
		}
		return nil
	case brought.IsThrough:
		if kind == native.MarkKindMark {
			l.mayRestart.Store(true)
		}
		if still.isTold {
			l.options.Stalled(kind, nil)
		}
		*still = standstill{}
	default:
		l.goesOn(kind, still)
		for _, look := range brought.Looks {
			if look.Revision > still.at {
				still.at, still.waits = look.Revision, 0
			}
		}
	}
	return err
}

// goesOn notes that the reader has come further and has more to bring: nobody sets it back then, for having stood still or having
// brought everything before that. Another process can have set it back meanwhile.
func (l *Loop) goesOn(kind string, still *standstill) {
	if still.rests = 0; kind == native.MarkKindMark {
		l.advances.Add(1)
		l.mayRestart.Store(false)
	}
}

func (l *Loop) hears(ctx context.Context, kind string, still *standstill) error {
	began := time.Now()
	brought, err := l.keys.Changes(ctx, kind, l.options.PassEvery/6)
	err = l.follows(kind, still, brought, err)
	newest := map[string]seen{}
	for _, look := range brought.Looks {
		if look.Key.Kind == kind {
			l.sees(look)
			newest[look.Key.Session] = seen{look, began}
		}
	}
	_, failed := sideBySide(ctx, slices.Collect(maps.Values(newest)), never, func(look seen) error {
		err := l.inTurn(ctx, look.Key.Session, func() error { return l.judges(ctx, look, nil) })
		if err != nil && look.Key.Kind != native.MarkKindMark {
			l.isUnheard(look.Key.Session, true)
		}
		return unlessFirst(err)
	})
	return errors.Join(err, failed)
}

func (l *Loop) looksAgain(ctx context.Context, kind string) error {
	var due []native.MarkKeyName
	l.mu.Lock()
	for key, first := range l.first {
		if (key.Kind == kind || kind == native.MarkKindMark && key.Kind == bothAnswers) && !first.isAsked && l.isOld(first, time.Now()) {
			due = append(due, key)
			first.isAsked = key.Kind == bothAnswers
			l.first[key] = first
		}
	}
	l.mu.Unlock()
	var unanswered silence
	_, err := sideBySide(ctx, due, unanswered.isNoted, func(key native.MarkKeyName) error {
		if key.Kind == bothAnswers {
			err := l.inTurn(ctx, key.Session, func() error { return l.looksAtAnswers(ctx, key.Session) })
			unanswered.hears(err)
			return unlessFirst(err)
		}
		first := l.firstLook(key)
		if first == nil {
			return nil
		}
		return l.looks(ctx, kind, key.Session, first, &unanswered)
	})
	return err
}

func (l *Loop) firstLook(key native.MarkKeyName) *note {
	l.mu.Lock()
	defer l.mu.Unlock()
	first, isNoted := l.first[key]
	if !isNoted || !l.isOld(first, time.Now()) {
		return nil
	}
	delete(l.first, key)
	return &first
}

func (l *Loop) isOld(first note, now time.Time) bool {
	return now.Sub(first.at) >= l.options.SecondLookAfter
}

func (l *Loop) looks(ctx context.Context, kind, session string, before *note, unanswered *silence) error {
	look, err := l.finds(ctx, kind, session)
	if err == nil {
		err = unlessFirst(l.inTurn(ctx, session, func() error { return l.judges(ctx, look, before) }))
	}
	if unanswered != nil {
		unanswered.hears(err)
	}
	return err
}

func (l *Loop) judges(ctx context.Context, look seen, before *note) error {
	err := l.judgesOnce(ctx, look, before)
	for again := 0; again < 2 && errors.Is(err, ErrChanged); again++ {
		err = l.judgesOnce(ctx, look, before)
	}
	return err
}

func (l *Loop) judgesOnce(ctx context.Context, look seen, before *note) error {
	if look.Key.Kind == native.MarkKindMark {
		return l.judgesMark(ctx, look, before)
	}
	row, agent, err := l.loads(ctx, look.Key.Session)
	if err != nil {
		return err
	}
	act := agent.JudgeAnswer(look.Key.Kind, look.Found, before.about(agent.EndID(), l.storeNow()))
	l.remembers(look, agent, act)
	switch act {
	case marks.ActKeep:
		return row.Save(ctx, agent.Keep(look.Key.Kind, look.Found), "")
	case marks.ActStart:
		return l.starts(ctx, row, agent, look, wordsOfAnswer(look.Look))
	case marks.ActMarked:
		if err := l.takes(ctx, row, agent, look, "mark: lost, and written again"); err != nil {
			return err
		}
		return l.judgesOnce(ctx, look, nil)
	case marks.ActClear:
		if agent.IsAtRest() {
			if err := l.admits(ctx, look.Key.Session); err != nil {
				return err
			}
		}
		return l.hearsOfAnswer(ctx, look.Key.Session)
	default:
		return nil
	}
}

// bothAnswers is the kind under which the loop notes a look at both answers of a session.
const bothAnswers = "both answers"

// findsLeft looks at both answers of a session, after a look that has found at under the key of its mark. before is what an
// earlier look at least SecondLookAfter ago has found, nil for none: one beside the same mark, and not one from before the last
// pass. An older look than this process has seen is noted for no second one. Where err is set, left holds what the other look
// found. Whoever acts on what left does not show asks isCurrent once more.
func (l *Loop) findsLeft(ctx context.Context, agent marks.Agent, at markstore.Look) (left marks.Left, before *marks.Left, err error) {
	session, began := at.Key.Session, time.Now()
	mail, noMail := l.finds(ctx, native.MarkKindMail, session)
	roles, noRoles := l.finds(ctx, native.MarkKindRoles, session)
	left = marks.Left{Mail: mail.Found, Roles: roles.Found}
	if err := errors.Join(noMail, noRoles); err != nil {
		return left, nil, err
	}
	mark, _ := native.DecodeMark(at.Data)
	isCurrent := l.isCurrent(at, left, true)
	l.mu.Lock()
	defer l.mu.Unlock()
	key := native.MarkKeyName{Kind: bothAnswers, Session: session}
	first, isNoted := l.first[key]
	isSame := isNoted && first.markID == mark.ID && first.left.Equal(left)
	switch {
	case !isCurrent:
		delete(l.first, key)
	case isSame && l.isOld(first, began):
		return left, first.left, nil
	case !isSame && agent.IsAtRest() && left.Equal(marks.Left{}):
		delete(l.first, key)
	case !isSame:
		l.first[key] = note{left: &left, at: time.Now(), markID: mark.ID}
	}
	return left, nil, nil
}

// sees keeps the number of the mark or the answer that look has found, or of its removal.
func (l *Loop) sees(look markstore.Look) {
	if look.Revision == 0 || look.Key.Kind == native.MarkKindComplete {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	key := native.MarkKeyName{Kind: look.Key.Kind, Session: look.Key.Session}
	if look.Revision >= l.sighted[key].revision {
		l.sighted[key] = sighting{look.Revision, time.Now()}
	}
}

// isCurrent reports whether this process has seen no newer value of a mark and its two answers than look at the mark and left
// show. An older one says nothing of what is there now, also where two looks agree. The caller asks right before it changes what
// the owner owes, or acts on what left does not show, since the owner's reader can bring a value at any moment. An answer that
// comes later than that is judged by itself (hears), and the owner then owes its end (marks.Agent.Clears). A key of the mark that
// holds nothing proves nothing, and neither does an answer that could not be read, where isWhole is not set.
func (l *Loop) isCurrent(look markstore.Look, left marks.Left, isWhole bool) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	is := func(kind string, revision uint64, mayMiss bool) bool {
		return revision == 0 && mayMiss || revision >= l.sighted[native.MarkKeyName{Kind: kind, Session: look.Key.Session}].revision
	}
	return is(native.MarkKindMark, look.Revision, true) && is(native.MarkKindMail, left.Mail.Revision, !isWhole) && is(native.MarkKindRoles, left.Roles.Revision, !isWhole)
}

// replies keeps an end by somebody else over a session whose agent runs, and then goes on with the look: the owner's own end
// takes the place of that one. A session that the owner does not know has no record to keep it in.
func (l *Loop) replies(ctx context.Context, row Row, agent marks.Agent, look seen, store string) error {
	ended, err := native.DecodeMark(look.Data)
	if err != nil {
		return err
	}
	agent = agent.Ended(ended, marks.NewID(rand.Reader))
	if row == nil {
		return l.ends(ctx, nil, agent, look, store)
	}
	if err := row.Save(ctx, agent, ""); err != nil {
		return err
	}
	return l.judgesMark(ctx, look, nil)
}

// hearsOfAnswer looks at the mark of an agent that runs and is owed no end, since an answer to it has come or gone.
func (l *Loop) hearsOfAnswer(ctx context.Context, session string) error {
	ctx, cancel := context.WithTimeout(ctx, endAtOnceWithin)
	defer cancel()
	return l.looksAtAnswers(ctx, session)
}

// looksAtAnswers judges a session by its mark and both answers, also where the record of its agent is at rest.
func (l *Loop) looksAtAnswers(ctx context.Context, session string) error {
	look, err := l.finds(ctx, native.MarkKindMark, session)
	if err != nil {
		return err
	}
	row, agent, err := l.loads(ctx, session)
	if store := l.storeNow(); err == nil && agent.IsAtRest() && agent.JudgeMark(store, look.Found, nil) == marks.ActNone {
		return l.clears(ctx, row, agent, look, store)
	}
	return errors.Join(err, l.judges(ctx, look, nil))
}

// clears looks at both answers of an agent that runs and is owed no end, after a look that found no mark that stands, and
// changes the record by what they say (marks.Agent.Clears).
func (l *Loop) clears(ctx context.Context, row Row, agent marks.Agent, look seen, store string) error {
	left, before, unread := l.findsLeft(ctx, agent, look.Look)
	ended, _ := native.DecodeMark(look.Data)
	next, isChanged := agent.Clears(look.Found, left, before, unread == nil, goesSoon(ended))
	switch {
	case !isChanged, !l.isCurrent(look.Look, left, unread == nil), row == nil && next.EndID() == "":
		return unread
	case row == nil:
		return errors.Join(unread, l.ends(ctx, nil, next, look, store))
	}
	if err := row.Save(ctx, next, ""); err != nil || next.IsAtRest() {
		return errors.Join(unread, err)
	}
	return errors.Join(unread, l.judgesMark(ctx, look, nil))
}

// goesSoon reports whether an end of the owner's has less than half of its time left.
func goesSoon(end native.Mark) bool { return time.Since(end.At) >= native.MarkEndedTTL/2 }

func (l *Loop) storeNow() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.store
}

func (l *Loop) loads(ctx context.Context, session string) (Row, marks.Agent, error) {
	row, isKnown, err := l.records.Load(ctx, session)
	if err != nil {
		return nil, marks.Agent{}, fmt.Errorf("markowner: load the record of %s: %w", session, err)
	}
	if !isKnown {
		return nil, marks.Agent{IsDeleted: true}, nil
	}
	return row, row.Agent(), nil
}

func (l *Loop) remembers(look seen, agent marks.Agent, act marks.Act) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if act != marks.ActLookAgain {
		delete(l.first, look.Key)
	} else if _, isNoted := l.first[look.Key]; !isNoted {
		l.first[look.Key] = note{found: look.Found, at: time.Now(), markID: agent.EndID(), store: l.store}
	}
}

func (l *Loop) isBehind(look seen, store string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	last := l.written[look.Key.Session]
	return last.store == store && look.Revision < last.revision
}

func (l *Loop) wrote(session, store string, revision uint64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.written[session] = write{store: store, revision: revision, at: time.Now()}
}

func (l *Loop) judgesMark(ctx context.Context, look seen, before *note) error {
	session := look.Key.Session
	row, agent, err := l.loads(ctx, session)
	if err != nil {
		return err
	}
	store := l.storeNow()
	if agent.State == marks.AgentSuspended || agent.State == marks.AgentStarting {
		before = l.refusal(session, look.began)
	}
	act := agent.JudgeMark(store, look.Found, before.about(agent.EndID(), store))
	l.remembers(look, agent, act)
	switch act {
	case marks.ActMark, marks.ActStart:
		if agent.State == marks.AgentSuspending && l.isBehind(look, store) {
			return nil
		}
	case marks.ActLookAgain, marks.ActEnd, marks.ActClear:
	default:
		l.forgetsRefusal(session)
	}
	if _, err := native.DecodeMark(look.Data); err != nil && look.Data != nil {
		l.options.Unreadable(session)
	}
	switch act {
	case marks.ActMark:
		return l.sets(ctx, row, agent, look, store)
	case marks.ActMarked:
		return l.takes(ctx, row, agent, look, "mark: lost, and written again")
	case marks.ActEnd:
		return l.ends(ctx, row, agent, look, store)
	case marks.ActAdopt:
		return l.adopts(ctx, row, agent, look)
	case marks.ActStart:
		if agent.State == marks.AgentSuspending {
			return l.starts(ctx, row, agent, look, "mark: lost, or never written")
		}
		if err := l.sets(ctx, row, agent, look, store); !isStoreRefusal(err) {
			return err
		}
		l.options.Unreadable(session)
		return l.starts(ctx, row, agent.Unmarked(store), look, "mark: missing, and the store refuses it")
	case marks.ActEnded:
		mark, err := native.DecodeMark(look.Data)
		if err != nil {
			return err
		}
		return l.starts(ctx, row, agent.Ended(mark, marks.NewID(rand.Reader)), look, wordsOfMark(look.Look))
	case marks.ActClear:
		return l.clears(ctx, row, agent, look, store)
	case marks.ActAnswer:
		return l.replies(ctx, row, agent, look, store)
	default:
		return nil
	}
}

func (l *Loop) sets(ctx context.Context, row Row, agent marks.Agent, look seen, store string) error {
	if store == "" {
		return nil
	}
	session := look.Key.Session
	if agent.State == marks.AgentSuspending && agent.EndID() == "" {
		left, before, err := l.findsLeft(ctx, agent, look.Look)
		if err != nil {
			return err
		}
		drain := left.Judge(before, "")
		if drain == marks.DrainAgain || !l.isCurrent(look.Look, left, true) {
			return nil
		}
		if drain == marks.DrainLeft {
			ended, _ := native.DecodeMark(look.Data)
			next, _ := agent.Start().Clears(look.Found, left, before, true, goesSoon(ended))
			return row.Save(ctx, next, "an answer to an earlier mark is left")
		}
	}
	if err := l.isStillIn(ctx, store); err != nil {
		return err
	}
	if !agent.HasOpenMark(store) {
		agent = agent.Opens(marks.NewID(rand.Reader), store, time.Now())
		if err := row.Save(ctx, agent, ""); err != nil {
			return err
		}
	}
	host, title := row.Label()
	mark := native.Mark{State: native.MarkStateStands, ID: agent.OpenID, At: agent.SuspendedAt,
		Host: shown(host, native.MarkHostMaxBytes), Title: shown(title, native.MarkTitleMaxBytes)}
	revision, err := l.keys.Set(ctx, store, look.Look, mark)
	switch {
	case isStoreRefusal(err) && look.Data == nil:
		l.notesRefusal(session, agent.EndID(), store)
	case err == nil || isStoreRefusal(err):
		l.forgetsRefusal(session)
	}
	if err != nil {
		return err
	}
	l.wrote(session, store, revision)
	written := look.Look
	written.Revision = revision
	if written.Data, err = native.EncodeMark(mark); err != nil {
		return err
	}
	return l.judgesMark(ctx, seen{written, time.Now()}, nil)
}

func isStoreRefusal(err error) bool { return errors.Is(err, markstore.ErrChanged) }

func (l *Loop) refusal(session string, now time.Time) *note {
	l.mu.Lock()
	defer l.mu.Unlock()
	refused, isRefused := l.refused[session]
	if !isRefused || !l.isOld(refused, now) {
		return nil
	}
	return &refused
}

func (l *Loop) notesRefusal(session, markID, store string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if last := l.refused[session]; last.about(markID, store) == nil {
		l.refused[session] = note{at: time.Now(), markID: markID, store: store}
	}
}

func (l *Loop) forgetsRefusal(session string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.refused, session)
}

func (l *Loop) adopts(ctx context.Context, row Row, agent marks.Agent, look seen) error {
	return row.Save(ctx, agent.Adopts(look.Found), "mark: stands, and the record does not name it")
}

// ends writes the owner's own end over what a look found, where marks.Agent.OwnEnd lets one go out, and under the id that it
// says. No other step of the loop writes an end.
func (l *Loop) ends(ctx context.Context, row Row, agent marks.Agent, look seen, store string) error {
	session := look.Key.Session
	ending := agent.OwnEnd(look.Found, nil, nil)
	if ending.Step == marks.EndNeedsAnswers {
		left, before, err := l.findsLeft(ctx, agent, look.Look)
		if err != nil {
			return err
		}
		if ending = agent.OwnEnd(look.Found, &left, before); !l.isCurrent(look.Look, left, true) {
			return nil
		}
	}
	switch {
	case ending.Step == marks.EndOwes && row == nil:
		return l.ends(ctx, nil, agent.Owes(ending.ID, true), look, store)
	case ending.Step == marks.EndOwes:
		if err := row.Save(ctx, agent.Owes(ending.ID, true), ""); err != nil {
			return err
		}
		return l.judgesMark(ctx, look, nil)
	case ending.Step != marks.EndGoes:
		return nil
	}
	id := cmp.Or(ending.ID, marks.NewID(rand.Reader))
	revision, err := l.keys.Set(ctx, store, look.Look, endUnder(id, row, ending.Reason))
	switch {
	case err == nil || look.Data != nil:
		l.forgetsRefusal(session)
	case isStoreRefusal(err):
		if l.refusal(session, look.began) != nil {
			l.options.Unreadable(session)
		}
		l.notesRefusal(session, agent.EndID(), store)
	}
	if err != nil {
		return err
	}
	l.wrote(session, store, revision)
	l.sees(markstore.Look{Key: look.Key, Found: marks.Found{Revision: revision}})
	if row == nil {
		return nil
	}
	return row.Save(ctx, agent.Over(id), "")
}

func endUnder(id string, row Row, reason string) native.Mark {
	end := native.Mark{State: native.MarkStateEnded, ID: id, At: time.Now(), Reason: reason}
	if row != nil {
		host, title := row.Label()
		end.Host, end.Title = shown(host, native.MarkHostMaxBytes), shown(title, native.MarkTitleMaxBytes)
	}
	return end
}

// takes has the open mark in force, and starts an agent that does not run.
func (l *Loop) takes(ctx context.Context, row Row, agent marks.Agent, look seen, why string) error {
	if agent.State == marks.AgentSuspending {
		return row.Save(ctx, agent.Marked(), "")
	}
	return l.starts(ctx, row, agent.Marked(), look, why)
}

func (l *Loop) starts(ctx context.Context, row Row, agent marks.Agent, look seen, why string) error {
	next, was := agent.Start(), row.Agent()
	if next.State == was.State {
		why = ""
		if next.MarkEndedAs == was.MarkEndedAs && next.UnmarkedIn == was.UnmarkedIn && next.MarkID == was.MarkID && next.MarkStore == was.MarkStore && next.OpenID == was.OpenID {
			return nil
		}
	}
	if err := row.Save(ctx, next, why); err != nil || next.State != marks.AgentRunning || next.IsAtRest() {
		return err
	}
	return l.looksAtMark(ctx, look.Key.Session)
}

func (l *Loop) looksAtMark(ctx context.Context, session string) error {
	soon, cancel := context.WithTimeout(ctx, endAtOnceWithin)
	defer cancel()
	mark, err := l.finds(soon, native.MarkKindMark, session)
	if err != nil {
		return err
	}
	return l.judges(soon, mark, nil)
}

func wordsOfAnswer(look markstore.Look) string {
	words := look.Key.Kind + ": "
	answer, err := marks.DecodeAnswer(look.Key.Kind, look.Data)
	switch {
	case look.Data == nil:
		return words + "missing"
	case err != nil:
		return words + "cannot be decoded"
	case answer.State == native.AnswerStateWaits:
		return words + "waits since " + answer.Since.UTC().Format(time.RFC3339)
	case answer.State == native.AnswerStateRefused:
		return words + "refused: " + answer.Reason
	default:
		return words + "another answer than the one on which the agent was frozen"
	}
}

func wordsOfMark(look markstore.Look) string {
	mark, err := native.DecodeMark(look.Data)
	if look.Data == nil || err != nil {
		return "mark: missing"
	}
	return "mark: ended: " + mark.Reason
}

func shown(text string, limit int) string {
	text = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, strings.ToValidUTF8(text, "\uFFFD"))
	if len(text) <= limit {
		return text
	}
	for limit > 0 && !utf8.RuneStart(text[limit]) {
		limit--
	}
	return text[:limit]
}
