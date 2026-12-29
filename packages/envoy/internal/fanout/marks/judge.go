package marks

import (
	"cmp"
	"context"
	"errors"
	"fmt"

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
	isLost       bool
	isSpoiled    bool
	isOver       bool
	verdict      *native.Answer
	isDone       bool
	reading      markstore.Reading
	id           string
	hasSpoken    bool
	isUnreadable bool
	isStale      bool
	stores       Stores
	list         List
}

// ErrUndecodable is wrapped by what Run tells of a stored answer that this release cannot decode, at each reading of it and
// before it is replaced or removed. The slice counts it (bus.JetStreamAPI.CountUnreadable), since the read itself has found a
// value.
var ErrUndecodable = fmt.Errorf("its answer is none that this release knows: %w", bus.ErrUnreadableSubject)

var errUnreadable = fmt.Errorf("its value: %w", bus.ErrUnreadableSubject)

// outcome is what came of the work on one mark. unreadable tells of a mark that nobody can read, and is not tried again for
// that.
type outcome struct {
	isUnread, owesWake, isStale bool
	unreadable, err             error
}

func (m *Marks) settle(ctx context.Context, of Name, as class, tells func(error)) outcome {
	by := m.calls[as]
	w := work{Marks: m, slice: by.slice, records: by.records, store: by.store, of: of}
	isUnread, err := w.settles(ctx, tells)
	done := outcome{isUnread: isUnread, owesWake: w.owesWake(as), isStale: w.isStale, err: err}
	if w.isUnreadable {
		done.unreadable = errUnreadable
	}
	return done
}

// owesWake reports whether the owner may still have to hear that mail waits: that was not written, or, for work that a
// copy has asked for, not judged. Once it is written, whatever else has failed comes after each wake that is owed. Where nobody
// could read the answer just now, the one that the slice knows says whether it is written, unless the servers have lost it.
func (w *work) owesWake(as class) bool {
	if w.isDone {
		return false
	}
	answer, isLost := w.answer, w.isLost
	if w.noAnswer != nil && !w.isOver {
		answer, isLost = w.known.answer.Answer, w.known.answer.isLost
	}
	if answer.State == native.AnswerStateWaits {
		return isLost
	}
	return w.verdict != nil && w.verdict.State == native.AnswerStateWaits || as == wake
}

func (w *work) settles(ctx context.Context, tells func(error)) (isUnread bool, err error) {
	var isSilent, isKnown bool
	if w.known, isSilent, isKnown = w.snapshot(w.of); !isKnown {
		return false, nil
	}
	w.stores, w.next = w.slice.Stores(), w.known
	w.next.compared, w.next.hasPassed, w.next.isHeldBack = nil, true, false
	w.noAnswer = w.readsAnswer(ctx, tells)
	if !isSilent {
		w.reading, err = w.store.Read(ctx, w.of.Owner, w.of.Session)
	}
	if isSilent || err != nil {
		w.leavesEnded()
		w.isAbout(cmp.Or(w.answer.ID, w.known.id))
		err = errors.Join(err, w.judges(ctx))
		return isSilent && err == nil, err
	}
	w.next.isHeldBack = w.reading.IsOwnerGone()
	standing, mark := w.reading.Judge(w.owners)
	isMissing := w.reading.Mark.Data == nil && !w.reading.Mark.IsUnreadable
	switch {
	case standing == marks.Ended:
		w.notesEnd(mark.ID)
	case standing == marks.Stands && mark.ID == w.next.answer.endedID:
		w.next.answer.endedID = ""
	}
	w.leavesEnded()
	switch w.next.stands = standing == marks.Stands; {
	case w.next.stands:
		w.hasSpoken, w.next.at = true, mark.At
		w.isAbout(cmp.Or(w.answer.ID, mark.ID))
	case w.noAnswer != nil:
		w.isAbout(cmp.Or(w.answer.ID, w.known.id))
	default:
		w.isAbout(w.answer.ID)
	}
	w.next.isMissing = isMissing && w.id == ""
	switch {
	case standing == marks.Unknown && !isMissing:
		w.isUnreadable = true
	case !w.next.stands && w.id != "" && w.reading.Ends(w.id), w.id == "" && (standing != marks.Unknown || w.isOver):
		return false, w.gone(ctx)
	}
	return false, w.judges(ctx)
}

// leavesEnded leaves an answer aside whose mark has ended, and which could not be removed yet. The servers can have lost
// that end since, and then the mark stands again under its answer.
func (w *work) leavesEnded() {
	if w.isOver = w.next.answer.hasEnded(); w.isOver {
		w.answer, w.isLost = native.Answer{}, false
	}
}

// notesEnd keeps that the mark with id has ended, unless the answer is known to be about another one.
func (w *work) notesEnd(id string) {
	if w.next.answer.ID == "" || w.next.answer.ID == id {
		w.next.answer.endedID = id
	}
}

