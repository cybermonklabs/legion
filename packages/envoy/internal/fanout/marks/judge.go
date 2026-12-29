package marks

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/marks"
	"github.com/sjawhar/envoy/marks/markstore"
)

type work struct {
	*Marks
	slice        Slice
	records      Records
	store        Store
	of           Name
	known, next  mark
	mailKey      string
	stored       markstore.Value
	answer       native.Answer
	noAnswer     error
	verdict      *native.Answer
	reading      markstore.Reading
	id           string
	hasSpoken    bool
	isUnreadable bool
	stores       Stores
	list         List
}

var errUnreadable = fmt.Errorf("its value: %w", bus.ErrUnreadableSubject)

type outcome struct {
	isUnread, owesWake, isUnreadable bool
	err                              error
}

func (m *Marks) settle(ctx context.Context, of Name, as class) outcome {
	by := m.calls[as]
	w := work{Marks: m, slice: by.slice, records: by.records, store: by.store, of: of}
	isUnread, err := w.settles(ctx)
	return outcome{isUnread: isUnread, owesWake: w.owesWake(as), isUnreadable: w.isUnreadable, err: err}
}

func (w *work) owesWake(as class) bool {
	if w.isAnswered() && w.answer.State == native.AnswerStateWaits {
		return false
	}
	return as == wake || w.verdict != nil && w.verdict.State == native.AnswerStateWaits
}

