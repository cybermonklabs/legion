package markowner

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"maps"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/marks"
	"github.com/sjawhar/envoy/marks/markstore"
)

// PassEvery is how often an owner looks at the keys of each agent that is not at rest.
const PassEvery = 30 * time.Second

var agentKinds = []string{native.MarkKindMark, native.MarkKindMail, native.MarkKindRoles}

// Options are what a program can set of a Loop. Each field may be left out.
type Options struct {
	// PassEvery and SecondLookAfter replace PassEvery and marks.SecondLookAfter, for a test.
	PassEvery, SecondLookAfter time.Duration
	// Passed is told of each pass, with what failed in it or nil, and Failed of each failure between two passes.
	// What another process of the owner did first is no failure.
	Passed, Failed func(error)
	// Unreadable is told of each look at a mark that nobody can read or decode.
	Unreadable func(session string)
}

// Loop is the loop of one process of an owner.
type Loop struct {
	keys    Keys
	records Records
	options Options

	// acts holds a value while one part of the process looks, judges and writes.
	acts chan struct{}

	mu      sync.Mutex
	store   string
	refused map[string]marks.Found
	written map[string]time.Time
	first   map[native.MarkKeyName]firstLook
}

type firstLook struct {
	found marks.Found
	at    time.Time
}

// New returns a loop over the keys and the record of one owner.
func New(keys Keys, records Records, options Options) *Loop {
	if options.PassEvery == 0 {
		options.PassEvery = PassEvery
	}
	if options.SecondLookAfter == 0 {
		options.SecondLookAfter = marks.SecondLookAfter
	}
	if options.Passed == nil {
		options.Passed = func(error) {}
	}
	if options.Failed == nil {
		options.Failed = func(error) {}
	}
	if options.Unreadable == nil {
		options.Unreadable = func(string) {}
	}
	return &Loop{keys: keys, records: records, options: options, acts: make(chan struct{}, 1),
		refused: map[string]marks.Found{}, written: map[string]time.Time{}, first: map[native.MarkKeyName]firstLook{}}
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
	}
	parts.Go(func() {
		for rests(ctx, l.options.SecondLookAfter/10) {
			l.fails(ctx, l.looksAgain(ctx))
		}
	})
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
	return l.alone(ctx, func() error { return l.looks(ctx, native.MarkKindMark, session, nil) })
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

// alone does one act. That another process of the owner, or the program, was first is no error.
func (l *Loop) alone(ctx context.Context, act func() error) error {
	select {
	case l.acts <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	defer func() { <-l.acts }()
	err := act()
	if errors.Is(err, ErrChanged) || errors.Is(err, markstore.ErrChanged) {
		return nil
	}
	return err
}

// pass makes the four steps of a pass: which store of marks there is, the marks and complete right in this store,
// a look at each key of each agent that is not at rest, and the reader from its first number again. It leaves out
// a mark that this process has just written, since a server can be a moment behind that write. The reader comes
// last, because right after a loss of the store its restart can take long to answer.
func (l *Loop) pass(ctx context.Context) error {
	store, err := l.keys.Store(ctx)
	l.mu.Lock()
	l.store = store
	maps.DeleteFunc(l.written, func(_ string, at time.Time) bool { return time.Since(at) >= l.options.SecondLookAfter })
	l.mu.Unlock()
	failures := []error{err}
	if store != "" {
		failures = append(failures, l.alone(ctx, func() error { return l.putsRight(ctx, store) }))
	}
	sessions, err := l.records.Sessions(ctx)
	failures = append(failures, err)
	unanswered := silence{}
	for _, session := range sessions {
		for _, kind := range agentKinds {
			if kind == native.MarkKindMark && l.hasJustWritten(session) {
				continue
			}
			failures = append(failures, l.looksUnlessSilent(ctx, unanswered, kind, session, nil))
		}
	}
	return errors.Join(append(failures, l.keys.Restart(ctx))...)
}

func (l *Loop) hasJustWritten(session string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	_, isNoted := l.written[session]
	return isNoted
}

// putsRight puts every mark of the record right in store, where the record names another one, then complete, and
// the record last. Without one of the marks it writes no complete: the next pass begins again.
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
		for _, session := range sessions {
			err := l.marksAnew(ctx, session)
			for again := 0; again < 2 && (isStoreRefusal(err) || errors.Is(err, ErrChanged)); again++ {
				err = l.marksAnew(ctx, session)
			}
			if err != nil {
				return err
			}
		}
	}
	complete, err := l.keys.Look(ctx, native.MarkKindComplete, "")
	if err != nil {
		return err
	}
	if !marks.IsCompleteIn(store, complete.Data) {
		if _, err := l.keys.SetComplete(ctx, store, complete); err != nil {
			return err
		}
	}
	if before == store {
		return nil
	}
	return l.records.SetRightIn(ctx, before, store)
}

// marksAnew writes the mark of session under a new id. The next call after a refusal starts an agent whose mark
// nobody can read, so that one such mark does not keep complete from the owner's other agents.
func (l *Loop) marksAnew(ctx context.Context, session string) error {
	look, err := l.keys.Look(ctx, native.MarkKindMark, session)
	if err != nil {
		return err
	}
	return l.judgesMark(ctx, look, nil, true)
}

func (l *Loop) hears(ctx context.Context, kind string) error {
	looks, err := l.keys.Changes(ctx, kind, l.options.PassEvery/6)
	failures := []error{err}
	for _, look := range looks {
		if look.Key.Kind == kind {
			failures = append(failures, l.alone(ctx, func() error { return l.judges(ctx, look, nil) }))
		}
	}
	return errors.Join(failures...)
}

