package marks

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/marks"
	"github.com/sjawhar/envoy/marks/markstore"
)

const (
	retryAfter = time.Second
	sideBySide = 8
)

var errSilent = errors.New("the store of marks does not answer")

// Run works on each mark that is due until ctx ends, and tries what failed again, after a second at the
// latest. failed is told of each failure.
func (m *Marks) Run(ctx context.Context, failed func(error)) {
	var retry <-chan time.Time
	for {
		select {
		case <-ctx.Done():
			return
		case <-m.wake:
		case <-retry:
		}
		retry = nil
		if err := m.Work(ctx); err != nil && ctx.Err() == nil {
			failed(err)
			retry = time.After(retryAfter)
		}
	}
}

// Work works once on each mark that is due, on up to 8 of them side by side. A mark that a copy wakes
// meanwhile goes before the rest. One that fails stays due.
func (m *Marks) Work(ctx context.Context) error {
	if !m.isStarted() {
		return nil
	}
	if err := m.start(ctx); err != nil {
		return err
	}
	due := m.takeDue()
	failures := make([]error, sideBySide)
	var outage outage
	var workers sync.WaitGroup
	for i := range failures {
		workers.Go(func() {
			for of, ok := m.next(due); ok; of, ok = m.next(due) {
				err := m.settle(ctx, of, &outage)
				if err != nil && !errors.Is(err, errSilent) {
					failures[i] = errors.Join(failures[i], fmt.Errorf("the mark of %s under %s: %w", of.Session, of.Owner, err))
				}
				m.finish(of, err)
			}
		})
	}
	workers.Wait()
	return errors.Join(errors.Join(failures...), outage.is())
}

type outage struct {
	mu  sync.Mutex
	err error
}

func (o *outage) is() error {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.err
}

func (o *outage) begins(err error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.err == nil {
		o.err = err
	}
}

func (m *Marks) isStarted() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.hasStarted
}

func (m *Marks) start(ctx context.Context) error {
	m.mu.Lock()
	starts := m.starts
	m.starts = false
	m.mu.Unlock()
	if !starts {
		return nil
	}
	answered, err := m.slice.Answered(ctx)
	m.mu.Lock()
	defer m.mu.Unlock()
	if err != nil {
		m.starts = true
		return fmt.Errorf("read which marks have an answer: %w", err)
	}
	for _, of := range answered {
		m.learn(of)
	}
	return nil
}

func (m *Marks) takeDue() map[Name]struct{} {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.hasProgressed {
		m.hasProgressed = false
		for of := range m.waiting {
			if m.isReady(of) {
				m.due[of] = struct{}{}
			}
		}
	}
	due := m.due
	maps.Copy(due, m.woken)
	m.due = map[Name]struct{}{}
	return due
}

func (m *Marks) isReady(of Name) bool {
	known := m.sessions[of.Session][of.Owner]
	switch {
	case known == nil:
		return true
	case known.hasPassed:
		_, isKnown := m.slice.Newest(of.Session)
		return isKnown
	default:
		return m.slice.Passed(of.Session, known.waitsFor)
	}
}

func (m *Marks) next(due map[Name]struct{}) (Name, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(due) == 0 {
		return Name{}, false
	}
	for of := range m.woken {
		if _, isBusy := m.busy[of]; !isBusy {
			return m.takes(of, due), true
		}
	}
	for of := range due {
		return m.takes(of, due), true
	}
	return Name{}, false
}

func (m *Marks) takes(of Name, due map[Name]struct{}) Name {
	delete(m.woken, of)
	delete(due, of)
	m.busy[of] = struct{}{}
	return of
}

func (m *Marks) finish(of Name, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.busy, of)
	switch {
	case errors.Is(err, errSilent):
		m.silent[of] = struct{}{}
	case err != nil:
		m.due[of] = struct{}{}
	}
}

func (m *Marks) settle(ctx context.Context, of Name, outage *outage) error {
	known, ok := m.snapshot(of)
	if !ok {
		return nil
	}
	stored, err := m.slice.Answer(ctx, of.Owner, of.Session)
	if err != nil {
		return err
	}
	answer, err := native.DecodeAnswer(stored.Data)
	if err != nil || answer.State == native.AnswerStateNone && answer.UpTo == nil {
		answer = native.Answer{}
	}
	work := &work{Marks: m, of: of, known: known, stored: stored, answer: answer}
	if outage.is() != nil {
		return work.silent(ctx)
	}
	if work.reading, err = m.store.Read(ctx, of.Owner, of.Session); err != nil {
		outage.begins(err)
		return work.silent(ctx)
	}
	standing, mark := work.reading.Judge(nil)
	switch standing {
	case marks.Stands:
		return work.stands(ctx, mark)
	case marks.Unknown:
		return work.unknown(ctx)
	default:
		return work.gone(ctx)
	}
}

