package marks

import (
	"bytes"
	"context"
	"errors"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/marks"
	"github.com/sjawhar/envoy/marks/markstore"
)

type work struct {
	*Marks
	of           Name
	known, next  mark
	mail, shown  stored
	answer       native.Answer
	isNew        bool
	reading      markstore.Reading
	id           string
	hasSpoken    bool
	isUnreadable bool
	stores       Stores
	list         List
}

type stored struct {
	markstore.Value
	key string
	err error
}

func (m *Marks) settle(ctx context.Context, of Name) (isUnread bool, err error) {
	w := work{Marks: m, of: of}
	var isSilent, isKnown bool
	if w.known, isSilent, isKnown = m.snapshot(of); !isKnown {
		return false, nil
	}
	if err := w.readsOwnKeys(ctx); err != nil {
		return false, err
	}
	w.stores, w.id, w.next = m.slice.Stores(), w.answer.ID, w.known
	w.next.waitsSince, w.next.compared, w.next.hasPassed = time.Time{}, nil, true
	if isSilent {
		err := w.judges(ctx)
		return err == nil, err
	}
	if w.reading, err = m.store.Read(ctx, of.Owner, of.Session); err != nil {
		return false, errors.Join(err, w.judges(ctx))
	}
	standing, mark := w.reading.Judge(nil)
	switch standing {
	case marks.Stands:
		w.finds(mark)
	case marks.Unknown:
		w.isUnreadable = true
		w.next.id, w.next.at, w.next.stands = "", time.Time{}, false
	default:
		return false, w.gone(ctx)
	}
	return false, w.judges(ctx)
}

func (m *Marks) snapshot(of Name) (known mark, isSilent, isKnown bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if known := m.sessions[of.Session][of.Owner]; known != nil {
		return *known, m.isSilent, true
	}
	return mark{}, false, false
}

func (w *work) readsOwnKeys(ctx context.Context) (err error) {
	if w.mail.key, err = native.MailKey(w.of.Owner, w.of.Session); err != nil {
		return err
	}
	if w.shown.key, err = native.ProjectsKey(w.of.Owner, w.of.Session); err != nil {
		return err
	}
	if w.mail.Value, err = w.slice.Stored(ctx, w.mail.key); err != nil {
		return err
	}
	w.shown.Value, w.shown.err = w.slice.Stored(ctx, w.shown.key)
	answer, err := native.DecodeAnswer(w.mail.Data)
	if err == nil && (answer.State != native.AnswerStateNone || answer.UpTo != nil) {
		w.answer = answer
	}
	return nil
}

func (w *work) finds(standing native.Mark) {
	w.id, w.hasSpoken = standing.ID, true
	if w.known.id != standing.ID {
		w.next.waitsFor = Position{}
	}
	w.next.id, w.next.at, w.next.stands = standing.ID, standing.At, true
}

func (w *work) judges(ctx context.Context) error {
	isAnswered := w.answer.ID == w.id
	if !isAnswered {
		if w.next.waitsFor.Log != w.stores.Log {
			var err error
			if w.next.waitsFor, err = w.slice.LogEnd(ctx); err != nil {
				return err
			}
		}
		w.next.hasPassed = w.slice.Passed(w.of.Session, w.next.waitsFor)
	}
	w.list = w.slice.List(w.of.Session)
	if w.hasSpoken && w.list.IsEnded {
		if hasEnded, err := w.ends(ctx); hasEnded || err != nil {
			return err
		}
	}
	isReady := w.next.hasPassed
	if isReady {
		var err error
		if isReady, err = w.judge(ctx, isAnswered); err != nil {
			return err
		}
	}
	if !isReady {
		w.waits()
		return nil
	}
	return w.concludes(ctx)
}

