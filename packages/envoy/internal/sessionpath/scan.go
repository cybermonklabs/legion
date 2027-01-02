package sessionpath

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
)

// LookEvery is how far apart the looks at the records are.
const LookEvery = 20 * time.Second

type scan struct {
	bucket        string
	last, highest uint64
	next, top     uint64
	listed        uint64
	fromTheStart  bool
	missing       map[string]struct{}
	logged        string
}

// Run looks at the records now and then every 20 seconds, until ctx ends. changed gets each session
// whose record a look has read, and at each look those whose record permits the delete of the old
// consumer. The first complete look, and the first one after a look that was not complete, also gives it each
// session without a record of which Hear said meanwhile that another path serves it: until then nobody knew
// whether a record says otherwise. Run calls it outside of every lock, and the next record waits for it.
//
// A look is complete where the leader has named the bucket's identity and a last number that is not below
// an earlier one of the same bucket, and has returned each record that it lists. The leader's answer that
// it has no further record proves less: it is also its answer where it cannot open one, for all behind it.
func (r *Records) Run(ctx context.Context, changed func(sessionID string)) error {
	for {
		awaited := r.beginAwaited()
		complete, err := r.look(ctx, changed)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		for _, sessionID := range r.settle(complete, err) {
			changed(sessionID)
		}
		awaited.end(complete)
		if err := r.rest(ctx); err != nil {
			return err
		}
	}
}

func (r *Records) rest(ctx context.Context) error {
	next := r.clock.NewTimer(LookEvery)
	defer next.Stop()
	select {
	case <-next.C():
	case <-r.awaits:
	case <-ctx.Done():
	}
	return ctx.Err()
}

// Look is a look at the records that began after LookNow was called.
type Look struct {
	records  *Records
	ended    chan struct{}
	complete bool
}

// LookNow has Run look at once, and answers that look, which many sessions can share. Run must be running,
// or the look never ends.
func (r *Records) LookNow() *Look {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.awaited == nil {
		r.awaited = &Look{records: r, ended: make(chan struct{})}
	}
	select {
	case r.awaits <- struct{}{}:
	default:
	}
	return r.awaited
}

func (r *Records) beginAwaited() *Look {
	r.mu.Lock()
	defer r.mu.Unlock()
	awaited := r.awaited
	r.awaited = nil
	select {
	case <-r.awaits:
	default:
	}
	return awaited
}

func (l *Look) end(complete bool) {
	if l != nil {
		l.complete = complete
		close(l.ended)
	}
}

// Last waits for the look, for two seconds at most, and then answers as Records.Last does for an act without
// a request at hand. Where the look is late or not complete, a record newer than those in memory can exist,
// so what would be Old is NotKnown.
func (l *Look) Last(ctx context.Context, sessionID string) Answer {
	late := l.records.clock.NewTimer(askLimit)
	defer late.Stop()
	looked := false
	select {
	case <-l.ended:
		looked = l.complete
	case <-late.C():
	case <-ctx.Done():
	}
	answer := l.records.Last(sessionID, nil)
	if !looked && answer.Side == Old {
		return Answer{Side: NotKnown}
	}
	return answer
}

func (r *Records) look(ctx context.Context, changed func(string)) (complete bool, err error) {
	info, err := bus.ReadStreamSummary(ctx, r.api, recordStream)
	if err != nil && !errors.Is(err, bus.ErrNoStreamID) {
		return false, err
	}
	r.heard()
	s := &r.scan
	if info.ID != s.bucket {
		s.highest = 0
	}
	if info.ID == "" || info.ID != s.bucket || info.LastSeq < s.last {
		r.beginPass()
		s.next, s.top, s.listed, s.fromTheStart = 1, 0, 0, true
		clear(s.missing)
	}
	s.bucket, s.last, s.highest = info.ID, info.LastSeq, max(s.highest, info.LastSeq)

	if err := r.readOn(ctx, changed); err != nil {
		return false, err
	}
	if gap := s.next <= info.LastSeq && s.listed != info.LastSeq; gap || s.fromTheStart {
		err = r.readListed(ctx, gap, changed)
		s.listed = info.LastSeq
	} else {
		err = r.readAlone(ctx, slices.Collect(maps.Keys(s.missing)), changed)
	}
	if err != nil {
		s.listed = 0
		return false, err
	}
	s.fromTheStart = false
	explained := s.top >= info.LastSeq
	if s.next = max(s.next, info.LastSeq+1); !explained && len(s.missing) == 0 {
		s.next = s.top + 1
	}
	return info.ID != "" && info.LastSeq == s.highest && len(s.missing) == 0 && explained, nil
}

func (r *Records) readOn(ctx context.Context, changed func(string)) error {
	for {
		stored, err := bus.NextValue(ctx, r.api, recordStream, recordSubject+">", r.scan.next)
		none := errors.Is(err, bus.ErrNoMessage)
		if err != nil && !none {
			return err
		}
		r.hubAnswered()
		if none {
			return nil
		}
		sessionID := strings.TrimPrefix(stored.Subject, recordSubject)
		r.took(sessionID, foundIn(sessionID, stored), changed)
		r.scan.next = stored.Seq + 1
	}
}

