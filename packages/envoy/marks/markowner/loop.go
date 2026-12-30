package markowner

import (
	"bytes"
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
//
//   - PassEvery and SecondLookAfter replace PassEvery and marks.SecondLookAfter, for a test.
//   - Passed is told of each pass, with what failed in it or nil, and Failed of each failure between two passes. What another
//     process of the owner did first is no failure. A pass that could not put every mark right after a loss of the store names
//     the sessions, for complete stays unwritten until it can.
//   - Stalled is told of the owner's reader of the keys of kind that stands still: three waits have brought nothing although
//     values were left, and it has neither come further than before nor had none left in between. A reader that is set back
//     brings its first values again, which says nothing. From then on it is told after each such wait, and once with nil when
//     the reader has nothing left to bring. A healthy reader that several processes of the owner share can look so for a
//     moment, and then the next wait that finds nothing left ends the report.
//   - Unreadable is told of a mark that nobody can read. For a value that cannot be decoded that is at each look. A key that no
//     server reads looks like a missing one, so there it is once the store has refused the write a second time, of a mark or of
//     the end of one, or, for an agent that is suspending, once a second look has found nothing again. A mark that was lost in
//     between can look the same.
type Options struct {
	PassEvery, SecondLookAfter time.Duration
	Passed, Failed             func(error)
	Stalled                    func(kind string, at *markstore.Behind)
	Unreadable                 func(session string)
}

// Loop is the loop of one process of an owner.
type Loop struct {
	keys    Keys
	records Records
	options Options

	next map[string]string

	mu         sync.Mutex
	store      string
	turns      map[string]chan struct{}
	first      map[native.MarkKeyName]note
	refused    map[string]note
	written    map[string]write
	sighted    map[native.MarkKeyName]sighting
	sightedIn  string
	lastAnswer map[native.MarkKeyName]seen
	order      uint64
	unheard    map[native.MarkKeyName][]*unsaved
	ended      map[string][]*unsaved

	mayRestart bool
	advances   uint64
}

type seen struct {
	markstore.Look
	began time.Time
	order uint64
}

type unsaved struct {
	seen
	tried time.Time
}

func (l *Loop) begins() seen {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.order++
	return seen{began: time.Now(), order: l.order}
}

type note struct {
	found   marks.Found
	left    *marks.Left
	isAsked bool
	restID  string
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
	l := &Loop{keys: keys, records: bounded{records}, options: options, mayRestart: true, next: map[string]string{}, turns: map[string]chan struct{}{},
		first: map[native.MarkKeyName]note{}, sighted: map[native.MarkKeyName]sighting{}, lastAnswer: map[native.MarkKeyName]seen{}, unheard: map[native.MarkKeyName][]*unsaved{}, ended: map[string][]*unsaved{}, refused: map[string]note{}, written: map[string]write{}}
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
	at := l.begins()
	look, err := l.keys.Look(ctx, kind, session)
	if at.Look = look; err == nil {
		l.sees(look)
	}
	return at, err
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
	began := time.Now()
	store, err := l.keys.Store(ctx)
	l.mu.Lock()
	l.isIn(store)
	maps.DeleteFunc(l.first, func(_ native.MarkKeyName, first note) bool {
		return first.left != nil && time.Since(first.at) >= 2*l.options.PassEvery
	})
	maps.DeleteFunc(l.sighted, func(_ native.MarkKeyName, last sighting) bool { return time.Since(last.at) >= 2*l.options.PassEvery })
	maps.DeleteFunc(l.lastAnswer, func(_ native.MarkKeyName, last seen) bool { return time.Since(last.began) >= 2*l.options.PassEvery })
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
	return errors.Join(append(failures, l.hearsAgain(ctx, began), l.restarts(ctx))...)
}

const unsavedValues = "unsaved values"

func (l *Loop) hearsAgain(ctx context.Context, began time.Time) error {
	due := map[string][]*unsaved{}
	l.mu.Lock()
	for session, ends := range l.ended {
		if slices.ContainsFunc(ends, func(end *unsaved) bool { return end.tried.Before(began) }) {
			due[session] = nil
		}
	}
	for key, answers := range l.unheard {
		for _, answer := range answers {
			if answer.tried.Before(began) {
				due[key.Session] = append(due[key.Session], answer)
			}
		}
	}
	l.mu.Unlock()
	return l.looksAtEach(ctx, unsavedValues, slices.Sorted(maps.Keys(due)), func(session string, unanswered *silence) error {
		err := l.inTurn(ctx, session, func() error {
			if err := l.savesEnds(ctx, session, nil); err != nil {
				return err
			}
			var failures []error
			for _, answer := range due[session] {
				err := l.judges(ctx, answer.seen, nil)
				l.tries(answer, err)
				failures = append(failures, err)
			}
			return errors.Join(failures...)
		})
		unanswered.hears(err)
		return unlessFirst(err)
	})
}

func (l *Loop) isUnheard(look seen) {
	if look.Key.Kind == native.MarkKindMark {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	key := native.MarkKeyName{Kind: look.Key.Kind, Session: look.Key.Session}
	kept := l.unheard[key]
	for _, last := range kept {
		last.tried = time.Now()
	}
	id, isAnswer := marks.AnsweredMark(key.Kind, look.Data)
	if look.Data == nil || !isAnswer && len(kept) > 0 {
		return
	}
	at := slices.IndexFunc(kept, func(last *unsaved) bool {
		of, _ := marks.AnsweredMark(key.Kind, last.Data)
		return of == id
	})
	switch {
	case at < 0:
		l.unheard[key] = append(kept, &unsaved{look, time.Now()})
	case !isNone(look.Look) || isNone(kept[at].Look):
		kept[at] = &unsaved{look, time.Now()}
	}
}

func isNone(look markstore.Look) bool {
	answer, err := marks.DecodeAnswer(look.Key.Kind, look.Data)
	return err == nil && answer.State == native.AnswerStateNone
}

func (l *Loop) tries(answer *unsaved, err error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if answer.tried = time.Now(); err != nil {
		return
	}
	key := native.MarkKeyName{Kind: answer.Key.Kind, Session: answer.Key.Session}
	left := slices.DeleteFunc(slices.Clone(l.unheard[key]), func(kept *unsaved) bool { return kept == answer })
	if l.unheard[key] = left; len(left) == 0 {
		delete(l.unheard, key)
	}
}

func isEnd(look markstore.Look) bool {
	_, isNew := marks.Agent{}.Notes(look.Found, "")
	return look.Key.Kind == native.MarkKindMark && isNew
}

func isSame(a, b markstore.Look) bool { return a.Revision == b.Revision && bytes.Equal(a.Data, b.Data) }

func (l *Loop) keepsEnd(look markstore.Look) {
	session := look.Key.Session
	if isEnd(look) && !slices.ContainsFunc(l.ended[session], func(end *unsaved) bool { return bytes.Equal(end.Data, look.Data) }) {
		l.ended[session] = append(l.ended[session], &unsaved{seen: seen{look, time.Now(), l.order}})
	}
}

func (l *Loop) hasEnd(look markstore.Look) {
	l.mu.Lock()
	defer l.mu.Unlock()
	session := look.Key.Session
	left := slices.DeleteFunc(slices.Clone(l.ended[session]), func(end *unsaved) bool { return bytes.Equal(end.Data, look.Data) })
	if l.ended[session] = left; len(left) == 0 {
		delete(l.ended, session)
	}
}

func (l *Loop) unsavedEnds(session string, at *seen) []*unsaved {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.DeleteFunc(slices.Clone(l.ended[session]), func(end *unsaved) bool {
		return at != nil && at.Key.Kind == native.MarkKindMark && isSame(end.Look, at.Look)
	})
}

func (l *Loop) savesEnds(ctx context.Context, session string, at *seen) error {
	for _, end := range l.unsavedEnds(session, at) {
		var err error
		for again := 0; again < 3 && (again == 0 || errors.Is(err, ErrChanged)); again++ {
			var row Row
			var agent marks.Agent
			if row, agent, err = l.loads(ctx, session); err == nil {
				err = l.notes(ctx, row, agent, end.seen)
			}
		}
		if err != nil {
			l.mu.Lock()
			defer l.mu.Unlock()
			end.tried = time.Now()
			return err
		}
	}
	return nil
}

func (l *Loop) notes(ctx context.Context, row Row, agent marks.Agent, look seen) error {
	noted, isNew := agent.Notes(look.Found, marks.NewID(rand.Reader))
	if isNew {
		why := ""
		if noted.State != agent.State {
			why = wordsOfMark(look.Look)
		}
		if err := row.Save(ctx, noted, why); err != nil {
			return err
		}
	}
	l.hasEnd(look.Look)
	return nil
}

func (l *Loop) restarts(ctx context.Context) error {
	l.mu.Lock()
	may, before := l.mayRestart, l.advances
	l.mayRestart = false
	l.mu.Unlock()
	if !may {
		return nil
	}
	err := l.keys.Restart(ctx)
	if err != nil {
		l.mu.Lock()
		defer l.mu.Unlock()
		l.mayRestart = l.mayRestart || l.advances == before
	}
	return err
}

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
			err = l.inTurn(ctx, session, func() error { return l.judgesOnce(ctx, look, nil) })
		}
		unanswered.hears(err)
		if err == nil || unlessFirst(err) != nil {
			return err
		}
	}
	return nil
}

