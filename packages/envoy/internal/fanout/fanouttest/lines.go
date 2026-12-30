package fanouttest

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/internal/fanout/route"
	"github.com/sjawhar/envoy/internal/fanout/state"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// KeptBytes bounds what the copies that wait in the replica's memory hold: over four times what the
// whole day, read at once, is calculated to need.
const KeptBytes = 2 << 30

var errKept = errors.New("the harness's own bound on the copies that wait in its memory is passed")

// keptCopies counts the bytes of all slices' waiting copies.
type keptCopies struct {
	bound int64
	pause bool
	stop  func(error)
	bytes atomic.Int64
	peak  atomic.Int64
}

func (k *keptCopies) add(bytes int64) {
	kept := k.bytes.Add(bytes)
	for peak := k.peak.Load(); kept > peak && !k.peak.CompareAndSwap(peak, kept); peak = k.peak.Load() {
	}
	if kept > k.bound && !k.pause {
		k.stop(fmt.Errorf("%w: %d bytes, above %d", errKept, kept, k.bound))
	}
}

type standingList struct {
	entry native.FanoutListEntry
	raw   []byte
}

// owedCopy is a copy whose row is not stored. The slice's place waits for it while it is held.
type owedCopy struct {
	seq   uint64
	bytes int64
	held  bool
}

type markState int

const (
	unmarked markState = iota
	marking
	marked
	ending
)

type line struct {
	lists []standingList
	owed  []owedCopy
	mark  markState
	again bool
}

// lines are the copies of a slice's sessions whose rows are not stored, in log order. A session that is
// behind keeps its line in memory and its copies stay in the writer's order: the slice's place passes
// them once its mark is stored, and the mark ends after the last copy of the line and its row.
type lines struct {
	slice *sliceRun
	kept  *keptCopies

	mu       sync.Mutex
	sessions map[string]*line
	standing int
	ended    chan struct{}
	times    map[string]int64
	keptBy   map[string]int64
	paused   time.Duration
}

func newLines(s *sliceRun, kept *keptCopies) *lines {
	return &lines{slice: s, kept: kept, sessions: map[string]*line{}, ended: make(chan struct{}), times: map[string]int64{}}
}

func (l *lines) of(session string) *line {
	ln := l.sessions[session]
	if ln == nil {
		ln = &line{}
		l.sessions[session] = ln
	}
	return ln
}

// add puts a message and what it owes in the slice's front, and its copies in their sessions' lines.
func (l *lines) add(m route.Message, list *standingList, copies []route.Copy) {
	l.mu.Lock()
	defer l.mu.Unlock()
	open := 0
	if list != nil {
		open++
		ln := l.of(strings.TrimPrefix(m.Subject, native.SessionListPrefix))
		ln.lists = append(ln.lists, *list)
		oldest := m.Seq
		if len(ln.owed) > 0 {
			oldest = ln.owed[0].seq
		}
		for len(ln.lists) > 1 && ln.lists[1].entry.LogSeq <= oldest {
			ln.lists = ln.lists[1:]
		}
	}
	for _, c := range copies {
		ln := l.of(c.Session)
		o := owedCopy{seq: m.Seq, bytes: int64(len(m.Data) + len(c.Body)), held: ln.mark != marked}
		if o.held {
			open++
		}
		l.kept.add(o.bytes)
		ln.owed = append(ln.owed, o)
	}
	l.slice.front.add(open, len(copies), m.StoredAt)
}

// awaitMemory returns once the copies that wait are under their bound, where the replica pauses for it.
func (l *lines) awaitMemory(ctx context.Context) error {
	if !l.kept.pause || l.kept.bytes.Load() <= l.kept.bound {
		return nil
	}
	l.mu.Lock()
	if l.keptBy == nil {
		l.keptBy = l.waiting()
	}
	l.mu.Unlock()
	for began := time.Now(); ; {
		select {
		case <-time.After(10 * time.Millisecond):
			if l.kept.bytes.Load() <= l.kept.bound {
				l.paused += time.Since(began)
				return nil
			}
		case <-ctx.Done():
			return context.Cause(ctx)
		}
	}
}

func (l *lines) waiting() map[string]int64 {
	waiting := map[string]int64{}
	for session, ln := range l.sessions {
		for _, o := range ln.owed {
			waiting[session] += o.bytes
		}
	}
	return waiting
}

