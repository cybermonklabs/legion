package fanouttest

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/copywrite"
	"github.com/sjawhar/envoy/internal/fanout/logread"
	"github.com/sjawhar/envoy/internal/fanout/route"
	"github.com/sjawhar/envoy/internal/fanout/state"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// ReplicaConfig is what RunReplica runs: one replica that owns every slice of the rig at URLs and
// reads its log from LogFirst through LogLast as fast as it can.
type ReplicaConfig struct {
	URLs              []string
	Process           string
	LogFirst, LogLast uint64
	// Marks are the log numbers whose passing by each slice's place the run records.
	Marks []uint64
	// InstructionsFrom is fan-out's border of daemon instructions (ENVOY_FANOUT_INSTRUCTIONS_FROM):
	// at or before the log's first message, so each daemon lane's message is copied.
	InstructionsFrom time.Time
	// GiveUp ends each slice that has not passed LogLast by then.
	GiveUp time.Duration
}

// The look-ahead window (spec-v105's "Values"): a slice reads at most this many messages past its
// place.
const lookAhead = 10_000

// placeEvery is how often a slice writes its place at most.
const placeEvery = time.Second

// SliceRun is what one slice did: when its place passed each mark, and its counts.
type SliceRun struct {
	Slice   int        `json:"slice"`
	Done    bool       `json:"done"`
	Seconds float64    `json:"seconds"`
	Marks   []MarkPass `json:"marks"`
	Read    int64      `json:"read"`
	// Copies counts the copies stored, CopyErrors those not stored.
	Copies     int64 `json:"copies"`
	CopyErrors int64 `json:"copy_errors"`
	Rows       int64 `json:"rows"`
	// RowRefusals and RowUnknown count the row writes refused or not answered; RowSettles the
	// reads at the leader that settled them.
	RowRefusals   int64            `json:"row_refusals"`
	RowUnknown    int64            `json:"row_unknown"`
	RowSettles    int64            `json:"row_settles"`
	Places        int64            `json:"places"`
	PlaceRefusals int64            `json:"place_refusals"`
	PlaceUnknown  int64            `json:"place_unknown"`
	Forged        int64            `json:"forged"`
	Dropped       map[string]int64 `json:"dropped"`
	Behind        int64            `json:"behind"`
	BeforeList    int64            `json:"before_list"`
	LogDropped    uint64           `json:"log_dropped"`
	Route         route.Counts     `json:"route"`
	Err           string           `json:"err,omitempty"`
}

// ReplicaRun is what RunReplica did.
type ReplicaRun struct {
	MailboxID string     `json:"mailbox_id"`
	LogID     string     `json:"log_id"`
	Seconds   float64    `json:"seconds"`
	Slices    []SliceRun `json:"slices"`
}