const standstillWaits = 3

type standstill struct {
	store    string
	last     uint64
	created  time.Time
	waits    int
	furthest uint64
	stood    int
	isTold   bool
}

func (s *standstill) isStalled() bool {
	return s.waits >= standstillWaits || s.stood >= standstillWaits
}

func (l *Loop) follows(kind string, still *standstill, brought markstore.Brought, err error) error {
	var behind *markstore.Behind
	switch isBehind := errors.As(err, &behind); {
	case isBehind:
		if behind.Delivered != still.last || !behind.Created.Equal(still.created) {
			still.last, still.created = behind.Delivered, behind.Created
			l.goesOn(kind, still)
		}
		if behind.Store != "" {
			if still.store != "" && still.store != behind.Store {
				still.furthest, still.stood = 0, 0
			}
			still.store = behind.Store
		}
		still.waits++
		if behind.Delivered > still.furthest {
			still.furthest, still.stood = behind.Delivered, 0
		}
		if behind.Delivered == still.furthest {
			still.stood++
		}
		if still.isTold = still.isTold || still.isStalled(); still.isTold {
			l.options.Stalled(kind, behind)
		}
		if still.waits >= standstillWaits {
			l.mayBeSetBack(kind)
		}
		return nil
	case brought.IsThrough:
		l.mayBeSetBack(kind)
		if still.isTold {
			l.options.Stalled(kind, nil)
		}
		*still = standstill{}
	case len(brought.Looks) > 0:
		l.goesOn(kind, still)
		if slices.ContainsFunc(brought.Looks, func(look markstore.Look) bool { return look.Revision > still.furthest }) {
			still.stood = 0
		}
	}
	return err
}

