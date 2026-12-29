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
	isStale      bool
	stores       Stores
	list         List
}

var errUnreadable = fmt.Errorf("its value: %w", bus.ErrUnreadableSubject)

type outcome struct {
	isUnread, owesWake, isUnreadable, isStale bool
	err                                       error
}

func (m *Marks) settle(ctx context.Context, of Name, as class) outcome {
	by := m.calls[as]
	w := work{Marks: m, slice: by.slice, records: by.records, store: by.store, of: of}
	isUnread, err := w.settles(ctx)
	return outcome{isUnread: isUnread, owesWake: w.owesWake(as), isUnreadable: w.isUnreadable, isStale: w.isStale, err: err}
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
	if isSilent {
		w.counts(cmp.Or(w.answer.ID, w.known.id))
		err := w.judges(ctx)
		return err == nil, err
	}
	if w.reading, err = w.store.Read(ctx, w.of.Owner, w.of.Session); err != nil {
		w.counts(cmp.Or(w.answer.ID, w.known.id))
		return false, errors.Join(err, w.judges(ctx))
	}
	standing, mark := w.reading.Judge(w.owners)
	isMissing := w.reading.Mark.Data == nil && !w.reading.Mark.IsUnreadable
	switch w.next.stands = standing == marks.Stands; {
	case w.next.stands:
		w.hasSpoken, w.next.at = true, mark.At
		w.counts(cmp.Or(w.answer.ID, mark.ID))
	case w.noAnswer != nil:
		w.counts(w.known.id)
	default:
		w.counts(cmp.Or(w.answer.ID, w.known.waitsID))
	}
	w.next.isMissing = isMissing && w.id == ""
	switch {
	case standing == marks.Unknown && !isMissing:
		w.isUnreadable = true
	case !w.next.stands && w.id != "" && w.reading.Ends(w.id), w.id == "" && standing != marks.Unknown:
		return false, w.gone(ctx)
	}
	return false, w.judges(ctx)
}

// counts takes id as the mark that the answer is about. That is the one that the stored answer names for as long as there is
// one, whatever the store of marks holds. Without one, it is the mark that stands, or one that was answered "mail waits":
// servers can lose that answer.
func (w *work) counts(id string) {
	if w.id = id; w.known.id != id {
		w.next.waitsFor = Position{}
	}
	w.next.id = id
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
	if err == nil && answer.ID != w.known.endedID && (answer.State != native.AnswerStateNone || answer.UpTo != nil) {
		w.answer = answer
	}
	return nil
}

func (w *work) judges(ctx context.Context) error {
	if w.answer.State == native.AnswerStateWaits {
		w.next.waitsSince = earlier(w.next.waitsSince, w.answer.Since)
	}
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
	if w.isAnswered() && w.answer.State == native.AnswerStateWaits {
		w.next.waitsID, w.next.waitsSince = w.id, earlier(w.next.waitsSince, w.answer.Since)
	}
}

// waitsNot says that nothing waits by what is known now, or that the mark keeps nothing.
func (w *work) waitsNot() { w.next.waitsID, w.next.waitsSince = "", time.Time{} }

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
	if w.reading.Store == "" || w.isUnreadable || !w.list.IsEnded {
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
	if !w.next.stands {
		return true, nil
	}
	reason := native.MarkEndSession
	if last.IsMove {
		reason = native.MarkEndMoved
	}
	_, err = w.store.End(ctx, w.reading, reason, w.now())
	return err == nil, err
}

func (w *work) judge(ctx context.Context) (isReady bool, err error) {
	isAnswered := w.isAnswered()
	switch {
	case w.id == "", isAnswered && w.answer.State == native.AnswerStateRefused && !w.hasSpoken && w.next.waitsSince.IsZero():
	case w.hasSpoken && w.list.IsStated && w.list.Owner != w.of.Owner && w.list.Log == w.stores.Log:
		w.waitsNot()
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
		doesWait, err := w.mailWaits(ctx, newest, isKnown, isAnswered && newest > w.answer.UpTo.Copy)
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
	w.waitsNot()
	if !isAnswered {
		w.verdict = &native.Answer{ID: w.id, State: native.AnswerStateNone, UpTo: &native.MailCopy{Copy: newest, Stores: w.stores.Digest()}}
	}
	return true, nil
}

func (w *work) isListed() bool {
	return w.list.IsStated && w.list.Owner == w.of.Owner && w.list.Log == w.stores.Log
}

func (w *work) waits() {
	since := w.next.waitsSince
	if since.IsZero() {
		since = w.now()
	}
	w.verdict = &native.Answer{ID: w.id, State: native.AnswerStateWaits, Since: since}
}

// mailWaits asks last for what only a comparison of numbers needs, so that a call that hangs there holds back no other
// reason to wake.
func (w *work) mailWaits(ctx context.Context, newest uint64, isKnown, isNew bool) (bool, error) {
	record, noRecord := w.records.Record(ctx, w.of.Session)
	switch {
	case errors.Is(noRecord, bus.ErrUnreadableSubject):
		return true, nil
	case noRecord != nil && isNew:
		return true, noRecord
	case noRecord == nil && (record.IsMissing || record.IsUnfinished || record.Store != w.stores.Records):
		return true, nil
	case noRecord == nil && marks.Waits(marks.Copy{}, record.Place, marks.Copy{Mailbox: w.stores.Mailbox}):
		return true, nil
	}
	isServed, noMoves := w.records.IsServedByListener(ctx, w.of.Session)
	if noMoves == nil && isServed || errors.Is(noMoves, bus.ErrUnreadableSubject) {
		return true, noRecord
	}
	failed := errors.Join(noRecord, noMoves)
	if noMoves != nil && isNew {
		return true, failed
	}
	if noRecord != nil || !isKnown || newest <= record.Place.Number {
		return false, failed
	}
	firstHeld, err := w.slice.FirstHeld(ctx)
	if err != nil {
		return isNew, errors.Join(failed, err)
	}
	return marks.Waits(marks.Copy{Number: newest, Mailbox: w.stores.Mailbox}, record.Place, firstHeld), failed
}

func (w *work) writes(ctx context.Context) error {
	if w.verdict == nil {
		return nil
	}
	if w.isStale = w.slice.Stores() != w.stores; w.isStale {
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
		if left != nil {
			known.endedID = w.id
		}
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
