package markowner

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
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
	// Stalled is told of the owner's reader of the keys of kind that stands still: at two waits in a row that brought
	// nothing it had values to bring after one and the same number. It is told again after each such wait, and once with
	// nil when the reader has nothing left to bring. A program raises an alarm on one that lasts.
	Stalled func(kind string, at *markstore.Behind)
	// Unreadable is told of a mark that nobody can read. For a value that cannot be decoded that is at each look. A key
	// that no server reads looks like a missing one, so there it is once the store has refused the write a second time, of
	// a mark or of the end of one, or, for an agent that is suspending, once a second look has found nothing again. A mark
	// that was lost in between can look the same.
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
}

type seen struct {
	markstore.Look
	began time.Time
}

type note struct {
	found  marks.Found
	at     time.Time
	markID string
	store  string
}

func (n *note) about(markID, store string) *marks.Found {
	if n == nil || n.markID != markID || n.store != store {
		return nil
	}
	return &n.found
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
	return &Loop{keys: keys, records: bounded{records}, options: options, next: map[string]string{}, turns: map[string]chan struct{}{},
		first: map[native.MarkKeyName]note{}, refused: map[string]note{}, written: map[string]write{}}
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

func unlessFirst(err error) error {
	if errors.Is(err, ErrChanged) || errors.Is(err, markstore.ErrChanged) {
		return nil
	}
	return err
}

func (l *Loop) pass(ctx context.Context) error {
	store, err := l.keys.Store(ctx)
	l.mu.Lock()
	l.store = store
	maps.DeleteFunc(l.written, func(_ string, last write) bool { return time.Since(last.at) >= l.options.SecondLookAfter })
	l.mu.Unlock()
	failures := []error{err}
	sessions, err := l.records.Sessions(ctx)
	if err == nil {
		sessions = slices.Sorted(slices.Values(sessions))
		err = l.looksAtMarks(ctx, store, sessions)
	}
	failures = append(failures, err)
	for _, kind := range []string{native.MarkKindMail, native.MarkKindRoles} {
		failures = append(failures, l.looksAtEach(ctx, kind, sessions, func(session string, unanswered *silence) error {
			return l.looks(ctx, kind, session, nil, unanswered)
		}))
	}
	return errors.Join(append(failures, l.keys.Restart(ctx))...)
}

func (l *Loop) looksAtMarks(ctx context.Context, store string, sessions []string) error {
	looks := func(session string, unanswered *silence) error {
		return l.looks(ctx, native.MarkKindMark, session, nil, unanswered)
	}
	if store == "" {
		return l.looksAtEach(ctx, native.MarkKindMark, sessions, looks)
	}
	complete, err := l.keys.Look(ctx, native.MarkKindComplete, "")
	if err != nil || marks.IsCompleteIn(store, complete.Data) {
		return errors.Join(err, l.looksAtEach(ctx, native.MarkKindMark, sessions, looks))
	}
	err = l.looksAtEach(ctx, native.MarkKindMark, sessions, func(session string, unanswered *silence) error {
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
	if err := l.isStillIn(ctx, store); err != nil {
		return err
	}
	_, err = l.keys.SetComplete(ctx, store, complete)
	return unlessFirst(err)
}

func (l *Loop) isStillIn(ctx context.Context, store string) error {
	now, err := l.keys.Store(ctx)
	if err != nil || now == store {
		return errors.Join(err, ctx.Err())
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.store = now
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

type standstill struct {
	at     *markstore.Behind
	isTold bool
}

func (l *Loop) follows(kind string, still *standstill, looks []markstore.Look, err error) error {
	var behind *markstore.Behind
	switch {
	case errors.As(err, &behind):
		if still.at != nil && still.at.Delivered == behind.Delivered {
			still.isTold = true
			l.options.Stalled(kind, behind)
		}
		still.at = behind
		return nil
	case err == nil && len(looks) == 0:
		if still.isTold {
			l.options.Stalled(kind, nil)
		}
		*still = standstill{}
	}
	return err
}

func (l *Loop) hears(ctx context.Context, kind string, still *standstill) error {
	began := time.Now()
	looks, err := l.keys.Changes(ctx, kind, l.options.PassEvery/6)
	err = l.follows(kind, still, looks, err)
	newest := map[string]seen{}
	for _, look := range looks {
		if look.Key.Kind == kind {
			newest[look.Key.Session] = seen{look, began}
		}
	}
	_, failed := sideBySide(ctx, slices.Collect(maps.Values(newest)), never, func(look seen) error {
		return unlessFirst(l.inTurn(ctx, look.Key.Session, func() error { return l.judges(ctx, look, nil) }))
	})
	return errors.Join(err, failed)
}

func (l *Loop) looksAgain(ctx context.Context, kind string) error {
	var due []native.MarkKeyName
	l.mu.Lock()
	for key, first := range l.first {
		if key.Kind == kind && l.isOld(first, time.Now()) {
			due = append(due, key)
		}
	}
	l.mu.Unlock()
	var unanswered silence
	_, err := sideBySide(ctx, due, unanswered.isNoted, func(key native.MarkKeyName) error {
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
	act := agent.JudgeAnswer(look.Key.Kind, look.Found, before.about(agent.MarkID, l.storeNow()))
	l.remembers(look, agent, act)
	switch act {
	case marks.ActKeep:
		return row.Save(ctx, agent.Keep(look.Key.Kind, look.Found), "")
	case marks.ActStart:
		return l.starts(ctx, row, agent, look, wordsOfAnswer(look.Look))
	case marks.ActLookAtMark:
		return l.looksAtMark(ctx, look.Key.Session)
	default:
		return nil
	}
}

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
		return nil, marks.Agent{}, nil
	}
	return row, row.Agent(), nil
}

func (l *Loop) remembers(look seen, agent marks.Agent, act marks.Act) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if act != marks.ActLookAgain {
		delete(l.first, look.Key)
	} else if _, isNoted := l.first[look.Key]; !isNoted {
		l.first[look.Key] = note{found: look.Found, at: time.Now(), markID: agent.MarkID, store: l.store}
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
	if agent.State != marks.AgentRunning {
		before = l.refusal(session, look.began)
	}
	store := l.storeNow()
	act := agent.JudgeMark(store, look.Found, before.about(agent.MarkID, store))
	l.remembers(look, agent, act)
	switch act {
	case marks.ActMark, marks.ActStart:
		if agent.State == marks.AgentSuspending && l.isBehind(look, store) {
			return nil
		}
	case marks.ActLookAgain, marks.ActOver:
	default:
		l.forgetsRefusal(session)
	}
	if _, err := native.DecodeMark(look.Data); err != nil && look.Data != nil {
		l.options.Unreadable(session)
	}
	switch act {
	case marks.ActMark:
		return l.sets(ctx, row, agent, look, store)
	case marks.ActEnd:
		return l.ends(ctx, row, agent, look, store)
	case marks.ActStart:
		if agent.State != marks.AgentSuspending {
			if err := l.sets(ctx, row, agent, look, store); !isStoreRefusal(err) {
				return err
			}
		}
		l.options.Unreadable(session)
		agent.MarkStore = store
		return l.starts(ctx, row, agent, look, "mark: missing, and the store refuses it")
	case marks.ActEnded:
		mark, err := native.DecodeMark(look.Data)
		if err != nil {
			return err
		}
		agent.MarkEndedAs = mark.Reason
		return l.starts(ctx, row, agent, look, wordsOfMark(look.Look))
	case marks.ActOver:
		return l.closes(ctx, row, agent, look, store)
	default:
		return nil
	}
}

func (l *Loop) sets(ctx context.Context, row Row, agent marks.Agent, look seen, store string) error {
	if store == "" {
		return nil
	}
	if err := l.isStillIn(ctx, store); err != nil {
		return err
	}
	session, recorded := look.Key.Session, agent.MarkID
	isSuspending := agent.State == marks.AgentSuspending
	agent.MarkID, agent.MarkStore = newID(), store
	if isSuspending {
		agent.Mail, agent.Roles = marks.Found{}, marks.Found{}
		if agent.SuspendedAt.IsZero() {
			agent.SuspendedAt = time.Now().UTC().Truncate(time.Millisecond)
		}
		if err := row.Save(ctx, agent, ""); err != nil {
			return err
		}
		recorded = agent.MarkID
	}
	host, title := row.Label()
	revision, err := l.keys.Set(ctx, store, look.Look, native.Mark{State: native.MarkStateStands, ID: agent.MarkID, At: agent.SuspendedAt,
		Host: shown(host, native.MarkHostMaxBytes), Title: shown(title, native.MarkTitleMaxBytes)})
	switch {
	case isStoreRefusal(err) && look.Data == nil:
		l.notesRefusal(session, recorded, store)
	case err == nil || isStoreRefusal(err):
		l.forgetsRefusal(session)
	}
	if err != nil {
		return err
	}
	l.wrote(session, store, revision)
	if isSuspending {
		return nil
	}
	why := ""
	if agent.State == marks.AgentSuspended {
		why = "mark: lost, and written again"
	}
	return row.Save(ctx, agent.Start(), why)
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

func reasonOf(row Row, agent marks.Agent) string {
	switch {
	case row == nil || agent.IsDeleted:
		return native.MarkEndDeleted
	case agent.MarkEndedAs != "":
		return agent.MarkEndedAs
	case agent.MarkID != "" && (agent.Mail.Data == nil || agent.Roles.Data == nil):
		return native.MarkEndGaveUp
	default:
		return native.MarkEndResumed
	}
}

func (l *Loop) ends(ctx context.Context, row Row, agent marks.Agent, look seen, store string) error {
	revision, err := l.keys.End(ctx, look.Look, reasonOf(row, agent), time.Now())
	if err != nil {
		return err
	}
	return l.isOver(ctx, row, agent, look.Key.Session, store, revision)
}

func (l *Loop) closes(ctx context.Context, row Row, agent marks.Agent, look seen, store string) error {
	session := look.Key.Session
	revision, err := l.keys.Set(ctx, store, look.Look, endOf(row, agent, look.Look))
	if err == nil {
		l.forgetsRefusal(session)
		return l.isOver(ctx, row, agent, session, store, revision)
	}
	if isStoreRefusal(err) && look.Data == nil {
		if l.refusal(session, look.began) != nil {
			l.options.Unreadable(session)
		}
		l.notesRefusal(session, agent.MarkID, store)
	}
	return err
}

func (l *Loop) isOver(ctx context.Context, row Row, agent marks.Agent, session, store string, revision uint64) error {
	l.wrote(session, store, revision)
	if agent.IsAtRest() {
		return nil
	}
	agent.IsMarkOver = true
	return row.Save(ctx, agent, "")
}

func endOf(row Row, agent marks.Agent, look markstore.Look) native.Mark {
	if found, err := native.DecodeMark(look.Data); err == nil && found.State == native.MarkStateEnded && found.ID == agent.MarkID {
		return found
	}
	host, title := row.Label()
	return native.Mark{State: native.MarkStateEnded, ID: agent.MarkID, At: time.Now(), Reason: reasonOf(row, agent),
		Host: shown(host, native.MarkHostMaxBytes), Title: shown(title, native.MarkTitleMaxBytes)}
}

func (l *Loop) starts(ctx context.Context, row Row, agent marks.Agent, look seen, why string) error {
	next, was := agent.Start(), row.Agent()
	if next.State == was.State {
		why = ""
		if next.MarkEndedAs == was.MarkEndedAs && next.MarkStore == was.MarkStore {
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
	answer, err := native.DecodeAnswer(look.Data)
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

func newID() string {
	id := make([]byte, 16)
	_, _ = rand.Read(id)
	return hex.EncodeToString(id)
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