func (l *Loop) goesOn(kind string, still *standstill) {
	if still.waits = 0; kind == native.MarkKindMark {
		l.mu.Lock()
		defer l.mu.Unlock()
		l.advances, l.mayRestart = l.advances+1, false
	}
}

func (l *Loop) mayBeSetBack(kind string) {
	if kind == native.MarkKindMark {
		l.mu.Lock()
		defer l.mu.Unlock()
		l.mayRestart = true
	}
}

func (l *Loop) hears(ctx context.Context, kind string, still *standstill) error {
	at := l.begins()
	brought, err := l.keys.Changes(ctx, kind, l.options.PassEvery/6)
	err = l.follows(kind, still, brought, err)
	newest := map[string]seen{}
	for _, look := range brought.Looks {
		if look.Key.Kind != kind {
			continue
		}
		l.sees(look)
		newest[look.Key.Session] = seen{look, at.began, at.order}
	}
	_, failed := sideBySide(ctx, slices.Collect(maps.Values(newest)), never, func(look seen) error {
		err := l.inTurn(ctx, look.Key.Session, func() error { return l.judges(ctx, look, nil) })
		if err != nil {
			l.isUnheard(look)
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
			err := l.inTurn(ctx, key.Session, func() error { return l.looksAtMark(ctx, key.Session) })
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
		if err = l.inTurn(ctx, session, func() error { return l.judges(ctx, look, before) }); err != nil {
			l.isUnheard(look)
		}
		err = unlessFirst(err)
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
	if err := l.savesEnds(ctx, look.Key.Session, &look); err != nil {
		return err
	}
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
	case marks.ActHear:
		if err := row.Save(ctx, agent.Hears(), ""); err != nil || agent.State != marks.AgentRunning {
			return err
		}
		return l.looksAtOnce(ctx, look.Key.Session)
	case marks.ActClear:
		return l.looksAtOnce(ctx, look.Key.Session)
	default:
		return nil
	}
}

const bothAnswers = "both answers"

func (l *Loop) findsLeft(ctx context.Context, agent marks.Agent, at seen) (left marks.Left, before *marks.Left, isHeard bool, err error) {
	session, began := at.Key.Session, time.Now()
	mail, noMail := l.finds(ctx, native.MarkKindMail, session)
	roles, noRoles := l.finds(ctx, native.MarkKindRoles, session)
	left = marks.Left{Mail: mail.Found, Roles: roles.Found}
	if !left.IsNone() {
		if isHeard, err = l.admits(ctx, mail, roles); err != nil || isHeard {
			return left, nil, isHeard, errors.Join(noMail, noRoles, err)
		}
	}
	if err := errors.Join(noMail, noRoles); err != nil {
		return left, nil, false, err
	}
	mark, _ := native.DecodeMark(at.Data)
	isCurrent := l.isCurrent(at, left, true)
	l.mu.Lock()
	defer l.mu.Unlock()
	key := native.MarkKeyName{Kind: bothAnswers, Session: session}
	first, isNoted := l.first[key]
	isSame := isNoted && first.markID == mark.ID && first.restID == agent.RestID && first.left.Equal(left)
	switch {
	case !isCurrent:
		delete(l.first, key)
	case isSame && l.isOld(first, began):
		return left, first.left, false, nil
	case !isSame && agent.IsAtRest() && left.IsNone():
		delete(l.first, key)
	case !isSame:
		l.first[key] = note{left: &left, at: time.Now(), markID: mark.ID, restID: agent.RestID}
	}
	return left, nil, false, nil
}

func (l *Loop) admits(ctx context.Context, looks ...seen) (isHeard bool, err error) {
	for range 3 {
		var row Row
		var agent marks.Agent
		if row, agent, err = l.loads(ctx, looks[0].Key.Session); err != nil {
			break
		}
		if !slices.ContainsFunc(looks, func(look seen) bool { return agent.JudgeAnswer(look.Key.Kind, look.Found, nil) == marks.ActHear }) {
			return false, nil
		}
		if err = row.Save(ctx, agent.Hears(), ""); !errors.Is(err, ErrChanged) {
			break
		}
	}
	if err != nil {
		for _, look := range looks {
			l.isUnheard(look)
		}
	}
	return err == nil, err
}

func (l *Loop) sees(look markstore.Look) {
	if look.Revision == 0 || look.Key.Kind == native.MarkKindComplete {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	key := native.MarkKeyName{Kind: look.Key.Kind, Session: look.Key.Session}
	l.order++
	if look.Revision >= l.sighted[key].revision {
		l.sighted[key] = sighting{look.Revision, time.Now()}
	}
	if _, isAnswer := marks.AnsweredMark(key.Kind, look.Data); isAnswer && key.Kind != native.MarkKindMark {
		l.lastAnswer[key] = seen{look, time.Now(), l.order}
	}
	l.keepsEnd(look)
}

func (l *Loop) isCurrent(look seen, left marks.Left, isWhole bool) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	is := func(kind string, found marks.Found, mayMiss bool) bool {
		key := native.MarkKeyName{Kind: kind, Session: look.Key.Session}
		if last := l.lastAnswer[key]; last.order > look.order && !(last.Revision == found.Revision && bytes.Equal(last.Data, found.Data)) {
			return false
		}
		return found.Revision == 0 && mayMiss || found.Revision >= l.sighted[key].revision
	}
	return is(native.MarkKindMark, look.Found, true) && is(native.MarkKindMail, left.Mail, !isWhole) && is(native.MarkKindRoles, left.Roles, !isWhole)
}

func (l *Loop) clears(ctx context.Context, row Row, agent marks.Agent, look seen) error {
	left, before, isHeard, unread := l.findsLeft(ctx, agent, look)
	if isHeard {
		return errors.Join(unread, l.judgesMark(ctx, look, nil))
	}
	ended, _ := native.DecodeMark(look.Data)
	next, isChanged := agent.Clears(look.Found, left, before, unread == nil, goesSoon(ended))
	if !isChanged || !l.isCurrent(look, left, unread == nil) {
		return unread
	}
	if err := row.Save(ctx, next, ""); err != nil || next.IsAtRest() || next.IsOver() && next.RestID == "" {
		return errors.Join(unread, err)
	}
	return errors.Join(unread, l.judgesMark(ctx, look, nil))
}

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
		return row, marks.Agent{IsDeleted: true}, nil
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
	if _, isNew := agent.Notes(look.Found, ""); !isNew {
		l.hasEnd(look.Look)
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
	case marks.ActEnded, marks.ActAnswer:
		if err := l.notes(ctx, row, agent, look); err != nil {
			return err
		}
		return l.judgesMark(ctx, look, nil)
	case marks.ActClear:
		return l.clears(ctx, row, agent, look)
	default:
		return nil
	}
}

func (l *Loop) sets(ctx context.Context, row Row, agent marks.Agent, look seen, store string) error {
	if store == "" {
		return nil
	}
	session := look.Key.Session
	var none *marks.Left
	if agent.State == marks.AgentSuspending && agent.EndID() == "" {
		left, before, isHeard, err := l.findsLeft(ctx, agent, look)
		if isHeard && err == nil {
			return l.judgesMark(ctx, look, nil)
		}
		if err != nil || !l.isCurrent(look, left, true) {
			return err
		}
		switch drain := left.Judge(before, ""); {
		case drain == marks.DrainLeft:
			ended, _ := native.DecodeMark(look.Data)
			next, _ := agent.Start().Hears().Clears(look.Found, left, before, true, goesSoon(ended))
			return row.Save(ctx, next, "an answer to an earlier mark is left")
		case agent.MayHaveAnswers && agent.RestID == "" && left.IsNone():
			if err := row.Save(ctx, agent.AsksRest(), ""); err != nil {
				return err
			}
			return l.judgesMark(ctx, look, nil)
		case drain == marks.DrainAgain:
			return nil
		}
		none = &left
	}
	if err := l.isStillIn(ctx, store); err != nil {
		return err
	}
	if none != nil && !l.isCurrent(look, *none, true) {
		return nil
	}
	if !agent.HasOpenMark(store) {
		agent = agent.Opens(marks.NewID(rand.Reader), store, time.Now())
		if err := row.Save(ctx, agent, ""); err != nil {
			return err
		}
	}
	if len(l.unsavedEnds(session, &look)) > 0 {
		return nil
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
	at := l.begins()
	at.Look = written
	return l.judgesMark(ctx, at, nil)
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
	adopted := agent.Adopts(look.Found)
	if err := row.Save(ctx, adopted, "mark: stands, and the record does not name it"); err != nil || adopted.ReportID != "" {
		return err
	}
	return l.judgesMark(ctx, look, nil)
}

func (l *Loop) ends(ctx context.Context, row Row, agent marks.Agent, look seen, store string) error {
	session := look.Key.Session
	ending := agent.OwnEnd(look.Found, nil, nil)
	if ending.Step == marks.EndNeedsAnswers {
		left, before, isHeard, err := l.findsLeft(ctx, agent, look)
		if isHeard && err == nil {
			return l.judgesMark(ctx, look, nil)
		}
		if err != nil {
			return err
		}
		if ending = agent.OwnEnd(look.Found, &left, before); !l.isCurrent(look, left, true) {
			return nil
		}
	}
	if ended, _ := native.DecodeMark(look.Data); ending.Step == marks.EndStays && goesSoon(ended) {
		ending.Step = marks.EndOwes
	}
	switch ending.Step {
	case marks.EndGoes:
	case marks.EndOwes:
		if err := row.Save(ctx, agent.Owes(ending.ID, true), ""); err != nil {
			return err
		}
		return l.judgesMark(ctx, look, nil)
	default:
		return nil
	}
	id := cmp.Or(ending.ID, marks.NewID(rand.Reader))
	host, title := row.Label()
	revision, err := l.keys.Set(ctx, store, look.Look, native.Mark{State: native.MarkStateEnded, ID: id, At: time.Now(), Reason: ending.Reason,
		Host: shown(host, native.MarkHostMaxBytes), Title: shown(title, native.MarkTitleMaxBytes)})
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
	return row.Save(ctx, agent.Over(id, ending.Reason), "")
}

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
		if next.MarkEndedAs == was.MarkEndedAs && next.OperatorEndedAt.Equal(was.OperatorEndedAt) && next.UnmarkedIn == was.UnmarkedIn && next.MarkID == was.MarkID && next.MarkStore == was.MarkStore && next.OpenID == was.OpenID {
			return nil
		}
	}
	if err := row.Save(ctx, next, why); err != nil || next.State != marks.AgentRunning || next.IsAtRest() {
		return err
	}
	return l.looksAtOnce(ctx, look.Key.Session)
}

func (l *Loop) looksAtOnce(ctx context.Context, session string) error {
	soon, cancel := context.WithTimeout(ctx, endAtOnceWithin)
	defer cancel()
	return l.looksAtMark(soon, session)
}

func (l *Loop) looksAtMark(ctx context.Context, session string) error {
	mark, err := l.finds(ctx, native.MarkKindMark, session)
	if err != nil {
		return err
	}
	return l.judges(ctx, mark, nil)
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
