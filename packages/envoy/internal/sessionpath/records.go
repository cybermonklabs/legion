package sessionpath

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	recordStream  = "KV_" + native.TransfersBucket
	recordSubject = "$KV." + native.TransfersBucket + "."
	reader        = "session-path"

	askLimit       = 2 * time.Second
	silentLimit    = 200 * time.Millisecond
	elsewhereLimit = 24 * time.Hour
	lateHolds      = 5 * time.Minute
)

// LateAfter is how long after the end of a session's move to the new path its program may still ask for the old one.
const LateAfter = 30 * time.Minute

// Answer is what the listener goes by for one act. Moved says that the session's record is open or holds a
// change, so a session that the record does not know, or whose move changed nothing, has it not set. Unread
// says that Side comes from the proof that the session never moved, and not from a record. NoPlace says that the last move ended on the old side and
// that nobody knows the session's place. Back is the stay that the session has come back to, and it has a
// place of its own. Delete says that the session's open record permits the delete
// of the old consumer. HandedOver says that it permits that delete or that the last move ended on the new
// side: no consumer then tells the listener what the session has read, and the move cannot go back. Word
// says that the session's program has itself named another path, which the other listeners do not hear.
// CameBack says that the session's last change took it back to the old side and is complete, also where that
// path has ended since. GoesBack says that an open move takes the session back to the old side, which then follows the topics that the
// session had on the new side. Lack says what is missing where Side is NotKnown, or is NotOld from an earlier read.
// Unanswered is of Ask alone: the store did not answer this read, so it says nothing of a session without a record
// either.
type Answer struct {
	Side       Side
	Moved      bool
	Unread     bool
	NoPlace    bool
	Back       Return
	Delete     bool
	HandedOver bool
	Word       bool
	CameBack   bool
	GoesBack   bool
	Lack       Lack
	Unanswered bool
}

// Options are what New makes a Records with. API reads the bucket of the records (bus.TransferReads).
type Options struct {
	API    bus.JetStreamAPI
	Clock  clock.Clock
	Logger *slog.Logger
}

// Records is what one listener knows of the records of sessions' moves. It keeps no record's topics, since
// those of all records would not fit in its memory.
//
// After a restore a newer record can have a lower sequence than an older one. So Records compares
// sequences only within one pass, which is a scan from the beginning and all that follows it.
type Records struct {
	api     bus.JetStreamAPI
	clock   clock.Clock
	logger  *slog.Logger
	started time.Time
	scan    scan

	mu              sync.Mutex
	sessions        map[string]*known
	learned, pass   uint64
	answered, whole bool
	unlisted        Found
	complete        time.Time
	noBucket        bool
	silent          bool
	wentBack        time.Time
	awaited         *Look
	awaits          chan struct{}
}

type known struct {
	found
	last        Side
	elsewhere   bool
	heard       time.Time
	late        time.Time
	learned, in uint64
}

type found struct {
	read            Read
	missing         *native.TransferStart
	record          bool
	seq             uint64
	since, wentBack time.Time
	ended           time.Time
}

// New makes a Records that has read nothing yet.
func New(o Options) *Records {
	return &Records{
		api: o.API, clock: o.Clock, logger: o.Logger, started: o.Clock.Now(),
		scan: scan{next: 1, missing: map[string]struct{}{}}, sessions: map[string]*known{},
		awaits: make(chan struct{}, 1),
	}
}

// Ask reads the session's record at the leader of its stream. It waits for two seconds at most, so that an
// act with a budget of five can go on by the rule for a record that cannot be read. Once a read got no
// answer, it waits for 200 ms at most until the hub answers any read again, since restarts take turns and
// each would hold its turn for the whole wait. Where a look that reads every record anew begins during the
// read, it reads again within the same time, so that the answer and the memory name one stay.
func (r *Records) Ask(ctx context.Context, sessionID string, told *Told) Answer {
	if _, err := native.TransferKey(sessionID); err != nil {
		side, lack := Decide(Read{Found: NoRecord}, told, Seen{})
		return Answer{Side: side, Lack: lack}
	}
	r.mu.Lock()
	limit := askLimit
	if r.silent {
		limit = silentLimit
	}
	r.mu.Unlock()
	read, cancel := clock.WithShownTimeout(r.clock, ctx, limit)
	defer cancel()
	for {
		if answer, done := r.askOnce(ctx, read, sessionID, told); done {
			return answer
		}
	}
}