// RunReplica owns each of the topology.FanoutSlices slices and runs it: the log from LogFirst by
// logread, each message through route.Apply for the slice's own sessions, each copy through one
// copywrite.Writer for the replica, each stored copy's row by state.WriteRow, and the place by
// state.WritePlace on the owner key the slice took, at most once a second and only past messages
// whose copies and rows are all stored. It checks the log's settings (logread.CheckSettings)
// before it reads. The fixture leaves the optional source check off, as on the replayed day.
func RunReplica(ctx context.Context, cfg ReplicaConfig) (ReplicaRun, error) {
	var run ReplicaRun
	connect := func(role string) (*nats.Conn, error) {
		return nats.Connect(strings.Join(cfg.URLs, ","), nats.Name("fanout-pace "+cfg.Process+" "+role), nats.MaxReconnects(-1))
	}
	logConn, err := connect("log")
	if err != nil {
		return run, err
	}
	defer logConn.Close()
	mailConn, err := connect("mailbox")
	if err != nil {
		return run, err
	}
	defer mailConn.Close()
	stateConn, err := connect("state")
	if err != nil {
		return run, err
	}
	defer stateConn.Close()

	logJS, err := jetstream.New(logConn)
	if err != nil {
		return run, err
	}
	logStream, err := logJS.Stream(ctx, bus.Stream)
	if err != nil {
		return run, err
	}
	if err := logread.CheckSettings(logStream.CachedInfo().Config); err != nil {
		return run, err
	}
	mailJS, err := jetstream.New(mailConn)
	if err != nil {
		return run, err
	}
	mailbox, err := mailJS.Stream(ctx, native.MailboxStream)
	if err != nil {
		return run, err
	}
	run.MailboxID = mailbox.CachedInfo().Config.Metadata[bus.StreamIDMetadataKey]
	stateJS, err := stateConn.JetStream()
	if err != nil {
		return run, err
	}
	kv, err := bus.OpenKeyValue(ctx, stateConn, stateJS, native.FanoutBucket)
	if err != nil {
		return run, err
	}
	states := state.New(kv)
	writer := copywrite.New(mailJS, copywrite.Config{MailboxID: run.MailboxID, QuietOpen: 1})

	runCtx, cancel := context.WithTimeout(ctx, cfg.GiveUp)
	defer cancel()
	marks := slices.Sorted(slices.Values(cfg.Marks))
	runs := make([]*sliceRun, topology.FanoutSlices)
	for n := range runs {
		owner, answer, err := states.TakeOwner(ctx, n, cfg.Process, 0)
		if err != nil || answer.Outcome != state.Stored {
			return run, fmt.Errorf("take slice %d: %+v: %w", n, answer, err)
		}
		reader, err := logread.Open(ctx, logJS, bus.Stream, cfg.LogFirst)
		if err != nil {
			return run, fmt.Errorf("open slice %d's log: %w", n, err)
		}
		defer reader.Close()
		info, err := reader.Info(ctx)
		if err != nil {
			return run, fmt.Errorf("read slice %d's log: %w", n, err)
		}
		run.LogID = info.LogID
		st := route.New(FixtureLists{}, FixtureVisibility{}, route.InstructionsFrom(cfg.InstructionsFrom))
		st.Owns(func(session string) bool { return topology.FanoutSliceOf(session) == n })
		runs[n] = &sliceRun{
			n: n, cfg: cfg, states: states, writer: writer, owner: owner, reader: reader, logID: info.LogID, mailboxID: run.MailboxID, route: st,
			result: SliceRun{Slice: n, Dropped: map[string]int64{}},
		}
	}
	started := time.Now()
	var wg sync.WaitGroup
	for _, s := range runs {
		s.front = newFrontier(started, cfg.LogFirst, cfg.LogLast, marks)
		s.rows = &rowWriter{slice: s, sessions: map[string]*rowSession{}}
		wg.Add(1)
		go func() {
			defer wg.Done()
			s.run(runCtx)
		}()
	}
	wg.Wait()
	run.Seconds = time.Since(started).Seconds()
	closing, stop := context.WithTimeout(ctx, 30*time.Second)
	defer stop()
	if err := writer.Close(closing); err != nil {
		return run, fmt.Errorf("close the copy writer: %w", err)
	}
	for _, s := range runs {
		run.Slices = append(run.Slices, s.report())
	}
	return run, nil
}

type sliceRun struct {
	n         int
	cfg       ReplicaConfig
	states    *state.State
	writer    *copywrite.Writer
	owner     state.Owner
	reader    *logread.Reader
	logID     string
	mailboxID string
	route     *route.State
	front     *frontier
	rows      *rowWriter

	ctx    context.Context
	cancel context.CancelCauseFunc

	read, copies, copyErrors, rowsWritten, rowRefusals, rowUnknown, rowSettles atomic.Int64
	places, placeRefusals, placeUnknown                                        atomic.Int64

	result SliceRun
}

func (s *sliceRun) fail(err error) { s.cancel(err) }

func (s *sliceRun) run(parent context.Context) {
	s.ctx, s.cancel = context.WithCancelCause(parent)
	defer s.cancel(nil)
	placed := make(chan struct{})
	go func() {
		defer close(placed)
		s.place()
	}()
	err := s.readLog()
	if err == nil {
		select {
		case <-s.front.done:
		case <-s.ctx.Done():
		}
	}
	s.front.stop()
	<-placed
	s.result.Done = s.front.passedAll()
	s.result.Seconds = time.Since(s.front.start).Seconds()
	if cause := context.Cause(s.ctx); cause != nil && !errors.Is(cause, context.Canceled) && !s.result.Done {
		s.result.Err = cause.Error()
	} else if err != nil {
		s.result.Err = err.Error()
	}
}

