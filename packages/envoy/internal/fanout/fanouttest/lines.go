package fanouttest

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/route"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/state"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/topology"
)

// KeptBytes bounds what the copies that wait in the replica's memory hold: over four times what the
// whole day, read at once, is calculated to need.
const KeptBytes = 2 << 30

var errKept = errors.New("the harness's own bound on the copies that wait in its memory is passed")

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
	return s.underClaim(s.ctx, what, session, write)
}

func (s *sliceRun) owns(session string) bool { return topology.FanoutSliceOf(session) == s.n }