// isAbout takes id as the mark that the work is about. That is the one that the answer names for as long as there is one,
// whatever the store of marks holds, and else the mark that stands.
func (w *work) isAbout(id string) {
	if w.id = id; w.known.id != id {
		w.next.waitsFor, w.next.foundIn = Position{}, w.stores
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

// readsAnswer reads what the bucket holds. The answer that the slice knows of takes its place where the read fails, and
// where the servers have lost it: only an end of its mark says that it goes, and then a slice removes it under a higher
// number. A wait stays one until then, with its first time, whatever a former owner of the slice or a later release has
// written over it.
//
// A value that cannot be decoded and carries an id is an answer to that mark, which a later release has written. One that
// carries none can have said that mail waits, so no mark is answered "nothing waits" in its place.
func (w *work) readsAnswer(ctx context.Context, tells func(error)) (err error) {
	was := w.known.answer
	if w.mailKey, err = native.MailKey(w.of.Owner, w.of.Session); err == nil {
		w.stored, err = w.slice.Stored(ctx, w.mailKey)
	}
	if err != nil {
		return err
	}
	switch answer, noAnswer := marks.DecodeAnswer(native.MarkKindMail, w.stored.Data); {
	case noAnswer == nil:
		w.answer = answer
	case w.stored.Data != nil:
		tells(ErrUndecodable)
		w.answer.ID, w.isSpoiled = marks.AnsweredMark(native.MarkKindMail, w.stored.Data)
		w.isSpoiled = w.isSpoiled && w.answer.ID == ""
	}
	if w.stored.Data == nil && w.stored.Revision >= was.revision && w.known.id == was.ID {
		w.known.id = ""
	}
	if was.ID != "" {
		isLater := was.State == native.AnswerStateWaits && w.answer.ID == was.ID && (w.answer.State != was.State || was.Since.Before(w.answer.Since))
		if w.stored.Revision < was.revision || w.isSpoiled || isLater {
			w.answer, w.isLost = was.Answer, true
		}
	}
	w.keepsAnswer()
	return nil
}

// keepsAnswer keeps what the bucket has shown.
func (w *work) keepsAnswer() {
	was, revision := w.known.answer, max(w.known.answer.revision, w.stored.Revision)
	switch w.answer.ID {
	case "":
		w.next.answer = kept{}
	case was.ID:
		w.next.answer.Answer, w.next.answer.revision = w.answer, revision
	default:
		w.next.answer = kept{Answer: w.answer, revision: revision, stores: w.stores}
		if w.answer.ID == w.known.id {
			w.next.answer.stores = w.known.foundIn
		}
		if w.answer.ID == was.endedID {
			w.next.answer.endedID = was.endedID
		}
	}
	w.next.answer.isLost = w.isLost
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
	w.isDone = isReady && notJudged == nil && notWritten == nil && !w.isStale
	w.keeps(isReady || w.noAnswer != nil || noEnd != nil)
	return errors.Join(w.noAnswer, noEnd, notEnded, notJudged, notWritten)
}

// isForeign reports whether the answer is one of a later release: only its id is known.
func (w *work) isForeign() bool { return w.answer.ID != "" && w.answer.State == "" }

func (w *work) isAnswered() bool { return w.id != "" && w.answer.ID == w.id }

func (w *work) passes(ctx context.Context) (err error) {
	if w.noAnswer != nil || w.id == "" || w.isAnswered() {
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
	if _, err = w.store.End(ctx, w.reading, reason, w.now()); err != nil {
		return false, err
	}
	_, ended := w.reading.Judge(w.owners)
	w.notesEnd(ended.ID)
	return true, nil
}

func (w *work) judge(ctx context.Context) (isReady bool, err error) {
	isAnswered := w.isAnswered()
	switch {
	case w.id == "", isAnswered && w.answer.State == native.AnswerStateRefused && !w.hasSpoken, w.isSpoiled && !isAnswered && !w.hasSpoken:
	case w.hasSpoken && w.list.IsStated && w.list.Owner != w.of.Owner && w.list.Log == w.stores.Log:
		if !isAnswered || w.isLost || w.answer.State != native.AnswerStateRefused && !w.isForeign() {
			w.verdict = &native.Answer{ID: w.id, State: native.AnswerStateRefused, Reason: native.AnswerRefusalNotOwner}
		}
	case isAnswered && w.answer.State == native.AnswerStateWaits:
	case w.waitsAnyway():
		w.waits()
	default:
		if isReady, err = w.compares(ctx); !isReady || err != nil {
			return isReady, err
		}
	}
	if w.verdict == nil && w.isLost && (w.answer.State != native.AnswerStateNone || w.mayFreeze()) {
		w.verdict = &w.answer
	}
	w.next.asked = w.known.asks
	return true, err
}

// waitsAnyway reports whether mail has to count as waiting whatever the numbers of the copies say.
func (w *work) waitsAnyway() bool {
	switch {
	case w.isUnreadable, w.isSpoiled, !w.isListed():
		return true
	case w.isForeign():
		return w.isLost || w.next.answer.stores != w.stores
	default:
		return w.isAnswered() && !w.isNoneIn(w.stores)
	}
}

func (w *work) isNoneIn(stores Stores) bool {
	return w.answer.State == native.AnswerStateNone && w.answer.UpTo.Stores == stores.Digest()
}

// compares compares what the session has handled with its newest copy. What needs no such copy to say that mail waits
// says so also while the slice does not know it.
func (w *work) compares(ctx context.Context) (isReady bool, err error) {
	newest, isKnown := w.slice.Newest(w.of.Session)
	now := comparison{newest, w.stores, w.list}
	isAnswered := w.isAnswered()
	if !isKnown || !isAnswered || !w.known.isComparedWith(now) {
		doesWait, err := w.mailWaits(ctx, newest, isKnown, isAnswered && (w.isForeign() || newest > w.answer.UpTo.Copy))
		if doesWait {
			w.waits()
			return true, err
		}
		if !isKnown || err != nil {
			return isKnown, err
		}
	}
	if w.isForeign() || !isAnswered && !w.mayFreeze() {
		return true, nil
	}
	w.next.compared = &now
	if !isAnswered {
		w.verdict = &native.Answer{ID: w.id, State: native.AnswerStateNone, UpTo: &native.MailCopy{Copy: newest, Stores: w.stores.Digest()}}
	}
	return true, nil
}

// mayFreeze reports whether "nothing waits" may be written, on which the owner can freeze the agent. It may not under an
// operator's word that the owner is gone: that word takes the answers away once the servers lose the mark, and an owner
// that has come back may not have seen it yet.
func (w *work) mayFreeze() bool {
	return !w.next.isHeldBack && w.reading.Store != "" && (w.hasSpoken || w.isLost)
}

func (w *work) isListed() bool {
	return w.list.IsStated && w.list.Owner == w.of.Owner && w.list.Log == w.stores.Log
}

func (w *work) waits() {
	w.verdict = &native.Answer{ID: w.id, State: native.AnswerStateWaits, Since: w.now()}
}

// mailWaits reports whether a reason to wake is known. Two calls can each give one, and a call that hangs holds back no
// reason that the other one gives.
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
	isServed := func(ctx context.Context) (bool, error) {
		isServed, err := w.records.IsServedByListener(ctx, w.of.Session)
		if errors.Is(err, bus.ErrUnreadableSubject) {
			return true, nil
		}
		return isServed || err != nil && isNew, err
	}
	isHeld := func(ctx context.Context) (bool, error) {
		firstHeld, err := w.slice.FirstHeld(ctx)
		if err != nil {
			return isNew, err
		}
		return marks.Waits(marks.Copy{Number: newest, Mailbox: w.stores.Mailbox}, record.Place, firstHeld), nil
	}
	reasons := []func(context.Context) (bool, error){isServed}
	if noRecord == nil && isKnown && newest > record.Place.Number {
		reasons = append(reasons, isHeld)
	}
	doesWait, err := anyOf(ctx, reasons...)
	return doesWait, errors.Join(noRecord, err)
}

// anyOf asks for all reasons at once, and ends the other calls once one says yes. The error is that of each call that has
// failed by itself.
func anyOf(ctx context.Context, reasons ...func(context.Context) (bool, error)) (isAny bool, err error) {
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	type result struct {
		is  bool
		err error
	}
	results := make(chan result, len(reasons))
	for _, reason := range reasons {
		go func() {
			is, err := reason(ctx)
			results <- result{is, err}
		}()
	}
	for range reasons {
		found := <-results
		if !isAny || !errors.Is(found.err, context.Canceled) {
			err = errors.Join(err, found.err)
		}
		if found.is {
			isAny = true
			stop()
		}
	}
	return isAny, err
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
	w.answer, w.isLost, w.isSpoiled, w.verdict = *w.verdict, false, false, nil
	w.next.answer = kept{Answer: w.answer, revision: w.stored.Revision + 1, stores: w.stores}
	return nil
}

// gone removes the answer. Where that fails, an end that names its mark stays true. The end of a list holds in its log
// alone, and an operator's word in its store, so until then the slice goes on to know the answer.
func (w *work) gone(ctx context.Context) error {
	left := w.noAnswer
	w.isDone = true
	if left == nil && w.stored.Data != nil {
		left = w.slice.Write(ctx, w.mailKey, nil, w.stored.Revision)
	}
	if left == nil {
		w.answer, w.isSpoiled, w.next.answer = native.Answer{}, false, kept{}
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	known := w.sessions[w.of.Session][w.of.Owner]
	switch {
	case known == nil:
	case left != nil || known.asks != w.known.asks:
		*known = mark{asks: known.asks, asked: w.known.asked, answer: w.next.answer}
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