func (s *sliceRun) readLog() error {
	for seq := s.cfg.LogFirst; seq <= s.cfg.LogLast; seq++ {
		if err := s.front.waitRoom(s.ctx, seq); err != nil {
			return err
		}
		m, err := s.reader.Next(s.ctx)
		if err != nil {
			return fmt.Errorf("slice %d: read the log at %d: %w", s.n, seq, err)
		}
		if m.Seq != seq {
			return fmt.Errorf("slice %d: the log gave %d in place of %d", s.n, m.Seq, seq)
		}
		s.read.Add(1)
		verdict, err := s.route.Apply(m)
		if err != nil {
			return fmt.Errorf("slice %d: route %d: %w", s.n, m.Seq, err)
		}
		s.count(verdict)
		var list *native.FanoutListEntry
		if session, ok := strings.CutPrefix(m.Subject, native.SessionListPrefix); ok && topology.FanoutSliceOf(session) == s.n {
			writes := m.Header[FixtureListWriteHeader]
			list = &native.FanoutListEntry{LogSeq: m.Seq, FirstSeq: m.Seq}
			if len(writes) > 0 {
				list.WriteID = writes[0]
			}
		}
		open := len(verdict.Copies)
		if list != nil {
			open++
		}
		s.front.add(open, len(verdict.Copies), m.StoredAt)
		if list != nil {
			session := strings.TrimPrefix(m.Subject, native.SessionListPrefix)
			s.rows.enqueue(session, rowChange{seq: m.Seq, list: list})
		}
		for _, c := range verdict.Copies {
			s.writer.Send(c, m, func(r copywrite.Result) {
				if r.Err != nil || r.Answer.Outcome != copywrite.Stored {
					s.copyErrors.Add(1)
					s.fail(fmt.Errorf("slice %d: copy of %d to %s not stored (%+v): %w", s.n, m.Seq, c.Session, r.Answer, r.Err))
					return
				}
				s.copies.Add(1)
				s.front.stored(r.Answer.Seq)
				s.rows.enqueue(c.Session, rowChange{seq: m.Seq, copy: &r})
			})
		}
	}
	return nil
}

func (s *sliceRun) count(v route.Verdict) {
	if v.Forged != "" {
		s.result.Forged++
	}
	for _, d := range v.Dropped {
		s.result.Dropped[d.Reason]++
	}
	s.result.Behind += int64(len(v.Behind))
	s.result.BeforeList += int64(len(v.BeforeList))
}

// place writes the slice's place each placeEvery while it moves, and once more at the end.
func (s *sliceRun) place() {
	ticker := time.NewTicker(placeEvery)
	defer ticker.Stop()
	var written uint64
	write := func(ctx context.Context) {
		passed, mailbox, named, namedAt := s.front.place()
		if passed == written || passed < s.cfg.LogFirst {
			return
		}
		place := native.FanoutPlace{LogID: s.logID, LogSeq: passed, MailboxID: s.mailboxID, MailboxSeq: mailbox, NamedSeq: named, NamedAt: namedAt}
		answer, err := s.states.WritePlace(ctx, s.n, place, s.owner)
		switch {
		case err == nil && answer.Outcome == state.Stored:
			s.places.Add(1)
			written = passed
		case answer.Outcome == state.Refused:
			s.placeRefusals.Add(1)
			s.fail(fmt.Errorf("slice %d: place %d refused at %d: another process owns the slice", s.n, passed, answer.Seq))
		default:
			s.placeUnknown.Add(1)
		}
	}
	for {
		select {
		case <-ticker.C:
			write(s.ctx)
		case <-s.front.stopped:
			final, stop := context.WithTimeout(context.Background(), 10*time.Second)
			write(final)
			stop()
			return
		}
	}
}

func (s *sliceRun) report() SliceRun {
	r := s.result
	r.Marks = s.front.marksPassed()
	r.Read, r.Copies, r.CopyErrors = s.read.Load(), s.copies.Load(), s.copyErrors.Load()
	r.Rows, r.RowRefusals, r.RowUnknown, r.RowSettles = s.rowsWritten.Load(), s.rowRefusals.Load(), s.rowUnknown.Load(), s.rowSettles.Load()
	r.Places, r.PlaceRefusals, r.PlaceUnknown = s.places.Load(), s.placeRefusals.Load(), s.placeUnknown.Load()
	r.LogDropped = s.reader.Dropped()
	r.Route = s.route.Counts()
	return r
}