func (l *Loop) looksAgain(ctx context.Context) error {
	due := map[native.MarkKeyName]marks.Found{}
	l.mu.Lock()
	for key, first := range l.first {
		if time.Since(first.at) >= l.options.SecondLookAfter {
			due[key] = first.found
			delete(l.first, key)
		}
	}
	l.mu.Unlock()
	var failures []error
	unanswered := silence{}
	for key, found := range due {
		failures = append(failures, l.looksUnlessSilent(ctx, unanswered, key.Kind, key.Session, &found))
	}
	return errors.Join(failures...)
}

// silence counts, for each kind of key, the looks in a row that nobody answered.
type silence map[string]int

// looksUnlessSilent looks at a key, unless the last two looks at a key of this kind had no answer: each takes until its
// deadline, and every other act waits for it. The next pass tries again.
func (l *Loop) looksUnlessSilent(ctx context.Context, unanswered silence, kind, session string, before *marks.Found) error {
	if unanswered[kind] >= 2 {
		return nil
	}
	return l.alone(ctx, func() error {
		look, err := l.keys.Look(ctx, kind, session)
		if outage := (*markstore.Outage)(nil); errors.As(err, &outage) {
			unanswered[kind]++
		} else {
			unanswered[kind] = 0
		}
		if err != nil {
			return err
		}
		return l.judges(ctx, look, before)
	})
}

func (l *Loop) looks(ctx context.Context, kind, session string, before *marks.Found) error {
	look, err := l.keys.Look(ctx, kind, session)
	if err != nil {
		return err
	}
	return l.judges(ctx, look, before)
}

// judges does what is due after look. Where the record has changed under it, it begins again with another look.
func (l *Loop) judges(ctx context.Context, look markstore.Look, before *marks.Found) error {
	err := l.judgesOnce(ctx, look, before)
	for again := 0; again < 2 && errors.Is(err, ErrChanged); again++ {
		if look, err = l.keys.Look(ctx, look.Key.Kind, look.Key.Session); err == nil {
			err = l.judgesOnce(ctx, look, before)
		}
	}
	return err
}

func (l *Loop) judgesOnce(ctx context.Context, look markstore.Look, before *marks.Found) error {
	if look.Key.Kind == native.MarkKindMark {
		return l.judgesMark(ctx, look, before, false)
	}
	row, agent, err := l.loads(ctx, look.Key.Session)
	if err != nil {
		return err
	}
	kept, act := &agent.Mail, marks.ActNone
	if look.Key.Kind == native.MarkKindRoles {
		kept, act = &agent.Roles, agent.JudgeRoles(look.Found, before)
	} else {
		act = agent.JudgeMail(look.Found, before)
	}
	l.remembers(look, act)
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

func (l *Loop) loads(ctx context.Context, session string) (Row, marks.Agent, error) {
	row, isKnown, err := l.records.Load(ctx, session)
	if err != nil || !isKnown {
		return nil, marks.Agent{}, err
	}
	return row, row.Agent(), nil
}

// remembers notes the first of the two looks that a missing or an older value needs, and forgets it once a look
// found another one.
func (l *Loop) remembers(look markstore.Look, act marks.Act) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if act != marks.ActLookAgain {
		delete(l.first, look.Key)
	} else if _, isNoted := l.first[look.Key]; !isNoted {
		l.first[look.Key] = firstLook{found: look.Found, at: time.Now()}
	}
}

// judgesMark does what is due after a look at a mark. isAnew says that each mark of the record has to be written
// under a new id, also one that is there: the store is another one than that of the record.
func (l *Loop) judgesMark(ctx context.Context, look markstore.Look, before *marks.Found, isAnew bool) error {
	session := look.Key.Session
	row, agent, err := l.loads(ctx, session)
	if err != nil {
		return err
	}
	l.mu.Lock()
	refused, isRefused := l.refused[session]
	delete(l.refused, session)
	l.mu.Unlock()
	if agent.State != marks.AgentRunning {
		before = nil
		if isRefused {
			before = &refused
		}
	}
	act := agent.JudgeMark(look.Found, before)
	if isAnew && act == marks.ActNone && agent.State != marks.AgentRunning && !agent.IsMarkOver {
		act = marks.ActMark
	}
	l.remembers(look, act)
	if _, err := native.DecodeMark(look.Data); err != nil && (look.Data != nil || act == marks.ActStart) {
		l.options.Unreadable(session)
	}
	switch act {
	case marks.ActMark:
		return l.sets(ctx, row, agent, look, isAnew)
	case marks.ActEnd:
		return l.ends(ctx, row, agent, look)
	case marks.ActStart:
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
func (l *Loop) sets(ctx context.Context, row Row, agent marks.Agent, look markstore.Look, isAnew bool) error {
	session := look.Key.Session
	l.mu.Lock()
	store := l.store
	l.mu.Unlock()
	if !isAnew {
		right, err := l.records.RightIn(ctx)
		if err != nil || store == "" || right != store {
			return err
		}
	}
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
	}
	host, title := row.Label()
	_, err := l.keys.Set(ctx, store, look, native.Mark{State: native.MarkStateStands, ID: agent.MarkID, At: agent.SuspendedAt,
		Host: shown(host, native.MarkHostMaxBytes), Title: shown(title, native.MarkTitleMaxBytes)})
	l.mu.Lock()
	if err == nil {
		l.written[session] = time.Now()
	} else if isStoreRefusal(err) {
		l.refused[session] = look.Found
	}
	l.mu.Unlock()
	if err != nil || isSuspending {
		return err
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
	if _, err := l.keys.End(ctx, look, reason, time.Now()); err != nil || agent.IsAtRest() {
		return err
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
	return l.looks(ctx, native.MarkKindMark, look.Key.Session, nil)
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
