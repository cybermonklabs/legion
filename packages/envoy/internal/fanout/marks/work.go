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
		return false, w.stands(ctx, mark)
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

// work is the work on one mark. next is what will be known of it.
type work struct {
	*Marks
	of                   Name
	known, next          mark
	mailKey, projectsKey string
	stored               markstore.Value
	answer               native.Answer
	reading              markstore.Reading
	stores               Stores
	list                 List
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
	w.next = mark{asked: w.known.asks, waitsSince: waitsSince(w.answer), shown: w.known.shown, isShown: w.known.isShown}
	w.keeps(false)
	return nil
}

// silent judges the slice's own "nothing waits" as a mark that stands with its id. A new mark gets no answer before the
// store has spoken of it.
func (w *work) silent(ctx context.Context) error {
	w.begins()
	if w.answer.State != native.AnswerStateNone {
		return w.concludes(ctx, nil)
	}
	w.list = w.slice.List(w.of.Session)
	if w.list.IsEnded {
		if _, isEnd, err := w.endOfList(ctx); isEnd || err != nil {
			return err
		}
	}
	verdict, isReady, err := w.judge(ctx, w.answer.ID, true)
	switch {
	case err != nil:
		return err
	case !isReady:
		w.keeps(true)
		return nil
	case verdict != nil && verdict.State != native.AnswerStateWaits:
		verdict = nil
	}
	return w.concludes(ctx, verdict)
}

// stands judges a mark that stands, and writes what has changed. A mark without an answer waits until the slice has
// passed the end of the log, and only then counts what the slice knows of its session.
func (w *work) stands(ctx context.Context, standing native.Mark) error {
	w.begins()
	w.next.stands, w.next.at = true, standing.At
	isAnswered := w.answer.ID == standing.ID
	if !isAnswered {
		var err error
		if w.next.waitsFor, err = w.endFor(ctx, standing.ID); err != nil {
			return err
		}
		w.next.waitsID, w.next.hasPassed = standing.ID, w.slice.Passed(w.of.Session, w.next.waitsFor)
	}
	w.list = w.slice.List(w.of.Session)
	if w.list.IsEnded {
		last, isEnd, err := w.endOfList(ctx)
		if err != nil {
			return err
		}
		if isEnd {
			return w.ends(ctx, last)
		}
	}
	if !w.next.hasPassed {
		w.keeps(true)
		return nil
	}
	verdict, isReady, err := w.judge(ctx, standing.ID, isAnswered)
	if err != nil {
		return err
	}
	if !isReady {
		w.keeps(true)
		return nil
	}
	if err := w.shows(ctx, standing.ID); err != nil {
		return err
	}
	return w.concludes(ctx, verdict)
}

func (w *work) begins() {
	w.stores = w.slice.Stores()
	w.next = w.known
	w.next.waitsSince, w.next.compared, w.next.hasPassed = time.Time{}, nil, true
}

// concludes writes verdict, where there is one, and keeps that every question about the mark is answered.
func (w *work) concludes(ctx context.Context, verdict *native.Answer) error {
	if verdict != nil {
		if err := w.writes(ctx, *verdict); err != nil {
			return err
		}
	}
	w.next.asked, w.next.waitsSince = w.known.asks, waitsSince(w.answer)
	w.keeps(false)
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
func (w *work) endFor(ctx context.Context, id string) (Position, error) {
	if w.known.waitsID == id && w.known.waitsFor.Log == w.stores.Log {
		return w.known.waitsFor, nil
	}
	return w.slice.LogEnd(ctx)
}

// judge returns the answer that has to be written, nil where the stored one stays. isReady is false while the slice does
// not know the newest copy.
func (w *work) judge(ctx context.Context, id string, isAnswered bool) (answer *native.Answer, isReady bool, err error) {
	waits, digest := w.waits(id), w.stores.Digest()
	switch {
	case w.list.IsStated && w.list.Owner != w.of.Owner:
		if isAnswered && w.answer.State == native.AnswerStateRefused {
			return nil, true, nil
		}
		return &native.Answer{ID: id, State: native.AnswerStateRefused, Reason: native.AnswerRefusalNotOwner}, true, nil
	case isAnswered && w.answer.State != native.AnswerStateNone:
		return nil, true, nil
	case !w.list.IsStated || w.list.Log != w.stores.Log || isAnswered && w.answer.UpTo.Stores != digest:
		return &waits, true, nil
	}
	newest, isKnown := w.slice.Newest(w.of.Session)
	if !isKnown {
		return nil, false, nil
	}
	compared := comparison{newest, w.stores, w.list}
	if !isAnswered || w.known.asked != w.known.asks || !w.known.isComparedWith(compared) {
		if doesWait, err := w.mailWaits(ctx, newest); err != nil {
			return nil, false, err
		} else if doesWait {
			return &waits, true, nil
		}
	}
	w.next.compared = &compared
	if isAnswered {
		return nil, true, nil
	}
	return &native.Answer{ID: id, State: native.AnswerStateNone, UpTo: &native.MailCopy{Copy: newest, Stores: digest}}, true, nil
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
func (w *work) shows(ctx context.Context, id string) error {
	var data []byte
	if w.list.IsStated && w.list.Owner == w.of.Owner && w.list.Log == w.stores.Log {
		var err error
		if data, err = native.EncodeProjects(native.Projects{ID: id, Projects: w.list.Projects}); err != nil {
			return err
		}
	}
	if w.known.isShown && bytes.Equal(w.known.shown, data) {
		return nil
	}
	if err := w.writesProjects(ctx, id, data); err != nil {
		return err
	}
	w.next.shown, w.next.isShown = data, true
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

// keeps stores what the work has found. waits says that the mark waits for the slice: it was judged before that is known
// here, so what the slice has read in between counts too.
func (w *work) keeps(waits bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	known := w.sessions[w.of.Session][w.of.Owner]
	if known == nil {
		return
	}
	w.next.asks = known.asks
	*known = w.next
	_, isWaiting := w.waiting[w.of]
	switch {
	case !waits:
		delete(w.waiting, w.of)
	case !isWaiting:
		w.waiting[w.of] = struct{}{}
		w.progresses()
	}
}