// frontier is a slice's two places: the log place, the highest log number up to which every
// message's recipients have their rows stored, and the mailbox place, up to which the rows' copy
// numbers are right: never above a copy with no answer or none with its stored row. It records
// when the log place passed each mark.
type frontier struct {
	mu       sync.Mutex
	moved    chan struct{}
	start    time.Time
	last     uint64
	base     uint64
	head     int
	open     []frontEntry
	passed   uint64
	copies   int64
	mailbox  uint64
	rowless  []uint64
	rowed    map[uint64]bool
	named    uint64
	namedAt  int64
	marks    []uint64
	reached  []MarkPass
	done     chan struct{}
	stopped  chan struct{}
	stopOnce sync.Once
}

type frontEntry struct {
	open, copies int32
	storedAt     int64
	copyMax      uint64
}

// newFrontier is the place of a slice that reads from first through last, with each mark at or
// below the number before first passed at the start.
func newFrontier(start time.Time, first, last uint64, marks []uint64) *frontier {
	f := &frontier{start: start, last: last, base: first, passed: first - 1, marks: marks,
		moved: make(chan struct{}), done: make(chan struct{}), stopped: make(chan struct{})}
	for len(f.reached) < len(marks) && marks[len(f.reached)] <= f.passed {
		f.reached = append(f.reached, MarkPass{Seq: marks[len(f.reached)]})
	}
	return f
}

// add takes the next message of the log, with open copies and rows to wait for.
func (f *frontier) add(open, copies int, storedAt int64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.open = append(f.open, frontEntry{open: int32(open), copies: int32(copies), storedAt: storedAt})
	f.advanceLocked()
}

// stored takes a copy stored at mailbox number copy, whose row is not stored yet.
func (f *frontier) stored(copy uint64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.rowless = append(f.rowless, copy)
	slices.Sort(f.rowless)
}

// settle counts one row of message seq stored: a copy's, at mailbox number copy, or a list
// entry's, with copy 0.
func (f *frontier) settle(seq, copy uint64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	e := &f.open[f.head+int(seq-f.base)]
	e.open--
	if copy != 0 {
		e.copyMax = max(e.copyMax, copy)
		if f.rowed == nil {
			f.rowed = map[uint64]bool{}
		}
		f.rowed[copy] = true
	}
	f.advanceLocked()
}

func (f *frontier) advanceLocked() {
	moved := false
	for f.head < len(f.open) && f.open[f.head].open == 0 {
		e := f.open[f.head]
		f.head++
		f.base++
		f.passed++
		f.copies += int64(e.copies)
		f.mailbox = max(f.mailbox, e.copyMax)
		if e.copies > 0 {
			f.named, f.namedAt = f.passed, e.storedAt
		}
		for len(f.reached) < len(f.marks) && f.marks[len(f.reached)] <= f.passed {
			f.reached = append(f.reached, MarkPass{Seq: f.marks[len(f.reached)], Seconds: time.Since(f.start).Seconds(), Copies: f.copies})
		}
		moved = true
	}
	if !moved {
		return
	}
	if f.head > 1<<16 {
		f.open = append(f.open[:0], f.open[f.head:]...)
		f.head = 0
	}
	close(f.moved)
	f.moved = make(chan struct{})
	if f.passed >= f.last {
		select {
		case <-f.done:
		default:
			close(f.done)
		}
	}
}

// waitRoom waits until seq is within the look-ahead window of the place.
func (f *frontier) waitRoom(ctx context.Context, seq uint64) error {
	for {
		f.mu.Lock()
		passed, moved := f.passed, f.moved
		f.mu.Unlock()
		if seq <= passed+lookAhead {
			return nil
		}
		select {
		case <-moved:
		case <-ctx.Done():
			return context.Cause(ctx)
		}
	}
}

func (f *frontier) place() (passed, mailbox, named uint64, namedAt int64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for len(f.rowless) > 0 && f.rowed[f.rowless[0]] {
		delete(f.rowed, f.rowless[0])
		f.rowless = f.rowless[1:]
	}
	mailbox = f.mailbox
	if len(f.rowless) > 0 && f.rowless[0] <= mailbox {
		mailbox = f.rowless[0] - 1
	}
	return f.passed, mailbox, f.named, f.namedAt
}

func (f *frontier) passedAll() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.passed >= f.last
}

