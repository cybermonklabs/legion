package marks

import (
	"bytes"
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
	triesAgainEvery = time.Second
	workers         = 8
)

// Run works on each mark that is due until ctx ends, on up to 8 of them side by side. One that failed is tried again
// within a second. failed is told of each failure, from several goroutines.
func (m *Marks) Run(ctx context.Context, failed func(error)) {
	var all sync.WaitGroup
	for range workers {
		all.Go(func() { m.works(ctx, failed) })
	}
	again := time.NewTicker(triesAgainEvery)
	defer again.Stop()
	for ctx.Err() == nil {
		select {
		case <-ctx.Done():
		case <-again.C:
			m.triesAgain()
		}
	}
	all.Wait()
}

// works is one worker. It lives as long as Run, so a call that hangs holds back its own mark and no other.
func (m *Marks) works(ctx context.Context, failed func(error)) {
	for ctx.Err() == nil {
		m.findsReady()
		of, isDue := m.next()
		if !isDue {
			select {
			case <-ctx.Done():
			case <-m.wake:
			}
			continue
		}
		isUnread, err := m.settle(ctx, of)
		m.finish(of, isUnread, err)
		if err != nil && ctx.Err() == nil {
			failed(fmt.Errorf("the mark of %s under %s: %w", of.Session, of.Owner, err))
		}
	}
}

func (m *Marks) triesAgain() {
	m.mu.Lock()
	defer m.mu.Unlock()
	for of := range m.failed {
		m.makeDue(of)
	}
	clear(m.failed)
}

// findsReady makes the marks due for which the slice has come far enough. Each waits no longer then, whatever comes of
// the work on it.
func (m *Marks) findsReady() {
	ready := m.takesWaiting()
	maps.DeleteFunc(ready, func(of Name, known mark) bool { return !m.isReady(of, known) })
	if len(ready) == 0 {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for of := range ready {
		delete(m.waiting, of)
		m.makeDue(of)
	}
}

func (m *Marks) takesWaiting() map[Name]mark {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.hasProgressed {
		return nil
	}
	m.hasProgressed = false
	waiting := make(map[Name]mark, len(m.waiting))
	for of := range m.waiting {
		waiting[of] = *m.sessions[of.Session][of.Owner]
	}
	return waiting
}

func (m *Marks) isReady(of Name, known mark) bool {
	if !known.hasPassed {
		return m.slice.Passed(of.Session, known.waitsFor)
	}
	_, isKnown := m.slice.Newest(of.Session)
	return isKnown
}

func (m *Marks) next() (Name, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.hasStarted {
		return Name{}, false
	}
	for _, from := range [...]map[Name]struct{}{m.woken, m.due} {
		for of := range from {
			if _, isBusy := m.busy[of]; isBusy {
				continue
			}
			delete(m.woken, of)
			delete(m.due, of)
			delete(m.failed, of)
			m.busy[of] = struct{}{}
			return of, true
		}
	}
	return Name{}, false
}

func (m *Marks) finish(of Name, isUnread bool, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.busy, of)
	switch {
	case isUnread:
		m.unread[of] = struct{}{}
	case err != nil:
		m.failed[of] = struct{}{}
	}
}

// settle works on one mark. isUnread is true where the store of marks said nothing about it.
func (m *Marks) settle(ctx context.Context, of Name) (isUnread bool, err error) {
	w := work{Marks: m, of: of}
	var isSilent, isKnown bool
	if w.known, isSilent, isKnown = m.snapshot(of); !isKnown {
		return false, nil
	}
	if w.mailKey, err = native.MailKey(of.Owner, of.Session); err != nil {
		return false, err
	}
	if w.projectsKey, err = native.ProjectsKey(of.Owner, of.Session); err != nil {
		return false, err
	}
	if w.stored, err = m.slice.Stored(ctx, w.mailKey); err != nil {
		return false, err
	}
	answer, err := native.DecodeAnswer(w.stored.Data)
	if err == nil && (answer.State != native.AnswerStateNone || answer.UpTo != nil) {
		w.answer = answer
	}
	if isSilent {
		err := w.silent(ctx)
		return err == nil, err
	}
	if w.reading, err = m.store.Read(ctx, of.Owner, of.Session); err != nil {
		failed := w.silent(ctx)
		return failed == nil, errors.Join(err, failed)
	}
	standing, mark := w.reading.Judge(nil)
	switch standing {
	case marks.Stands:
		return false, w.stands(ctx, mark, false)
	case marks.Unknown:
		return false, w.unknown(ctx)
	default:
		return false, w.gone(ctx)
	}
}

