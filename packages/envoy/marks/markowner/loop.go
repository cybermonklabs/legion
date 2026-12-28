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

// workers is how many sessions one part of the loop works on side by side. With 21,700 agents asleep and 10 ms for a
// look and a read of the record, a pass takes 20 of its 30 seconds.
const workers = 32

// endAtOnceWithin bounds the look for the end of a suspend that was given up, since the reader's next values wait for
// it, a wake of another session among them. The record owes the end, so the next pass makes it otherwise.
const endAtOnceWithin = time.Second

const failuresNamed = 10

var agentKinds = []string{native.MarkKindMark, native.MarkKindMail, native.MarkKindRoles}

var errRepaired = errors.New("another process has put the marks right")

// Options are what a program can set of a Loop. Each field may be left out.
type Options struct {
	// PassEvery and SecondLookAfter replace PassEvery and marks.SecondLookAfter, for a test.
	PassEvery, SecondLookAfter time.Duration
	// Passed is told of each pass, with what failed in it or nil, and Failed of each failure between two passes.
	// What another process of the owner did first is no failure. A pass that could not put every mark right after a
	// loss of the store names the sessions, for complete stays unwritten until it can.
	Passed, Failed func(error)
	// Unreadable is told of each look at a mark that nobody can read or decode.
	Unreadable func(session string)
}

// Loop is the loop of one process of an owner.
type Loop struct {
	keys    Keys
	records Records
	options Options

	// next is, for each kind of key, the session whose look the last pass left out first.
	next map[string]string

	mu    sync.Mutex
	store string
	// turns holds a channel for each session on which a part of the process acts, closed at the end of the act.
	turns   map[string]chan struct{}
	first   map[native.MarkKeyName]note
	refused map[string]note
	written map[string]write
}

// note is what an earlier look found under a key, and the mark and the store that the agent's record was about then.
type note struct {
	found  marks.Found
	at     time.Time
	markID string
	store  string
}

// about returns what n found, or nil where it is not about this mark in this store.
func (n *note) about(markID, store string) *marks.Found {
	if n == nil || n.markID != markID || n.store != store {
		return nil
	}
	return &n.found
}

// write is this process's last write of a mark's key.
type write struct {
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
	return &Loop{keys: keys, records: records, options: options, next: map[string]string{}, turns: map[string]chan struct{}{},
		first: map[native.MarkKeyName]note{}, refused: map[string]note{}, written: map[string]write{}}
}