func (r *Records) askOnce(ctx, read context.Context, sessionID string, told *Told) (answer Answer, done bool) {
	r.mu.Lock()
	learned, pass := r.learned, r.pass
	r.mu.Unlock()

	got, err := r.readOne(read, sessionID)

	r.mu.Lock()
	defer r.mu.Unlock()
	if err != nil {
		found := failure(err)
		r.silent = found == Unread && (r.silent || ctx.Err() == nil)
		answer := r.answer(sessionID, told, Read{Found: found})
		nobodys, _ := Decide(Read{Found: found}, nil, Seen{Answered: r.answered})
		answer.Unanswered = nobodys == NotKnown
		return answer, true
	}
	r.answered, r.silent = true, false
	if held := r.sessions[sessionID]; held != nil && held.learned > learned && (pass != r.pass || held.seq > got.seq) {
		return r.answer(sessionID, told, held.read), true
	}
	if pass != r.pass {
		return Answer{}, false
	}
	r.take(sessionID, got)
	return r.answer(sessionID, told, got.read), true
}

// Last answers from memory and never waits. The last read of the session's record stands while the scan
// fails.
func (r *Records) Last(sessionID string, told *Told) Answer {
	r.mu.Lock()
	defer r.mu.Unlock()
	if held := r.sessions[sessionID]; held != nil && held.record {
		return r.answer(sessionID, told, held.read)
	}
	return r.answer(sessionID, told, Read{Found: r.unlisted})
}

// Returned is the stay that the session has come back to, as the last read of its record found it.
func (r *Records) Returned(sessionID string) Return {
	r.mu.Lock()
	defer r.mu.Unlock()
	if held := r.sessions[sessionID]; held != nil {
		return held.read.Back
	}
	return Return{}
}

// ReturnTellsMore reports whether the last read of the session's record names mail of its return that a letter
// with the times lost and wentTo did not tell of.
func (r *Records) ReturnTellsMore(sessionID string, lost, wentTo time.Time) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	held := r.sessions[sessionID]
	return held != nil && held.missing != nil && held.missing.TellsMore(lost, wentTo)
}

// ErrNotReturned says that the session's record names no stay that the session has come back to.
var ErrNotReturned = errors.New("sessionpath: the session has not come back from the new path")

// ReadReturn reads the whole change that brought the session back, at the leader of the records' stream.
func (r *Records) ReadReturn(ctx context.Context, sessionID string) (native.TransferChange, error) {
	stored, err := bus.LastValue(ctx, r.api, recordStream, recordSubject+sessionID, reader)
	if err != nil {
		return native.TransferChange{}, err
	}
	if foundIn(sessionID, stored).read.Back == (Return{}) {
		return native.TransferChange{}, ErrNotReturned
	}
	record, err := native.DecodeTransfer(stored.Data)
	if err != nil {
		return native.TransferChange{}, err
	}
	return *record.Change, nil
}

func (r *Records) answer(sessionID string, told *Told, read Read) Answer {
	held := r.sessions[sessionID]
	if held == nil {
		held = &known{}
	}
	seen := Seen{Last: held.last, Elsewhere: held.elsewhere, Record: held.record, Whole: r.whole, Answered: r.answered}
	side, lack := Decide(read, told, seen)
	read = read.after(seen)
	if side != NotKnown {
		held.last = side
	}
	if told != nil {
		held.heard = r.clock.Now()
		held.elsewhere = side != Old && (held.elsewhere || side == NotOld && (read.noChange() || told.ended()))
	}
	if held.record || held.elsewhere {
		r.sessions[sessionID] = held
	} else {
		delete(r.sessions, sessionID)
	}
	return Answer{
		Side:       side,
		Moved:      read.Found == Recorded && !read.noChange(),
		Lack:       lack,
		Unread:     side == Old && read.Found != NoRecord && read.Found != Recorded,
		NoPlace:    side == Old && read.Found == Recorded && !read.Kept && read.Back == Return{},
		Back:       read.Back,
		Delete:     read.Delete,
		HandedOver: read.Delete || read.Found == Recorded && !read.Open && read.Change == native.SideNative,
		Word:       side == NotOld && held.elsewhere,
		CameBack:   read.Found == Recorded && !read.Open && read.Change == native.SideLegacy,
		GoesBack:   read.Found == Recorded && read.GoesBack,
	}
}

// Hear takes over what another listener heard from the session's program: that another path serves the
// session, or that a listener has accepted a registration of it since. It answers whether that is news.
func (r *Records) Hear(sessionID string, elsewhere bool) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	held := r.sessions[sessionID]
	if held == nil {
		held = &known{}
	}
	if elsewhere {
		held.heard = r.clock.Now()
	}
	if held.elsewhere == elsewhere {
		return false
	}
	held.elsewhere = elsewhere
	if !elsewhere {
		held.last = NotKnown
	}
	if held.record || held.elsewhere {
		r.sessions[sessionID] = held
	} else {
		delete(r.sessions, sessionID)
	}
	return true
}