func (m *Marks) snapshot(of Name) (known mark, isSilent, isKnown bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if known := m.sessions[of.Session][of.Owner]; known != nil {
		return *known, m.isSilent, true
	}
	return mark{}, false, false
}

type work struct {
	*Marks
	of                   Name
	known                mark
	mailKey, projectsKey string
	stored               markstore.Value
	answer               native.Answer
	reading              markstore.Reading
}

func (w *work) gone(ctx context.Context) error {
	if err := w.writesProjects(ctx, "", nil); err != nil {
		return err
	}
	if w.stored.Data != nil {
		if err := w.slice.Write(ctx, w.mailKey, nil, w.stored.Revision); err != nil {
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

// unknown is for a mark that the server or this release cannot read: mail may wait under it.
func (w *work) unknown(ctx context.Context) error {
	if w.answer.State == native.AnswerStateNone {
		if err := w.writes(ctx, w.waits(w.answer.ID)); err != nil {
			return err
		}
	}
	w.keeps(mark{asked: w.known.asks, waitsSince: waitsSince(w.answer), shown: w.known.shown, isShown: w.known.isShown}, false)
	return nil
}

// silent judges the slice's own "nothing waits" as a mark that stands with its id. A new mark gets no answer before the
// store has spoken of it.
func (w *work) silent(ctx context.Context) error {
	if w.answer.State == native.AnswerStateNone {
		return w.stands(ctx, native.Mark{ID: w.answer.ID}, true)
	}
	next := w.known
	next.waitsSince, next.compared = waitsSince(w.answer), nil
	w.keeps(next, false)
	return nil
}

// stands judges a mark that stands, and writes what has changed. In silence it writes that mail waits and nothing else.
func (w *work) stands(ctx context.Context, standing native.Mark, isSilent bool) error {
	next := w.known
	next.compared, next.hasPassed = nil, true
	if !isSilent {
		next.stands, next.at = true, standing.At
	}
	isAnswered := w.answer.ID == standing.ID
	stores := w.slice.Stores()
	if !isAnswered {
		var err error
		if next.waitsFor, err = w.endFor(ctx, standing.ID, stores); err != nil {
			return err
		}
		next.waitsID, next.hasPassed = standing.ID, w.slice.Passed(w.of.Session, next.waitsFor)
	}
	list := w.slice.List(w.of.Session)
	if list.IsEnded {
		last, isEnd, err := w.endOfList(ctx)
		switch {
		case err != nil:
			return err
		case isEnd && isSilent:
			w.keeps(next, false)
			return nil
		case isEnd:
			return w.ends(ctx, last)
		}
	}
	var verdict *native.Answer
	isReady := next.hasPassed
	if isReady {
		var err error
		if verdict, isReady, err = w.judge(ctx, standing.ID, isAnswered, stores, list, &next); err != nil {
			return err
		}
	}
	if isReady {
		next.asked = w.known.asks
		if !isSilent {
			if err := w.shows(ctx, standing.ID, stores, list, &next); err != nil {
				return err
			}
		}
	}
	if verdict != nil && (!isSilent || verdict.State == native.AnswerStateWaits) {
		if err := w.writes(ctx, *verdict); err != nil {
			return err
		}
		isAnswered = true
	}
	next.waitsSince = time.Time{}
	if isAnswered {
		next.waitsSince = waitsSince(w.answer)
	}
	w.keeps(next, !isReady)
	return nil
}

// endOfList asks the log whether the session's list has ended. An end counts in the log in which it was written alone:
// after a restore under another identity the last entry can be the end of an earlier agent.
func (w *work) endOfList(ctx context.Context) (last List, isEnd bool, err error) {
	if last, err = w.slice.LastOfList(ctx, w.of.Session); err != nil || !last.IsEnded {
		return List{}, false, err
	}
	end, err := w.slice.LogEnd(ctx)
	return last, err == nil && end.Log == last.Log, err
}

func (w *work) ends(ctx context.Context, last List) error {
	reason := native.MarkEndSession
	if last.IsMove {
		reason = native.MarkEndMoved
	}
	if _, err := w.store.End(ctx, w.reading, reason, w.now()); err != nil {
		return err
	}
	return w.gone(ctx)
}

// endFor is the end of the log for the mark id, which is asked for once.
func (w *work) endFor(ctx context.Context, id string, stores Stores) (Position, error) {
	if w.known.waitsID == id && w.known.waitsFor.Log == stores.Log {
		return w.known.waitsFor, nil
	}
	return w.slice.LogEnd(ctx)
}

// judge returns the answer that has to be written, nil where the stored one stays. isReady is false while the slice does
// not know the newest copy.
func (w *work) judge(ctx context.Context, id string, isAnswered bool, stores Stores, list List, next *mark) (answer *native.Answer, isReady bool, err error) {
	isRefused := list.IsStated && list.Owner != w.of.Owner
	waits, refused := w.waits(id), native.Answer{ID: id, State: native.AnswerStateRefused, Reason: native.AnswerRefusalNotOwner}
	switch {
	case isRefused && !(isAnswered && w.answer.State == native.AnswerStateRefused):
		return &refused, true, nil
	case isAnswered && w.answer.State != native.AnswerStateNone:
		return nil, true, nil
	case !list.IsStated || list.Log != stores.Log || isAnswered && w.answer.UpTo.Stores != stores.Digest():
		return &waits, true, nil
	}
	newest, isKnown := w.slice.Newest(w.of.Session)
	if !isKnown {
		return nil, false, nil
	}
	compared := comparison{newest, stores, list}
	if !isAnswered || w.known.asked != w.known.asks || !w.known.isComparedWith(compared) {
		doesWait, err := w.mailWaits(ctx, newest, stores)
		if err != nil {
			return nil, false, err
		}
		if doesWait {
			return &waits, true, nil
		}
	}
	next.compared = &compared
	if isAnswered {
		return nil, true, nil
	}
	return &native.Answer{ID: id, State: native.AnswerStateNone, UpTo: &native.MailCopy{Copy: newest, Stores: stores.Digest()}}, true, nil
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

func (w *work) waits(id string) native.Answer {
	return native.Answer{ID: id, State: native.AnswerStateWaits, Since: w.now()}
}

func waitsSince(answer native.Answer) time.Time {
	if answer.State == native.AnswerStateWaits {
		return answer.Since
	}
	return time.Time{}
}

func (w *work) writes(ctx context.Context, answer native.Answer) error {
	data, err := native.EncodeAnswer(answer)
	if err != nil {
		return err
	}
	if err := w.slice.Write(ctx, w.mailKey, data, w.stored.Revision); err != nil {
		return err
	}
	w.answer = answer
	return nil
}

// shows stores the projects of the session's list beside the mark, where they are not stored yet. A mark under another
// owner than the list's has none, and neither has one whose list was stated in a log that is lost: whether those
// projects still hold is not known.
func (w *work) shows(ctx context.Context, id string, stores Stores, list List, next *mark) error {
	var data []byte
	if list.IsStated && list.Owner == w.of.Owner && list.Log == stores.Log {
		var err error
		if data, err = native.EncodeProjects(native.Projects{ID: id, Projects: list.Projects}); err != nil {
			return err
		}
	}
	if next.isShown && bytes.Equal(next.shown, data) {
		return nil
	}
	if err := w.writesProjects(ctx, id, data); err != nil {
		return err
	}
	next.shown, next.isShown = data, true
	return nil
}

// writesProjects stores data under the projects' key, or removes the key where data is nil. The mark is read again
// first: the projects of a newer mark, which another owner of the slice has written since, stay. id is the mark that
// the projects are of, empty where none stands.
func (w *work) writesProjects(ctx context.Context, id string, data []byte) error {
	stored, err := w.slice.Stored(ctx, w.projectsKey)
	if err != nil || bytes.Equal(stored.Data, data) {
		return err
	}
	reading, err := w.store.Read(ctx, w.of.Owner, w.of.Session)
	if err != nil {
		return err
	}
	standing, mark := reading.Judge(nil)
	if id == "" && standing.Counts() || id != "" && (standing != marks.Stands || mark.ID != id) {
		return fmt.Errorf("the mark is another one: %w", ErrChanged)
	}
	return w.slice.Write(ctx, w.projectsKey, data, stored.Revision)
}

// keeps stores what the work has found. A mark that waits for the slice was judged before it waits, so what the slice
// has read in between counts too.
func (w *work) keeps(next mark, waits bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	known := w.sessions[w.of.Session][w.of.Owner]
	if known == nil {
		return
	}
	next.asks = known.asks
	*known = next
	_, isWaiting := w.waiting[w.of]
	switch {
	case !waits:
		delete(w.waiting, w.of)
	case !isWaiting:
		w.waiting[w.of] = struct{}{}
		w.progresses()
	}
}