// stored ends a copy whose row is stored: the oldest of its session's line, since one session's copies
// and rows are written in order.
func (l *lines) stored(session string, seq, copy uint64) {
	l.mu.Lock()
	ln := l.sessions[session]
	o := ln.owed[0]
	ln.owed = ln.owed[1:]
	last := ln.mark == marked && len(ln.owed) == 0
	if last {
		ln.mark = ending
	}
	l.mu.Unlock()
	l.kept.bytes.Add(-o.bytes)
	if o.held {
		l.slice.front.settle(seq, copy)
	} else {
		l.slice.front.rowStored(copy)
	}
	if last {
		go l.end(session, ln)
	}
}

// markThrough marks each session that holds the place with a copy at or below seq.
func (l *lines) markThrough(seq uint64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for session, ln := range l.sessions {
		if len(ln.owed) == 0 || !ln.owed[0].held || ln.owed[0].seq > seq {
			continue
		}
		switch ln.mark {
		case unmarked:
			l.begin(session, ln)
		case ending:
			ln.again = true
		}
	}
}

func (l *lines) begin(session string, ln *line) {
	first := ln.owed[0].seq
	at := len(ln.lists) - 1
	for at > 0 && ln.lists[at].entry.LogSeq > first {
		at--
	}
	list := ln.lists[at]
	ln.mark, ln.again = marking, false
	l.standing++
	l.times[session]++
	go l.write(session, ln, native.FanoutBehind{
		LogID: l.slice.logID, LogSeq: first, List: list.raw, ListLogSeq: list.entry.LogSeq, ListLogID: list.entry.LogID,
		ListWriteID: list.entry.WriteID, ListCountFrom: list.entry.FirstSeq, Change: 1, Reason: native.FanoutBehindCopiesInLine,
	})
}

func (l *lines) write(session string, ln *line, mark native.FanoutBehind) {
	s := l.slice
	if err := s.storeMark(session, "mark", func(ctx context.Context) (state.Answer, error) {
		return s.states.WriteBehind(ctx, s.n, session, mark, s.owner)
	}); err != nil {
		s.fail(err)
		return
	}
	l.mu.Lock()
	var passed []uint64
	for i := range ln.owed {
		ln.owed[i].held = false
		passed = append(passed, ln.owed[i].seq)
	}
	ln.mark = marked
	last := len(ln.owed) == 0
	if last {
		ln.mark = ending
	}
	l.mu.Unlock()
	for _, seq := range passed {
		s.front.settle(seq, 0)
	}
	if last {
		l.end(session, ln)
	}
}

func (l *lines) end(session string, ln *line) {
	s := l.slice
	if err := s.storeMark(session, "end", func(ctx context.Context) (state.Answer, error) {
		return s.states.EndBehind(ctx, s.n, session, s.owner)
	}); err != nil {
		s.fail(err)
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	ln.mark = unmarked
	l.standing--
	if ln.again && len(ln.owed) > 0 {
		l.begin(session, ln)
	}
	ln.again = false
	close(l.ended)
	l.ended = make(chan struct{})
}

// wait returns once no session of the slice is behind.
func (l *lines) wait(ctx context.Context) error {
	for {
		l.mu.Lock()
		standing, ended := l.standing, l.ended
		l.mu.Unlock()
		if standing == 0 {
			return nil
		}
		select {
		case <-ended:
		case <-ctx.Done():
			return context.Cause(ctx)
		}
	}
}

func (l *lines) report(r *SliceRun) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if errors.Is(context.Cause(l.slice.ctx), errKept) {
		l.keptBy = l.waiting()
	}
	r.MarkedBehind, r.StillBehind, r.KeptPeakBytes = l.times, int64(l.standing), l.kept.peak.Load()
	r.KeptBy, r.PausedSeconds = l.keptBy, l.paused.Seconds()
}

func (s *sliceRun) storeMark(session, what string, write func(context.Context) (state.Answer, error)) error {
	var last error
	for range 20 {
		answer, err := write(s.ctx)
		switch {
		case err == nil && answer.Outcome == state.Stored:
			return nil
		case answer.Outcome == state.Refused:
			return fmt.Errorf("slice %d: the behind %s of %s is refused at %d: another process owns the slice", s.n, what, session, answer.Seq)
		case s.ctx.Err() != nil:
			return context.Cause(s.ctx)
		}
		last = err
	}
	return fmt.Errorf("slice %d: the behind %s of %s was not stored in 20 writes: %w", s.n, what, session, last)
}

func (s *sliceRun) owns(session string) bool { return topology.FanoutSliceOf(session) == s.n }