// Refused notes that a program of the session still asked for the old path and was refused. It counts only where
// the record says that the session's move to the new path ended more than LateAfter ago. The end is the time at
// which the hub stored the closed record, so a listener that starts anew counts from the same time. The record of
// a way back that was refused replaced the move's own and lacks that time, so the time of the change counts there.
func (r *Records) Refused(sessionID string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	held, now := r.sessions[sessionID], r.clock.Now()
	if held == nil || held.ended.IsZero() || now.Sub(held.ended) <= LateAfter {
		return
	}
	if !held.asksLate(now) {
		r.logger.Warn("a program of a session still asks for the old path, long after the session's move to the new path ended", "session", sessionID, "ended", held.ended)
	}
	held.late = now
}

func (k *known) asksLate(now time.Time) bool {
	return !k.ended.IsZero() && k.late.After(k.ended) && now.Sub(k.late) < lateHolds
}

func (r *Records) take(sessionID string, got found) {
	held := r.sessions[sessionID]
	if !got.record && (held == nil || !held.record) {
		return
	}
	if held == nil {
		held = &known{}
		r.sessions[sessionID] = held
	}
	got.record = true
	r.learned++
	if got.wentBack.After(r.wentBack) {
		r.wentBack = got.wentBack
	}
	changed := !held.record || held.seq != got.seq || held.read != got.read
	held.found, held.in, held.learned = got, r.pass, r.learned
	if !changed {
		return
	}
	held.elsewhere = false
	if side, _ := Decide(got.read, nil, Seen{Answered: true, Record: true}); side != NotKnown {
		held.last = side
	}
	if state, unsettled := got.unsettled(); unsettled {
		r.logger.Info("the record of a session's moves holds the session back", "session", sessionID, "record", state, "since", got.since)
	} else if !got.since.IsZero() {
		r.logger.Info("a session came back, and the end of its list on the new path is still owed", "session", sessionID, "since", got.since)
	}
}

func (f found) notReturned() bool { return f.record && f.seq == 0 && f.read.Found == Unread }

func (f found) unsettled() (state string, yes bool) {
	switch {
	case f.notReturned():
		return "listed and not returned", true
	case f.read.Found == Unread:
		return "unreadable", true
	case f.read.Found == SaysUnknown:
		return "unknown", true
	}
	return "open", f.read.Open
}

func (r *Records) readOne(ctx context.Context, sessionID string) (found, error) {
	stored, err := bus.LastValue(ctx, r.api, recordStream, recordSubject+sessionID, reader)
	if errors.Is(err, bus.ErrUnreadableSubject) {
		return found{record: true}, nil
	}
	if err != nil {
		return found{}, err
	}
	return foundIn(sessionID, stored), nil
}

func foundIn(sessionID string, stored bus.StreamValue) found {
	if stored.Seq == 0 || stored.Marker {
		return found{read: Read{Found: NoRecord}, record: stored.Marker, seq: stored.Seq}
	}
	got := found{record: true, seq: stored.Seq, since: stored.StoredAt}
	record, err := native.DecodeTransfer(stored.Data)
	if err != nil || record.SessionID != sessionID {
		return got
	}
	if record.State == native.TransferUnknown {
		got.read.Found = SaysUnknown
		return got
	}
	got.read = Read{Found: Recorded, Open: record.State == native.TransferOpen, Delete: record.Delete, Kept: record.Kept}
	got.read.GoesBack = got.read.Open && record.To == native.SideLegacy
	unfinished := got.read.Open
	if change := record.Change; change != nil {
		got.read.Change, got.read.Place = change.Side, change.Place
		if tookBack(record, *change) {
			got.wentBack = change.At
		}
		if start := change.Start; change.Side == native.SideLegacy && !got.read.Open && start != nil {
			got.read.Back = Return{Stay: change.Stay(), Start: start.Seq, Log: start.Log}
			got.missing = &native.TransferStart{Lost: start.Lost, Back: start.Back}
			unfinished = start.Back != nil && start.Back.EndOwed != nil
		}
		if change.Side == native.SideNative && !got.read.Open {
			got.ended = stored.StoredAt
			if record.To == native.SideLegacy {
				got.ended = change.At
			}
		}
	}
	switch {
	case !unfinished:
		got.since = time.Time{}
	case record.OpenedAt.Before(got.since):
		got.since = record.OpenedAt
	}
	return got
}

func tookBack(record native.Transfer, change native.TransferChange) bool {
	switch {
	case change.Side != native.SideLegacy:
		return false
	case change.TransferID == record.TransferID:
		return record.To == native.SideNative
	}
	return change.Start == nil || change.Continues != 0
}

func failure(err error) Found {
	if errors.Is(err, bus.ErrPublishDenied) || noBucket(err) {
		return NoStore
	}
	return Unread
}

func noBucket(err error) bool {
	var refusal *jetstream.APIError
	return errors.As(err, &refusal) && refusal.ErrorCode == jetstream.JSErrCodeStreamNotFound
}