func (w *work) ends(ctx context.Context) (hasEnded bool, err error) {
	last, err := w.slice.LastOfList(ctx, w.of.Session)
	if err != nil || !last.IsEnded {
		return false, err
	}
	end, err := w.slice.LogEnd(ctx)
	if err != nil || end.Log != last.Log {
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

func (w *work) judge(ctx context.Context, isAnswered bool) (isReady bool, err error) {
	waits, digest := native.Answer{ID: w.id, State: native.AnswerStateWaits, Since: w.now()}, w.stores.Digest()
	switch {
	case w.hasSpoken && w.list.IsStated && w.list.Owner != w.of.Owner:
		if !isAnswered || w.answer.State != native.AnswerStateRefused {
			w.becomes(native.Answer{ID: w.id, State: native.AnswerStateRefused, Reason: native.AnswerRefusalNotOwner})
		}
		return true, nil
	case isAnswered && w.answer.State != native.AnswerStateNone:
		return true, nil
	case w.isUnreadable || !w.isListed() || isAnswered && w.answer.UpTo.Stores != digest:
		w.becomes(waits)
		return true, nil
	}
	newest, isKnown := w.slice.Newest(w.of.Session)
	if !isKnown {
		return false, nil
	}
	compared := comparison{newest, w.stores, w.list}
	if !isAnswered || !w.known.isComparedWith(compared) {
		if doesWait, err := w.mailWaits(ctx, newest); err != nil {
			return false, err
		} else if doesWait {
			w.becomes(waits)
			return true, nil
		}
	}
	w.next.compared = &compared
	if !isAnswered {
		w.becomes(native.Answer{ID: w.id, State: native.AnswerStateNone, UpTo: &native.MailCopy{Copy: newest, Stores: digest}})
	}
	return true, nil
}

func (w *work) becomes(answer native.Answer) { w.answer, w.isNew = answer, true }

func (w *work) isListed() bool {
	return w.list.IsStated && w.list.Owner == w.of.Owner && w.list.Log == w.stores.Log
}

func (w *work) mailWaits(ctx context.Context, newest uint64) (bool, error) {
	record, err := w.records.Record(ctx, w.of.Session)
	switch {
	case errors.Is(err, bus.ErrUnreadableSubject):
		return true, nil
	case err != nil:
		return false, err
	case record.IsMissing || record.IsUnfinished || record.Store != w.stores.Records:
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
		copied = marks.Copy{Number: newest, Mailbox: w.stores.Mailbox}
	}
	firstHeld := marks.Copy{Mailbox: w.stores.Mailbox}
	if newest > record.Place.Number {
		if firstHeld, err = w.slice.FirstHeld(ctx); err != nil {
			return false, err
		}
	}
	return marks.Waits(copied, record.Place, firstHeld), nil
}

func (w *work) concludes(ctx context.Context) error {
	writes := [...]func(context.Context) error{w.shows, w.answers}
	if w.answer.State == native.AnswerStateWaits {
		writes = [...]func(context.Context) error{w.answers, w.shows}
	}
	for _, write := range writes {
		if err := write(ctx); err != nil {
			return err
		}
	}
	w.next.asked = w.known.asks
	if w.answer.State == native.AnswerStateWaits && (w.next.id == "" || w.next.id == w.answer.ID) {
		w.next.waitsSince = w.answer.Since
	}
	w.keeps(false)
	return nil
}

func (w *work) answers(ctx context.Context) error {
	if !w.isNew {
		return nil
	}
	data, err := native.EncodeAnswer(w.answer)
	if err != nil {
		return err
	}
	return w.slice.Write(ctx, w.mail.key, data, w.mail.Revision)
}

func (w *work) shows(ctx context.Context) error {
	if w.shown.err != nil {
		return w.shown.err
	}
	if !w.hasSpoken {
		if shown, err := native.DecodeProjects(w.shown.Data); err != nil || shown.ID != w.id {
			return nil
		}
	}
	var data []byte
	if w.isListed() && w.answer.State != native.AnswerStateRefused {
		var err error
		if data, err = native.EncodeProjects(native.Projects{ID: w.id, Projects: w.list.Projects}); err != nil {
			return err
		}
	}
	if bytes.Equal(w.shown.Data, data) {
		return nil
	}
	return w.slice.Write(ctx, w.shown.key, data, w.shown.Revision)
}

func (w *work) gone(ctx context.Context) error {
	if w.shown.err != nil {
		return w.shown.err
	}
	for _, at := range []stored{w.shown, w.mail} {
		if at.Data == nil {
			continue
		}
		if err := w.slice.Write(ctx, at.key, nil, at.Revision); err != nil {
			return err
		}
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

func (w *work) waits() {
	w.keeps(true)
	if w.isReady(w.of, w.next) {
		w.waitsNoLonger(w.of)
	}
}

func (w *work) keeps(isWaiting bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	known := w.sessions[w.of.Session][w.of.Owner]
	if known == nil {
		return
	}
	w.next.asks = known.asks
	*known = w.next
	if isWaiting {
		w.waiting[w.of] = struct{}{}
	} else {
		delete(w.waiting, w.of)
	}
}
