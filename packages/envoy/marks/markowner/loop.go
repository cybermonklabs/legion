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

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/marks"
	"github.com/cybermonklabs/legion/packages/envoy/marks/markstore"
)

// PassEvery is how often an owner looks at the keys of each agent that is not at rest.
const PassEvery = 30 * time.Second

// workers is how many sessions one part of the loop works on side by side. With 21,700 agents asleep, and 5 ms added to
// each look and to each read of the record, a pass took 25 of its 30 seconds.
const workers = 32

// endAtOnceWithin bounds the end of a suspend that was given up, since the reader's next values wait for
// it, a wake of another session among them. The record owes the end, so the next pass makes it otherwise.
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

// seen is a look, and when it began, or for a value of the reader, when the loop began to wait for it. Its act can come
// much later, since it waits for the session's turn.
type seen struct {
	markstore.Look
	began time.Time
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
	return &Loop{keys: keys, records: bounded{records}, options: options, next: map[string]string{}, turns: map[string]chan struct{}{},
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

// silence counts the acts of several workers that ended one after the other without an answer of the store or of the
// record. Each took until its deadline, so after two in a row the rest is left to the next pass.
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

// pass looks at each key of each agent that is not at rest, the marks first, and then has the reader begin at its
// first number again. The reader comes last, because right after a loss of the store its restart can take long to
// answer.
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

// looksAtMarks looks at the mark of each session. Where complete does not name store, it tries each mark until
// nothing is due there, and then writes complete.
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

// completes writes complete over what complete found, once every record allows it. The records decide and not how the
// looks ended, since a look can end well and leave a mark to another process or to the next pass. A record that does
// not allow it holds no other agent back.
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

// isStillIn returns an error where store is no longer the store of marks, as for a process that stood still. It
// wraps ErrChanged: what the process found is judged again by the store that is there.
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

// looksAtEach does look for each session. It begins where the last pass stopped: keys that nobody answers would
// otherwise hide those behind them in every pass.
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

// putsRight looks at the mark of session again where another process of the owner, or the program, was first.
// completes says whether the mark is right after that: one that nobody can read holds complete back until the next pass.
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

// hears waits for what the owner's reader brings, and judges the newest value of each key, which comes last.
func (l *Loop) hears(ctx context.Context, kind string) error {
	began := time.Now()
	looks, err := l.keys.Changes(ctx, kind, l.options.PassEvery/6)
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

// firstLook takes the first look at key that waits for a second one, or returns nil. The first look can be another one
// than when looksAgain began, and too young.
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

// isOld reports whether a look that begins at now may count as the second after first: a server that was behind has
// caught up by then.
func (l *Loop) isOld(first note, now time.Time) bool {
	return now.Sub(first.at) >= l.options.SecondLookAfter
}

// looks looks at one key, and then takes the session's turn to do what is due.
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

// judges does what is due after look. Where the record has changed under it, it judges the same value by the new
// record: another look could find an older one, and a wake would be lost.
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
	judge := agent.JudgeMail
	if look.Key.Kind == native.MarkKindRoles {
		judge = agent.JudgeRoles
	}
	act := judge(look.Found, before.about(agent.MarkID, l.storeNow()))
	l.remembers(look, agent, act)
	switch act {
	case marks.ActKeep:
		return row.Save(ctx, agent.Keep(look.Key.Kind, look.Found), "")
	case marks.ActStart:
		return l.starts(ctx, row, agent, look, wordsOfAnswer(look.Look))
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
func (l *Loop) remembers(look seen, agent marks.Agent, act marks.Act) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if act != marks.ActLookAgain {
		delete(l.first, look.Key)
	} else if _, isNoted := l.first[look.Key]; !isNoted {
		l.first[look.Key] = note{found: look.Found, at: time.Now(), markID: agent.MarkID, store: l.store}
	}
}

// isBehind reports whether look found an older value than one that this process wrote since the last pass, as from a
// server that is a moment behind. The mark of an agent that is suspending is not written on such a value: its record
// would take the new id, and then the store would refuse the mark. The next pass looks again. For each other agent the
// store decides, since a mark can be lost right after it was written.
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
	if act != marks.ActMark && act != marks.ActStart {
		l.forgetsRefusal(session)
	} else if agent.State == marks.AgentSuspending && l.isBehind(look, store) {
		return nil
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
	case marks.ActOver:
		agent.IsMarkOver = true
		return l.starts(ctx, row, agent, look, wordsOfMark(look.Look))
	default:
		return nil
	}
}

// sets writes the agent's mark over what look found. The record of an agent that is suspending takes the new id
// before the store does, so that an answer to it is never one to another mark. Each other one takes it after
// the store, so that the agent sleeps on under the old id until its mark stands again.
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
	if isStoreRefusal(err) {
		l.notesRefusal(session, note{found: look.Found, at: time.Now(), markID: recorded, store: store})
	}
	if err != nil {
		return err
	}
	l.forgetsRefusal(session)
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

// isStoreRefusal reports whether the store refused a write because the key is not as the look found it. No other refusal
// says anything about the key, as one for a missing right.
func isStoreRefusal(err error) bool { return errors.Is(err, markstore.ErrChanged) }

// refusal returns the look at the mark of session whose write the store refused, where one that began at now may count
// as the second.
func (l *Loop) refusal(session string, now time.Time) *note {
	l.mu.Lock()
	defer l.mu.Unlock()
	refused, isRefused := l.refused[session]
	if !isRefused || !l.isOld(refused, now) {
		return nil
	}
	return &refused
}

// notesRefusal keeps the time of the first of several refusals of the same mark after looks that found nothing.
func (l *Loop) notesRefusal(session string, refused note) {
	l.mu.Lock()
	defer l.mu.Unlock()
	last := l.refused[session]
	if earlier := last.about(refused.markID, refused.store); earlier != nil && earlier.Data == nil && refused.found.Data == nil {
		refused.at = last.at
	}
	l.refused[session] = refused
}

func (l *Loop) forgetsRefusal(session string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.refused, session)
}

// ends ends the mark that look found over an agent that runs, or that the owner no longer has.
func (l *Loop) ends(ctx context.Context, row Row, agent marks.Agent, look seen, store string) error {
	reason := native.MarkEndResumed
	switch {
	case row == nil:
		reason = native.MarkEndDeleted
	case agent.MarkID != "" && (agent.Mail.Data == nil || agent.Roles.Data == nil):
		reason = native.MarkEndGaveUp
	}
	revision, err := l.keys.End(ctx, look.Look, reason, time.Now())
	if err != nil {
		return err
	}
	l.wrote(look.Key.Session, store, revision)
	if agent.IsAtRest() {
		return nil
	}
	agent.IsMarkOver = true
	return row.Save(ctx, agent, "")
}

// starts saves the agent that a look starts. One that was still suspending goes on working, and its mark is ended
// at once.
func (l *Loop) starts(ctx context.Context, row Row, agent marks.Agent, look seen, why string) error {
	next, was := agent.Start(), row.Agent()
	if next.State == was.State {
		why = ""
		if next.IsMarkOver == was.IsMarkOver && next.MarkStore == was.MarkStore {
			return nil
		}
	}
	if err := row.Save(ctx, next, why); err != nil || next.State != marks.AgentRunning || next.IsAtRest() {
		return err
	}
	soon, cancel := context.WithTimeout(ctx, endAtOnceWithin)
	defer cancel()
	mark, err := l.finds(soon, native.MarkKindMark, look.Key.Session)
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