func (m *Marks) snapshot(of Name) (mark, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	known := m.sessions[of.Session][of.Owner]
	if known == nil {
		return mark{}, false
	}
	return *known, true
}

type work struct {
	*Marks
	of      Name
	known   mark
	stored  markstore.Value
	answer  native.Answer
	reading markstore.Reading
}

func (w *work) gone(ctx context.Context) error {
	if err := w.writesBoth(ctx, nil, nil); err != nil {
		return err
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if known := w.sessions[w.of.Session][w.of.Owner]; known != nil && known.asks != w.known.asks {
		return nil
	}
	delete(w.waiting, w.of)
	delete(w.sessions[w.of.Session], w.of.Owner)
	if len(w.sessions[w.of.Session]) == 0 {
		delete(w.sessions, w.of.Session)
	}
	return nil
}

func (w *work) unknown(ctx context.Context) error {
	next := mark{answer: w.answer, asked: w.known.asks}
	if w.answer.State == native.AnswerStateNone {
		if err := w.wakes(ctx, &next); err != nil {
			return err
		}
	}
	w.keep(next)
	return nil
}

func (w *work) silent(ctx context.Context) error {
	next := w.known
	next.answer = w.answer
	if w.answer.State == native.AnswerStateNone {
		newest, isKnown := w.slice.Newest(w.of.Session)
		switch {
		case w.answer.UpTo.Stores != w.slice.Stores().Digest() || isKnown && w.answer.UpTo.Copy != newest:
			if err := w.wakes(ctx, &next); err != nil {
				return err
			}
		case !isKnown:
			next.waitsID, next.hasPassed = w.answer.ID, true
		}
	}
	w.keep(next)
	return errSilent
}

func (w *work) wakes(ctx context.Context, next *mark) error {
	next.answer = native.Answer{ID: w.answer.ID, State: native.AnswerStateWaits, Since: w.now()}
	return w.writes(ctx, &next.answer)
}

func (w *work) stands(ctx context.Context, standing native.Mark) error {
	next := mark{stands: true, at: standing.At, answer: w.answer, asked: w.known.asks}
	isAnswered := w.answer.ID == standing.ID
	stores := w.slice.Stores()
	end, hasPassed := w.known.waitsFor, true
	if !isAnswered {
		var err error
		if end, hasPassed, err = w.passes(ctx, standing.ID, stores); err != nil {
			return err
		}
	}
	list := w.slice.List(w.of.Session)
	if list.IsEnded {
		ended, err := w.end(ctx, stores)
		if ended || err != nil {
			return err
		}
	}
	if isAnswered && w.answer.State != native.AnswerStateNone {
		w.keep(next)
		return nil
	}
	var answer native.Answer
	isReady := hasPassed
	if hasPassed {
		var err error
		if answer, isReady, err = w.judge(ctx, standing, isAnswered, stores, list); err != nil {
			return err
		}
	}
	switch {
	case !isReady:
		next.waitsFor, next.hasPassed, next.waitsID, next.asked = end, hasPassed, standing.ID, w.known.asked
	case !(isAnswered && answer.State == native.AnswerStateNone && *answer.UpTo == *w.answer.UpTo):
		var err error
		switch {
		case answer.State == native.AnswerStateRefused:
			err = w.writesBoth(ctx, &answer, nil)
		case !isAnswered && list.IsStated:
			err = w.writesBoth(ctx, &answer, &native.Projects{ID: standing.ID, Projects: list.Projects})
		default:
			err = w.writes(ctx, &answer)
		}
		if err != nil {
			return err
		}
		next.answer = answer
	}
	w.keep(next)
	return nil
}

func (w *work) end(ctx context.Context, stores Stores) (bool, error) {
	last, err := w.slice.LastOfList(ctx, w.of.Session)
	if err != nil || !last.IsEnded || last.Log != stores.Log {
		return false, err
	}
	reason := native.MarkEndSession
	if last.IsMove {
		reason = native.MarkEndMoved
	}
	if _, err := w.store.End(ctx, w.reading, reason, w.now()); err != nil {
		return false, err
	}
	return true, w.gone(ctx)
}

func (w *work) passes(ctx context.Context, id string, stores Stores) (Position, bool, error) {
	end := w.known.waitsFor
	if w.known.waitsID != id || end.Log != stores.Log {
		var err error
		if end, err = w.slice.LogEnd(ctx); err != nil {
			return Position{}, false, err
		}
	}
	return end, w.slice.Passed(w.of.Session, end), nil
}

func (w *work) judge(ctx context.Context, standing native.Mark, isAnswered bool, stores Stores, list List) (native.Answer, bool, error) {
	waits := native.Answer{ID: standing.ID, State: native.AnswerStateWaits, Since: w.now()}
	switch {
	case list.IsStated && list.Owner != w.of.Owner:
		return native.Answer{ID: standing.ID, State: native.AnswerStateRefused, Reason: native.AnswerRefusalNotOwner}, true, nil
	case !list.IsStated || list.Log != stores.Log:
		return waits, true, nil
	case isAnswered && w.answer.UpTo.Stores != stores.Digest():
		return waits, true, nil
	}
	newest, isKnown := w.slice.Newest(w.of.Session)
	if !isKnown {
		return native.Answer{}, false, nil
	}
	none := native.Answer{ID: standing.ID, State: native.AnswerStateNone, UpTo: &native.MailCopy{Copy: newest, Stores: stores.Digest()}}
	isCompared := w.known.asked == w.known.asks && w.known.answer.State == native.AnswerStateNone
	if isAnswered && isCompared && w.answer.UpTo.Copy == newest {
		return none, true, nil
	}
	doesWait, err := w.mailWaits(ctx, newest, stores)
	if err != nil {
		return native.Answer{}, false, err
	}
	if doesWait {
		return waits, true, nil
	}
	return none, true, nil
}

func (w *work) mailWaits(ctx context.Context, newest uint64, stores Stores) (bool, error) {
	record, err := w.records.Record(ctx, w.of.Session)
	switch {
	case errors.Is(err, bus.ErrUnreadableSubject):
		return true, nil
	case err != nil:
		return false, err
	case record.IsMissing || record.IsUnfinished || record.Store != stores.Records:
		return true, nil
	}
	isServed, err := w.records.IsServedByListener(ctx, w.of.Session)
	switch {
	case errors.Is(err, bus.ErrUnreadableSubject):
		return true, nil
	case isServed || err != nil:
		return isServed, err
	}
	copied := marks.Copy{}
	if newest > 0 {
		copied = marks.Copy{Number: newest, Mailbox: stores.Mailbox}
	}
	firstHeld := marks.Copy{Mailbox: stores.Mailbox}
	if newest > record.Place.Number {
		if firstHeld, err = w.slice.FirstHeld(ctx); err != nil {
			return false, err
		}
	}
	return marks.Waits(copied, record.Place, firstHeld), nil
}

func (w *work) writes(ctx context.Context, answer *native.Answer) error {
	return w.slice.WriteAnswer(ctx, w.of.Owner, w.of.Session, answer, w.stored.Revision)
}

// writesBoth writes or removes projects, and then answer. So no agent is frozen before its projects are shown, and a
// mark under a wrong owner, whose answer is a refusal, has none. The mark is read again after the projects: those of a
// newer mark, which another owner of the slice has written since, stay.
func (w *work) writesBoth(ctx context.Context, answer *native.Answer, projects *native.Projects) error {
	shown, err := w.slice.Projects(ctx, w.of.Owner, w.of.Session)
	if err != nil {
		return err
	}
	if projects != nil || shown.Data != nil {
		if err := w.isStillDue(ctx, answer); err != nil {
			return err
		}
		if err := w.slice.WriteProjects(ctx, w.of.Owner, w.of.Session, projects, shown.Revision); err != nil {
			return err
		}
	}
	if answer == nil && w.stored.Data == nil {
		return nil
	}
	return w.writes(ctx, answer)
}

// isStillDue returns ErrChanged unless the mark that answer answers still stands, or without an answer, unless none does.
func (w *work) isStillDue(ctx context.Context, answer *native.Answer) error {
	reading, err := w.store.Read(ctx, w.of.Owner, w.of.Session)
	if err != nil {
		return err
	}
	standing, mark := reading.Judge(nil)
	isDue := !standing.Counts()
	if answer != nil {
		isDue = standing == marks.Stands && mark.ID == answer.ID
	}
	if !isDue {
		return fmt.Errorf("the mark is another one: %w", ErrChanged)
	}
	return nil
}

func (w *work) keep(next mark) {
	w.mu.Lock()
	defer w.mu.Unlock()
	known := w.sessions[w.of.Session][w.of.Owner]
	if known == nil {
		return
	}
	next.asks = known.asks
	*known = next
	if next.waitsID == "" {
		delete(w.waiting, w.of)
	} else {
		w.waiting[w.of] = struct{}{}
		w.hasProgressed = true
		w.signal()
	}
}
