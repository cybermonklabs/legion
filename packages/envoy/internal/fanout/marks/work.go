package marks

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/marks"
	"github.com/sjawhar/envoy/marks/markstore"
)

const retryAfter = time.Second

// Run works on each mark that is due until ctx ends, and tries what failed again. failed is told of each
// failure.
func (m *Marks) Run(ctx context.Context, failed func(error)) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-m.wake:
		}
		if err := m.Work(ctx); err != nil && ctx.Err() == nil {
			failed(err)
			select {
			case <-ctx.Done():
				return
			case <-time.After(retryAfter):
			}
		}
	}
}

// Work works once on each mark that is due. One that fails stays due.
func (m *Marks) Work(ctx context.Context) error {
	var failures []error
	for _, of := range m.takeDue() {
		if err := m.settle(ctx, of); err != nil {
			failures = append(failures, fmt.Errorf("the mark of %s under %s: %w", of.session, of.owner, err))
			m.again(of)
		}
	}
	return errors.Join(failures...)
}

func (m *Marks) takeDue() []name {
	m.mu.Lock()
	defer m.mu.Unlock()
	due := make([]name, 0, len(m.due))
	for of := range m.due {
		due = append(due, of)
	}
	clear(m.due)
	slices.SortFunc(due, func(a, b name) int {
		return strings.Compare(a.session+" "+a.owner, b.session+" "+b.owner)
	})
	return due
}

func (m *Marks) again(of name) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.makeDue(of)
}

func (m *Marks) settle(ctx context.Context, of name) error {
	known, ok := m.snapshot(of)
	if !ok {
		return nil
	}
	stored, err := m.slice.Answer(ctx, of.owner, of.session)
	if err != nil {
		return err
	}
	answer, err := native.DecodeAnswer(stored.Data)
	if err != nil || answer.State == native.AnswerStateNone && answer.UpTo == nil {
		answer = native.Answer{}
	}
	work := &work{Marks: m, of: of, known: known, stored: stored, answer: answer}
	work.reading, err = m.store.Read(ctx, of.owner, of.session)
	switch {
	case errors.Is(err, bus.ErrUnreadableSubject):
		return work.unknown(ctx)
	case err != nil:
		return err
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

func (m *Marks) snapshot(of name) (mark, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	known := m.sessions[of.session][of.owner]
	if known == nil {
		return mark{}, false
	}
	return *known, true
}

type work struct {
	*Marks
	of      name
	known   mark
	stored  markstore.Value
	answer  native.Answer
	reading markstore.Reading
}

func (w *work) gone(ctx context.Context) error {
	if w.stored.Data != nil {
		if err := w.write(ctx, Change{}); err != nil {
			return err
		}
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if known := w.sessions[w.of.session][w.of.owner]; known != nil && known.asks != w.known.asks {
		return nil
	}
	delete(w.sessions[w.of.session], w.of.owner)
	if len(w.sessions[w.of.session]) == 0 {
		delete(w.sessions, w.of.session)
	}
	return nil
}

func (w *work) unknown(ctx context.Context) error {
	next := mark{answer: w.answer, asked: w.known.asks}
	if w.answer.State == native.AnswerStateNone {
		next.answer = native.Answer{ID: w.answer.ID, State: native.AnswerStateWaits, Since: w.now()}
		if err := w.write(ctx, Change{Answer: &next.answer}); err != nil {
			return err
		}
	}
	w.keep(next)
	return nil
}

func (w *work) stands(ctx context.Context, standing native.Mark) error {
	next := mark{stands: true, at: standing.At, answer: w.answer, asked: w.known.asks}
	isAnswered := w.answer.ID == standing.ID
	stores := w.slice.Stores()
	list := w.slice.List(w.of.session)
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
	answer, isReady, err := w.judge(ctx, standing, isAnswered, stores, list, &next)
	if err != nil {
		return err
	}
	if isReady && !(isAnswered && answer.State == native.AnswerStateNone && *answer.UpTo == *w.answer.UpTo) {
		change := Change{Answer: &answer}
		if !isAnswered && list.IsStated {
			change.Projects = &native.Projects{ID: standing.ID, Projects: list.Projects}
		}
		if err := w.write(ctx, change); err != nil {
			return err
		}
		next.answer = answer
	}
	w.keep(next)
	return nil
}

func (w *work) end(ctx context.Context, stores Stores) (bool, error) {
	last, err := w.slice.LastOfList(ctx, w.of.session)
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

func (w *work) judge(ctx context.Context, standing native.Mark, isAnswered bool, stores Stores, list List, next *mark) (native.Answer, bool, error) {
	waits := native.Answer{ID: standing.ID, State: native.AnswerStateWaits, Since: w.now()}
	refused := func(reason string) (native.Answer, bool, error) {
		return native.Answer{ID: standing.ID, State: native.AnswerStateRefused, Reason: reason}, true, nil
	}
	switch {
	case !isAnswered && !w.roomIsLeft():
		return refused(native.AnswerRefusalNoRoom)
	case list.IsStated && list.Owner != w.of.owner:
		return refused(native.AnswerRefusalNotOwner)
	case !list.IsStated || list.Log != stores.Log:
		return waits, true, nil
	case isAnswered && w.answer.UpTo.Stores != stores.Digest():
		return waits, true, nil
	}
	end := w.known.waitsFor
	if !isAnswered {
		if w.known.waitsID != standing.ID || end.Log != stores.Log {
			var err error
			if end, err = w.slice.LogEnd(ctx); err != nil {
				return native.Answer{}, false, err
			}
		}
		if !w.slice.Passed(w.of.session, end) {
			next.waitsFor, next.waitsID, next.asked = end, standing.ID, w.known.asked
			return native.Answer{}, false, nil
		}
	}
	newest, isKnown := w.slice.Newest(w.of.session)
	if !isKnown {
		next.waitsFor, next.waitsID, next.asked = end, standing.ID, w.known.asked
		return native.Answer{}, false, nil
	}
	none := native.Answer{ID: standing.ID, State: native.AnswerStateNone, UpTo: &native.MailCopy{Copy: newest, Stores: stores.Digest()}}
	if isAnswered && w.known.asked == w.known.asks && w.answer.UpTo.Copy == newest {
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
	record, err := w.records.Record(ctx, w.of.session)
	if err != nil {
		return false, err
	}
	if record != (Record{}) && (record.IsUnfinished || record.Store != stores.Records) {
		return true, nil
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

func (w *work) roomIsLeft() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.hasRoom
}

func (w *work) write(ctx context.Context, change Change) error {
	change.Owner, change.Session, change.Revision = w.of.owner, w.of.session, w.stored.Revision
	return w.slice.Write(ctx, change)
}

func (w *work) keep(next mark) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if known := w.sessions[w.of.session][w.of.owner]; known != nil {
		next.asks = known.asks
		*known = next
	}
}