func (f *frontier) stop() { f.stopOnce.Do(func() { close(f.stopped) }) }

func (f *frontier) marksPassed() []MarkPass {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := slices.Clone(f.reached)
	for _, m := range f.marks[len(f.reached):] {
		out = append(out, MarkPass{Seq: m, Seconds: -1})
	}
	return out
}

// rowWriter writes each session's row, one write under way for a session, its changes in the
// order they came, each on the revision of the session's write before it.
type rowWriter struct {
	slice    *sliceRun
	mu       sync.Mutex
	sessions map[string]*rowSession
}

type rowSession struct {
	row      native.FanoutRow
	revision uint64
	history  []uint64
	queue    []rowChange
	busy     bool
}

// rowChange is a stored copy of message seq, or its list entry, for the session's row.
type rowChange struct {
	seq  uint64
	copy *copywrite.Result
	list *native.FanoutListEntry
}

func (w *rowWriter) enqueue(session string, change rowChange) {
	w.mu.Lock()
	rs := w.sessions[session]
	if rs == nil {
		rs = &rowSession{}
		w.sessions[session] = rs
	}
	rs.queue = append(rs.queue, change)
	start := !rs.busy
	rs.busy = true
	w.mu.Unlock()
	if start {
		go w.drain(session, rs)
	}
}

func (w *rowWriter) drain(session string, rs *rowSession) {
	s := w.slice
	for {
		w.mu.Lock()
		if len(rs.queue) == 0 {
			rs.busy = false
			w.mu.Unlock()
			return
		}
		change := rs.queue[0]
		rs.queue = rs.queue[1:]
		w.mu.Unlock()
		rs.apply(change)
		if err := w.write(session, rs); err != nil {
			s.fail(err)
			return
		}
		s.rowsWritten.Add(1)
		var copy uint64
		if change.copy != nil {
			copy = change.copy.Answer.Seq
		}
		s.front.settle(change.seq, copy)
	}
}

const stepsMax = native.FanoutStepsMax

// apply sets the row's newest copy or its newest list entry; a copy's steps are the copies before
// it, newest first, ending with the number the oldest listed one names before it.
func (rs *rowSession) apply(change rowChange) {
	if change.list != nil {
		rs.row.PreviousList, rs.row.List = rs.row.List, change.list
		return
	}
	r := change.copy
	if r.Answer.Seq <= rs.row.Copy {
		return
	}
	if rs.row.Copy != 0 {
		rs.history = append([]uint64{rs.row.Copy}, rs.history[:min(len(rs.history), stepsMax-1)]...)
	}
	rs.row.Steps = append(rs.row.Steps[:0], rs.history...)
	if len(rs.history) < stepsMax {
		rs.row.Steps = append(rs.row.Steps, r.Before)
	}
	rs.row.Copy, rs.row.StoredAt = r.Answer.Seq, r.At
	rs.row.MailboxID, rs.row.LogID, rs.row.LogSeq = r.Header.MailboxID, r.Header.LogID, r.Header.LogSeq
	rs.row.MessageID, rs.row.Change = r.Header.MessageID, r.Header.Change
}

// write writes the row on its revision. A refused or unanswered write is not known: the next write
// of the key settles it at the leader (state's refusal rule), and a refusal reads the row's
// revision at the leader first.
func (w *rowWriter) write(session string, rs *rowSession) error {
	s := w.slice
	var last error
	for range 20 {
		answer, err := s.states.WriteRow(s.ctx, s.n, session, rs.row, rs.revision)
		switch {
		case err == nil && answer.Outcome == state.Stored:
			rs.revision = answer.Seq
			return nil
		case answer.Outcome == state.Refused:
			s.rowRefusals.Add(1)
			_, revision, readErr := s.states.ReadRow(s.ctx, s.n, session)
			if readErr != nil {
				return fmt.Errorf("slice %d: read %s's row at the leader: %w", s.n, session, readErr)
			}
			s.rowSettles.Add(1)
			rs.revision = revision
		default:
			s.rowUnknown.Add(1)
			if s.ctx.Err() != nil {
				return context.Cause(s.ctx)
			}
			s.rowSettles.Add(1)
		}
		last = err
	}
	return fmt.Errorf("slice %d: %s's row was not stored in 20 writes: %w", s.n, session, last)
}
