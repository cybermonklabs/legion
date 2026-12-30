package marks_test

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"maps"
	"math/rand/v2"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/fanout/marks"
	"github.com/sjawhar/envoy/listenerwire/native"
	rules "github.com/sjawhar/envoy/marks"
	"github.com/sjawhar/envoy/marks/markstore"
)

var (
	worlds    = flag.Int("worlds", 200, "how many random orders TestRandomOrders tries")
	fromWorld = flag.Int("from-world", 0, "the first of them")
)

const (
	mailEntry     = "mail"
	listEntry     = "list"
	endEntry      = "end"
	handoverEntry = "handover"

	// How long a calm world takes for what an event tells, for what the comparison of each minute finds, and for what
	// only a new reading of each mark finds.
	untilHeard, untilCompared, untilReadAnew = 25 * time.Second, 70 * time.Second, 11 * time.Minute
)

var errNoAnswer = errors.New("a server gave no answer")

type entry struct {
	kind, session string
	list          marks.List
	copy          uint64
	isRead        bool
	hasAged       bool
}

func (e entry) isOfList() bool { return e.kind == listEntry || e.kind == endEntry }

// held is what the store of marks holds under the key of a mark: nothing where number is 0. isReused says that an entry that
// the servers have lost had the number before. A watch that has read that far never hears of this one, so its owner gives
// such a suspend up.
type held struct {
	mark     native.Mark
	number   uint64
	isReused bool
}

// sleeper is a session, and the truth about its last mark. held is what the store of marks holds instead, and before is
// what it held before that. ids are those of each mark of the present suspension.
type sleeper struct {
	place        uint64
	isUnfinished bool
	mark         native.Mark
	ids          []string
	held, before held
	setAt        int
	setIn        string
	// known is the last answer that each owner of the slice has read, or knows that it has written: a wait with its first
	// time under its mark, until the end of that mark.
	known map[*turn]knownAnswer
	// isLost says that something happened that only the comparison of each minute or a new reading of the mark finds. What
	// is left of a mark that has gone, only the list of answers finds. isUnreadable says that no server can read the mark
	// any more, of which no event tells.
	isLost, isUnreadable bool
	// isGone says that the servers have lost this mark, alone or with its store, and that its owner has not written it
	// again since. The agent goes on sleeping. wasAnswered says that the mark had its answer then.
	isGone, wasAnswered bool
	// isDisputed says that nobody can tell whether the slice was allowed to remove that answer. Whether the mark is owed one is then left
	// open, and nothing else.
	isDisputed bool
	// by is the owner of the slice that wrote the stored answer.
	by *turn
}

// knownAnswer is empty under a mark that has ended, and endedID is that mark for as long as an answer to it is stored. It
// counts again once the mark stands again, as where the servers have lost its end.
type knownAnswer struct {
	native.Answer
	revision uint64
	isStored bool
	endedID  string
	// wasEmpty says that the slice has found no answer since it knows of that end. It keeps nothing then, and an answer that comes
	// back is new to it.
	wasEmpty bool
	// first is the answer that said first that mail waits, for as long as the bucket has held one to its mark, also where the end
	// of that mark is known and the answer could not be removed. Once the slice finds none beside that end, it keeps nothing. A
	// refusal starts the agent, so the next wait is a new one.
	first native.Answer
}

// world is everything outside the package: the servers, the agents and their owner. acts decides what happens, and
// chance how long each call takes and which one fails.
type world struct {
	began        time.Time
	names        []string
	acts, chance *rand.Rand
	running      sync.WaitGroup
	watches      []*marks.Watch

	mu                  sync.Mutex
	stores              marks.Stores
	markStore, complete string
	log                 []entry
	copies, revision    uint64
	// entries is the last number of the store of marks, highest the highest one that it ever gave, and ids how many marks
	// and stores have got a name.
	entries, highest, ids uint64
	sleepers              map[string]*sleeper
	bucket, before        map[key]markstore.Value
	isCalm                bool
	isSilent, isHanging   bool
	// fails is a call that nobody answers, for as long as it is named here.
	fails           string
	turn            *turn
	history, broken []string
	// undecided is what nobody can judge: a write of the slice that its reads neither allow nor forbid, and the duty that it leaves open.
	// Every other check goes on, also of that session. An order with one of these is not clean, and broken only by something else.
	undecided []string
}

// turn is one owner of the slice, and what it remembers. A former one no longer reads the log.
type turn struct {
	*world
	marks   *marks.Marks
	stores  marks.Stores
	passed  int
	lists   map[string]int
	newest  map[string]uint64
	isKnown bool
	isOver  bool
	ends    func()
	// ended are the marks that the slice has read as ended, and not as standing since.
	ended map[string]bool
	// leaves holds the marks whose answers may go since the slice has read the end of their session's list, and then that the log is
	// still the one of that end. It counts for the work alone that has read it, which begins with the stored answer. That work asks
	// for the log in the moment in which it has the list. Others can ask then too, and nobody knows who asks: asksLog is what
	// all of those have heard.
	leaves  map[string]*listEnd
	asksLog *logReads
	// readings holds what the slice has read last of each mark.
	readings map[string]markstore.Reading
}

func (w *world) says(format string, args ...any) {
	w.history = append(w.history, fmt.Sprintf("%9.3fs ", time.Since(w.began).Seconds())+fmt.Sprintf(format, args...))
}

func (w *world) breaks(format string, args ...any) {
	w.broken = append(w.broken, fmt.Sprintf(format, args...))
	w.says("BROKEN: "+format, args...)
}

func (w *world) leavesOpen(format string, args ...any) {
	w.undecided = append(w.undecided, fmt.Sprintf(format, args...))
	w.says("UNDECIDED: "+format, args...)
}

func (w *world) isDown(call string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.fails == call {
		return errNoAnswer
	}
	return nil
}

func (w *world) takes() (before, after time.Duration, isLost bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	one := func() time.Duration {
		if !w.isCalm && w.chance.IntN(50) == 0 {
			return time.Duration(w.chance.IntN(8000)) * time.Millisecond
		}
		return time.Duration(w.chance.IntN(25)) * time.Millisecond
	}
	return one(), one(), !w.isCalm && w.chance.IntN(40) == 0
}