func (w *work) settles(ctx context.Context) (isUnread bool, err error) {
	var isSilent, isKnown bool
	if w.known, isSilent, isKnown = w.snapshot(w.of); !isKnown {
		return false, nil
	}
	w.stores, w.next = w.slice.Stores(), w.known
	w.next.compared, w.next.hasPassed = nil, true
	w.noAnswer = w.readsAnswer(ctx)
	w.id = cmp.Or(w.known.id, w.answer.ID, w.known.waitsID)
	if isSilent {
		err := w.judges(ctx)
		return err == nil, err
	}
	if w.reading, err = w.store.Read(ctx, w.of.Owner, w.of.Session); err != nil {
		return false, errors.Join(err, w.judges(ctx))
	}
	standing, mark := w.reading.Judge(w.owners)
	w.next.isMissing = w.reading.Mark.Data == nil && !w.reading.Mark.IsUnreadable
	switch {
	case standing == marks.Stands:
		w.finds(mark)
	case standing != marks.Unknown:
		return false, w.gone(ctx)
	case !w.next.isMissing:
		w.isUnreadable, w.next.stands = true, false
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

func (w *work) readsAnswer(ctx context.Context) (err error) {
	if w.mailKey, err = native.MailKey(w.of.Owner, w.of.Session); err != nil {
		return err
	}
	if w.stored, err = w.slice.Stored(ctx, w.mailKey); err != nil {
		return err
	}
	answer, err := native.DecodeAnswer(w.stored.Data)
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
	if w.known.waitsID != standing.ID {
		w.next.waitsID, w.next.waitsSince = "", time.Time{}
	}
	w.next.id, w.next.at, w.next.stands = standing.ID, standing.At, true
}

func (w *work) judges(ctx context.Context) error {
	noEnd := w.passes(ctx)
	w.list = w.slice.List(w.of.Session)
	hasEnded, notEnded := w.ends(ctx)
	if hasEnded {
		return errors.Join(noEnd, w.gone(ctx))
	}
	isReady, notJudged := false, error(nil)
	if w.noAnswer == nil && w.next.hasPassed {
		isReady, notJudged = w.judge(ctx)
	}
	notWritten := w.writes(ctx)
	w.observes()
	w.keeps(isReady || w.noAnswer != nil || noEnd != nil)
	return errors.Join(w.noAnswer, noEnd, notEnded, notJudged, notWritten)
}

func (w *work) observes() {
	if !w.isAnswered() {
		return
	}
	switch w.answer.State {
	case native.AnswerStateWaits:
		since := w.answer.Since
		if w.hasWaited() {
			since = earlier(since, w.known.waitsSince)
		}
		w.next.waitsID, w.next.waitsSince = w.id, since
	case native.AnswerStateRefused:
		w.next.waitsID, w.next.waitsSince = "", time.Time{}
	}
}

func (w *work) isAnswered() bool { return w.id != "" && w.answer.ID == w.id }

func (w *work) hasWaited() bool { return w.id != "" && w.known.waitsID == w.id }

func (w *work) passes(ctx context.Context) (err error) {
	if w.noAnswer != nil || w.id == "" || w.isAnswered() || w.hasWaited() {
		return nil
	}
	w.next.hasPassed = false
	if w.next.waitsFor.Log != w.stores.Log {
		end, err := w.slice.LogEnd(ctx)
		if err != nil {
			return err
		}
		w.next.waitsFor = end
	}
	w.next.hasPassed = w.slice.Passed(w.of.Session, w.next.waitsFor)
	return nil
}

func (w *work) ends(ctx context.Context) (hasEnded bool, err error) {
	if !w.hasSpoken || !w.list.IsEnded {
		return false, nil
	}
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
	return true, nil
}

func (w *work) judge(ctx context.Context) (isReady bool, err error) {
	isAnswered := w.isAnswered()
	switch {
	case w.id == "", isAnswered && w.answer.State == native.AnswerStateRefused && !w.hasSpoken:
	case w.hasSpoken && w.list.IsStated && w.list.Owner != w.of.Owner && w.list.Log == w.stores.Log:
		if !isAnswered || w.answer.State != native.AnswerStateRefused {
			w.verdict = &native.Answer{ID: w.id, State: native.AnswerStateRefused, Reason: native.AnswerRefusalNotOwner}
		}
	case isAnswered && w.answer.State == native.AnswerStateWaits:
	case w.hasWaited() || w.isUnreadable || !w.isListed() || isAnswered && !w.isNoneIn(w.stores):
		w.waits()
	default:
		if isReady, err = w.compares(ctx); !isReady || err != nil {
			return isReady, err
		}
	}
	w.next.asked = w.known.asks
	return true, err
}

func (w *work) isNoneIn(stores Stores) bool {
	return w.answer.State == native.AnswerStateNone && w.answer.UpTo.Stores == stores.Digest()
}

// compares compares what the session has handled with its newest copy. What needs no such copy to say that mail waits says
// so also while the slice does not know it.
func (w *work) compares(ctx context.Context) (isReady bool, err error) {
	newest, isKnown := w.slice.Newest(w.of.Session)
	now := comparison{newest, w.stores, w.list}
	isAnswered := w.isAnswered()
	if !isKnown || !isAnswered || !w.known.isComparedWith(now) {
		doesWait, err := w.mailWaits(ctx, newest, isAnswered && newest > w.answer.UpTo.Copy)
		if doesWait {
			w.waits()
			return true, err
		}
		if !isKnown || err != nil {
			return isKnown, err
		}
	}
	if !isAnswered && !w.hasSpoken {
		return true, nil
	}
	w.next.compared = &now
	if !isAnswered {
		w.verdict = &native.Answer{ID: w.id, State: native.AnswerStateNone, UpTo: &native.MailCopy{Copy: newest, Stores: w.stores.Digest()}}
	}
	return true, nil
}

func (w *work) isListed() bool {
	return w.list.IsStated && w.list.Owner == w.of.Owner && w.list.Log == w.stores.Log
}

func (w *work) waits() {
	since := w.now()
	if w.hasWaited() {
		since = w.known.waitsSince
	}
	w.verdict = &native.Answer{ID: w.id, State: native.AnswerStateWaits, Since: since}
}

func (w *work) mailWaits(ctx context.Context, newest uint64, isNew bool) (bool, error) {
	doesWait, noRecord := w.recordSaysWaits(ctx, newest)
	if doesWait || noRecord != nil && isNew {
		return true, noRecord
	}
	isServed, noMoves := w.records.IsServedByListener(ctx, w.of.Session)
	if errors.Is(noMoves, bus.ErrUnreadableSubject) {
		return true, noRecord
	}
	return isServed || noMoves != nil && isNew, errors.Join(noRecord, noMoves)
}

func (w *work) recordSaysWaits(ctx context.Context, newest uint64) (bool, error) {
	record, err := w.records.Record(ctx, w.of.Session)
	switch {
	case errors.Is(err, bus.ErrUnreadableSubject):
		return true, nil
	case err != nil:
		return false, err
	case record.IsMissing || record.IsUnfinished || record.Store != w.stores.Records:
		return true, nil
	}
	if marks.Waits(marks.Copy{}, record.Place, marks.Copy{Mailbox: w.stores.Mailbox}) {
		return true, nil
	}
	if newest <= record.Place.Number {
		return false, nil
	}
	firstHeld, err := w.slice.FirstHeld(ctx)
	if err != nil {
		return false, err
	}
	return marks.Waits(marks.Copy{Number: newest, Mailbox: w.stores.Mailbox}, record.Place, firstHeld), nil
}

func (w *work) writes(ctx context.Context) error {
	if w.verdict == nil || w.slice.Stores() != w.stores {
		return nil
	}
	data, err := native.EncodeAnswer(*w.verdict)
	if err != nil {
		return err
	}
	if err := w.slice.Write(ctx, w.mailKey, data, w.stored.Revision); err != nil {
		return err
	}
	w.answer = *w.verdict
	return nil
}

func (w *work) gone(ctx context.Context) error {
	left := w.noAnswer
	if left == nil && w.stored.Data != nil {
		left = w.slice.Write(ctx, w.mailKey, nil, w.stored.Revision)
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	known := w.sessions[w.of.Session][w.of.Owner]
	switch {
	case known == nil:
	case left != nil || known.asks != w.known.asks:
		*known = mark{asks: known.asks, asked: w.known.asked}
	default:
		delete(w.waiting, w.of)
		delete(w.sessions[w.of.Session], w.of.Owner)
		if len(w.sessions[w.of.Session]) == 0 {
			delete(w.sessions, w.of.Session)
		}
	}
	return left
}

func (w *work) keeps(isDone bool) {
	w.stays(isDone)
	if !isDone && w.isReady(w.of, w.next) {
		w.waitsNoLonger(w.of)
	}
}

func (w *work) stays(isDone bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	known := w.sessions[w.of.Session][w.of.Owner]
	if known == nil {
		return
	}
	w.next.asks = known.asks
	*known = w.next
	if isDone {
		delete(w.waiting, w.of)
	} else {
		w.waiting[w.of] = w.busy[w.of]
	}
}