// Run makes the passes, follows the owner's readers and takes each second look, until ctx ends.
func (l *Loop) Run(ctx context.Context) {
	var parts sync.WaitGroup
	defer parts.Wait()
	for _, kind := range agentKinds {
		parts.Go(func() {
			for ctx.Err() == nil {
				if err := l.hears(ctx, kind); err != nil {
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

// silence counts the acts of several workers that ended one after the other without an answer. Each took until its
// deadline, so after two in a row the rest is left to the next pass.
type silence struct{ inARow atomic.Int64 }

const silentAt = 2

func (s *silence) hears(err error) {
	if outage := (*markstore.Outage)(nil); errors.As(err, &outage) {
		s.inARow.Add(1)
	} else if !s.isNoted() {
		s.inARow.Store(0)
	}
}

func (s *silence) isNoted() bool { return s.inARow.Load() >= silentAt }

func never() bool { return false }

// sideBySide does act for each of items in their order, on up to workers of them at once, and begins no more once
// isOver. It returns how many it began, and what failed.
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

// inTurn does one act on session while no other part of the process does. The look that the act judges comes before
// the turn, so that a store that gives no answer holds no wake of the session back.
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

// unlessFirst is err, or nil where another process of the owner, or the program, did something first.
func unlessFirst(err error) error {
	if errors.Is(err, ErrChanged) || errors.Is(err, markstore.ErrChanged) {
		return nil
	}
	return err
}

// pass makes the four steps of a pass: which store of marks there is, the marks and complete right in this store,
// a look at each key of each agent that is not at rest, and the reader from its first number again. The sessions are
// listed again after the marks are right, since a suspend that the program asked for meanwhile got no mark. The
// reader comes last, because right after a loss of the store its restart can take long to answer.
func (l *Loop) pass(ctx context.Context) error {
	store, err := l.keys.Store(ctx)
	l.mu.Lock()
	l.store = store
	maps.DeleteFunc(l.written, func(_ string, last write) bool { return time.Since(last.at) >= l.options.SecondLookAfter })
	l.mu.Unlock()
	failures := []error{err}
	if store != "" {
		failures = append(failures, l.putsRight(ctx, store))
	}
	sessions, err := l.records.Sessions(ctx)
	failures = append(failures, err)
	sessions = slices.Sorted(slices.Values(sessions))
	for _, kind := range agentKinds {
		failures = append(failures, l.looksAtEach(ctx, kind, sessions))
	}
	return errors.Join(append(failures, l.keys.Restart(ctx))...)
}

// looksAtEach looks at one key of each session. It begins where the last pass stopped: keys that nobody answers would
// otherwise hide those behind them in every pass.
func (l *Loop) looksAtEach(ctx context.Context, kind string, sessions []string) error {
	at, _ := slices.BinarySearch(sessions, l.next[kind])
	sessions = slices.Concat(sessions[at:], sessions[:at])
	var unanswered silence
	begun, err := sideBySide(ctx, sessions, unanswered.isNoted, func(session string) error {
		return l.looks(ctx, kind, session, nil, &unanswered)
	})
	l.next[kind] = ""
	if begun < len(sessions) {
		l.next[kind] = sessions[begun]
	}
	return err
}

// putsRight puts every mark of the record right in store, where the record names another one, then complete, and
// the record last. One mark that is not right leaves complete and the record as they are, since nobody knows then
// whether an agent sleeps without a mark, and the next pass begins again.
func (l *Loop) putsRight(ctx context.Context, store string) error {
	before, err := l.records.RightIn(ctx)
	if err != nil {
		return err
	}
	if before != store {
		sessions, err := l.records.Sessions(ctx)
		if err != nil {
			return err
		}
		var unanswered silence
		var isRepaired atomic.Bool
		_, err = sideBySide(ctx, sessions, func() bool { return unanswered.isNoted() || isRepaired.Load() }, func(session string) error {
			err := l.marksAnew(ctx, session, before, store)
			unanswered.hears(err)
			if errors.Is(err, errRepaired) {
				isRepaired.Store(true)
				return nil
			}
			return err
		})
		if err != nil {
			return fmt.Errorf("markowner: not every mark is right in the store %s: %w", store, err)
		}
		if isRepaired.Load() || ctx.Err() != nil {
			return ctx.Err()
		}
	}
	complete, err := l.keys.Look(ctx, native.MarkKindComplete, "")
	if err != nil {
		return err
	}
	if !marks.IsCompleteIn(store, complete.Data) {
		if err := l.isStillToRepair(ctx, before, store); err != nil {
			if errors.Is(err, errRepaired) {
				return nil
			}
			return err
		}
		if _, err := l.keys.SetComplete(ctx, store, complete); err != nil {
			return unlessFirst(err)
		}
	}
	if before == store {
		return nil
	}
	return unlessFirst(l.records.SetRightIn(ctx, before, store))
}

// isStillToRepair says whether the record still names before, and the store of marks is still store. A process that
// stood still would otherwise undo what another one has put right since.
func (l *Loop) isStillToRepair(ctx context.Context, before, store string) error {
	right, err := l.records.RightIn(ctx)
	if err != nil {
		return err
	}
	if right != before {
		return errRepaired
	}
	now, err := l.keys.Store(ctx)
	if err != nil {
		return err
	}
	if now != store {
		return fmt.Errorf("the store of marks is %s by now", now)
	}
	return nil
}

// marksAnew writes the mark of session under a new id. The second try after a refusal starts an agent whose mark
// nobody can read, so that one such mark does not keep complete from the owner's other agents.
func (l *Loop) marksAnew(ctx context.Context, session, before, store string) error {
	var err error
	for range 3 {
		if err = l.isStillToRepair(ctx, before, store); err != nil {
			return err
		}
		var look markstore.Look
		if look, err = l.keys.Look(ctx, native.MarkKindMark, session); err != nil {
			return err
		}
		err = l.inTurn(ctx, session, func() error { return l.judgesMark(ctx, look, nil, true) })
		if !isStoreRefusal(err) && !errors.Is(err, ErrChanged) {
			return err
		}
	}
	return fmt.Errorf("the mark of %s: %w", session, err)
}

// hears waits for what the owner's reader brings, and judges the newest value of each key, which comes last.
func (l *Loop) hears(ctx context.Context, kind string) error {
	looks, err := l.keys.Changes(ctx, kind, l.options.PassEvery/6)
	newest := map[string]markstore.Look{}
	for _, look := range looks {
		if look.Key.Kind == kind {
			newest[look.Key.Session] = look
		}
	}
	_, failed := sideBySide(ctx, slices.Collect(maps.Values(newest)), never, func(look markstore.Look) error {
		return unlessFirst(l.inTurn(ctx, look.Key.Session, func() error { return l.judges(ctx, look, nil) }))
	})
	return errors.Join(err, failed)
}

func (l *Loop) looksAgain(ctx context.Context, kind string) error {
	var due []native.MarkKeyName
	l.mu.Lock()
	for key, first := range l.first {
		if key.Kind == kind && time.Since(first.at) >= l.options.SecondLookAfter {
			due = append(due, key)
		}
	}
	l.mu.Unlock()
	var unanswered silence
	_, err := sideBySide(ctx, due, unanswered.isNoted, func(key native.MarkKeyName) error {
		l.mu.Lock()
		first := l.first[key]
		delete(l.first, key)
		l.mu.Unlock()
		return l.looks(ctx, kind, key.Session, &first, &unanswered)
	})
	return err
}

// looks looks at one key, and then takes the session's turn to do what is due.
func (l *Loop) looks(ctx context.Context, kind, session string, before *note, unanswered *silence) error {
	look, err := l.keys.Look(ctx, kind, session)
	if unanswered != nil {
		unanswered.hears(err)
	}
	if err != nil {
		return err
	}
	return unlessFirst(l.inTurn(ctx, session, func() error { return l.judges(ctx, look, before) }))
}

// judges does what is due after look. Where the record has changed under it, it judges the same value by the new
// record: another look could find an older one, and a wake would be lost.
func (l *Loop) judges(ctx context.Context, look markstore.Look, before *note) error {
	err := l.judgesOnce(ctx, look, before)
	for again := 0; again < 2 && errors.Is(err, ErrChanged); again++ {
		err = l.judgesOnce(ctx, look, before)
	}
	return err
}

func (l *Loop) judgesOnce(ctx context.Context, look markstore.Look, before *note) error {
	if look.Key.Kind == native.MarkKindMark {
		return l.judgesMark(ctx, look, before, false)
	}
	row, agent, err := l.loads(ctx, look.Key.Session)
	if err != nil {
		return err
	}
	earlier := before.about(agent.MarkID, l.storeNow())
	kept, act := &agent.Mail, marks.ActNone
	if look.Key.Kind == native.MarkKindRoles {
		kept, act = &agent.Roles, agent.JudgeRoles(look.Found, earlier)
	} else {
		act = agent.JudgeMail(look.Found, earlier)
	}
	l.remembers(look, agent, act)
	switch act {
	case marks.ActKeep:
		*kept = look.Found
		if agent.Mail.Data != nil && agent.Roles.Data != nil {
			agent.State = marks.AgentSuspended
		}
		return row.Save(ctx, agent, "")
	case marks.ActStart:
		return l.starts(ctx, row, agent, look, wordsOfAnswer(look))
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

// remembers notes the first of the two looks that a missing or an older value needs, and forgets it once a look
// found another one.
func (l *Loop) remembers(look markstore.Look, agent marks.Agent, act marks.Act) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if act != marks.ActLookAgain {
		delete(l.first, look.Key)
	} else if _, isNoted := l.first[look.Key]; !isNoted {
		l.first[look.Key] = note{found: look.Found, at: time.Now(), markID: agent.MarkID, store: l.store}
	}
}

// isBehind reports whether look found an older value than one that this process wrote since the last pass, as from a
// server that is a moment behind. No mark is written on such a value: the next pass looks again.
func (l *Loop) isBehind(look markstore.Look) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return look.Revision < l.written[look.Key.Session].revision
}

func (l *Loop) wrote(session string, revision uint64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.written[session] = write{revision: revision, at: time.Now()}
}

// judgesMark does what is due after a look at a mark. isAnew says that each mark of the record has to be written
// under a new id, also one that is there: the store is another one than that of the record.
func (l *Loop) judgesMark(ctx context.Context, look markstore.Look, before *note, isAnew bool) error {
	session := look.Key.Session
	row, agent, err := l.loads(ctx, session)
	if err != nil {
		return err
	}
	l.mu.Lock()
	if agent.State != marks.AgentRunning {
		before = nil
		if refused, isRefused := l.refused[session]; isRefused {
			before = &refused
		}
	}
	delete(l.refused, session)
	store := l.store
	l.mu.Unlock()
	act := agent.JudgeMark(look.Found, before.about(agent.MarkID, store))
	if isAnew && act == marks.ActNone && agent.State != marks.AgentRunning && !agent.IsMarkOver {
		act = marks.ActMark
	}
	l.remembers(look, agent, act)
	if (act == marks.ActMark || act == marks.ActStart) && !isAnew && l.isBehind(look) {
		return nil
	}
	if _, err := native.DecodeMark(look.Data); err != nil && (look.Data != nil || act == marks.ActStart) {
		l.options.Unreadable(session)
	}
	switch act {
	case marks.ActMark:
		return l.sets(ctx, row, agent, look, store, isAnew)
	case marks.ActEnd:
		return l.ends(ctx, row, agent, look)
	case marks.ActStart:
		if agent.State != marks.AgentSuspending {
			if err := l.sets(ctx, row, agent, look, store, isAnew); !isStoreRefusal(err) {
				return err
			}
		}
		return l.starts(ctx, row, agent, look, "mark: missing, and the store refuses it")
	case marks.ActOver:
		agent.IsMarkOver = true
		return l.starts(ctx, row, agent, look, wordsOfMark(look))
	default:
		return nil
	}
}

// sets writes the agent's mark over what look found. The record of an agent that is suspending takes the new id
// before the store does, so that an answer to it is never one to another mark. Each other one takes it after
// the store, so that the agent sleeps on under the old id until its mark stands again.
func (l *Loop) sets(ctx context.Context, row Row, agent marks.Agent, look markstore.Look, store string, isAnew bool) error {
	if !isAnew {
		right, err := l.records.RightIn(ctx)
		if err != nil || store == "" || right != store {
			return err
		}
	}
	session, recorded := look.Key.Session, agent.MarkID
	isSuspending := agent.State == marks.AgentSuspending
	agent.MarkID = newID()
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
	revision, err := l.keys.Set(ctx, store, look, native.Mark{State: native.MarkStateStands, ID: agent.MarkID, At: agent.SuspendedAt,
		Host: shown(host, native.MarkHostMaxBytes), Title: shown(title, native.MarkTitleMaxBytes)})
	if isStoreRefusal(err) {
		l.mu.Lock()
		l.refused[session] = note{found: look.Found, at: time.Now(), markID: recorded, store: store}
		l.mu.Unlock()
	}
	if err != nil {
		return err
	}
	l.wrote(session, revision)
	if isSuspending {
		return nil
	}
	why := ""
	if agent.State == marks.AgentSuspended {
		why = "mark: lost, and written again"
	}
	return row.Save(ctx, agent.Start(), why)
}

func isStoreRefusal(err error) bool {
	refused := (*markstore.Refused)(nil)
	return errors.As(err, &refused) && !errors.Is(err, markstore.ErrNoStore)
}

// ends ends the mark that look found over an agent that runs, or that the owner no longer has.
func (l *Loop) ends(ctx context.Context, row Row, agent marks.Agent, look markstore.Look) error {
	reason := native.MarkEndResumed
	switch {
	case row == nil:
		reason = native.MarkEndDeleted
	case agent.MarkID != "" && (agent.Mail.Data == nil || agent.Roles.Data == nil):
		reason = native.MarkEndGaveUp
	}
	revision, err := l.keys.End(ctx, look, reason, time.Now())
	if err != nil {
		return err
	}
	l.wrote(look.Key.Session, revision)
	if agent.IsAtRest() {
		return nil
	}
	agent.IsMarkOver = true
	return row.Save(ctx, agent, "")
}

// starts saves the agent that a look starts. One that was still suspending goes on working, and its mark is ended
// at once.
func (l *Loop) starts(ctx context.Context, row Row, agent marks.Agent, look markstore.Look, why string) error {
	next := agent.Start()
	if next.State == agent.State {
		why = ""
		if !agent.IsMarkOver {
			return nil
		}
	}
	if err := row.Save(ctx, next, why); err != nil || next.State != marks.AgentRunning || next.IsAtRest() {
		return err
	}
	soon, cancel := context.WithTimeout(ctx, endAtOnceWithin)
	defer cancel()
	mark, err := l.keys.Look(soon, native.MarkKindMark, look.Key.Session)
	if err != nil {
		return err
	}
	return l.judges(ctx, mark, nil)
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

// shown is text as a mark can hold it: without control characters, and cut to limit at a whole character.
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