func sleeps(ctx context.Context, d time.Duration) error {
	select {
	case <-time.After(d):
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func reads[T any](ctx context.Context, w *world, read func() T) (T, error) {
	var none T
	before, after, isLost := w.takes()
	if err := sleeps(ctx, before); err != nil {
		return none, err
	}
	w.mu.Lock()
	value := read()
	w.mu.Unlock()
	if err := sleeps(ctx, after); err != nil {
		return none, err
	}
	if isLost {
		return none, errNoAnswer
	}
	return value, nil
}

// writes has land take effect also after ctx has ended, as a write does whose answer is lost.
func (w *world) writes(ctx context.Context, land func(isUnheard bool) error) error {
	before, after, isLost := w.takes()
	landed := make(chan error, 1)
	w.running.Go(func() {
		time.Sleep(before)
		w.mu.Lock()
		err := land(isLost || ctx.Err() != nil)
		w.mu.Unlock()
		time.Sleep(after)
		landed <- err
	})
	select {
	case err := <-landed:
		if err == nil && isLost {
			return errNoAnswer
		}
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (w *world) speaks(ctx context.Context) error {
	w.mu.Lock()
	isSilent := w.isSilent
	w.mu.Unlock()
	if !isSilent {
		return nil
	}
	if err := sleeps(ctx, 5*time.Second); err != nil {
		return err
	}
	return errNoAnswer
}

func (w *world) Read(ctx context.Context, owner, session string) (markstore.Reading, error) {
	if err := w.speaks(ctx); err != nil {
		return markstore.Reading{}, err
	}
	return reads(ctx, w, func() markstore.Reading {
		complete, err := native.EncodeComplete(native.Complete{Store: w.complete})
		if err != nil {
			panic(err)
		}
		reading := markstore.Reading{Owner: owner, Session: session, Store: w.markStore, Complete: markstore.Value{Data: complete, Revision: 1}}
		if s := w.sleepers[session]; s != nil && s.held.number > 0 {
			data, err := native.EncodeMark(s.held.mark)
			if err != nil {
				panic(err)
			}
			reading.Mark = markstore.Value{Data: data, Revision: s.held.number}
			if s.isUnreadable {
				reading.Mark = markstore.Value{IsUnreadable: true}
			}
		}
		return reading
	})
}

// Read is a reading by the slice, which knows from then on whether the mark has ended.
func (t *turn) Read(ctx context.Context, owner, session string) (markstore.Reading, error) {
	reading, err := t.world.Read(ctx, owner, session)
	if err != nil {
		return reading, err
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.readings[session] = reading
	if mark, noMark := native.DecodeMark(reading.Mark.Data); noMark == nil {
		t.sees(session, mark)
	}
	return reading, nil
}

// End is an end by the slice, which knows of it once the store has said so.
func (t *turn) End(ctx context.Context, at markstore.Reading, reason string, when time.Time) (uint64, error) {
	number, err := t.world.End(ctx, at, reason, when)
	if _, mark := at.Judge(nil); err == nil {
		t.mu.Lock()
		defer t.mu.Unlock()
		t.sees(at.Session, native.Mark{State: native.MarkStateEnded, ID: mark.ID})
	}
	return number, err
}

func (t *turn) sees(session string, mark native.Mark) {
	known := t.sleepers[session].known
	known[t] = known[t].sees(mark)
	switch mark.State {
	case native.MarkStateEnded:
		t.ended[mark.ID] = true
	case native.MarkStateStands:
		delete(t.ended, mark.ID)
	}
}

func (k knownAnswer) sees(mark native.Mark) knownAnswer {
	switch {
	case mark.State == native.MarkStateEnded && mark.ID == k.ID && !k.isStored:
		return knownAnswer{}
	case mark.State == native.MarkStateEnded && mark.ID == k.ID:
		return knownAnswer{revision: k.revision, isStored: true, endedID: mark.ID, first: k.first}
	case mark.State == native.MarkStateStands && mark.ID == k.endedID:
		k.endedID = ""
	}
	return k
}

func (w *world) Since(ctx context.Context, from markstore.Position) (markstore.News, error) {
	if err := w.speaks(ctx); err != nil {
		return markstore.News{}, err
	}
	return reads(ctx, w, func() markstore.News {
		news := markstore.News{IsWhole: from.Store != w.markStore || from.Number > w.entries, Next: markstore.Position{Store: w.markStore, Number: w.entries}}
		for _, session := range w.names {
			if number := w.sleepers[session].held.number; number > from.Number || news.IsWhole && number > 0 {
				news.Entries = append(news.Entries, markstore.Entry{Owner: owner, Session: session})
			}
		}
		return news
	})
}

func (w *world) End(ctx context.Context, at markstore.Reading, reason string, when time.Time) (uint64, error) {
	_, mark := at.Judge(nil)
	if err := errors.Join(w.speaks(ctx), w.isDown("end")); err != nil {
		return 0, err
	}
	var number uint64
	err := w.writes(ctx, func(bool) error {
		s := w.sleepers[at.Session]
		if s.held.number != at.Mark.Revision || at.Store != w.markStore {
			return markstore.ErrChanged
		}
		if at.Mark.Revision == 0 {
			w.breaks("a mark of %s is ended that was not read", at.Session)
		}
		if s.mark.ID == mark.ID && s.setIn == w.stores.Log && !w.endsAfter(at.Session, s.setAt) {
			w.breaks("the mark of %s, set at %d, is ended, and no end follows its list", at.Session, s.setAt)
		}
		if stands := s.mark; stands.State == native.MarkStateStands && stands.ID == s.held.mark.ID && stands.ID != mark.ID {
			s.wasAnswered, s.isDisputed, s.isGone, s.isLost = w.isAnswered(at.Session), false, true, true
			w.says("the servers have given the number of %s to %s too", mark.ID, stands.ID)
		}
		number = w.end(at.Session, mark.ID, reason, when)
		w.says("fan-out ends the mark %s of %s: %s", mark.ID, at.Session, reason)
		return nil
	})
	return number, err
}

// end has the store of marks hold the end of the mark with id.
func (w *world) end(session, id, reason string, when time.Time) uint64 {
	s := w.sleepers[session]
	w.holds(s, native.Mark{State: native.MarkStateEnded, ID: id, Reason: reason, At: when})
	if s.mark.ID == id {
		s.mark, s.isGone, s.isUnreadable = s.held.mark, false, false
	}
	return s.held.number
}

func (w *world) holds(s *sleeper, mark native.Mark) {
	w.entries++
	s.before, s.held = s.held, held{mark, w.entries, w.entries <= w.highest}
	w.highest = max(w.highest, w.entries)
}

// endsAfter reports whether an end follows the last list of session before the entry at.
func (w *world) endsAfter(session string, at int) (isEnded bool) {
	for i, e := range w.log {
		if e.session == session && (e.kind == endEntry || e.kind == listEntry && i < at) {
			isEnded = e.kind == endEntry
		}
	}
	return isEnded
}

func (w *world) Answered(ctx context.Context) ([]native.MarkKeyName, error) {
	w.mu.Lock()
	isHanging := w.isHanging
	w.mu.Unlock()
	if isHanging {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return reads(ctx, w, func() (keys []native.MarkKeyName) {
		for at, value := range w.bucket {
			if value.Data != nil {
				keys = append(keys, at)
			}
		}
		return keys
	})
}

func (w *world) Record(ctx context.Context, session string) (marks.Record, error) {
	if err := w.isDown("record"); err != nil {
		return marks.Record{}, err
	}
	return reads(ctx, w, func() marks.Record {
		s := w.sleepers[session]
		return marks.Record{Place: rules.Copy{Number: s.place, Mailbox: w.stores.Mailbox}, IsUnfinished: s.isUnfinished, Store: w.stores.Records}
	})
}

func (w *world) IsServedByListener(ctx context.Context, _ string) (bool, error) {
	if err := w.isDown("moves"); err != nil {
		return false, err
	}
	return reads(ctx, w, func() bool { return false })
}

func (w *world) lastOf(session string) marks.List {
	for _, e := range slices.Backward(w.log) {
		if e.session == session && e.isOfList() {
			if e.hasAged {
				break
			}
			return e.list
		}
	}
	return marks.List{}
}

func (t *turn) asks(call string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.isOver {
		t.breaks("the slice is asked for its %s after Run has returned", call)
	}
}

func (t *turn) Stores() marks.Stores {
	t.asks("stores")
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.stores
}

func (t *turn) Passed(_ string, end marks.Position) bool {
	t.asks("place")
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.isKnown && end.Log == t.stores.Log && uint64(t.passed) >= end.Number
}

func (t *turn) Newest(session string) (uint64, bool) {
	t.asks("newest copy")
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.newest[session], t.isKnown
}

func (t *turn) List(session string) marks.List {
	t.asks("list")
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.listOf(session)
}

func (t *turn) listOf(session string) marks.List {
	if number := t.lists[session]; number > 0 && number <= len(t.log) && !t.log[number-1].hasAged {
		return t.log[number-1].list
	}
	return marks.List{}
}

func (t *turn) LogEnd(ctx context.Context) (marks.Position, error) {
	t.asks("end of the log")
	t.mu.Lock()
	now := t.logReads()
	t.mu.Unlock()
	end, err := reads(ctx, t.world, func() marks.Position {
		return marks.Position{Log: t.world.stores.Log, Number: uint64(len(t.log))}
	})
	t.mu.Lock()
	defer t.mu.Unlock()
	now.logs = append(now.logs, end.Log)
	return end, err
}

// logReads are the reads of the log that begin now.
func (t *turn) logReads() *logReads {
	if t.asksLog == nil || !t.asksLog.at.Equal(time.Now()) {
		t.asksLog = &logReads{at: time.Now()}
	}
	return t.asksLog
}

func (t *turn) FirstHeld(ctx context.Context) (rules.Copy, error) {
	t.asks("first copy")
	return reads(ctx, t.world, func() rules.Copy { return rules.Copy{Number: 1, Mailbox: t.world.stores.Mailbox} })
}

func (t *turn) LastOfList(ctx context.Context, session string) (marks.List, error) {
	t.asks("last entry of a list")
	var under []string
	last, err := reads(ctx, t.world, func() marks.List {
		last := t.lastOf(session)
		if last.IsEnded && last.Log == t.world.stores.Log {
			answer, _ := native.DecodeAnswer(t.bucket[mailOf(session)].Data)
			under = append(slices.Clone(t.sleepers[session].ids), answer.ID)
		}
		return last
	})
	if err == nil {
		t.mu.Lock()
		defer t.mu.Unlock()
		if delete(t.leaves, session); last.IsEnded {
			t.leaves[session] = &listEnd{ids: under, log: last.Log, reads: t.logReads()}
		}
	}
	return last, err
}

func (t *turn) Stored(ctx context.Context, text string) (markstore.Value, error) {
	t.asks("stored value")
	at, _ := native.ParseMarkKey(text)
	if at.Kind == native.MarkKindMail {
		t.mu.Lock()
		delete(t.leaves, at.Session)
		t.mu.Unlock()
	}
	if err := t.isDown("read " + at.Kind); err != nil {
		return markstore.Value{}, err
	}
	value, err := reads(ctx, t.world, func() markstore.Value { return t.bucket[at] })
	if err == nil && at.Kind == native.MarkKindMail {
		t.mu.Lock()
		defer t.mu.Unlock()
		t.learns(at.Session, value)
	}
	return value, err
}

type listEnd struct {
	ids   []string
	log   string
	reads *logReads
}

// logReads are the reads of the log that began at one moment, with the log that each has named: none for one that failed.
type logReads struct {
	at   time.Time
	logs []string
}

// allows reports whether the end has been read, and then its log, for the answer to the mark with id. isUnsure says that of the reads
// at that moment some have named that log, and others not.
func (e *listEnd) allows(id string) (isAllowed, isUnsure bool) {
	if e == nil || !slices.Contains(e.ids, id) || !slices.Contains(e.reads.logs, e.log) {
		return false, false
	}
	isUnsure = slices.ContainsFunc(e.reads.logs, func(log string) bool { return log != e.log })
	return !isUnsure, isUnsure
}

// authority is what the slice has read of a session when it sends a write. What it reads later says nothing about that write.
type authority struct {
	known   knownAnswer
	ended   map[string]bool
	leaves  *listEnd
	reading markstore.Reading
}

func (t *turn) authority(session string) authority {
	t.mu.Lock()
	defer t.mu.Unlock()
	by := authority{known: t.sleepers[session].known[t], ended: maps.Clone(t.ended), reading: t.readings[session]}
	if leaves := t.leaves[session]; leaves != nil {
		by.leaves = &listEnd{ids: leaves.ids, log: leaves.log, reads: &logReads{logs: slices.Clone(leaves.reads.logs)}}
	}
	return by
}

// replacesTooSoon reports whether data takes the place of displaced, an answer to another mark, and the slice had read no end of that
// mark or of its list. An answer that the slice knows goes back over an older one that the servers have brought back. isUnsure says that
// nobody can tell, since the reads that could allow it disagree.
func (a authority) replacesTooSoon(displaced markstore.Value, data []byte) (isTooSoon, isUnsure bool) {
	last, _ := native.DecodeAnswer(displaced.Data)
	next, _ := native.DecodeAnswer(data)
	if displaced.Revision < a.known.revision && (data != nil && next.ID == a.known.ID || data == nil && a.known.endedID != "") {
		return false, false
	}
	if last.ID == "" || next.ID == last.ID || a.ended[last.ID] || a.reading.Ends(last.ID) {
		return false, false
	}
	isAllowed, isUnsure := a.leaves.allows(last.ID)
	return !isAllowed && !isUnsure, isUnsure
}

func (t *turn) Write(ctx context.Context, text string, data []byte, revision uint64) error {
	t.asks("write")
	at, _ := native.ParseMarkKey(text)
	if err := t.isDown("write " + at.Kind); err != nil {
		return err
	}
	by := t.authority(at.Session)
	var stored markstore.Value
	err := t.writes(ctx, func(isUnheard bool) error {
		if t.bucket[at].Revision != revision {
			return markstore.ErrChanged
		}
		s := t.sleepers[at.Session]
		if isUnheard || t.world.turn != t {
			t.says("the next write lands unheard, or is a former owner's")
			s.isLost = true
		}
		displaced := t.bucket[at]
		removed, _ := native.DecodeAnswer(displaced.Data)
		t.revision++
		stored = markstore.Value{Data: data, Revision: t.revision}
		t.before[at], t.bucket[at] = t.bucket[at], stored
		t.says("%s of %s: %s", at.Kind, at.Session, data)
		if at.Kind == native.MarkKindMail {
			s.by = t
			if isAllowed, _ := by.leaves.allows(removed.ID); data == nil && isAllowed {
				s.wasAnswered, s.isDisputed = false, false
			}
			isTooSoon, isUnsure := by.replacesTooSoon(displaced, data)
			if isUnsure {
				s.isDisputed = s.isDisputed || data == nil
				t.leavesOpen("the answer of %s to %s goes for %q, and the reads of the end of the log at one moment disagree", at.Session, removed.ID, data)
			}
			if isTooSoon {
				t.breaks("the answer of %s to %s goes for %q, and the slice has read no end of that mark or of its list", at.Session, removed.ID, data)
			}
			t.mayFreeze(at.Session, data)
			t.tellsTheTime(at.Session, data)
		}
		return nil
	})
	if err == nil && at.Kind == native.MarkKindMail {
		t.mu.Lock()
		defer t.mu.Unlock()
		t.learns(at.Session, stored)
	}
	return err
}

// mayFreeze checks an answer that nothing waits against what was sent before its mark.
func (w *world) mayFreeze(session string, data []byte) {
	answer, err := native.DecodeAnswer(data)
	s := w.sleepers[session]
	if err != nil || answer.State != native.AnswerStateNone || answer.ID != s.mark.ID || s.mark.State != native.MarkStateStands || s.setIn != w.stores.Log {
		return
	}
	for i, e := range w.log[:s.setAt] {
		if e.session == session && !e.hasAged && (!e.isRead || e.copy > s.place) {
			w.breaks("nothing waits for %s, and the %s at %d from before its mark (at %d) does", session, e.kind, i, s.setAt)
		}
	}
}

// learns has the owner of the slice know what the bucket holds. A wait stays one under its mark, with its first time, until
// somebody removes it: that is a write too.
func (t *turn) learns(session string, value markstore.Value) {
	s := t.sleepers[session]
	was := s.known[t]
	was.isStored, was.wasEmpty = value.Data != nil, was.wasEmpty || value.Data == nil
	if value.Data == nil && was.endedID != "" {
		was.first = native.Answer{}
	}
	if value.Revision < was.revision {
		s.known[t] = was
		return
	}
	answer, _ := native.DecodeAnswer(value.Data)
	first := was.first
	if isWait := answer.State == native.AnswerStateWaits; answer.ID != first.ID || answer.State == native.AnswerStateRefused || isWait && answer.Since.Before(first.Since) {
		if first = (native.Answer{}); isWait {
			first = answer
		}
	}
	switch {
	case was.isEarlierThan(answer):
		answer = was.Answer
	case answer.ID == was.endedID:
		answer = native.Answer{}
	default:
		was.endedID = ""
	}
	s.known[t] = knownAnswer{answer, value.Revision, was.isStored, was.endedID, was.wasEmpty, first}
}

// isEarlierThan reports whether mail has waited under the mark of answer since before it says so.
func (k knownAnswer) isEarlierThan(answer native.Answer) bool {
	return k.State == native.AnswerStateWaits && k.ID == answer.ID &&
		(answer.State == native.AnswerStateNone || answer.State == k.State && answer.Since.After(k.Since))
}

// tellsTheTime checks an answer that the owner of the slice writes against what it knows. An alert reads that time.
func (t *turn) tellsTheTime(session string, data []byte) {
	answer, _ := native.DecodeAnswer(data)
	was := t.sleepers[session].known[t]
	if was.isEarlierThan(answer) || answer.State == native.AnswerStateWaits && answer.ID == was.first.ID && answer.Since.After(was.first.Since) {
		t.breaks("mail for %s waits since %s, and its answer says now: %s", session, was.first.Since, data)
	}
}

// reads has the slice read the next entry of the log.
func (t *turn) readsOne() bool {
	t.mu.Lock()
	if t.passed >= len(t.log) {
		t.mu.Unlock()
		return false
	}
	e := &t.log[t.passed]
	t.passed++
	e.isRead = true
	t.says("the slice reads %s of %s", e.kind, e.session)
	switch e.kind {
	case mailEntry:
		if e.copy == 0 {
			t.copies++
			e.copy = t.copies
		}
		t.newest[e.session] = max(t.newest[e.session], e.copy)
	case handoverEntry:
		t.sleepers[e.session].isUnfinished = true
	case endEntry:
		t.lists[e.session] = t.passed
	default:
		t.lists[e.session] = t.passed
	}
	kind, session := e.kind, e.session
	t.mu.Unlock()
	if kind == mailEntry {
		t.marks.NewestRose(session)
	} else {
		t.marks.ListChanged(session)
	}
	t.marks.Progressed()
	return true
}

// relearns has the slice know what it reads of the servers at its start and after a loss.
func (t *turn) relearns(passed int) {
	t.passed, t.stores, t.isKnown = passed, t.world.stores, true
	t.lists, t.newest = map[string]int{}, map[string]uint64{}
	for i, e := range t.log {
		if t.newest[e.session] = max(t.newest[e.session], e.copy); i < passed && e.isOfList() {
			t.lists[e.session] = i + 1
		}
	}
}

func (w *world) begins(t *testing.T, on *marks.Watch) {
	next := &turn{world: w, ended: map[string]bool{}, readings: map[string]markstore.Reading{}, leaves: map[string]*listEnd{}}
	next.marks = marks.New(next, w, next, rules.Owners{owner: {}}, time.Now)
	ctx, stop := context.WithCancel(context.Background())
	ran := make(chan struct{})
	w.running.Go(func() {
		defer close(ran)
		next.marks.Run(ctx, func(error) {})
	})
	next.ends = sync.OnceFunc(func() {
		on.Detach(next.marks)
		stop()
		<-ran
		w.mu.Lock()
		defer w.mu.Unlock()
		next.isOver = true
		w.says("the former owner of the slice has ended")
	})
	w.mu.Lock()
	passed := 0
	if w.turn != nil {
		passed = max(0, w.turn.passed-w.acts.IntN(3))
	}
	former := w.turn
	next.relearns(passed)
	w.turn = next

	w.says("another owner of the slice, from %d", passed)
	w.mu.Unlock()
	on.Attach(next.marks, func(string) bool {
		next.asks("sessions")
		return true
	})
	next.marks.Started()
	if former != nil {
		after := time.Duration(w.acts.IntN(4000)) * time.Millisecond
		w.running.Go(func() {
			time.Sleep(after)
			former.ends()
		})
	}
}

func (w *world) adds(e entry) {
	w.log = append(w.log, e)
	w.says("%s of %s: %+v", e.kind, e.session, e.list)
}

func (w *world) states(session string) {
	list := marks.List{IsStated: true, Owner: owner, Log: w.stores.Log}
	if w.acts.IntN(8) == 0 {
		list.Owner = "legion"
	}
	w.adds(entry{kind: listEntry, session: session, list: list})
}

func (w *world) happens(t *testing.T) {
	w.mu.Lock()
	defer w.mu.Unlock()
	session := w.names[w.acts.IntN(len(w.names))]
	s := w.sleepers[session]
	stands := s.mark.State == native.MarkStateStands && !s.isGone
	switch dice := w.acts.IntN(100); {
	case dice < 2:
		w.losesMarks()
	case dice < 4 && w.complete != w.markStore:
		w.putsMarksRight()
	case dice < 12:
		w.adds(entry{kind: mailEntry, session: session})
	case dice < 40 && s.mark.State != native.MarkStateStands && w.lastOf(session).IsStated:
		if w.bucket[mailOf(session)].Data != nil {
			w.clears(session)
			return
		}
		if w.acts.IntN(5) > 0 {
			w.handlesMail(session)
		}
		s.ids = nil
		w.marks(session)
	case dice < 40 && stands && (dice < 16 || !w.sleeps(session)):
		w.handlesMail(session)
		w.end(session, s.mark.ID, native.MarkEndResumed, now)
		w.says("the owner ends the mark of %s", session)
	case dice < 46:
		w.states(session)
	case dice < 49:
		w.adds(entry{kind: endEntry, session: session, list: marks.List{IsEnded: true, IsMove: w.acts.IntN(2) == 0, Log: w.stores.Log}})
	case dice < 51:
		w.adds(entry{kind: handoverEntry, session: session})
	case dice < 54:
		w.isSilent = !w.isSilent
		w.says("the store of marks is silent: %v", w.isSilent)
	case dice < 57:
		w.isHanging = !w.isHanging
		w.says("the list of answers hangs: %v", w.isHanging)
	case dice < 59:
		w.losesLog()
	case dice < 62:
		w.ages()
	case dice < 65:
		w.losesAnswer(session)
	case dice < 68:
		w.fails = [...]string{"", "", "", "record", "moves", "end", "read mail", "write mail"}[w.acts.IntN(8)]
		w.says("nobody answers %q", w.fails)
	case dice < 72:
		on := w.watches[w.acts.IntN(len(w.watches))]
		w.mu.Unlock()
		w.begins(t, on)
		w.mu.Lock()
	case dice < 75:
		w.losesMark(session)
	case dice < 77:
		w.clears(session)
	default:
		reader := w.turn
		w.mu.Unlock()
		for range 3 {
			reader.readsOne()
		}
		w.mu.Lock()
	}
}

func (w *world) marks(session string) {
	s := w.sleepers[session]
	w.ids++
	s.setAt, s.setIn, s.isUnreadable, s.isGone = len(w.log), w.stores.Log, false, false
	s.mark = native.Mark{State: native.MarkStateStands, ID: fmt.Sprintf("%032x", w.ids), At: now, Host: "h", Title: "T"}
	s.ids = append(s.ids, s.mark.ID)
	w.holds(s, s.mark)
	w.says("the owner marks %s: %s", session, s.mark.ID)
}

// losesMark has the servers lose the last entry of one mark, an end or a mark that stands, and bring the one before back. If
// it was the last of the stream, the next entry gets its number.
func (w *world) losesMark(session string) {
	s := w.sleepers[session]
	if s.held.number == 0 {
		return
	}
	s.wasAnswered, s.isDisputed = w.isAnswered(session), false
	if s.held.number == w.entries {
		w.entries--
	}
	s.held, s.before, s.isGone, s.isUnreadable = s.before, held{}, s.mark.State == native.MarkStateStands, false
	s.isLost = true
	w.says("the servers lose the last entry of the mark of %s and bring back %+v", session, s.held)
}

// isAnswered reports whether the stored answer is about a mark of the present suspension.
func (w *world) isAnswered(session string) bool {
	answer, err := native.DecodeAnswer(w.bucket[mailOf(session)].Data)
	s := w.sleepers[session]
	return err == nil && slices.Contains(s.ids, answer.ID) && s.mark.State == native.MarkStateStands
}

// clears has the owner end the mark of an answer that is left, where its agent works.
func (w *world) clears(session string) {
	s := w.sleepers[session]
	answer, err := native.DecodeAnswer(w.bucket[mailOf(session)].Data)
	if err != nil || s.mark.State == native.MarkStateStands || w.isProven(answer, s.held) {
		return
	}
	w.end(session, answer.ID, native.MarkEndResumed, now)
	w.says("the owner ends %s, whose answer is left for %s", answer.ID, session)
}

// clearsAll has the owner clear each answer that is left, and checks that the slice removes it.
func (w *world) clearsAll() {
	w.mu.Lock()
	for _, session := range w.names {
		w.clears(session)
	}
	isDown := w.isSilent || w.isHanging
	w.mu.Unlock()
	time.Sleep(untilReadAnew)
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, session := range w.names {
		if s := w.sleepers[session]; !isDown && !s.isUnreadable && !s.held.isReused && s.mark.State != native.MarkStateStands && w.bucket[mailOf(session)].Data != nil {
			w.breaks("an answer is left for %s once every part has run: %s", session, w.bucket[mailOf(session)].Data)
		}
	}
}

// isProven reports whether the store holds the end of the answered mark.
func (w *world) isProven(answer native.Answer, has held) bool {
	return has.number > 0 && has.mark.State == native.MarkStateEnded && has.mark.ID == answer.ID
}

// losesMarks has the servers lose the store of marks, which starts empty.
func (w *world) losesMarks() {
	w.ids++
	w.markStore, w.entries, w.highest = fmt.Sprintf("marks-%d", w.ids+1), 0, 0
	for _, session := range w.names {
		s := w.sleepers[session]
		isAnswered := w.isAnswered(session)
		s.wasAnswered, s.isDisputed = isAnswered || s.isGone && s.wasAnswered, s.isDisputed && s.isGone && !isAnswered
		s.held, s.before, s.isGone, s.isUnreadable = held{}, held{}, true, false
	}
	w.says("the store of marks is lost, and starts as %s", w.markStore)
}

// putsMarksRight has the owner mark each agent again that it still suspends, end the mark of each other one, and then write
// its complete key.
func (w *world) putsMarksRight() {
	for _, session := range w.names {
		switch s := w.sleepers[session]; {
		case !s.isGone:
		case s.mark.State != native.MarkStateStands:
			s.mark, s.isGone = native.Mark{}, false
		case w.acts.IntN(3) > 0:
			w.marks(session)
		default:
			w.end(session, s.mark.ID, native.MarkEndResumed, now)
		}
	}
	w.complete = w.markStore
	w.says("the owner's marks are right in %s", w.markStore)
}

func (w *world) mayPutMarksRight() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.complete != w.markStore && w.acts.IntN(2) == 0 {
		w.putsMarksRight()
	}
}

func (w *world) handlesMail(session string) {
	w.sleepers[session].place, w.sleepers[session].isUnfinished = w.turn.newest[session], false
}

// sleeps reports whether the agent of session can be frozen on the answer to its mark.
func (w *world) sleeps(session string) bool {
	answer, err := native.DecodeAnswer(w.bucket[mailOf(session)].Data)
	return err == nil && answer.State == native.AnswerStateNone && w.isAnswered(session)
}

func (w *world) losesLog() {
	w.revision++
	w.stores.Log = fmt.Sprintf("log-%d", w.revision)
	w.log = slices.Clone(w.log[:w.acts.IntN(len(w.log)+1)])
	w.says("the log is lost, and %d entries come back in %s", len(w.log), w.stores.Log)
	t := w.turn
	t.relearns(min(t.passed, len(w.log)))
	t.isKnown = false
	w.mu.Unlock()
	t.marks.Started()
	time.Sleep(time.Duration(w.acts.IntN(100)) * time.Millisecond)
	w.mu.Lock()
	t.isKnown = true
	w.mu.Unlock()
	t.marks.Progressed()
	w.mu.Lock()
}

// ages has what the slice has read leave the log by its age. An end stays, so that the checks of an end find it.
func (w *world) ages() {
	for i := range w.log[:w.turn.passed] {
		if e := &w.log[i]; e.kind != endEntry && !e.hasAged {
			e.hasAged = true
			w.sleepers[e.session].isLost = true
		}
	}
	w.says("the log starts at %d", w.turn.passed)
}

// losesAnswer has the servers lose their last write of an answer that they had confirmed.
func (w *world) losesAnswer(session string) {
	at := mailOf(session)
	if value, isKnown := w.before[at]; isKnown {
		w.bucket[at] = value
		delete(w.before, at)
		s := w.sleepers[session]
		s.isLost, s.wasAnswered, s.isDisputed = true, false, false
		w.says("the servers lose the last answer of %s and bring back %s", session, value.Data)
	}
}

// knows reports whether the owner of the slice has read the answer that the bucket holds, or has heard that its write of it
// has landed, whatever was lost since.
func (w *world) knows(session string) bool {
	stored := w.bucket[mailOf(session)]
	answer, err := native.DecodeAnswer(stored.Data)
	known := w.sleepers[session].known[w.turn]
	return err == nil && known.ID == answer.ID && known.revision >= stored.Revision
}

// isUnheard reports whether the slice may never have heard of the mark that another owner of it has answered: the store
// of marks is silent, was lost or has given the number of the mark before, and the list of answers hangs.
func (w *world) isUnheard(session string) bool {
	s := w.sleepers[session]
	return (w.isSilent || s.isGone || s.held.isReused) && w.isHanging && (s.by != w.turn || s.isLost) && !w.knows(session)
}

func (w *world) isAnswerDown() bool { return w.fails == "read mail" || w.fails == "write mail" }

func (w *world) checks(within time.Duration) {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, session := range w.names {
		s := w.sleepers[session]
		if within == untilHeard && (s.isLost || s.held.isReused) || w.isUnheard(session) {
			continue
		}
		w.check(within, session, s)
	}
	w.checkMeasure(within)
	for _, session := range w.names {
		if s := w.sleepers[session]; within == untilReadAnew && !w.isHanging && w.fails == "" {
			s.isLost = false
		}
	}
}

// isLeft reports whether the owner of the slice may not know of the session's answer: no mark brings it there, and the
// answers cannot be listed.
func (w *world) isLeft(session string) bool {
	s := w.sleepers[session]
	stands := s.mark.State == native.MarkStateStands && !s.isGone
	return (!stands || !w.isAnswered(session)) && w.isHanging && (s.isLost || s.by != w.turn) && !w.knows(session)
}

// checkMeasure checks how long mail has waited, which an alert reads, against the stored answers. An earlier time than those
// say is what the slice remembers of an answer that the servers have lost.
func (w *world) checkMeasure(within time.Duration) {
	var want time.Time
	isDown := w.isSilent || w.isAnswerDown()
	mayAdd := isDown
	for _, session := range w.names {
		s := w.sleepers[session]
		isUnread := w.fails == "read mail" && s.by != w.turn
		stored := w.bucket[mailOf(session)]
		answer, err := native.DecodeAnswer(stored.Data)
		known := s.known[w.turn]
		hasEnded := answer.ID == known.endedID
		isUnsure := isDown || (within != untilReadAnew || w.isHanging) && s.isLost || w.isUnheard(session) || w.isLeft(session) || isUnread || s.isUnreadable
		isKnown := stored.Revision == known.revision
		mayAdd = mayAdd || isUnsure
		if isUnsure && !isKnown || err == nil && w.turn.ended[answer.ID] && (!hasEnded || known.wasEmpty) {
			mayAdd = true
			continue
		}
		if err == nil && answer.State == native.AnswerStateWaits && !w.isProven(answer, s.held) && !hasEnded && (want.IsZero() || answer.Since.Before(want)) {
			want = answer.Since
		}
	}
	isRemembered := want.IsZero() && (w.fails == "record" || w.fails == "moves")
	measured := w.turn.marks.Measure().WaitsSince
	isMissed := !want.IsZero() && (measured.IsZero() || measured.After(want))
	if isMissed || !mayAdd && !isRemembered && want.IsZero() && !measured.IsZero() {
		w.breaks("%s calm: mail waits since %s by its answers, and since %s by what is measured", within, want, measured)
	}
}

func (w *world) check(within time.Duration, session string, s *sleeper) {
	var answer *native.Answer
	if stored := w.bucket[mailOf(session)].Data; stored != nil {
		decoded, err := native.DecodeAnswer(stored)
		if err != nil {
			panic(err)
		}
		answer = &decoded
	}
	fails := func(what string) {
		w.breaks("%s calm, silent %v, down %q: %s: %s. Its answer %+v, mark %s %s, held %+v, unreadable %v; its list %+v, newest %d, place %d, unfinished %v", within,
			w.isSilent, w.fails, session, what, answer, s.mark.State, s.mark.ID, s.held, s.isUnreadable, w.lastOf(session), w.turn.newest[session], s.place, s.isUnfinished)
	}
	last := w.lastOf(session)
	isListed := last.IsStated && last.Log == w.stores.Log
	isOwn := isListed && last.Owner == owner
	waits := s.isUnfinished || w.turn.newest[session] > s.place
	stands := s.mark.State == native.MarkStateStands && !s.isGone
	isAnswered := w.isAnswered(session)
	isLeft := w.isLeft(session)
	isRecordDown := w.fails == "record" || w.fails == "moves"

	hasEnded := last.IsEnded && last.Log == w.stores.Log
	if s.held.isReused && answer == nil {
		return
	}
	if !w.isSilent && !s.isUnreadable && !s.held.isReused && stands && hasEnded && w.fails != "end" {
		fails("its mark stands after the end of its list")
	}
	if w.isAnswerDown() {
		return
	}
	if was := s.known[w.turn]; answer != nil && !w.turn.ended[answer.ID] && was.isEarlierThan(*answer) {
		fails("the owner of the slice knows of an earlier wait: " + was.Since.String())
	}
	if w.sleeps(session) && (waits && (!isRecordDown || w.turn.newest[session] > answer.UpTo.Copy) || !isOwn || answer.UpTo.Stores != w.stores.Digest() || s.isUnreadable && !w.isSilent && within == untilReadAnew) {
		fails("its agent sleeps on")
	}
	if isMissing := s.isGone && s.wasAnswered && !s.isLost && !isAnswered && !hasEnded; isMissing && s.isDisputed {
		w.leavesOpen("%s calm: %s may be owed the answer that is gone", within, session)
	} else if isMissing {
		fails("its answer is gone, and its mark may stand")
	}
	if w.isSilent || s.isUnreadable {
		return
	}
	switch {
	case stands && answer == nil && !isLeft && !isRecordDown && (within == untilReadAnew || !s.isLost):
		fails("its mark has no answer")
	case stands && isListed && !isOwn && isAnswered && answer.State != native.AnswerStateRefused:
		fails("its mark is another owner's")
	case answer != nil && hasEnded && !stands && !isLeft && within == untilReadAnew && w.fails != "end":
		fails("an answer is left after the end of its list")
	case answer != nil && w.isProven(*answer, s.held) && !isLeft && (within == untilReadAnew || !s.held.isReused):
		fails("an answer is left, and its mark has ended")
	}
}

// lives lets one world run: four times much happens at once, and then nothing until everything is judged anew.
func lives(t *testing.T, seed uint64) *world {
	w := &world{names: []string{"ses_a", "ses_b"}, began: time.Now(), acts: rand.New(rand.NewPCG(seed, 1)), chance: rand.New(rand.NewPCG(seed, 2)),
		stores: marks.Stores{Mailbox: "mailbox-1", Log: "log-0", Records: "records-1"}, markStore: "marks-1", complete: "marks-1", sleepers: map[string]*sleeper{},
		bucket: map[key]markstore.Value{}, before: map[key]markstore.Value{}}
	for _, session := range w.names {
		w.sleepers[session] = &sleeper{known: map[*turn]knownAnswer{}}
		w.states(session)
	}
	ctx, stop := context.WithCancel(t.Context())
	for range 2 {
		watch := marks.NewWatch(w, w, rules.Owners{owner: {}}, time.Now)
		w.watches = append(w.watches, watch)
		w.running.Go(func() { watch.Run(ctx, func(error) {}) })
	}
	w.begins(t, w.watches[0])
	for range 4 {
		w.sets(&w.isCalm, false)
		for range 15 + w.acts.IntN(25) {
			w.happens(t)
			switch dice := w.acts.IntN(20); {
			case dice == 0:
				time.Sleep(time.Duration(w.acts.IntN(7000)) * time.Millisecond)
			case dice < 10:
				time.Sleep(time.Duration(w.acts.IntN(60)) * time.Millisecond)
			}
		}
		w.sets(&w.isCalm, true)
		w.mayPutMarksRight()
		for w.turn.readsOne() {
		}
		time.Sleep(untilHeard)
		w.checks(untilHeard)
		w.wakes()
		if w.acts.IntN(2) == 0 {
			w.sets(&w.isSilent, !w.isSilent)
			time.Sleep(untilHeard)
			w.checks(untilHeard)
		}
		w.changesUnheard()
		time.Sleep(untilCompared)
		w.checks(untilCompared)
		time.Sleep(untilReadAnew)
		w.checks(untilReadAnew)
		if w.acts.IntN(2) == 0 {
			w.heals()
			time.Sleep(untilHeard)
			w.checks(untilHeard)
			w.clearsAll()
		}
		if len(w.broken) > 0 {
			break
		}
	}
	w.turn.ends()
	stop()
	w.running.Wait()
	return w
}

func (w *world) sets(flag *bool, to bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	*flag = to
	w.says("calm %v, silent %v", w.isCalm, w.isSilent)
}

func (w *world) heals() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.fails = ""
	w.says("each call is answered again")
}

// wakes checks that a copy wakes each agent within two seconds, also while the store of marks is known to be silent. An
// answer that the slice does not know is left out where its mark is gone, as one that another owner of the slice has written
// late, or that the servers have brought back: only the next list of answers tells of it.
func (w *world) wakes() {
	asleep := map[string]string{}
	w.mu.Lock()
	for _, session := range w.names {
		s := w.sleepers[session]
		stored, _ := native.DecodeAnswer(w.bucket[mailOf(session)].Data)
		isUnlisted := s.known[w.turn].ID != stored.ID && s.isLost && (s.isGone || s.held.isReused)
		if w.sleeps(session) && !(w.isSilent && s.isLost && !w.knows(session)) && !isUnlisted && !w.isUnheard(session) && !w.isAnswerDown() && w.acts.IntN(2) == 0 {
			asleep[session] = stored.ID
			w.adds(entry{kind: mailEntry, session: session})
		}
	}
	w.mu.Unlock()
	for w.turn.readsOne() {
	}
	time.Sleep(2 * time.Second)
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, session := range slices.Sorted(maps.Keys(asleep)) {
		if answer, err := native.DecodeAnswer(w.bucket[mailOf(session)].Data); err != nil || answer.State == native.AnswerStateNone || answer.ID != asleep[session] {
			w.breaks("two seconds after a copy for %s its answer is %+v", session, answer)
		}
	}
}

// changesUnheard changes something in the calm of which no event tells.
func (w *world) changesUnheard() {
	w.mu.Lock()
	defer w.mu.Unlock()
	switch session := w.names[w.acts.IntN(len(w.names))]; w.acts.IntN(4) {
	case 0:
		w.ages()
	case 1:
		w.losesAnswer(session)
	case 2:
		w.sleepers[session].isUnreadable = w.sleepers[session].mark.State == native.MarkStateStands && !w.sleepers[session].isGone
		w.says("no server can read the mark of %s any more: %v", session, w.sleepers[session].isUnreadable)
	}
}

func TestRandomOrders(t *testing.T) {
	t.Parallel()
	var broken, undecided atomic.Int64
	t.Cleanup(func() {
		t.Logf("%d orders from %d on: %d broken, and %d not broken with a write that nobody can judge", *worlds, *fromWorld, broken.Load(), undecided.Load())
	})
	for seed := *fromWorld; seed < *fromWorld+*worlds; seed++ {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			t.Parallel()
			var open []string
			synctest.Test(t, func(t *testing.T) {
				if w := lives(t, uint64(seed)); len(w.broken) > 0 {
					broken.Add(1)
					t.Errorf("%s\n%s", strings.Join(w.broken, "\n"), strings.Join(w.history[max(0, len(w.history)-120):], "\n"))
				} else {
					open = w.undecided
				}
			})
			if len(open) > 0 {
				undecided.Add(1)
				t.Skip("neither clean nor broken: " + strings.Join(open, "; "))
			}
		})
	}
}

// checked is a world in which ses_a sleeps under a mark that fan-out has answered under revision 1, and the one owner of its slice.
func checked(id string) (*world, *turn) {
	w := &world{names: []string{"ses_a", "ses_b"}, began: time.Now(), acts: rand.New(rand.NewPCG(1, 1)), stores: marks.Stores{Mailbox: "mailbox-1", Log: "log-0", Records: "records-1"},
		sleepers: map[string]*sleeper{"ses_a": {ids: []string{id}, known: map[*turn]knownAnswer{}, wasAnswered: true}, "ses_b": {known: map[*turn]knownAnswer{}}},
		bucket:   map[key]markstore.Value{}, before: map[key]markstore.Value{}}
	at := &turn{world: w, ended: map[string]bool{}, readings: map[string]markstore.Reading{}, leaves: map[string]*listEnd{}, newest: map[string]uint64{}, lists: map[string]int{}}
	w.turn = at
	return w, at
}

// takesLong has the next call take effect after before at most, or after atLeast at least, and its answer come likewise.
func (w *world) takesLong(isRight func(before, after time.Duration) bool) {
	for seed := uint64(1); ; seed++ {
		w.chance = rand.New(rand.NewPCG(seed, 2))
		if before, after, isLost := w.takes(); isRight(before, after) && !isLost {
			w.chance = rand.New(rand.NewPCG(seed, 2))
			return
		}
	}
}

// The slice reads the end of a list in log-0, and the log is lost. What it reads of the log next names another one, and it removes
// the answer all the same. What another work has read of the log before that list allows nothing.
func TestTheCheckFindsARemovalAfterTheLogOfItsListIsLost(t *testing.T) {
	const id = "cccccccccccccccccccccccccccccccc"
	for name, row := range map[string]struct{ isOtherUnderWay, isStillThatLog bool }{
		"nobody else reads the log":                       {},
		"ses_b has read it before, and hears of it after": {isOtherUnderWay: true},
		"the log is still that one":                       {isStillThatLog: true},
	} {
		synctest.Test(t, func(t *testing.T) {
			w, at := checked(id)
			answer, err := native.EncodeAnswer(native.Answer{ID: id, State: native.AnswerStateWaits, Since: time.Now()})
			require.NoError(t, err)
			w.bucket[mailOf("ses_a")], w.revision = markstore.Value{Data: answer, Revision: 1}, 1
			w.log = []entry{{kind: endEntry, session: "ses_a", list: marks.List{IsEnded: true, Log: "log-0"}}}
			mail, err := native.MailKey(owner, "ses_a")
			require.NoError(t, err)
			w.takesLong(func(before, after time.Duration) bool { return before < 25*time.Millisecond && after > time.Second })
			heard := make(chan struct{})
			go func() {
				defer close(heard)
				if row.isOtherUnderWay {
					end, err := at.LogEnd(t.Context())
					require.NoError(t, err)
					require.Equal(t, "log-0", end.Log)
				}
			}()
			time.Sleep(100 * time.Millisecond)
			w.mu.Lock()
			w.isCalm = true
			w.mu.Unlock()
			_, err = at.Stored(t.Context(), mail)
			require.NoError(t, err)
			last, err := at.LastOfList(t.Context(), "ses_a")
			require.NoError(t, err)
			if !row.isStillThatLog {
				w.mu.Lock()
				w.stores.Log = "log-1"
				w.mu.Unlock()
			}
			<-heard
			end, err := at.LogEnd(t.Context())
			require.NoError(t, err)
			require.Equal(t, row.isStillThatLog, end.Log == last.Log)
			require.NoError(t, at.Write(t.Context(), mail, nil, 1))
			require.Equal(t, []bool{!row.isStillThatLog, !row.isStillThatLog}, []bool{len(w.broken) > 0, w.sleepers["ses_a"].wasAnswered}, name)
		})
	}
}

// Two reads of the end of the log began at the moment in which the slice had the end of the list, and nobody knows which one is its own.
// They name different logs. So the check leaves the write open, and with it whether the mark is still owed an answer. It judges
// everything else, of this session and of the other one.
func TestTheCheckLeavesOnlyAWriteOpenWhoseReadsDisagree(t *testing.T) {
	const id, next = "cccccccccccccccccccccccccccccccc", "dddddddddddddddddddddddddddddddd"
	encoded := func(answer native.Answer) []byte {
		data, err := native.EncodeAnswer(answer)
		require.NoError(t, err)
		return data
	}
	for name, row := range map[string]struct {
		data              []byte
		after             func(*world)
		undecided, broken int
	}{
		"a removal": {undecided: 1},
		"a removal, and the mark may be owed an answer": {after: func(w *world) { w.check(untilReadAnew, "ses_a", w.sleepers["ses_a"]) }, undecided: 2},
		"a removal, and then one of the other session's answer that nothing allows": {after: func(w *world) {
			b := w.sleepers["ses_b"]
			b.isGone, b.wasAnswered, b.mark = true, true, native.Mark{State: native.MarkStateStands, ID: next}
			w.check(untilReadAnew, "ses_b", b)
		}, undecided: 1, broken: 1},
		"nothing waits in its place, and a copy from before the mark does": {
			data:      encoded(native.Answer{ID: next, State: native.AnswerStateNone, UpTo: &native.MailCopy{Copy: 1, Stores: strings.Repeat("a", 32)}}),
			undecided: 1, broken: 1,
		},
	} {
		synctest.Test(t, func(t *testing.T) {
			w, at := checked(id)
			w.bucket[mailOf("ses_a")], w.revision, w.isCalm = markstore.Value{Data: encoded(native.Answer{ID: id, State: native.AnswerStateWaits, Since: time.Now()}), Revision: 1}, 1, true
			w.takesLong(func(time.Duration, time.Duration) bool { return true })
			w.log = []entry{{kind: mailEntry, session: "ses_a", copy: 1}}
			a := w.sleepers["ses_a"]
			a.mark, a.isGone, a.setAt, a.setIn = native.Mark{State: native.MarkStateStands, ID: next}, true, 1, w.stores.Log
			at.leaves["ses_a"] = &listEnd{ids: []string{id}, log: "log-0", reads: &logReads{logs: []string{"log-1", "log-0"}}}
			mail, err := native.MailKey(owner, "ses_a")
			require.NoError(t, err)
			require.NoError(t, at.Write(t.Context(), mail, row.data, 1))
			if row.after != nil {
				row.after(w)
			}
			require.Len(t, w.undecided, row.undecided, name)
			require.Len(t, w.broken, row.broken, name)
			require.True(t, a.wasAnswered, name)
		})
	}
}

// A write is on its way on a number that the key no longer has. The servers bring that number back, with the answer to another mark.
func TestTheCheckFindsAReplacementThatLandsAfterTheServersHaveLostOne(t *testing.T) {
	const id, other = "cccccccccccccccccccccccccccccccc", "dddddddddddddddddddddddddddddddd"
	synctest.Test(t, func(t *testing.T) {
		w, at := checked(id)
		encoded := func(id string) []byte {
			answer, err := native.EncodeAnswer(native.Answer{ID: id, State: native.AnswerStateWaits, Since: time.Now()})
			require.NoError(t, err)
			return answer
		}
		mail, err := native.MailKey(owner, "ses_a")
		require.NoError(t, err)
		w.bucket[mailOf("ses_a")], w.revision = markstore.Value{Revision: 6}, 6
		w.takesLong(func(before, _ time.Duration) bool { return before > time.Second })
		go func() {
			time.Sleep(500 * time.Millisecond)
			w.mu.Lock()
			defer w.mu.Unlock()
			w.bucket[mailOf("ses_a")] = markstore.Value{Data: encoded(id), Revision: 5}
			at.ended[id] = true
		}()
		require.NoError(t, at.Write(t.Context(), mail, encoded(other), 5))
		require.Len(t, w.broken, 1, "what the slice reads after it has sent allows nothing")
	})
}