func (r *Records) readListed(ctx context.Context, gap bool, changed func(string)) error {
	subjects, err := bus.ListSubjects(ctx, r.api, recordStream, recordSubject+">")
	if err != nil {
		return err
	}
	var unread []string
	for _, subject := range subjects {
		if sessionID := strings.TrimPrefix(subject, recordSubject); gap || !r.readInThisPass(sessionID) {
			unread = append(unread, sessionID)
		}
	}
	r.noteListed(unread)
	if err := r.readAlone(ctx, unread, changed); err != nil || !r.scan.fromTheStart {
		return err
	}
	for _, sessionID := range r.forgetEarlierPasses() {
		changed(sessionID)
	}
	return nil
}

func (r *Records) noteListed(sessionIDs []string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, sessionID := range sessionIDs {
		held := r.sessions[sessionID]
		if held == nil {
			held = &known{}
			r.sessions[sessionID] = held
		}
		held.record = true
	}
}

func (r *Records) readAlone(ctx context.Context, sessionIDs []string, changed func(string)) error {
	for _, sessionID := range sessionIDs {
		got, err := r.readOne(ctx, sessionID)
		if err != nil {
			return err
		}
		if got.notReturned() {
			r.scan.missing[sessionID] = struct{}{}
		} else {
			delete(r.scan.missing, sessionID)
		}
		r.took(sessionID, got, changed)
	}
	return nil
}

func (r *Records) took(sessionID string, got found, changed func(string)) {
	r.scan.top = max(r.scan.top, got.seq)
	r.mu.Lock()
	if held := r.sessions[sessionID]; held == nil || held.in != r.pass || got.seq == 0 || got.seq > held.seq {
		r.take(sessionID, got)
	}
	r.mu.Unlock()
	changed(sessionID)
}

func (r *Records) beginPass() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.pass++
}

func (r *Records) heard() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.silent = false
}

func (r *Records) hubAnswered() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.answered = true
}

func (r *Records) readInThisPass(sessionID string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	held := r.sessions[sessionID]
	return held != nil && held.record && held.in == r.pass
}

func (r *Records) forgetEarlierPasses() (sessionIDs []string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for sessionID, held := range r.sessions {
		if held.record && held.in != r.pass {
			r.take(sessionID, found{read: Read{Found: NoRecord}})
			sessionIDs = append(sessionIDs, sessionID)
		}
	}
	return sessionIDs
}

func (r *Records) settle(complete bool, err error) (changed []string) {
	r.logScan(complete, err)
	now := r.clock.Now()
	r.mu.Lock()
	defer r.mu.Unlock()
	knownAgain := complete && r.unlisted != NoRecord
	r.unlisted, r.noBucket = Unread, noBucket(err)
	switch {
	case complete:
		r.unlisted, r.whole, r.complete = NoRecord, true, now
	case err != nil:
		r.unlisted = failure(err)
		r.silent = r.unlisted == Unread
	}
	for sessionID, held := range r.sessions {
		switch {
		case held.read.Delete:
			changed = append(changed, sessionID)
		case !held.record && now.Sub(held.heard) > elsewhereLimit:
			delete(r.sessions, sessionID)
		case knownAgain && !held.record && held.elsewhere:
			changed = append(changed, sessionID)
		}
	}
	return changed
}

func (r *Records) logScan(complete bool, err error) {
	s := &r.scan
	level, line, facts := slog.LevelInfo, "every record of a session's moves is read", []any(nil)
	switch {
	case err != nil:
		level, line, facts = slog.LevelWarn, "the records of sessions' moves cannot be read", []any{"error", err}
	case !complete:
		level, line = slog.LevelWarn, "a record of a session's moves can be missing"
		facts = []any{"bucket", s.bucket, "last", s.last, "highest", s.highest, "read", s.top, "not_returned", len(s.missing)}
	}
	if line != s.logged {
		r.logger.Log(context.Background(), level, line, facts...)
		s.logged = line
	}
}

// Measurements are what the alarms about moves go by. Oldest is since when the oldest record that is open,
// says unknown, cannot be read or still owes the end of the session's list on the new side has been so, and
// zero where none is. WentBack is the time of the newest
// change that took a move to the new side back, of those that this process has read, also after a later move of
// that session. A session that an operator sends to the old side by a move of its own does not count. Complete
// is the time of the last complete look, and zero without one. NoBucket says that the last look heard that the
// hub has no bucket for the records. AskLate is the number of sessions of which a program asked for the old path
// within the last five minutes, and more than LateAfter after the session's move to the new path had ended.
type Measurements struct {
	Started, Complete, Oldest, WentBack time.Time
	NoBucket                            bool
	AskLate                             int
}

// Measure reads the measurements as the last look left them.
func (r *Records) Measure() Measurements {
	r.mu.Lock()
	defer r.mu.Unlock()
	m := Measurements{Started: r.started, Complete: r.complete, WentBack: r.wentBack, NoBucket: r.noBucket}
	now := r.clock.Now()
	for _, held := range r.sessions {
		if held.asksLate(now) {
			m.AskLate++
		}
		if !held.since.IsZero() && (m.Oldest.IsZero() || held.since.Before(m.Oldest)) {
			m.Oldest = held.since
		}
	}
	return m
}
